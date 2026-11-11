package graph

import (
	"reflect"
	"testing"
)

// A waiting phase-2 flow reading adds facts to a file but does not restate it:
// ResolvableStatingFiles leaves such a file out, so adopting the reading alone
// does not stale what the file's other readings vouch for.
func TestResolvableStatingFiles_FlowOnlyFileIsLeftOut(t *testing.T) {
	e := newBlobEnv(t)
	rev := e.rev(t)
	flowBlob := e.checkout(t, "a.ts", "export const a = 1\n")
	bothBlob := e.checkout(t, "b.ts", "export const b = 1\n")
	if _, _, err := e.s.SaveExtractionAt(rev, "testapp", "a.ts", flowBlob, "extracted", "provider",
		`[{"kind":"flow","name":"x"}]`, "", "flow", "", 0); err != nil {
		t.Fatal(err)
	}
	e.read(t, rev, "b.ts", bothBlob, `[{"kind":"import","name":"x"}]`)
	if _, _, err := e.s.SaveExtractionAt(rev, "testapp", "b.ts", bothBlob, "extracted", "provider",
		`[{"kind":"flow","name":"y"}]`, "", "flow", "", 0); err != nil {
		t.Fatal(err)
	}
	all, err := e.g.ResolvableFiles("testapp", rev)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.ts", "b.ts"}; !reflect.DeepEqual(all, want) {
		t.Fatalf("ResolvableFiles = %v, want %v", all, want)
	}
	stating, err := e.g.ResolvableStatingFiles("testapp", rev)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"b.ts"}; !reflect.DeepEqual(stating, want) {
		t.Fatalf("ResolvableStatingFiles = %v, want %v", stating, want)
	}
}
