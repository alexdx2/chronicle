package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// FastAPI include_router / mount, Flask register_blueprint, Django
// path(..., include(...)): a router or blueprint or URLconf that another file
// registers under a prefix.

type pyImport struct {
	module string // resolved file of the module
	member string // the name imported from it ("" for a module import)
	file   string // module file, or member's module file when imported by name
}

type pyMount struct {
	edge   mountEdge
	kind   string // fastapi, flask, django
	hasReg bool
}

type pyState struct {
	mounts  []pyMount
	own     map[string]map[string]string // file -> router/blueprint var -> own prefix
	roots   map[string]bool
	routers map[string]int // router/blueprint declarations per file
	bpOwn   map[string]string
	index   map[string][]string // module path suffix -> files (see pyModuleIndex)
}

var (
	pyFromImport    = regexp.MustCompile(`(?m)^[ \t]*from\s+(\.*)([\w.]*)[ \t]+import[ \t]+(?:\(([^)]*)\)|([^\n(#]*))`)
	pyPlainImport   = regexp.MustCompile(`(?m)^[ \t]*import\s+([\w.]+)(?:\s+as\s+(\w+))?`)
	pyIncludeCall   = regexp.MustCompile(`(\w+)\s*\.\s*include_router\s*\(`)
	pyMountCall     = regexp.MustCompile(`(\w+)\s*\.\s*mount\s*\(`)
	pyRegisterCall  = regexp.MustCompile(`(\w+)\s*\.\s*register_blueprint\s*\(`)
	pyRouterDecl    = regexp.MustCompile(`(?m)^[ \t]*(\w+)\s*(?::[^=\n]+)?=\s*(?:\w+\.)?(APIRouter|Blueprint)\s*\(`)
	pyAppDecl       = regexp.MustCompile(`\b(?:FastAPI|Flask|Quart|Starlette|Sanic)\s*\(`)
	pyDjangoPath    = regexp.MustCompile(`(?:re_)?path\s*\(\s*(r?)(['"])([^'"]*)['"]\s*,\s*include\s*\(`)
	pyKwPrefix      = regexp.MustCompile(`\b(?:url_)?prefix\s*=\s*([^,)]+)`)
	pyIncludeModule = regexp.MustCompile(`^\s*\(?\s*['"]([\w.]+)['"]`)
	pyIncludeIdent  = regexp.MustCompile(`^\s*\(?\s*(\w+)`)
	pyStrLit        = regexp.MustCompile(`^[rRfF]?(['"])([^'"{}]*)['"]$`)
)

func (c *routeCtx) scanPySource(f routeScanFile) {
	st := &c.py
	if st.own == nil {
		st.own, st.roots, st.routers, st.bpOwn = map[string]map[string]string{}, map[string]bool{}, map[string]int{}, map[string]string{}
	}
	if pyAppDecl.MatchString(f.src) {
		st.roots[f.path] = true
	}
	for _, m := range pyRouterDecl.FindAllStringSubmatchIndex(f.src, -1) {
		args := balancedArg(f.src[m[1]:])
		own := ""
		if pm := pyKwPrefix.FindStringSubmatch(args); pm != nil {
			if lit := pyStrLit.FindStringSubmatch(strings.TrimSpace(pm[1])); lit != nil {
				own = lit[2]
			}
		}
		if st.own[f.path] == nil {
			st.own[f.path] = map[string]string{}
		}
		st.own[f.path][f.src[m[2]:m[3]]] = own
		st.routers[f.path]++
		st.bpOwn[f.path] = own
	}
	hasInclude := strings.Contains(f.src, "include_router")
	hasMount := strings.Contains(f.src, ".mount(")
	hasReg := strings.Contains(f.src, "register_blueprint")
	hasDjango := strings.Contains(f.src, "include(")
	if !hasInclude && !hasMount && !hasReg && !hasDjango {
		return
	}
	imports := c.pyImports(f)
	if hasInclude {
		c.scanPyCalls(f, imports, pyIncludeCall, "fastapi")
	}
	if hasMount {
		c.scanPyMount(f, imports)
	}
	if hasReg {
		c.scanPyCalls(f, imports, pyRegisterCall, "flask")
	}
	if hasDjango && (strings.HasSuffix(f.path, "urls.py") || strings.Contains(f.src, "urlpatterns")) {
		c.scanDjango(f, imports)
	}
}

