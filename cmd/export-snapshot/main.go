// Command export-snapshot is the Line 13 snapshot exporter (build item
// B2 in the pack's code strip, research/code-strip-2026-12-01.md).
//
// It runs once per ingestion cycle, after cmd/ingest, against the same
// Postgres the ingest wrote to, and emits the entire public dataset as
// static files under -out:
//
//	manifest.json                 counts, dates, alarms, demotion counters
//	jobs/<public_slug>.json       one file per published posting (detail page)
//	hubs/role/<category>.json     role hub aggregates (15+ postings)
//	hubs/city/<city-slug>.json    validated-Canadian-city hub aggregates
//	hubs/role-city/<category>--<city-slug>.json
//	companies/<company_slug>.json company aggregates
//	facets.json                   whole-slice facet distributions
//	stats.json                    content-layer aggregates
//	search/<category>.json        client-search index shards (B4)
//	search/index.json             shard inventory
//	expired.json                  slugs published last cycle, gone now (B7 diff)
//	sitemap-urls.json             the URL inventory for the frontend build
//
// Publication rule (Gemini gate fix 1, pack file 12): Cloudflare Pages
// Free caps a deployment at 20,000 files, so detail files are emitted
// ONLY for open, validated, Canada-slice postings - never one per raw
// row. The manifest carries published_file_count and file_count_alarm
// (line: 15,000) for the B9 health gate.
//
// Slice rule (code strip B2, audit section 3, unchanged): stored
// columns only - closed_at IS NULL, is_private false, duplicate
// markers excluded, category in the pinned TechCategories set, English
// at launch, and the Canada test applied by classify() in
// eligibility.go (which is also where the B6a screen lives).
//
// It needs DATABASE_URL (worker.Bootstrap). It writes files only under
// -out. It never writes to the database.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool""

	"github.com/strelov1/freehire/internal/job/jobreality"
	"github.com/strelov1/freehire/internal/platform/db"
	"github.com/strelov1/freehire/internal/platform/worker"
)

// exporterVersion is stamped into the manifest. Bump on any change to
// the emitted shapes; the frontend build pins against it.
const exporterVersion = "line13-exporter/0.1.0"

// fileCountAlarmLine is the B9 alarm line from pack file 11 section 1:
// published files approaching the 20,000 Cloudflare Pages cap.
const fileCountAlarmLine = 15000

// hubThreshold is the pack's inventory bar: a hub publishes only at
// 15+ live postings (file 11).
const hubThreshold = 15

// minDescriptionChars is the validation floor for a detail page: the
// Gate 0 sample's one 3-char stub is the failure this exists to catch.
// Postings failing validation are counted in the manifest and excluded
// from every published output, so no published link can 404.
const minDescriptionChars = 200

// techCategories is the slice's category set, pinned from
// internal/dict/vocab.TechCategories at the fork pin (05d018f, 31
// values). Re-pin when the fork pin moves (RUNBOOK step 0).
// Re-verified unchanged at fork HEAD c26ec6f on 2026-12-03: the
// 05d018f..c26ec6f diff adds EngagementValues to vocab.go (TechCategories
// untouched) and appends one field at the end of the Job struct, which
// does not shift the 48 columns this exporter reads.
var techCategories = []string{
	"software_engineering",
	"backend", "frontend", "fullstack", "mobile", "devops", "sre",
	"network_engineering", "it_support",
	"data_engineering", "data_science", "data_analytics", "ml_ai", "ai_engineering",
	"qa", "security", "hardware", "embedded", "blockchain", "architecture",
	"design", "creative", "product", "project_management",
	"business_analysis", "solutions_engineering", "developer_relations", "technical_writing",
}

// int4Ptr converts a nullable pgtype.Int4 to a *int32 (nil when unset).
func int4Ptr(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	n := v.Int32
	return &n
}

func main() { worker.Main(run) }

func run() int {
	out := flag.String("out", "snapshot", "output directory for the snapshot tree")
	prevManifest := flag.String("prev-manifest", "", "previous cycle's manifest.json, for the expired diff (B7); empty means first cycle")
	snapshotID := flag.String("snapshot-id", "", "snapshot id to stamp; default is the UTC timestamp")
	flag.Parse()

	ctx, _, pool, cleanup, err := worker.Bootstrap(context.Background())
	if err != nil {
		log.Printf("database: %v", err)
		return 1
	}
	defer cleanup()

	now := time.Now().UTC()
	id := *snapshotID
	if id == "" {
		id = now.Format("2006-01-02T150405Z")
	}

	exp := &exporter{out: *out, now: now, snapshotID: id, files: map[string][]byte{}}
	if err := exp.load(ctx, pool); err != nil {
		log.Printf("export: load: %v", err)
		return 1
	}
	if err := exp.build(ctx, pool, *prevManifest); err != nil {
		log.Printf("export: build: %v", err)
		return 1
	}
	if err := exp.writeAll(); err != nil {
		log.Printf("export: write: %v", err)
		return 1
	}
	log.Printf("export: snapshot %s: %d published postings, %d files, alarm=%v",
		id, len(exp.published), exp.manifest.PublishedFileCount, exp.manifest.FileCountAlarm)
	return 0
}

