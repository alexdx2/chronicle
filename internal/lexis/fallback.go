package lexis

import (
	"bytes"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Fallback syntax (spec W12 B2): a file no family lists is read with the quotes of families_fallback and the comment
// openers its own text chooses. Nothing here names a language: the candidates are lexicon data.

// looksLikeText says the source is text: no NUL byte in its first 8 KiB.
func looksLikeText(src []byte) bool {
	return bytes.IndexByte(src[:min(len(src), 8192)], 0) < 0
}

// InferComments chooses the line comment opener and the block comment pairs of a file with no known family.
//
// The line opener is the candidate that starts (after indentation) the most lines, with at least two such lines and
// no tie for the most; a candidate that is a string quote never counts. A candidate that also stands glued to the
// code before it on many lines (`a; b`, `x%y`: no blank before it, outside a string) is a separator or an operator,
// not a comment: it is no opener when those lines outnumber a quarter of the lines it starts. A block pair is used
// only when its opener starts a line and its closer occurs after it (a pair of two bytes that merely occur in the
// file, like `(*` in `f(*args)`, opens nothing). One pass over the lines: linear in the size of the file.
func InferComments(src []byte, fb lexicon.FamiliesFallback) (line string, blocks [][2]string) {
	quote := map[byte]bool{}
	for _, q := range fb.Strings {
		if len(q) == 1 {
			quote[q[0]] = true
		}
	}
	counts := make([]int, len(fb.LineCandidates))
	glued := make([]int, len(fb.LineCandidates))
	opens := make([]int, len(fb.BlockCandidates)) // the offset of the first line-start opener, -1 none
	for k := range opens {
		opens[k] = -1
	}
	for off := 0; off < len(src); {
		end := bytes.IndexByte(src[off:], '\n')
		if end < 0 {
			end = len(src) - off
		}
		ln := src[off : off+end]
		lineOff := off
		off += end + 1
		i := 0
		for i < len(ln) && (ln[i] == ' ' || ln[i] == '\t') {
			i++
		}
		rest := ln[i:]
		if len(rest) == 0 {
			continue
		}
		for k, c := range fb.LineCandidates {
			if c == "" || quote[c[0]] {
				continue
			}
			if bytes.HasPrefix(rest, []byte(c)) {
				counts[k]++
			} else if gluedAfterCode(rest, c, quote) {
				glued[k]++
			}
		}
		for k, b := range fb.BlockCandidates {
			if opens[k] < 0 && bytes.HasPrefix(rest, []byte(b[0])) {
				opens[k] = lineOff + i
			}
		}
	}
	best, bestN, tie := -1, 1, false
	for k, n := range counts {
		switch {
		case n > bestN:
			best, bestN, tie = k, n, false
		case n == bestN && best >= 0:
			tie = true
		}
	}
	if best >= 0 && !tie && glued[best]*4 <= bestN {
		line = fb.LineCandidates[best]
	}
	for k, b := range fb.BlockCandidates {
		if opens[k] >= 0 && bytes.Contains(src[opens[k]+len(b[0]):], []byte(b[1])) {
			blocks = append(blocks, b)
		}
	}
	return line, blocks
}

// gluedAfterCode says the opener c occurs in the line right after a non-blank byte (no space before it), outside a
// quoted run: `boot(); tree()`, `a%b`. A trailing comment has a blank before it.
func gluedAfterCode(rest []byte, c string, quote map[byte]bool) bool {
	var open byte
	for i := 1; i+len(c) <= len(rest); i++ {
		b := rest[i]
		switch {
		case open != 0:
			if b == open {
				open = 0
			}
			continue
		case quote[b]:
			open = b
			continue
		}
		if rest[i] == c[0] && bytes.HasPrefix(rest[i:], []byte(c)) {
			p := rest[i-1]
			if p != ' ' && p != '\t' && p != c[0] {
				return true
			}
			i += len(c) - 1
		}
	}
	return false
}
