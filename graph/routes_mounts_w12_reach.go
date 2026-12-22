package graph

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/manifestkind"
)

// Reach of a fact in a file read with the fallback syntax (spec W12 review 3.1). The route engine's reach covers the
// files of the families it reads; a fallback file has none, so the verifier judges it with the parts the engine
// already has:
//
//	(1) file reach: the file is reached only when a reached file or a manifest names it (an import or include path
//	    the lexer reads, a live string equal to its path or stem, a package or deploy manifest or a script that writes
//	    its path, or the file is an executable script of its own);
//	(2) function reach: a function counts as called only by the calls (lexis.Calls) of reached code that name it,
//	    outside its own span, never a declaration, never a string; the calling code must itself be reached;
//	(3) the shape `name(args) { .. }` with no declaration word is a block call or a declaration: with no call of
//	    the name it is dropped with a reason of its own, so the recall loss is visible.

const (
	maxRepoTextFiles = 20000
	maxReachDepth    = 4
	rawCacheBudget   = 64 << 20
	maxReachNames    = 400000
)

// reached judges a line of a file: the route engine's reach first, then, for a fallback file, file and function reach.
func (mv *mountVerifier) reached(file string, cf *lexis.File, line int) (bool, string, string) {
	if ok, why := mv.c.RouteReach.At(file, line); !ok {
		return false, CodeMountUnreached, why
	}
	if cf == nil || cf.Family != lexicon.FallbackFamily {
		return true, "", ""
	}
	return mv.fallbackReached(file, cf, line, 0, map[string]bool{})
}

// fallbackReached: file reach, then function reach of the scopes that hold the line.
func (mv *mountVerifier) fallbackReached(file string, cf *lexis.File, line, depth int, visiting map[string]bool) (bool, string, string) {
	if mv.c.RouteReach == nil {
		return true, "", "" // no engine reach is known: nothing is judged
	}
	if !mv.fallbackFileReached(file) {
		return false, CodeMountUnreached, "no entry point reaches the file"
	}
	type enc struct {
		sc   lexis.Scope
		size int
	}
	var chain []enc
	for i, sc := range cf.Scopes {
		if i == 0 || sc.Kind != lexis.ScopeFunc || sc.Name == "" || sc.Line > line || maxI(sc.EndLine, sc.Line) < line {
			continue
		}
		chain = append(chain, enc{sc, maxI(sc.EndLine, sc.Line) - sc.Line})
	}
	sort.SliceStable(chain, func(i, j int) bool { return chain[i].size < chain[j].size })
	for _, e := range chain {
		sc := e.sc
		blockCall, definite := mv.openerOf(cf, sc)
		if definite {
			continue // `name("x") { }`: a block call that runs where it stands
		}
		key := file + "\x00" + sc.Name + "\x00" + itoa(sc.Line)
		if visiting[key] {
			return false, CodeMountUnreached, "the func " + sc.Name + " is reached only through itself"
		}
		visiting[key] = true
		ok := false
		if depth < maxReachDepth {
			for _, cr := range mv.callersOf(sc.Name) {
				if cr.file == file && cr.line >= sc.Line && cr.line <= maxI(sc.EndLine, sc.Line) {
					continue
				}
				ccf := mv.g.mountFile(cr.file)
				if ccf == nil || !ccf.Known() {
					continue
				}
				if r, _, _ := mv.reachedAt(cr.file, ccf, cr.line, depth+1, visiting); r {
					ok = true
					break
				}
			}
		}
		delete(visiting, key)
		if !ok {
			if blockCall {
				return false, CodeMountReachAmbig, "a block call or an uncalled declaration: no call of " + sc.Name
			}
			return false, CodeMountUnreached, "the func " + sc.Name + " is referenced by nothing"
		}
	}
	return true, "", ""
}

// reachedAt is reached for a caller's position, inside the recursion.
func (mv *mountVerifier) reachedAt(file string, cf *lexis.File, line, depth int, visiting map[string]bool) (bool, string, string) {
	if ok, why := mv.c.RouteReach.At(file, line); !ok {
		return false, CodeMountUnreached, why
	}
	if cf.Family != lexicon.FallbackFamily {
		return true, "", ""
	}
	return mv.fallbackReached(file, cf, line, depth, visiting)
}

