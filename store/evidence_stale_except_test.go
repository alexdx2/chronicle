package store

import (
	"fmt"
	"testing"
)

// A file read again withdraws what its earlier readings stated (the model's
// rows and the parser-corroborated ones); the rows the dependency pass wrote
// from the same file are that pass's to replace.
func TestMarkEvidenceStaleByFilesExcept_KeepsTheNamedExtractors(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	ids := map[string]int64{}
	for i, ex := range []string{"chronicle-scan", "chronicle-ast", "chronicle-deps"} {
		id, err := s.AddEvidence(EvidenceRow{
			TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "svc/package.json",
			LineStart: i + 1, ExtractorID: ex, ExtractorVersion: "1", Confidence: 0.8,
			Metadata: "{}", ValidFromRevisionID: revID,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids[ex] = id
	}
	status := func(ex string) string {
		t.Helper()
		var st string
		if err := s.QueryRowScan(fmt.Sprintf(`SELECT evidence_status FROM graph_evidence WHERE evidence_id = %d`, ids[ex]), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	n, edges, _, err := s.MarkEvidenceStaleByFilesExcept([]string{"svc/package.json"}, []string{"chronicle-deps"})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("staled %d rows, want 2", n)
	}
	if len(edges) != 1 || edges[0] != edgeID {
		t.Errorf("affected edges = %v, want [%d]", edges, edgeID)
	}
	for ex, want := range map[string]string{"chronicle-scan": "stale", "chronicle-ast": "stale", "chronicle-deps": "valid"} {
		if got := status(ex); got != want {
			t.Errorf("%s row is %s, want %s", ex, got, want)
		}
	}

	// Without the exception every row of the file goes, as before.
	if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{"svc/package.json"}); err != nil {
		t.Fatal(err)
	}
	if got := status("chronicle-deps"); got != "stale" {
		t.Errorf("MarkEvidenceStaleByFiles left the deps row %s", got)
	}
}
