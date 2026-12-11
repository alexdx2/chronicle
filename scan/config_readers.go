package scan

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Who reads a configuration document (W13b part 4, A1). A value a document gives a name is a binding only
// when the repository's code reads the document, in one of three ways:
//
//	named  a string literal of a source file names the document: its path segments, read from the end, equal
//	       the document's last segments, the file name at least ("config/prod.json", "./prod.json"); a literal
//	       with interpolated parts names a document when it matches with each interpolated part standing for
//	       one or more characters inside one segment ("config/{env}.yaml"). A named document is read whole.
//	key    a string literal spells the entry's key as the document nests it (two or more segments, compared the
//	       way normConfigKey compares keys), or the key of any length stands inside a ${...} placeholder of a
//	       literal. A literal that is the name argument of an environment read reads the environment, never a
//	       document.
//	env    an environment file whose variable a source file of a service reads (decided by the graph, which
//	       knows who owns a file; the scan hands it the reads, ConfigHosts.EnvReads). A read is an environment
//	       read the lexicon tells, or a string literal that is nothing but the variable's name, of two or more
//	       words ("BW_OUTAGE_URL"): no list of functions has to know the language that reads it.
//
// The pass looks at EVERY source file of the repository (lexed once, scan/sources.go), so the answer does not
// depend on which files a run reads again.

// placeholderNameRe is the name of a ${name} or ${name:default} placeholder.
var placeholderNameRe = regexp.MustCompile(`\$\{\s*([A-Za-z0-9_.\-]+)\s*(?::-?[^}]*)?\}`)

