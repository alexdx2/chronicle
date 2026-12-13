package graph

import (
	"crypto/sha256"
	"path/filepath"
	"sort"
	"strings"
)

// GapReport summarizes one ledger. Overflow counts omitted ledger rows of
// all kinds, so a nonzero value means the gap counts are lower bounds.
type GapReport struct {
	Overflow int        `json:"ledger_overflow"`
	Groups   []GapGroup `json:"groups"`
}
type GapGroup struct {
	Code      string      `json:"code"`
	Extension string      `json:"ext"`
	Count     int         `json:"count"`
	Files     int         `json:"files"`
	Samples   []GapSample `json:"samples"`
}
type GapSample struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
	Kind string `json:"kind"`
}

// VocabularyGaps accepts rows in Ledger.Rows order. Keep retry keys only
// for the current file. Never copy raw claims or source snippets into samples.
func VocabularyGaps(rows []Disposition, overflow int) GapReport {
	type groupKey struct{ code, ext string }
	type claim struct {
		code, kind string
		line       int
		digest     [32]byte
	}
	groups := map[groupKey]*GapGroup{}
	seen := map[claim]bool{}
	counted := map[groupKey]bool{}
	var file string
	for _, d := range rows {
		if d.Outcome != OutcomeDropped || !IsVocabularyGap(d.Code) || d.File == "" {
			continue
		}
		if file != d.File {
			file = d.File
			clear(seen)
			clear(counted)
		}
		id := claim{d.Code, d.Kind, d.Line, sha256.Sum256(d.Raw)}
		if seen[id] {
			continue
		}
		seen[id] = true
		key := groupKey{d.Code, strings.ToLower(filepath.Ext(file))}
		g := groups[key]
		if g == nil {
			g = &GapGroup{Code: key.code, Extension: key.ext}
			groups[key] = g
		}
		g.Count++
		if !counted[key] {
			counted[key] = true
			g.Files++
		}
		if len(g.Samples) < 30 {
			g.Samples = append(g.Samples, GapSample{file, d.Line, d.Kind})
		}
	}
	out := GapReport{Overflow: overflow, Groups: make([]GapGroup, 0, len(groups))}
	for _, g := range groups {
		out.Groups = append(out.Groups, *g)
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		a, b := out.Groups[i], out.Groups[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Extension < b.Extension
	})
	return out
}
