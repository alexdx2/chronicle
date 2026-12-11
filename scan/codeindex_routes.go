package scan

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The route model (spec W7 B4): sites, scopes and mounts read with the lexical
// layer. One rule per mechanism, every word a row of the lexicon `routes`
// section:
//
//   - a SITE is a call whose name is a verb word and whose first argument is a
//     path, a registrar call that names the verb in an argument, a chained verb
//     call of a route head, an annotation that holds a verb, or a method whose
//     own name states the verb;
//   - a SCOPE is a type (its own path annotation), a function, a variable a
//     router lives in (its constructor prefix), or the region a mounting call
//     opens (its arguments and trailing block);
//   - a MOUNT says scope T is reachable under prefix P from scope S: a mounting
//     call with a path, a variable derived from another (`g = r.Group("/x")`), a
//     reference to a router inside a mounting call, a call of a function that
//     registers routes, a method with a path and no verb that returns a type
//     (a sub-resource locator), a servlet table row.
//
// Composition is graph/routes.go's; the scan only reads what the code says.

type routeBuilder struct {
	importedMemo map[string][]string // importedFilesOf, by file and name
	lx           *lexicon.Lexicon
	m            *graph.RouteModel
	nodes        map[string]int
	files        map[string]*routeFile

	typeNodes   map[string][]int // type name -> nodes
	funcNodes   map[string][]int // function name -> nodes (made when a scope of the function is needed)
	funcDecls   map[string][]funcDecl
	impls       map[string][]implInfo
	defaults    map[string]string
	varsOf      map[string][]int
	resources   map[int]func() // type node -> its conventional-method sites, made when a register call names the type
	varFunc     map[int]int    // router variable -> the function that declares it
	varScope    map[int]int    // router variable -> the scope that declares it
	pending     []routeRef
	scopeCands  []scopeCand
	unresolved  map[string]bool
	calledNames map[string]bool
	kwCtors     []kwCtor     // constructors that carry a path by keyword (spec W10 D3)
	listNodes   map[int]bool // variables bound to a list or map literal that holds calls (spec W10 D4.1)
	valScope    map[int]int  // a value a chain made -> the lexical scope of its head call (spec W9 R8)
	plain       []plainCall
	methods     []pendingMethod
	noted       map[string]bool
	notes       func(framework, file, reason string)

	code      *graph.CodeIndex
	modRoots  map[string]string // directory of a module manifest -> the module path it states
	appPaths  []unitValue
	globals   []unitGlobal
	versions  []unitVersion
	ctrlVers  []ctrlVersion
	proseSite map[string]graph.PrefixSite
	unitFiles []unitFilePrefix
	servlets  []servletRow
	dry       bool // a dry run reads what is a site without making a scope
	root      string
	envFiles  []string                       // dotenv files of the repository (`.env`, `.env.prod`, `dev.env`)
	envDirs   map[string]map[string][]string // dotenv values by the directory of the file that holds them
	unitDir   func(string) string
}

type funcDecl struct {
	file  string
	scope int
	node  int
}

type implInfo struct {
	file    string
	methods map[string]graph.PrefixSite
}

type routeFile struct {
	declNames map[[2]int]string // funcName's index of declarations written as calls
	path      string
	f         *lexis.File
	raw       []byte
	regions   []routeRegion
	// callCtx: the scope a call of a chain acts on (spec W8 B1), by call offset.
	callCtx map[int]int
	// bound: the offsets of the assignments the flow pass bound to a chain's value.
	bound map[int]bool
	made  bool // the flow pass made a value or a prefix scope in this file
	// configured: the scopes lambdas and blocks open (their parameters configure the value the call makes).
	configured []configured
	// callsBySpan: the calls of the file by the span they cover, built once; carried: carriedPath by call.
	callsBySpan map[[2]int][]int
	byOff       []int
	carried     map[[2]int]carriedAt
	// scopeCalls: calls that open a scope (a lambda or block holding registration sites): never a leaf site (spec W9 R1.5).
	scopeCalls map[int]bool
	// decided: what the data-flow pass decided for a call, by offset ("region", "ref", "prefix"): a lexicon reader runs only on a call it decided nothing for (spec W9 R1.2).
	decided map[int]string
	// nextLink: the call chained on each call (by index), -1 for none; built on first use.
	nextLink []int
	// argSite: the calls (by offset) that register a route on a router they are handed as their first argument
	// (spec W12c D1): the data-flow pass leaves them alone.
	argSite map[int]bool
	// argGroup: the calls (by offset) that make a child router of the router they are handed (spec W12e E2).
	argGroup map[int]argGroup
	// funcDecls: the function scopes of the file by name, line and parent scope, built on first use (declaresFunc).
	funcDecls map[funcDeclKey]bool
}

// funcDeclKey names a function scope the way a call that is really its declaration reads: same name, same line,
// declared in the scope the call stands in.
type funcDeclKey struct {
	name         string
	line, parent int
}

// callsIn lists the indexes of the calls whose offset lies in [from, to), by offset.
func (rf *routeFile) callsIn(from, to int) []int {
	if rf.byOff == nil {
		rf.byOff = make([]int, len(rf.f.Calls))
		for i := range rf.byOff {
			rf.byOff[i] = i
		}
		sort.SliceStable(rf.byOff, func(a, b int) bool { return rf.f.Calls[rf.byOff[a]].Off < rf.f.Calls[rf.byOff[b]].Off })
	}
	lo := sort.Search(len(rf.byOff), func(k int) bool { return rf.f.Calls[rf.byOff[k]].Off >= from })
	hi := lo
	for hi < len(rf.byOff) && rf.f.Calls[rf.byOff[hi]].Off < to {
		hi++
	}
	return rf.byOff[lo:hi]
}

// callsAtSpan lists the indexes of the calls that cover exactly [off, end).
func (rf *routeFile) callsAtSpan(off, end int) []int {
	if rf.callsBySpan == nil {
		rf.callsBySpan = make(map[[2]int][]int, len(rf.f.Calls))
		for i := range rf.f.Calls {
			c := &rf.f.Calls[i]
			rf.callsBySpan[[2]int{c.Off, c.End}] = append(rf.callsBySpan[[2]int{c.Off, c.End}], i)
		}
	}
	return rf.callsBySpan[[2]int{off, end}]
}

type routeRegion struct {
	node       int
	scope      int // lexis scope of a trailing block, -1 for an argument span
	start, end int
}

type routeRef struct {
	file string
	from int
	name string
	text string // the argument as written: `users.router`, `geo.Routes()`
	// register: the call registers a resource on a router
	register bool
	// replace: the mount's prefix option replaces the prefix the router was created with
	replace bool
	site    graph.PrefixSite
	// gen: read by the data-flow pass: mounted only when it resolves to a declaration that registers routes,
	// under prefix (the path of its map pair or of the call) when there is one; parts are the segments written.
	gen    bool
	callee []string
	ownp   bool // the scope the reference is mounted in carries a prefix of its own
	parts  []string
	prefix *graph.RoutePath
	// kwPrefix: the prefix is the call's keyword path (spec W10 D4.2): it applies only to a list value
	kwPrefix bool
}

type plainCall struct {
	file   string
	callee []string
	name   string
	from   int
	// argFrom: the routers the call passes (variables that are scopes); the call mounts the function under them.
	argFrom []int
	lex     int // the innermost region or function around the call, whatever its receiver is
	args    []lexis.Arg
	off     int
	scope   int
	site    graph.PrefixSite
}

type pendingMethod struct {
	site   int
	locate bool // a path with no verb: a locator when the return type is a type of the repository
	ret    string
	node   int
	path   *graph.RoutePath
	psite  graph.PrefixSite
	typeNm string
	iface  bool
	body   bool
	name   string
}

type unitValue struct {
	module string
	path   graph.RoutePath
	site   graph.PrefixSite
	row    lexicon.UnitAnnot
}

type unitGlobal struct {
	dir     string
	file    string
	prefix  string
	exclude []string
	site    graph.PrefixSite
	row     lexicon.UnitCall
	ok      bool
	expr    string
	recv    string // the first name of the receiver of the call (an expression is kept only for the object the unit serves from)
	bound   bool   // the call is the value of an assignment or declaration: it builds a value, it configures nothing
}

type unitVersion struct {
	dir     string
	prefix  string
	defVer  string
	site    graph.PrefixSite
	enabled bool
}

type ctrlVersion struct {
	file      string
	versions  []string
	hasMethod bool
	site      graph.PrefixSite
}

func (b *routeBuilder) node(key string, n graph.RouteNode) int {
	if id, ok := b.nodes[key]; ok {
		return id
	}
	id := len(b.m.Nodes)
	b.m.Nodes = append(b.m.Nodes, n)
	b.nodes[key] = id
	return id
}

func itoaR(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}

func (rf *routeFile) lineText(n int) string {
	t := rf.f.LineText(n)
	if len(t) > 300 {
		t = strings.TrimSpace(t[:300])
	}
	return t
}

func (rf *routeFile) site(line int) graph.PrefixSite {
	return graph.PrefixSite{File: rf.path, Line: line, Text: rf.lineText(line)}
}

// chain lists the ids of the scope and its ancestors, innermost first.
func (rf *routeFile) chain(id int) []int {
	var out []int
	for id >= 0 && id < len(rf.f.Scopes) && len(out) < 64 {
		out = append(out, id)
		id = rf.f.Scopes[id].Parent
	}
	return out
}

func (rf *routeFile) enclosing(id int, kind lexis.ScopeKind) int {
	for _, s := range rf.chain(id) {
		if rf.f.Scopes[s].Kind == kind {
			return s
		}
	}
	return -1
}

