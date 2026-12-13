package graph

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/verify"
)

// StandingReadings lists the rows of earlier readings of files, written by
// extractorID, that the files as they are now still bear out: a live, positive
// row that a verifier confirmed at a line of its file, and whose assertion the
// verifier finds again, unambiguously, at that same line in the content read
// gives. A row without a line is not kept: a weak match anywhere in the file
// (a path segment, a common word) says nothing about the claim. For a text
// assertion the cited line must also hold the asserted text itself: the
// verifier's fallbacks (case, route segments) can anchor a row on a line that
// states something else (DELETE /orders/{id} on the line of GET /orders).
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
		if ev.AssertionKind == "text_contains" && !lineHolds(body, ev.LineStart, ev.Assertion) {
			continue
		}
		keep = append(keep, ev.EvidenceID)
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i] < keep[j] })
	return keep, nil
}

// lineHolds says whether line (1-based) of content contains the substring of a
// text_contains assertion verbatim.
func lineHolds(content []byte, line int, assertion string) bool {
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
	return strings.Contains(lines[line-1], a.Substring)
}
