package snapshot

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// A certification travels through export/import as a label: decision and
// reviewer are kept, the free-text reason never reaches graph.jsonl (it is
// committed to git), and the imported row still cannot act as proof.
func TestCertifiedRowsRoundTripAsLabel(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := testRegistry(t)
	g := graph.New(st, reg)
	rev, err := st.CreateRevision("orders", "", "sha1", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	obs, ghost := "service:service:orders:obs", "service:service:orders:ghost"
	for _, k := range []string{obs, ghost} {
		if _, err := g.UpsertNode(validate.NodeInput{NodeKey: k, Layer: "service", NodeType: "service", DomainKey: "orders", Name: strings.TrimPrefix(k, "service:service:orders:")}, rev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.AddNodeEvidence(obs, validate.EvidenceInput{SourceKind: "file", ExtractorID: "chronicle-ast", ExtractorVersion: "1", FilePath: "obs.go", LineStart: 1, Confidence: 0.85, Polarity: "positive", RevisionID: rev, AssertionKind: "text_contains", Assertion: `{"substring":"obs"}`}); err != nil {
		t.Fatal(err)
	}
	const secret = "SECRET-REASON-do-not-commit"
	if _, err := g.CertifyTarget("node", obs, "certified", "alice", secret, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CertifyTarget("node", ghost, "rejected", "bob", secret, rev); err != nil {
		t.Fatal(err)
	}
	snap, err := FromStore(st, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Encode(&buf, snap); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatal("the certification reason was written into graph.jsonl")
	}
	if !strings.Contains(buf.String(), "alice") || !strings.Contains(buf.String(), `"decision"`) {
		t.Fatal("the decision and reviewer must travel in the snapshot")
	}
	dec, _, err := Decode(bytes.NewReader(buf.Bytes()), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	g2, closer, err := Load(dec, reg, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	status := func(key string) string {
		n, err := g2.Store().GetNodeByKey(key)
		if err != nil {
			t.Fatal(err)
		}
		evs, _ := g2.Store().ListEvidenceByNode(n.NodeID)
		return graph.ComputeCertificationStatus(evs)
	}
	if got := status(obs); got != "certified" {
		t.Errorf("observed node after round trip: %q, want certified", got)
	}
	if got := status(ghost); got != "rejected" {
		t.Errorf("rejected node after round trip: %q, want rejected", got)
	}
	// Still a label after import: no observation row, no trust, no gap closed.
	n, _ := g2.Store().GetNodeByKey(ghost)
	if n.Status != "active" && n.Status != "stale" {
		t.Errorf("a rejected decision changed the node's state: %q", n.Status)
	}
	rep, err := g2.Store().EvidenceCoverageReport("orders")
	if err != nil {
		t.Fatal(err)
	}
	if rep.NodesWithoutEvidence != 1 {
		t.Errorf("NodesWithoutEvidence after import = %d, want 1 (the label closes no gap)", rep.NodesWithoutEvidence)
	}
	if rep.IncompleteEvidence != 0 {
		t.Errorf("imported certification rows count as incomplete evidence: %d", rep.IncompleteEvidence)
	}
}