// funcName is the name of a function scope: a declaration written as a call
// on the scope's line names it better than the scope does (`fun Route.name(`).
func (rf *routeFile) funcName(s lexis.Scope) string {
	if rf.declNames == nil {
		// the declarations written as calls, by line and scope: one pass per file, not one per function
		rf.declNames = map[[2]int]string{}
		for i := range rf.f.Calls {
			c := &rf.f.Calls[i]
			if c.Decl && c.Name() != "" {
				k := [2]int{c.Line, c.Scope}
				if _, dup := rf.declNames[k]; !dup {
					rf.declNames[k] = c.Name()
				}
			}
		}
	}
	if n, ok := rf.declNames[[2]int{s.Line, s.Parent}]; ok {
		return n
	}
	return s.Name
}

// ---- argument readers ------------------------------------------------------

var (
	quotedRe  = regexp.MustCompile("^(['\"`])(.*)['\"`]$")
	objKeyFmt = `(?:^|[{,\s])%s\s*[:=]\s*(?:['"` + "`" + `]([^'"` + "`" + `]*)['"` + "`" + `]|([A-Za-z_][\w.]*))`
)

func (rf *routeFile) strOf(a lexis.Arg) (string, bool, bool) {
	if a.Str >= 0 && a.Str < len(rf.f.Strs) {
		s := rf.f.Strs[a.Str]
		return s.Value(), s.HasInterp(), true
	}
	return "", false, false
}

// objectKey reads `key: 'value'` out of an options object or `key=value` of a
// keyword argument list written as one text.
func objectKey(text string, keys []string) (val string, expr bool, ok bool) {
	for _, k := range keys {
		re := regexp.MustCompile(strings.ReplaceAll(objKeyFmt, "%s", regexp.QuoteMeta(k)))
		if m := re.FindStringSubmatch(text); m != nil {
			if m[1] != "" || strings.Contains(m[0], "'") || strings.Contains(m[0], `"`) || strings.Contains(m[0], "`") {
				return m[1], false, true
			}
			return m[2], true, true
		}
	}
	return "", false, false
}

// pathOfArg reads an argument as a path: a literal, a path wrapper around a
// literal, or an expression.
func (b *routeBuilder) pathOfArg(rf *routeFile, a lexis.Arg) *graph.RoutePath {
	if sym, ok := b.symbolPath(rf, a); ok {
		return &graph.RoutePath{Text: sym, File: rf.path, Line: a.Line}
	}
	if key, ok := rocketPath(a); ok {
		return &graph.RoutePath{Text: key, File: rf.path, Line: a.Line}
	}
	if v, interp, ok := rf.strOf(a); ok {
		if interp {
			return &graph.RoutePath{Text: strings.TrimSpace(a.Text), Expr: true, File: rf.path, Line: a.Line}
		}
		return &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
	}
	// a concatenation that writes a path piece (`ctx + "/s"`, `base . '/x'`): the value resolver reads it where the
	// route is composed (spec W10 D3)
	if t := strings.TrimSpace(a.Text); a.Name == "" && a.Str < 0 && !a.Fn && len(a.Items) == 0 && len(a.Pairs) == 0 && concatPathRe.MatchString(t) {
		return &graph.RoutePath{Text: t, Expr: true, File: rf.path, Line: a.Line}
	}
	return nil
}

// concatPathRe: an expression of names and string literals joined by an operator, one literal holding a slash.
var concatPathRe = regexp.MustCompile(`^[\w$.@\[\]()]*\s*(?:\+|\.|<>)\s*["'` + "`" + `][^"'` + "`" + `]*/[^"'` + "`" + `]*["'` + "`" + `]|^["'` + "`" + `][^"'` + "`" + `]*/[^"'` + "`" + `]*["'` + "`" + `]\s*(?:\+|\.|<>)\s*[\w$.@\[\]()]+$`)

func shapedPath(p *graph.RoutePath, nargs int) bool {
	return p != nil && !p.Expr && (strings.HasPrefix(p.Text, "/") || p.Text == "" && nargs >= 2)
}

// annotPath reads the path an annotation holds: a named argument of path_args,
// a field of an options object, the first positional value, the first of a list.
func (b *routeBuilder) annotPath(rf *routeFile, a lexis.Annot) *graph.RoutePath {
	for _, arg := range a.Args {
		var text string
		switch {
		case arg.Name != "":
			if !b.lx.RouteWord("path_args", arg.Name) {
				continue
			}
			text = strings.TrimSpace(arg.Text)
		case strings.HasPrefix(strings.TrimSpace(arg.Text), "{") && strings.Contains(arg.Text, ":") && !strings.Contains(arg.Text, "\""):
			if v, ex, ok := objectKey(arg.Text, b.lx.Routes.PathArgs); ok {
				return &graph.RoutePath{Text: v, Expr: ex, File: rf.path, Line: arg.Line}
			}
			continue
		default:
			text = strings.TrimSpace(arg.Text)
		}
		return b.pathOfText(rf, arg, text)
	}
	return nil
}

// pathOfText reads one annotation value: `"x"`, `{"x", "y"}`, `A.B`.
func (b *routeBuilder) pathOfText(rf *routeFile, arg lexis.Arg, text string) *graph.RoutePath {
	if arg.Str >= 0 {
		if v, interp, ok := rf.strOf(arg); ok && !interp {
			return &graph.RoutePath{Text: v, File: rf.path, Line: arg.Line}
		}
	}
	t := strings.Trim(strings.TrimSpace(text), "{}[]")
	t = strings.TrimSpace(t)
	if i := topComma(t); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	if q := quotedRe.FindStringSubmatch(t); q != nil && !strings.ContainsAny(q[2], "\"'`") {
		if strings.Contains(q[2], "${") && !strings.HasPrefix(q[2], "${") && q[1] != "`" {
			return &graph.RoutePath{Text: q[2], File: rf.path, Line: arg.Line}
		}
		return &graph.RoutePath{Text: q[2], File: rf.path, Line: arg.Line}
	}
	if t == "" || strings.Contains(t, "=") && !strings.Contains(t, "+") {
		return nil
	}
	// a concatenation of literals and constants, or a constant
	return &graph.RoutePath{Text: t, Expr: true, File: rf.path, Line: arg.Line}
}

func topComma(s string) int {
	depth := 0
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if q != 0 {
			if c == q {
				q = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			q = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

var wordRe2 = regexp.MustCompile(`[A-Za-z]+`)

// annotVerbs reads the verbs of the verb arguments of an annotation.
func (b *routeBuilder) annotVerbs(a lexis.Annot) []string {
	var out []string
	for _, arg := range a.Args {
		if arg.Name == "" || !b.lx.RouteWord("verb_args", arg.Name) {
			continue
		}
		for _, w := range wordRe2.FindAllString(arg.Text, -1) {
			if v := b.lx.RouteVerb(w); v != "" && v != "ANY" {
				out = append(out, v)
			}
		}
	}
	return out
}

func uniqStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---- building --------------------------------------------------------------

// collectRouteModel reads the engine's files and fills t.RouteModel and the unit prefixes.
func collectRouteModel(t *graph.ConfigHosts, ss *sourceStore, files []string, modFiles map[string][]string, moduleDir func(string) string) {
	lx := lexicon.Default()
	b := &routeBuilder{valScope: map[int]int{}, unresolved: map[string]bool{}, lx: lx, m: &graph.RouteModel{}, nodes: map[string]int{}, files: map[string]*routeFile{},
		typeNodes: map[string][]int{}, funcNodes: map[string][]int{}, funcDecls: map[string][]funcDecl{}, impls: map[string][]implInfo{},
		defaults: map[string]string{}, varsOf: map[string][]int{}, noted: map[string]bool{}, code: t.Code,
		modRoots: map[string]string{}, varFunc: map[int]int{}, varScope: map[int]int{}, resources: map[int]func(){},
		notes: func(fw, file, reason string) { t.NoteRoute(fw, file, reason) }}
	root := ss.root
	b.root = root
	b.unitDir = func(f string) string {
		if d := moduleDir(f); d != "." {
			return d
		}
		return ""
	}
	fileSet := map[string]bool{}
	for _, p := range files {
		fileSet[p] = true
		if base := path.Base(p); base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") {
			b.envFiles = append(b.envFiles, p)
		}
	}
	b.readManifests(root, files)
	t.EnvDirs = b.envTable()
	var engine []string
	for _, p := range files {
		if lx.EngineFile(p) && isRouteScanned(p) {
			engine = append(engine, p)
		}
	}
	// files no extension lists, read as the family their content proves (spec W9 R7)
	adm, admRows := admitWithRows(ss, lx, files)
	b.m.Ledger = append(b.m.Ledger, admRows...)
	if len(adm) > 0 {
		ss.virtual = adm
		for _, p := range sortedMapKeys(adm) {
			engine = append(engine, p)
		}
	}
	for _, p := range engine {
		f, raw, ok := ss.lex(p)
		if !ok {
			continue
		}
		slim := *f // the store's model stays whole; the route model keeps what phase 2 needs
		if dead := graph.DeadRanges(f); len(dead) > 0 {
			// code the file's own constants rule out registers nothing (spec W8 K5): its calls are read as declarations
			slim.Calls = append([]lexis.Call(nil), f.Calls...)
			for _, r := range dead {
				for i := range slim.Calls {
					if slim.Calls[i].Line >= r.From && slim.Calls[i].Line <= r.To {
						slim.Calls[i].Decl = true
					}
				}
				b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: p, Line: r.Guard, Code: graph.CodeDeadBranch, Detail: r.Why, Outcome: graph.OutcomeDropped})
			}
		}
		rf := &routeFile{path: p, f: &slim, raw: raw}
		b.scanFile(rf, moduleDir(p))
		b.fsRoutes(rf)
		rf.f.Toks = nil
		b.files[p] = rf
	}
	b.resolve(t, fileSet)
	b.applyKwCtors()
	b.pruneFlow()
	b.reach(moduleDir)
	b.holders()
	b.reachGraph(files, fileSet, moduleDir)
	t.RouteReach = b.m.Reach
	b.units(t, root, files, modFiles, moduleDir)
	b.m.Mounts = append(b.m.Mounts, b.servletMounts(root, files, moduleDir)...)
	dirs := map[string]bool{}
	for _, p := range files {
		dirs[moduleDir(p)] = true
	}
	t.UnitDirs = sortedMapKeys(dirs)
	if len(b.m.Sites) > 0 || len(b.m.Mounts) > 0 {
		b.m.UnitDirs = t.UnitDirs
		t.RouteModel = b.m
	}
}

