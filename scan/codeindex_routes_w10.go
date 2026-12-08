package scan

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/manifestkind"
)

// Reachability from entry points, independent of composition (spec W10 D5). The call, reference and import
// graph of the unit's files is walked from its entry points: a function the runtime starts, a statement that
// runs at the top of a file nobody imports, an annotated or decorated declaration, an override of an external
// type, a file a container command or a process file names. A holder (a function, a type, a value) nothing
// references serves nothing; a unit with no entry point at all keeps everything served.

type declRef struct {
	name   string
	kind   string // func | type | value
	lo, hi int
	scope  int
}

var w10IdentRe = regexp.MustCompile(`[A-Za-z_$][A-Za-z0-9_$]*`)

// w10DottedRe: a string made of names joined by dots, colons or slashes; w10SplitRe cuts it.
var w10DottedRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(?:[.:/][A-Za-z_][A-Za-z0-9_-]*)+$`)
var w10SplitRe = regexp.MustCompile(`[.:/]`)

// modulePathNames says the leading names of a dotted reference spell the end of the module path of a file
// (`app`, `jobs` for app/jobs.py), with the extension and an index name cut off.
func modulePathNames(file string, lead []string) bool {
	if len(lead) == 0 {
		return false
	}
	mod := strings.TrimSuffix(file, path.Ext(file))
	mod = strings.TrimSuffix(strings.TrimSuffix(mod, "/index"), "/__init__")
	want := strings.Join(lead, "/")
	return mod == want || strings.HasSuffix(mod, "/"+want)
}

// topDecls lists what a file declares at its top level (a function not nested in a function, a type, a
// file-scope value) by name.
func (b *routeBuilder) topDecls(rf *routeFile) []declRef {
	var out []declRef
	for _, s := range rf.f.Scopes {
		name := rf.funcName(s)
		if name == "" || len(name) < 2 {
			continue
		}
		switch s.Kind {
		case lexis.ScopeFunc:
			if rf.enclosing(s.Parent, lexis.ScopeFunc) >= 0 || rf.enclosing(s.Parent, lexis.ScopeType) >= 0 {
				continue // a nested function is reached with its parent, a method with its type
			}
			out = append(out, declRef{name, "func", s.Line, maxInt(s.EndLine, s.Line), s.ID})
		case lexis.ScopeType:
			if rf.enclosing(s.Parent, lexis.ScopeType) >= 0 || rf.enclosing(s.Parent, lexis.ScopeFunc) >= 0 {
				continue
			}
			out = append(out, declRef{name, "type", s.Line, maxInt(s.EndLine, s.Line), s.ID})
		}
	}
	for _, a := range rf.f.Assigns {
		if a.Kind == "member" || a.Recv != "" || len(a.Name) < 2 || a.Scope != 0 && rf.f.Scopes[a.Scope].Kind != lexis.ScopeFile {
			continue
		}
		out = append(out, declRef{a.Name, "value", a.Line, maxInt(a.EndLine, a.Line), a.Scope})
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// statementCalls says the file runs a call at its top level that is no initializer of a declaration.
func (b *routeBuilder) statementCalls(rf *routeFile) bool {
	type span struct{ a, b int }
	var inits []span
	for _, a := range rf.f.Assigns {
		if a.Expr != "" {
			inits = append(inits, span{a.ExprOff, a.ExprOff + len(a.Expr)})
		}
	}
	for _, c := range rf.f.Calls {
		if c.Decl || rf.enclosing(c.Scope, lexis.ScopeFunc) >= 0 || rf.enclosing(c.Scope, lexis.ScopeType) >= 0 || c.Chained && c.Recv >= 0 {
			continue
		}
		in := false
		for _, s := range inits {
			if c.Off >= s.a && c.Off < s.b {
				in = true
				break
			}
		}
		if !in {
			return true
		}
	}
	return false
}

// namedByProcessFiles lists the repository files a container or process file names.
func (b *routeBuilder) namedByProcessFiles(files []string, fileSet map[string]bool) map[string]bool {
	out := map[string]bool{}
	tok := regexp.MustCompile(`[A-Za-z0-9_./-]+\.[A-Za-z0-9]+`)
	for _, p := range files {
		base := path.Base(p)
		if !(manifestkind.IsDeploy(p) || b.lx.RouteWord("process_files", base)) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(b.root, filepath.FromSlash(p)))
		if err != nil || len(raw) > 1<<20 {
			continue
		}
		for _, t := range tok.FindAllString(string(raw), -1) {
			t = strings.TrimPrefix(t, "./")
			for _, c := range []string{path.Join(path.Dir(p), t), t} {
				c = path.Clean(c)
				if fileSet[c] {
					out[c] = true
				}
			}
		}
	}
	return out
}

// reachGraph computes which files and holders the entry points reach and stores it in the model.
func (b *routeBuilder) reachGraph(files []string, fileSet map[string]bool, moduleDir func(string) string) {
	var engine []string
	for p := range b.files {
		engine = append(engine, p)
	}
	sort.Strings(engine)
	if len(engine) == 0 {
		return
	}
	// import edges
	importedBy := map[string]map[string]bool{}
	edges := map[string][]string{}
	for _, p := range engine {
		for _, im := range b.code.ImportsOf(p) {
			for _, f := range b.moduleFiles(p, im.Path) {
				if f == p || b.files[f] == nil {
					continue
				}
				edges[p] = append(edges[p], f)
				if importedBy[f] == nil {
					importedBy[f] = map[string]bool{}
				}
				importedBy[f][p] = true
			}
		}
	}
	// declared names and where they are mentioned
	decls := map[string][]declRef{}
	declFiles := map[string][]string{}
	for _, p := range engine {
		rf := b.files[p]
		ds := b.topDecls(rf)
		decls[p] = ds
		for _, d := range ds {
			declFiles[d.name] = append(declFiles[d.name], p)
		}
	}
	// every use of a declared name: where it is written (outside imports, comments and string literals; an
	// interpolated expression is code) and what string literals name by a dotted or colon-separated path
	type mention struct {
		name string
		file string
		line int
	}
	var uses []mention
	mentions := map[string]map[string]int{}
	note := func(w, p string, line int) {
		uses = append(uses, mention{w, p, line})
		m := mentions[w]
		if m == nil {
			m = map[string]int{}
			mentions[w] = m
		}
		m[p]++
	}
	for _, p := range engine {
		rf := b.files[p]
		// a name an import statement lists is no use of it: only the lines outside the imports count
		skipLine := map[int]bool{}
		for _, im := range rf.f.Imports {
			end := im.Line
			if i := bytes.Index(rf.raw[minInt(im.Off, len(rf.raw)):], []byte(im.Path)); i >= 0 {
				end = rf.f.LineOf(im.Off + i)
			}
			for l := im.Line; l <= end && l-im.Line < 40; l++ {
				skipLine[l] = true
			}
		}
		// a name inside a string literal or a comment is no use of it (an interpolated expression is)
		type span struct{ a, b int }
		var strs, exprs []span
		for _, sl := range rf.f.Strs {
			strs = append(strs, span{sl.Off, sl.End})
			for _, pt := range sl.Parts {
				if pt.IsExpr {
					exprs = append(exprs, span{pt.ExprOff, pt.ExprOff + len(pt.Expr)})
				}
			}
		}
		sort.Slice(strs, func(i, j int) bool { return strs[i].a < strs[j].a })
		sort.Slice(exprs, func(i, j int) bool { return exprs[i].a < exprs[j].a })
		inRange := func(sp []span, off int) bool {
			i := sort.Search(len(sp), func(k int) bool { return sp[k].a > off }) - 1
			return i >= 0 && off < sp[i].b
		}
		inStr := func(off int) bool { return inRange(strs, off) && !inRange(exprs, off) }
		for _, loc := range w10IdentRe.FindAllIndex(rf.raw, -1) {
			w := string(rf.raw[loc[0]:loc[1]])
			if _, ok := declFiles[w]; !ok || len(skipLine) > 0 && skipLine[rf.f.LineOf(loc[0])] || inStr(loc[0]) {
				continue
			}
			note(w, p, rf.f.LineOf(loc[0]))
		}
		// a string that names a declaration by the path of its module (`app.jobs.push_orders`, `app/jobs:push_orders`)
		for _, sl := range rf.f.Strs {
			if sl.HasInterp() || len(sl.Parts) == 0 {
				continue
			}
			v := strings.TrimSpace(sl.Value())
			if !w10DottedRe.MatchString(v) {
				continue
			}
			parts := w10SplitRe.Split(v, -1)
			w := parts[len(parts)-1]
			for _, df := range declFiles[w] {
				if modulePathNames(df, parts[:len(parts)-1]) {
					note(w, p, sl.Line)
				}
			}
		}
	}
	// what files outside the route engine mention (tests, scripts, configuration, deploy files) is a reference too:
	// a factory the tests build, a module a process file starts
	extMention := map[string]bool{}
	for _, p := range files {
		if b.files[p] != nil || !b.readableForMentions(p) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(b.root, filepath.FromSlash(p)))
		if err != nil || len(raw) > 256<<10 {
			continue
		}
		for _, w := range w10IdentRe.FindAll(raw, -1) {
			if _, ok := declFiles[string(w)]; ok {
				extMention[string(w)] = true
			}
		}
	}
	named := b.namedByProcessFiles(files, fileSet)
	for name := range extMention {
		for _, df := range declFiles[name] {
			named[df] = true
		}
	}
	entry := map[string]bool{}
	for _, p := range engine {
		rf := b.files[p]
		switch {
		case named[p]:
			entry[p] = true
		case len(importedBy[p]) == 0 && b.statementCalls(rf):
			entry[p] = true
		}
		if entry[p] {
			continue
		}
		for _, s := range rf.f.Scopes {
			if s.Kind == lexis.ScopeFunc && b.lx.RouteWord("entry_funcs", rf.funcName(s)) {
				entry[p] = true
				break
			}
		}
		if entry[p] {
			continue
		}
		for _, a := range rf.f.Annots {
			if a.Target >= 0 {
				entry[p] = true
				break
			}
		}
		if entry[p] {
			continue
		}
		for _, s := range rf.f.Scopes {
			if s.Kind == lexis.ScopeType && len(supertypes(rf.f, s)) > 0 {
				entry[p] = true
				break
			}
		}
	}
	unitHasEntry := map[string]bool{}
	for p := range entry {
		unitHasEntry[moduleDir(p)] = true
	}
	reached := map[string]bool{}
	var queue []string
	for _, p := range engine {
		if entry[p] || !unitHasEntry[moduleDir(p)] {
			reached[p] = true
			queue = append(queue, p)
		}
	}
	// a file is reached by an import of it, and by a mention of a name it declares
	mentionedBy := map[string][]string{} // file -> files that mention one of its declared names
	for name, ms := range mentions {
		for _, df := range declFiles[name] {
			for mf := range ms {
				if mf != df {
					mentionedBy[mf] = append(mentionedBy[mf], df)
				}
			}
		}
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		next := append(append([]string{}, edges[p]...), mentionedBy[p]...)
		for _, f := range next {
			if !reached[f] {
				reached[f] = true
				queue = append(queue, f)
			}
		}
	}
	rr := &graph.RouteReach{Files: map[string]bool{}, Spans: map[string][]graph.ReachSpan{}}
	for _, p := range engine {
		rr.Files[p] = reached[p]
	}
	noRoot := map[string]bool{}
	for _, p := range engine {
		u := moduleDir(p)
		if !unitHasEntry[u] && !noRoot[u] {
			noRoot[u] = true
			b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: p, Code: graph.CodeReachNoRoot,
				Detail: "the unit " + u + " has no entry point the reader knows; everything stays served"})
		}
	}
	// which declarations a reached holder refers to: a seed is referenced from outside the code (a name a file of
	// another kind mentions, an annotated or entry declaration, a default export an importer binds); a mention at the
	// top level of a reached file refers to every declaration of the name; a mention inside a function or a type refers
	// to it only when that function or type is itself referenced, until nothing changes.
	type did struct {
		file string
		i    int
	}
	live := map[did]bool{}
	var work []did
	mark := func(x did) {
		if !live[x] {
			live[x] = true
			work = append(work, x)
		}
	}
	byName := map[string][]did{}
	declSet := map[string]map[string]bool{}
	for _, p := range engine {
		declSet[p] = map[string]bool{}
		for i, d := range decls[p] {
			byName[d.name] = append(byName[d.name], did{p, i})
			declSet[p][d.name] = true
		}
	}
	defaultBound := func(p string) bool {
		for q, es := range edges {
			if !reached[q] {
				continue
			}
			hit := false
			for _, f := range es {
				hit = hit || f == p
			}
			if !hit {
				continue
			}
			for _, im := range b.files[q].f.Imports {
				bindsFile := false
				for _, f := range b.moduleFiles(q, im.Path) {
					bindsFile = bindsFile || f == p
				}
				if !bindsFile {
					continue
				}
				for _, nm := range im.Bound {
					if _, alias := im.As[nm]; !alias && !declSet[p][nm] {
						return true
					}
				}
			}
		}
		return false
	}
	defaultPat := b.lx.Pattern("default_export_line", func() string {
		return `^\s*(?:` + strings.Join(b.lx.DefaultExportPatterns(), "|") + `)\b`
	})
	for _, p := range engine {
		if !reached[p] || !unitHasEntry[moduleDir(p)] {
			continue
		}
		rf := b.files[p]
		defaultLoaded, defaultBinds := false, false
		for i, d := range decls[p] {
			if extMention[d.name] || b.declExempt(rf, d) {
				mark(did{p, i})
				continue
			}
			if d.kind == "value" {
				continue
			}
			if d.name == b.defaults[p] || defaultPat.MatchString(rf.lineText(d.lo)) {
				if !defaultLoaded {
					defaultLoaded, defaultBinds = true, defaultBound(p)
				}
				if defaultBinds {
					mark(did{p, i})
				}
			}
		}
	}
	// the holder (function or type) of a line
	holderOf := func(p string, line int) (did, bool) {
		best, bi := 1<<30, -1
		for i, d := range decls[p] {
			if d.kind != "value" && line >= d.lo && line <= d.hi && d.hi-d.lo < best {
				best, bi = d.hi-d.lo, i
			}
		}
		return did{p, bi}, bi >= 0
	}
	under := map[did][]mention{}
	nameSeen := map[did]bool{}
	for _, u := range uses {
		if !reached[u.file] || !unitHasEntry[moduleDir(u.file)] {
			continue
		}
		// the written name of a declaration is no use of it
		skip := false
		for _, t := range byName[u.name] {
			d := decls[t.file][t.i]
			if t.file == u.file && u.line == d.lo && !nameSeen[t] {
				nameSeen[t], skip = true, true
			}
		}
		if skip {
			continue
		}
		src, in := holderOf(u.file, u.line)
		if !in {
			for _, t := range byName[u.name] {
				mark(t)
			}
			continue
		}
		// a type that names itself in its body (a constructor, a static member, an instance of itself) is referred
		// to the way the language refers to a type; a function that names itself is no reference to it
		for _, t := range byName[u.name] {
			if t == src && decls[src.file][src.i].kind == "type" {
				mark(t)
			}
		}
		under[src] = append(under[src], u)
	}
	for len(work) > 0 {
		x := work[len(work)-1]
		work = work[:len(work)-1]
		for _, u := range under[x] {
			for _, t := range byName[u.name] {
				if t != x {
					mark(t)
				}
			}
		}
	}
	for _, p := range engine {
		if !reached[p] || !unitHasEntry[moduleDir(p)] {
			continue
		}
		for i, d := range decls[p] {
			if live[did{p, i}] {
				continue
			}
			rr.Spans[p] = append(rr.Spans[p], graph.ReachSpan{Lo: d.lo, Hi: d.hi, Name: d.name, Kind: d.kind})
		}
	}
	b.m.Reach = rr
	b.markUnreferenced(rr)
}

// markUnreferenced: a function, a type or a value no entry point reaches serves nothing (spec W10 D5): the scope a
// holder with no reference stands for, and the values a chain builds inside such a function, are unreached.
func (b *routeBuilder) markUnreferenced(rr *graph.RouteReach) {
	if len(rr.Spans) == 0 {
		return
	}
	spanOf := func(file string, lo, hi int) (graph.ReachSpan, bool) {
		for _, sp := range rr.Spans[file] {
			if sp.Lo == lo && sp.Hi == hi {
				return sp, true
			}
		}
		return graph.ReachSpan{}, false
	}
	// a mount written inside a holder nothing references mounts nothing: "mounted" counts only when the mounting scope runs
	var keep []graph.RouteMount
	for _, mt := range b.m.Mounts {
		dead := false
		for _, sp := range rr.Spans[mt.Site.File] {
			if sp.Kind != "value" && mt.Site.Line >= sp.Lo && mt.Site.Line <= sp.Hi && !mt.Inner && !mt.Via && mt.From >= 0 {
				dead = true
			}
		}
		if !dead {
			keep = append(keep, mt)
		}
	}
	b.m.Mounts = keep
	mounted := map[int]bool{}
	for _, mt := range b.m.Mounts {
		if !mt.Inner && !mt.Via && mt.From >= 0 {
			mounted[mt.To] = true
		}
	}
	for file, hs := range b.m.Holders {
		for _, h := range hs {
			nd := b.m.Nodes[h.Node]
			if nd.Kind != "func" && nd.Kind != "type" || mounted[h.Node] {
				continue
			}
			if sp, ok := spanOf(file, h.Lo, h.Hi); ok {
				b.m.Nodes[h.Node].Unreached = true
				b.m.Nodes[h.Node].Why = "referenced by nothing: " + sp.Kind + " " + sp.Name
			}
		}
	}
	// a value nothing references serves nothing, unless its name is one a runtime reads by convention (lexicon entry_values)
	unref := func(nd graph.RouteNode) bool {
		for _, sp := range rr.Spans[nd.File] {
			if sp.Kind == "value" && sp.Name == nd.Name {
				return true
			}
		}
		return false
	}
	// only a value that holds sites of its own is a part left over; one that only mounts others is the root of its application
	holds := map[int]bool{}
	for _, st := range b.m.Sites {
		if len(st.Verbs) > 0 && !st.Client {
			holds[st.Node] = true
		}
	}
	for id, nd := range b.m.Nodes {
		if nd.Kind != "var" && nd.Kind != "value" || nd.Name == "" || mounted[id] || nd.Unreached || !holds[id] || b.lx.RouteWord("entry_values", nd.Name) {
			continue
		}
		if unref(nd) {
			b.m.Nodes[id].Unreached = true
			b.m.Nodes[id].Why = "referenced by nothing: value " + nd.Name
		}
	}
	for id, sc := range b.valScope {
		nd := b.m.Nodes[id]
		rf := b.files[nd.File]
		if rf == nil || mounted[id] {
			continue
		}
		fs := rf.enclosing(sc, lexis.ScopeFunc)
		for fs >= 0 && rf.enclosing(rf.f.Scopes[fs].Parent, lexis.ScopeFunc) >= 0 {
			fs = rf.enclosing(rf.f.Scopes[fs].Parent, lexis.ScopeFunc)
		}
		if fs < 0 {
			continue
		}
		s := rf.f.Scopes[fs]
		if sp, ok := spanOf(nd.File, s.Line, maxInt(s.EndLine, s.Line)); ok {
			if !nd.Unreached {
				b.m.Nodes[id].Unreached = true
				b.m.Nodes[id].Why = "built in " + sp.Name + ", which nothing references"
			}
			// the function that builds a value nothing uses is no entry of an application: what it serves, it serves for nobody
			if fnode, ok := b.nodes[nd.File+"#func#"+itoaR(fs)]; ok && !mounted[fnode] {
				b.m.Nodes[fnode].Unreached = true
				b.m.Nodes[fnode].Why = "referenced by nothing: func " + sp.Name
			}
		}
	}
}

// declExempt: the runtime reaches the declaration: annotated or decorated, an entry function, a type with a supertype.
func (b *routeBuilder) declExempt(rf *routeFile, d declRef) bool {
	if b.lx.RouteWord("entry_funcs", d.name) {
		return true
	}
	if d.kind == "value" {
		return false
	}
	// an extension of a type the repository does not declare (`fun Route.users()`): the framework that owns the
	// receiver calls it, nothing of the repository need name it
	if d.kind == "func" && b.extendsExternal(rf, d) {
		return true
	}
	// a type that declares an entry function (a main method) is started by the runtime
	if d.kind == "type" {
		for _, s := range rf.f.Scopes {
			if s.Kind == lexis.ScopeFunc && s.Line >= d.lo && s.Line <= d.hi && b.lx.RouteWord("entry_funcs", rf.funcName(s)) {
				return true
			}
		}
	}
	for _, a := range rf.f.Annots {
		if a.Target == d.scope {
			return true
		}
		// a declaration inside it is annotated: the annotation serves it, whatever references the holder
		if a.Target >= 0 && a.Target < len(rf.f.Scopes) && d.scope < len(rf.f.Scopes) && d.kind != "value" {
			for _, anc := range rf.chain(a.Target) {
				if anc == d.scope {
					return true
				}
			}
		}
	}
	if d.kind == "type" && d.scope < len(rf.f.Scopes) && len(supertypes(rf.f, rf.f.Scopes[d.scope])) > 0 {
		return true
	}
	return false
}

// holders records the line span of every scope that has a node: the claims no site backs are composed under the
// innermost one (spec W10 D1).
func (b *routeBuilder) holders() {
	h := map[string][]graph.RouteHolder{}
	for key, id := range b.nodes {
		nd := b.m.Nodes[id]
		rf := b.files[nd.File]
		if rf == nil {
			continue
		}
		switch nd.Kind {
		case "func", "type":
			i := strings.LastIndex(key, "#")
			n := 0
			for _, c := range key[i+1:] {
				if c < '0' || c > '9' {
					n = -1
					break
				}
				n = n*10 + int(c-'0')
			}
			if n >= 0 && n < len(rf.f.Scopes) {
				s := rf.f.Scopes[n]
				h[nd.File] = append(h[nd.File], graph.RouteHolder{Lo: s.Line, Hi: maxInt(s.EndLine, s.Line), Node: id})
			}
		case "var":
			for _, a := range rf.f.Assigns {
				if a.Name == nd.Name && a.Recv == "" && a.Expr != "" {
					h[nd.File] = append(h[nd.File], graph.RouteHolder{Lo: a.Line, Hi: maxInt(a.EndLine, a.Line), Node: id})
					break
				}
			}
		case "file":
			h[nd.File] = append(h[nd.File], graph.RouteHolder{Lo: 1, Hi: 1 << 30, Node: id})
		}
	}
	for f := range h {
		sort.Slice(h[f], func(i, j int) bool {
			return h[f][i].Lo < h[f][j].Lo || h[f][i].Lo == h[f][j].Lo && h[f][i].Node < h[f][j].Node
		})
	}
	if len(h) > 0 {
		b.m.Holders = h
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// readableForMentions says a file outside the engine can name a function or a type of the code: more source
// (tests, scripts) or configuration and deploy files.
func (b *routeBuilder) readableForMentions(p string) bool {
	if b.lx.EngineFile(p) {
		return true
	}
	if manifestkind.IsDeploy(p) {
		return true
	}
	return b.lx.RouteWord("mention_exts", strings.ToLower(path.Ext(p)))
}

// envTable reads the dotenv files of the repository: per directory ("" is the root), every variable with the distinct
// values the files of that directory give it.
func (b *routeBuilder) envTable() map[string]map[string][]string {
	out := map[string]map[string][]string{}
	seen := map[string]bool{}
	for _, f := range b.envFiles {
		raw, ok := readSmall(b.root, f)
		if !ok {
			continue
		}
		dir := path.Dir(f)
		if dir == "." {
			dir = ""
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
			k, v, ok := strings.Cut(line, "=")
			k = strings.TrimSpace(k)
			if !ok || k == "" || strings.HasPrefix(k, "#") {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), "\"'")
			if v == "" || seen[dir+"\x00"+k+"\x00"+v] {
				continue
			}
			seen[dir+"\x00"+k+"\x00"+v] = true
			if out[dir] == nil {
				out[dir] = map[string][]string{}
			}
			out[dir][k] = append(out[dir][k], v)
		}
	}
	for _, m := range out {
		for k := range m {
			sort.Strings(m[k])
		}
	}
	return out
}

// extendsExternal says a function is declared on a receiver type (`<func word> Recv.name(`) that no file of the repository declares.
func (b *routeBuilder) extendsExternal(rf *routeFile, d declRef) bool {
	re := regexp.MustCompile(`\b` + lexicon.Alt(b.lx.DeclKeywords.Func) + `\s+(?:<[^>]*>\s*)?([A-Za-z_][\w]*)(?:<[^>]*>)?\??\.` + regexp.QuoteMeta(d.name) + `\s*[(<]`)
	m := re.FindStringSubmatch(rf.lineText(d.lo))
	if m == nil {
		return false
	}
	return b.code == nil || len(b.code.TypeFiles[m[1]]) == 0
}
