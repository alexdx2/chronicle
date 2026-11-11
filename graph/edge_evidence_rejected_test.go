package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A row the verifier could not find in the source ("missing") refutes as much
// as one it rejected: an edge whose every row is either is rejected evidence.
func TestEdgeEvidenceAllRejected_CountsMissingAsRefuted(t *testing.T) {
	g, s, _ := setupTestGraph(t)
	rev, err := s.CreateRevision("testapp", "", "sha", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	node := func(key string) int64 {
		id, err := s.UpsertNode(store.NodeRow{NodeKey: key, Layer: "code", NodeType: "module", DomainKey: "testapp",
			Name: key, Status: "active", LastSeenRevisionID: rev, Metadata: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := node("code:module:testapp:a"), node("code:module:testapp:b")
	edgeID, err := s.UpsertEdge(store.EdgeRow{EdgeKey: "code:module:testapp:a->code:module:testapp:b:IMPORTS",
		FromNodeID: a, ToNodeID: b, EdgeType: "IMPORTS", DerivationKind: "hard", Active: true,
		LastSeenRevisionID: rev, Metadata: "{}", FromNodeKey: "code:module:testapp:a", ToNodeKey: "code:module:testapp:b"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(line int, verification string) {
		t.Helper()
		if _, err := s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: edgeID, SourceKind: "file",
			FilePath: "a.ts", LineStart: line, ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.8,
			Metadata: "{}", ValidFromRevisionID: rev, VerificationStatus: verification}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "rejected")
	add(2, "missing")
	if !edgeEvidenceAllRejected(g.store, edgeID) {
		t.Errorf("an edge whose rows are rejected and missing is not counted as refuted")
	}
	add(3, "verified")
	if edgeEvidenceAllRejected(g.store, edgeID) {
		t.Errorf("an edge with a verified row counts as refuted")
	}
}
