// Output shapes and the per-surface builders for cmd/export-snapshot.
// Every struct here is a published contract: the frontend build and the
// B9 health gate read these files, so field names change only with an
// exporterVersion bump.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Manifest is manifest.json - the snapshot's identity and the B9
// health gate's primary input.
type Manifest struct {
	SnapshotID  string `json:"snapshot_id"`
	GeneratedAt string `json:"generated_at"`
	Exporter    string `json:"exporter_version"`
	SourceRunID string `json:"source_run_id,omitempty"` // set by the workflow via a later stamp step; empty for local runs

	SliceRowsTotal     int  `json:"slice_rows_total"`     // slice query rows before validation
	PublishedPostings  int  `json:"published_postings"`   // detail files emitted
	PublishedFileCount int  `json:"published_file_count"` // every file in the tree, manifest included
	FileCountAlarm     bool `json:"file_count_alarm"`     // true above 15,000 (Pages cap is 20,000)

	PerCategory map[string]int `json:"per_category"`
	PerCity     map[string]int `json:"per_city"`     // validated Canadian cities only
	PerProvider map[string]int `json:"per_provider"` // jobs.source values
	PerClass    map[string]int `json:"per_class"`    // eligibility classes

	ExcludedNonEnglish   int `json:"excluded_non_english"`
	ExcludedInvalid      int `json:"excluded_invalid"`
	ExcludedOutsideSlice int `json:"excluded_outside_slice"`

	// B6a counters (Gemini fix 2): demotions must be visible, sampled
	// and auditable - never silent.
	B6ADemotions      int            `json:"b6a_demotions"`
	DemotedByB6A      map[string]int `json:"demoted_by_phrase"`
	ScreenHitsLocated int            `json:"b6a_screen_hits_located_not_demoted"`

	CityHubRejects    int `json:"city_hub_rejects"`     // published postings that anchor no city hub
	ClosedRowsInState int `json:"closed_rows_in_state"` // B7 purge-watch number

	PublishedSlugs []string `json:"published_slugs"` // diff input for the next cycle's expired.json
}

// CanadaValidation is the per-posting validation block (code strip B2:
// "eligibility basis: located-in-Canada versus remote-accepts-Canada").
type CanadaValidation struct {
	Class         string `json:"class"`
	Basis         string `json:"basis"`
	ValidatedCity string `json:"validated_city,omitempty"`
	Province      string `json:"province,omitempty"`
}

// JobFile is jobs/<public_slug>.json - everything a detail page and
// its JobPosting schema need.
type JobFile struct {
	PublicSlug     string           `json:"public_slug"`
	Title          string           `json:"title"`
	Company        string           `json:"company"`
	CompanySlug    string           `json:"company_slug"`
	URL            string           `json:"url"` // original employer posting; the apply target
	Source         string           `json:"source"`
	Location       string           `json:"location"`
	Cities         []string         `json:"cities"`
	Countries      []string         `json:"countries"`
	Regions        []string         `json:"regions"`
	WorkMode       string           `json:"work_mode"`
	Remote         bool             `json:"remote"`
	Description    string           `json:"description"`
	PostedAt       string           `json:"posted_at,omitempty"`
	LastSeenAt     string           `json:"last_seen_at,omitempty"`
	Deadline       string           `json:"application_deadline,omitempty"`
	EmploymentType string           `json:"employment_type"`
	Seniority      string           `json:"seniority"`
	ExperienceMin  *int32           `json:"experience_years_min,omitempty"`
	Education      string           `json:"education_level"`
	EnglishLevel   string           `json:"english_level"`
	Skills         []string         `json:"skills"`
	Category       string           `json:"category"`
	Collections    []string         `json:"collections"`
	SalaryMin      *int32           `json:"salary_min,omitempty"` // employer-stated or manual override only; never estimated
	SalaryMax      *int32           `json:"salary_max,omitempty"`
	SalaryCurrency string           `json:"salary_currency,omitempty"`
	SalaryPeriod   string           `json:"salary_period,omitempty"`
	Requirements   []string         `json:"requirements"`
	Perks          []string         `json:"perks"`
	Clearance      []string         `json:"clearance_levels"`
	Equity         string           `json:"equity,omitempty"`
	RealityClass   string           `json:"reality_class"`
	Canada         CanadaValidation `json:"canada"`
}

// Card is the compact posting shape used by hubs, companies and
// similar-jobs lists.
type Card struct {
	PublicSlug string   `json:"public_slug"`
	Title      string   `json:"title"`
	Company    string   `json:"company"`
	Class      string   `json:"class"`
	Cities     []string `json:"cities"`
	WorkMode   string   `json:"work_mode"`
	PostedAt   string   `json:"posted_at,omitempty"`
	Skills     []string `json:"skills"`
	SalaryMin  *int32   `json:"salary_min,omitempty"`
	SalaryMax  *int32   `json:"salary_max,omitempty"`
	SalaryCur  string   `json:"salary_currency,omitempty"`
}

