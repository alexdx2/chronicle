package store

import (
	"fmt"
	"testing"
)

// certRowFor adds a certification label (source_kind certified) the way
// graph.CertifyTarget writes it: no file, a human decision.
func certRowFor(t *testing.T, s *Store, kind string, id int64, polarity string) {
	t.Helper()
	row := EvidenceRow{
		SourceKind: CertifiedSourceKind, ExtractorID: "mcp:certify", ExtractorVersion: "1.0",
		Locator: "certify", Confidence: 0.95, EvidencePolarity: polarity, AssertionKind: "decision",
		Assertion: `{"decision":"certified","reviewer":"alex"}`, Metadata: `{"no_locator_reason":"human_certification"}`,
	}
	row.TargetKind = kind
	if kind == "node" {
		row.NodeID = id
	} else {
		row.EdgeID = id
	}
	if _, err := s.AddEvidence(row); err != nil {
		t.Fatal(err)
	}
}

func nodeStatusOf(t *testing.T, s *Store, id int64) string {
	t.Helper()
	var st string
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT status FROM graph_nodes WHERE node_id = %d`, id), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// An edge stated in a.ts and certified: when a.ts is re-read without it, the
// certification must not keep the edge alive.
func TestRetireUnbackedByFiles_CertifiedRowDoesNotBackEdge(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	addEdgeRow(t, s, edgeID, "a.ts", 1, "stale", "")
	certRowFor(t, s, "edge", edgeID, "positive")
	edges, _, err := s.RetireUnbackedByFiles("dom", []string{"a.ts"}, revID)
	if err != nil {
		t.Fatal(err)
	}
	if edges != 1 || edgeActive(t, s, edgeID) {
		t.Fatalf("certified-only edge survived the re-read: retired=%d active=%v", edges, edgeActive(t, s, edgeID))
	}
}

// A node whose only own row is a certification, and whose only active edge is
// backed by a certification alone, is retired with its file.
func TestRetireUnbackedByFiles_CertifiedRowsDoNotBackNode(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, edgeID := seedNodesAndEdge(t, s, revID)
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: aID, SourceKind: "file", FilePath: "a.ts", LineStart: 1,
		ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.8, Metadata: "{}", EvidenceStatus: "stale",
	}); err != nil {
		t.Fatal(err)
	}
	certRowFor(t, s, "node", aID, "positive")
	certRowFor(t, s, "edge", edgeID, "positive") // the only row on the edge
	if _, _, err := s.RetireUnbackedByFiles("dom", []string{"a.ts"}, revID); err != nil {
		t.Fatal(err)
	}
	if st := nodeStatusOf(t, s, aID); st == "active" {
		t.Fatalf("node stays active on certification rows alone (status %q)", st)
	}
}

func TestGetEdgesWithNoValidEvidence_CertifiedRowIsNotEvidence(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	addEdgeRow(t, s, edgeID, "a.ts", 1, "stale", "")
	certRowFor(t, s, "edge", edgeID, "positive")
	got, err := s.GetEdgesWithNoValidEvidence("dom")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].EdgeID != edgeID {
		t.Fatalf("edge with a stale observation and a certification: got %+v, want it listed", got)
	}
}

func TestRetiredNodeIDs_CertifiedRowDoesNotKeepNodeStanding(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, _ := seedNodesAndEdge(t, s, revID)
	if err := s.SetNodeStatus(aID, "stale"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE graph_edges SET active = 0`); err != nil {
		t.Fatal(err)
	}
	certRowFor(t, s, "node", aID, "positive")
	got, err := s.RetiredNodeIDs("dom")
	if err != nil {
		t.Fatal(err)
	}
	if !got[aID] {
		t.Fatalf("a stale node whose only row is a certification must be retired: %v", got)
	}
}

func TestEvidenceCoverageAndSummaries_CertifiedRowIsNotEvidence(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, edgeID := seedNodesAndEdge(t, s, revID)
	before, err := s.EvidenceCoverageReport("dom")
	if err != nil {
		t.Fatal(err)
	}
	if before.NodesWithoutEvidence != 2 || before.EdgesWithoutEvidence != 1 {
		t.Fatalf("setup: %+v", before)
	}
	certRowFor(t, s, "node", aID, "positive")
	certRowFor(t, s, "edge", edgeID, "positive")
	after, err := s.EvidenceCoverageReport("dom")
	if err != nil {
		t.Fatal(err)
	}
	if after.NodesWithoutEvidence != 2 || after.EdgesWithoutEvidence != 1 {
		t.Fatalf("certifying cleared the evidence gap: %+v", after)
	}
	nodes, edges, err := s.EvidenceSummaries()
	if err != nil {
		t.Fatal(err)
	}
	if nodes[aID].Count != 0 || edges[edgeID].Count != 0 {
		t.Fatalf("certifying changed the evidence count: node %+v edge %+v", nodes[aID], edges[edgeID])
	}
}

// IncompleteEvidence is counted for the domain asked for, and manifest infra
// without evidence rows is not a gap.
func TestEvidenceCoverageReport_DomainScopedAndManifestInfra(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, _ := seedNodesAndEdge(t, s, revID)
	otherID, err := s.UpsertNode(NodeRow{NodeKey: "code:module:other:x", Layer: "code", NodeType: "module",
		DomainKey: "other", Name: "x", Status: "active", LastSeenRevisionID: revID, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvidence(EvidenceRow{TargetKind: "node", NodeID: otherID, SourceKind: "file", FilePath: "x.ts",
		ExtractorID: "", ExtractorVersion: "1", Confidence: 0.8, Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertNode(NodeRow{NodeKey: "infra:broker:dom:kafka", Layer: "infra", NodeType: "broker",
		DomainKey: "dom", Name: "kafka", Status: "active", LastSeenRevisionID: revID,
		Metadata: `{"manifest_infra_type":"kafka"}`}); err != nil {
		t.Fatal(err)
	}
	_ = aID
	rep, err := s.EvidenceCoverageReport("dom")
	if err != nil {
		t.Fatal(err)
	}
	if rep.IncompleteEvidence != 0 {
		t.Errorf("another domain's incomplete row counted: %d", rep.IncompleteEvidence)
	}
	if rep.NodesWithoutEvidence != 2 { // a and b; the manifest infra node is not a gap
		t.Errorf("NodesWithoutEvidence = %d, want 2 (manifest infra excluded)", rep.NodesWithoutEvidence)
	}
	other, _ := s.EvidenceCoverageReport("other")
	if other.IncompleteEvidence != 1 {
		t.Errorf("other domain IncompleteEvidence = %d, want 1", other.IncompleteEvidence)
	}
}

func TestSupersedeOtherDecisions_KeepsOne(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, _ := seedNodesAndEdge(t, s, revID)
	certRowFor(t, s, "node", aID, "negative")
	certRowFor(t, s, "node", aID, "positive")
	var keep int64
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT evidence_id FROM graph_evidence WHERE node_id=%d AND evidence_polarity='positive'`, aID), &keep); err != nil {
		t.Fatal(err)
	}
	if err := s.SupersedeOtherDecisions("node", aID, "code:module:dom:a", keep); err != nil {
		t.Fatal(err)
	}
	var live int
	if err := s.QueryRowScan(fmt.Sprintf(`SELECT COUNT(*) FROM graph_evidence WHERE node_id=%d AND source_kind='certified' AND evidence_status='valid'`, aID), &live); err != nil {
		t.Fatal(err)
	}
	if live != 1 {
		t.Fatalf("live decisions = %d, want 1", live)
	}
}
