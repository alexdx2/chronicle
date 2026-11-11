package viewmodel

import (
	"fmt"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func row(extractor, verification, kind string) store.EvidenceRow {
	return store.EvidenceRow{TargetKind: "edge", SourceKind: "file", ExtractorID: extractor,
		VerificationStatus: verification, AssertionKind: kind,
		EvidenceStatus: "valid", EvidencePolarity: "positive", Confidence: 0.65}
}

func TestProofOf_VerifiedTextContainsIsTokenMatch(t *testing.T) {
	got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "verified", "text_contains")})
	if got != ProofTokenMatch {
		t.Fatalf("got %s want token_match", got)
	}
	// a verified row of another kind is structural proof
	if got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "verified", "file_exists")}); got != ProofStructural {
		t.Fatalf("got %s want structural", got)
	}
}

// Trust would be 0.65 (>= 0.5): still not confirmed.
func TestProofOf_UnverifiedModelRowIsAsserted(t *testing.T) {
	got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "unverified", "text_contains")})
	if got != ProofAsserted {
		t.Fatalf("got %s want asserted", got)
	}
	// signal rows are neither confirmed nor unconfirmed
	if got := ProofOf([]store.EvidenceRow{row("churn-git", "unverified", "")}); got != ProofDerived {
		t.Fatalf("signal row: got %s want derived", got)
	}
}

func TestProofOf_ASTRowIsStructural(t *testing.T) {
	got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "unverified", ""), row("chronicle-ast", "unverified", "")})
	if got != ProofStructural {
		t.Fatalf("got %s want structural", got)
	}
}

func TestProofOf_RejectedOnly(t *testing.T) {
	got := ProofOf([]store.EvidenceRow{row("chronicle-ast", "rejected", ""), row("chronicle-scan", "missing", "")})
	if got != ProofRejected {
		t.Fatalf("got %s want rejected", got)
	}
	if got := ProofOf(nil); got != ProofDerived {
		t.Fatalf("no rows: got %s want derived", got)
	}
}

func TestGate_CountsFactsHiddenByBudgetAndFolding(t *testing.T) {
	f := newPRFixture(t)
	const nsvc = 25
	keys := make([]string, nsvc)
	for i := range keys {
		keys[i] = fmt.Sprintf("service:service:d:s%02d", i)
		f.node(keys[i], "service", "service", fmt.Sprintf("s%02d", i), "")
	}
	// 80 providers owned by s00 overfill the c3 card budget (60), so the
	// budget really hides cards.
	for i := 0; i < 80; i++ {
		f.node(fmt.Sprintf("code:provider:d:s00/src/p%02d", i), "code", "provider", fmt.Sprintf("p%02d", i), fmt.Sprintf("s00/src/p%02d.ts", i))
	}
	n := 0
	for k := 1; k <= 4; k++ {
		for i := 0; i < nsvc; i++ {
			f.edge(keys[i], keys[(i+k)%nsvc], "CALLS_SERVICE")
			eid := f.edgeID(keys[i] + "->" + keys[(i+k)%nsvc] + ":CALLS_SERVICE")
			ex, ver := "chronicle-ast", "unverified"
			if n%5 >= 3 { // 40 of 100
				ex = "chronicle-scan"
			}
			if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: eid, SourceKind: "file", FilePath: "x.ts", LineStart: n + 1,
				ExtractorID: ex, ExtractorVersion: "1", Confidence: 0.65, EvidenceStatus: "valid", EvidencePolarity: "positive",
				VerificationStatus: ver, Metadata: "{}"}); err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	for _, preset := range []string{"c2", "services", "c1", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		want := FactQuality{Edges: 100, Structural: 60, Asserted: 40}
		if v.Quality != want {
			t.Fatalf("%s: quality %+v want %+v", preset, v.Quality, want)
		}
		if s := v.Quality.UnconfirmedShare(); s != 0.40 {
			t.Fatalf("%s: share %v want 0.40", preset, s)
		}
		if preset == "c3" && hiddenCount(v, reasonBudget) == 0 {
			t.Fatalf("c3: the budget hid no card, the test proves nothing")
		}
		if preset == "c1" && len(v.Edges) >= 100 {
			t.Fatalf("c1 folds services into one box, drew %d arrows", len(v.Edges))
		}
	}
}

func TestGate_NoFactsPasses(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "")
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Quality != (FactQuality{}) || v.Quality.UnconfirmedShare() != 0 {
		t.Fatalf("empty view: %+v", v.Quality)
	}
}

func TestProofOf_RejectedBeatsDerivedAndStale(t *testing.T) {
	// rejected + derived beside it → rejected
	if got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "rejected", ""), row("chronicle:system", "unverified", "")}); got != ProofRejected {
		t.Fatalf("rejected+derived: got %s want rejected", got)
	}
	// model rows that are all stale → asserted (unconfirmed), not derived
	stale := row("chronicle-scan", "unverified", "")
	stale.EvidenceStatus = "stale"
	if got := ProofOf([]store.EvidenceRow{stale}); got != ProofAsserted {
		t.Fatalf("stale model: got %s want asserted", got)
	}
	// verified by a kind other than text_contains → structural
	if got := ProofOf([]store.EvidenceRow{row("chronicle-scan", "verified", "import_specifier")}); got != ProofStructural {
		t.Fatalf("import_specifier: got %s want structural", got)
	}
	// structural beside a rejected row stays structural
	if got := ProofOf([]store.EvidenceRow{row("chronicle-ast", "unverified", ""), row("chronicle-scan", "rejected", "")}); got != ProofStructural {
		t.Fatalf("structural+rejected: got %s want structural", got)
	}
}
