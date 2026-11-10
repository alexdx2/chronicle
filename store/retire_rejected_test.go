package store

import (
	"fmt"
	"testing"
)

// A valid row that verification rejected asserts nothing: it must not keep an
// edge alive after the file that backed it was re-read and went stale.
func TestRetireUnbackedByFiles_RejectedRowIsNotLiveEvidence(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	add := func(line int, status, verification string) {
		t.Helper()
		if _, err := s.AddEvidence(EvidenceRow{
			TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "f.ts",
			LineStart: line, ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.8,
			AssertionKind: "text_contains", Metadata: "{}", ValidFromRevisionID: revID,
			EvidenceStatus: status, VerificationStatus: verification,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "stale", "verified") // the old content stated it
	add(2, "valid", "rejected") // the re-read restated it; the verifier refused
	if _, _, err := s.RetireUnbackedByFiles("dom", []string{"f.ts"}, revID); err != nil {
		t.Fatal(err)
	}
	var active int
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT active FROM graph_edges WHERE edge_id = %d`, edgeID), &active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Error("edge stays active on a rejected row alone")
	}
}

func addEdgeRow(t *testing.T, s *Store, edgeID int64, file string, line int, status, verification string) {
	t.Helper()
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: file,
		LineStart: line, ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.8,
		AssertionKind: "text_contains", Metadata: "{}", EvidenceStatus: status,
		VerificationStatus: verification,
	}); err != nil {
		t.Fatal(err)
	}
}

func edgeActive(t *testing.T, s *Store, edgeID int64) bool {
	t.Helper()
	var active int
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT active FROM graph_edges WHERE edge_id = %d`, edgeID), &active); err != nil {
		t.Fatal(err)
	}
	return active != 0
}

// P1: a row re-observed in place and rejected is valid on paper but dead.
func TestRetireUnbackedByFiles_InPlaceRejectedRowIsDead(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	addEdgeRow(t, s, edgeID, "f1.ts", 3, "stale", "verified")
	addEdgeRow(t, s, edgeID, "f2.ts", 0, "valid", "rejected") // re-read, restated, refuted
	if _, _, err := s.RetireUnbackedByFiles("dom", []string{"f2.ts"}, revID); err != nil {
		t.Fatal(err)
	}
	if edgeActive(t, s, edgeID) {
		t.Error("edge stays active on a stale row and an in-place rejected row")
	}
}

// P2: an edge that carries only a rejected row does not keep a node alive.
func TestRetireUnbackedByFiles_RejectedOnlyEdgeDoesNotBackANode(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, edgeID := seedNodesAndEdge(t, s, revID)
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: aID, SourceKind: "file", FilePath: "a.ts",
		LineStart: 1, ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.8,
		Metadata: "{}", EvidenceStatus: "stale", VerificationStatus: "verified",
	}); err != nil {
		t.Fatal(err)
	}
	addEdgeRow(t, s, edgeID, "b.ts", 1, "valid", "rejected")
	if _, _, err := s.RetireUnbackedByFiles("dom", []string{"a.ts"}, revID); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT status FROM graph_nodes WHERE node_id = %d`, aID), &status); err != nil {
		t.Fatal(err)
	}
	if status == "active" {
		t.Error("node stays active on an edge that carries only a rejected row")
	}
}