// openerOf finds the call that opens a function scope with no declaration word (`name(args) { .. }`): blockCall says
// there is one; definite says one of its arguments is a literal (a string or a number), which no parameter list holds.
func (mv *mountVerifier) openerOf(cf *lexis.File, sc lexis.Scope) (blockCall, definite bool) {
	for _, c := range cf.Calls {
		if c.Decl || !(c.Block == sc.ID || c.Name() == sc.Name && c.Line == sc.Line) {
			continue
		}
		blockCall = true
		for _, a := range c.Args {
			if a.Str >= 0 || a.Text != "" && numberRe.MatchString(strings.TrimSpace(a.Text)) {
				definite = true
			}
		}
	}
	return
}

// ---- file reach

// fallbackFileReached says a reached file or a manifest names the file (computed once per verifier).
func (mv *mountVerifier) fallbackFileReached(file string) bool {
	if mv.fbReach == nil {
		mv.buildFallbackReach(file)
	}
	return mv.fbReach[file]
}

func (mv *mountVerifier) root() string {
	if mv.c.Root != "" {
		return mv.c.Root
	}
	return ProjectRoot()
}

func (mv *mountVerifier) buildFallbackReach(also string) {
	mv.fbReach = map[string]bool{}
	lx := mv.g.lex()
	files := mv.repoTextFiles()
	named := map[string]bool{}
	addName := func(dir, s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 240 || strings.ContainsAny(s, " \t\r\n") || len(named) > maxReachNames {
			return
		}
		s = strings.TrimPrefix(s, "./")
		named[path.Clean(s)] = true
		if dir != "" && dir != "." {
			named[path.Clean(path.Join(dir, s))] = true
		}
	}
	addFile := func(p string, cf *lexis.File) {
		dir := path.Dir(p)
		for _, im := range cf.Imports {
			addName(dir, im.Path)
		}
		for _, s := range cf.Strs {
			addName(dir, s.Value())
		}
	}
	var candidates, manifests []string
	for _, p := range files {
		if lx.FallbackFile(p) {
			candidates = append(candidates, p)
			continue
		}
		if manifestkind.IsPackage(p) || manifestkind.IsDeploy(p) {
			manifests = append(manifests, p)
			continue
		}
		if isNonRouteSiteFile(p) {
			continue
		}
		if ok, known := mv.c.RouteReach.Files[p]; known && !ok {
			continue
		}
		if cf := mv.g.mountFile(p); cf != nil && cf.Known() {
			addFile(p, cf)
		}
	}
	hasAlso := false
	for _, p := range candidates {
		hasAlso = hasAlso || p == also
	}
	if !hasAlso && lx.FallbackFile(also) {
		candidates = append(candidates, also)
	}
	// a script nothing but the shell runs is an entry of its own: a shebang and an exec bit
	// a manifest or a script that writes the file's path names it
	var scripts []string
	for _, p := range candidates {
		if raw, ok := mv.readBounded(p); ok && bytes.HasPrefix(raw, []byte("#!")) {
			if fi, err := os.Stat(filepath.Join(mv.root(), filepath.FromSlash(p))); err == nil && fi.Mode()&0o111 != 0 {
				mv.fbReach[p] = true
				if cf := mv.g.mountFile(p); cf != nil {
					addFile(p, cf)
				}
			}
			scripts = append(scripts, p)
		}
	}
	mentioned := func(p string) bool {
		for _, m := range append(append([]string{}, manifests...), scripts...) {
			if m == p {
				continue
			}
			raw, ok := mv.rawOf(m)
			if !ok {
				continue
			}
			rel := p
			if d := path.Dir(m); d != "." && strings.HasPrefix(p, d+"/") {
				rel = strings.TrimPrefix(p, d+"/")
			}
			if mentionsPath(raw, rel) {
				return true
			}
		}
		return false
	}
	for round := 0; round < 6; round++ {
		changed := false
		for _, p := range candidates {
			if mv.fbReach[p] {
				continue
			}
			stem := strings.TrimSuffix(p, path.Ext(p))
			if named[p] || named[stem] || mentioned(p) {
				mv.fbReach[p] = true
				changed = true
				if cf := mv.g.mountFile(p); cf != nil {
					addFile(p, cf)
				}
			}
		}
		if !changed {
			break
		}
	}
}

