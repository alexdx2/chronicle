package store

import "testing"

func TestSupersedeStaleReadings_OnlyThisFilesWithdrawnScanRows(t *testing.T) {
	s := openJournalTestStore(t)
	rev, err := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	_, _, edge := seedNodesAndEdge(t, s, rev)
	cases := []struct {
		file, source, extractor, before, want string
	}{
		{"a.ts", "file", "chronicle-scan", "stale", "superseded"},
		{"a.ts", "ast", "chronicle-ast", "stale", "superseded"},
		{"a.ts", "file", "chronicle:resolve:ensure_node", "stale", "superseded"},
		{"a.ts", "file", "chronicle-scan", "valid", "valid"},
		{"b.ts", "file", "chronicle-scan", "stale", "stale"},
		{"a.ts", "file", "chronicle-deps", "stale", "stale"},
		{"a.ts", "declared", "chronicle-scan", "stale", "stale"},
	}
	for i, c := range cases {
		_, err := s.AddEvidence(EvidenceRow{
			TargetKind: "edge", EdgeID: edge, FilePath: c.file, LineStart: i + 1,
			SourceKind: c.source, ExtractorID: c.extractor, Confidence: 0.8,
			EvidenceStatus: c.before, ValidFromRevisionID: rev,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	files := manyPaths(sqlVarChunk+1, "a.ts")
	for _, step := range []struct {
		domain string
		want   int64
	}{{"elsewhere", 0}, {"dom", 3}, {"dom", 0}} {
		if n, err := s.SupersedeStaleReadings(step.domain, files, rev); err != nil || n != step.want {
			t.Fatalf("domain %s: changed %d, want %d, err %v", step.domain, n, step.want, err)
		}
	}
	rows, err := s.ListEvidenceByEdge(edge)
	if err != nil || len(rows) != len(cases) {
		t.Fatalf("got %d rows, err %v", len(rows), err)
	}
	for _, row := range rows {
		if want := cases[row.LineStart-1].want; row.EvidenceStatus != want {
			t.Errorf("line %d: status %s, want %s", row.LineStart, row.EvidenceStatus, want)
		}
	}
}
