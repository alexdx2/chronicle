package lexis

import (
	"runtime"
	"strings"
	"testing"
)

func allocOf(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// The text a file's calls copy is proportional to the file, not to its nesting depth.
func TestScan_NestedCallsDoNotCopyTheirSpanPerLevel(t *testing.T) {
	depth := 8000
	src := "const x = " + strings.Repeat("f(\n", depth) + "1" + strings.Repeat("\n)", depth)
	var f *File
	alloc := allocOf(func() { f = Scan("deep.ts", []byte(src), nil) })
	if len(f.Calls) == 0 {
		t.Fatal("no calls")
	}
	if alloc > 200<<20 {
		t.Errorf("a %d byte file with %d nested calls allocated %d MB", len(src), depth, alloc>>20)
	}
}

// An argument's text is cut, its offsets stay exact: a reader can slice the source.
func TestScan_ArgumentTextIsBoundedOffsetsAreExact(t *testing.T) {
	big := strings.Repeat("x", 3*maxArgText)
	src := "call(\"" + big + "\", 2)\n"
	f := Scan("a.ts", []byte(src), nil)
	if len(f.Calls) != 1 || len(f.Calls[0].Args) != 2 {
		t.Fatalf("calls: %+v", f.Calls)
	}
	a := f.Calls[0].Args[0]
	if len(a.Text) > maxArgText || a.End-a.Off != len(big)+2 {
		t.Errorf("text %d bytes, span %d bytes", len(a.Text), a.End-a.Off)
	}
}

// LineText reads the line table: no copy of the source, a long line is cut.
func TestFile_LineTextIsATableLookup(t *testing.T) {
	src := "first\n" + strings.Repeat("y", 5000) + "\nthird  \n"
	f := Scan("a.ts", []byte(src), nil)
	if got := f.LineText(1); got != "first" {
		t.Errorf("line 1 = %q", got)
	}
	if got := f.LineText(2); len(got) != MaxLineText {
		t.Errorf("line 2 has %d bytes, want the cut at %d", len(got), MaxLineText)
	}
	if got := f.LineText(3); got != "third" {
		t.Errorf("line 3 = %q", got)
	}
	if f.LineText(0) != "" || f.LineText(99) != "" {
		t.Error("an out-of-range line must be empty")
	}
	alloc := allocOf(func() {
		for i := 0; i < 100000; i++ {
			_ = f.LineText(1)
		}
	})
	if alloc > 16<<20 {
		t.Errorf("100000 lookups allocated %d KB", alloc>>10)
	}
}