// pyImports maps the local names of f to what they import.
func (c *routeCtx) pyImports(f routeScanFile) map[string]pyImport {
	out := map[string]pyImport{}
	for _, m := range pyFromImport.FindAllStringSubmatch(f.src, -1) {
		dots, mod, names := m[1], m[2], m[3]+m[4]
		base := c.resolvePyModule(f.path, len(dots), mod)
		for _, part := range strings.Split(strings.NewReplacer("(", " ", ")", " ", "\n", " ").Replace(names), ",") {
			fields := strings.Fields(part)
			if len(fields) == 0 {
				continue
			}
			name, local := fields[0], fields[0]
			if len(fields) == 3 && fields[1] == "as" {
				local = fields[2]
			}
			// `from pkg import users`: a submodule beats an attribute
			if sub := c.resolvePyModule(f.path, len(dots), strings.TrimPrefix(mod+"."+name, ".")); sub != "" && (mod != "" || len(dots) > 0) {
				out[local] = pyImport{file: sub, module: sub}
			} else if base != "" {
				out[local] = pyImport{file: base, member: name}
			}
		}
	}
	for _, m := range pyPlainImport.FindAllStringSubmatch(f.src, -1) {
		if file := c.resolvePyModule(f.path, 0, m[1]); file != "" {
			local := m[2]
			if local == "" {
				local = strings.Split(m[1], ".")[0]
			}
			out[local] = pyImport{file: file, module: file}
		}
	}
	return out
}

// resolvePyModule finds the tracked file of a dotted module: relative to the
// importing file (dots > 0), else by the unique tracked file whose path ends
// with the module path.
func (c *routeCtx) resolvePyModule(from string, dots int, mod string) string {
	rel := strings.ReplaceAll(mod, ".", "/")
	if dots > 0 {
		dir := path.Dir(from)
		for i := 1; i < dots; i++ {
			dir = path.Dir(dir)
		}
		for _, cand := range []string{path.Join(dir, rel+".py"), path.Join(dir, rel, "__init__.py")} {
			if rel != "" && c.fileSet[cand] || rel == "" && c.fileSet[path.Join(dir, "__init__.py")] && cand == path.Join(dir, rel, "__init__.py") {
				return cand
			}
		}
		return ""
	}
	if rel == "" {
		return ""
	}
	idx := c.pyModuleIndex()
	for _, suffix := range []string{rel + ".py", rel + "/__init__.py"} {
		if hits := idx[suffix]; len(hits) > 0 {
			if len(hits) == 1 {
				return hits[0]
			}
			return ""
		}
	}
	return ""
}

// pyModuleIndex maps every trailing path of every tracked .py file ("a/b/c.py",
// "b/c.py", "c.py") to the files that end with it, so that an absolute import is
// one lookup instead of a walk over the repository.
func (c *routeCtx) pyModuleIndex() map[string][]string {
	if c.py.index != nil {
		return c.py.index
	}
	idx := map[string][]string{}
	for _, f := range c.files {
		if !strings.HasSuffix(f, ".py") {
			continue
		}
		for s := f; ; {
			idx[s] = append(idx[s], f)
			i := strings.IndexByte(s, '/')
			if i < 0 {
				break
			}
			s = s[i+1:]
		}
	}
	c.py.index = idx
	return idx
}

// pyTargetOf resolves the router expression of a registration: users.router,
// router (imported by name), users_router.
func (c *routeCtx) pyTargetOf(imports map[string]pyImport, expr string) string {
	expr = strings.TrimSpace(expr)
	if i := strings.Index(expr, "="); i >= 0 && !strings.Contains(expr[:i], "(") {
		return "" // a keyword argument
	}
	root := expr
	if i := strings.IndexAny(expr, ".("); i > 0 {
		root = expr[:i]
	}
	return imports[root].file
}

// pyPrefixArg reads the prefix keyword of a registration: a literal, or a
// name a constant may define once every file is read.
func (c *routeCtx) pyPrefixArg(f routeScanFile, args []string) (prefix, expr string, has, ok bool) {
	for _, a := range args {
		a = strings.TrimSpace(a)
		if !strings.HasPrefix(a, "prefix") && !strings.HasPrefix(a, "url_prefix") {
			continue
		}
		_, v, _ := strings.Cut(a, "=")
		v = strings.TrimSpace(v)
		if lit := pyStrLit.FindStringSubmatch(v); lit != nil {
			return lit[2], "", true, true
		}
		if isIdent(strings.ReplaceAll(v, ".", "_")) {
			return "", v, true, true
		}
		c.note("python", f.path, "the registration prefix "+v+" is not a literal; no prefix applied")
		return "", "", true, false
	}
	return "", "", false, true
}

