package viewmodel

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// The provenance line follows the trust model's vocabulary (Task 10).

func TestProvenance_RejectedOnly(t *testing.T) {
	e := VEdge{Kind: "CALLS_SERVICE", Derivation: "linked", Confidence: 0.1, Trust: 0.1, EvidenceCount: 0, EvidenceRejected: 1}
	if got := edgeProvenanceText(&e); got != "evidence rejected" {
		t.Errorf("edge = %q, want evidence rejected", got)
	}
	n := VNode{Type: "model", Layer: "data", Confidence: 0.1, Trust: 0.1, EvidenceRejected: 1, EvidenceRef: "schema.prisma"}
	if got := nodeProvenanceText(&n); got != "evidence rejected" {
		t.Errorf("node = %q, want evidence rejected", got)
	}
}

func TestProvenance_DeclaredInfra(t *testing.T) {
	n := VNode{Type: "broker", Layer: "infra", Status: "stale", Confidence: 0, Trust: 0}
	if got := nodeProvenanceText(&n); got != "declared" {
		t.Errorf("manifest broker = %q, want declared", got)
	}
	x := VNode{Type: "external_system", Layer: "service", Confidence: 0.9, Trust: 0.9}
	if got := nodeProvenanceText(&x); got != "declared" {
		t.Errorf("external system = %q, want declared", got)
	}
	// With an observation behind it, infra is an ordinary card.
	seen := VNode{Type: "broker", Layer: "infra", Confidence: 0.9, Trust: 0.9, EvidenceCount: 1}
	if got := nodeProvenanceText(&seen); got != "" {
		t.Errorf("observed broker = %q, want silence", got)
	}
}

func TestProvenance_DerivedEdgeSilentOnCount(t *testing.T) {
	e := VEdge{Kind: "CALLS_ENDPOINT", Derivation: "linked", Confidence: 0.8, Trust: 0.8}
	if got := edgeProvenanceText(&e); got != "derived" {
		t.Errorf("linked edge without rows = %q, want derived", got)
	}
	inf := VEdge{Kind: "REQUIRES", Derivation: "inferred", Confidence: 0.9, Trust: 0.9}
	if got := edgeProvenanceText(&inf); got != "inferred" {
		t.Errorf("inferred edge = %q, want inferred (no 'no evidence')", got)
	}
	flow := VNode{Type: "use_case", Layer: "flow", Confidence: 0.9, Trust: 0.9}
	if got := nodeProvenanceText(&flow); got != "derived" {
		t.Errorf("derived flow node = %q, want derived", got)
	}
}

func TestProvenance_UnverifiedStructuralSilent(t *testing.T) {
	n := VNode{Type: "provider", Layer: "code", Confidence: 0.6, Trust: 0.6, EvidenceCount: 1, EvidenceRef: "a.ts:3"}
	if got := nodeProvenanceText(&n); got != "" {
		t.Errorf("0.6 structural card = %q, want silence", got)
	}
	e := VEdge{Kind: "INJECTS", Derivation: "hard", Confidence: 0.6, Trust: 0.6, EvidenceCount: 1}
	if got := edgeProvenanceText(&e); got != "" {
		t.Errorf("0.6 hard edge = %q, want silence", got)
	}
}

func TestProvenance_BarIsHalf(t *testing.T) {
	n := VNode{Type: "provider", Layer: "code", Confidence: 0.45, Trust: 0.45, EvidenceCount: 1}
	if got := nodeProvenanceText(&n); got != "confidence 45%" {
		t.Errorf("= %q", got)
	}
	zero := VEdge{Kind: "CALLS_SERVICE", Derivation: "linked", Confidence: 0, Trust: 0, EvidenceCount: 1}
	if got := edgeProvenanceText(&zero); got != "confidence 0%" {
		t.Errorf("= %q", got)
	}
	hard := VNode{Type: "provider", Layer: "code", Confidence: 0.9, Trust: 0.9, EvidenceRef: "a.ts"}
	if got := nodeProvenanceText(&hard); got != "no evidence" {
		t.Errorf("code card with file and no row = %q, want no evidence", got)
	}
}

