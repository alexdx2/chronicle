package scan

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// Ktor. A feature declares its routes in an extension function (`fun
// Route.damageRoutes()`) that the application mounts inside its own route
// blocks (`routing { route("/api") { damageRoutes() } }`), usually from another
// file. The call is a mount edge: the enclosing `route("...")` blocks of the
// calling file give its prefix, and the file that declares the function is the
// mounted router. `ktor.deployment.rootPath` of application.conf is the
// context path of the whole module.

type ktorState struct {
	funcs   map[string][]string // Route extension function name -> declaring files
	perFile map[string]int      // file -> Route extension functions declared
	roots   map[string]bool     // file has a routing { } block
	calls   []ktorCall
}

type ktorCall struct {
	from, fn string
	prefix   string
	site     graph.PrefixSite
	extra    []graph.PrefixSite
	nonLit   bool // an enclosing route() path is a template, not a literal
}

var (
	ktorFuncRe    = regexp.MustCompile(`(?m)\bfun\s+(?:Route|Routing)\s*\.\s*(\w+)\s*\(`)
	ktorRouteRe   = regexp.MustCompile(`\broute\s*\(\s*("(?:[^"\\]|\\.)*")\s*(?:,[^)]*)?\)\s*\{`)
	ktorRoutingRe = regexp.MustCompile(`\brouting\s*\{`)
	ktorRootPath  = regexp.MustCompile(`(?m)^\s*rootPath\s*[=:]\s*"?([^"\s#]*)"?`)
)

type ktorRegion struct {
	start, end int
	path       string
	lit        bool
	site       graph.PrefixSite
}

// scanKtorSource reads one Kotlin file for Route extension functions and the
// route blocks their calls sit in.
func (c *routeCtx) scanKtorSource(f routeScanFile) {
	if !strings.Contains(f.src, "Route") && !strings.Contains(f.src, "routing") {
		return
	}
	st := &c.ktor
	if st.funcs == nil {
		st.funcs, st.perFile, st.roots = map[string][]string{}, map[string]int{}, map[string]bool{}
	}
	for _, m := range ktorFuncRe.FindAllStringSubmatch(f.src, -1) {
		st.funcs[m[1]] = append(st.funcs[m[1]], f.path)
		st.perFile[f.path]++
	}
	if ktorRoutingRe.MatchString(f.src) {
		st.roots[f.path] = true
	}
	if !strings.Contains(f.src, "route(") && !strings.Contains(f.src, "routing") {
		return
	}
	var regions []ktorRegion
	for _, m := range ktorRouteRe.FindAllStringSubmatchIndex(f.src, -1) {
		lit := f.src[m[2]:m[3]]
		val := lit[1 : len(lit)-1]
		regions = append(regions, ktorRegion{start: m[1], end: matchBrace(f.src, m[1]-1), path: val,
			lit: !strings.ContainsAny(val, "$\\"), site: siteAt(f, m[0])})
	}
	c.ktorPending = append(c.ktorPending, ktorFile{f: f, regions: regions})
}

type ktorFile struct {
	f       routeScanFile
	regions []ktorRegion
}

// scanKtorConf reads rootPath of an application.conf.
func (c *routeCtx) scanKtorConf(f routeScanFile) {
	if !strings.HasPrefix(path.Base(f.path), "application") || !strings.Contains(f.src, "rootPath") {
		return
	}
	for _, m := range ktorRootPath.FindAllStringSubmatchIndex(f.src, -1) {
		v := f.src[m[2]:m[3]]
		if v == "" || strings.Contains(v, "$") {
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "ktor-root", Layer: graph.RouteLayerContext,
			Dir: c.moduleDir(f.path), Exts: []string{".kt"}, Prefix: v, Sites: []graph.PrefixSite{siteAt(f, m[0])}})
	}
}

// resolveKtor turns the calls of Route extension functions into mount edges
// and resolves their chains.
func (c *routeCtx) resolveKtor() {
	st := &c.ktor
	if len(st.funcs) == 0 {
		return
	}
	names := make([]string, 0, len(st.funcs))
	for n := range st.funcs {
		names = append(names, regexp.QuoteMeta(n))
	}
	sort.Strings(names)
	callRe := regexp.MustCompile(`(?:^|[^.\w])(` + strings.Join(names, "|") + `)\s*\(`)
	var edges []mountEdge
	for _, kf := range c.ktorPending {
		for _, m := range callRe.FindAllStringSubmatchIndex(kf.f.src, -1) {
			fn := kf.f.src[m[2]:m[3]]
			if declOf(kf.f.src, m[2]) {
				continue
			}
			files := st.funcs[fn]
			if len(files) != 1 {
				c.note("ktor", kf.f.path, "the route function "+fn+" is declared in several files; no prefix applied")
				continue
			}
			var parts []string
			var sites []graph.PrefixSite
			lit := true
			for _, r := range kf.regions { // outermost first: regions are in source order
				if m[2] > r.start && m[2] < r.end {
					parts = append(parts, r.path)
					sites = append(sites, r.site)
					lit = lit && r.lit
				}
			}
			if !lit {
				c.note("ktor", kf.f.path, "a route() path around "+fn+"() is not a literal; no prefix applied")
				continue
			}
			site := siteAt(kf.f, m[2])
			e := mountEdge{from: kf.f.path, target: files[0], prefix: graph.NormalizePrefix(strings.Join(parts, "/")), site: site}
			if len(sites) > 0 {
				e.site, e.extra = sites[len(sites)-1], sites[:len(sites)-1]
			}
			edges = append(edges, e)
		}
	}
	c.resolveMountChains(mountRules{
		framework: "ktor-mount", layer: graph.RouteLayerMount,
		root:    func(file string) bool { return st.roots[file] },
		several: func(file string) bool { return st.perFile[file] > 1 },
	}, edges)
}

// declOf says the identifier at off is the name in a `fun Route.name(` declaration.
func declOf(src string, off int) bool {
	i := strings.LastIndex(src[:off], "fun ")
	if i < 0 {
		return false
	}
	between := src[i+4 : off]
	return !strings.ContainsAny(between, "\n(") && strings.Contains(between, ".") && !strings.ContainsAny(between, "{=")
}
