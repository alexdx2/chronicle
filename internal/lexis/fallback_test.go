package lexis

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// the candidates are the test's own: InferComments takes its vocabulary from the lexicon row, never from Go
var fbRow = lexicon.FamiliesFallback{
	Strings:         []string{`"`, "'"},
	LineCandidates:  []string{"--", "#", ";", "%"},
	BlockCandidates: [][2]string{{"{-", "-}"}, {"(*", "*)"}},
}

func TestInferCommentsPicksTheOpenerThatStartsTheMostLines(t *testing.T) {
	line, _ := InferComments([]byte("-- a\n-- b\n-- c\n# d\nboot()\n"), fbRow)
	if line != "--" {
		t.Errorf("got %q want --", line)
	}
}

func TestInferCommentsNeedsTwoLinesAndNoTie(t *testing.T) {
	for name, src := range map[string]string{
		"a single line": "boot()\n-- tree()\n",
		"a tie":         "# a\n# b\n-- c\n-- d\nboot()\n",
		"nothing":       "boot()\ntree()\n",
	} {
		if line, _ := InferComments([]byte(src), fbRow); line != "" {
			t.Errorf("%s: got %q want none", name, line)
		}
	}
}

func TestInferCommentsRejectsASeparatorGluedToCode(t *testing.T) {
	// `;` starts two lines but stands glued to code on most lines: a separator, not a comment
	src := "; a\n; b\nboot(); tree()\nx(); y()\nz(); w()\n"
	if line, _ := InferComments([]byte(src), fbRow); line != "" {
		t.Errorf("got %q want none", line)
	}
	// a trailing comment has a blank in front of it and does not count against the opener
	src = "; a\n; b\nboot() ; tree()\n"
	if line, _ := InferComments([]byte(src), fbRow); line != ";" {
		t.Errorf("got %q want ;", line)
	}
}

func TestInferCommentsIgnoresAnOpenerInsideAString(t *testing.T) {
	src := "-- a\n-- b\nx = \"a--b\"; y = 'c--d'\n"
	line, _ := InferComments([]byte(src), fbRow)
	if line != "--" {
		t.Errorf("got %q want --", line)
	}
}

func TestInferCommentsBlockPairNeedsAnOpenerAtALineStartAndACloser(t *testing.T) {
	_, b := InferComments([]byte("boot()\n{- old\ntree()\n-}\n"), fbRow)
	if len(b) != 1 || b[0][0] != "{-" {
		t.Errorf("a complete pair: got %v", b)
	}
	_, b = InferComments([]byte("boot()\n{- old\ntree()\n"), fbRow)
	if len(b) != 0 {
		t.Errorf("an unclosed pair opens nothing: got %v", b)
	}
	_, b = InferComments([]byte("start(*args)\nq = \"*)\"\n"), fbRow)
	if len(b) != 0 {
		t.Errorf("two bytes that merely occur are no pair: got %v", b)
	}
}

func TestInferCommentsIsLinear(t *testing.T) {
	src := []byte(strings.Repeat("-- a comment line with some words in it\nboot(); tree()\n", 20000))
	if line, _ := InferComments(src, fbRow); line != "--" {
		t.Errorf("got %q", line)
	}
}

// ScanFallback through Scan: a file with an invented extension is read with the opener its text chose
func TestScanFallbackFileUsesTheInferredOpener(t *testing.T) {
	f := ScanFallback("hub.qz", []byte("-- hub\n-- zeb\nboot()\ntree(\"/a\", rows)\n"), nil)
	if f.Family != "fallback" || f.Inferred != "--" {
		t.Fatalf("family %q opener %q", f.Family, f.Inferred)
	}
	if got := commentTexts(f); len(got) != 2 {
		t.Errorf("comments: %q", got)
	}
	if got := strVals(f); len(got) != 1 || got[0] != "/a" {
		t.Errorf("strings: %q", got)
	}
	// no opener inferred: nothing is a comment, and the file says so
	g := ScanFallback("hub.qz", []byte("boot()\n-- tree(\"/a\", rows)\n"), nil)
	if g.Inferred != "" || len(commentTexts(g)) != 0 {
		t.Errorf("opener %q comments %q", g.Inferred, commentTexts(g))
	}
}

// a prime after a word is no string quote (`don't`); one that starts a literal is
func TestScanFallbackPrimeAfterAWord(t *testing.T) {
	f := ScanFallback("hub.qz", []byte("-- don't panic\n-- zeb\nboot(x')\ntree('/a', rows)\n"), nil)
	if got := strVals(f); len(got) != 1 || got[0] != "/a" {
		t.Errorf("strings: %q", got)
	}
}

// an unclosed quote ends with its line
func TestScanFallbackUnclosedQuoteEndsAtTheLine(t *testing.T) {
	f := ScanFallback("hub.qz", []byte("-- a\n-- b\nx = \"open\ntree(\"/a\", rows)\n"), nil)
	got := strVals(f)
	if len(got) == 0 || got[len(got)-1] != "/a" {
		t.Errorf("strings: %q", got)
	}
}