// A component with no evidence row of its own is proven by the CONTAINS row
// that put it in its module: the card is not "no evidence".
func TestProvenance_ContainsEvidenceCountsForMember(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:module:d:api/src/app.module", "code", "module", "app.module", "api/src/app.module.ts")
	f.node("code:provider:d:api/src/foo", "code", "provider", "foo", "api/src/foo.ts")
	f.edge("code:module:d:api/src/app.module", "code:provider:d:api/src/foo", "CONTAINS")
	eid := f.edgeID("code:module:d:api/src/app.module->code:provider:d:api/src/foo:CONTAINS")
	for _, line := range []int{4, 9} {
		if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: eid, SourceKind: "file", FilePath: "api/src/app.module.ts", LineStart: line,
			ExtractorID: "ts", ExtractorVersion: "1", Confidence: 0.9, EvidenceStatus: "valid", EvidencePolarity: "positive", Metadata: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := BuildPreset(f.st, "c3", "d", "api")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range v.Nodes {
		if n.Key == "code:provider:d:api/src/foo" {
			if n.EvidenceCount != 2 || n.Signal != "" {
				t.Errorf("member provenance: count=%d signal=%q (want 2, '')", n.EvidenceCount, n.Signal)
			}
			return
		}
	}
	t.Fatal("provider not in view")
}

// The rejected rows of an edge reach the arrow and its signal.
func TestProvenance_RejectedRowsReachTheArrow(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("service:service:d:b", "service", "service", "b", "b/package.json")
	f.node("code:provider:d:a/src/client", "code", "provider", "client", "a/src/client.ts")
	f.edge("code:provider:d:a/src/client", "service:service:d:b", "CALLS_SERVICE")
	eid := f.edgeID("code:provider:d:a/src/client->service:service:d:b:CALLS_SERVICE")
	if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: eid, SourceKind: "file", FilePath: "a/src/client.ts",
		ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.1, EvidenceStatus: "valid", EvidencePolarity: "positive",
		VerificationStatus: "rejected", Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range v.Edges {
		if e.Kind == "CALLS_SERVICE" {
			if e.EvidenceCount != 0 || e.EvidenceRejected != 1 || e.Signal != "evidence rejected" {
				t.Errorf("arrow: count=%d rejected=%d signal=%q", e.EvidenceCount, e.EvidenceRejected, e.Signal)
			}
			return
		}
	}
	t.Fatal("no CALLS_SERVICE arrow")
}

// foldParts folds n component edges into one arrow the way BuildView does.
func foldParts(proofs ...EdgeProof) VEdge {
	ve := VEdge{From: "a", To: "b", Kind: "CALLS_SERVICE", Transport: "http"}
	for _, p := range proofs {
		ve.Weight++
		addEdgeProvenance(&ve, &store.EdgeRow{Confidence: 0.65, TrustScore: 0.65, DerivationKind: "hard"}, store.EvidenceSummary{Count: 1}, p, partKey{})
	}
	finishFoldedArrow(&ve)
	ve.Signal = edgeProvenanceText(&ve)
	return ve
}

func repeatProof(p EdgeProof, n int) []EdgeProof {
	out := make([]EdgeProof, n)
	for i := range out {
		out[i] = p
	}
	return out
}

func TestFoldedArrow_CountsAlwaysPresent(t *testing.T) {
	ve := foldParts(append(repeatProof(ProofStructural, 6), repeatProof(ProofAsserted, 4)...)...)
	if ve.Parts != 10 || ve.Confirmed != 6 || ve.Unconfirmed != 4 || ve.Derived != 0 {
		t.Fatalf("counts = %d/%d/%d/%d", ve.Parts, ve.Confirmed, ve.Unconfirmed, ve.Derived)
	}
	if ve.Signal != "" {
		t.Errorf("Signal = %q, want none (4 of 10 is not most)", ve.Signal)
	}
	if ve.Trust != 0 || ve.Confidence != 0 {
		t.Errorf("folded arrow keeps trust %v confidence %v", ve.Trust, ve.Confidence)
	}
	v := &View{Nodes: []VNode{{Key: "a", Name: "a"}, {Key: "b", Name: "b"}}, Edges: []VEdge{ve}}
	for name, out := range map[string]string{"text": RenderText(v), "mermaid": RenderMermaid(v)} {
		if !strings.Contains(out, "6 confirmed, 4 unconfirmed") {
			t.Errorf("%s lacks the counts:\n%s", name, out)
		}
	}
	if arrowWeak(&ve) {
		t.Error("6 of 10 confirmed must not be dashed")
	}
}

func TestFoldedArrow_MostlyUnconfirmedIsSignalled(t *testing.T) {
	ve := foldParts(append(repeatProof(ProofStructural, 3), repeatProof(ProofTokenMatch, 7)...)...)
	if ve.Signal != "7 of 10 unconfirmed" {
		t.Errorf("Signal = %q", ve.Signal)
	}
	if !arrowWeak(&ve) {
		t.Error("7 of 10 unconfirmed must be dashed")
	}
}

func TestFoldedArrow_AssertedPartsAreNotConfirmed(t *testing.T) {
	ve := foldParts(repeatProof(ProofAsserted, 10)...)
	if ve.Confirmed != 0 || ve.Unconfirmed != 10 {
		t.Errorf("confirmed %d unconfirmed %d", ve.Confirmed, ve.Unconfirmed)
	}
}

func TestFoldedArrow_DerivedIsNotUnconfirmed(t *testing.T) {
	ve := foldParts(append(repeatProof(ProofDerived, 8), repeatProof(ProofStructural, 2)...)...)
	if ve.Derived != 8 || ve.Unconfirmed != 0 || ve.Signal != "" {
		t.Errorf("derived %d unconfirmed %d signal %q", ve.Derived, ve.Unconfirmed, ve.Signal)
	}
}

func TestSingleArrow_HasParts1(t *testing.T) {
	ve := foldParts(ProofStructural)
	if ve.Parts != 1 || ve.Confirmed != 1 || ve.Trust != 0.65 || ve.Confidence != 0.65 {
		t.Errorf("single arrow = %+v", ve)
	}
	b, _ := json.Marshal(ve)
	if !strings.Contains(string(b), `"parts":1`) {
		t.Errorf("json lacks parts: %s", b)
	}
	z := VEdge{}
	b, _ = json.Marshal(z)
	for _, k := range []string{`"parts":0`, `"confirmed":0`, `"unconfirmed":0`, `"derived":0`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("json lacks %s: %s", k, b)
		}
	}
}