func (c *routeCtx) scanPyCalls(f routeScanFile, imports map[string]pyImport, re *regexp.Regexp, kind string) {
	for _, m := range re.FindAllStringSubmatchIndex(f.src, -1) {
		args := splitTopLevel(balancedArg(f.src[m[1]:]))
		if len(args) == 0 {
			continue
		}
		target := c.pyTargetOf(imports, args[0])
		if target == "" || target == f.path {
			continue
		}
		prefix, expr, has, ok := c.pyPrefixArg(f, args[1:])
		if !ok {
			continue
		}
		c.py.mounts = append(c.py.mounts, pyMount{kind: kind, hasReg: has, edge: mountEdge{
			from: f.path, recv: f.src[m[2]:m[3]], target: target, prefix: prefix, expr: expr, explicit: has, site: siteAt(f, m[0])}})
	}
}

// scanPyMount: app.mount('/p', sub_app).
func (c *routeCtx) scanPyMount(f routeScanFile, imports map[string]pyImport) {
	for _, m := range pyMountCall.FindAllStringSubmatchIndex(f.src, -1) {
		args := splitTopLevel(balancedArg(f.src[m[1]:]))
		if len(args) < 2 {
			continue
		}
		lit := pyStrLit.FindStringSubmatch(strings.TrimSpace(args[0]))
		target := c.pyTargetOf(imports, args[1])
		if lit == nil || target == "" || target == f.path {
			continue
		}
		c.py.mounts = append(c.py.mounts, pyMount{kind: "fastapi", hasReg: true, edge: mountEdge{
			from: f.path, recv: f.src[m[2]:m[3]], target: target, prefix: lit[2], site: siteAt(f, m[0])}})
	}
}

// scanDjango: path('api/', include('app.urls')).
func (c *routeCtx) scanDjango(f routeScanFile, imports map[string]pyImport) {
	for _, m := range pyDjangoPath.FindAllStringSubmatchIndex(f.src, -1) {
		raw := f.src[m[6]:m[7]]
		rest := f.src[m[1]:]
		args := balancedArg(rest)
		target := ""
		if q := pyIncludeModule.FindStringSubmatch(args); q != nil {
			target = c.resolvePyModule(f.path, 0, q[1])
		} else if id := pyIncludeIdent.FindStringSubmatch(args); id != nil {
			target = imports[id[1]].file
		}
		if target == "" || target == f.path {
			continue
		}
		prefix, ok := djangoPrefix(raw, f.src[m[2]:m[3]] == "r")
		if !ok {
			c.note("django", f.path, "the include pattern "+raw+" is a regular expression; no prefix applied")
			continue
		}
		c.py.mounts = append(c.py.mounts, pyMount{kind: "django", hasReg: true, edge: mountEdge{
			from: f.path, target: target, prefix: prefix, site: siteAt(f, m[0])}})
	}
}

// djangoPrefix turns a route pattern into a prefix: a plain path, or a regular
// expression that is only an anchored literal (^api/).
func djangoPrefix(pattern string, _ bool) (string, bool) {
	p := strings.TrimPrefix(pattern, "^")
	p = strings.TrimSuffix(p, "$")
	if strings.ContainsAny(p, `()[]{}|*+?\`) {
		if strings.Contains(p, "<") && !strings.ContainsAny(strings.ReplaceAll(strings.ReplaceAll(p, "<", ""), ">", ""), `()[]{}|*+?\`) {
			return p, true // a path converter: <int:pk>
		}
		return "", false
	}
	return p, true
}

// resolvePy resolves FastAPI/Flask and Django mounts separately: they differ in
// whether a registration prefix overrides the router's own.
func (c *routeCtx) resolvePy() {
	for _, kind := range []string{"fastapi", "flask", "django"} {
		var edges []mountEdge
		for _, m := range c.py.mounts {
			if m.kind == kind {
				edges = append(edges, m.edge)
			}
		}
		if len(edges) == 0 {
			continue
		}
		rules := mountRules{
			framework: kind, layer: graph.RouteLayerMount,
			own:     func(file, recv string) string { return c.py.own[file][recv] },
			several: func(file string) bool { return c.py.routers[file] > 1 },
			root: func(file string) bool {
				return c.py.roots[file] || kind == "django"
			},
		}
		if kind == "flask" {
			rules.override = true
			rules.replace = func(target string) (string, bool) {
				if c.py.routers[target] > 1 {
					return "", false
				}
				return c.py.bpOwn[target], true
			}
		}
		if kind == "django" {
			rules.several = nil
		}
		c.resolveMountChains(rules, edges)
	}
}
