package scan

import (
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/alexdx2/chronicle-core/deps"
)

// ProfileEvidenceLine is a source fragment emitted by the dependency parser.
type ProfileEvidenceLine struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

var profileCitation = regexp.MustCompile(`^(.+?):([0-9]+)(?:[ \t]+(.*))?$`)

// ParseProfileEvidenceLine decodes the citation format in profile prompts.
func ParseProfileEvidenceLine(raw string) (ProfileEvidenceLine, bool) {
	m := profileCitation.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return ProfileEvidenceLine{}, false
	}
	n, err := strconv.Atoi(m[2])
	return ProfileEvidenceLine{File: m[1], Line: n, Text: m[3]}, err == nil
}

func verifyModelEvidence(root string, inv *Inventory, techs []Technology) {
	paths := make(map[string]bool, len(inv.Files))
	for _, f := range inv.Files {
		paths[f.Path] = true
	}
	type verification struct {
		verified *bool
		drift    bool
	}
	cache := make(map[string]verification)
	for i := range techs {
		t := &techs[i]
		t.Deterministic, t.OperatorAdded = false, false
		t.EvidenceVerified = make([]*bool, len(t.Evidence))
		t.EvidenceLineDrift = nil
		for j, raw := range t.Evidence {
			v, ok := cache[raw]
			if !ok {
				v.verified, v.drift = verifyProfileCitation(root, inv, paths, strings.TrimSpace(raw))
				cache[raw] = v
			}
			t.EvidenceVerified[j] = v.verified
			if v.drift {
				if t.EvidenceLineDrift == nil {
					t.EvidenceLineDrift = make([]bool, len(t.Evidence))
				}
				t.EvidenceLineDrift[j] = true
			}
		}
	}
}

func verifyProfileCitation(root string, inv *Inventory, paths map[string]bool, raw string) (*bool, bool) {
	exists := paths[raw]
	if exists {
		return &exists, false
	}
	cite, ok := ParseProfileEvidenceLine(raw)
	if !ok {
		// Bare paths can be checked against the inventory.
		if raw != "" && !strings.ContainsAny(raw, " \t\r\n") &&
			(strings.Contains(raw, "/") || path.Ext(raw) != "" || deps.IsManifest(raw) || isInfra(raw)) {
			return &exists, false
		}
		return nil, false
	}
	text := strings.Join(strings.Fields(cite.Text), " ")
	if text == "" {
		return nil, false
	}
	if !paths[cite.File] {
		return &exists, false
	}
	if inv.skipped[cite.File] {
		return nil, false
	}
	b, err := readHeadN(filepath.Join(root, filepath.FromSlash(cite.File)), defaultMaxFileBytes+1)
	if err != nil || len(b) > int(defaultMaxFileBytes) {
		return nil, false
	}
	found := false
	n := 1
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.Contains(strings.Join(strings.Fields(line), " "), text) {
			found = true
			if cite.Line == 0 || (n >= cite.Line-2 && n-cite.Line <= 2) {
				return &found, false
			}
		}
		n++
	}
	return &found, found
}