func (p *publishedJob) card() Card {
	j := p.row.Job
	return Card{
		PublicSlug: j.PublicSlug, Title: j.Title, Company: j.Company,
		Class: p.class, Cities: j.Cities, WorkMode: j.WorkMode,
		PostedAt: isoTime(j.PostedAt), Skills: j.Skills,
		SalaryMin: p.salaryMin, SalaryMax: p.salaryMax, SalaryCur: p.salaryCur,
	}
}

// isoTime renders a nullable timestamp as RFC3339, or "" when unset.
func isoTime(t pgtype.Timestamptz) string {
	if !t.Valid {
		return ""
	}
	return t.Time.Format(time.RFC3339)
}

// --- detail files ---------------------------------------------------

func (e *exporter) buildJobFiles() error {
	e.manifest.PublishedSlugs = e.manifest.PublishedSlugs[:0]
	for _, p := range e.published {
		j := p.row.Job
		jf := JobFile{
			PublicSlug: j.PublicSlug, Title: j.Title, Company: j.Company,
			CompanySlug: j.CompanySlug, URL: j.URL, Source: j.Source,
			Location: j.Location, Cities: j.Cities, Countries: j.Countries,
			Regions: j.Regions, WorkMode: j.WorkMode, Remote: j.Remote,
			Description: j.Description, PostedAt: isoTime(j.PostedAt),
			LastSeenAt:     isoTime(j.LastSeenAt),
			EmploymentType: j.EmploymentType, Seniority: j.Seniority,
			Education: j.EducationLevel, EnglishLevel: j.EnglishLevel,
			Skills: j.Skills, Category: j.Category, Collections: j.Collections,
			SalaryMin: p.salaryMin, SalaryMax: p.salaryMax,
			SalaryCurrency: p.salaryCur, SalaryPeriod: p.salaryPeriod,
			Requirements: p.row.Requirements, Perks: j.Perks,
			Clearance: j.ClearanceLevels, RealityClass: p.realityClass,
			Canada: CanadaValidation{
				Class: p.class, Basis: p.basis,
				ValidatedCity: p.validatedCity, Province: p.province,
			},
		}
		if j.ExperienceYearsMin.Valid {
			v := j.ExperienceYearsMin.Int32
			jf.ExperienceMin = &v
		}
		if j.Equity.Valid {
			jf.Equity = j.Equity.String
		}
		if j.ApplicationDeadline.Valid {
			jf.Deadline = j.ApplicationDeadline.Time.Format("2006-01-02")
		}
		if err := e.putJSON("jobs/"+j.PublicSlug+".json", jf); err != nil {
			return err
		}
		e.manifest.PublishedSlugs = append(e.manifest.PublishedSlugs, j.PublicSlug)
	}
	sort.Strings(e.manifest.PublishedSlugs)
	return nil
}

// --- hubs -------------------------------------------------------------

type HubFile struct {
	Kind           string   `json:"kind"` // role | city | role-city
	Category       string   `json:"category,omitempty"`
	City           string   `json:"city,omitempty"`
	Province       string   `json:"province,omitempty"`
	Count          int      `json:"count"`
	NewThisWeek    int      `json:"new_this_week"`
	TopEmployers   []string `json:"top_employers"`
	SalaryMin      *int32   `json:"salary_min,omitempty"` // across postings carrying employer-stated salary
	SalaryMax      *int32   `json:"salary_max,omitempty"`
	SalaryCurrency string   `json:"salary_currency,omitempty"`
	GeneratedAt    string   `json:"generated_at"`
	Cards          []Card   `json:"cards"`
}

func hubFor(kind, category, city, province string, jobs []*publishedJob, now time.Time) HubFile {
	h := HubFile{
		Kind: kind, Category: category, City: city, Province: province,
		Count: len(jobs), GeneratedAt: now.Format(time.RFC3339),
	}
	employers := map[string]int{}
	var sMin, sMax *int32
	sCur := ""
	for _, p := range jobs {
		h.Cards = append(h.Cards, p.card())
		employers[p.row.Company]++
		if p.row.PostedAt.Valid && now.Sub(p.row.PostedAt.Time) <= 7*24*time.Hour {
			h.NewThisWeek++
		}
		if p.salaryMin != nil || p.salaryMax != nil {
			if sCur == "" {
				sCur = p.salaryCur
			}
			if p.salaryCur == sCur {
				if p.salaryMin != nil && (sMin == nil || *p.salaryMin < *sMin) {
					sMin = p.salaryMin
				}
				if p.salaryMax != nil && (sMax == nil || *p.salaryMax > *sMax) {
					sMax = p.salaryMax
				}
			}
		}
	}
	h.SalaryMin, h.SalaryMax, h.SalaryCurrency = sMin, sMax, sCur
	type ec struct {
		name  string
		count int
	}
	var list []ec
	for n, c := range employers {
		list = append(list, ec{n, c})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].name < list[j].name
	})
	for i := 0; i < len(list) && i < 5; i++ {
		h.TopEmployers = append(h.TopEmployers, list[i].name)
	}
	return h
}

