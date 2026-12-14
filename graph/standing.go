package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
)

// FinishReadings retires vanished facts and closes the old rows of the files
// just resolved. Only a completed reading can distinguish an omitted claim
// from one still waiting for a semantic check after an edit or a deletion.
func (g *Graph) FinishReadings(domain string, files []string, revisionID int64) (edges, nodes int64, err error) {
	finish := func(tx *store.Store) error {
		var err error
		edges, nodes, err = tx.RetireUnbackedByFiles(domain, files, revisionID)
		if err != nil {
			return err
		}
		changed, err := tx.SupersedeStaleReadings(domain, files, revisionID)
		if err != nil || changed == 0 {
			return err
		}
		g2 := *g
		g2.store = tx
		return g2.recalculateSupersededTrust(revisionID)
	}
	if g.store.InTx() {
		err = finish(g.store)
	} else {
		err = g.store.WithTx(finish)
	}
	return edges, nodes, err
}

// StandingReadings lists the rows of earlier readings of files, written by
// extractorID, that the files as they are now still bear out: a live, positive
// row that a verifier confirmed at a line of its file, and whose assertion the
// verifier finds again, unambiguously, at that same line in the content read
// gives. A row without a line is not kept: a weak match anywhere in the file
// (a path segment, a common word) says nothing about the claim. For a text
// assertion the cited line must also hold the asserted text itself: the
// verifier's fallbacks (case, route segments) can anchor a row on a line that
// states something else (DELETE /orders/{id} on the line of GET /orders). The
// one case difference that still names the same thing is a single identifier
// written as an identifier of the code on that line (StepSetting cited on
// prisma.stepSetting.findMany): a comment or a string literal that holds the
// word in another case is prose, not the code naming it.
//
// A model's reading of a file is one sample. A later reading under the same
// instructions that does not restate a fact the code still holds has not shown
// that the fact is gone; it has only left it out. The caller passes the files
// whose new reading used the same instructions as the earlier one, and keeps
// the rows listed here instead of marking them stale. What only the code can
// take away (the cited text is gone, moved or now ambiguous) is left to the
// new reading, as are rows with no assertion a verifier can check.
//
// read returns the content of a file as the new reading saw it; a file it
// cannot read keeps nothing.
func (g *Graph) StandingReadings(files []string, extractorID string, read func(path string) ([]byte, error)) ([]int64, error) {
	if len(files) == 0 {
		return nil, nil
	}
	rows, err := g.store.ListLiveEvidenceOfExtractor(files, extractorID)
	if err != nil {
		return nil, err
	}
	reg := verify.DefaultRegistry()
	content := map[string][]byte{}
	lexed := map[string]*lexis.File{}
	unreadable := map[string]bool{}
	var keep []int64
	for _, ev := range rows {
		if ev.VerificationStatus != "verified" || ev.LineStart <= 0 ||
			ev.AssertionKind == "" || ev.Assertion == "" || ev.Assertion == "{}" || unreadable[ev.FilePath] {
			continue
		}
		body, ok := content[ev.FilePath]
		if !ok {
			b, err := read(ev.FilePath)
			if err != nil {
				unreadable[ev.FilePath] = true
				continue
			}
			if b == nil {
				b = []byte{}
			}
			content[ev.FilePath], body = b, b
		}
		res, err := reg.Verify(ev.AssertionKind, body, json.RawMessage(ev.Assertion), locatorFromEvidence(ev))
		if err != nil || res == nil || res.Status != "valid" || res.SuggestedAction == verify.KeepAsserted {
			continue
		}
		if res.NewLocator != nil && res.NewLocator.LineStart != ev.LineStart {
			continue
		}
		if ev.AssertionKind == "text_contains" {
			code := func() *lexis.File {
				f, ok := lexed[ev.FilePath]
				if !ok {
					f = lexis.ScanLex(ev.FilePath, body, nil)
					lexed[ev.FilePath] = f
				}
				return f
			}
			if !lineHolds(body, ev.LineStart, ev.Assertion, code) {
				continue
			}
		}
		keep = append(keep, ev.EvidenceID)
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i] < keep[j] })
	return keep, nil
}

// lineHolds says whether line (1-based) of content holds the substring of a
// text_contains assertion: verbatim, or, for a substring that is one
// identifier, as an identifier token of the code on that line in another case.
// code lexes the file (comments and string literals are not identifier
// tokens); it is called only when the verbatim test fails.
func lineHolds(content []byte, line int, assertion string, code func() *lexis.File) bool {
	var a struct {
		Substring string `json:"substring"`
	}
	if json.Unmarshal([]byte(assertion), &a) != nil || a.Substring == "" {
		return false
	}
	lines := strings.Split(string(content), "\n")
	if line < 1 || line > len(lines) {
		return false
	}
	if strings.Contains(lines[line-1], a.Substring) {
		return true
	}
	if !isIdentifier(a.Substring) || code == nil {
		return false
	}
	f := code()
	if f == nil {
		return false
	}
	for _, t := range f.Toks {
		if t.Line == line && t.Kind == lexis.Ident && strings.EqualFold(t.Text, a.Substring) {
			return true
		}
	}
	return false
}

// isIdentifier says s is one identifier: a letter, '_' or '$', then letters,
// digits, '_' or '$'.
func isIdentifier(s string) bool {
	for i, r := range s {
		switch {
		case r == '_' || r == '$' || unicode.IsLetter(r):
		case i > 0 && unicode.IsDigit(r):
		default:
			return false
		}
	}
	return s != ""
}
