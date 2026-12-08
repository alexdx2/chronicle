package scan

import (
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// References of the route engine: how a name written in a mounting call (or a
// call that hands a router on) reaches the scope it stands for. A name is a
// variable of the file, a type, a function, or a member of a module the file
// imports. Modules are found through the code index's import resolution and,
// for a module path that starts with the module path a manifest states (the
// lexicon's module_manifests), through the directory of that manifest.

// readManifests reads the module path every module manifest states.
func (b *routeBuilder) readManifests(root string, files []string) {
	for _, mm := range b.lx.Routes.ModuleManifests {
		re, err := regexp.Compile(mm.Pattern)
		if err != nil {
			continue
		}
		for _, f := range files {
			if path.Base(f) != mm.File {
				continue
			}
			raw, ok := readSmall(root, f)
			if !ok {
				continue
			}
			if m := re.FindSubmatch(raw); m != nil {
				b.modRoots[path.Dir(f)] = string(m[1])
			}
		}
	}
}

// moduleFiles maps an import specifier to the repository files it names.
func (b *routeBuilder) moduleFiles(from, spec string) []string {
	if b.code == nil || spec == "" {
		return nil
	}
	// the manifest whose module path is the longest prefix of the specifier
	// wins (nested modules: `example.com/a` and `example.com/a/b`); a tie is
	// broken by directory so the choice never depends on map order
	best, bestMod := "", ""
	for _, dir := range sortedMapKeys(b.modRoots) {
		mod := b.modRoots[dir]
		if (spec == mod || strings.HasPrefix(spec, mod+"/")) && len(mod) > len(bestMod) {
			best, bestMod = dir, mod
		}
	}
	if bestMod != "" {
		rel := strings.TrimPrefix(strings.TrimPrefix(spec, bestMod), "/")
		if best != "." {
			rel = path.Join(best, rel)
		}
		if out := b.code.FilesInDir(path.Clean(rel)); len(out) > 0 {
			return out
		}
	}
	return b.code.ResolveImport(from, spec)
}

// importedFiles lists the files a name of file's imports stands for: a module
// named by the import's own last element, a name the import lists (a submodule
// first, then the module itself).
func (b *routeBuilder) importedFiles(rf *routeFile, name string) []string {
	return b.importedFilesOf(rf.path, name)
}

func (b *routeBuilder) importedFilesOf(file, name string) []string {
	if b.code == nil || name == "" {
		return nil
	}
	// the answer depends on the file and the name only: asked again for every reference, it is the hot spot of a
	// repository with thousands of files
	key := file + "\x00" + name
	if out, ok := b.importedMemo[key]; ok {
		return out
	}
	out := b.importedFilesUncached(file, name)
	if b.importedMemo == nil {
		b.importedMemo = map[string][]string{}
	}
	b.importedMemo[key] = out
	return out
}

func (b *routeBuilder) importedFilesUncached(file, name string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(fs []string) {
		for _, f := range fs {
			if !seen[f] && f != file {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	for _, im := range b.code.ImportsOf(file) {
		listed := false
		want := name
		if orig, ok := im.As[name]; ok {
			want = orig
		}
		for _, n := range im.Names {
			if n == name || n == want {
				listed = true
			}
		}
		tail := im.Path
		if i := strings.LastIndexAny(tail, "./:\\"); i >= 0 && i < len(tail)-1 {
			tail = tail[i+1:]
		}
		switch {
		case listed:
			sep := "."
			if strings.Contains(im.Path, "/") {
				sep = "/"
			}
			if fs := b.moduleFiles(file, strings.TrimRight(im.Path, "./")+sep+want); len(fs) > 0 {
				add(fs)
				continue
			}
			add(b.moduleFiles(file, im.Path))
		case tail == name:
			add(b.moduleFiles(file, im.Path))
		}
	}
	return out
}

func fileIn(files []string, f string) bool {
	for _, x := range files {
		if x == f {
			return true
		}
	}
	return false
}

// declsFor finds the function declarations a call may name. A qualified call
// looks in the files its qualifier imports; a bare name prefers the file, then
// the directory (a package), then what the file imports, then the only
// declaration of that name.
func (b *routeBuilder) declsFor(rf *routeFile, callee []string) []funcDecl {
	if len(callee) == 0 {
		return nil
	}
	name := callee[len(callee)-1]
	all := b.funcDecls[name]
	if len(all) == 0 {
		return nil
	}
	pick := func(keep func(funcDecl) bool) []funcDecl {
		var out []funcDecl
		for _, d := range all {
			if keep(d) {
				out = append(out, d)
			}
		}
		return out
	}
	if len(callee) >= 2 {
		if fs := b.importedFiles(rf, callee[len(callee)-2]); len(fs) > 0 {
			if out := pick(func(d funcDecl) bool { return fileIn(fs, d.file) }); len(out) > 0 {
				return out
			}
		}
	}
	if out := pick(func(d funcDecl) bool { return d.file == rf.path }); len(out) == 1 {
		return out
	}
	if out := pick(func(d funcDecl) bool { return path.Dir(d.file) == path.Dir(rf.path) }); len(out) == 1 {
		return out
	}
	if fs := b.importedFiles(rf, name); len(fs) > 0 {
		if out := pick(func(d funcDecl) bool { return fileIn(fs, d.file) }); len(out) == 1 {
			return out
		}
	}
	if len(all) == 1 {
		return all
	}
	return nil
}

func qualRefRe() *regexp.Regexp {
	lx := lexicon.Default()
	return lx.Pattern("qual_ref", func() string {
		return `^(?:` + lexicon.Alt(lx.NewPrefixWords()) + `\s+)?([A-Za-z_$][\w$]*)\s*(?:\.|::)\s*([A-Za-z_$][\w$]*)\s*(?:\(\s*\))?$`
	})
}

// qualifiedTarget reads `q.name`, `q.name()`: a member of an imported module.
func (b *routeBuilder) qualifiedTarget(r routeRef) (int, bool) {
	m := qualRefRe().FindStringSubmatch(strings.TrimSpace(r.text))
	if m == nil {
		return 0, false
	}
	rf := b.files[r.file]
	if rf == nil {
		return 0, false
	}
	fs := b.importedFiles(rf, m[1])
	if len(fs) == 0 {
		return 0, false
	}
	for _, d := range b.funcDecls[m[2]] {
		if fileIn(fs, d.file) {
			if f2 := b.files[d.file]; f2 != nil {
				return b.funcNode(f2, d.scope), true
			}
		}
	}
	for _, f := range fs {
		if n, ok := b.exportNodeNamed(f, m[2]); ok {
			return n, true
		}
	}
	for _, tn := range b.typeNodes[m[2]] {
		if b.m.Nodes[tn].File != "" && fileIn(fs, b.m.Nodes[tn].File) {
			return tn, true
		}
	}
	return 0, false
}

// exportNodeNamed is the router a module exposes under a name: a variable or a function of that name.
func (b *routeBuilder) exportNodeNamed(file, name string) (int, bool) {
	rf := b.files[file]
	if rf == nil {
		return 0, false
	}
	for _, v := range b.varsOf[file] {
		if b.m.Nodes[v].Name == name {
			return v, true
		}
	}
	if n, ok := b.funcBound(rf, name); ok {
		return n, true
	}
	return 0, false
}

// routerArgs lists the scopes of the variables a call passes (a router handed to a function).
func (b *routeBuilder) routerArgs(rf *routeFile, c lexis.Call) []int {
	var out []int
	// an extension method is called on the router it extends: `api.MapOrders()`
	if len(c.Callee) >= 2 {
		if ds, ok := rf.findDecl(c.Scope, c.Callee[len(c.Callee)-2]); ok && len(c.Callee) == 2 {
			out = append(out, b.varNode(rf, ds, c.Callee[0]))
		}
	}
	return out
}

var identRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

// wrapperMount reads an argument that wraps a handler under a prefix:
// `StripPrefix("/v3", inner)`: the prefix and the text of the handler.
func (b *routeBuilder) wrapperMount(rf *routeFile, a lexis.Arg) (*graph.RoutePath, string, bool) {
	for _, c := range rf.f.Calls {
		if c.Decl || c.Off != a.Off || c.End != a.End && c.End > a.End || !b.lx.RouteWord("mount_wrappers", c.Name()) || len(c.Args) < 2 {
			continue
		}
		p := b.pathOfArg(rf, c.Args[0])
		if p == nil {
			return nil, "", false
		}
		return p, strings.TrimSpace(c.Args[len(c.Args)-1].Text), true
	}
	return nil, "", false
}

// moduleVarNode is the scope of a router a module declares at its top level.
func (b *routeBuilder) moduleVarNode(file, name string) int {
	key := file + "#var#0#" + name
	if id, ok := b.nodes[key]; ok {
		return id
	}
	id := b.node(key, graph.RouteNode{File: file, Kind: "var", Name: name})
	b.varsOf[file] = append(b.varsOf[file], id)
	b.varScope[id] = 0
	return id
}

// importedVar follows a name the file imports to the module that declares it (through re-exports).
func (b *routeBuilder) importedVar(file, name string, depth int) (int, bool) {
	if b.code == nil || depth > 3 {
		return 0, false
	}
	orig := name
	for _, im := range b.code.ImportsOf(file) {
		if o, ok := im.As[name]; ok {
			orig = o
		}
	}
	for _, f := range b.importedFilesOf(file, name) {
		for _, d := range b.code.DefsNamed(orig) {
			if d.File == f && !d.Local && d.Recv == "" {
				return b.moduleVarNode(f, orig), true
			}
		}
	}
	for _, f := range b.importedFilesOf(file, name) {
		if n, ok := b.importedVar(f, orig, depth+1); ok {
			return n, true
		}
	}
	return 0, false
}

// recvVar is the scope a receiver name stands for: a variable of the file, or a router imported from another module.
func (b *routeBuilder) recvVar(rf *routeFile, scope int, name string) (int, bool) {
	if ds, ok := rf.findDecl(scope, name); ok {
		return b.varNode(rf, ds, name), true
	}
	for _, p := range rf.f.Scopes[scope].Params {
		if p == name {
			return 0, false
		}
	}
	return b.importedVar(rf.path, name, 0)
}

// declsForCall resolves a call to the function declarations it may name. A qualified call `T::f(..)` / `T.f(..)`
// names member f of the repository type T (its simple name, through imports when several types share it);
// homonym members of other types never block it (spec W9 R5.1). A qualifier that is no type, variable, import
// or module the repository knows leaves the call unresolved when it is spelled as a static member access.
func (b *routeBuilder) declsForCall(rf *routeFile, callee []string, off int) []funcDecl {
	if len(callee) < 2 {
		return b.declsFor(rf, callee)
	}
	q, name := callee[len(callee)-2], callee[len(callee)-1]
	if tns := b.typeNodes[q]; len(tns) > 0 {
		var members []funcDecl
		for _, d := range b.funcDecls[name] {
			f2 := b.files[d.file]
			if f2 == nil || d.scope < 0 || d.scope >= len(f2.f.Scopes) {
				continue
			}
			par := f2.f.Scopes[d.scope].Parent
			if par >= 0 && par < len(f2.f.Scopes) && f2.f.Scopes[par].Kind == lexis.ScopeType && f2.f.Scopes[par].Name == q {
				members = append(members, d)
			}
		}
		if len(members) > 1 {
			// several types of that name: the one the file imports, else the one beside it
			if fs := b.importedFiles(rf, q); len(fs) > 0 {
				var keep []funcDecl
				for _, d := range members {
					if fileIn(fs, d.file) {
						keep = append(keep, d)
					}
				}
				if len(keep) > 0 {
					members = keep
				}
			}
			if len(members) > 1 {
				var keep []funcDecl
				for _, d := range members {
					if path.Dir(d.file) == path.Dir(rf.path) {
						keep = append(keep, d)
					}
				}
				if len(keep) > 0 {
					members = keep
				}
			}
		}
		return members
	}
	// `Missing::f(..)`: a static member access of a name that is no type of the repository, no import and no variable
	if off >= 0 && off < len(rf.raw) {
		end := off
		for end < len(rf.raw) && rf.raw[end] != '(' && rf.raw[end] != '\n' {
			end++
		}
		if strings.Contains(string(rf.raw[off:end]), "::") && len(b.importedFiles(rf, q)) == 0 {
			return nil
		}
	}
	return b.declsFor(rf, callee)
}

// argNode is the node the k-th argument of a call stands for: a parameter of a lambda region the call stands in, a
// variable the file declares, or the receiver of an extension-style call; -1 when it names none of them.
func (b *routeBuilder) argNode(rf *routeFile, pc plainCall, d funcDecl, k int) int {
	args := pc.args
	texts := make([]string, 0, len(args)+1)
	if f2 := b.files[d.file]; f2 != nil && d.scope >= 0 && d.scope < len(f2.f.Scopes) && len(pc.callee) >= 2 && len(f2.f.Scopes[d.scope].Params) == len(args)+1 {
		texts = append(texts, pc.callee[0]) // an extension method: the receiver is the first parameter
	}
	for _, a := range args {
		texts = append(texts, strings.TrimSpace(a.Text))
	}
	if k >= len(texts) {
		return -1
	}
	t := texts[k]
	if !identRe.MatchString(t) {
		return -1
	}
	for _, cf := range rf.configured {
		if pc.off >= cf.off && pc.off < cf.end && hasWord(cf.params, t) && cf.node >= 0 {
			return cf.node
		}
	}
	if ds, ok := rf.findDecl(pc.scope, t); ok {
		return b.varNode(rf, ds, t)
	}
	if n, ok := b.recvVar(rf, pc.scope, t); ok {
		return n
	}
	// a parameter of the lambda the call stands in, whose region the pass made
	if r := rf.regionAtOff(pc.scope, pc.off); r >= 0 {
		return r
	}
	// a parameter of the function the call stands in: the routes land where the function's own routes do (spec W10 D4.4)
	if fs := rf.enclosing(pc.scope, lexis.ScopeFunc); fs >= 0 && hasWord(rf.f.Scopes[fs].Params, t) {
		n := b.funcNode(rf, fs)
		// a function whose return value is a lambda has the lambda's body as its value (spec W10 D4.3)
		if rf.f.Scopes[fs].Name == "" {
			if pf := rf.enclosing(rf.f.Scopes[fs].Parent, lexis.ScopeFunc); pf >= 0 {
				pn := b.funcNode(rf, pf)
				dup := false
				for _, mt := range b.m.Mounts {
					dup = dup || mt.From == pn && mt.To == n
				}
				if !dup {
					b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: pn, To: n, Via: true, Inner: true, Gen: true, Site: pc.site})
				}
			}
		}
		return n
	}
	// a parameter of an expression-bodied lambda the enclosing function returns: the function's value is the lambda,
	// its body is where the function's routes are (spec W10 D4.3)
	if fs := rf.enclosing(pc.scope, lexis.ScopeFunc); fs >= 0 && hasWord(arrowParamsBefore(rf.raw, pc.off), t) {
		return b.funcNode(rf, fs)
	}
	return -1
}

// arrowParamsBefore reads the parameters of the lambda whose body starts right before off ("(a, b) => "), if one does.
func arrowParamsBefore(raw []byte, off int) []string {
	lo := off - 160
	if lo < 0 {
		lo = 0
	}
	if off > len(raw) {
		off = len(raw)
	}
	m := lexicon.Default().Pattern("lambda_head", func() string {
		return `(?:\(([\w\s,$:.<>\[\]]*)\)|([\w$]+))\s*(?:` + lexicon.Alt(lexicon.Default().LambdaArrowsAll()) + `)\s*(?:\{\s*)?$`
	}).FindSubmatch(raw[lo:off])
	if m == nil {
		return nil
	}
	text := string(m[1])
	if len(m[2]) > 0 {
		text = string(m[2])
	}
	var out []string
	for _, p := range strings.Split(text, ",") {
		p = strings.TrimSpace(p)
		if i := strings.IndexAny(p, ": "); i > 0 {
			p = p[:i]
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
