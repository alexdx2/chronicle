package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// ASP.NET (UsePathBase, MapGroup handed to an extension method in another file,
// [ApiVersion] in a versioned route template) and Laravel (the api prefix of
// routes/api.php).

type netState struct {
	pathBase []netPathBase
	funcs    map[string][]string // Map* method name -> files that define it
	perFile  map[string]int      // Map* extension methods per file
	roots    map[string]bool
	edges    []netEdge
	rewrites []graph.RouteRewrite
}

type netPathBase struct {
	dir    string
	prefix string
	site   graph.PrefixSite
}

type netEdge struct {
	edge mountEdge
	fn   string
}

var (
	netUsePathBase  = regexp.MustCompile(`\.UsePathBase\s*\(\s*(?:"([^"]*)"|([^)]*))\)`)
	netGroupVar     = regexp.MustCompile(`(\w+)\s*=\s*(\w+)\s*\.\s*MapGroup\s*\(\s*"([^"]*)"\s*\)`)
	netMapDecl      = regexp.MustCompile(`static\s+[\w<>.?]+\s+(Map\w*)\s*\(\s*(?:this\s+)?(?:RouteGroupBuilder|IEndpointRouteBuilder|WebApplication|IEndpointConventionBuilder)\s+\w+`)
	netMapCall      = regexp.MustCompile(`(\w+)\s*\.\s*(Map\w+)\s*\(\s*\)`)
	netChainCall    = regexp.MustCompile(`(?:(\w+)\s*\.\s*)?MapGroup\s*\(\s*"([^"]*)"\s*\)(?:\s*\.\s*\w+\s*\([^)]*\))*\s*\.\s*(Map\w+)\s*\(\s*\)`)
	netStaticCall   = regexp.MustCompile(`(?:\w+\s*\.\s*)?(Map\w*)\s*\(\s*(\w+)\s*\)`)
	netRootRe       = regexp.MustCompile(`WebApplication\s*\.\s*Create|CreateBuilder\s*\(|\.Run\s*\(\s*\)|UseStartup`)
	netApiVersion   = regexp.MustCompile(`\[\s*ApiVersion\s*\(\s*"?([\d.]+)"?`)
	netVersionToken = regexp.MustCompile(`\{\w+:apiVersion\}`)
)

func (c *routeCtx) projectDir(file string) string {
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		for _, f := range c.modFiles[dir] {
			if path.Dir(f) == dir && strings.HasSuffix(f, ".csproj") {
				return dir
			}
		}
		if dir == "." || dir == "/" || dir == "" {
			return "."
		}
	}
}

func (c *routeCtx) scanNetSource(f routeScanFile) {
	st := &c.net
	if st.funcs == nil {
		st.funcs, st.perFile, st.roots = map[string][]string{}, map[string]int{}, map[string]bool{}
	}
	if netRootRe.MatchString(f.src) {
		st.roots[f.path] = true
	}
	for _, m := range netUsePathBase.FindAllStringSubmatchIndex(f.src, -1) {
		if m[2] < 0 {
			c.note("aspnet", f.path, "UsePathBase argument is not a literal; no prefix applied")
			continue
		}
		st.pathBase = append(st.pathBase, netPathBase{dir: c.projectDir(f.path), prefix: f.src[m[2]:m[3]], site: siteAt(f, m[0])})
	}
	if strings.Contains(f.src, "apiVersion}") {
		c.scanNetVersions(f)
	}
	if !strings.Contains(f.src, "Map") {
		return
	}
	for _, m := range netMapDecl.FindAllStringSubmatch(f.src, -1) {
		st.funcs[m[1]] = append(st.funcs[m[1]], f.path)
		st.perFile[f.path]++
	}
	groups := map[string]string{}
	type grp struct{ parent, prefix string }
	gs := map[string]grp{}
	for _, m := range netGroupVar.FindAllStringSubmatch(f.src, -1) {
		gs[m[1]] = grp{m[2], m[3]}
	}
	var chain func(v string, depth int) string
	chain = func(v string, depth int) string {
		g, ok := gs[v]
		if !ok || depth > 8 {
			return ""
		}
		return chain(g.parent, depth+1) + "/" + g.prefix
	}
	for v := range gs {
		groups[v] = graph.NormalizePrefix(chain(v, 0))
	}
	add := func(off int, recv, prefix, fn string) {
		st.edges = append(st.edges, netEdge{fn: fn, edge: mountEdge{from: f.path, recv: recv, prefix: graph.NormalizePrefix(prefix), site: siteAt(f, off)}})
	}
	for _, m := range netMapCall.FindAllStringSubmatchIndex(f.src, -1) {
		recv, fn := f.src[m[2]:m[3]], f.src[m[4]:m[5]]
		if fn == "MapGroup" {
			continue
		}
		if p, ok := groups[recv]; ok {
			add(m[0], recv, p, fn)
		}
	}
	for _, m := range netChainCall.FindAllStringSubmatchIndex(f.src, -1) {
		recv := ""
		if m[2] >= 0 {
			recv = f.src[m[2]:m[3]]
		}
		add(m[0], recv, groups[recv]+"/"+f.src[m[4]:m[5]], f.src[m[6]:m[7]])
	}
	for _, m := range netStaticCall.FindAllStringSubmatchIndex(f.src, -1) {
		fn, arg := f.src[m[2]:m[3]], f.src[m[4]:m[5]]
		if p, ok := groups[arg]; ok && fn != "MapGroup" {
			add(m[0], arg, p, fn)
		}
	}
}