func (b *routeBuilder) note(file, reason string) {
	k := file + "\x00" + reason
	if b.noted[k] {
		return
	}
	b.noted[k] = true
	b.notes("routes", file, reason)
}

func (b *routeBuilder) typeNode(rf *routeFile, s lexis.Scope) int {
	return b.node(rf.path+"#type#"+itoaR(s.ID), graph.RouteNode{File: rf.path, Kind: "type", Name: s.Name})
}

func (b *routeBuilder) funcNode(rf *routeFile, id int) int {
	s := rf.f.Scopes[id]
	return b.node(rf.path+"#func#"+itoaR(id), graph.RouteNode{File: rf.path, Kind: "func", Name: rf.funcName(s), Inert: b.unregistered(rf, id)})
}

// unregistered says the function carries a registering annotation (lexicon routes.registered_funcs)
// but its type carries none of the holder annotations: the framework never reads it.
func (b *routeBuilder) unregistered(rf *routeFile, id int) bool {
	for _, row := range b.lx.Routes.RegisteredFuncs {
		registers := false
		for _, a := range rf.f.Annots {
			if a.Target == id && hasKey(row.Annots, a.Name) {
				registers = true
			}
		}
		if !registers {
			continue
		}
		ts := rf.enclosing(id, lexis.ScopeType)
		if ts < 0 {
			return false
		}
		for _, a := range rf.f.Annots {
			if a.Target == ts && hasKey(row.Holders, a.Name) {
				return false
			}
		}
		return true
	}
	return false
}

func (b *routeBuilder) varNode(rf *routeFile, declScope int, name string) int {
	key := rf.path + "#var#" + itoaR(declScope) + "#" + name
	if id, ok := b.nodes[key]; ok {
		return id
	}
	id := b.node(key, graph.RouteNode{File: rf.path, Kind: "var", Name: name})
	b.varsOf[rf.path] = append(b.varsOf[rf.path], id)
	b.varScope[id] = declScope
	if fs := rf.enclosing(declScope, lexis.ScopeFunc); fs >= 0 {
		b.varFunc[id] = b.funcNode(rf, fs)
	}
	return id
}

// incoming lists the mounts that reach a scope.
func (b *routeBuilder) incoming(n int) []int {
	var out []int
	for i, mt := range b.m.Mounts {
		if mt.To == n {
			out = append(out, i)
		}
	}
	return out
}

func (b *routeBuilder) fileNode(rf *routeFile) int {
	return b.node(rf.path+"#file", graph.RouteNode{File: rf.path, Kind: "file"})
}

// findDecl finds the assignment that declares name in the scope chain of scope.
func (rf *routeFile) findDecl(scope int, name string) (int, bool) {
	for _, s := range rf.chain(scope) {
		for _, a := range rf.f.Assigns {
			if a.Name == name && a.Recv == "" && a.Scope == s && (a.Kind == "decl" || a.Kind == "assign") {
				return s, true
			}
		}
		// a parameter of the function shadows what an outer scope declares
		if sc := rf.f.Scopes[s]; sc.Kind == lexis.ScopeFunc {
			for _, p := range sc.Params {
				if p == name {
					return 0, false
				}
			}
		}
	}
	return 0, false
}

// ctx is the scope a call lives in: the variable its receiver names when the
// file declares it, else the region it stands in, else the function around it.
func (b *routeBuilder) ctx(rf *routeFile, c lexis.Call) int {
	if b.dry {
		return 0
	}
	if n, ok := rf.callCtx[c.Off]; ok {
		return n
	}
	if len(c.Callee) >= 2 {
		if n, ok := b.recvVar(rf, c.Scope, c.Callee[0]); ok {
			return n
		}
	}
	if r := rf.regionAt(c); r >= 0 {
		return r
	}
	n := b.funcCtx(rf, c.Scope)
	if len(c.Callee) >= 2 && b.m.Nodes[n].Kind == "func" {
		b.noteParamFn(rf, c, n)
	}
	return n
}

// lexicalCtx is the scope around a call: its region or its function, not the value its receiver names.
func (b *routeBuilder) lexicalCtx(rf *routeFile, c lexis.Call) int {
	if b.dry {
		return 0
	}
	if r := rf.regionAt(c); r >= 0 {
		return r
	}
	return b.funcCtx(rf, c.Scope)
}

// noteParamFn records that a function registers routes on one of its own parameters (spec W8 B4/B6): it serves
// only where something calls it, unless an annotation or decorator on it makes the framework reach it.
func (b *routeBuilder) noteParamFn(rf *routeFile, c lexis.Call, node int) {
	fs := rf.enclosing(c.Scope, lexis.ScopeFunc)
	if fs < 0 || b.m.Nodes[node].ParamFn {
		return
	}
	isParam := false
	for pi, p := range rf.f.Scopes[fs].Params {
		if p == c.Callee[0] && !isParam {
			b.m.Nodes[node].ParamIdx = pi + 1
		}
		isParam = isParam || p == c.Callee[0]
	}
	if !isParam {
		return
	}
	for _, a := range rf.f.Annots {
		if a.Target == fs {
			return
		}
	}
	b.m.Nodes[node].ParamFn = true
}

func (b *routeBuilder) funcCtx(rf *routeFile, scope int) int {
	if fs := rf.enclosing(scope, lexis.ScopeFunc); fs >= 0 {
		return b.funcNode(rf, fs)
	}
	// a registration in the body of a type belongs to the type (spec W8 B3)
	if ts := rf.enclosing(scope, lexis.ScopeType); ts >= 0 && rf.f.Scopes[ts].Name != "" {
		return b.typeNode(rf, rf.f.Scopes[ts])
	}
	return b.fileNode(rf)
}

// regionAt finds the innermost region a call stands in.
func (rf *routeFile) regionAt(c lexis.Call) int {
	best, bestStart := -1, -1
	for _, s := range rf.chain(c.Scope) {
		for _, r := range rf.regions {
			if r.scope == s && r.start > bestStart && r.start < c.Off {
				best, bestStart = r.node, r.start
			}
		}
	}
	for _, r := range rf.regions {
		if r.scope < 0 && c.Off >= r.start && c.Off < r.end && r.start > bestStart {
			best, bestStart = r.node, r.start
		}
	}
	return best
}

// regionAtOff finds the innermost region around an offset in a scope.
func (rf *routeFile) regionAtOff(scope, off int) int {
	return rf.regionAt(lexis.Call{Scope: scope, Off: off})
}

func (rf *routeFile) lineEndOff(line int) int { return rf.f.LineEnd(line) }

