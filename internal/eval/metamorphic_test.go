package eval

import (
	"strings"
	"testing"
)

// TestMetamorphicCountsAreConsistent checks that the stability and collision counts agree with each other. The suite
// reports every unstable case, so the unstable list must match the applicable pairs that did not stay the same.
func TestMetamorphicCountsAreConsistent(t *testing.T) {
	t.Parallel()
	m := runMetamorphic()
	families := seededFamilies()
	if m.Families != len(families) {
		t.Fatalf("Families = %d, want %d", m.Families, len(families))
	}
	if want := len(families) * (len(families) - 1) / 2; m.PairsChecked != want || m.CollisionsApp.Total != want || m.CollisionsAll.Total != want {
		t.Fatalf("distinct pairs = %d (app total %d, all total %d), want %d",
			m.PairsChecked, m.CollisionsApp.Total, m.CollisionsAll.Total, want)
	}

	var applicable, bothSame int
	for _, p := range m.Perturbations {
		applicable += p.Applicable
		bothSame += p.BothSame
	}
	if m.StableBoth.Total != applicable || m.StableBoth.Hits != bothSame {
		t.Fatalf("StableBoth = %+v, want %d of %d", m.StableBoth, bothSame, applicable)
	}
	for _, u := range m.Unstable {
		if strings.Contains(u, "empty fingerprint") {
			t.Fatalf("a recorded rendering produced an empty fingerprint: %s", u)
		}
	}
	if got, want := len(m.Unstable), applicable-bothSame; got != want {
		t.Fatalf("unstable cases listed = %d, want %d (applicable %d minus stable %d)", got, want, applicable, bothSame)
	}
}

// TestPerturbationApplicability checks that the line and timestamp rewrites reach every family, and that the path,
// address, and goroutine rewrites reach only the families whose output carries those values.
func TestPerturbationApplicability(t *testing.T) {
	t.Parallel()
	families := seededFamilies()
	for _, p := range perturbations() {
		var count int
		for _, f := range families {
			if p.applies(f) {
				count++
			}
		}
		switch p.name {
		case "line numbers shifted", "timestamp changed":
			if count != len(families) {
				t.Fatalf("%s applies to %d families, want all %d", p.name, count, len(families))
			}
		default:
			if count == 0 || count == len(families) {
				t.Fatalf("%s applies to %d families, want a strict subset of %d", p.name, count, len(families))
			}
		}
	}
}

// TestRecordedRenderingsAreFingerprinted checks that every recorded rendering yields non-empty fingerprints, so that
// stability and collision results are never read from empty values.
func TestRecordedRenderingsAreFingerprinted(t *testing.T) {
	t.Parallel()
	base := baseVariant(recordedRoot)
	for _, f := range seededFamilies() {
		app, all := fingerprints(f.render(base), base.root)
		if app == "" || all == "" {
			t.Fatalf("%s: empty fingerprint app=%q all=%q", f.label, app, all)
		}
	}
}
