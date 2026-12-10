package lexis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// naiveHeaderStart is the walk headerStart remembers: back from the brace at i to the previous statement boundary,
// over bracket groups, with nothing remembered.
func naiveHeaderStart(s *structure, i int) int {
	h := i
	for j := i - 1; j >= 0; j-- {
		tk := s.t[j]
		if tk.Kind == Punct {
			if tk.Text == ")" || tk.Text == "]" {
				if m := s.match[j]; m >= 0 {
					j = m
					h = j
					continue
				}
			}
			if tk.Text == ";" || tk.Text == "{" || tk.Text == "}" {
				break
			}
		}
		h = j
	}
	return h
}

// headerStart remembers where a walk ends by the tokens it passes. Whatever the order the braces are asked in, and
// from any token, it gives what the plain walk gives.
func TestHeaderStartIsThePlainWalk(t *testing.T) {
	var dense strings.Builder
	dense.WriteString("import express from 'express'\nconst app = express()\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&dense, "app.get('/r%d', (req, res) => { res.json(svc.load(req.params.id, opts(%d))) })\n", i, i)
	}
	sources := map[string]string{
		"dense.ts":   dense.String(),
		"semi.ts":    "class A { m(a, { b }) { if (a) { return [1, 2].map((x) => { return x }) } } }\nfunction f(x) { return { y: x } };\nconst o = { k: () => { g() } }\n",
		"broken.ts":  "f(a, { b ) ] } x = [ { 1 } ) g() { } } {\n",
		"nested.go":  "package p\nfunc f() {\n\tr.Route(\"/a\", func(r chi.Router) {\n\t\tr.Get(\"/b\", h)\n\t})\n\tfor _, x := range xs { go func() { use(x) }() }\n}\n",
		"plain.java": "class C { void m() { a.b(c -> { d(); }); } int[] n = new int[]{1}; }\n",
	}
	lx := lexicon.Default()
	for name, src := range sources {
		f := ScanLex(name, []byte(src), lx)
		want := newStructure(f, lx)
		want.matchBrackets()
		if len(want.t) < 20 {
			t.Fatalf("%s: %d tokens, the source was not lexed", name, len(want.t))
		}
		for _, order := range []string{"forward", "backward", "every token"} {
			s := newStructure(f, lx)
			s.matchBrackets()
			var ask []int
			for i, tk := range s.t {
				if order == "every token" || tk.Kind == Punct && tk.Text == "{" {
					ask = append(ask, i)
				}
			}
			if order == "backward" {
				for a, b := 0, len(ask)-1; a < b; a, b = a+1, b-1 {
					ask[a], ask[b] = ask[b], ask[a]
				}
			}
			for _, i := range ask {
				if got, w := s.headerStart(i), naiveHeaderStart(want, i); got != w {
					t.Fatalf("%s (%s): headerStart(%d) = %d, the plain walk gives %d", name, order, i, got, w)
				}
			}
		}
	}
}