func (b *routeBuilder) scanFile(rf *routeFile, module string) {
	f := rf.f
	lx := b.lx
	annotsOf := map[int][]lexis.Annot{}
	for _, a := range f.Annots {
		if a.Target >= 0 {
			annotsOf[a.Target] = append(annotsOf[a.Target], a)
		}
	}
	// text of the file's default export
	if m := b.lx.Pattern("default_export", func() string {
		return `(?m)^\s*(?:` + strings.Join(b.lx.DefaultExportPatterns(), "|") + `)\s+(\w+)\s*;?\s*$`
	}).FindSubmatch(f.Masked()); m != nil {
		b.defaults[rf.path] = string(m[1])
	}
	// 1. types
	typeOf := map[int]int{}
	for _, s := range f.Scopes {
		if s.Kind != lexis.ScopeType || s.Name == "" {
			continue
		}
		id := b.typeNode(rf, s)
		typeOf[s.ID] = id
		b.typeNodes[s.Name] = append(b.typeNodes[s.Name], id)
		for _, a := range annotsOf[s.ID] {
			if lx.RouteWord("path_annots", a.Name) {
				if p := b.annotPath(rf, a); p != nil && b.m.Nodes[id].Own == nil {
					b.expandTokens(rf, p, s, annotsOf[s.ID], "")
					b.m.Nodes[id].Own = p
					b.m.Nodes[id].OwnSite = rf.site(a.Line)
				}
			}
			if row, ok := b.unitAnnot(a.Name); ok {
				if p := b.annotPath(rf, a); p != nil {
					b.appPaths = append(b.appPaths, unitValue{module: module, path: *p, site: rf.site(a.Line), row: row})
				}
			}
			b.ctrlVersion(rf, a, s)
		}
		b.typePrefixMember(rf, s, id)
		b.superPrefix(rf, s, id)
		b.resourceSites(rf, s, id, annotsOf)
		if !s.Interface {
			for _, sup := range supertypes(f, s) {
				im := implInfo{file: rf.path, methods: map[string]graph.PrefixSite{}}
				for _, ms := range f.Scopes {
					if ms.Kind == lexis.ScopeFunc && ms.Parent == s.ID && ms.Name != "" {
						im.methods[ms.Name] = rf.site(ms.Line)
					}
				}
				b.impls[sup] = append(b.impls[sup], im)
			}
		}
	}
	// 2. functions are declared by name
	for _, s := range f.Scopes {
		if s.Kind == lexis.ScopeFunc {
			if n := rf.funcName(s); n != "" {
				b.funcDecls[n] = append(b.funcDecls[n], funcDecl{file: rf.path, scope: s.ID, node: -1})
			}
		}
	}
	b.unitCalls(rf)
	b.kwCtorPrefixes(rf)
	// 3. chains, lambda regions and references from structure; then regions of mounting calls and assignments that make scopes
	b.flow(rf)
	b.assigns(rf)
	var order []int
	for i, c := range f.Calls {
		if _, grp := rf.argGroup[c.Off]; !c.Decl && !grp && !b.declaresFunc(rf, c) && (lx.RouteWord("mount_callers", c.Name()) || b.resourceRow(rf.path, c.Name()) != nil || b.isRouteFileCall(c.Name())) {
			order = append(order, i)
		}
	}
	// outermost first, so an inner call finds its region
	sort.SliceStable(order, func(i, j int) bool { return f.Calls[order[i]].Off < f.Calls[order[j]].Off })
	mountAt := map[int]int{}
	for _, ci := range order {
		c := f.Calls[ci]
		if n, ok := b.resourceCall(rf, c); ok {
			mountAt[ci] = n
			continue
		}
		if b.isRouteFileCall(c.Name()) {
			b.routeFileCall(rf, c)
			continue
		}
		if n, ok := b.mountCall(rf, c); ok {
			mountAt[ci] = n
		}
	}
	// 4. annotation sites
	for _, s := range f.Scopes {
		if s.Kind != lexis.ScopeFunc {
			continue
		}
		b.methodSite(rf, s, annotsOf[s.ID], typeOf)
	}
	// annotations of a method that has no scope of its own (an expression-bodied function)
	orphans := map[int][]lexis.Annot{}
	for _, a := range f.Annots {
		if a.Target >= 0 || !(lx.RouteVerbOfAnnot(a.Name) != "" || lx.RouteWord("path_annots", a.Name)) {
			continue
		}
		ts := -1
		for _, s := range f.Scopes {
			if s.Kind == lexis.ScopeType && s.Line <= a.Line && a.Line <= s.EndLine && (ts < 0 || s.Line >= f.Scopes[ts].Line) {
				ts = s.ID
			}
		}
		if ts < 0 {
			continue
		}
		for ci, c := range f.Calls {
			if c.Decl && c.Scope == ts && c.Line >= a.Line {
				orphans[ci] = append(orphans[ci], a)
				break
			}
		}
	}
	orphanIDs := make([]int, 0, len(orphans))
	for ci := range orphans {
		orphanIDs = append(orphanIDs, ci)
	}
	sort.Ints(orphanIDs)
	for _, ci := range orphanIDs {
		as := orphans[ci]
		c := f.Calls[ci]
		b.methodSite(rf, lexis.Scope{ID: -1, Parent: c.Scope, Kind: lexis.ScopeFunc, Name: c.Name(), Line: c.Line, EndLine: c.EndLine}, as, typeOf)
	}
	b.blockSites(rf)
	b.decoratorSites(rf)
	// 5. call sites and plain calls
	hasRoutes := len(rf.regions) > 0 || rf.made
	var plain []lexis.Call
	annotAt := map[int]bool{}
	for _, a := range f.Annots {
		annotAt[a.Off] = true
	}
	for i, c := range f.Calls {
		if c.Decl || c.Off < 0 || c.Off >= len(f.Mask) || f.Mask[c.Off] || b.declaresFunc(rf, c) {
			continue
		}
		// an attribute `[Get("/x")]` is listed as a call too; it is read as an annotation
		if annotAt[c.Off] && len(c.Callee) == 1 {
			continue
		}
		if _, isMount := mountAt[i]; isMount && !b.alsoSite(c) {
			continue
		}
		if b.implicitRoute(rf, c) || b.callSite(rf, c) {
			hasRoutes = true
			continue
		}
		plain = append(plain, c)
	}
	if hasRoutes {
		for _, c := range plain {
			if lx.IsControlKeyword(c.Name()) || c.Name() == "" {
				continue
			}
			b.plain = append(b.plain, plainCall{file: rf.path, callee: c.Callee, name: c.Name(), from: b.ctx(rf, c), argFrom: b.routerArgs(rf, c), lex: b.lexicalCtx(rf, c), args: c.Args, off: c.Off, scope: c.Scope, site: rf.site(c.Line)})
		}
	}
}

func (b *routeBuilder) unitAnnot(name string) (lexicon.UnitAnnot, bool) {
	for _, a := range b.lx.Routes.UnitPrefix.Annots {
		if a.Name == name {
			return a, true
		}
	}
	return lexicon.UnitAnnot{}, false
}

// alsoSite: a mounting call that also registers a route (route('POST', '/x', h)).
func (b *routeBuilder) alsoSite(c lexis.Call) bool { return b.lx.RouteWord("verb_arg_calls", c.Name()) }

// assigns reads the scopes variables are: a constructor with a prefix option,
// a call that gives the prefix of its result, a variable derived from another.
func (b *routeBuilder) assigns(rf *routeFile) {
	f := rf.f
	for _, a := range f.Assigns {
		if a.Recv != "" || (a.Kind != "decl" && a.Kind != "assign") || a.Expr == "" || rf.bound[a.ExprOff] {
			continue
		}
		end := a.ExprOff + len(a.Expr)
		b.rootRoute(rf, a)
		for _, ci := range rf.callsIn(a.ExprOff, end) {
			c := &f.Calls[ci]
			if c.Decl {
				continue
			}
			for _, arg := range c.Args {
				if p := b.prefixOption(rf, arg); p != nil {
					n := b.varNode(rf, a.Scope, a.Name)
					b.m.Nodes[n].Own, b.m.Nodes[n].OwnSite = p, rf.site(c.Line)
					break
				}
			}
		}
	}
}

// prefixOption reads a prefix passed as an option: `{prefix: '/x'}`, `prefix="/x"`: a keyword argument or an
// entry of an options object whose name has a prefix word (concepts.prefix_words).
func (b *routeBuilder) prefixOption(rf *routeFile, arg lexis.Arg) *graph.RoutePath {
	if arg.Name != "" {
		if !b.lx.PrefixCall(arg.Name) || b.addressKey(arg.Name) {
			return nil
		}
		t := strings.TrimSpace(arg.Text)
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, arg.Name), ""))
		t = strings.TrimSpace(strings.TrimLeft(t, "=:"))
		return b.pathOfText(rf, arg, t)
	}
	for _, pr := range arg.Pairs {
		if !b.lx.PrefixCall(unquoteKey(pr.Key.Text)) || b.addressKey(unquoteKey(pr.Key.Text)) {
			continue
		}
		if v, interp, ok := rf.strOf(pr.Val); ok && !interp && strings.HasPrefix(v, "/") {
			return &graph.RoutePath{Text: v, File: rf.path, Line: arg.Line}
		}
	}
	return nil
}

// mountCall makes the region of a mounting call and the mounts of the routers it names.
func (b *routeBuilder) mountCall(rf *routeFile, c lexis.Call) (int, bool) {
	if len(c.Args) == 0 && !b.hasBlock(rf, c) {
		return 0, false
	}
	if b.lx.RouteWord("verb_arg_calls", c.Name()) && b.verbArgSite(rf, c) {
		return 0, false
	}
	if b.lx.RouteWord("verb_path_calls", c.Name()) {
		if _, _, ok := b.verbPath(rf, c); ok {
			return 0, false
		}
	}
	var prefix *graph.RoutePath
	viaOption := false
	for _, arg := range c.Args {
		if w := b.wrappedPath(rf, arg); w != nil && prefix == nil && arg.Str < 0 {
			prefix = w
			break
		}
		if p := b.pathOfArg(rf, arg); p != nil && (strings.HasPrefix(p.Text, "/") || p.Text == "" && !p.Expr || b.slashlessMount(rf, c, p) || p.Expr && concatPathRe.MatchString(p.Text)) {
			prefix = p
			viaOption = arg.Name != "" && b.lx.PrefixCall(arg.Name)
			break
		}
	}
	if prefix == nil {
		for _, arg := range c.Args {
			if p := b.prefixOption(rf, arg); p != nil {
				prefix = p
				viaOption = arg.Name != ""
				break
			}
		}
	}
	if prefix == nil && len(c.Args) == 0 {
		if t, ok := b.lx.Routes.ResourceBlocks[c.Name()]; ok {
			prefix = &graph.RoutePath{Text: t, File: rf.path, Line: c.Line}
		}
	}
	if prefix == nil && len(c.Args) > 1 && len(c.Args[1].Pairs) == 0 {
		// an identifier in the prefix position (followed by an options object it names what is mounted: `register(plugin, { prefix })`): a constant that reads as a path, else no prefix
		first := strings.TrimSpace(c.Args[0].Text)
		if refName(first) != "" && !strings.Contains(first, "(") {
			prefix = &graph.RoutePath{Text: first, Expr: true, Guess: true, File: rf.path, Line: c.Args[0].Line}
		}
	}
	wrapped := map[int]string{}
	for ai, arg := range c.Args {
		if wp, inner, ok := b.wrapperMount(rf, arg); ok {
			prefix = wp
			wrapped[ai] = inner
		}
	}
	blk := b.blockScope(rf, c)
	if prefix == nil && blk < 0 && len(c.Callee) < 2 {
		return 0, false
	}
	from := b.mountFrom(rf, c)
	node := b.node(rf.path+"#region#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "region", Name: c.Name()})
	b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: from, To: node, Prefix: prefix, Site: rf.site(c.Line)})
	b.fileMounts(rf, c, node)
	start := c.End
	if len(c.Args) > 0 {
		start = c.Args[0].Off
	}
	end := c.End
	reg := routeRegion{node: node, scope: -1, start: start, end: end}
	rf.regions = append(rf.regions, reg)
	if blk >= 0 {
		rf.regions = append(rf.regions, routeRegion{node: node, scope: blk, start: c.Off, end: rf.lineEndOff(rf.f.Scopes[blk].EndLine)})
	}
	for ai, arg := range c.Args {
		text := arg.Text
		if inner, ok := wrapped[ai]; ok {
			text = inner
		} else if len(wrapped) > 0 {
			continue
		}
		if name := refName(text); name != "" {
			b.pending = append(b.pending, routeRef{file: rf.path, from: node, name: name, text: text, site: rf.site(c.Line), replace: viaOption && b.lx.RouteWord("replace_mounts", c.Name()), register: b.lx.RouteWord("viewset_registers", c.Name())})
		}
	}
	return node, true
}

var requireRe = regexp.MustCompile(`^require\(\s*['"]([^'"]*)['"]\s*\)(?:\s*\.\s*\w+)?$`)