// foldWithDerivation is foldParts whose weakest part is inferred.
func foldWithDerivation(proofs []EdgeProof, deriv string) VEdge {
	ve := VEdge{From: "a", To: "b", Kind: "CALLS_SERVICE", Transport: "http"}
	for i, p := range proofs {
		ve.Weight++
		d := "hard"
		if i == 0 {
			d = deriv
		}
		addEdgeProvenance(&ve, &store.EdgeRow{Confidence: 0.9, TrustScore: 0.9, DerivationKind: d}, store.EvidenceSummary{Count: 1}, p, partKey{})
	}
	finishFoldedArrow(&ve)
	ve.Signal = edgeProvenanceText(&ve)
	return ve
}

func TestFoldedArrow_WeakestDerivationNeverSignals(t *testing.T) {
	ve := foldWithDerivation(append(repeatProof(ProofStructural, 194), ProofStructural), "inferred")
	if ve.Signal != "" || arrowWeak(&ve) {
		t.Errorf("195 structural parts, one inferred: signal %q weak %v", ve.Signal, arrowWeak(&ve))
	}
}

func TestFoldedArrow_AllDerivedIsSignalledAndDashed(t *testing.T) {
	ve := foldParts(repeatProof(ProofDerived, 4)...)
	if ve.Signal != "derived" || !arrowWeak(&ve) {
		t.Errorf("signal %q weak %v", ve.Signal, arrowWeak(&ve))
	}
}