// jobRow is one row of the slice query. The embedded struct is the Job
// struct in internal/platform/db/models.go (line 946 at the pin).
type jobRow struct {
	db.Job
	Requirements []string // decoded from requirements_derived (jsonb)
}

type publishedJob struct {
	row           jobRow
	class         string // eligibility class from classify()
	basis         string
	validatedCity string
	province      string
	realityClass  string
	salaryMin     *int32
	salaryMax     *int32
	salaryCur     string
	salaryPeriod  string
}

type exporter struct {
	out        string
	now        time.Time
	snapshotID string

	rows      []jobRow
	published []*publishedJob
	manifest  *Manifest
	files     map[string][]byte
}

// load runs the slice query.
func (e *exporter) load(ctx context.Context, pool *pgxpool.Pool) error {
	const sliceQuery = `
SELECT id, source, external_id, url, title, company, location, remote,
       description, posted_at, created_at, updated_at, company_slug,
       public_slug, last_seen_at, closed_at, countries, regions, work_mode,
       skills, seniority, category, posting_language, employment_type,
       education_level, experience_years_min, collections, english_level,
       cities, duplicate_of, is_tech,
       salary_min_manual, salary_max_manual, salary_currency_manual, salary_period_manual,
       salary_min_source, salary_max_source, salary_currency_source, salary_period_source,
       is_private, duplicate_of_aggregator, duplicate_of_role, duplicate_of_fuzzy,
       requirements_derived, application_deadline, perks, clearance_levels, equity
FROM jobs
WHERE closed_at IS NULL
  AND is_private = false
  AND duplicate_of IS NULL
  AND duplicate_of_aggregator IS NULL
  AND duplicate_of_role IS NULL
  AND duplicate_of_fuzzy IS NULL
  AND category = ANY($1)
ORDER BY posted_at DESC NULLS LAST, id`

	rows, err := pool.Query(ctx, sliceQuery, techCategories)
	if err != nil {
		return fmt.Errorf("slice query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var r jobRow
		var reqRaw []byte
		j := &r.Job
		if err := rows.Scan(
			&j.ID, &j.Source, &j.ExternalID, &j.URL, &j.Title, &j.Company,
			&j.Location, &j.Remote, &j.Description, &j.PostedAt, &j.CreatedAt,
			&j.UpdatedAt, &j.CompanySlug, &j.PublicSlug, &j.LastSeenAt,
			&j.ClosedAt, &j.Countries, &j.Regions, &j.WorkMode, &j.Skills,
			&j.Seniority, &j.Category, &j.PostingLanguage, &j.EmploymentType,
			&j.EducationLevel, &j.ExperienceYearsMin, &j.Collections,
			&j.EnglishLevel, &j.Cities, &j.DuplicateOf, &j.IsTech,
			&j.SalaryMinManual, &j.SalaryMaxManual, &j.SalaryCurrencyManual,
			&j.SalaryPeriodManual, &j.SalaryMinSource, &j.SalaryMaxSource,
			&j.SalaryCurrencySource, &j.SalaryPeriodSource, &j.IsPrivate,
			&j.DuplicateOfAggregator, &j.DuplicateOfRole, &j.DuplicateOfFuzzy,
			&reqRaw, &j.ApplicationDeadline, &j.Perks, &j.ClearanceLevels, &j.Equity,
		); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		// requirements_derived is stored as a JSON array; a malformed
		// payload degrades to no requirements, never to a failed export.
		if len(reqRaw) > 0 {
			_ = json.Unmarshal(reqRaw, &r.Requirements)
		}
		e.rows = append(e.rows, r)
	}
	return rows.Err()
}

// fingerprintCounts returns, per role fingerprint, the total posting
// count (any status) and the open count - the two history inputs
// jobreality.Classify needs.
func fingerprintCounts(ctx context.Context, pool *pgxpool.Pool) (total, open map[string]int, err error) {
	const q = `
SELECT role_fingerprint, count(*), count(*) FILTER (WHERE closed_at IS NULL)
FROM jobs
WHERE role_fingerprint IS NOT NULL AND role_fingerprint <> ''
GROUP BY role_fingerprint`
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("fingerprint counts: %w", err)
	}
	defer rows.Close()
	total, open = map[string]int{}, map[string]int{}
	for rows.Next() {
		var fp string
		var t, o int
		if err := rows.Scan(&fp, &t, &o); err != nil {
			return nil, nil, err
		}
		total[fp], open[fp] = t, o
	}
	return total, open, rows.Err()
}

