package graph

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The code index is the repository-wide table of definitions the value
// resolver (values.go) follows across files: constants and assignments outside
// function bodies, functions with their parameters, imports, and the call
// sites of every callee name. scan/codeindex.go builds it with internal/lexis,
// one lexer for every language family; nothing here knows a language or a
// framework. A file that is being resolved is read again with lexis for its
// local names; the index answers only what lives in another file.

// CodeDef is a name bound to an expression: a constant, a class attribute, a
// member of an object literal (Class names the owner), `this.x = …`.
type CodeDef struct {
	File  string
	Class string // enclosing type, or the constant that holds the object literal
	Name  string
	Recv  string // `this`, `self` for a member assignment
	Kind  string // decl | assign | member
	Expr  string // the right-hand side as written (capped)
	Line  int
	Text  string // the declaring line
	Scope int    // scope id in the file's lexis model
	Local bool   // defined inside a function body
	// Value is the literal text when Expr is exactly one literal without
	// interpolation, HasValue says it is one.
	Value    string
	HasValue bool
}

// CodeFunc is a function, method or constructor with its parameter names.
type CodeFunc struct {
	File   string
	Class  string
	Name   string
	Params []string
	Scope  int
	Line   int
}

// CodeCall is one call of a callee name: where it stands and what it passes.
type CodeCall struct {
	File  string
	Line  int
	Scope int
	Args  []CodeArg
	// Recv is the receiver chain of the callee (`a.b.f(x)`: a, b); empty for a bare call.
	Recv []string
}

// CodeArg is one argument of a call site.
type CodeArg struct{ Name, Text string }

// CodeImport is one import of a file.
type CodeImport struct {
	File  string
	Path  string
	Names []string
	// As maps a local alias to the exported name.
	As   map[string]string
	Line int
}

// CodeIndex is the repository's code index.
type CodeIndex struct {
	Defs    []CodeDef
	Funcs   []CodeFunc
	Imports []CodeImport
	Calls   map[string][]CodeCall
	// CappedCalls are the call sites of a name beyond MaxCallersPerName.
	CappedCalls map[string][]CodeCall
	// TypeFiles lists the files that declare a type of each name (a class, struct, interface, ...).
	TypeFiles map[string][]string
	// Files lists every indexed source file (repo-relative, slash separated).
	Files []string

	once        sync.Once
	defsByName  map[string][]int
	funcsByName map[string][]int
	importsOf   map[string][]int
	fileSet     map[string]bool

	impOnce    sync.Once
	byTail     map[string][]string // path without an omittable extension, every "/"-suffix -> files
	dirsByTail map[string][]string // directory, every "/"-suffix -> directories
	stemByTail map[string][]string // path without its extension, every "/"-suffix -> files
	filesByDir map[string][]string
	dirNames   map[string]bool // every directory name of the repository
	memoMu     sync.Mutex
	importMemo map[string][]string
}

func (x *CodeIndex) build() {
	x.once.Do(func() {
		x.defsByName = map[string][]int{}
		x.funcsByName = map[string][]int{}
		x.importsOf = map[string][]int{}
		x.fileSet = map[string]bool{}
		for i, d := range x.Defs {
			x.defsByName[d.Name] = append(x.defsByName[d.Name], i)
		}
		for i, f := range x.Funcs {
			x.funcsByName[f.Name] = append(x.funcsByName[f.Name], i)
		}
		for i, im := range x.Imports {
			x.importsOf[im.File] = append(x.importsOf[im.File], i)
		}
		for _, f := range x.Files {
			x.fileSet[f] = true
		}
	})
}

// DefsNamed lists the definitions called name.
func (x *CodeIndex) DefsNamed(name string) []CodeDef {
	if x == nil {
		return nil
	}
	x.build()
	var out []CodeDef
	for _, i := range x.defsByName[name] {
		out = append(out, x.Defs[i])
	}
	return out
}

