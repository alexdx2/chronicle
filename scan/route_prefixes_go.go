package scan

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// Go routers handed across packages: chi Mount / Route, gin and echo Group
// passed to a function in another file, http.StripPrefix with Handle. A mount
// is an edge from the file that makes it to the file that defines the function
// building the router; the prefix includes the in-file groups the call sits in.

type goState struct {
	modules map[string]string              // go.mod dir -> module path
	funcs   map[string]map[string][]string // dir -> function name -> files
	routerF map[string]int                 // file -> functions that take or return a router
	roots   map[string]bool
	// builders are the files that create a router instance themselves
	// (chi.NewRouter(), gin.New()): with no mount into them they are the top of
	// the application's routing even when another package starts the server.
	builders map[string]bool
	edges    []goEdge
}

func (s *goState) init() *goState {
	if s.funcs == nil {
		s.funcs, s.routerF, s.roots, s.modules = map[string]map[string][]string{}, map[string]int{}, map[string]bool{}, map[string]string{}
		s.builders = map[string]bool{}
	}
	return s
}

// scanGoMod reads the module path of a go.mod.
func (c *routeCtx) scanGoMod(f routeScanFile) {
	if m := goModuleRe.FindStringSubmatch(f.raw); m != nil {
		c.gos.init().modules[path.Dir(f.path)] = m[1]
	}
}

type goEdge struct {
	edge   mountEdge
	dir    string // package dir of the callee, resolved later
	fn     string
	pkgRef string // import path of the callee package, "" for the same package
	// mount is set on an r.Mount call: the call is no endpoint, and the model's
	// ANY fact for it is dropped once the callee is found to build a router.
	mount    bool
	written  string // the mount path as the call writes it
	lineFrom int
	lineTo   int
}

var (
	goModuleRe    = regexp.MustCompile(`(?m)^module\s+(\S+)`)
	goImportBlock = regexp.MustCompile(`(?s)import\s*\((.*?)\)`)
	goImportLine  = regexp.MustCompile(`(?m)^\s*(?:import\s+)?(?:(\w+|\.|_)\s+)?"([^"]+)"`)
	goFuncDeclRe  = regexp.MustCompile(`(?m)^func\s+(?:\([^)]*\)\s*)?(\w+)\s*\(`)
	goRouterFunc  = regexp.MustCompile(`(?m)^func\s+(?:\([^)]*\)\s*)?\w+\s*\([^)]*(?:chi\.Router|gin\.RouterGroup|gin\.Engine|echo\.Group|echo\.Echo|fiber\.Router|fiber\.App|mux\.Router|http\.ServeMux)[^)]*\)|(?m)^func\s+(?:\([^)]*\)\s*)?\w+\s*\([^)]*\)\s*(?:\(\s*)?(?:chi\.Router|\*chi\.Mux|http\.Handler|\*mux\.Router|\*http\.ServeMux)`)
	goRootRe      = regexp.MustCompile(`func\s+main\s*\(|ListenAndServe|\.Run\s*\(|\.Listen\s*\(|\.Start\s*\(`)
	goRouterVar   = regexp.MustCompile(`(\w+)\s*:?=\s*(?:gin\.(?:Default|New)|echo\.New|chi\.NewRouter|chi\.NewMux|mux\.NewRouter|http\.NewServeMux|fiber\.New)\s*\(`)
	goGroupVar    = regexp.MustCompile(`(\w+)\s*:?=\s*(\w+)\s*\.\s*Group\s*\(\s*"([^"]*)"`)
	goRouteCall   = regexp.MustCompile(`(\w+)\s*\.\s*Route\s*\(\s*"([^"]*)"\s*,\s*func\s*\(\s*(\w+)\s+[\w.*]+\s*\)\s*\{`)
	goRouteFn     = regexp.MustCompile(`(\w+)\s*\.\s*Route\s*\(\s*"([^"]*)"\s*,\s*(?:(\w+)\.)?(\w+)\s*\)`)
	goMountCall   = regexp.MustCompile(`(\w+)\s*\.\s*Mount\s*\(\s*"([^"]*)"\s*,\s*`)
	goCallee      = regexp.MustCompile(`^(?:(\w+)\.)?(\w+)\s*\(`)
	goStripCall   = regexp.MustCompile(`(\w+)\s*\.\s*Handle(?:Func)?\s*\(\s*"([^"]*)"\s*,\s*http\s*\.\s*StripPrefix\s*\(\s*"([^"]*)"\s*,\s*`)
	goCallOpen    = regexp.MustCompile(`(?:(\w+)\.)?([A-Za-z_]\w*)\s*\(`)
	goLeadIdent   = regexp.MustCompile(`^(\w+)\s*[),]`)
	goAssignCall  = regexp.MustCompile(`(\w+)\s*:?=\s*(?:(\w+)\.)?([A-Z]\w*)\s*\(`)
)