// build validates, classifies and shapes every output file in memory.
func (e *exporter) build(ctx context.Context, pool *pgxpool.Pool, prevManifestPath string) error {
	m := &Manifest{
		SnapshotID:    e.snapshotID,
		GeneratedAt:   e.now.Format(time.RFC3339),
		Exporter:      exporterVersion,
		PerCategory:   map[string]int{},
		PerCity:       map[string]int{},
		PerProvider:   map[string]int{},
		PerClass:      map[string]int{},
		DemotedByB6A:  map[string]int{},
	}
	e.manifest = m

	repost, openByFP, err := fingerprintCounts(ctx, pool)
	if err != nil {
		return err
	}
	// B7 reporting: the closed tail in carried state, counted per
	// cycle so a future purge is a seen number (code strip B7).
	var closedRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE closed_at IS NOT NULL`).Scan(&closedRows); err != nil {
		return fmt.Errorf("closed count: %w", err)
	}
	m.ClosedRowsInState = closedRows

	for _, r := range e.rows {
		m.SliceRowsTotal++
		j := r.Job

		// English at launch (code strip B2). Language values come
		// from whatlanggo at derive time ("en", "fr", ...). An empty
		// value means derive never classified the posting; those are
		// counted and excluded at launch, not silently published.
		if !strings.HasPrefix(strings.ToLower(j.PostingLanguage), "en") {
			m.ExcludedNonEnglish++
			continue
		}
		// Validation for a detail page (Gemini fix 1's "validated").
		if strings.TrimSpace(j.PublicSlug) == "" || strings.TrimSpace(j.Title) == "" ||
			strings.TrimSpace(j.Company) == "" || strings.TrimSpace(j.URL) == "" ||
			len(j.Description) < minDescriptionChars {
			m.ExcludedInvalid++
			continue
		}

		city, province := validateCanadianCity(j.Cities, j.Location, j.Countries)
		class, basis, _ := classify(j.Countries, j.Remote, j.WorkMode, j.Description, city)
		if class == "" {
			m.ExcludedOutsideSlice++
			continue
		}
		if class == ClassInCanada {
			if s := ScreenLocated(j.Description); s.Demoted {
				m.ScreenHitsLocated++
			}
		}
		if basis == "demoted_by_b6a_screen" {
			// Recover the matched phrase for the counter breakdown.
			s := screenDescription(j.Description)
			m.B6ADemotions++
			m.DemotedByB6A[s.MatchedText]++
		}

		p := &publishedJob{
			row: r, class: class, basis: basis,
			validatedCity: city, province: province,
		}
		// Salary: manual overrides win over source values (code strip B2).
		p.salaryMin, p.salaryMax = int4Ptr(j.SalaryMinSource), int4Ptr(j.SalaryMaxSource)
		p.salaryCur, p.salaryPeriod = j.SalaryCurrencySource, j.SalaryPeriodSource
		if j.SalaryMinManual.Valid || j.SalaryMaxManual.Valid {
			p.salaryMin, p.salaryMax = int4Ptr(j.SalaryMinManual), int4Ptr(j.SalaryMaxManual)
			p.salaryCur, p.salaryPeriod = j.SalaryCurrencyManual, j.SalaryPeriodManual
		}
		// Reality class (read-time classifier, computed at export -
		// the code strip's derived display field).
		fp := ""
		if j.RoleFingerprint.Valid {
			fp = j.RoleFingerprint.String
		}
		p.realityClass = jobreality.Classify(jobreality.Input{
			Now:              e.now,
			CreatedAt:        j.CreatedAt.Time,
			PostedAt:         j.PostedAt.Time,
			HasPostedAt:      j.PostedAt.Valid,
			RepostCount:      max(repost[fp], 1),
			MassPostingCount: max(openByFP[fp], 1),
			HasEvergreenText: jobreality.HasEvergreenMarker(j.Description),
		}).Class

		e.published = append(e.published, p)
		m.PerCategory[j.Category]++
		m.PerProvider[j.Source]++
		m.PerClass[class]++
		if city != "" {
			m.PerCity[city]++
		}
	}
	m.PublishedPostings = len(e.published)

	if err := e.buildJobFiles(); err != nil {
		return err
	}
	if err := e.buildHubs(); err != nil {
		return err
	}
	if err := e.buildCompanies(); err != nil {
		return err
	}
	e.buildFacetsAndStats()
	if err := e.buildSearchIndex(); err != nil {
		return err
	}
	if err := e.buildExpired(prevManifestPath); err != nil {
		return err
	}
	e.buildSitemap()

	m.PublishedFileCount = len(e.files) + 1 // + manifest.json itself
	m.FileCountAlarm = m.PublishedFileCount > fileCountAlarmLine
	manifestJSON, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	e.files["manifest.json"] = manifestJSON
	return nil
}

// writeAll writes the in-memory tree under -out. Files are written via
// a temp name then renamed, so a killed exporter never leaves a
// half-written file at its final path.
func (e *exporter) writeAll() error {
	paths := make([]string, 0, len(e.files))
	for p := range e.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		full := filepath.Join(e.out, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		tmp := full + ".tmp"
		if err := os.WriteFile(tmp, e.files[rel], 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, full); err != nil {
			return err
		}
	}
	return nil
}

func (e *exporter) putJSON(rel string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", rel, err)
	}
	e.files[rel] = b
	return nil
}
