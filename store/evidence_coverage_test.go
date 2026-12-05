package store

import (
	"path/filepath"
	"testing"
)

func TestEvidenceCoverageReport(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	nodeID, _ := s.UpsertNode(NodeRow{
		NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "a", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
	})
	rep, err := s.EvidenceCoverageReport("dom")
	if err != nil {
		t.Fatal(err)
	}
	if rep.NodesWithoutEvidence != 1 {
		t.Fatalf("NodesWithoutEvidence = %d, want 1", rep.NodesWithoutEvidence)
	}

	s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: nodeID, SourceKind: "file",
		FilePath: "a.ts", ExtractorID: "", // missing extractor_id
		ExtractorVersion: "1.0", Confidence: 0.8, Metadata: "{}",
	})
	rep, _ = s.EvidenceCoverageReport("dom")
	if rep.NodesWithoutEvidence != 0 {
		t.Fatalf("NodesWithoutEvidence = %d, want 0", rep.NodesWithoutEvidence)
	}
	if rep.IncompleteEvidence != 1 {
		t.Fatalf("IncompleteEvidence = %d, want 1", rep.IncompleteEvidence)
	}
}

func TestEvidence_WritesDefaultMetadata(t *testing.T) {
	for _, batch := range []bool{false, true} {
		s := openTestStore(t)
		nodeID, err := s.UpsertNode(NodeRow{NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom", Name: "a", Status: "active", Metadata: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		row := EvidenceRow{TargetKind: "node", NodeID: nodeID, SourceKind: "file", ExtractorID: "test", ExtractorVersion: "1"}
		if batch {
			err = s.InsertEvidenceBatch([]EvidenceRow{row})
		} else {
			_, err = s.AddEvidence(row)
		}
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.ListEvidenceByNode(nodeID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("batch=%v: %d rows: %v", batch, len(rows), err)
		}
		if rows[0].Metadata != "{}" {
			t.Errorf("batch=%v: metadata = %q, want {}", batch, rows[0].Metadata)
		}
	}
}

func TestEvidenceCoverageReport_LegacyMetadataAndSignals(t *testing.T) {
	s := openTestStore(t)
	id, err := s.UpsertNode(NodeRow{NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom", Name: "a", Status: "active", Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []EvidenceRow{
		{SourceKind: "file", ExtractorID: "scan-a"},
		{SourceKind: "file", ExtractorID: "scan-b", FilePath: "a.ts"},
		{SourceKind: "git", ExtractorID: "churn-git", Metadata: "{}"},
	} {
		row.TargetKind, row.NodeID = "node", id
		row.ExtractorVersion, row.AssertionKind = "1", "declaration"
		ev, err := s.AddEvidence(row)
		if err != nil {
			t.Fatal(err)
		}
		if row.Metadata == "" {
			if _, err := s.db.Exec("UPDATE graph_evidence SET metadata='' WHERE evidence_id=?", ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	rep, err := s.EvidenceCoverageReport("dom")
	if err != nil {
		t.Fatalf("legacy coverage: %v", err)
	}
	if rep.IncompleteEvidence != 2 || rep.NodesWithoutEvidence != 0 {
		t.Fatalf("legacy coverage = %+v, want only the two malformed observations incomplete", rep)
	}
}
