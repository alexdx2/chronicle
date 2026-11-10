package store

import (
	"fmt"
	"strings"
	"testing"
)

var revSeq int

func newRev(t *testing.T, s *Store) int64 {
	t.Helper()
	revSeq++
	rev, err := s.CreateRevision("d", "", fmt.Sprintf("sha%d", revSeq), "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func countRows(t *testing.T, s *Store, rev int64, file string) int {
	t.Helper()
	rows, err := s.ListExtractions(rev, "d")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.FilePath == file {
			n++
		}
	}
	return n
}

func TestSaveExtraction_LaterRevisionIsStored(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	_, written, err := s.SaveExtractionAt(rev1, "d", "a.ts", "blobA", "extracted", "", `[{"kind":"endpoint","to":"/a"}]`, "", "single", "", 0)
	if err != nil || !written {
		t.Fatalf("rev1 save: written=%v err=%v", written, err)
	}
	if err := s.MarkExtractionsResolved(rev1, "d"); err != nil {
		t.Fatal(err)
	}

	rev2 := newRev(t, s)
	_, written, err = s.SaveExtractionAt(rev2, "d", "a.ts", "blobB", "extracted", "",
		`[{"kind":"endpoint","to":"/a"},{"kind":"http_call","to":"x"}]`, "", "single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("a reading in a later revision of changed content must be stored, not deduped away")
	}
	rows, _ := s.ListExtractions(rev2, "d")
	if len(rows) != 1 || rows[0].BlobSHA != "blobB" || !strings.Contains(rows[0].FactsJSON, "http_call") {
		t.Fatalf("rev2 rows = %+v", rows)
	}
}

