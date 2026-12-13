package graph

import "testing"

// A file the graph holds no evidence for has nothing to verify: its obligation is satisfied without the
// commit's bytes being read (a sweep names every tracked file, most of them without evidence).
func TestVerifyFileEvidence_NoEvidenceReadsNothing(t *testing.T) {
	g, s, _ := setupTestGraph(t)
	revID, err := s.CreateRevision("demo", "", "sha-1", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	g.verifyReader = func(string) ([]byte, error) { reads++; return []byte("x"), nil }
	res, err := g.VerifyFileEvidence("src/none.ts", revID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if reads != 0 {
		t.Errorf("the reader was called %d times for a file with no evidence", reads)
	}
	if res.Summary.Checked != 0 || !res.ObligationSatisfied {
		t.Errorf("result = %+v, want nothing checked and the obligation satisfied", res)
	}
}
