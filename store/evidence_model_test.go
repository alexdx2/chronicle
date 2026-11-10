package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func modelOf(t *testing.T, s *Store, nodeID int64) (model string, n int) {
	t.Helper()
	rows, err := s.ListEvidenceByNode(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		var md map[string]any
		_ = json.Unmarshal([]byte(r.Metadata), &md)
		if m, ok := md["model"].(string); ok {
			model = m
		}
	}
	return model, len(rows)
}

func scanEvidence(nodeID, rev int64, blob, md string) EvidenceRow {
	return EvidenceRow{
		TargetKind: "node", NodeID: nodeID, SourceKind: "file", FilePath: "a.ts", LineStart: 3,
		ExtractorID: "chronicle-scan", ExtractorVersion: "1.0", Confidence: 0.6,
		AssertionKind: "endpoint", Assertion: `{"name":"/a"}`, Metadata: md,
		ValidFromRevisionID: rev, BlobSHA: blob,
	}
}

// The model that last asserted a fact is the one the row names, not the one
// that first created the row.
func TestEvidence_ReobservedByAnotherModelNamesTheNewModel(t *testing.T) {
	src := openJournalTestStore(t)
	rev, _ := src.CreateRevision("dom", "", "sha1", "manual", "full", "{}")
	nodeID, err := src.UpsertNode(NodeRow{NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "a", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.AddEvidence(scanEvidence(nodeID, rev, "blob1", `{"model":"fake:fake"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := src.AddEvidence(scanEvidence(nodeID, rev, "blob2", `{"model":"fake:other"}`)); err != nil {
		t.Fatal(err)
	}
	if m, n := modelOf(t, src, nodeID); n != 1 || m != "fake:other" {
		t.Fatalf("live row: model %q (rows %d), want fake:other", m, n)
	}
	// The refresh is journaled: a replay lands on the same model.
	if _, err := src.FlushJournal(); err != nil {
		t.Fatal(err)
	}
	dst := openJournalTestStore(t)
	if _, err := dst.ReplayJournal(filepath.Join(src.Dir(), "events")); err != nil {
		t.Fatal(err)
	}
	dstID, err := dst.GetNodeIDByKey("code:module:dom:a")
	if err != nil {
		t.Fatal(err)
	}
	if m, n := modelOf(t, dst, dstID); n != 1 || m != "fake:other" {
		t.Fatalf("replayed row: model %q (rows %d), want fake:other", m, n)
	}
}

// A row written before metadata.model existed gets the model when the fact is
// next stated, even though its line has not moved.
func TestEvidence_PreexistingRowGetsModelOnReobservation(t *testing.T) {
	src := openJournalTestStore(t)
	rev, _ := src.CreateRevision("dom", "", "sha1", "manual", "full", "{}")
	nodeID, err := src.UpsertNode(NodeRow{NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "a", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.AddEvidence(scanEvidence(nodeID, rev, "blob1", "{}")); err != nil {
		t.Fatal(err)
	}
	if m, _ := modelOf(t, src, nodeID); m != "" {
		t.Fatalf("setup: model %q, want none", m)
	}
	if _, err := src.AddEvidence(scanEvidence(nodeID, rev, "blob1", `{"model":"fake:fake"}`)); err != nil {
		t.Fatal(err)
	}
	if m, n := modelOf(t, src, nodeID); n != 1 || m != "fake:fake" {
		t.Fatalf("live row: model %q (rows %d), want fake:fake", m, n)
	}
	// Re-observation with no model named (an MCP agent) leaves it alone.
	if _, err := src.AddEvidence(scanEvidence(nodeID, rev, "blob1", "{}")); err != nil {
		t.Fatal(err)
	}
	if m, _ := modelOf(t, src, nodeID); m != "fake:fake" {
		t.Fatalf("a re-observation naming no model erased it: %q", m)
	}
}