// keyLiteralRe is what a literal that spells a nested key looks like.
var keyLiteralRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:\-]*$`)

// readerSite is the first place (file order, then line order) something is read.
type readerSite struct {
	file string
	line int
}

// segPat is one path segment of a literal: a plain text, or a pattern when it holds an interpolated part.
type segPat struct {
	text string
	re   *regexp.Regexp // nil for a plain segment
}

func (s segPat) match(seg string) bool {
	if s.re != nil {
		return s.re.MatchString(seg)
	}
	return s.text == seg
}

type pathLiteral struct {
	segs []segPat
	site readerSite
}

// readerIndex is everything the source files of the repository say that can make a document read.
type readerIndex struct {
	named    map[string][]pathLiteral // plain literals by their last segment
	namedPat []pathLiteral            // literals with interpolated parts
	keys     map[string]readerSite    // nested key literals, by normConfigKey
	holders  map[string]readerSite    // names inside ${...} placeholders, by normConfigKey
	envReads []graph.EnvRead
	envSeen  map[string]int // name and file -> index in envReads
	envRoot  func(chain []string) bool
	envCall  func(callee []string) bool
	lx       *lexicon.Lexicon
	// wrappers are the functions that hand a parameter of their own to an environment read
	// (`func getEnv(key, fb)` holding `os.Getenv(key)`): the name of the function and the position of
	// the parameter. A literal at that position in a call of the function is an environment read too.
	wrappers map[string]int
	// litCalls are the calls with a literal that reads as an environment name, kept until every file is
	// read and the wrappers are known.
	litCalls []litCall
}

type litCall struct {
	name string
	pos  int
	env  string
	file string
	line int
}

// maxLitCalls bounds what the wrapper pass remembers.
const maxLitCalls = 50000

func newReaderIndex(lx *lexicon.Lexicon) *readerIndex {
	return &readerIndex{
		named: map[string][]pathLiteral{}, keys: map[string]readerSite{}, holders: map[string]readerSite{},
		envSeen: map[string]int{}, lx: lx, wrappers: map[string]int{},
		envRoot: func(chain []string) bool { _, ok := lx.DottedSuffix("env_roots", chain); return ok },
		envCall: func(callee []string) bool { _, ok := lx.DottedSuffix("env_calls", callee); return ok },
	}
}

// collectReaders lexes every source file of the repository once and decides, for each entry of a document,
// how the code reads it; it also lists the environment reads for the graph (the reader of an environment
// file's entry).
func collectReaders(t *graph.ConfigHosts, ss *sourceStore, files []string) {
	lx := lexicon.Default()
	hasDocEntry := false
	for _, list := range [][]graph.ConfigEntry{t.Entries, t.HostValues, t.EnvDocs} {
		for i := range list {
			if lx.ConfigDocument(list[i].File) {
				hasDocEntry = true
				break
			}
		}
	}
	idx := newReaderIndex(lx)
	for _, p := range files {
		if lx.ConfigDocument(p) || lx.InSkippedDir(p) {
			continue
		}
		f, _, ok := ss.lex(p)
		if !ok {
			// a language no family lists: the fallback syntax still tells its string literals
			raw, read := ss.read(p)
			if !read {
				continue
			}
			if f = lexis.ScanFallback(p, raw, lx); !f.Known() {
				continue
			}
		}
		idx.addFile(f, p)
	}
	idx.addWrapperReads()
	sort.SliceStable(idx.envReads, func(i, j int) bool {
		a, b := idx.envReads[i], idx.envReads[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Name < b.Name
	})
	t.EnvReads = idx.envReads
	if !hasDocEntry {
		return
	}
	// an address with a scheme and a bare host under an address name are read the same way
	for _, list := range [][]graph.ConfigEntry{t.Entries, t.HostValues, t.EnvDocs} {
		for i := range list {
			e := &list[i]
			if !lx.ConfigDocument(e.File) {
				continue
			}
			if r := idx.readerOf(e); r != nil {
				e.Reader = r
			}
		}
	}
}

// addFile reads one source file: its path literals, its key literals and placeholders, its environment reads.
func (x *readerIndex) addFile(f *lexis.File, p string) {
	envArg := map[int]bool{} // literals that are the name argument of an environment read
	// calls: os.Getenv("X"), env("X"), env::var("X")
	for _, c := range f.Calls {
		if c.Decl || len(c.Args) == 0 {
			continue
		}
		if !x.envCall(c.Callee) {
			x.noteLitCall(f, p, c)
			continue
		}
		a := c.Args[0]
		if a.Str < 0 || a.Str >= len(f.Strs) {
			x.noteWrapper(f, c, a)
			continue
		}
		s := f.Strs[a.Str]
		envArg[a.Str] = true
		if !s.HasInterp() && validEnvName(s.Value()) {
			x.addEnvRead(s.Value(), p, s.Line)
		}
	}
	// member and index forms: process.env.X, os.environ["X"]
	toks := f.Toks
	for i, tk := range toks {
		switch {
		case tk.Kind == lexis.Ident && i >= 2 && tokPunct(toks[i-1], ".") && !(i+1 < len(toks) && tokPunct(toks[i+1], "(")):
			if chain := chainBefore(toks, i-1); len(chain) > 0 && x.envRoot(chain) && validEnvName(tk.Text) {
				x.addEnvRead(tk.Text, p, tk.Line)
			}
		case tk.Kind == lexis.Str && tk.Str >= 0 && i >= 2 && tokPunct(toks[i-1], "["):
			if chain := chainBefore(toks, i-1); len(chain) > 0 && x.envRoot(chain) {
				s := f.Strs[tk.Str]
				envArg[tk.Str] = true
				if !s.HasInterp() && validEnvName(s.Value()) {
					x.addEnvRead(s.Value(), p, s.Line)
				}
			}
		}
	}
	for si, s := range f.Strs {
		if envArg[si] {
			continue
		}
		site := readerSite{file: p, line: s.Line}
		// placeholders: ${a.b.c} and ${a.b.c:default}, in the text of the literal the language leaves as it is
		// written. Where the language itself fills ${x} in (a template string), x is a variable of the code,
		// not a key of a document: the lexer has made it an interpolated part, and it is not looked at.
		if s.End-s.Off <= 4096 {
			for _, part := range s.Parts {
				if part.IsExpr || !strings.Contains(part.Lit, "${") {
					continue
				}
				for _, m := range placeholderNameRe.FindAllStringSubmatch(part.Lit, -1) {
					k := normConfigKeyOf(m[1])
					if _, ok := x.holders[k]; !ok {
						x.holders[k] = site
					}
				}
			}
		}
		if s.HasInterp() {
			if pl, ok := interpPathLiteral(s, site); ok {
				x.namedPat = append(x.namedPat, pl)
			}
			continue
		}
		v := s.Value()
		if len(v) == 0 || len(v) > 300 {
			continue
		}
		// the whole name of a variable, spelled: a read of it by whatever takes the literal
		if spelledEnvName(v) {
			x.addSpelledRead(v, p, s.Line)
		}
		// a nested key: two or more segments once compared the way normConfigKey compares
		if len(v) <= 200 && keyLiteralRe.MatchString(v) {
			if k := normConfigKeyOf(v); strings.Contains(k, ":") {
				if _, ok := x.keys[k]; !ok {
					x.keys[k] = site
				}
			}
		}
		if pl, ok := plainPathLiteral(v, site); ok {
			last := pl.segs[len(pl.segs)-1].text
			x.named[last] = append(x.named[last], pl)
		} else if f.Family == lexicon.FallbackFamily {
			if pl, ok := sigilPathLiteral(v, x.lx.FamiliesFallback.VarSigils, site); ok {
				x.namedPat = append(x.namedPat, pl)
			}
		}
	}
}

// noteWrapper records the function around an environment read whose name is one of its own parameters.
func (x *readerIndex) noteWrapper(f *lexis.File, c lexis.Call, a lexis.Arg) {
	name := strings.TrimSpace(a.Text)
	if a.Str >= 0 || !validEnvName(name) {
		return
	}
	for sc := c.Scope; sc > 0 && sc < len(f.Scopes); sc = f.Scopes[sc].Parent {
		s := f.Scopes[sc]
		if s.Kind != lexis.ScopeFunc {
			continue
		}
		for i, prm := range s.Params {
			if prm == name && s.Name != "" {
				if _, ok := x.wrappers[s.Name]; !ok {
					x.wrappers[s.Name] = i
				}
				return
			}
		}
		return
	}
}

// noteLitCall keeps a call that passes a literal shaped like an environment name.
func (x *readerIndex) noteLitCall(f *lexis.File, p string, c lexis.Call) {
	if len(c.Callee) == 0 || len(x.litCalls) >= maxLitCalls {
		return
	}
	for i, a := range c.Args {
		if i > 3 {
			break
		}
		if a.Str < 0 || a.Str >= len(f.Strs) || f.Strs[a.Str].HasInterp() {
			continue
		}
		if v := f.Strs[a.Str].Value(); validEnvName(v) {
			x.litCalls = append(x.litCalls, litCall{name: c.Callee[len(c.Callee)-1], pos: i, env: v, file: p, line: f.Strs[a.Str].Line})
		}
	}
}

// addWrapperReads turns the literals handed to a wrapper into environment reads.
func (x *readerIndex) addWrapperReads() {
	for _, lc := range x.litCalls {
		if pos, ok := x.wrappers[lc.name]; ok && pos == lc.pos {
			x.addEnvRead(lc.env, lc.file, lc.line)
		}
	}
	x.litCalls = nil
}

// addEnvRead records a read the lexicon tells; it replaces a spelled name of the same file.
func (x *readerIndex) addEnvRead(name, file string, line int) {
	k := name + "\x00" + file
	if i, ok := x.envSeen[k]; ok {
		if x.envReads[i].Spelled {
			x.envReads[i] = graph.EnvRead{Name: name, File: file, Line: line}
		}
		return
	}
	x.envSeen[k] = len(x.envReads)
	x.envReads = append(x.envReads, graph.EnvRead{Name: name, File: file, Line: line})
}

// addSpelledRead records a literal that is nothing but a variable's name, unless the file already reads it.
func (x *readerIndex) addSpelledRead(name, file string, line int) {
	k := name + "\x00" + file
	if _, ok := x.envSeen[k]; ok {
		return
	}
	x.envSeen[k] = len(x.envReads)
	x.envReads = append(x.envReads, graph.EnvRead{Name: name, File: file, Line: line, Spelled: true})
}

func tokPunct(t lexis.Tok, s string) bool {
	return (t.Kind == lexis.Punct || t.Kind == lexis.Op) && t.Text == s
}

// chainBefore reads the dotted chain of identifiers that ends right before the token at i (a `.` or a `[`):
// process.env for `process.env.X` and `process.env["X"]`.
func chainBefore(toks []lexis.Tok, i int) []string {
	var rev []string
	j := i - 1
	for j >= 0 && toks[j].Kind == lexis.Ident {
		rev = append(rev, toks[j].Text)
		if j >= 2 && tokPunct(toks[j-1], ".") {
			j -= 2
			continue
		}
		break
	}
	for a, b := 0, len(rev)-1; a < b; a, b = a+1, b-1 {
		rev[a], rev[b] = rev[b], rev[a]
	}
	return rev
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvName(s string) bool { return envNameRe.MatchString(s) }

// spelledNameRe is a variable's name of two or more words: words of letters and digits joined by
// underscores, the first starting with a letter. One word alone ("PORT", "url") says too little to be read
// as the name of a variable wherever a literal holds it.
var spelledNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(?:_[A-Za-z0-9]+)+$`)

