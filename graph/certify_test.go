package graph

import (
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

func certRow(kind, polarity, status, extractor string, conf float64) store.EvidenceRow {
	return store.EvidenceRow{SourceKind: kind, EvidencePolarity: polarity, EvidenceStatus: status, ExtractorID: extractor, Confidence: conf}
}

func TestComputeCertificationStatus_LabelRules(t *testing.T) {
	obs := certRow("file", "positive", "valid", "chronicle-ast", 0.85)
	cert := certRow("certified", "positive", "valid", "mcp:certify", 0.95)
	cases := []struct {
		name string
		ev   []store.EvidenceRow
		want string
	}{
		{"certified with observation", []store.EvidenceRow{obs, cert}, "certified"},
		{"certified alone is stale", []store.EvidenceRow{cert}, "certified_stale"},
		{"observation went stale", []store.EvidenceRow{certRow("file", "positive", "stale", "chronicle-ast", 0.85), cert}, "certified_stale"},
		{"observation refuted", []store.EvidenceRow{func() store.EvidenceRow { r := obs; r.VerificationStatus = "rejected"; return r }(), cert}, "certified_stale"},
		{"manual_resolution is not certification", []store.EvidenceRow{obs, certRow("manual_resolution", "positive", "valid", "chronicle-resolve-review", 0.85)}, "verified"},
		{"manual is not certification", []store.EvidenceRow{certRow("manual", "positive", "valid", "mcp:node_upsert", 0.95)}, "draft"},
		{"user_feedback positive is not certification", []store.EvidenceRow{certRow("user_feedback", "positive", "valid", "claude-code", 0.95)}, "draft"},
		{"strong negative non-certified is not a rejection", []store.EvidenceRow{obs, certRow("file", "negative", "valid", "claude-code", 0.95)}, "verified"},
		{"user_feedback negative is not a rejection", []store.EvidenceRow{obs, certRow("user_feedback", "negative", "valid", "claude-code", 0.95)}, "verified"},
		{"certified negative rejects", []store.EvidenceRow{obs, certRow("certified", "negative", "valid", "mcp:certify", 0.95)}, "rejected"},
		{"invalidated certified negative does not reject", []store.EvidenceRow{obs, certRow("certified", "negative", "invalidated", "mcp:certify", 0.95)}, "verified"},
	}
	for _, c := range cases {
		if got := ComputeCertificationStatus(c.ev); got != c.want {
			t.Errorf("%s: status = %q, want %q", c.name, got, c.want)
		}
	}
}

// A certification row must not move any number: neither confidence, the
// confidence cap, freshness, trust nor the derived status.
func TestComputeTrust_CertifiedRowsAreInert(t *testing.T) {
	llm := []store.EvidenceRow{{SourceKind: "file", EvidencePolarity: "positive", EvidenceStatus: "valid", ExtractorID: "chronicle-scan", Confidence: 0.6}}
	c0, f0, t0, s0 := ComputeTrust(llm)
	withPos := append(append([]store.EvidenceRow{}, llm...), certRow("certified", "positive", "valid", "mcp:certify", 0.95))
	withNeg := append(append([]store.EvidenceRow{}, llm...), certRow("certified", "negative", "valid", "mcp:certify", 0.95))
	for name, ev := range map[string][]store.EvidenceRow{"positive": withPos, "negative": withNeg} {
		c, f, tr, st := ComputeTrust(ev)
		if c != c0 || f != f0 || tr != t0 || st != s0 {
			t.Errorf("%s certification changed trust: (%v %v %v %q) -> (%v %v %v %q)", name, c0, f0, t0, s0, c, f, tr, st)
		}
	}
	if st := ComputeEdgeStatus(ExistenceEvidence(withNeg)); st != "active" {
		t.Errorf("negative certification deactivated the fact: status %q", st)
	}
	if t0 >= 0.90 {
		t.Fatalf("test premise broken: baseline trust %v", t0)
	}
}

func TestProofClass_CertifiedIsNotStructural(t *testing.T) {
	if got := ProofClass(certRow("certified", "positive", "valid", "mcp:certify", 0.95)); got != "model" {
		t.Fatalf("ProofClass(certified) = %q, want model", got)
	}
}

func certFixture(t *testing.T) (*Graph, int64) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	g := New(s, reg)
	rev, err := s.CreateRevision("orders", "", "sha1", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	return g, rev
}

func TestAddEvidenceRejectsCertifiedSourceKind(t *testing.T) {
	g, rev := certFixture(t)
	key := "service:service:orders:api"
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: key, Layer: "service", NodeType: "service", DomainKey: "orders", Name: "api"}, rev); err != nil {
		t.Fatal(err)
	}
	in := validate.EvidenceInput{SourceKind: "certified", ExtractorID: "claude-code", ExtractorVersion: "1", Locator: "x", Confidence: 0.95, Polarity: "positive", RevisionID: rev}
	if _, err := g.AddNodeEvidence(key, in); err == nil {
		t.Fatal("AddNodeEvidence accepted source_kind=certified")
	}
	if _, err := g.AddEdgeEvidence("a->b:CALLS_SERVICE", in); err == nil {
		t.Fatal("AddEdgeEvidence accepted source_kind=certified")
	}
	n, _ := g.store.GetNodeByKey(key)
	evs, _ := g.store.ListEvidenceByNode(n.NodeID)
	for _, e := range evs {
		if e.SourceKind == "certified" {
			t.Fatalf("a certified row was written: %+v", e)
		}
	}
}

