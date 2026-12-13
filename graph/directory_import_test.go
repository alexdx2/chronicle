package graph

import "testing"

func TestImportDirectoryIndex(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	for file, facts := range map[string]string{
		"src/words/index.ts":       "[]",
		"src/words/install.ts":     `[{"kind":"import","to":".","from_type":"provider"}]`,
		"src/words/tests/check.ts": `[{"kind":"import","to":"..","from_type":"provider"}]`,
		"src/other/x.ts":           `[{"kind":"import","to":".","from_type":"provider"}]`,
		"x.ts":                     `[{"kind":"import","to":"..","from_type":"provider"}]`,
	} {
		if _, err := g.SaveFileExtraction(rev, "testapp", file, "extracted", "provider", facts, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{".", "..", "src/other/index", "../index"} {
		if _, err := s.GetNodeByKey("code:provider:testapp:" + bad); err == nil {
			t.Errorf("fabricated target %q", bad)
		}
	}
	for _, src := range []string{"src/words/install", "src/words/tests/check"} {
		key := "code:provider:testapp:" + src + "->code:provider:testapp:src/words/index:INJECTS"
		if e, err := s.GetEdgeByKey(key); err != nil || !e.Active {
			t.Errorf("%s: %v %v", key, e, err)
		}
	}
}
