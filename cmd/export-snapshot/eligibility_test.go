// Static-reviewed unit tests for the eligibility classifier and the
// B6a screen. NOT run in this build (no Go toolchain on the authoring
// VM - see CHANGES.md); they run in the fork's CI and in the first
// Actions cycle's test step.
package main

import "testing"

func TestClassifyLocatedInCanada(t *testing.T) {
	class, basis, _ := classify([]string{"ca"}, false, "hybrid", "A normal posting.", "Toronto")
	if class != ClassInCanada || basis != "located_in_canada" {
		t.Fatalf("got %q/%q, want in_canada/located_in_canada", class, basis)
	}
}

func TestClassifyRemoteEligible(t *testing.T) {
	class, _, _ := classify([]string{"ca", "us"}, true, "remote", "Work from anywhere in North America.", "")
	if class != ClassRemoteCanadaEligible {
		t.Fatalf("got %q, want remote_canada_eligible", class)
	}
}

func TestB6ADemotesUSOnlyResidence(t *testing.T) {
	class, basis, screen := classify([]string{"ca", "us"}, true, "remote",
		"Great role. Note: you must reside in the United States to be considered.", "")
	if class != ClassRemoteNotStated || basis != "demoted_by_b6a_screen" || !screen.Demoted {
		t.Fatalf("got %q/%q demoted=%v, want demotion", class, basis, screen.Demoted)
	}
}

func TestB6ADemotesW2Only(t *testing.T) {
	if s := screenDescription("This is a W2 only position, no corp-to-corp."); !s.Demoted {
		t.Fatal("w2 only should demote")
	}
}

func TestB6ACanadaGuardSavesUSOrCanada(t *testing.T) {
	if s := screenDescription("You must be authorized to work in the United States or Canada."); s.Demoted {
		t.Fatal("US-or-Canada authorization must NOT demote")
	}
}

func TestB6ANoInternationalCandidates(t *testing.T) {
	if s := screenDescription("No international candidates at this time."); !s.Demoted {
		t.Fatal("no international candidates should demote")
	}
}

func TestClassifyRemoteNotStatedByDefault(t *testing.T) {
	class, _, _ := classify([]string{"us", "gb"}, true, "remote", "Remote role, apply today.", "")
	if class != ClassRemoteNotStated {
		t.Fatalf("got %q, want remote_canada_not_stated", class)
	}
}

func TestClassifyOutsideSlice(t *testing.T) {
	class, _, _ := classify([]string{"us"}, false, "onsite", "Onsite in Austin.", "")
	if class != "" {
		t.Fatalf("got %q, want outside slice", class)
	}
}

func TestValidateCanadianCityRejectsConflictingCountry(t *testing.T) {
	// The Gate 0 failure mode: a Canadian-looking city name on a
	// posting whose structured geography is another country only.
	if city, _ := validateCanadianCity([]string{"London"}, "London, France", []string{"fr"}); city != "" {
		t.Fatalf("got %q, want reject", city)
	}
}

func TestValidateCanadianCityAcceptsReference(t *testing.T) {
	city, province := validateCanadianCity([]string{"Toronto"}, "Toronto, ON", []string{"ca"})
	if city != "Toronto" || province != "ON" {
		t.Fatalf("got %q/%q, want Toronto/ON", city, province)
	}
}
