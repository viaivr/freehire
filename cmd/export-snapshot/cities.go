// B6-lite Canada city validation, exporter side.
//
// Full B6 (pack research, code strip section 5) checks derived cities
// against a Statistics Canada city-plus-province reference at export.
// This file ships the launch subset: a curated reference of major
// Canadian employment centres (city -> province), plus a conflict rule.
// A posting anchors a city hub only when:
//   - one of its derived cities is in this reference (or is confirmed by
//     a province token in its raw location string), AND
//   - its structured countries carry "ca" or are empty (a conflicting
//     non-CA country with no "ca" is a reject, counted in the manifest).
//
// Remote postings never anchor a city hub (code strip B6): they anchor
// the Canada-wide hub. Postings that fail validation still publish on
// their job page and role hub; they are counted, not deleted.
//
// DEVIATION, recorded: the full StatCan geography list is B6 proper and
// lands with the frontend slice; this curated list covers the centres
// Gate 0 measured (Toronto, Vancouver, Montreal lead the slice) and is
// deliberately small so every entry is hand-verifiable.
package main

import "strings"

// canadianCities maps a normalized city name to its province code.
var canadianCities = map[string]string{
	"toronto": "ON", "mississauga": "ON", "brampton": "ON", "hamilton": "ON",
	"markham": "ON", "vaughan": "ON", "kitchener": "ON", "waterloo": "ON",
	"london": "ON", "ottawa": "ON", "windsor": "ON", "oakville": "ON",
	"burlington": "ON", "guelph": "ON", "kingston": "ON", "oshawa": "ON",
	"barrie": "ON", "richmond hill": "ON", "scarborough": "ON",
	"vancouver": "BC", "surrey": "BC", "burnaby": "BC", "richmond": "BC",
	"coquitlam": "BC", "victoria": "BC", "kelowna": "BC", "langley": "BC",
	"abbotsford": "BC",
	"montreal":   "QC", "laval": "QC", "longueuil": "QC", "gatineau": "QC",
	"quebec city": "QC", "sherbrooke": "QC", "trois-rivieres": "QC",
	"calgary": "AB", "edmonton": "AB",
	"winnipeg":  "MB",
	"saskatoon": "SK", "regina": "SK",
	"halifax":     "NS",
	"fredericton": "NB", "moncton": "NB", "saint john": "NB",
	"charlottetown": "PE",
	"st. john's":    "NL", "st john's": "NL",
	"whitehorse": "YT", "yellowknife": "NT",
}

// provinceTokens are accepted province confirmations inside a raw
// location string, as full names and codes.
var provinceTokens = []string{
	"ontario", "british columbia", "quebec", "alberta", "manitoba",
	"saskatchewan", "nova scotia", "new brunswick", "prince edward island",
	"newfoundland", "yukon", "northwest territories", "nunavut",
}

// validateCanadianCity returns the validated city (as stored in the
// posting's cities list) and province, or ("","") when validation
// fails. location is the raw location string, countries the structured
// country codes.
func validateCanadianCity(cities []string, location string, countries []string) (string, string) {
	hasCA := containsString(countries, "ca")
	if len(countries) > 0 && !hasCA {
		// Structured geography says another country and not Canada:
		// a Canadian-looking city name here is the Caen/Austin failure
		// mode Gate 0 saw. Reject.
		return "", ""
	}
	locLower := strings.ToLower(location)
	for _, raw := range cities {
		name := strings.ToLower(strings.TrimSpace(raw))
		if province, ok := canadianCities[name]; ok {
			return raw, province
		}
		// A city outside the curated list can still validate when the
		// raw location string itself names a Canadian province beside
		// it (the employer's own text is the evidence).
		if name != "" && strings.Contains(locLower, name) && hasProvinceToken(locLower) {
			return raw, ""
		}
	}
	return "", ""
}

func hasProvinceToken(locLower string) bool {
	for _, token := range provinceTokens {
		if strings.Contains(locLower, token) {
			return true
		}
	}
	// Two-letter codes are matched as standalone words to avoid
	// substring accidents ("on" inside "London" is the classic one,
	// and London is already in the reference above).
	for _, field := range strings.FieldsFunc(locLower, func(r rune) bool {
		return r == ',' || r == ' ' || r == '(' || r == ')'
	}) {
		switch field {
		case "on", "bc", "qc", "ab", "mb", "sk", "ns", "nb", "pe", "nl", "yt", "nt", "nu":
			return true
		}
	}
	return false
}

// citySlug is the URL key for a validated city ("Quebec City" ->
// "quebec-city"). Kept identical in spirit to the company_slug style
// upstream: lowercase, spaces and periods folded to hyphens.
func citySlug(city string) string {
	s := strings.ToLower(strings.TrimSpace(city))
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, "'", "")
	return strings.Join(strings.Fields(s), "-")
}