func (e *exporter) buildHubs() error {
	byRole := map[string][]*publishedJob{}
	byCity := map[string][]*publishedJob{}
	type roleCity struct {
		category, city, province string
	}
	byRoleCity := map[roleCity][]*publishedJob{}

	for _, p := range e.published {
		byRole[p.row.Category] = append(byRole[p.row.Category], p)
		if p.validatedCity != "" {
			byCity[p.validatedCity] = append(byCity[p.validatedCity], p)
			k := roleCity{p.row.Category, p.validatedCity, p.province}
			byRoleCity[k] = append(byRoleCity[k], p)
		} else if p.class == ClassInCanada {
			// Located in Canada but anchors no city hub: the Gate 0
			// Caen/Austin failure mode, counted per code strip B6.
			e.manifest.CityHubRejects++
		}
	}
	for category, jobs := range byRole {
		if len(jobs) < hubThreshold {
			continue
		}
		if err := e.putJSON("hubs/role/"+category+".json",
			hubFor("role", category, "", "", jobs, e.now)); err != nil {
			return err
		}
	}
	for city, jobs := range byCity {
		if len(jobs) < hubThreshold {
			continue
		}
		province := ""
		for _, p := range jobs {
			if p.validatedCity == city && p.province != "" {
				province = p.province
				break
			}
		}
		if err := e.putJSON("hubs/city/"+citySlug(city)+".json",
			hubFor("city", "", city, province, jobs, e.now)); err != nil {
			return err
		}
	}
	for k, jobs := range byRoleCity {
		if len(jobs) < hubThreshold {
			continue
		}
		if err := e.putJSON("hubs/role-city/"+k.category+"--"+citySlug(k.city)+".json",
			hubFor("role-city", k.category, k.city, k.province, jobs, e.now)); err != nil {
			return err
		}
	}
	return nil
}

// --- companies --------------------------------------------------------

type CompanyFile struct {
	Company     string   `json:"company"`
	CompanySlug string   `json:"company_slug"`
	Count       int      `json:"count"`
	Categories  []string `json:"categories"`
	Cities      []string `json:"cities"`
	Cards       []Card   `json:"cards"`
}

func (e *exporter) buildCompanies() error {
	byCompany := map[string][]*publishedJob{}
	slugOf := map[string]string{}
	for _, p := range e.published {
		byCompany[p.row.Company] = append(byCompany[p.row.Company], p)
		slugOf[p.row.Company] = p.row.CompanySlug
	}
	for company, jobs := range byCompany {
		slug := slugOf[company]
		if slug == "" {
			continue // no stable URL key; counted via manifest totals only
		}
		cf := CompanyFile{Company: company, CompanySlug: slug, Count: len(jobs)}
		cats, cities := map[string]bool{}, map[string]bool{}
		for _, p := range jobs {
			cf.Cards = append(cf.Cards, p.card())
			cats[p.row.Category] = true
			for _, c := range p.row.Cities {
				cities[c] = true
			}
		}
		for c := range cats {
			cf.Categories = append(cf.Categories, c)
		}
		for c := range cities {
			cf.Cities = append(cf.Cities, c)
		}
		sort.Strings(cf.Categories)
		sort.Strings(cf.Cities)
		if err := e.putJSON("companies/"+slug+".json", cf); err != nil {
			return err
		}
	}
	return nil
}

// --- facets and stats ---------------------------------------------------