func spelledEnvName(s string) bool { return len(s) <= 120 && spelledNameRe.MatchString(s) }

// normConfigKeyOf spells a key the way the table compares keys.
func normConfigKeyOf(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	k = strings.ReplaceAll(k, "__", ":")
	return strings.ReplaceAll(k, ".", ":")
}

// pathSegments splits a literal path into its segments: no empty segment, no `.`, no leading `..`.
func pathSegments(s string) []string {
	s = strings.ReplaceAll(s, "\\", "/")
	var out []string
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

// plainPathLiteral is a literal that can name a file: no space, and a last segment that carries an extension
// (a dot after its first byte) or is a dot file.
func plainPathLiteral(v string, site readerSite) (pathLiteral, bool) {
	if strings.ContainsAny(v, " \t\r\n\"'`<>|*?{}$") || strings.Contains(v, "://") {
		return pathLiteral{}, false
	}
	segs := pathSegments(v)
	if len(segs) == 0 {
		return pathLiteral{}, false
	}
	last := segs[len(segs)-1]
	if !strings.Contains(last, ".") {
		return pathLiteral{}, false
	}
	pl := pathLiteral{site: site}
	for _, s := range segs {
		pl.segs = append(pl.segs, segPat{text: s})
	}
	return pl, true
}

// sigilPathLiteral reads a literal of a file the fallback syntax reads (a language no family lists, so the
// lexer cannot tell what its strings interpolate): a variable written with a sigil of the fallback row
// inside a path ("config/$env_name.json", "config/${env}.json") stands for one or more characters of one
// segment, like an interpolated part. The literal text keeps a dot in its last segment; a literal with no
// such variable is not one of these.
func sigilPathLiteral(v string, sigils []string, site readerSite) (pathLiteral, bool) {
	if len(sigils) == 0 || strings.ContainsAny(v, " \t\r\n\"'`<>|*?") || strings.Contains(v, "://") {
		return pathLiteral{}, false
	}
	segs := pathSegments(v)
	if len(segs) == 0 {
		return pathLiteral{}, false
	}
	pl := pathLiteral{site: site}
	vars, litDot := 0, false
	for si, seg := range segs {
		var re strings.Builder
		re.WriteString("^")
		plain := true
		for i := 0; i < len(seg); {
			n := sigilVarLen(seg[i:], sigils)
			if n == 0 {
				if seg[i] == '.' && si == len(segs)-1 {
					litDot = true
				}
				re.WriteString(regexp.QuoteMeta(seg[i : i+1]))
				i++
				continue
			}
			re.WriteString(`[^/]+`)
			plain = false
			vars++
			i += n
		}
		re.WriteString("$")
		if plain {
			pl.segs = append(pl.segs, segPat{text: seg})
			continue
		}
		rx, err := regexp.Compile(re.String())
		if err != nil {
			return pathLiteral{}, false
		}
		pl.segs = append(pl.segs, segPat{re: rx})
	}
	if vars == 0 || !litDot || strings.ContainsAny(v, "{}") && !strings.Contains(v, "${") {
		return pathLiteral{}, false
	}
	return pl, true
}

// sigilVarLen is the length of a variable at the start of s: a sigil and a name, or a sigil and a name in
// braces; 0 when s starts with none.
func sigilVarLen(s string, sigils []string) int {
	for _, g := range sigils {
		if g == "" || !strings.HasPrefix(s, g) {
			continue
		}
		rest := s[len(g):]
		if strings.HasPrefix(rest, "{") {
			if end := strings.IndexByte(rest, '}'); end > 1 && validEnvName(rest[1:end]) {
				return len(g) + end + 1
			}
			continue
		}
		n := 0
		for n < len(rest) && (rest[n] == '_' || rest[n] >= '0' && rest[n] <= '9' || rest[n] >= 'a' && rest[n] <= 'z' || rest[n] >= 'A' && rest[n] <= 'Z') {
			n++
		}
		if n > 0 && !(rest[0] >= '0' && rest[0] <= '9') {
			return len(g) + n
		}
	}
	return 0
}

// interpPathLiteral is a literal with interpolated parts that can name files: the literal text keeps a dot in
// its last segment; each interpolated part stands for one or more characters inside one segment. A first
// segment that is nothing but an interpolated part (the directory the code was started in) is dropped.
func interpPathLiteral(s lexis.StrLit, site readerSite) (pathLiteral, bool) {
	var segs [][]lexis.StrPart
	cur := []lexis.StrPart{}
	for _, part := range s.Parts {
		if part.IsExpr {
			cur = append(cur, part)
			continue
		}
		lit := strings.ReplaceAll(part.Lit, "\\", "/")
		for k, piece := range strings.Split(lit, "/") {
			if k > 0 {
				segs = append(segs, cur)
				cur = []lexis.StrPart{}
			}
			if piece != "" {
				cur = append(cur, lexis.StrPart{Lit: piece})
			}
		}
	}
	segs = append(segs, cur)
	var clean [][]lexis.StrPart
	for _, sg := range segs {
		if len(sg) == 0 {
			continue
		}
		if len(clean) == 0 && len(sg) == 1 && sg[0].IsExpr {
			continue // the directory the program is started in
		}
		if len(sg) == 1 && !sg[0].IsExpr && (sg[0].Lit == "." || sg[0].Lit == "..") {
			continue
		}
		clean = append(clean, sg)
	}
	if len(clean) == 0 {
		return pathLiteral{}, false
	}
	litDot := false
	for _, part := range clean[len(clean)-1] {
		if !part.IsExpr && strings.Contains(part.Lit, ".") {
			litDot = true
		}
	}
	if !litDot {
		return pathLiteral{}, false
	}
	pl := pathLiteral{site: site}
	for _, sg := range clean {
		var re strings.Builder
		re.WriteString("^")
		plain := true
		for _, part := range sg {
			if part.IsExpr {
				re.WriteString(`[^/]+`)
				plain = false
			} else {
				re.WriteString(regexp.QuoteMeta(part.Lit))
			}
		}
		re.WriteString("$")
		if plain {
			var txt strings.Builder
			for _, part := range sg {
				txt.WriteString(part.Lit)
			}
			pl.segs = append(pl.segs, segPat{text: txt.String()})
			continue
		}
		rx, err := regexp.Compile(re.String())
		if err != nil {
			return pathLiteral{}, false
		}
		pl.segs = append(pl.segs, segPat{re: rx})
	}
	return pl, true
}

// namesFile says the literal's segments, read from the end, equal the last segments of the document's path.
func (pl pathLiteral) namesFile(docSegs []string) bool {
	if len(pl.segs) > len(docSegs) {
		return false
	}
	off := len(docSegs) - len(pl.segs)
	for i, sp := range pl.segs {
		if !sp.match(docSegs[off+i]) {
			return false
		}
	}
	return true
}

// readerOf is how the code reads the document an entry stands in, nil when the scan finds no way. The
// environment way is the graph's (it needs to know who owns the files).
func (x *readerIndex) readerOf(e *graph.ConfigEntry) *graph.EntryReader {
	docSegs := strings.Split(e.File, "/")
	base := path.Base(e.File)
	var best *readerSite
	for _, pl := range x.named[base] {
		if pl.namesFile(docSegs) && (best == nil || siteBefore(pl.site, *best)) {
			s := pl.site
			best = &s
		}
	}
	for _, pl := range x.namedPat {
		if pl.namesFile(docSegs) && (best == nil || siteBefore(pl.site, *best)) {
			s := pl.site
			best = &s
		}
	}
	if best != nil {
		return &graph.EntryReader{How: graph.ReaderNamed, File: best.file, Line: best.line}
	}
	k := normConfigKeyOf(e.Key)
	if s, ok := x.keys[k]; ok {
		return &graph.EntryReader{How: graph.ReaderKey, File: s.file, Line: s.line}
	}
	if s, ok := x.holders[k]; ok {
		return &graph.EntryReader{How: graph.ReaderKey, File: s.file, Line: s.line}
	}
	return nil
}

func siteBefore(a, b readerSite) bool {
	if a.file != b.file {
		return a.file < b.file
	}
	return a.line < b.line
}