// FuncsNamed lists the functions called name.
func (x *CodeIndex) FuncsNamed(name string) []CodeFunc {
	if x == nil {
		return nil
	}
	x.build()
	var out []CodeFunc
	for _, i := range x.funcsByName[name] {
		out = append(out, x.Funcs[i])
	}
	return out
}

// ImportsOf lists the imports of one file.
func (x *CodeIndex) ImportsOf(file string) []CodeImport {
	if x == nil {
		return nil
	}
	x.build()
	var out []CodeImport
	for _, i := range x.importsOf[file] {
		out = append(out, x.Imports[i])
	}
	return out
}

// importExts are the extensions an import specifier may omit, in the order a
// module system tries them.
var importExts = []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py", ".rb", ".php", ".go", ".kt", ".java", ".cs", ".rs",
	"/index.ts", "/index.tsx", "/index.js", "/__init__.py", "/mod.rs"}

// pathTails maps every "/"-suffix of key (the key itself included) to val.
func pathTails(m map[string][]string, key, val string) {
	m[key] = append(m[key], val)
	for i := 0; i < len(key); i++ {
		if key[i] == '/' && i+1 < len(key) {
			m[key[i+1:]] = append(m[key[i+1:]], val)
		}
	}
}

// buildImportIndexes fills the lookup tables ResolveImport reads. They are
// built once, on first use: a repository of N files costs O(N x depth), and a
// lookup costs a map access, whatever the number of import sites.
func (x *CodeIndex) buildImportIndexes() {
	x.impOnce.Do(func() {
		x.byTail = map[string][]string{}
		x.dirsByTail = map[string][]string{}
		x.stemByTail = map[string][]string{}
		x.filesByDir = map[string][]string{}
		x.dirNames = map[string]bool{}
		for _, f := range x.Files {
			for _, e := range importExts {
				if strings.HasSuffix(f, e) {
					pathTails(x.byTail, strings.TrimSuffix(f, e), f)
				}
			}
			stem := strings.TrimSuffix(f, path.Ext(f))
			pathTails(x.stemByTail, stem, f)
			d := path.Dir(f)
			if _, ok := x.filesByDir[d]; !ok {
				pathTails(x.dirsByTail, d, d)
				for _, seg := range strings.Split(d, "/") {
					x.dirNames[seg] = true
				}
			}
			x.filesByDir[d] = append(x.filesByDir[d], f)
		}
		x.importMemo = map[string][]string{}
	})
}

// FilesInDir lists the indexed files that sit directly in dir.
func (x *CodeIndex) FilesInDir(dir string) []string {
	if x == nil {
		return nil
	}
	x.buildImportIndexes()
	return x.filesByDir[path.Clean(dir)]
}

// ResolveImport maps an import specifier written in file to the repository
// files it names: a relative path (`./x`, `../x.js`, `.x`), a dotted module or
// class (`a.b.C`, `a::b`), a package path whose tail is a repository
// directory (a Go import). Which bare specifiers are repository paths at all,
// and which files may be named from `from`, is the lexicon's imports section:
// a specifier never resolves to a file of another language group, and a bare
// specifier of a package ecosystem (`axios`, `net/http`) stays outside the
// repository. Empty when nothing in the repository matches. Answers are
// memoised: a relative specifier depends on the directory of from, a bare one
// on its language group only.
func (x *CodeIndex) ResolveImport(from, spec string) []string {
	if x == nil || spec == "" {
		return nil
	}
	x.build()
	x.buildImportIndexes()
	spec = strings.TrimSpace(spec)
	rule, group, hasRule := lexicon.Default().ImportRuleOf(from)
	rel := strings.HasPrefix(spec, ".")
	key := strconv.Itoa(group) + "|" + spec
	if rel {
		key = strconv.Itoa(group) + "|" + path.Dir(from) + "|" + spec
	}
	x.memoMu.Lock()
	if v, ok := x.importMemo[key]; ok {
		x.memoMu.Unlock()
		return v
	}
	x.memoMu.Unlock()
	out := x.resolveImport(from, spec, rule, group, hasRule)
	x.memoMu.Lock()
	x.importMemo[key] = out
	x.memoMu.Unlock()
	return out
}

