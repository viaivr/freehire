// Eligibility classification for the Line 13 Canada slice, plus the B6a
// negative-constraint screen (Gemini gate fix 2, pack file 12).
//
// This file is part of cmd/export-snapshot as it lands in the fork. It is
// pure (no database, no clock) so it is unit-testable beside the binary.
//
// Classification doctrine, from pack file 11 section 2:
//   - "in_canada": the posting is located in Canada (structured countries
//     carry "ca" and it is not a remote-only posting, or its city validates
//     as Canadian under the B6-lite reference in cities.go).
//   - "remote_canada_eligible": a remote posting whose structured
//     applicant-location data (countries) includes Canada.
//   - "remote_canada_not_stated": a remote posting with no Canada in its
//     structured locations. Silence is never upgraded into a promise.
//
// The B6a screen is a second, independent belt. Upstream already pins
// US-only geography at derive time for a phrase set
// (internal/dict/location/eligibility.go, usOnlyPhrases), but a posting
// can still arrive with "ca" in its structured countries - board-level
// metadata, multi-region postings, aggregator residue - while its own
// description text restricts it to the US. The screen demotes such a
// posting from remote_canada_eligible to remote_canada_not_stated.
// Demote, never delete: over-strictness must show up as a manifest
// counter, not as an empty board (file 12).
package main

import "strings"

// Eligibility classes, emitted verbatim into the snapshot JSON. The
// frontend maps these to the three badge labels in file 11.
const (
	ClassInCanada             = "in_canada"
	ClassRemoteCanadaEligible = "remote_canada_eligible"
	ClassRemoteNotStated      = "remote_canada_not_stated"
)

// usOnlyDisqualifiers is the B6a deterministic keyword list. Matching is
// case-insensitive substring on whitespace-normalized description text.
// Phrases were chosen for precision over recall, the same doctrine as
// upstream's usOnlyPhrases: every entry essentially never appears in a
// posting genuinely open to Canada-based applicants, except the
// work-authorization family, which carries the Canada-guard in
// screenDescription below.
var usOnlyDisqualifiers = []string{
	// Residence / location mandates.
	"must reside in the united states",
	"must reside in the us",
	"must reside in the u.s.",
	"must be located in the united states",
	"must live in the united states",
	"must live in the us",
	"located in the united states only",
	"based in the united states only",
	"us-based only",
	"u.s.-based only",
	"us based only",
	"residents of the united states only",
	"united states residents only",
	// Employment-form mandates (US tax forms have no Canadian analogue).
	"w2 only",
	"w-2 only",
	"must be a w2",
	"must be a w-2",
	// Explicit exclusion of non-US applicants.
	"no international candidates",
	"no international applicants",
	"no candidates outside the united states",
	"no applicants outside the united states",
	// Citizenship / clearance mandates not already pinned upstream.
	"u.s. citizenship required",
	"us citizenship required",
	"united states citizenship required",
	"must hold a us security clearance",
	"must hold a u.s. security clearance",
	"active us security clearance",
}

// usWorkAuthPhrases is the work-authorization family, screened
// separately because of one systematic false positive: "authorized to
// work in the United States or Canada" is genuinely open to Canada.
// A hit in this family demotes only when "canada" does NOT appear
// within canadaGuardWindow characters after the match.
var usWorkAuthPhrases = []string{
	"authorized to work in the united states",
	"authorised to work in the united states",
	"authorization to work in the united states",
	"us work authorization required",
	"u.s. work authorization required",
	"work authorization in the united states is required",
	"must be authorized to work in the united states",
	"must be authorised to work in the united states",
}

const canadaGuardWindow = 40

// ScreenResult is the B6a outcome for one posting.
type ScreenResult struct {
	Demoted     bool
	MatchedText string // the phrase that fired, for audit sampling
}

// screenDescription runs the B6a negative-constraint screen over one
// posting's description text.
func screenDescription(description string) ScreenResult {
	text := normalizeText(description)
	for _, phrase := range usOnlyDisqualifiers {
		if strings.Contains(text, phrase) {
			return ScreenResult{Demoted: true, MatchedText: phrase}
		}
	}
	for _, phrase := range usWorkAuthPhrases {
		idx := strings.Index(text, phrase)
		if idx < 0 {
			continue
		}
		rest := text[idx+len(phrase):]
		if len(rest) > canadaGuardWindow {
			rest = rest[:canadaGuardWindow]
		}
		if strings.Contains(rest, "canada") {
			continue // "...in the United States or Canada" - open to Canada.
		}
		return ScreenResult{Demoted: true, MatchedText: phrase}
	}
	return ScreenResult{}
}

func normalizeText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// classify is the eligibility classification path. It is the ONLY route
// by which a posting earns a badge class in the snapshot, and the B6a
// screen is a named step inside it, per the dispatch requirement.
//
// remote is the posting's derived remote flag; workMode is the stored
// work_mode string ("remote", "hybrid", "onsite", "" as stored).
// validatedCity is the B6-lite result from cities.go ("" when the
// posting's cities do not validate as Canadian).
func classify(countries []string, remote bool, workMode, description, validatedCity string) (class string, basis string, screen ScreenResult) {
	isRemote := remote || strings.EqualFold(workMode, "remote")
	hasCA := containsString(countries, "ca")

	switch {
	case !isRemote && (hasCA || validatedCity != ""):
		// Located in Canada. The B6a screen is NOT applied here: a
		// US-only phrase inside a posting physically located in Canada
		// is a data contradiction to count, not a reason to relabel a
		// located job as remote-unstated. The caller counts screen hits
		// on located postings separately (manifest field
		// screen_hits_located) via ScreenLocated.
		return ClassInCanada, "located_in_canada", ScreenResult{}
	case isRemote && hasCA:
		screen = screenDescription(description)
		if screen.Demoted {
			return ClassRemoteNotStated, "demoted_by_b6a_screen", screen
		}
		return ClassRemoteCanadaEligible, "applicant_locations_include_canada", ScreenResult{}
	case isRemote:
		return ClassRemoteNotStated, "no_applicant_location_restriction_found", ScreenResult{}
	default:
		// Not located in Canada and not remote: outside the slice.
		return "", "outside_slice", ScreenResult{}
	}
}

// ScreenLocated exposes the B6a screen for located-in-Canada postings so
// the exporter can count (never demote) phrase hits there.
func ScreenLocated(description string) ScreenResult {
	return screenDescription(description)
}