// refRe matches an expression that only names something: a name, a member chain, optionally constructed or called
// without arguments. The construction words are the lexicon's.
func refRe() *regexp.Regexp {
	lx := lexicon.Default()
	return lx.Pattern("ref", func() string {
		return `^(?:` + lexicon.Alt(lx.NewPrefixWords()) + `\s+)?([A-Za-z_$][\w$]*)(?:\s*\.\s*[\w$]+)*\s*(?:\(\s*\))?$`
	})
}

// refName is the root identifier of an argument that only names something.
func refName(text string) string {
	t := strings.TrimSpace(text)
	if m := refRe().FindStringSubmatch(t); m != nil {
		return m[1]
	}
	return ""
}

func (b *routeBuilder) hasBlock(rf *routeFile, c lexis.Call) bool { return b.blockScope(rf, c) >= 0 }

// blockScope finds the trailing block of a call: a function scope named like the
// call that opens on the call's line, or a block scope that opens on its last line.
func (b *routeBuilder) blockScope(rf *routeFile, c lexis.Call) int {
	for _, s := range rf.f.Scopes {
		if s.Parent != c.Scope || s.Kind != lexis.ScopeFunc && s.Kind != lexis.ScopeBlock {
			continue
		}
		if s.Kind == lexis.ScopeFunc && s.Name == c.Name() && s.Line == c.Line {
			return s.ID
		}
		// `scope "/x" do ... end`: the block opens on the call's last line
		if s.Kind == lexis.ScopeBlock && (rf.f.Family == "ruby" || rf.f.Family == "elixir") && s.Line == c.EndLine {
			return s.ID
		}
	}
	return -1
}

func (b *routeBuilder) mountFrom(rf *routeFile, c lexis.Call) int {
	if b.dry {
		return 0
	}
	if n, ok := rf.callCtx[c.Off]; ok {
		return n
	}
	if len(c.Callee) >= 2 {
		if n, ok := b.recvVar(rf, c.Scope, c.Callee[0]); ok {
			return n
		}
	}
	if r := rf.regionAt(c); r >= 0 {
		return r
	}
	return b.funcCtx(rf, c.Scope)
}

// verbArgSite reads route('POST', '/x', h): the verb word and the path stand in the arguments.
func (b *routeBuilder) verbArgSite(rf *routeFile, c lexis.Call) bool {
	if vs, _, ok := b.registrarSite(rf, c); ok && len(vs) > 0 {
		return true
	}
	var verb string
	var p *graph.RoutePath
	for _, arg := range c.Args {
		if v, interp, ok := rf.strOf(arg); ok && !interp {
			if w := b.lx.RouteVerb(strings.ToUpper(v)); w != "" && verb == "" && v != "" && strings.ToUpper(v) == v {
				verb = w
				continue
			}
		}
		if p == nil {
			if q := b.pathOfArg(rf, arg); shapedPath(q, 2) && q.Text != "" {
				p = q
			}
		}
	}
	return verb != "" && p != nil
}

func (b *routeBuilder) addSite(rf *routeFile, c lexis.Call, verbs []string, p *graph.RoutePath, line int) {
	b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: line, Text: rf.lineText(line), Node: b.ctx(rf, c),
		Verbs: uniqStrings(verbs), Local: p, Registrar: c.Name()})
}

// callSite reads a call as a registration site.
func (b *routeBuilder) callSite(rf *routeFile, c lexis.Call) bool {
	lx := b.lx
	name := c.Name()
	if rf.scopeCalls[c.Off] {
		return false
	}
	if len(c.Callee) >= 2 && lx.CallWord("non_client", c.Callee[0]) {
		return false
	}
	// route('POST', '/x', h)
	if lx.RouteWord("verb_arg_calls", name) {
		var verb string
		var p *graph.RoutePath
		for _, arg := range c.Args {
			if v, interp, ok := rf.strOf(arg); ok && !interp {
				if w := lx.RouteVerb(v); w != "" && verb == "" && v != "" && !strings.Contains(v, "/") {
					verb = w
					continue
				}
			}
			if p == nil {
				if q := b.pathOfArg(rf, arg); shapedPath(q, 2) && q.Text != "" {
					p = q
				}
			}
		}
		if verb != "" && p != nil {
			b.addSite(rf, c, []string{verb}, p, c.Line)
			return true
		}
	}
	// route({ method: 'GET', url: '/x' })
	if lx.RouteWord("verb_arg_calls", name) || lx.RouteWord("route_head_calls", name) {
		for _, arg := range c.Args {
			t := strings.TrimSpace(arg.Text)
			if !strings.HasPrefix(t, "{") {
				continue
			}
			pv, pe, pok := objectKey(t, lx.Routes.RouteObjectKeys.Path)
			mv, _, mok := objectKey(t, lx.Routes.RouteObjectKeys.Method)
			// an object that only states a verb and an address is a request, not a registration: something handles it
			handled := b.holdsHandler(rf, arg, 0)
			if pok && mok && !pe && handled {
				var verbs []string
				for _, w := range wordRe2.FindAllString(mv, -1) {
					if v := lx.RouteVerb(w); v != "" {
						verbs = append(verbs, v)
					}
				}
				if len(verbs) > 0 {
					b.addSite(rf, c, verbs, &graph.RoutePath{Text: pv, File: rf.path, Line: arg.Line}, c.Line)
					return true
				}
			}
		}
	}
	if b.includeMount(rf, c) {
		return true
	}
	if lx.RouteWord("verb_path_calls", name) {
		if v, p, ok := b.verbPath(rf, c); ok {
			b.addSite(rf, c, []string{v}, p, c.Line)
			return true
		}
	}
	if vs, p, ok := b.registrarSite(rf, c); ok {
		if len(vs) == 0 {
			vs = b.trailingVerbs(rf, c) // `x("/p", h).verbs(GET)` (spec W10 D6.3)
		}
		if len(vs) == 0 {
			vs = b.keywordVerbs(rf, c) // `Leaf("/", run=a, verbs=["GET"])` (spec W10 D4)
		}
		b.addSite(rf, c, vs, p, c.Line)
		return true
	}
	verb := lx.RouteVerb(name)
	if verb == "" {
		return b.structuralSite(rf, c) || b.argRouterSite(rf, c)
	}
	// a verb call with a path of its own
	for _, arg := range c.Args[:min(len(c.Args), 1)] {
		// a path given by keyword (`get(path="/x")`) is a route of a decorated function or of a call that hands a handler over
		if arg.Name != "" && !strings.HasPrefix(strings.TrimSpace(rf.lineText(c.Line)), "@") {
			handled := false
			for _, a := range c.Args[1:] {
				handled = handled || !isLiteralArg(a)
			}
			if !handled && c.Block < 0 {
				continue
			}
		}
		if p := b.pathOfArg(rf, arg); shapedPath(p, len(c.Args)) || b.slashless(rf, c, p) || b.decoratedEmpty(rf, c, p) || b.exprPath(rf, c, p) {
			b.addSite(rf, c, []string{verb}, p, c.Line)
			return true
		}
	}
	// a chained verb of a route head: route('/x').get(h).post(h)
	if c.Chained {
		if p, ok := b.headPath(rf, c); ok {
			b.addSite(rf, c, []string{verb}, p, c.Line)
			return true
		}
	}
	return b.structuralSite(rf, c) || b.argRouterSite(rf, c)
}

// headPath finds the route head a chained call hangs on.
func (b *routeBuilder) headPath(rf *routeFile, c lexis.Call) (*graph.RoutePath, bool) {
	pos := c.Off - 1
	for depth := 0; depth < 8; depth++ {
		for pos >= 0 && (rf.raw[pos] == ' ' || rf.raw[pos] == '\n' || rf.raw[pos] == '\t' || rf.raw[pos] == '\r' || rf.raw[pos] == '.') {
			pos--
		}
		if pos < 0 {
			return nil, false
		}
		var prev *lexis.Call
		for i := range rf.f.Calls {
			if rf.f.Calls[i].End == pos+1 {
				prev = &rf.f.Calls[i]
			}
		}
		if prev == nil {
			return nil, false
		}
		if b.lx.RouteWord("route_head_calls", prev.Name()) && len(prev.Args) > 0 {
			if p := b.pathOfArg(rf, prev.Args[0]); shapedPath(p, 2) {
				return p, true
			}
			return nil, false
		}
		if b.lx.RouteVerb(prev.Name()) == "" {
			return nil, false
		}
		pos = prev.Off - 1
	}
	return nil, false
}

