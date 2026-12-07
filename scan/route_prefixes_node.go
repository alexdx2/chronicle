package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// NestJS (global prefix, URI versioning), Express / Koa / Fastify / Hono
// (a router file mounted from another file), Next.js (basePath).

type nestGlobal struct {
	dir     string
	prefix  string
	exclude []string
	site    graph.PrefixSite
}

type nestVersioning struct {
	dir     string
	prefix  string // "v" by default; "" when prefix: false
	defVer  string
	site    graph.PrefixSite
	enabled bool
}

type nestCtrl struct {
	file      string
	versions  []string // distinct explicit controller versions
	hasMethod bool     // a @Version on a method
	site      graph.PrefixSite
}

type jsMount struct {
	from     string // file with the mount call
	prefix   string // literal prefix of the mount
	register bool   // a Fastify register call
	expr     string // a prefix written as a constant name
	explicit bool
	recv     string // receiver variable
	target   string // file of the mounted router
	site     graph.PrefixSite
}

type nextBase struct {
	dir    string
	prefix string
	site   graph.PrefixSite
}

type nodeState struct {
	nest       []nestGlobal
	versioning []nestVersioning
	ctrls      []nestCtrl
	mounts     []jsMount
	wrapped    map[string]bool // file exports a fastify-plugin plugin (not encapsulated)
	routers    map[string]int  // file -> router declarations
	roots      map[string]bool // file creates an application
	own        map[string]map[string]string
	next       []nextBase
}