func (e *exporter) buildFacetsAndStats() {
	facets := map[string]map[string]int{
		"cities": {}, "categories": {}, "skills": {}, "seniority": {},
		"work_mode": {}, "employment_type": {}, "classes": {},
	}
	salaryPresent := 0
	newThisWeek := 0
	for _, p := range e.published {
		j := p.row.Job
		for _, c := range j.Cities {
			facets["cities"][c]++
		}
		facets["categories"][j.Category]++
		for _, s := range j.Skills {
			facets["skills"][s]++
		}
		if j.Seniority != "" {
			facets["seniority"][j.Seniority]++
		}
		if j.WorkMode != "" {
			facets["work_mode"][j.WorkMode]++
		}
		if j.EmploymentType != "" {
			facets["employment_type"][j.EmploymentType]++
		}
		facets["classes"][p.class]++
		if p.salaryMin != nil || p.salaryMax != nil {
			salaryPresent++
		}
		if j.PostedAt.Valid && e.now.Sub(j.PostedAt.Time) <= 7*24*time.Hour {
			newThisWeek++
		}
	}
	_ = e.putJSON("facets.json", facets)
	_ = e.putJSON("stats.json", map[string]any{
		"generated_at":         e.now.Format(time.RFC3339),
		"open_slice_postings":  len(e.published),
		"new_this_week":        newThisWeek,
		"salary_present_count": salaryPresent,
		"per_category":         e.manifest.PerCategory,
		"per_city":             e.manifest.PerCity,
		"per_provider":         e.manifest.PerProvider,
		"closed_rows_in_state": e.manifest.ClosedRowsInState,
	})
}

// --- client search index (B4) -------------------------------------------

type SearchDoc struct {
	Slug           string   `json:"slug"`
	Title          string   `json:"title"`
	Company        string   `json:"company"`
	Category       string   `json:"category"`
	Class          string   `json:"class"`
	Cities         []string `json:"cities"`
	Skills         []string `json:"skills"`
	WorkMode       string   `json:"work_mode"`
	Seniority      string   `json:"seniority"`
	EmploymentType string   `json:"employment_type"`
	PostedAt       string   `json:"posted_at,omitempty"`
	Tokens         string   `json:"tokens"` // title + company + skills, lowercased
}

func (e *exporter) buildSearchIndex() error {
	byCategory := map[string][]SearchDoc{}
	for _, p := range e.published {
		j := p.row.Job
		doc := SearchDoc{
			Slug: j.PublicSlug, Title: j.Title, Company: j.Company,
			Category: j.Category, Class: p.class, Cities: j.Cities,
			Skills: j.Skills, WorkMode: j.WorkMode, Seniority: j.Seniority,
			EmploymentType: j.EmploymentType, PostedAt: isoTime(j.PostedAt),
		}
		doc.Tokens = strings.ToLower(j.Title + " " + j.Company + " " + strings.Join(j.Skills, " "))
		byCategory[j.Category] = append(byCategory[j.Category], doc)
	}
	index := map[string]any{"generated_at": e.now.Format(time.RFC3339), "shards": map[string]int{}}
	shards := index["shards"].(map[string]int)
	for category, docs := range byCategory {
		if err := e.putJSON("search/"+category+".json", docs); err != nil {
			return err
		}
		shards[category] = len(docs)
	}
	return e.putJSON("search/index.json", index)
}

// --- expired diff (B7, snapshot terms) -----------------------------------

type ExpiredEntry struct {
	PublicSlug string `json:"public_slug"`
	Note       string `json:"note"`
}

func (e *exporter) buildExpired(prevManifestPath string) error {
	out := map[string]any{
		"generated_at": e.now.Format(time.RFC3339),
		"expired":      []ExpiredEntry{},
	}
	if prevManifestPath == "" {
		return e.putJSON("expired.json", out)
	}
	raw, err := os.ReadFile(prevManifestPath)
	if err != nil {
		return fmt.Errorf("read previous manifest: %w", err)
	}
	var prev Manifest
	if err := json.Unmarshal(raw, &prev); err != nil {
		return fmt.Errorf("parse previous manifest: %w", err)
	}
	current := map[string]bool{}
	for _, s := range e.manifest.PublishedSlugs {
		current[s] = true
	}
	var expired []ExpiredEntry
	for _, s := range prev.PublishedSlugs {
		if !current[s] {
			expired = append(expired, ExpiredEntry{
				PublicSlug: s,
				Note:       "published in " + prev.SnapshotID + ", absent now (closed or fell out of the slice); frontend renders the expired page per file 02: schema removed, noindex-follow at 30 days",
			})
		}
	}
	out["expired"] = expired
	out["previous_snapshot_id"] = prev.SnapshotID
	return e.putJSON("expired.json", out)
}

// --- sitemap inventory ----------------------------------------------------

func (e *exporter) buildSitemap() {
	urls := []string{"/"}
	for _, p := range e.published {
		urls = append(urls, "/jobs/"+p.row.PublicSlug)
	}
	for path := range e.files {
		if strings.HasPrefix(path, "hubs/") {
			urls = append(urls, "/"+strings.TrimSuffix(path, ".json"))
		}
		if strings.HasPrefix(path, "companies/") {
			urls = append(urls, "/"+strings.TrimSuffix(path, ".json"))
		}
	}
	sort.Strings(urls)
	_ = e.putJSON("sitemap-urls.json", urls)
}