type grp struct{ parent, prefix string }

// goVar is a variable name in the top-level function (scope) that declares it.
type goVar struct {
	scope int
	name  string
}

var (
	goTopFunc      = regexp.MustCompile(`(?m)^func\b`)
	inlineGroup    = regexp.MustCompile(`^(\w+)\s*\.\s*Group\s*\(\s*"([^"]*)"\s*\)$`)
	goImportSingle = regexp.MustCompile(`(?m)^import\s+(?:\w+\s+)?"[^"]+"`)
)

// goScopes returns a function that maps a source offset to its top-level
// function: 0 outside any function (package level), else the 1-based index of
// the function declaration the offset lies in.
func goScopes(src string) func(off int) int {
	starts := goTopFunc.FindAllStringIndex(src, -1)
	return func(off int) int {
		return sort.Search(len(starts), func(i int) bool { return starts[i][0] > off })
	}
}

type goRegion struct {
	start, end int
	prefix     string
	param      string
}

func (c *routeCtx) scanGoSource(f routeScanFile) {
	st := c.gos.init()
	dir := path.Dir(f.path)
	if st.funcs[dir] == nil {
		st.funcs[dir] = map[string][]string{}
	}
	for _, m := range goFuncDeclRe.FindAllStringSubmatch(f.src, -1) {
		st.funcs[dir][m[1]] = append(st.funcs[dir][m[1]], f.path)
	}
	if n := len(goRouterFunc.FindAllStringIndex(f.src, -1)); n > 0 {
		st.routerF[f.path] = n
	}
	if goRootRe.MatchString(f.src) {
		st.roots[f.path] = true
	}
	if !strings.Contains(f.src, "Mount") && !strings.Contains(f.src, "Group") && !strings.Contains(f.src, "Route") && !strings.Contains(f.src, "StripPrefix") {
		return
	}
	imports := goImports(f.src)
	regions := goRegions(f.src)
	// Variable names are scoped to the top-level function that declares them:
	// g := r.Group("/v1") in one function is not the g of another.
	scopeOf := goScopes(f.src)
	routers := map[goVar]bool{}
	for _, m := range goRouterVar.FindAllStringSubmatchIndex(f.src, -1) {
		routers[goVar{scopeOf(m[0]), f.src[m[2]:m[3]]}] = true
		st.builders[f.path] = true
	}
	// in-file group variables, chained: v1 := api.Group("/v1")
	gs := map[goVar]grp{}
	for _, m := range goGroupVar.FindAllStringSubmatchIndex(f.src, -1) {
		gs[goVar{scopeOf(m[0]), f.src[m[2]:m[3]]}] = grp{f.src[m[4]:m[5]], f.src[m[6]:m[7]]}
	}
	// find looks a variable up in the function, then among package-level ones.
	find := func(scope int, v string) (goVar, bool) {
		for _, sc := range []int{scope, 0} {
			if _, ok := gs[goVar{sc, v}]; ok {
				return goVar{sc, v}, true
			}
		}
		return goVar{}, false
	}
	// chain is the prefix of a group: the parent's chain first, then its own.
	var chain func(k goVar, depth int) string
	chain = func(k goVar, depth int) string {
		g, ok := gs[k]
		if !ok || depth > 8 {
			return ""
		}
		up := ""
		if pk, ok := find(k.scope, g.parent); ok {
			up = chain(pk, depth+1)
		}
		return up + "/" + g.prefix
	}
	groupAt := func(v string, off int) string {
		if k, ok := find(scopeOf(off), v); ok {
			return graph.NormalizePrefix(chain(k, 0))
		}
		return ""
	}
	at := func(recv string, off int) string {
		for i := len(regions) - 1; i >= 0; i-- {
			if r := regions[i]; off > r.start && off < r.end && r.param == recv {
				return r.prefix
			}
		}
		return groupAt(recv, off)
	}
	assigned := map[goVar][2]string{} // var := pkg.Fn(...)
	for _, m := range goAssignCall.FindAllStringSubmatchIndex(f.src, -1) {
		pkg := ""
		if m[4] >= 0 {
			pkg = f.src[m[4]:m[5]]
		}
		assigned[goVar{scopeOf(m[0]), f.src[m[2]:m[3]]}] = [2]string{pkg, f.src[m[6]:m[7]]}
	}
	edge := func(off int, recv, prefix, pkg, fn string) {
		if fn == "" {
			return
		}
		ref := ""
		if pkg != "" {
			ref = imports[pkg]
			if ref == "" {
				return
			}
		}
		st.edges = append(st.edges, goEdge{dir: dir, fn: fn, pkgRef: ref, edge: mountEdge{
			from: f.path, recv: recv, prefix: graph.NormalizePrefix(prefix), site: siteAt(f, off)}})
	}
	callee := func(expr string, off int) (pkg, fn string) {
		expr = strings.TrimSpace(expr)
		if m := goCallee.FindStringSubmatch(expr); m != nil {
			return m[1], m[2]
		}
		if id := goLeadIdent.FindStringSubmatch(expr); id != nil {
			if a, ok := assigned[goVar{scopeOf(off), id[1]}]; ok {
				return a[0], a[1]
			}
		}
		return "", ""
	}
	for _, m := range goMountCall.FindAllStringSubmatchIndex(f.src, -1) {
		recv, p := f.src[m[2]:m[3]], f.src[m[4]:m[5]]
		pkg, fn := callee(f.src[m[1]:], m[0])
		n := len(st.edges)
		edge(m[0], recv, at(recv, m[0])+"/"+p, pkg, fn)
		if len(st.edges) > n {
			e := &st.edges[n]
			end := m[1]
			if open := strings.IndexByte(f.src[m[0]:], '('); open >= 0 {
				if arg := balancedArg(f.src[m[0]+open+1:]); arg != "" {
					end = m[0] + open + 1 + len(arg)
				}
			}
			e.mount, e.written, e.lineFrom, e.lineTo = true, p, lineOfOffset(f.src, m[0]), lineOfOffset(f.src, end)
		}
	}
	for _, m := range goRouteFn.FindAllStringSubmatchIndex(f.src, -1) {
		recv, p := f.src[m[2]:m[3]], f.src[m[4]:m[5]]
		pkg := ""
		if m[6] >= 0 {
			pkg = f.src[m[6]:m[7]]
		}
		edge(m[0], recv, at(recv, m[0])+"/"+p, pkg, f.src[m[8]:m[9]])
	}
	for _, m := range goStripCall.FindAllStringSubmatchIndex(f.src, -1) {
		recv, handle, strip := f.src[m[2]:m[3]], f.src[m[4]:m[5]], f.src[m[6]:m[7]]
		pkg, fn := callee(f.src[m[1]:], m[0])
		if strings.TrimSuffix(handle, "/") != strings.TrimSuffix(strip, "/") {
			c.note("go", f.path, "Handle("+handle+") strips "+strip+"; the prefixes differ, no prefix applied")
			continue
		}
		edge(m[0], recv, at(recv, m[0])+"/"+strip, pkg, fn)
	}
	// a router or group handed to a function: orders.Register(v1), Register(r.Group("/p"))
	for _, m := range goCallOpen.FindAllStringSubmatchIndex(f.src, -1) {
		pkg := ""
		if m[2] >= 0 {
			pkg = f.src[m[2]:m[3]]
		}
		fn := f.src[m[4]:m[5]]
		switch fn {
		case "Group", "Mount", "Route", "Handle", "HandleFunc", "StripPrefix", "func", "make", "len", "append":
			continue
		}
		for _, arg := range splitTopLevel(balancedArg(f.src[m[1]:])) {
			arg = strings.TrimSpace(arg)
			if gm := inlineGroup.FindStringSubmatch(arg); gm != nil {
				edge(m[0], gm[1], at(gm[1], m[0])+"/"+gm[2], pkg, fn)
			} else if _, isGroup := find(scopeOf(m[0]), arg); isIdent(arg) && (isGroup || routers[goVar{scopeOf(m[0]), arg}] || isRegionParam(regions, arg, m[0])) {
				edge(m[0], arg, at(arg, m[0]), pkg, fn)
			}
		}
	}
}