var (
	jsImportDefault      = regexp.MustCompile(`import\s+(?:type\s+)?(\w+)\s*(?:,\s*\{[^}]*\})?\s+from\s*['"](\.[^'"]*)['"]`)
	jsImportNamed        = regexp.MustCompile(`import\s*(?:type\s+)?\{([^}]+)\}\s*from\s*['"](\.[^'"]*)['"]`)
	jsImportStar         = regexp.MustCompile(`import\s*\*\s*as\s+(\w+)\s+from\s*['"](\.[^'"]*)['"]`)
	jsRequireIdent       = regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*require\(\s*['"](\.[^'"]*)['"]\s*\)`)
	jsRequireDestr       = regexp.MustCompile(`(?:const|let|var)\s*\{([^}]+)\}\s*=\s*require\(\s*['"](\.[^'"]*)['"]\s*\)`)
	jsImportStmt         = regexp.MustCompile(`(?m)^\s*import\b[^;]*?from\s*['"][^'"]*['"]\s*;?`)
	jsUseCall            = regexp.MustCompile(`(\w+)\s*\.\s*use\s*\(`)
	jsRegisterCall       = regexp.MustCompile(`(\w+)\s*\.\s*register\s*\(`)
	jsRouteCall          = regexp.MustCompile(`(\w+)\s*\.\s*route\s*\(`)
	jsRequireInline      = regexp.MustCompile(`^require\(\s*['"](\.[^'"]*)['"]\s*\)`)
	jsStringLit          = regexp.MustCompile("^(['\"`])([^'\"`$]*)['\"`]$")
	jsPrefixOpt          = regexp.MustCompile(`prefix\s*:\s*([^,}]+)`)
	jsRouterDecl         = regexp.MustCompile(`\b(?:express\s*\.\s*)?Router\s*\(|new\s+(?:Router|KoaRouter|Hono|Elysia)\b|\bFastifyPluginAsync\b|fastify-plugin`)
	jsAppCreate          = regexp.MustCompile(`\bexpress\s*\(\s*\)|new\s+(?:Koa|Hono|Elysia)\b|\b[Ff]astify\s*\(|\.listen\s*\(|NestFactory`)
	jsKoaOwnPrefix       = regexp.MustCompile(`(\w+)\s*=\s*new\s+(?:Router|KoaRouter)\s*\(\s*\{[^}]*prefix\s*:\s*['"]([^'"]*)['"]`)
	nestVersionURIRe     = regexp.MustCompile(`VersioningType\s*\.\s*URI|type\s*:\s*['"]URI['"]`)
	nestVersionPrefixRe  = regexp.MustCompile(`prefix\s*:\s*(false|['"]([^'"]*)['"])`)
	nestDefaultVersionRe = regexp.MustCompile(`defaultVersion\s*:\s*['"]([^'"]*)['"]`)
	fastifyPluginRe      = regexp.MustCompile(`(?:from|require\s*\()\s*['"]fastify-plugin['"]`)
	jsRouterVarDecl      = regexp.MustCompile(`(\w+)\s*=\s*(?:express\s*\.\s*)?Router\s*\(`)
	jsLocalUse           = regexp.MustCompile(`\w+\s*\.\s*use\s*\(\s*['"]([^'"]*)['"]\s*,\s*(\w+)\s*\)`)
	jsHonoBase           = regexp.MustCompile(`(\w+)\s*=\s*new\s+Hono\b[^;]*?\.basePath\(\s*['"]([^'"]*)['"]\s*\)`)
	nestGlobalRe         = regexp.MustCompile("setGlobalPrefix\\s*\\(\\s*(?:(['\"`])([^'\"`]*)['\"`]|([^,)]+))\\s*(?:,\\s*\\{([\\s\\S]*?)\\}\\s*)?\\)")
	nestVersioningR      = regexp.MustCompile(`enableVersioning\s*\(\s*\{([\s\S]*?)\}\s*\)`)
	nestCtrlObjRe        = regexp.MustCompile(`@Controller\s*\(\s*\{([\s\S]*?)\}\s*\)`)
	nestVersionRe        = regexp.MustCompile(`version\s*:\s*(\[[^\]]*\]|['"][^'"]*['"]|[\w.]+)`)
	nestMethodVer        = regexp.MustCompile(`@Version\s*\(`)
	nextBasePathRe       = regexp.MustCompile(`basePath\s*:\s*(?:(['"` + "`" + `])([^'"` + "`" + `$]*)['"` + "`" + `]|([^,}\n]+))`)
)

var jsExts = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts"}

// scanNodeSource reads one JS/TS file for prefix declarations and mounts.
func (c *routeCtx) scanNodeSource(f routeScanFile) {
	st := &c.node
	if st.routers == nil {
		st.routers, st.roots, st.own = map[string]int{}, map[string]bool{}, map[string]map[string]string{}
	}
	base := path.Base(f.path)
	if strings.HasPrefix(base, "next.config.") {
		c.scanNextConfig(f)
	}
	if strings.Contains(f.src, "fastify-plugin") && fastifyPluginRe.MatchString(f.src) {
		if st.wrapped == nil {
			st.wrapped = map[string]bool{}
		}
		st.wrapped[f.path] = true
	}
	// An import of the plugin type names it without declaring a router.
	if n := len(jsRouterDecl.FindAllStringIndex(jsImportStmt.ReplaceAllString(f.src, ""), -1)); n > 0 {
		st.routers[f.path] = n
	}
	if jsAppCreate.MatchString(f.src) {
		st.roots[f.path] = true
	}
	if strings.Contains(f.src, "setGlobalPrefix") {
		c.scanNestGlobal(f)
	}
	if strings.Contains(f.src, "enableVersioning") {
		c.scanNestVersioning(f)
	}
	if strings.Contains(f.src, "@Controller") {
		c.scanNestController(f)
	}
	hasUse := strings.Contains(f.src, ".use(") || strings.Contains(f.src, ".use (")
	hasReg := strings.Contains(f.src, ".register(")
	hasRoute := strings.Contains(f.src, ".route(")
	if !hasUse && !hasReg && !hasRoute {
		return
	}
	imports := c.jsImports(f)
	own := map[string]string{}
	for _, m := range jsKoaOwnPrefix.FindAllStringSubmatch(f.src, -1) {
		own[m[1]] = m[2]
	}
	for _, m := range jsHonoBase.FindAllStringSubmatch(f.src, -1) {
		own[m[1]] = m[2]
	}
	// Express: a router the file defines and mounts itself, api.use('/users', u)
	// beside app.use('/api', api), carries '/api' down to what it mounts.
	for _, m := range jsLocalUse.FindAllStringSubmatch(f.src, -1) {
		if _, set := own[m[2]]; !set && declaresRouterVar(f.src, m[2]) {
			own[m[2]] = m[1]
		}
	}
	st.own[f.path] = own
	if hasUse {
		c.scanJSUse(f, imports)
	}
	if hasReg {
		c.scanJSRegister(f, imports)
	}
	if hasRoute {
		c.scanJSRoute(f, imports)
	}
}

// declaresRouterVar says whether src declares name as an Express router.
func declaresRouterVar(src, name string) bool {
	for _, m := range jsRouterVarDecl.FindAllStringSubmatch(src, -1) {
		if m[1] == name {
			return true
		}
	}
	return false
}

// jsImports maps the local names of f to the tracked file they import.
func (c *routeCtx) jsImports(f routeScanFile) map[string]string {
	out := map[string]string{}
	add := func(name, spec string) {
		name = strings.TrimSpace(name)
		if i := strings.Index(name, " as "); i >= 0 {
			name = strings.TrimSpace(name[i+4:])
		}
		name = strings.TrimSpace(strings.TrimPrefix(name, "type "))
		if name == "" {
			return
		}
		if target := c.resolveJSImport(f.path, spec); target != "" {
			out[name] = target
		}
	}
	for _, m := range jsImportDefault.FindAllStringSubmatch(f.src, -1) {
		add(m[1], m[2])
	}
	for _, m := range jsImportStar.FindAllStringSubmatch(f.src, -1) {
		add(m[1], m[2])
	}
	for _, re := range []*regexp.Regexp{jsImportNamed, jsRequireDestr} {
		for _, m := range re.FindAllStringSubmatch(f.src, -1) {
			for _, part := range strings.Split(m[1], ",") {
				if i := strings.Index(part, ":"); i >= 0 && re == jsRequireDestr {
					part = part[i+1:]
				}
				add(part, m[2])
			}
		}
	}
	for _, m := range jsRequireIdent.FindAllStringSubmatch(f.src, -1) {
		add(m[1], m[2])
	}
	return out
}

// resolveJSImport finds the tracked file a relative import names.
func (c *routeCtx) resolveJSImport(from, spec string) string {
	p := path.Clean(path.Join(path.Dir(from), spec))
	cands := []string{p}
	stem := p
	if e := path.Ext(p); e == ".js" || e == ".mjs" || e == ".cjs" || e == ".jsx" {
		stem = strings.TrimSuffix(p, e)
	}
	for _, e := range jsExts {
		cands = append(cands, stem+e)
	}
	for _, e := range jsExts {
		cands = append(cands, path.Join(p, "index"+e))
	}
	for _, cand := range cands {
		if c.fileSet[cand] {
			return cand
		}
	}
	return ""
}

// routerTarget resolves the router expression of a mount call to a tracked
// file: an imported identifier (also `x.router`, `x.routes()`, `x()`), or an
// inline require.
func (c *routeCtx) routerTarget(f routeScanFile, imports map[string]string, expr string) string {
	expr = strings.TrimSpace(expr)
	if m := jsRequireInline.FindStringSubmatch(expr); m != nil {
		return c.resolveJSImport(f.path, m[1])
	}
	end := strings.IndexAny(expr, ".(")
	root := expr
	if end > 0 {
		root = expr[:end]
	}
	if !isIdent(root) {
		return ""
	}
	return imports[root]
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// mountPrefixArg reads the prefix argument of a mount call: a string literal
// (prefix), or a name (expr) a constant may define once every file is read.
func mountPrefixArg(arg string) (prefix, expr string, ok bool) {
	arg = strings.TrimSpace(arg)
	if m := jsStringLit.FindStringSubmatch(arg); m != nil {
		return m[2], "", true
	}
	if isIdent(strings.ReplaceAll(arg, ".", "_")) {
		return "", arg, true
	}
	return "", arg, false
}

func (c *routeCtx) addMount(f routeScanFile, off int, recv, prefix, expr string, explicit bool, target string) bool {
	if target == "" || target == f.path {
		return false
	}
	c.node.mounts = append(c.node.mounts, jsMount{from: f.path, prefix: prefix, expr: expr, explicit: explicit, recv: recv, target: target, site: siteAt(f, off)})
	return true
}

// addRegister is addMount for fastify.register(plugin, { prefix }).
func (c *routeCtx) addRegister(f routeScanFile, off int, recv, prefix, expr string, explicit bool, target string) {
	if c.addMount(f, off, recv, prefix, expr, explicit, target) {
		c.node.mounts[len(c.node.mounts)-1].register = true
	}
}

// scanJSUse: app.use('/p', router), app.use('/p', mw, router), router.use(sub).
func (c *routeCtx) scanJSUse(f routeScanFile, imports map[string]string) {
	for _, m := range jsUseCall.FindAllStringSubmatchIndex(f.src, -1) {
		args := splitTopLevel(balancedArg(f.src[m[1]:]))
		if len(args) == 0 {
			continue
		}
		recv := f.src[m[2]:m[3]]
		prefix, expr, rest := "", "", args
		if lit := strings.TrimSpace(args[0]); len(args) > 1 {
			if m := jsStringLit.FindStringSubmatch(lit); m != nil {
				prefix, rest = m[2], args[1:]
			} else if isIdent(strings.ReplaceAll(lit, ".", "_")) {
				expr, rest = lit, args[1:] // a path constant, or a middleware: decided once the constants are read
			}
		}
		for i := len(rest) - 1; i >= 0; i-- {
			if target := c.routerTarget(f, imports, rest[i]); target != "" {
				c.addMount(f, m[0], recv, prefix, expr, false, target)
				break
			}
		}
	}
}

// scanJSRegister: fastify.register(plugin, { prefix: '/p' }).
func (c *routeCtx) scanJSRegister(f routeScanFile, imports map[string]string) {
	for _, m := range jsRegisterCall.FindAllStringSubmatchIndex(f.src, -1) {
		args := splitTopLevel(balancedArg(f.src[m[1]:]))
		if len(args) == 0 {
			continue
		}
		target := c.routerTarget(f, imports, args[0])
		if target == "" {
			continue
		}
		prefix, expr, explicit := "", "", false
		if len(args) > 1 {
			if pm := jsPrefixOpt.FindStringSubmatch(args[1]); pm != nil {
				var ok bool
				if prefix, expr, ok = mountPrefixArg(pm[1]); !ok {
					c.note("node", f.path, "the register prefix "+strings.TrimSpace(pm[1])+" is not a literal; no prefix applied")
					continue
				}
				explicit = true
			}
		}
		c.addRegister(f, m[0], f.src[m[2]:m[3]], prefix, expr, explicit, target)
	}
}

// scanJSRoute: app.route('/p', sub) (Hono).
func (c *routeCtx) scanJSRoute(f routeScanFile, imports map[string]string) {
	for _, m := range jsRouteCall.FindAllStringSubmatchIndex(f.src, -1) {
		args := splitTopLevel(balancedArg(f.src[m[1]:]))
		if len(args) != 2 {
			continue
		}
		lit := jsStringLit.FindStringSubmatch(strings.TrimSpace(args[0]))
		if lit == nil {
			continue
		}
		c.addMount(f, m[0], f.src[m[2]:m[3]], lit[2], "", false, c.routerTarget(f, imports, args[1]))
	}
}

// resolveNode computes the prefix of every mounted router file (see
// resolveMountChains) and the NestJS prefixes.
func (c *routeCtx) resolveNode() {
	c.resolveNestPrefixes()
	edges := make([]mountEdge, 0, len(c.node.mounts))
	for _, m := range c.node.mounts {
		if m.register && c.node.wrapped[m.target] {
			// Fastify skips encapsulation for a fastify-plugin plugin: its prefix option has no effect
			c.note("node-mount", m.target, "the plugin is wrapped with fastify-plugin, Fastify ignores the register prefix; no prefix applied")
			continue
		}
		edges = append(edges, mountEdge{from: m.from, recv: m.recv, target: m.target, prefix: m.prefix, expr: m.expr, explicit: m.explicit, site: m.site})
	}
	c.resolveMountChains(mountRules{
		framework: "node-mount", layer: graph.RouteLayerMount,
		own:     func(file, recv string) string { return c.node.own[file][recv] },
		root:    func(file string) bool { return c.node.roots[file] },
		several: func(file string) bool { return c.node.routers[file] > 1 },
	}, edges)
}

// appRoot is the directory a NestJS application's files live under: the
// directory of main.ts, without a trailing src.
func appRoot(file string) string {
	d := path.Dir(file)
	if path.Base(d) == "src" {
		d = path.Dir(d)
	}
	return d
}

func (c *routeCtx) scanNestGlobal(f routeScanFile) {
	for _, m := range nestGlobalRe.FindAllStringSubmatchIndex(f.src, -1) {
		site := siteAt(f, m[0])
		if m[4] < 0 { // not a literal
			c.note("nestjs", f.path, "setGlobalPrefix argument "+strings.TrimSpace(f.src[m[6]:m[7]])+" is not a literal; no prefix applied")
			continue
		}
		g := nestGlobal{dir: appRoot(f.path), prefix: f.src[m[4]:m[5]], site: site}
		if m[8] >= 0 {
			g.exclude = nestExcludes(f.src[m[8]:m[9]])
		}
		c.node.nest = append(c.node.nest, g)
	}
}

var (
	nestExcludeList = regexp.MustCompile(`exclude\s*:\s*\[([\s\S]*)\]`)
	nestStr         = regexp.MustCompile(`(?:path\s*:\s*)?(['"` + "`" + `])([^'"` + "`" + `]*)['"` + "`" + `]`)
)

// nestExcludes reads exclude: ['health', { path: 'cats', method: ... }].
func nestExcludes(opts string) []string {
	m := nestExcludeList.FindStringSubmatch(opts)
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range nestStr.FindAllStringSubmatch(m[1], -1) {
		if strings.HasPrefix(strings.TrimSpace(s[0]), "method") {
			continue
		}
		out = append(out, "/"+strings.TrimPrefix(s[2], "/"))
	}
	return out
}

func (c *routeCtx) scanNestVersioning(f routeScanFile) {
	for _, m := range nestVersioningR.FindAllStringSubmatchIndex(f.src, -1) {
		opts := f.src[m[2]:m[3]]
		if !nestVersionURIRe.MatchString(opts) {
			continue
		}
		v := nestVersioning{dir: appRoot(f.path), prefix: "v", site: siteAt(f, m[0]), enabled: true}
		if pm := nestVersionPrefixRe.FindStringSubmatch(opts); pm != nil {
			if pm[1] == "false" {
				v.prefix = ""
			} else {
				v.prefix = pm[2]
			}
		}
		if dm := nestDefaultVersionRe.FindStringSubmatch(opts); dm != nil {
			v.defVer = dm[1]
		}
		c.node.versioning = append(c.node.versioning, v)
	}
}

func (c *routeCtx) scanNestController(f routeScanFile) {
	ctrl := nestCtrl{file: f.path}
	seen := map[string]bool{}
	for _, m := range nestCtrlObjRe.FindAllStringSubmatchIndex(f.src, -1) {
		vm := nestVersionRe.FindStringSubmatch(f.src[m[2]:m[3]])
		if vm == nil {
			continue
		}
		val := strings.TrimSpace(vm[1])
		if strings.HasPrefix(val, "[") {
			ctrl.versions = append(ctrl.versions, "[]") // several versions: ambiguous
			continue
		}
		val = strings.Trim(val, `'"`)
		if !seen[val] {
			seen[val] = true
			ctrl.versions = append(ctrl.versions, val)
			ctrl.site = siteAt(f, m[0])
		}
	}
	ctrl.hasMethod = nestMethodVer.MatchString(f.src)
	if len(ctrl.versions) > 0 || ctrl.hasMethod || strings.Contains(f.src, "@Controller") {
		c.node.ctrls = append(c.node.ctrls, ctrl)
	}
}

// resolveNestPrefixes emits the global prefixes and the per-controller version
// segments.
func (c *routeCtx) resolveNestPrefixes() {
	byDir := map[string][]nestGlobal{}
	for _, g := range c.node.nest {
		byDir[g.dir] = append(byDir[g.dir], g)
	}
	for _, dir := range sortedMapKeys(byDir) {
		gs := byDir[dir]
		ambiguous := false
		for _, g := range gs[1:] {
			if g.prefix != gs[0].prefix {
				ambiguous = true
			}
		}
		if ambiguous {
			c.note("nestjs", dir, "two different setGlobalPrefix values for one application; no prefix applied")
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "nestjs", Layer: graph.RouteLayerContext, Dir: dir, Exts: jsExts,
			Prefix: gs[0].prefix, Exclude: gs[0].exclude, Sites: []graph.PrefixSite{gs[0].site}})
	}
	for _, ctrl := range c.node.ctrls {
		v, ok := c.nestVersioningFor(ctrl.file)
		if !ok {
			continue
		}
		if ctrl.hasMethod {
			c.note("nestjs", ctrl.file, "the controller uses @Version on methods; the version segment cannot be pinned to the routes")
			continue
		}
		if len(ctrl.versions) > 1 {
			c.note("nestjs", ctrl.file, "the controllers of the file carry different versions; no version segment applied")
			continue
		}
		version := v.defVer
		if len(ctrl.versions) == 1 {
			version = ctrl.versions[0]
		}
		if version == "" || strings.ContainsAny(version, "[]") || strings.Contains(version, "VERSION_NEUTRAL") {
			continue
		}
		sites := []graph.PrefixSite{v.site}
		if ctrl.site.File != "" {
			sites = append(sites, ctrl.site)
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "nestjs-version", Layer: graph.RouteLayerVersion, Files: []string{ctrl.file}, Prefix: "/" + v.prefix + version, Sites: sites})
	}
}

func (c *routeCtx) nestVersioningFor(file string) (nestVersioning, bool) {
	best, depth := nestVersioning{}, -1
	for _, v := range c.node.versioning {
		if (v.dir == "." || strings.HasPrefix(file, v.dir+"/")) && strings.Count(v.dir, "/") > depth {
			best, depth = v, strings.Count(v.dir, "/")
		}
	}
	return best, depth >= 0
}

// scanNextConfig reads basePath from next.config.*.
func (c *routeCtx) scanNextConfig(f routeScanFile) {
	m := nextBasePathRe.FindStringSubmatchIndex(f.src)
	if m == nil {
		return
	}
	if m[4] < 0 {
		c.note("nextjs", f.path, "basePath is not a literal; no prefix applied")
		return
	}
	c.node.next = append(c.node.next, nextBase{dir: path.Dir(f.path), prefix: f.src[m[4]:m[5]], site: siteAt(f, m[0])})
	c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "nextjs", Layer: graph.RouteLayerContext, Dir: path.Dir(f.path), Exts: jsExts,
		Only: "next-routes", Prefix: f.src[m[4]:m[5]], Sites: []graph.PrefixSite{siteAt(f, m[0])}})
}