// RootedLocal says a bare specifier names a path from a root of the repository (a TypeScript baseUrl import,
// `src/graphql/wrapper`) whether or not a file answers to it: its first element is a directory of the
// repository, which no package of an ecosystem is. A nil index cannot say.
func (x *CodeIndex) RootedLocal(from, spec string) bool {
	if x == nil || spec == "" || strings.HasPrefix(spec, ".") {
		return false
	}
	x.build()
	x.buildImportIndexes()
	rule, _, ok := lexicon.Default().ImportRuleOf(from)
	if !ok || rule.Bare != "rooted" {
		return false
	}
	first := spec
	if i := strings.IndexAny(first, "/."); i >= 0 {
		first = first[:i]
	}
	return x.dirNames[first]
}

func (x *CodeIndex) sameGroup(f string, group int, hasRule bool) bool {
	if !hasRule {
		return true
	}
	_, g, ok := lexicon.Default().ImportRuleOf(f)
	return ok && g == group
}

func (x *CodeIndex) resolveImport(from, spec string, rule lexicon.ImportRule, group int, hasRule bool) []string {
	var cands []string
	rel := false
	switch {
	case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
		rel = true
		cands = append(cands, path.Join(path.Dir(from), spec))
	case strings.HasPrefix(spec, ".") && !strings.Contains(spec, "/"):
		// python relative: .x / ..x.y
		rel = true
		dots := len(spec) - len(strings.TrimLeft(spec, "."))
		dir := path.Dir(from)
		for i := 1; i < dots; i++ {
			dir = path.Dir(dir)
		}
		cands = append(cands, path.Join(dir, strings.ReplaceAll(strings.TrimLeft(spec, "."), ".", "/")))
	default:
		bare := spec
		aliased := false
		for _, p := range rule.AliasPrefixes {
			if strings.HasPrefix(bare, p) {
				bare, aliased = strings.TrimPrefix(bare, p), true
				break
			}
		}
		if hasRule && rule.Bare == "rooted" && !aliased {
			first := bare
			if i := strings.IndexAny(first, "/."); i >= 0 {
				first = first[:i]
			}
			if !x.dirNames[first] {
				return nil
			}
		}
		cands = append(cands, strings.ReplaceAll(strings.ReplaceAll(bare, "::", "/"), ".", "/"))
		if strings.Contains(bare, "/") {
			cands = append(cands, bare)
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(f string) {
		if !seen[f] && x.sameGroup(f, group, hasRule) {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, c := range cands {
		c = strings.TrimSuffix(c, "/")
		// `./x.js` names x.ts in a TypeScript project
		stem := c
		if e := path.Ext(c); e == ".js" || e == ".jsx" || e == ".mjs" || e == ".cjs" {
			stem = strings.TrimSuffix(c, e)
		}
		for _, base := range []string{c, stem} {
			for _, e := range importExts {
				if f := base + e; x.fileSet[f] {
					add(f)
				}
			}
		}
		if rel {
			continue
		}
		// the import names a module by a path from some source root: the
		// repository file whose path ends with it
		for _, f := range x.byTail[c] {
			add(f)
		}
		if len(out) == 0 {
			// a package directory (Go): every file of the directory
			for _, d := range x.dirsByTail[c] {
				for _, f := range x.filesByDir[d] {
					add(f)
				}
			}
		}
		if len(out) == 0 && hasRule && rule.TailFallback {
			// a class imported by its fully qualified name whose directories differ from
			// its package: the last two path elements
			if parts := strings.Split(c, "/"); len(parts) >= 2 {
				for _, f := range x.stemByTail[strings.Join(parts[len(parts)-2:], "/")] {
					add(f)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// ImportedFiles returns the repository files a name of file's imports comes
// from: the files of every import statement that lists name (or, for a
// whole-module import, whose module stem is name).
func (x *CodeIndex) ImportedFiles(file, name string) []string {
	var out []string
	for _, im := range x.ImportsOf(file) {
		hit := false
		for _, n := range im.Names {
			if n == name {
				hit = true
			}
		}
		if !hit {
			stem := path.Base(strings.TrimRight(im.Path, "/"))
			stem = strings.TrimSuffix(stem, path.Ext(stem))
			if i := strings.LastIndexAny(im.Path, "./:"); i >= 0 && i < len(im.Path)-1 {
				if tail := im.Path[i+1:]; tail == name {
					hit = true
				}
			}
			if stem == name {
				hit = true
			}
		}
		if hit {
			fs := x.ResolveImport(file, im.Path)
			// a member import (`import a.b.Paths.TRIPS`, `use a::b::C`): the file is the parent
			for p := im.Path; len(fs) == 0 && strings.ContainsAny(p, ".:/"); {
				i := strings.LastIndexAny(p, ".:/")
				p = strings.TrimRight(p[:i], ".:/")
				if p == "" {
					break
				}
				fs = x.ResolveImport(file, p)
			}
			out = append(out, fs...)
		}
	}
	return out
}

var (
	enumTailRe  = regexp.MustCompile(`,\s*([A-Za-z_]\w*)\s*=\s*('[^'\n]*'|"[^"\n]*"|` + "`[^`\\n]*`" + `)`)
	blockLineRe = regexp.MustCompile(`^\s*([A-Za-z_]\w*)\s*(?:[\w.*\[\]]+\s*)?=\s*(.+?)\s*$`)
)

const maxDefExpr = 400

// indexTypes names the type scopes seen (a call of one is a constructor call).
type indexTypes map[string]bool

// AddFile records what one lexed file defines. It keeps no reference to the
// lexical model: the index holds only the compact tables.
func (x *CodeIndex) AddFile(f *lexis.File, types indexTypes) {
	if f == nil || !f.Known() {
		return
	}
	x.Files = append(x.Files, f.Path)
	if x.Calls == nil {
		x.Calls = map[string][]CodeCall{}
	}
	typeName := func(scope int) string {
		if ts := typeScopeOf(f, scope); ts >= 0 {
			return f.Scopes[ts].Name
		}
		return ""
	}
	for _, s := range f.Scopes {
		switch {
		case s.Kind == lexis.ScopeFunc && s.Name != "":
			x.Funcs = append(x.Funcs, CodeFunc{File: f.Path, Class: typeName(s.ID), Name: s.Name, Params: s.Params, Scope: s.ID, Line: s.Line})
		case s.Kind == lexis.ScopeType && s.Name != "":
			if types != nil {
				types[s.Name] = true
			}
			if x.TypeFiles == nil {
				x.TypeFiles = map[string][]string{}
			}
			if fl := x.TypeFiles[s.Name]; len(fl) == 0 || fl[len(fl)-1] != f.Path {
				x.TypeFiles[s.Name] = append(fl, f.Path)
			}
		}
	}
	for _, im := range f.Imports {
		x.Imports = append(x.Imports, CodeImport{File: f.Path, Path: im.Path, Names: im.Names, As: im.As, Line: im.Line})
	}
	add := func(a lexis.Assign, class, expr string, line int, str int) {
		d := CodeDef{File: f.Path, Class: class, Name: a.Name, Recv: a.Recv, Kind: a.Kind, Line: line, Scope: a.Scope,
			Local: a.Scope >= 0 && a.Scope < len(f.Scopes) && (f.Scopes[a.Scope].Kind == lexis.ScopeFunc || f.Scopes[a.Scope].Kind == lexis.ScopeBlock)}
		if len(expr) > maxDefExpr {
			expr = expr[:maxDefExpr]
		}
		d.Expr = expr
		d.Text = lineText(f, line)
		if str >= 0 && str < len(f.Strs) && !f.Strs[str].HasInterp() {
			d.Value, d.HasValue = f.Strs[str].Value(), true
		}
		if !d.HasValue {
			if q := strings.TrimSpace(expr); len(q) >= 2 && (q[0] == '\'' || q[0] == '"') && q[len(q)-1] == q[0] && !strings.ContainsAny(q[1:len(q)-1], "'\"\\") {
				d.Value, d.HasValue = q[1:len(q)-1], true
			}
		}
		x.Defs = append(x.Defs, d)
	}
	for _, a := range f.Assigns {
		local := a.Scope >= 0 && a.Scope < len(f.Scopes) && (f.Scopes[a.Scope].Kind == lexis.ScopeFunc || f.Scopes[a.Scope].Kind == lexis.ScopeBlock)
		literal := a.Str >= 0 && a.Str < len(f.Strs) && !f.Strs[a.Str].HasInterp()
		if local && !isRecv(a.Recv) && !literal {
			continue
		}
		class := ownerOf(f, a)
		if a.Kind == "member" && class == "" {
			continue
		}
		if local {
			class = ""
		}
		expr := a.Expr
		if a.Str < 0 && a.Scope >= 0 && a.Scope < len(f.Scopes) && f.Scopes[a.Scope].Kind == lexis.ScopeType {
			// an enum written on one line: `A = 'q.a', B = 'q.b'`
			if tails := enumTailRe.FindAllStringSubmatchIndex(expr, -1); len(tails) > 0 {
				for _, m := range tails {
					b := a
					b.Name = expr[m[2]:m[3]]
					add(b, class, expr[m[4]:m[5]], a.Line, -2)
					x.Defs[len(x.Defs)-1].Value, x.Defs[len(x.Defs)-1].HasValue = strings.Trim(expr[m[4]:m[5]], "'\"`"), true
				}
				expr = expr[:tails[0][0]]
			}
		}
		add(a, class, expr, a.Line, a.Str)
	}
	for _, c := range f.Calls {
		name := c.Name()
		if (name == "const" || name == "var") && c.Off >= 0 && c.End <= len(f.Src) && !c.Decl {
			// a const/var block: one definition per line
			for i, ln := range strings.Split(string(f.Src[c.Off:c.End]), "\n") {
				if m := blockLineRe.FindStringSubmatch(strings.TrimPrefix(strings.TrimSpace(ln), name+"(")); m != nil {
					a := lexis.Assign{Name: m[1], Kind: "decl", Scope: c.Scope, Str: -1}
					add(a, "", strings.TrimRight(m[2], ")"), c.Line+i, -2)
					v := &x.Defs[len(x.Defs)-1]
					if q := strings.TrimRight(m[2], ")"); len(q) >= 2 && (q[0] == '"' || q[0] == '`') && q[len(q)-1] == q[0] && !strings.ContainsAny(q[1:len(q)-1], "\"`") {
						v.Value, v.HasValue = q[1:len(q)-1], true
					}
				}
			}
			continue
		}
		if c.Decl || name == "" || len(c.Args) == 0 && !types[name] && !(name[0] >= 'A' && name[0] <= 'Z') {
			continue
		}
		cc := CodeCall{File: f.Path, Line: c.Line, Scope: c.Scope}
		if len(c.Callee) > 1 && !c.Chained {
			cc.Recv = c.Callee[:len(c.Callee)-1]
		} else if c.Chained {
			cc.Recv = []string{"()"} // the receiver is the value of another call: nothing names it
		}
		for _, a := range c.Args {
			t := a.Text
			if len(t) > 240 {
				t = t[:240]
			}
			cc.Args = append(cc.Args, CodeArg{Name: a.Name, Text: t})
		}
		x.Calls[name] = append(x.Calls[name], cc)
	}
}

// MaxCallersPerName bounds the call sites kept for one callee name, a safety
// bound for memory on a repository where one name is called ten thousand
// times. Callers over it are not lost silently: CappedCalls keeps each one so
// the resolver writes a ledger row per caller and does not collapse the
// wrapper's own sink.
const MaxCallersPerName = 4096

// Finish drops the call sites of names that no function or type of the
// repository declares (nothing can follow a parameter into them) and bounds
// the rest at MaxCallersPerName.
func (x *CodeIndex) Finish(types indexTypes) {
	declared := map[string]bool{}
	for _, f := range x.Funcs {
		declared[f.Name] = true
		if f.Class != "" && isCtorName(f.Name) {
			declared[f.Class] = true
		}
	}
	for t := range types {
		declared[t] = true
	}
	for n, cs := range x.Calls {
		if !declared[n] {
			delete(x.Calls, n)
		} else if len(cs) > MaxCallersPerName {
			if x.CappedCalls == nil {
				x.CappedCalls = map[string][]CodeCall{}
			}
			x.CappedCalls[n] = cs[MaxCallersPerName:]
			x.Calls[n] = cs[:MaxCallersPerName]
		}
	}
	sort.Strings(x.Files)
}

// NewIndexTypes returns the scratch set AddFile and Finish share.
func NewIndexTypes() indexTypes { return indexTypes{} }

// CallReaches says a call of the name fn is a call of the function declared in file (inside the type class when it
// is a method): the call is in the same file, in a file that imports the declaring file, or in the same directory,
// and its receiver is the file's own, an import of the file, the type, or a variable built from the type. The same
// name on an unrelated receiver is another function.
func (x *CodeIndex) CallReaches(cc CodeCall, file, class, fn string) bool {
	if x == nil {
		return true
	}
	imports := func() bool {
		for _, im := range x.ImportsOf(cc.File) {
			for _, f := range x.ResolveImport(cc.File, im.Path) {
				if f == file {
					return true
				}
			}
		}
		return false
	}
	same := cc.File == file
	// a bare call of a name that the repository declares once (a function, or the constructor of a type) is a call of it,
	// however the package reaches it (a workspace alias, an ambient import)
	if len(cc.Recv) == 0 && len(x.FuncsNamed(fn))+len(x.TypeFiles[fn]) <= 1 {
		return true
	}
	if !same && path.Dir(cc.File) != path.Dir(file) && !imports() {
		return false
	}
	if len(cc.Recv) == 0 {
		if same || path.Dir(cc.File) == path.Dir(file) {
			return true
		}
		// a bare call of another file: the name is imported from it, or the import brings the module's names
		for _, f := range x.ImportedFiles(cc.File, fn) {
			if f == file {
				return true
			}
		}
		for _, im := range x.ImportsOf(cc.File) {
			if len(im.Names) == 0 {
				for _, f := range x.ResolveImport(cc.File, im.Path) {
					if f == file {
						return true
					}
				}
			}
		}
		return false
	}
	root := cc.Recv[0]
	for _, w := range lexicon.Default().SelfWordsAll() {
		if root == w {
			return same || class == ""
		}
	}
	if class != "" && (root == class || len(cc.Recv) == 1 && x.builtFrom(cc.File, root, class)) {
		return true
	}
	if class != "" && len(x.FuncsNamed(fn)) == 1 {
		return true // a method nothing else declares: the receiver's type is not needed
	}
	if class == "" {
		// a function of a module: reached through the module's name
		for _, f := range x.ImportedFiles(cc.File, root) {
			if f == file {
				return true
			}
		}
	}
	return false
}

// builtFrom says a definition of name in the file is written from a construction of the type.
func (x *CodeIndex) builtFrom(file, name, class string) bool {
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])` + regexp.QuoteMeta(class) + `(?:$|[^A-Za-z0-9_$])`)
	for _, d := range x.DefsNamed(name) {
		if d.File == file && re.MatchString(d.Expr) {
			return true
		}
	}
	return false
}
