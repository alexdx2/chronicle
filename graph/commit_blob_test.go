package graph

import (
	"testing"
)

// A stored reading is chosen by the blob the commit being scanned holds (its tree's object id), not by the
// blob of a working tree that carries a local edit of the file.
func TestStoredReadingOf_KeyedToTheCommitsBlob(t *testing.T) {
	e := newBlobEnv(t)
	const rel = "src/orders.ts"
	committed := e.checkout(t, rel, "export class Orders {}\n") // what the commit holds
	rev := e.rev(t)
	if _, _, err := e.s.SaveExtractionAt(rev, "testapp", rel, committed, "extracted", "controller", "[]", "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	e.checkout(t, rel, "export class Orders { /* local edit */ }\n") // the dirty working tree

	e.g.fileTypes = &fileTypes{stored: map[string]storedReading{}}
	if f, _ := e.g.storedReadingOf("testapp", rel); f != "" {
		t.Fatalf("without a commit the dirty working tree must not match the reading, got %q", f)
	}
	e.g.fileTypes = &fileTypes{stored: map[string]storedReading{}}
	e.g.commitBlobs = func(p string) (string, bool) {
		if p == rel {
			return committed, true
		}
		return "", false
	}
	f, typ := e.g.storedReadingOf("testapp", rel)
	if f != rel || typ != "controller" {
		t.Errorf("storedReadingOf = %q, %q; want the commit's reading %q, controller", f, typ, rel)
	}
}

// The mount facts a stored reading holds apply to the commit's content too.
func TestStoredMountFacts_KeyedToTheCommitsBlob(t *testing.T) {
	e := newBlobEnv(t)
	const rel = "src/app.ts"
	committed := e.checkout(t, rel, "app.use('/api', router);\n")
	rev := e.rev(t)
	facts := `[{"kind":"mount","target":"/api","line":1}]`
	if _, _, err := e.s.SaveExtractionAt(rev, "testapp", rel, committed, "extracted", "controller", facts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	e.checkout(t, rel, "app.use('/draft', router);\n")
	if got := e.g.storedMountFacts("testapp", map[string]bool{}); len(got) != 0 {
		t.Fatalf("the dirty working tree matched the reading: %v", got)
	}
	e.g.commitBlobs = func(p string) (string, bool) { return committed, p == rel }
	if got := e.g.storedMountFacts("testapp", map[string]bool{}); len(got) != 1 {
		t.Errorf("storedMountFacts = %v, want the commit's one mount", got)
	}
}

// the body cache of a structural run is bounded: past the limit it is dropped, answers stay right
func TestMemoReader_IsBounded(t *testing.T) {
	reads := 0
	big := make([]byte, memoReaderMaxBytes/2+1)
	read := func(p string) ([]byte, error) { reads++; return big, nil }
	m := memoReader(read)
	m("a")
	m("a")
	if reads != 1 {
		t.Fatalf("reads = %d, want 1 (memoised)", reads)
	}
	m("b") // two bodies exceed the bound: the cache restarts
	m("a")
	if reads != 3 {
		t.Errorf("reads = %d, want 3 (the cache must not hold more than its bound)", reads)
	}
}

// one body above the bound is returned and not held: the memo stays under its cap and keeps what it had
func TestMemoReader_DoesNotHoldASingleOversizeBody(t *testing.T) {
	reads := map[string]int{}
	huge := make([]byte, memoReaderMaxBytes+1)
	read := func(p string) ([]byte, error) {
		reads[p]++
		if p == "huge" {
			return huge, nil
		}
		return []byte("x"), nil
	}
	m := memoReader(read)
	m("small")
	if b, _ := m("huge"); len(b) != len(huge) {
		t.Fatalf("the oversize body was not returned whole: %d bytes", len(b))
	}
	m("huge")
	m("small")
	if reads["huge"] != 2 {
		t.Errorf("huge read %d times, want 2 (never cached)", reads["huge"])
	}
	if reads["small"] != 1 {
		t.Errorf("small read %d times, want 1 (the oversize body must not evict it)", reads["small"])
	}
}