// methodSite reads the annotations of a method as a registration.
func (b *routeBuilder) methodSite(rf *routeFile, s lexis.Scope, annots []lexis.Annot, typeOf map[int]int) {
	lx := b.lx
	ts := rf.enclosing(s.Parent, lexis.ScopeType)
	node := -1
	var tscope lexis.Scope
	if ts >= 0 {
		node = typeOf[ts]
		tscope = rf.f.Scopes[ts]
	}
	name := rf.funcName(s)
	if node < 0 {
		return
	}
	var verbs []string
	var pathAnnot *lexis.Annot
	var verbAnnot *lexis.Annot
	var p *graph.RoutePath
	annotName := ""
	for i := range annots {
		a := annots[i]
		if v := lx.RouteVerbOfAnnot(a.Name); v != "" {
			verbs = append(verbs, v)
			if verbAnnot == nil {
				verbAnnot = &annots[i]
			}
			if q := b.annotPath(rf, a); q != nil && p == nil {
				p = q
				pathAnnot = &annots[i]
			}
			continue
		}
		if lx.RouteWord("path_annots", a.Name) {
			verbs = append(verbs, b.annotVerbs(a)...)
			if q := b.annotPath(rf, a); q != nil && p == nil {
				p = q
				pathAnnot = &annots[i]
			}
			annotName = a.Name
			if verbAnnot == nil && pathAnnot == nil {
				pathAnnot = &annots[i]
			}
		}
	}
	for _, a := range rf.f.Annots {
		if a.Target == ts && lx.RouteWord("path_annots", a.Name) && annotName == "" && !lx.RouteWord("type_marker_annots", a.Name) {
			annotName = a.Name
		}
	}
	if p != nil {
		b.expandTokens(rf, p, tscope, nil, name)
	}
	line := s.Line
	if pathAnnot != nil {
		line = pathAnnot.Line
	} else if verbAnnot != nil {
		line = verbAnnot.Line
	}
	if len(annots) == 0 || (verbAnnot == nil && pathAnnot == nil) {
		// a method whose name states the verb: it serves the path of its type
		if v := lx.RouteVerbMethod(name); v != "" && !tscope.Interface {
			b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: s.Line, Text: rf.lineText(s.Line), Node: node, Verbs: []string{v}, NeedsMount: true, Registrar: name})
		}
		return
	}
	if annotName == "" && verbAnnot != nil {
		annotName = verbAnnot.Name
	}
	verbs = uniqStrings(verbs)
	if len(verbs) == 0 && p == nil {
		return
	}
	site := graph.RouteSite{File: rf.path, Line: line, Text: rf.lineText(line), Node: node, Verbs: verbs, Local: p, Registrar: annotName, Annot: annotName}
	idx := len(b.m.Sites)
	b.m.Sites = append(b.m.Sites, site)
	pm := pendingMethod{site: idx, node: node, name: name, typeNm: tscope.Name, iface: tscope.Interface, body: !s.BodyLess, path: p}
	if len(verbs) == 0 {
		pm.locate = true
		pm.ret = returnType(rf, s)
		if p != nil {
			pm.psite = rf.site(line)
		}
	}
	b.methods = append(b.methods, pm)
	if p != nil && strings.Contains(p.Text, "${") {
		b.proseSite = nil
	}
	// a method of a mapped type: version annotations of methods
	for _, a := range annots {
		if a.Name == lx.Routes.UnitPrefix.VersionSegment.MethodAnnot && lx.Routes.UnitPrefix.VersionSegment.MethodAnnot != "" {
			b.ctrlVers = append(b.ctrlVers, ctrlVersion{file: rf.path, hasMethod: true})
		}
	}
}

// returnType is the type a method declares it returns (Java: the word before the
// name; Kotlin: after the parameter list).
func returnType(rf *routeFile, s lexis.Scope) string {
	line := rf.lineText(s.Line)
	name := rf.funcName(s)
	i := strings.Index(line, name+"(")
	if i < 0 {
		return ""
	}
	before := strings.Fields(strings.NewReplacer("<", " <", ">", "> ").Replace(line[:i]))
	for j := len(before) - 1; j >= 0; j-- {
		w := before[j]
		if lexicon.Default().IsAssignModifier(w) || strings.HasPrefix(w, "@") || lexicon.Default().IsFuncKeyword(w) {
			continue
		}
		w = strings.Trim(w, "<>,?")
		if k := strings.LastIndex(w, "<"); k >= 0 {
			w = w[k+1:]
		}
		if k := strings.LastIndex(w, "."); k >= 0 {
			w = w[k+1:]
		}
		return strings.Trim(w, "<>,?[]")
	}
	return ""
}

func (b *routeBuilder) ctrlVersion(rf *routeFile, a lexis.Annot, s lexis.Scope) {
	v := b.lx.Routes.UnitPrefix.VersionSegment
	if v.TypeAnnotKey == "" || !b.lx.RouteWord("path_annots", a.Name) {
		return
	}
	cv := ctrlVersion{file: rf.path, site: rf.site(a.Line)}
	for _, arg := range a.Args {
		if val, _, ok := objectKey(arg.Text, []string{v.TypeAnnotKey}); ok {
			cv.versions = append(cv.versions, val)
		} else if strings.Contains(arg.Text, v.TypeAnnotKey) && strings.Contains(arg.Text, "[") {
			cv.versions = append(cv.versions, "[]")
		}
	}
	b.ctrlVers = append(b.ctrlVers, cv)
}

// resolve joins the references across files.
func (b *routeBuilder) resolve(t *graph.ConfigHosts, fileSet map[string]bool) {
	m := b.m
	implemented := func(name string) bool { return len(b.impls[name]) > 0 }
	for _, pm := range b.methods {
		s := &m.Sites[pm.site]
		if pm.iface {
			if !implemented(pm.typeNm) {
				s.Client = !pm.body
			} else if ims := b.impls[pm.typeNm]; len(ims) > 0 {
				var hit []graph.PrefixSite
				for _, im := range ims {
					if st, ok := im.methods[pm.name]; ok {
						hit = append(hit, st)
					}
				}
				if len(hit) == 1 {
					h := hit[0]
					s.Serve = &h
				}
			}
		}
		if pm.locate {
			if cands := b.typeNodes[pm.ret]; len(cands) == 1 && pm.ret != "" && pm.ret != pm.typeNm {
				m.Mounts = append(m.Mounts, graph.RouteMount{From: pm.node, To: cands[0], Prefix: pm.path, Site: graph.PrefixSite{File: s.File, Line: s.Line, Text: s.Text}})
				s.Client = true // a locator is no route of its own
				s.Verbs = nil
				s.Registrar = "locator"
			}
		}
	}
	// references inside mounting calls
	for _, r := range b.pending {
		if r.gen {
			continue
		}
		if to, ok := b.refTarget(r); ok && to != r.from {
			if mk := b.resources[to]; mk != nil && r.register {
				mk()
				delete(b.resources, to)
			}
			m.Mounts = append(m.Mounts, graph.RouteMount{From: r.from, To: to, Site: r.site, Replace: r.replace})
		}
	}
	// calls of functions that register routes
	hasSites := map[int]bool{}
	for _, s := range m.Sites {
		hasSites[s.Node] = true
	}
	for _, mt := range m.Mounts {
		hasSites[mt.To] = hasSites[mt.To] || false
	}
	for _, pc := range b.plain {
		rf := b.files[pc.file]
		if rf == nil {
			continue
		}
		decls := b.declsForCall(rf, pc.callee, pc.off)
		if len(decls) != 1 {
			if len(decls) == 0 && len(b.funcDecls[pc.name]) > 0 {
				b.unresolved[pc.name] = true // a call of a name that registers somewhere, resolved to nothing (R5.3)
			}
			continue
		}
		d := decls[0]
		if b.files[d.file] == nil {
			continue
		}
		b.invokedLambdas(rf, pc, d)
		key := d.file + "#func#" + itoaR(d.scope)
		to, ok := b.nodes[key]
		if !ok || to == pc.from || !(hasSites[to] || b.hasRegionIn(to)) {
			continue
		}
		froms := pc.argFrom
		if k := m.Nodes[to].ParamIdx; k > 0 {
			// the function registers on its k-th parameter: the k-th ARGUMENT is the node it goes into (spec W9 R5.2)
			froms = nil
			if a := b.argNode(rf, pc, d, k-1); a >= 0 {
				froms = []int{a}
			}
		} else if len(froms) == 0 {
			froms = []int{pc.from}
		} else if b.declaredInReceiverType(d, froms) {
			// `o.m()` where m is a member of o's own type and registers on an ambient builder: m serves where the
			// call stands, not on o's value (spec W9 R6.1)
			froms = []int{pc.lex}
		}
		for _, from := range froms {
			if from != to {
				m.Mounts = append(m.Mounts, graph.RouteMount{From: from, To: to, Site: pc.site})
			}
		}
	}
	// a function that builds a router serves it: the routers declared inside are reached through the function
	for _, file := range sortedMapKeys(b.varsOf) {
		for _, v := range b.varsOf[file] {
			if fn, ok := b.varFunc[v]; ok && b.nodeUsed(v) && len(b.incoming(v)) == 0 {
				m.Mounts = append(m.Mounts, graph.RouteMount{From: fn, To: v, Site: graph.PrefixSite{}, Via: true})
			}
		}
	}
	b.moduleRouters()
	b.genRefs()
	b.withdrawScopeSites()
}

func (b *routeBuilder) hasRegionIn(node int) bool {
	for _, mt := range b.m.Mounts {
		if mt.From == node {
			return true
		}
	}
	return false
}

var jsExtsR = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts"}

func (b *routeBuilder) importFile(from, spec string) string {
	if !strings.HasPrefix(spec, ".") {
		return ""
	}
	p := path.Clean(path.Join(path.Dir(from), spec))
	stem := p
	if e := path.Ext(p); e == ".js" || e == ".mjs" || e == ".cjs" || e == ".jsx" {
		stem = strings.TrimSuffix(p, e)
	}
	cands := []string{p}
	for _, e := range jsExtsR {
		cands = append(cands, stem+e)
	}
	for _, e := range jsExtsR {
		cands = append(cands, path.Join(p, "index"+e))
	}
	for _, c := range cands {
		if _, ok := b.files[c]; ok {
			return c
		}
	}
	return ""
}

// refTarget finds the scope a name inside a mounting call refers to.
func (b *routeBuilder) refTarget(r routeRef) (int, bool) {
	rf := b.files[r.file]
	if rf == nil {
		return 0, false
	}
	if n, ok := b.qualifiedTarget(r); ok {
		return n, true
	}
	// a variable of the file; one bound to a module is that module's router
	for _, a := range rf.f.Assigns {
		if a.Name == r.name && a.Recv == "" && (a.Kind == "decl" || a.Kind == "assign") {
			if m := requireRe.FindStringSubmatch(strings.TrimSpace(a.Expr)); m != nil {
				if tf := b.importFile(r.file, m[1]); tf != "" {
					return b.exportNode(tf, r.name)
				}
				return 0, false
			}
			if n, ok := b.funcBound(rf, a.Name); ok {
				return n, true
			}
			return b.varNode(rf, a.Scope, a.Name), true
		}
	}
	// an import
	for _, im := range rf.f.Imports {
		for _, n := range im.Names {
			if n != r.name {
				continue
			}
			if tf := b.importFile(r.file, im.Path); tf != "" {
				return b.exportNode(tf, r.name)
			}
		}
	}
	if n, ok := b.importedVar(r.file, r.name, 0); ok {
		return n, true
	}
	if tn := b.typeNodes[r.name]; len(tn) == 1 {
		return tn[0], true
	}
	if d := b.funcDecls[r.name]; len(d) == 1 {
		key := d[0].file + "#func#" + itoaR(d[0].scope)
		if id, ok := b.nodes[key]; ok {
			return id, true
		}
	}
	return 0, false
}