func isRegionParam(regions []goRegion, name string, off int) bool {
	for _, r := range regions {
		if off > r.start && off < r.end && r.param == name {
			return true
		}
	}
	return false
}

// goRegions finds the chi `r.Route("/p", func(r chi.Router) { ... })` bodies
// and their cumulative prefixes.
func goRegions(src string) []goRegion {
	var out []goRegion
	for _, m := range goRouteCall.FindAllStringSubmatchIndex(src, -1) {
		recv, p, param := src[m[2]:m[3]], src[m[4]:m[5]], src[m[6]:m[7]]
		end := matchBrace(src, m[1]-1)
		prefix := p
		for i := len(out) - 1; i >= 0; i-- { // the innermost enclosing region bound to the receiver
			if r := out[i]; m[0] > r.start && m[0] < r.end && r.param == recv {
				prefix = r.prefix + "/" + p
				break
			}
		}
		out = append(out, goRegion{start: m[1], end: end, prefix: graph.NormalizePrefix(prefix), param: param})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

// matchBrace returns the offset of the brace closing the one at open.
func matchBrace(src string, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(src)
}

// goImports maps the package names of a file to import paths.
func goImports(src string) map[string]string {
	out := map[string]string{}
	add := func(text string) {
		for _, m := range goImportLine.FindAllStringSubmatch(text, -1) {
			name := m[1]
			if name == "" {
				name = path.Base(m[2])
				name = strings.TrimPrefix(name, "go-")
			}
			out[name] = m[2]
			// versioned module paths: github.com/x/y/v2 is package y
			if b := path.Base(m[2]); len(b) > 1 && b[0] == 'v' && m[1] == "" {
				if _, err := atoiSafe(b[1:]); err == nil {
					out[path.Base(path.Dir(m[2]))] = m[2]
				}
			}
		}
	}
	for _, b := range goImportBlock.FindAllStringSubmatch(src, -1) {
		add(b[1])
	}
	for _, m := range goImportSingle.FindAllString(src, -1) {
		add(m)
	}
	return out
}

func atoiSafe(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, errNotNumber
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errNotNumber
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}

type numberError struct{}

func (numberError) Error() string { return "not a number" }

var errNotNumber error = numberError{}

// goPackageDir maps an import path to a tracked directory through go.mod.
func (c *routeCtx) goPackageDir(importPath string) string {
	best, bestLen := "", -1
	for modDir, modPath := range c.gos.modules {
		if importPath != modPath && !strings.HasPrefix(importPath, modPath+"/") {
			continue
		}
		if len(modPath) > bestLen {
			rest := strings.TrimPrefix(strings.TrimPrefix(importPath, modPath), "/")
			best, bestLen = path.Clean(path.Join(modDir, rest)), len(modPath)
		}
	}
	return best
}

// resolveGo turns the Go mount edges into file edges and resolves them.
func (c *routeCtx) resolveGo() {
	var edges []mountEdge
	for _, e := range c.gos.edges {
		dir := e.dir
		if e.pkgRef != "" {
			dir = c.goPackageDir(e.pkgRef)
		}
		files := c.gos.funcs[dir][e.fn]
		if len(files) != 1 {
			continue
		}
		me := e.edge
		me.target = files[0]
		edges = append(edges, me)
		if e.mount && c.gos.routerF[files[0]] > 0 {
			c.dropMountEndpoint(e, me)
		}
	}
	c.resolveMountChains(mountRules{
		framework: "go-mount", layer: graph.RouteLayerMount,
		root:    func(file string) bool { return c.gos.roots[file] || c.gos.builders[file] },
		several: func(file string) bool { return c.gos.routerF[file] > 1 },
	}, edges)
}

// dropMountEndpoint records that the Mount call of e is no endpoint: the
// callee builds a router, whose own routes are the endpoints. The model's fact
// for the call (an any-method route at the mount path, or anything on the
// call's lines) is dropped.
func (c *routeCtx) dropMountEndpoint(e goEdge, me mountEdge) {
	paths := []string{e.written, me.prefix}
	c.t.AddRouteDrop(graph.RouteDrop{File: me.from, Method: "ANY", Paths: paths,
		Reason: "router mount at " + e.written + " (" + me.site.File + ":" + strconv.Itoa(me.site.Line) + ")"})
	c.t.AddRouteDrop(graph.RouteDrop{File: me.from, LineFrom: e.lineFrom, LineTo: e.lineTo,
		Reason: "router mount at " + e.written})
}
