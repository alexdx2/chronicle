package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

func observedNode(t *testing.T, g *Graph, rev int64, key string) *store.NodeRow {
	t.Helper()
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: key, Layer: "service", NodeType: "service", DomainKey: "orders", Name: key}, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNodeEvidence(key, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "a.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev}); err != nil {
		t.Fatal(err)
	}
	n, err := g.store.GetNodeByKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func liveDecisions(t *testing.T, g *Graph, nodeID int64) []store.EvidenceRow {
	t.Helper()
	evs, _ := g.store.ListEvidenceByNode(nodeID)
	var out []store.EvidenceRow
	for _, e := range evs {
		if e.SourceKind == CertifiedSourceKind && (e.EvidenceStatus == "valid" || e.EvidenceStatus == "revalidated") {
			out = append(out, e)
		}
	}
	return out
}

// One current decision per target: reject then certify ends certified, with a
// single live decision row; a different reviewer replaces the previous one.
func TestCertifyTarget_LatestDecisionWins(t *testing.T) {
	g, rev := certFixture(t)
	key := "service:service:orders:svc"
	n := observedNode(t, g, rev, key)

	if res, err := g.CertifyTarget("node", key, "rejected", "alice", "no", rev); err != nil || res.CertificationStatus != "rejected" {
		t.Fatalf("reject: %+v %v", res, err)
	}
	res, err := g.CertifyTarget("node", key, "certified", "bob", "yes", rev)
	if err != nil {
		t.Fatal(err)
	}
	if res.CertificationStatus != "certified" {
		t.Fatalf("reject then certify = %q, want certified", res.CertificationStatus)
	}
	if got := liveDecisions(t, g, n.NodeID); len(got) != 1 || got[0].EvidencePolarity != "positive" {
		t.Fatalf("live decisions after reject->certify: %+v", got)
	}
	// And back, by a third reviewer.
	if res, err := g.CertifyTarget("node", key, "rejected", "carol", "changed mind", rev); err != nil || res.CertificationStatus != "rejected" {
		t.Fatalf("certify then reject: %+v %v", res, err)
	}
	if got := liveDecisions(t, g, n.NodeID); len(got) != 1 || got[0].EvidencePolarity != "negative" {
		t.Fatalf("live decisions after certify->reject: %+v", got)
	}
	// Rows written by an older build can leave both polarities valid: the later wins.
	rows := []store.EvidenceRow{
		{EvidenceID: 1, SourceKind: "certified", EvidencePolarity: "negative", EvidenceStatus: "valid", ObservedAt: "2026-01-01T00:00:00Z"},
		{EvidenceID: 2, SourceKind: "certified", EvidencePolarity: "positive", EvidenceStatus: "valid", ObservedAt: "2026-01-02T00:00:00Z"},
		{EvidenceID: 3, SourceKind: "file", EvidencePolarity: "positive", EvidenceStatus: "valid", ExtractorID: "chronicle-ast", Confidence: 0.8},
	}
	if got := ComputeCertificationStatus(rows); got != "certified" {
		t.Fatalf("both polarities valid, later positive: %q", got)
	}
	rows[0].ObservedAt = "2026-01-03T00:00:00Z"
	if got := ComputeCertificationStatus(rows); got != "rejected" {
		t.Fatalf("both polarities valid, later negative: %q", got)
	}
}

// A certification is a label: it is not a non-derived observation, a stale row
// is not live, and a label never keeps an endpoint/edge/flow "owned".
func TestCertifiedRowIsNotObservation_Readers(t *testing.T) {
	cert := store.EvidenceRow{SourceKind: CertifiedSourceKind, EvidenceStatus: "valid", EvidencePolarity: "positive", ExtractorID: "mcp:certify"}
	if isNonDerivedLiveEvidence(cert) {
		t.Error("certified row counted as live non-derived evidence")
	}
	stale := store.EvidenceRow{SourceKind: "file", EvidenceStatus: "stale", EvidencePolarity: "positive", ExtractorID: "claude-code"}
	if isNonDerivedLiveEvidence(stale) {
		t.Error("stale row counted as live non-derived evidence")
	}
	live := store.EvidenceRow{SourceKind: "file", EvidenceStatus: "valid", EvidencePolarity: "positive", ExtractorID: "claude-code"}
	if !isNonDerivedLiveEvidence(live) {
		t.Error("a valid trace row must claim the flow")
	}

	g, rev := certFixture(t)
	a, b := "service:service:orders:a", "service:service:orders:b"
	for _, k := range []string{a, b} {
		observedNode(t, g, rev, k)
	}
	if _, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: a, ToNodeKey: b, EdgeType: "CALLS_SERVICE", DerivationKind: "hard", FromLayer: "service", ToLayer: "service"}, rev); err != nil {
		t.Fatal(err)
	}
	ek := validate.BuildEdgeKey(a, b, "CALLS_SERVICE")
	e, _ := g.store.GetEdgeByKey(ek)
	if _, err := g.AddEdgeEvidence(ek, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "a.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CertifyTarget("edge", ek, "certified", "alex", "ok", rev); err != nil {
		t.Fatal(err)
	}
	if !g.edgeHasLiveEvidence(e.EdgeID) {
		t.Fatal("observed edge has no live evidence")
	}
	// Now the observation goes stale: only the label is left.
	if _, _, _, err := g.store.MarkEvidenceStaleByFiles([]string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	if g.edgeHasLiveEvidence(e.EdgeID) {
		t.Error("a certification alone counts as live evidence of the edge")
	}
	// An endpoint whose only valid rows are a label has no evidence of its own.
	n, _ := g.store.GetNodeByKey(b)
	if _, err := g.store.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: n.NodeID, SourceKind: CertifiedSourceKind, ExtractorID: "mcp:certify",
		ExtractorVersion: "1", Locator: "certify", Confidence: 0.95, EvidencePolarity: "positive", AssertionKind: "decision", Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	g.store.MarkEvidenceStaleByFiles([]string{"a.go"})
	if g.endpointHasOwnEvidence(n.NodeID) {
		t.Error("a certification label makes an endpoint look declared by the domain")
	}
}

// A certification beside observations that were all refuted does not make the
// edge "not all rejected": the label is not an observation.
func TestEdgeEvidenceAllRejected_IgnoresCertification(t *testing.T) {
	g, rev := certFixture(t)
	a, b := "service:service:orders:a", "service:service:orders:b"
	for _, k := range []string{a, b} {
		observedNode(t, g, rev, k)
	}
	if _, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: a, ToNodeKey: b, EdgeType: "CALLS_SERVICE", DerivationKind: "hard", FromLayer: "service", ToLayer: "service"}, rev); err != nil {
		t.Fatal(err)
	}
	ek := validate.BuildEdgeKey(a, b, "CALLS_SERVICE")
	e, _ := g.store.GetEdgeByKey(ek)
	if _, err := g.AddEdgeEvidence(ek, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "a.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev, AssertionKind: "text_contains", Assertion: `{"substring":"x"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CertifyTarget("edge", ek, "certified", "alex", "ok", rev); err != nil {
		t.Fatal(err)
	}
	if err := g.store.Exec(`UPDATE graph_evidence SET verification_status='rejected' WHERE edge_id=? AND source_kind='file'`, e.EdgeID); err != nil {
		t.Fatal(err)
	}
	if !edgeEvidenceAllRejected(g.store, e.EdgeID) {
		t.Fatal("the observation was refuted; a certification label must not keep the edge from counting as all rejected")
	}
}