func TestSaveExtraction_SameRevisionSameBlobStillDedups(t *testing.T) {
	s := openTestStore(t)
	rev := newRev(t, s)
	facts := `[{"kind":"endpoint","to":"/a"}]`
	if _, written, err := s.SaveExtractionAt(rev, "d", "a.ts", "blobA", "extracted", "", facts, "", "single", "", 0); err != nil || !written {
		t.Fatalf("first: written=%v err=%v", written, err)
	}
	_, written, err := s.SaveExtractionAt(rev, "d", "a.ts", "blobA", "extracted", "", `[{"kind":"endpoint","to":"/b"}]`, "", "single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if written {
		t.Fatal("second save with the same primary kind, revision and blob must dedup")
	}
	if n := countRows(t, s, rev, "a.ts"); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestSaveExtraction_SameRevisionNewBlobIsStored(t *testing.T) {
	s := openTestStore(t)
	rev := newRev(t, s)
	facts := `[{"kind":"endpoint","to":"/a"}]`
	if _, _, err := s.SaveExtractionAt(rev, "d", "a.ts", "blobA", "extracted", "", facts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	_, written, err := s.SaveExtractionAt(rev, "d", "a.ts", "blobB", "extracted", "", facts, "", "single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("the file changed mid-run: the reading of the new content must be stored")
	}
}

func TestListResolvable_OtherRevisionNeedsMatchingBlob(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	f := `[{"kind":"endpoint","to":"/a"}]`
	for _, c := range []struct{ file, blob string }{{"a.ts", "blobA"}, {"b.ts", "blobB"}, {"c.ts", ""}} {
		if _, _, err := s.SaveExtractionAt(rev1, "d", c.file, c.blob, "extracted", "", f, "", "single", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	rev2 := newRev(t, s)
	got, err := s.ListResolvableExtractions(rev2, "d", map[string]string{"a.ts": "blobA", "b.ts": "blobX", "c.ts": "blobC"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].FilePath != "a.ts" || got[0].RevisionID != rev1 {
		t.Fatalf("got %+v, want exactly a.ts@rev1", got)
	}
}

func save(t *testing.T, s *Store, rev int64, file, blob, role, vg string, vi int, facts string) {
	t.Helper()
	if _, _, err := s.SaveExtractionAt(rev, "d", file, blob, "extracted", "", facts, "", role, vg, vi); err != nil {
		t.Fatal(err)
	}
}

func TestListResolvable_OwnRevisionRowsAreReturned(t *testing.T) {
	s := openTestStore(t)
	rev := newRev(t, s)
	save(t, s, rev, "own.ts", "", "single", "", 0, `[{"kind":"endpoint","to":"/a"}]`)
	got, err := s.ListResolvableExtractions(rev, "d", map[string]string{})
	if err != nil || len(got) != 1 || got[0].FilePath != "own.ts" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestListResolvable_OwnReadingSupersedesEvenAfterItIsResolved(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	save(t, s, rev1, "a.ts", "blobA", "single", "", 0, `[{"kind":"endpoint","to":"/old"}]`)
	rev2 := newRev(t, s)
	save(t, s, rev2, "a.ts", "blobA", "single", "", 0, `[{"kind":"endpoint","to":"/new"}]`)
	want := map[string]string{"a.ts": "blobA"}

	got, _ := s.ListResolvableExtractions(rev2, "d", want)
	if len(got) != 1 || got[0].RevisionID != rev2 {
		t.Fatalf("before resolve: got %+v, want only the own row", got)
	}
	if err := s.MarkExtractionsResolved(rev2, "d"); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListResolvableExtractions(rev2, "d", want)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("after the own row was resolved, the older same-blob row came back: %+v", got)
	}
}

func TestListResolvable_AdoptsTheWholeSetOfVotes(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	for i := 0; i < 3; i++ {
		save(t, s, rev1, "a.ts", "blobA", "llm_vote", "g1", i, `[{"kind":"endpoint","to":"/a"}]`)
	}
	rev2 := newRev(t, s)
	got, err := s.ListResolvableExtractions(rev2, "d", map[string]string{"a.ts": "blobA"})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d rows (err %v), want all 3 votes", len(got), err)
	}
}

func TestListResolvable_AdoptsPhaseOneAndFlowRowTogether(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	save(t, s, rev1, "a.ts", "blobA", "single", "", 0, `[{"kind":"endpoint","to":"/a"}]`)
	save(t, s, rev1, "a.ts", "blobA", "flow", "", 0, `[{"kind":"flow","flow_name":"F"}]`)
	rev2 := newRev(t, s)
	got, err := s.ListResolvableExtractions(rev2, "d", map[string]string{"a.ts": "blobA"})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v (err %v), want the phase-1 row and the flow row", got, err)
	}
}

func TestListResolvable_NewestOtherRevisionWins(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	save(t, s, rev1, "a.ts", "blobA", "single", "", 0, `[{"kind":"endpoint","to":"/old"}]`)
	rev2 := newRev(t, s)
	save(t, s, rev2, "a.ts", "blobA", "single", "", 0, `[{"kind":"endpoint","to":"/new"}]`)
	rev3 := newRev(t, s)
	got, err := s.ListResolvableExtractions(rev3, "d", map[string]string{"a.ts": "blobA"})
	if err != nil || len(got) != 1 || got[0].RevisionID != rev2 {
		t.Fatalf("got %+v (err %v), want only revision %d's row", got, err, rev2)
	}
}

func TestSaveExtraction_FlowOfOtherBlobIsANewRow(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	f1 := `[{"kind":"flow","flow_name":"A"}]`
	save(t, s, rev1, "a.ts", "blobA", "flow", "", 0, f1)
	rev2 := newRev(t, s)
	save(t, s, rev2, "a.ts", "blobB", "flow", "", 0, `[{"kind":"flow","flow_name":"B"}]`)

	rows, _ := s.ListExtractions(rev1, "d")
	if len(rows) != 1 || rows[0].FactsJSON != f1 || rows[0].BlobSHA != "blobA" {
		t.Fatalf("rev1 flow row was touched: %+v", rows)
	}
	rows, _ = s.ListExtractions(rev2, "d")
	if len(rows) != 1 || rows[0].BlobSHA != "blobB" {
		t.Fatalf("rev2 rows = %+v, want a blobB flow row", rows)
	}
	// Same revision and blob still refreshes in place.
	save(t, s, rev2, "a.ts", "blobB", "flow", "", 0, `[{"kind":"flow","flow_name":"B2"}]`)
	if rows, _ = s.ListExtractions(rev2, "d"); len(rows) != 1 {
		t.Fatalf("same-blob flow re-commit must refresh in place, rows = %d", len(rows))
	}
}

func TestSaveExtraction_ParserOnlyRowIsReplacedByModelAnswer(t *testing.T) {
	s, rev := testStoreWithRevision(t)
	first, written, err := s.SaveExtractionAt(rev, "test-domain", "a.ts", "blobA", "extracted", "controller",
		`[{"kind":"endpoint","method":"GET","target":"/a","origin":"ast"}]`, "", "llm_single", "", 0)
	if err != nil || !written {
		t.Fatalf("first save: written=%v err=%v", written, err)
	}
	if err := s.MarkExtractionIDsResolved([]int64{first}); err != nil {
		t.Fatal(err)
	}
	id, written, err := s.SaveExtractionAt(rev, "test-domain", "a.ts", "blobA", "extracted", "controller",
		`[{"kind":"endpoint","method":"GET","target":"/a"}]`, "", "llm_single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !written || id != first {
		t.Fatalf("the model's answer must replace the parser-only row in place: written=%v id=%d first=%d", written, id, first)
	}
	rows, err := s.ListScanExtractions(rev, "test-domain")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "extracted" || strings.Contains(rows[0].FactsJSON, `"origin":"ast"`) || !strings.Contains(rows[0].FactsJSON, `"target":"/a"`) {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestSaveExtraction_RowWithModelFactsStillDedups(t *testing.T) {
	s, rev := testStoreWithRevision(t)
	for _, firstFacts := range []string{
		`[{"kind":"endpoint","method":"GET","target":"/a"}]`,
		`[{"kind":"endpoint","method":"GET","target":"/a","origin":"ast+llm"}]`,
		`[{"kind":"endpoint","method":"GET","target":"/p","origin":"ast"},{"kind":"endpoint","method":"GET","target":"/a"}]`,
	} {
		path := fmt.Sprintf("f%d.ts", len(firstFacts))
		first, written, err := s.SaveExtractionAt(rev, "test-domain", path, "blobA", "extracted", "controller", firstFacts, "", "llm_single", "", 0)
		if err != nil || !written {
			t.Fatalf("first save: written=%v err=%v", written, err)
		}
		id, written, err := s.SaveExtractionAt(rev, "test-domain", path, "blobA", "extracted", "controller",
			`[{"kind":"endpoint","method":"GET","target":"/other"}]`, "", "llm_single", "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if written || id != first {
			t.Fatalf("%s: a reading that holds a model fact keeps first-writer-wins: written=%v id=%d first=%d", firstFacts, written, id, first)
		}
	}
	// A parser-only answer does not replace a parser-only row either.
	first, _, err := s.SaveExtractionAt(rev, "test-domain", "p.ts", "blobA", "extracted", "controller", `[{"kind":"endpoint","target":"/p","origin":"ast"}]`, "", "llm_single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	id, written, err := s.SaveExtractionAt(rev, "test-domain", "p.ts", "blobA", "extracted", "controller", `[{"kind":"endpoint","target":"/q","origin":"ast"}]`, "", "llm_single", "", 0)
	if err != nil || written || id != first {
		t.Fatalf("parser-only over parser-only: written=%v id=%d first=%d err=%v", written, id, first, err)
	}
}

func TestListUnresolvedExtractions_CarriesMetadata(t *testing.T) {
	s := openTestDB(t)
	rev, _ := s.CreateRevision("d", "", "m1", "manual", "full", "{}")
	id, _, err := s.SaveExtractionAt(rev, "d", "a.ts", "blobA", "extracted", "", `[{"kind":"endpoint","to":"/a"}]`, "", "single", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateExtractionMetadata(id, map[string]any{"model": "fake:fake"}); err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string]func() ([]ExtractionRow, error){
		"ListUnresolvedExtractions":       func() ([]ExtractionRow, error) { return s.ListUnresolvedExtractions(rev, "d") },
		"ListUnresolvedExtractionsByRole": func() ([]ExtractionRow, error) { return s.ListUnresolvedExtractionsByRole(rev, "d", "single") },
	} {
		rows, err := list()
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %v %v", name, rows, err)
		}
		if !strings.Contains(rows[0].Metadata, `"model":"fake:fake"`) {
			t.Errorf("%s: metadata = %q, want the model", name, rows[0].Metadata)
		}
	}
}
