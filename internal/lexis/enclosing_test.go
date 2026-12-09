package lexis

import "testing"

func TestEnclosing(t *testing.T) {
	src := "tree([\"/a\", [\"/b\", x]]) // ( not a bracket\nf(\"(\", y)\n"
	f := Scan("a.ts", []byte(src), nil)
	off := func(s string) int {
		for i := range f.Src {
			if string(f.Src[i:min(len(f.Src), i+len(s))]) == s {
				return i
			}
		}
		t.Fatalf("%q not found", s)
		return -1
	}
	if got := f.Enclosing(off("x")); len(got) != 3 {
		t.Fatalf("x is inside the call and two lists, got %v", got)
	}
	if got := f.Enclosing(off("\"/a\"")); len(got) != 2 {
		t.Fatalf("\"/a\" is inside the call and one list, got %v", got)
	}
	if got := f.Enclosing(off("y")); len(got) != 1 {
		t.Fatalf("a bracket inside a string or a comment opens nothing: y is inside one call, got %v", got)
	}
	outer, inner := f.Enclosing(off("x"))[0], f.Enclosing(off("x"))[2]
	if !(outer.Open < inner.Open && inner.Close <= outer.Close) {
		t.Fatalf("outermost first: %v %v", outer, inner)
	}
}
