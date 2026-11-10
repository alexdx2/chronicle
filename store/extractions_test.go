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

func TestListResolvable_OwnRevisionAlwaysAndNewestMatchPerFile(t *testing.T) {
	s := openTestStore(t)
	rev1 := newRev(t, s)
	f := `[{"kind":"endpoint","to":"/a"}]`
	s.SaveExtractionAt(rev1, "d", "a.ts", "blobA", "extracted", "", f, "", "single", "", 0)
	rev2 := newRev(t, s)
	s.SaveExtractionAt(rev2, "d", "a.ts", "blobA", "extracted", "", `[{"kind":"model","to":"M"}]`, "", "single", "", 0)
	s.SaveExtractionAt(rev2, "d", "own.ts", "", "extracted", "", f, "", "single", "", 0)
	got, err := s.ListResolvableExtractions(rev2, "d", map[string]string{"a.ts": "blobA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v, want own.ts and one a.ts", got)
	}
	for _, r := range got {
		if r.FilePath == "a.ts" && r.RevisionID != rev2 {
			t.Fatalf("a.ts came from rev %d, want the newest (%d)", r.RevisionID, rev2)
		}
	}
}