// A covered CALLS_SERVICE twin is not a part of its own: two endpoint calls
// plus their twin are two parts, and the structural twin confirms the part
// it covers.
func TestFoldedArrow_CoveredTwinFoldsIntoItsCall(t *testing.T) {
	st, aCompKey, aSvcKey, bSvcKey, bEp1Key, _, _, _ := synthForeignStore(t)
	ev := func(edgeKey, extractor string) {
		e, err := st.GetEdgeByKey(edgeKey)
		if err != nil || e == nil {
			t.Fatalf("edge %s: %v", edgeKey, err)
		}
		if _, err := st.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: e.EdgeID, SourceKind: "file", FilePath: "a-svc/src/a-comp.ts", LineStart: 1,
			ExtractorID: extractor, ExtractorVersion: "1", Confidence: 0.65, EvidenceStatus: "valid", EvidencePolarity: "positive",
			VerificationStatus: "unverified", Metadata: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	ev(aCompKey+"->"+bSvcKey+":CALLS_SERVICE", "chronicle-ast")   // structural twin
	ev(aCompKey+"->"+bEp1Key+":CALLS_ENDPOINT", "chronicle-scan") // asserted call
	v, err := BuildPreset(st, "c2", "A", "")
	if err != nil {
		t.Fatal(err)
	}
	call := findEdge(v, aSvcKey, bSvcKey, "CALLS_SERVICE")
	if call == nil {
		t.Fatalf("no arrow; edges=%+v", v.Edges)
	}
	if call.Parts != call.Weight || call.Weight != 2 {
		t.Errorf("parts %d weight %d, want 2 and 2", call.Parts, call.Weight)
	}
	if call.Confirmed+call.Unconfirmed+call.Derived != call.Parts {
		t.Errorf("counts %d+%d+%d do not sum to %d", call.Confirmed, call.Unconfirmed, call.Derived, call.Parts)
	}
	// The other endpoint call has no row at all and is a hard fact: since the
	// final fix an evidence-less hard edge is unconfirmed, not derived.
	if call.Confirmed != 1 || call.Derived != 0 || call.Unconfirmed != 1 {
		t.Errorf("confirmed %d unconfirmed %d derived %d, want 1/1/0 (the structural twin confirms the call it covers; the row-less call is unconfirmed)", call.Confirmed, call.Unconfirmed, call.Derived)
	}
}

// A collapsed service card carries the provenance line of its own node.
func TestProvenance_ServiceGroupCarriesItsSignal(t *testing.T) {
	f := newPRFixture(t)
	a := f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("service:service:d:b", "service", "service", "b", "b/package.json")
	f.node("code:provider:d:a/src/client", "code", "provider", "client", "a/src/client.ts")
	f.edge("code:provider:d:a/src/client", "service:service:d:b", "CALLS_SERVICE")
	f.proven("service:service:d:b")
	if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: a, SourceKind: "file", FilePath: "a/package.json",
		ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.1, EvidenceStatus: "valid", EvidencePolarity: "positive",
		VerificationStatus: "rejected", Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, g := range v.Groups {
		got[g.Key] = g.Signal
	}
	if !strings.HasSuffix(got["service:service:d:a"], "evidence rejected") {
		t.Errorf("service a signal = %q, want ...evidence rejected (groups: %v)", got["service:service:d:a"], got)
	}
	if got["service:service:d:b"] != "" {
		t.Errorf("healthy service b signal = %q, want empty", got["service:service:d:b"])
	}
	if txt := RenderText(v); !strings.Contains(txt, "evidence rejected") {
		t.Errorf("text render lacks the group signal:\n%s", txt)
	}
}