// mentionsPath says the text writes the path as a whole token.
func mentionsPath(raw []byte, p string) bool {
	if p == "" {
		return false
	}
	tokenByte := func(c byte) bool {
		return isWordByte(c) || c == '.' || c == '-' || c == '/'
	}
	for off := 0; off < len(raw); {
		i := bytes.Index(raw[off:], []byte(p))
		if i < 0 {
			return false
		}
		a, b := off+i, off+i+len(p)
		if (a == 0 || !tokenByte(raw[a-1])) && (b >= len(raw) || !tokenByte(raw[b])) {
			return true
		}
		off = a + 1
	}
	return false
}

// ---- the files of the repository, once per verifier

// repoTextFiles lists the source-like files of the repository: the code index's files and the files of the tree that
// are no data, document or output.
func (mv *mountVerifier) repoTextFiles() []string {
	if mv.textFiles != nil {
		return mv.textFiles
	}
	mv.textFiles = []string{}
	seen := map[string]bool{}
	lx := mv.g.lex()
	if mv.c.Code != nil {
		for _, f := range mv.c.Code.Files {
			if !seen[f] && !lx.InSkippedDir(f) {
				seen[f] = true
				mv.textFiles = append(mv.textFiles, f)
			}
		}
	}
	root := mv.root()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(mv.textFiles) >= maxRepoTextFiles {
			return fs.SkipDir
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || lx.SkipDirectory(rel)) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || lx.InSkippedDir(rel) || seen[rel] || lx.NonCodeExt(rel) && !manifestkind.IsPackage(rel) && !manifestkind.IsDeploy(rel) {
			return nil
		}
		seen[rel] = true
		mv.textFiles = append(mv.textFiles, rel)
		return nil
	})
	sort.Strings(mv.textFiles)
	return mv.textFiles
}

// readBounded reads a repository file within the source limits.
func (mv *mountVerifier) readBounded(p string) ([]byte, bool) {
	full := filepath.Join(mv.root(), filepath.FromSlash(p))
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	if max := int64(mv.g.lex().SourceLimits.MaxBytes); max > 0 && fi.Size() > max {
		return nil, false
	}
	raw, err := os.ReadFile(full)
	return raw, err == nil
}

// rawOf is readBounded with a bounded cache: the files a verifier asks for again are read once.
func (mv *mountVerifier) rawOf(p string) ([]byte, bool) {
	if raw, ok := mv.raw[p]; ok {
		return raw, raw != nil
	}
	raw, ok := mv.readBounded(p)
	if !ok {
		raw = nil
	}
	if mv.raw == nil {
		mv.raw = map[string][]byte{}
	}
	if mv.rawBytes+len(raw) <= rawCacheBudget {
		mv.raw[p] = raw
		mv.rawBytes += len(raw)
	}
	return raw, ok
}

// ---- function reach: the calls of a name

type callRef struct {
	file string
	line int
}

// callersOf lists the calls that name a function: calls (never declarations, never calls that open a scope of the
// same name, never strings) of the repository's code files, tests and fixtures left out. One index per name, built
// from the files whose text holds the name.
func (mv *mountVerifier) callersOf(name string) []callRef {
	if out, ok := mv.callers[name]; ok {
		return out
	}
	if mv.callers == nil {
		mv.callers = map[string][]callRef{}
	}
	var out []callRef
	for _, p := range mv.repoTextFiles() {
		if isNonRouteSiteFile(p) || manifestkind.IsPackage(p) || manifestkind.IsDeploy(p) {
			continue
		}
		raw, ok := mv.rawOf(p)
		if !ok || !bytes.Contains(raw, []byte(name)) {
			continue
		}
		cf := mv.g.mountFile(p)
		if cf == nil || !cf.Known() {
			continue
		}
		openers := map[int]bool{} // the lines of the scopes of that name: the call there is the declaration's opener
		for _, sc := range cf.Scopes {
			if sc.Name == name && sc.Kind == lexis.ScopeFunc {
				openers[sc.Line] = true
			}
		}
		for _, c := range cf.Calls {
			if c.Decl || c.Name() != name || openers[c.Line] {
				continue
			}
			if c.Block >= 0 && c.Block < len(cf.Scopes) && cf.Scopes[c.Block].Name == name {
				continue // the opener of a scope of that name is its declaration
			}
			out = append(out, callRef{p, c.Line})
		}
	}
	mv.callers[name] = out
	return out
}