// exportNode picks the router scope a file exports.
func (b *routeBuilder) exportNode(file, local string) (int, bool) {
	if rf := b.files[file]; rf != nil {
		if n, ok := b.funcBound(rf, local); ok {
			return n, true
		}
	}
	if d := b.defaults[file]; d != "" {
		if rf := b.files[file]; rf != nil {
			if n, ok := b.funcBound(rf, d); ok {
				return n, true
			}
		}
	}
	vars := b.varsOf[file]
	var live []int
	for _, v := range vars {
		if b.nodeUsed(v) {
			live = append(live, v)
		}
	}
	if d := b.defaults[file]; d != "" {
		for _, v := range live {
			if b.m.Nodes[v].Name == d {
				return v, true
			}
		}
	}
	for _, v := range live {
		if b.m.Nodes[v].Name == local {
			return v, true
		}
	}
	if len(live) == 1 {
		return live[0], true
	}
	if len(live) > 1 {
		b.note(file, "the file holds several routers and the import does not say which; no prefix applied")
	}
	return 0, false
}

func (b *routeBuilder) nodeUsed(n int) bool {
	for _, s := range b.m.Sites {
		if s.Node == n {
			return true
		}
	}
	for _, mt := range b.m.Mounts {
		if mt.From == n {
			return true
		}
	}
	return false
}

// blockSites reads `get { ... }` inside a region: a verb word that opens a block and has no path
// of its own serves the path of the region.
func (b *routeBuilder) blockSites(rf *routeFile) {
	toks := rf.f.Toks
	for i := 1; i+1 < len(toks); i++ {
		t := toks[i]
		if t.Kind != lexis.Ident || toks[i+1].Kind != lexis.Punct || toks[i+1].Text != "{" || toks[i+1].Line != t.Line {
			continue
		}
		verb := b.lx.RouteVerb(t.Text)
		if verb == "" || verb == "ANY" {
			continue
		}
		p := toks[i-1]
		if p.Line == t.Line && !(p.Kind == lexis.Punct && (p.Text == "{" || p.Text == "}" || p.Text == ";")) {
			continue
		}
		c := lexis.Call{Callee: []string{t.Text}, Scope: scopeAtLine(rf.f, t.Line), Off: t.Off, Line: t.Line}
		if r := rf.regionAt(c); r < 0 {
			continue
		}
		b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: t.Line, Text: rf.lineText(t.Line), Node: b.ctx(rf, c), Verbs: []string{verb}, Registrar: t.Text})
	}
}

func scopeAtLine(f *lexis.File, line int) int {
	best, span := 0, 1<<30
	for _, s := range f.Scopes {
		if s.Line <= line && line <= s.EndLine && s.EndLine-s.Line <= span {
			best, span = s.ID, s.EndLine-s.Line
		}
	}
	return best
}

// filesImporting keeps the files that import a module whose path holds one of the markers.
func (b *routeBuilder) filesImporting(files, markers []string) []string {
	if len(markers) == 0 {
		return files
	}
	var out []string
	for _, f := range files {
		rf := b.files[f]
		if rf == nil {
			continue
		}
		ok := false
		for _, im := range rf.f.Imports {
			for _, mk := range markers {
				if strings.Contains(im.Path, mk) {
					ok = true
				}
			}
		}
		if ok {
			out = append(out, f)
		}
	}
	return out
}

// funcBound finds the function a name is: `function name() {}`, or a name bound to a function expression.
func (b *routeBuilder) funcBound(rf *routeFile, name string) (int, bool) {
	if n, ok := b.defaultFunc(rf, name); ok {
		return n, true
	}
	for _, s := range rf.f.Scopes {
		if s.Kind == lexis.ScopeFunc && s.Parent == 0 && rf.funcName(s) == name {
			return b.funcNode(rf, s.ID), true
		}
	}
	for _, a := range rf.f.Assigns {
		if a.Name != name || a.Recv != "" || a.Scope != 0 || a.Kind != "decl" {
			continue
		}
		// a variable is bound to the value of its whole initializer (spec W9 R2): a function literal nested in a
		// chain or a construction is a handler, never the binding; only an expression that IS the literal binds it
		if !exprIsFuncLiteral(a.Expr) {
			continue
		}
		for _, s := range rf.f.Scopes {
			if s.Kind == lexis.ScopeFunc && s.Parent == a.Scope && s.Name == "" && s.Line >= a.Line && s.Line <= a.EndLine {
				return b.funcNode(rf, s.ID), true
			}
		}
	}
	return 0, false
}

// defaultFunc finds the function a file exports as its default when the importer's name is the file's own
// choice: `export default async function (f) {}`.
func hasPrefixAny(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func (b *routeBuilder) defaultFunc(rf *routeFile, name string) (int, bool) {
	for _, s := range rf.f.Scopes {
		if s.Kind != lexis.ScopeFunc || s.Parent != 0 {
			continue
		}
		lt := strings.TrimSpace(rf.lineText(s.Line))
		if hasPrefixAny(lt, b.lx.Routes.DefaultDecls) && (s.Name == "" || s.Name == name || rf.funcName(s) == name || b.defaults[rf.path] == "") {
			return b.funcNode(rf, s.ID), true
		}
	}
	return 0, false
}

// declaresFunc: `name(args) {` where the family has no trailing blocks is the declaration of a method (a member of
// an object literal or a class), not a call.
func (b *routeBuilder) declaresFunc(rf *routeFile, c lexis.Call) bool {
	if syn, ok := b.lx.Syntax(rf.f.Family); !ok || syn.BlockCalls || len(c.Callee) != 1 {
		return false
	}
	// asked once per call of the file: the scopes are indexed once, a walk per call is quadratic in a dense file
	if rf.funcDecls == nil {
		rf.funcDecls = map[funcDeclKey]bool{}
		for i := range rf.f.Scopes {
			if s := &rf.f.Scopes[i]; s.Kind == lexis.ScopeFunc {
				rf.funcDecls[funcDeclKey{s.Name, s.Line, s.Parent}] = true
			}
		}
	}
	return rf.funcDecls[funcDeclKey{c.Name(), c.Line, c.Scope}]
}

// typePrefixMember reads the prefix a type states by a member of its own (spec W8 B5): an assignment in the
// body of the type whose name has a prefix word (or `path`) and whose value is a path. Only when no annotation
// gave the type a prefix, the member is the only one, and nothing else reads the member (a constant the
// annotations use is the annotation's business).
func (b *routeBuilder) typePrefixMember(rf *routeFile, s lexis.Scope, node int) {
	if b.m.Nodes[node].Own != nil {
		return
	}
	var found []lexis.Assign
	for _, a := range rf.f.Assigns {
		if a.Scope != s.ID || a.Recv != "" || a.Str < 0 || !b.lx.PrefixName(a.Name) {
			continue
		}
		if v, interp, ok := rf.strOf(lexis.Arg{Str: a.Str}); ok && !interp && strings.HasPrefix(v, "/") {
			found = append(found, a)
		}
	}
	if len(found) == 0 {
		return
	}
	if len(found) > 1 {
		b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: found[1].Line, Text: rf.lineText(found[1].Line), Code: "W8-MOUNT-AMBIGUOUS",
			Detail: "the type " + s.Name + " has several members that read as a path prefix; none applied"})
		return
	}
	a := found[0]
	if n := wordCount(rf.f.MaskedBytes(), a.Name); n != 1 {
		return
	}
	v, _, _ := rf.strOf(lexis.Arg{Str: a.Str})
	b.m.Nodes[node].Own = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
	b.m.Nodes[node].OwnSite = rf.site(a.Line)
}

