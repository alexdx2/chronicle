package scan

import (
	"bytes"
	"log"
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// Route prefixes, config pass. A model that reads one file cannot see a prefix
// declared in another (a context path in application.yml, app.use('/api',
// router) in main.ts, include_router in another module). This pass reads those
// declarations deterministically and records each prefix with the file and line
// that declares it in graph.ConfigHosts; the resolver joins it to the model's
// endpoint facts (graph/route_prefixes*.go).
//
// The pass is the repository's own parsers, not the independent reference in
// truth/extract (scan/ and graph/ never import it: scan/independence_test.go).
// The collectors are small and per framework:
//
//	route_prefixes_spring.go  Spring MVC/WebFlux, JAX-RS, Quarkus, Micronaut
//	route_prefixes_node.go    NestJS, Express/Koa/Fastify/Hono, Next.js
//	route_prefixes_py.go      FastAPI, Flask, Django
//	route_prefixes_go.go      chi, gin, echo, http.StripPrefix
//	route_prefixes_net.go     ASP.NET, Laravel
//
// A prefix that cannot be decided (two different values for one module, a
// variable nothing defines) is never guessed: a note is recorded and the path
// stays as the file shows it.

// routeScanFile is one source file handed to the collectors.
type routeScanFile struct {
	path string
	raw  string // as written, for evidence lines
	src  string // comments blanked, offsets and lines identical to raw
}

// routeCtx is the state of one route-prefix pass over a domain's files.
type routeCtx struct {
	t          *graph.ConfigHosts
	root       string
	files      []string
	fileSet    map[string]bool
	manifestOf func(string) string
	modFiles   map[string][]string // module dir -> files

	props  []routeProp // Spring-style properties of application config files
	spring springState
	jaxrs  jaxrsState
	node   nodeState
	py     pyState
	gos    goState
	net    netState
	ktor   ktorState
	drf    drfState
	iface  ifaceState
	// ktorPending are the Kotlin files whose route blocks wait for the whole
	// repository's Route functions to be known.
	ktorPending []ktorFile
	consts      []graph.StringConst
	constIdx    map[string][]graph.StringConst
	// nginxUps are the upstream blocks of every nginx file: name -> first server
	nginxUps map[string]string
}

// collectRoutePrefixes runs the pass over files (repo-relative, tracked, sorted)
// and returns the config files it read that carry nothing else (gateway
// tables); the caller records them as covered.
func collectRoutePrefixes(t *graph.ConfigHosts, root string, files []string, manifestOf func(string) string) []string {
	c := &routeCtx{t: t, root: root, files: files, fileSet: map[string]bool{}, manifestOf: manifestOf, modFiles: map[string][]string{}}
	for _, f := range files {
		c.fileSet[f] = true
		if !lexicon.Default().IsTestPath(f) {
			m := c.moduleDir(f)
			c.modFiles[m] = append(c.modFiles[m], f)
		}
	}
	c.t.Code = buildCodeIndex(root, files)
	c.consts = constsFromIndex(c.t.Code)
	var gateway []string
	for _, p := range files {
		if !isRouteScanned(p) {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		f := routeScanFile{path: p, raw: string(raw), src: string(srccomment.Strip(p, raw))}
		c.scanFile(f)
		if c.scanGatewayFile(f) {
			gateway = append(gateway, p)
		}
	}
	c.resolveSpring()
	c.resolveJaxrs()
	c.resolveJaxrsResources()
	c.resolveNode()
	c.resolvePy()
	c.resolveGo()
	c.resolveNet()
	c.resolveKtor()
	c.resolveDRF()
	c.resolveIface()
	c.t.StringConsts = append(c.t.StringConsts, c.consts...)
	c.resolveNginxUpstreams()
	for _, n := range c.t.RouteNotes {
		log.Printf("scan: route prefix: %s: %s: %s", n.Framework, n.File, n.Reason)
	}
	return gateway
}

// isRouteScanned: the files a collector may read. Declarations, tests, vendored
// and generated trees are not.
func isRouteScanned(p string) bool {
	lower := strings.ToLower(p)
	if lexicon.Default().IsTestPath(p) || strings.HasSuffix(lower, ".d.ts") || strings.HasSuffix(lower, ".min.js") {
		return false
	}
	for _, skip := range []string{"node_modules/", "vendor/", "/target/", "/build/", "/dist/", "/.next/", "/venv/", "/.venv/", "/site-packages/", "/bin/", "/obj/"} {
		if strings.Contains("/"+lower, skip) {
			return false
		}
	}
	base := path.Base(lower)
	if base == "go.mod" || base == "build.gradle" {
		return true
	}
	switch path.Ext(lower) {
	case ".java", ".kt", ".kts", ".scala", ".groovy", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts",
		".py", ".go", ".cs", ".php", ".properties", ".yml", ".yaml", ".xml", ".conf", ".template":
		return true
	}
	return base == "nginx.conf" || strings.HasPrefix(base, "kong")
}

// scanFile dispatches one file to the collectors that read it.
func (c *routeCtx) scanFile(f routeScanFile) {
	ext := strings.ToLower(path.Ext(f.path))
	if path.Base(f.path) == "go.mod" {
		c.scanGoMod(f)
		return
	}
	if b := path.Base(f.path); b == "build.gradle" || b == "build.gradle.kts" {
		c.scanBuildStack(f)
	}
	switch ext {
	case ".properties", ".yml", ".yaml":
		c.scanProps(f)
	case ".xml":
		c.scanXML(f)
	case ".java", ".kt", ".kts", ".scala", ".groovy":
		c.scanJVMSource(f)
		if ext == ".kt" {
			c.scanKtorSource(f)
		}
	case ".conf":
		c.scanKtorConf(f)
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		c.scanNodeSource(f)
	case ".py":
		c.scanPySource(f)
		c.scanDRFSource(f)
	case ".go":
		c.scanGoSource(f)
	case ".cs":
		c.scanNetSource(f)
	case ".php":
		c.scanPHPSource(f)
	}
}

// moduleDir is the directory of the build module that owns file: the nearest
// pom.xml / build.gradle, else the directory above src/, else the root.
func (c *routeCtx) moduleDir(file string) string {
	if m := c.manifestOf(file); m != "" {
		return path.Dir(m)
	}
	if i := strings.Index("/"+file, "/src/"); i > 0 {
		return strings.TrimPrefix(("/" + file)[:i], "/")
	} else if i == 0 {
		return "."
	}
	return "."
}

// moduleFiles lists the tracked source files of a module with one of exts.
func (c *routeCtx) moduleFiles(module string, exts ...string) []string {
	var out []string
	for _, f := range c.modFiles[module] {
		if hasAnyExt(f, exts) {
			out = append(out, f)
		}
	}
	return out
}

func hasAnyExt(f string, exts []string) bool {
	e := strings.ToLower(path.Ext(f))
	for _, x := range exts {
		if e == x {
			return true
		}
	}
	return false
}

func (c *routeCtx) note(framework, file, reason string) {
	c.t.NoteRoute(framework, file, reason)
}

// siteAt is the declaration site of the byte offset off in f: its line and the
// trimmed text of that line, which is what an evidence row asserts the file
// contains.
func siteAt(f routeScanFile, off int) graph.PrefixSite {
	if off < 0 {
		off = 0
	}
	if off > len(f.raw) {
		off = len(f.raw)
	}
	line := 1 + strings.Count(f.raw[:off], "\n")
	start := strings.LastIndexByte(f.raw[:off], '\n') + 1
	end := strings.IndexByte(f.raw[off:], '\n')
	if end < 0 {
		end = len(f.raw)
	} else {
		end += off
	}
	text := strings.TrimSpace(strings.TrimSuffix(f.raw[start:end], "\r"))
	if len(text) > 300 {
		text = strings.TrimSpace(text[:300])
	}
	return graph.PrefixSite{File: f.path, Line: line, Text: text}
}

// siteLine is siteAt for a 1-based line number.
func siteLine(f routeScanFile, line int) graph.PrefixSite {
	off, l := 0, 1
	for l < line {
		i := strings.IndexByte(f.raw[off:], '\n')
		if i < 0 {
			break
		}
		off += i + 1
		l++
	}
	return siteAt(f, off)
}

// distinctValues groups values with their sites; the second result is false
// when there are none.
type valued struct {
	value string
	site  graph.PrefixSite
}

// uniqueValue returns the one distinct value of vs. ok is false for none;
// ambiguous is true for several different ones.
func uniqueValue(vs []valued) (v valued, ok, ambiguous bool) {
	if len(vs) == 0 {
		return valued{}, false, false
	}
	first := vs[0]
	for _, o := range vs[1:] {
		if o.value != first.value {
			return valued{}, false, true
		}
	}
	return first, true, false
}

func containsAny(b []byte, subs ...string) bool {
	for _, s := range subs {
		if bytes.Contains(b, []byte(s)) {
			return true
		}
	}
	return false
}

// sortedMapKeys is a stable iteration order over a string-keyed map.
func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
