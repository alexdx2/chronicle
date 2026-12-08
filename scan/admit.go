package scan

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// File admission by content (spec W9 R7). A tracked file whose extension no family lists is lexed with family F
// when F follows from one of: its shebang (the interpreter names F), a load or require statement in it that names
// a file of F in the repository, or a load or require of it from a file of F. The family's extension list gets no
// new rows: the file is read as if it had the extension of the file that proves its family.

var loadStmtRe = regexp.MustCompile(`(?m)^[ \t]*[A-Za-z_][\w.:]*[ \t]*\(?[ \t]*["']([^"'\n]{1,120})["']`)

// admitByContent returns, for each admitted path, the extension its family stands for.
func admitByContent(ss *sourceStore, lx *lexicon.Lexicon, files []string) map[string]string {
	out, _ := admitWithRows(ss, lx, files)
	return out
}

// admitWithRows is admitByContent with a ledger row for every file it admits and every script it leaves unread.
func admitWithRows(ss *sourceStore, lx *lexicon.Lexicon, files []string) (map[string]string, []graph.RouteLedger) {
	fileSet := map[string]bool{}
	for _, p := range files {
		fileSet[p] = true
	}
	var cands []string
	for _, p := range files {
		// a file with an extension no family lists (`config.ru`) is a candidate like an extensionless one
		if lx.FamilyOf(p) != "" || lx.NonCodeExt(p) || lx.IsTestPath(p) || lx.InSkippedDir(p) || lx.Families.Ext[strings.ToLower(path.Ext(p))] != "" {
			continue
		}
		cands = append(cands, p)
	}
	if len(cands) == 0 {
		return nil, nil
	}
	sort.Strings(cands)
	out := map[string]string{}
	why := map[string]string{}
	notCode := map[string]bool{} // a script of an interpreter the lexicon does not list: its strings are no load statements
	exts := lx.EngineExts()
	// resolve names a tracked file of an engine family: relative to the file or to the repository root
	resolve := func(from, lit string) (string, bool) {
		for _, base := range []string{path.Join(path.Dir(from), lit), path.Clean(lit)} {
			if fileSet[base] && lx.EngineFile(base) {
				return base, true
			}
			for _, e := range exts {
				if fileSet[base+e] {
					return base + e, true
				}
			}
		}
		return "", false
	}
	for _, p := range cands {
		raw, ok := ss.read(p)
		if !ok || bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0 {
			continue
		}
		if len(raw) > 2 && raw[0] == '#' && raw[1] == '!' {
			line := string(raw[2:])
			if i := strings.IndexByte(line, '\n'); i >= 0 {
				line = line[:i]
			}
			for _, w := range strings.Fields(line) {
				if e, ok := lx.Families.Interpreters[path.Base(w)]; ok {
					out[p] = e
					why[p] = "its shebang names the interpreter " + path.Base(w)
					break
				}
			}
			if out[p] != "" {
				continue
			}
			notCode[p] = true
			continue
		}
		exts := map[string]int{}
		for _, m := range loadStmtRe.FindAllSubmatch(raw, -1) {
			if t, ok := resolve(p, string(m[1])); ok {
				exts[path.Ext(t)]++
			}
		}
		if len(exts) == 1 {
			for e := range exts {
				out[p] = e
				why[p] = "it loads files of the repository that this family reads"
			}
		}
	}
	// a file of a family that loads the candidate
	pending := map[string][]string{} // base name -> candidates
	for _, p := range cands {
		// a file with an extension of its own that no family lists (a schema, a data file) is never read as source only
		// because a source file names it; an extensionless script is
		if out[p] == "" && !notCode[p] && path.Ext(p) == "" {
			pending[path.Base(p)] = append(pending[path.Base(p)], p)
		}
	}
	if len(pending) > 0 {
		for _, f := range files {
			if !lx.EngineFile(f) || !isRouteScanned(f) {
				continue
			}
			raw, ok := ss.read(f)
			if !ok {
				continue
			}
			hit := false
			for b := range pending {
				if bytes.Contains(raw, []byte(b)) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			for _, m := range loadStmtRe.FindAllSubmatch(raw, -1) {
				lit := string(m[1])
				for _, base := range []string{path.Join(path.Dir(f), lit), path.Clean(lit)} {
					for _, c := range pending[path.Base(base)] {
						if c == base && out[c] == "" {
							out[c] = path.Ext(f)
							why[c] = "it is loaded by " + f
						}
					}
				}
			}
		}
	}
	var rows []graph.RouteLedger
	for _, p := range sortedMapKeys(out) {
		rows = append(rows, graph.RouteLedger{File: p, Line: 1, Text: p, Code: graph.CodeAdmitFile, Detail: "read as source of the family of " + out[p] + ": " + why[p]})
	}
	for _, p := range sortedMapKeys(notCode) {
		rows = append(rows, graph.RouteLedger{File: p, Line: 1, Text: p, Code: graph.CodeAdmitSkip, Detail: "not read as source: its shebang names an interpreter the lexicon does not list"})
	}
	if len(out) == 0 {
		out = nil
	}
	return out, rows
}