// wordCount counts the occurrences of name as a whole word.
func wordCount(src []byte, name string) int {
	n := 0
	for i := 0; i+len(name) <= len(src); {
		j := bytes.Index(src[i:], []byte(name))
		if j < 0 {
			break
		}
		at := i + j
		before := at == 0 || !isIdentByte(src[at-1])
		after := at+len(name) >= len(src) || !isIdentByte(src[at+len(name)])
		if before && after {
			n++
		}
		i = at + len(name)
	}
	return n
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// configured is a lambda or block that configures a value through its parameters: `make { c -> c.web.rootPath = p }`.
type configured struct {
	call     int // offset of the call whose region the lexicon reader makes (node < 0): the region is found by that key
	params   []string
	off, end int
	node     int
}

// funcLiteralRe matches the start of a function literal. The words that open one and the modifiers that may precede
// it are the lexicon's; the arrow and closure shapes are syntax.
func funcLiteralRe() *regexp.Regexp {
	lx := lexicon.Default()
	return lx.Pattern("func_literal", func() string {
		return `^(?:` + lexicon.Alt(lx.LambdaModifiers) + `\s+)*(?:` + lexicon.Alt(lx.FuncLiteralWords()) + `\b|\|[^|]*\||\([^()]*\)\s*(?::[^=>{]*)?(?:=>|->)|[A-Za-z_$][\w$]*\s*(?:=>|->)|\{[^{}]*->)`
	})
}

// exprIsFuncLiteral says an initializer starts with a function literal: it is that literal and nothing built around it.
func exprIsFuncLiteral(expr string) bool {
	return funcLiteralRe().MatchString(strings.TrimSpace(expr))
}

// declaredInReceiverType says the function is a member of the type the receiver value was constructed from.
func (b *routeBuilder) declaredInReceiverType(d funcDecl, recvs []int) bool {
	f2 := b.files[d.file]
	if f2 == nil || d.scope < 0 || d.scope >= len(f2.f.Scopes) {
		return false
	}
	par := f2.f.Scopes[d.scope].Parent
	if par < 0 || par >= len(f2.f.Scopes) || f2.f.Scopes[par].Kind != lexis.ScopeType {
		return false
	}
	for _, r := range recvs {
		if ct := b.ctorOf(r, 0); ct != "" && ct == f2.f.Scopes[par].Name {
			return true
		}
	}
	return false
}

// holdsHandler says an object literal carries a handler: a function, a reference or a shorthand entry, at its
// own level or inside a nested object (`{ method, path, options: { handler } }`), to depth 2.
func (b *routeBuilder) holdsHandler(rf *routeFile, obj lexis.Arg, depth int) bool {
	if hasShorthandKey(obj.Text) {
		return true
	}
	for _, pr := range obj.Pairs {
		v := pr.Val
		if v.Fn || strings.TrimSpace(v.Text) == "" || v.Str < 0 && len(v.Pairs) == 0 && len(v.Items) == 0 && b.isHandlerArg(rf, v) && !isLiteralArg(v) {
			return true
		}
		if depth < 2 && len(v.Pairs) > 0 && b.holdsHandler(rf, v, depth+1) {
			return true
		}
	}
	return false
}

// hasShorthandKey says an object literal has an entry written as a bare name (`{ url: '/z', handler }`): a reference.
func hasShorthandKey(obj string) bool {
	t := strings.TrimSpace(obj)
	if !strings.HasPrefix(t, "{") || !strings.HasSuffix(t, "}") {
		return false
	}
	t = t[1 : len(t)-1]
	for t != "" {
		i := topComma(t)
		piece := t
		if i >= 0 {
			piece, t = t[:i], t[i+1:]
		} else {
			t = ""
		}
		if p := strings.TrimSpace(piece); p != "" && identRe.MatchString(p) {
			return true
		}
	}
	return false
}

// superPrefix: a type whose supertype is constructed with a path (`class K : Base("/p")`) gives that path to every
// route its methods register (spec W10 D4.4).
func (b *routeBuilder) superPrefix(rf *routeFile, s lexis.Scope, node int) {
	if b.m.Nodes[node].Own != nil || s.Interface {
		return
	}
	sups := supertypes(rf.f, s)
	if len(sups) == 0 {
		return
	}
	for _, c := range rf.f.Calls {
		if c.Decl || c.Line != s.Line || len(c.Args) == 0 || len(c.Callee) != 1 {
			continue
		}
		for _, sup := range sups {
			if sup != c.Name() {
				continue
			}
			if v, interp, ok := rf.strOf(c.Args[0]); ok && !interp && strings.HasPrefix(v, "/") {
				b.m.Nodes[node].Own = &graph.RoutePath{Text: v, File: rf.path, Line: c.Line}
				b.m.Nodes[node].OwnSite = rf.site(c.Line)
				// the methods of the type are served under it
				for _, ms := range rf.f.Scopes {
					if ms.Kind == lexis.ScopeFunc && ms.Parent == s.ID {
						b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: node, To: b.funcNode(rf, ms.ID), Inner: true, Via: true, Gen: true,
							Site: rf.site(c.Line)})
					}
				}
				return
			}
		}
	}
}

// exprPath says a verb call's path is an expression the value resolver reads where the route is composed: a template
// or a concatenation that writes a slash, in a call that goes on to take a handler (spec W10 D3). A path no part of
// which the resolver can fix gives no route.
func (b *routeBuilder) exprPath(rf *routeFile, c lexis.Call, p *graph.RoutePath) bool {
	if p == nil || !p.Expr || len(c.Args) < 2 || !strings.Contains(p.Text, "/") || strings.ContainsAny(p.Text, "\n") {
		return false
	}
	for _, a := range c.Args[1:] {
		if a.Fn || b.isHandlerArg(rf, a) {
			return true
		}
	}
	return false
}

type kwCtor struct {
	key  string // the node key of the variable: made only when something registers on it
	p    *graph.RoutePath
	site graph.PrefixSite
}

// kwCtorPrefixes notes a variable built by a constructor that carries a path by keyword (`pack = Pack("a", lead="/x")`):
// when routes are registered on the variable later, the path is its own prefix, whatever the key is named.
func (b *routeBuilder) kwCtorPrefixes(rf *routeFile) {
	for _, a := range rf.f.Assigns {
		if a.Recv != "" || a.Expr == "" || a.Name == "" || (a.Kind != "decl" && a.Kind != "assign") {
			continue
		}
		for _, i := range rf.callsAtSpan(a.ExprOff, a.ExprOff+len(a.Expr)) {
			c := rf.f.Calls[i]
			if c.Decl || c.Chained || len(c.Callee) != 1 || b.inlineTable(rf, c) || b.handsHolders(rf, c) {
				continue
			}
			var found *graph.RoutePath
			many := false
			for _, ar := range c.Args {
				if ar.Name == "" {
					continue
				}
				va := valueArg(ar)
				if v, interp, ok := rf.strOf(va); ok && !interp && strings.HasPrefix(v, "/") && !strings.Contains(v, "://") {
					many = many || found != nil
					found = &graph.RoutePath{Text: v, File: rf.path, Line: ar.Line}
				} else if ok && interp && strings.Contains(va.Text, "/") && !strings.Contains(va.Text, "://") {
					// an interpolated path: the value resolver reads it where the route is composed
					many = many || found != nil
					found = &graph.RoutePath{Text: strings.TrimSpace(va.Text), Expr: true, File: rf.path, Line: ar.Line}
				}
			}
			if found != nil && !many {
				b.kwCtors = append(b.kwCtors, kwCtor{key: rf.path + "#var#" + itoaR(a.Scope) + "#" + a.Name, p: found, site: rf.site(found.Line)})
			}
		}
	}
}

// applyKwCtors gives the keyword path of a constructor to the variable it built when routes are registered on it.
func (b *routeBuilder) applyKwCtors() {
	for _, k := range b.kwCtors {
		node, ok := b.nodes[k.key]
		if !ok {
			continue
		}
		if own := b.m.Nodes[node].Own; (own == nil || !strings.HasPrefix(own.Text, "/")) && b.nodeUsed(node) {
			b.m.Nodes[node].Own, b.m.Nodes[node].OwnSite = k.p, k.site
		}
	}
}

// handsHolders says a call hands references or tables over by keyword: its keyword path is the prefix of what it
// hands (flowArgs reads it), not the own prefix of the variable the call is assigned to.
func (b *routeBuilder) handsHolders(rf *routeFile, c lexis.Call) bool {
	_, _, ok := b.keywordPath(rf, c)
	return ok
}

// invokedLambdas: a parameter the function calls (`f(root())`) runs the lambda each caller passes there, so the
// sites of that lambda join the scope the call stands in (spec W10 D4.3).
func (b *routeBuilder) invokedLambdas(rf *routeFile, pc plainCall, d funcDecl) {
	df := b.files[d.file]
	if df == nil || d.scope < 0 || d.scope >= len(df.f.Scopes) {
		return
	}
	fs := df.f.Scopes[d.scope]
	pos := 0
	for _, a := range pc.args {
		if a.Name != "" {
			continue
		}
		k := pos
		pos++
		if !a.Fn || a.BodyEnd <= a.BodyOff || k >= len(fs.Params) {
			continue
		}
		to, ok := b.nodes[rf.path+"#fnregion#"+itoaR(a.Off)]
		if !ok {
			// the lexicon read the call: what stands in the lambda is mounted where the call stands; move it to where the
			// function invokes the parameter
			b.moveLambdaMounts(rf, pc, df, fs, fs.Params[k], a)
			continue
		}
		for _, c2 := range df.f.Calls {
			if c2.Decl || len(c2.Callee) != 1 || c2.Name() != fs.Params[k] || c2.Line < fs.Line || c2.Line > maxInt(fs.EndLine, fs.Line) {
				continue
			}
			from := df.regionAt(c2)
			if from < 0 {
				// the call stands in the arguments of a chain link that opened a value (`root().nest("/v", f(root()))`)
				for _, c1 := range df.f.Calls {
					if c1.Decl || c1.Off == c2.Off || c1.Line < fs.Line || c1.Line > maxInt(fs.EndLine, fs.Line) {
						continue
					}
					for _, a1 := range c1.Args {
						if c2.Off >= a1.Off && c2.End <= a1.End {
							if id, ok := b.nodes[df.path+"#value#"+itoaR(c1.Off)]; ok {
								from = id
							}
						}
					}
				}
			}
			if from < 0 {
				from = b.funcNode(df, d.scope)
			}
			if from == to {
				continue
			}
			dup := false
			for _, mt := range b.m.Mounts {
				dup = dup || mt.From == from && mt.To == to
			}
			if !dup {
				b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: from, To: to, Gen: true, Site: pc.site})
				// the lambda runs where the function calls it, not where the caller wrote it
				kept := b.m.Mounts[:0]
				for _, mt := range b.m.Mounts {
					if mt.To == to && mt.From != from && mt.From == pc.from {
						continue
					}
					kept = append(kept, mt)
				}
				b.m.Mounts = kept
			}
		}
	}
}

// moveLambdaMounts re-roots the mounts of the regions inside a lambda argument at the place its function calls it.
func (b *routeBuilder) moveLambdaMounts(rf *routeFile, pc plainCall, df *routeFile, fs lexis.Scope, param string, a lexis.Arg) {
	var from = -1
	for _, c2 := range df.f.Calls {
		if c2.Decl || len(c2.Callee) != 1 || c2.Name() != param || c2.Line < fs.Line || c2.Line > maxInt(fs.EndLine, fs.Line) {
			continue
		}
		from = df.regionAt(c2)
	}
	if from < 0 {
		return
	}
	inside := map[int]bool{}
	for _, r := range rf.regions {
		if r.start >= a.BodyOff && r.start < a.BodyEnd {
			inside[r.node] = true
		}
	}
	for i := range b.m.Mounts {
		mt := &b.m.Mounts[i]
		if mt.From == pc.from && inside[mt.To] && mt.To != from {
			mt.From = from
		}
	}
}