// scanNetVersions: [ApiVersion("1.0")] with a route template carrying
// {version:apiVersion} gets the version in the path. A URL segment carries
// the major version of 1.0 as "1" (v1), any other as written.
func (c *routeCtx) scanNetVersions(f routeScanFile) {
	versions := map[string]bool{}
	for _, m := range netApiVersion.FindAllStringSubmatch(f.src, -1) {
		versions[m[1]] = true
	}
	if len(versions) == 0 {
		return
	}
	if len(versions) > 1 {
		c.note("aspnet", f.path, "the file declares several [ApiVersion] values; the version token of its routes cannot be pinned")
		return
	}
	var ver string
	for v := range versions {
		ver = strings.TrimSuffix(v, ".0")
	}
	site := siteAt(f, strings.Index(f.src, "[ApiVersion"))
	for _, tok := range netVersionToken.FindAllString(f.src, -1) {
		c.t.RouteRewrites = append(c.t.RouteRewrites, graph.RouteRewrite{File: f.path, Old: tok, New: ver, Site: site})
	}
	c.t.RouteRewrites = dedupRewrites(c.t.RouteRewrites)
}

func dedupRewrites(in []graph.RouteRewrite) []graph.RouteRewrite {
	seen := map[[2]string]bool{}
	var out []graph.RouteRewrite
	for _, r := range in {
		k := [2]string{r.File, r.Old}
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out
}

// resolveNet emits UsePathBase prefixes and resolves MapGroup mounts.
func (c *routeCtx) resolveNet() {
	byDir := map[string][]netPathBase{}
	for _, p := range c.net.pathBase {
		byDir[p.dir] = append(byDir[p.dir], p)
	}
	for _, dir := range sortedMapKeys(byDir) {
		ps := byDir[dir]
		same := true
		for _, p := range ps[1:] {
			same = same && p.prefix == ps[0].prefix
		}
		if !same {
			c.note("aspnet", dir, "two different UsePathBase values in one project; no prefix applied")
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "aspnet", Layer: graph.RouteLayerContext, Dir: dir, Exts: []string{".cs"},
			Prefix: ps[0].prefix, Sites: []graph.PrefixSite{ps[0].site}})
	}
	var edges []mountEdge
	for _, e := range c.net.edges {
		files := c.net.funcs[e.fn]
		if len(files) != 1 {
			continue
		}
		me := e.edge
		me.target = files[0]
		edges = append(edges, me)
	}
	c.resolveMountChains(mountRules{
		framework: "aspnet-mapgroup", layer: graph.RouteLayerMount,
		root:    func(file string) bool { return c.net.roots[file] },
		several: func(file string) bool { return c.net.perFile[file] > 1 },
	}, edges)
}

var (
	laravelApiPrefix = regexp.MustCompile(`apiPrefix\s*:\s*['"]([^'"]*)['"]`)
	laravelApiParam  = regexp.MustCompile(`\bapi\s*:\s*[^,)]*routes/api\.php`)
	laravelRoutePre  = regexp.MustCompile(`(?:Route::|->)\s*prefix\s*\(\s*['"]([^'"]*)['"]\s*\)[\s\S]{0,240}?routes/api\.php`)
)

// scanPHPSource reads where routes/api.php is registered.
func (c *routeCtx) scanPHPSource(f routeScanFile) {
	switch {
	case strings.HasSuffix(f.path, "bootstrap/app.php") && strings.Contains(f.src, "withRouting"):
		api := laravelApiParam.FindStringIndex(f.src)
		if api == nil {
			return // routes/api.php is not registered
		}
		prefix, off := "api", api[0]
		if m := laravelApiPrefix.FindStringSubmatchIndex(f.src); m != nil {
			prefix, off = f.src[m[2]:m[3]], m[0]
		}
		c.addLaravel(path.Dir(path.Dir(f.path)), prefix, siteAt(f, off))
	case strings.HasSuffix(f.path, "RouteServiceProvider.php"):
		if m := laravelRoutePre.FindStringSubmatchIndex(f.src); m != nil {
			c.addLaravel(path.Dir(path.Dir(path.Dir(f.path))), f.src[m[2]:m[3]], siteAt(f, m[0]))
		}
	}
}

func (c *routeCtx) addLaravel(root, prefix string, site graph.PrefixSite) {
	routes := path.Join(root, "routes/api.php")
	if root == "." {
		routes = "routes/api.php"
	}
	if !c.fileSet[routes] {
		return
	}
	c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "laravel", Layer: graph.RouteLayerApp, Files: []string{routes}, Prefix: prefix, Sites: []graph.PrefixSite{site}})
}