// A negative certification is a label: the edge stays active and in impact
// results, trust is unchanged, and a certification on observed evidence reads
// "certified" until the observation goes away.
func TestCertifyIsLabelOnly(t *testing.T) {
	g, rev := certFixture(t)
	a, b := "service:service:orders:a", "service:service:orders:b"
	for _, k := range []string{a, b} {
		if _, err := g.UpsertNode(validate.NodeInput{NodeKey: k, Layer: "service", NodeType: "service", DomainKey: "orders", Name: k}, rev); err != nil {
			t.Fatal(err)
		}
	}
	_, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: a, ToNodeKey: b, EdgeType: "CALLS_SERVICE", DerivationKind: "hard", FromLayer: "service", ToLayer: "service"}, rev)
	if err != nil {
		t.Fatal(err)
	}
	getEdge := func() *store.EdgeRow {
		e, err := g.store.GetEdgeByKey(validate.BuildEdgeKey(a, b, "CALLS_SERVICE"))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e0 := getEdge()
	if _, err := g.AddEdgeEvidence(e0.EdgeKey, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "a.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev}); err != nil {
		t.Fatal(err)
	}
	before := getEdge()

	res, err := g.CertifyTarget("edge", e0.EdgeKey, "rejected", "alex", "no", rev)
	if err != nil {
		t.Fatal(err)
	}
	if res.CertificationStatus != "rejected" {
		t.Fatalf("status = %q", res.CertificationStatus)
	}
	after := getEdge()
	if !after.Active || after.TrustScore != before.TrustScore {
		t.Fatalf("rejection changed the fact: before %+v after %+v", before, after)
	}
	imp, err := g.QueryImpact(b, ImpactOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range imp.Impacts {
		if it.NodeKey == a {
			found = true
		}
	}
	if !found {
		t.Fatalf("rejected edge dropped from impact: %+v", imp)
	}

	res, err = g.CertifyTarget("edge", e0.EdgeKey, "certified", "alex", "yes", rev)
	if err != nil {
		t.Fatal(err)
	}
	if res.TrustScore != before.TrustScore {
		t.Fatalf("certified trust %v != %v", res.TrustScore, before.TrustScore)
	}
}

// Certification must not outlive its target's evidence: a certified node that
// a scan no longer sees is retired by the stale sweep (certified rows are not
// importer-owned), and its label is then not "certified".
func TestCertifiedNodeIsRetiredAndLabelGoesStale(t *testing.T) {
	g, rev := certFixture(t)
	key := "service:service:orders:gone"
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: key, Layer: "service", NodeType: "service", DomainKey: "orders", Name: "gone"}, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNodeEvidence(key, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "gone.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev}); err != nil {
		t.Fatal(err)
	}
	if res, err := g.CertifyTarget("node", key, "certified", "alex", "ok", rev); err != nil || res.CertificationStatus != "certified" {
		t.Fatalf("certify: %+v %v", res, err)
	}
	rev2, err := g.store.CreateRevision("orders", "", "sha2", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.MarkStaleNodes("orders", rev2); err != nil {
		t.Fatal(err)
	}
	n, _ := g.store.GetNodeByKey(key)
	if n.Status == "active" {
		t.Fatalf("certified node survived the stale sweep: status %q", n.Status)
	}
	evs, _ := g.store.ListEvidenceByNode(n.NodeID)
	if got := ComputeCertificationStatus(evs); got == "certified" {
		t.Fatalf("certification outlived the node's evidence: %q", got)
	}
}
