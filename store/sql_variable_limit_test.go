package store

import (
	"fmt"
	"testing"
)

func manyPaths(n int, last string) []string {
	out := make([]string, 0, n)
	for i := 0; i < n-1; i++ {
		out = append(out, fmt.Sprintf("pkg/dir%d/file%d.ts", i%97, i))
	}
	return append(out, last)
}

func seedEdgeEvidence(t *testing.T, s *Store, file string) (revID, edgeID int64) {
	t.Helper()
	revID, _ = s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID = seedNodesAndEdge(t, s, revID)
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: file,
		LineStart: 1, ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.8,
		Metadata: "{}", ValidFromRevisionID: revID,
	}); err != nil {
		t.Fatal(err)
	}
	return revID, edgeID
}

// A scan of a big repository hands the store tens of thousands of files at
// once; SQLite refuses a statement with that many variables.
func TestMarkEvidenceStaleByFiles_FortyThousandFiles(t *testing.T) {
	s := openJournalTestStore(t)
	_, edgeID := seedEdgeEvidence(t, s, "svc/last.ts")
	n, edges, _, err := s.MarkEvidenceStaleByFilesExcept(manyPaths(40000, "svc/last.ts"), nil)
	if err != nil {
		t.Fatalf("MarkEvidenceStaleByFilesExcept: %v", err)
	}
	if n != 1 || len(edges) != 1 || edges[0] != edgeID {
		t.Errorf("staled %d rows, edges %v; want 1 row on edge %d", n, edges, edgeID)
	}
}

func TestRetireUnbackedByFiles_TwentyThousandFiles(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted=%v", deleted), func(t *testing.T) {
			s := openJournalTestStore(t)
			revID, edgeID := seedEdgeEvidence(t, s, "svc/last.ts")
			files := manyPaths(20000, "svc/last.ts")
			if _, _, _, err := s.MarkEvidenceStaleByFiles(files); err != nil {
				t.Fatal(err)
			}
			var e int64
			var err error
			if deleted {
				e, _, err = s.RetireUnbackedByDeletedFiles("dom", files, revID)
			} else {
				e, _, err = s.RetireUnbackedByFiles("dom", files, revID)
			}
			if err != nil {
				t.Fatalf("retire: %v", err)
			}
			if e != 1 {
				t.Errorf("retired %d edges, want 1", e)
			}
			var active int
			if err := s.QueryRowScan(fmt.Sprintf(`SELECT active FROM graph_edges WHERE edge_id = %d`, edgeID), &active); err != nil {
				t.Fatal(err)
			}
			if active != 0 {
				t.Errorf("edge is still active")
			}
		})
	}
}

func TestDeleteCoverage_TwentyThousandFiles(t *testing.T) {
	s := openJournalTestStore(t)
	for _, f := range []string{"a/gone.ts", "a/stays.ts"} {
		for _, ex := range []string{"chronicle-scan", "chronicle-ast"} {
			if err := s.UpsertCoverage(CoverageRow{DomainKey: "dom", FilePath: f, ExtractorID: ex, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.DeleteCoverageOf("dom", "chronicle-scan", manyPaths(20000, "a/gone.ts")); err != nil {
		t.Fatalf("DeleteCoverageOf: %v", err)
	}
	rows, _ := s.ListCoverage("dom")
	if len(rows) != 3 {
		t.Fatalf("after DeleteCoverageOf %d rows, want 3", len(rows))
	}
	if err := s.DeleteCoverageFiles("dom", manyPaths(20000, "a/gone.ts")); err != nil {
		t.Fatalf("DeleteCoverageFiles: %v", err)
	}
	rows, _ = s.ListCoverage("dom")
	if len(rows) != 2 || rows[0].FilePath != "a/stays.ts" {
		t.Fatalf("after DeleteCoverageFiles: %+v", rows)
	}
}
