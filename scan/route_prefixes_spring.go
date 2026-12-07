package scan

import (
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
)

// Spring MVC / WebFlux, Quarkus, Micronaut and JAX-RS: the context path and
// the application path live in the config of the build module that holds the
// controllers (application.yml / .properties, @ApplicationPath, web.xml,
// jboss-web.xml). A module's controllers get the module's own value: a
// profile file counts only when no base file states the key, and two different
// values for one module are an ambiguity, never a guess.

// routeProp is one property of an application config file.
type routeProp struct {
	module  string
	key     string
	value   string
	profile bool
	site    graph.PrefixSite
}

type springState struct {
	refs   []placeholderRef // ${key} inside a mapping annotation
	stack  map[string]webStack
	routes map[string]bool // source files with Quarkus Reactive Routes (@Route) and no @Path
}

// webStack is what a build file says about a module's Spring web starters.
type webStack struct{ mvc, flux bool }

var (
	starterMVCRe   = regexp.MustCompile(`spring-boot-starter-web(?:[^\w\-]|$)`)
	starterFluxRe  = regexp.MustCompile(`spring-boot-starter-webflux`)
	quarkusRouteRe = regexp.MustCompile(`@Route\s*\(`)
	pathAnnotRe    = regexp.MustCompile(`@Path\s*\(`)
)

// scanBuildStack records which Spring web starter a pom.xml / build.gradle names.
func (c *routeCtx) scanBuildStack(f routeScanFile) {
	st := webStack{mvc: starterMVCRe.MatchString(f.src), flux: starterFluxRe.MatchString(f.src)}
	if !st.mvc && !st.flux {
		return
	}
	if c.spring.stack == nil {
		c.spring.stack = map[string]webStack{}
	}
	m := c.moduleDir(f.path)
	cur := c.spring.stack[m]
	c.spring.stack[m] = webStack{mvc: cur.mvc || st.mvc, flux: cur.flux || st.flux}
}

// reactive says the module is a WebFlux application: both starters on the
// classpath make Spring Boot pick MVC.
func (s webStack) reactive() bool { return s.flux && !s.mvc }

// servlet says the module is a Spring MVC (servlet) application.
func (s webStack) servlet() bool { return s.mvc }

type placeholderRef struct {
	file string
	key  string
}

type jaxrsApp struct {
	module string
	value  string
	ident  string // a constant instead of a literal
	site   graph.PrefixSite
}

type jaxrsState struct {
	apps     []jaxrsApp
	servlets []valued // web.xml url-patterns of a JAX-RS servlet, key = module in site.File dir
	servletM []string // module of each servlets entry
	roots    map[string][]valued
	wars     map[string]valued // module -> finalName of a war build
	classes  []jaxClass        // resource classes of every module (route_endpoints_jaxrs.go)
}

var (
	appConfigRe = regexp.MustCompile(`^(?:application|bootstrap)(?:-[A-Za-z0-9_.\-]+)?\.(?:ya?ml|properties)$`)
	profileRe   = regexp.MustCompile(`^(?:application|bootstrap)-[A-Za-z0-9_.\-]+\.`)
)

// scanProps reads one application config file into properties.
func (c *routeCtx) scanProps(f routeScanFile) {
	base := path.Base(f.path)
	if !appConfigRe.MatchString(base) {
		return
	}
	module := c.moduleDir(f.path)
	fileProfile := profileRe.MatchString(base)
	add := func(key, value string, line int, profile bool) {
		value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"'`))
		if strings.HasPrefix(key, "%") { // Quarkus: %prod.quarkus.http.root-path
			if i := strings.Index(key, "."); i > 0 {
				key, profile = key[i+1:], true
			}
		}
		c.props = append(c.props, routeProp{module: module, key: key, value: value, profile: profile, site: siteLine(f, line)})
	}
	if strings.HasSuffix(base, ".properties") {
		for i, line := range strings.Split(f.raw, "\n") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if line == "" || line[0] == '#' || line[0] == '!' {
				continue
			}
			k, v, ok := cutProp(line)
			if ok {
				add(k, v, i+1, fileProfile)
			}
		}
		return
	}
	dec := yaml.NewDecoder(strings.NewReader(f.raw))
	for d := 0; d < 16; d++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if len(doc.Content) == 0 {
			continue
		}
		var leaves []yamlLeaf
		walkYAMLLeaves(doc.Content[0], "", &leaves)
		docProfile := fileProfile
		for _, l := range leaves {
			if l.key == "spring.config.activate.on-profile" || l.key == "spring.profiles" {
				docProfile = true
			}
		}
		for _, l := range leaves {
			add(l.key, l.value, l.line, docProfile)
		}
	}
}

func cutProp(line string) (key, value string, ok bool) {
	i := strings.IndexAny(line, "=:")
	if i <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
}

type yamlLeaf struct {
	key, value string
	line       int
}

func walkYAMLLeaves(n *yaml.Node, prefix string, out *[]yamlLeaf) {
	for _, kv := range gwPairs(n) {
		k, v := kv[0], kv[1]
		key := joinKeyPath(prefix, k.Value)
		switch {
		case v == nil:
		case v.Kind == yaml.ScalarNode:
			*out = append(*out, yamlLeaf{key: key, value: v.Value, line: v.Line})
		case v.Kind == yaml.MappingNode:
			walkYAMLLeaves(v, key, out)
		}
	}
}

// propValues is the module's values of key: base files first, profile files
// only when no base file states it.
func (c *routeCtx) propValues(module string, keys ...string) []valued {
	var base, prof []valued
	for _, p := range c.props {
		if p.module != module || !hasKey(keys, p.key) {
			continue
		}
		if p.profile {
			prof = append(prof, valued{p.value, p.site})
		} else {
			base = append(base, valued{p.value, p.site})
		}
	}
	if len(base) > 0 {
		return base
	}
	return prof
}

func hasKey(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

type propRule struct {
	framework string
	layer     int
	keys      []string
}

var jvmPropRules = []propRule{
	{"spring", graph.RouteLayerContext, []string{"server.servlet.context-path", "server.context-path"}},
	{"spring-webflux", graph.RouteLayerContext, []string{"spring.webflux.base-path"}},
	{"spring-servlet", graph.RouteLayerApp, []string{"spring.mvc.servlet.path"}},
	{"quarkus", graph.RouteLayerContext, []string{"quarkus.http.root-path"}},
	{"quarkus-rest", graph.RouteLayerApp, []string{"quarkus.rest.path", "quarkus.resteasy.path", "quarkus.resteasy-reactive.path"}},
	{"micronaut", graph.RouteLayerContext, []string{"micronaut.server.context-path"}},
}

var jvmExts = []string{".java", ".kt", ".scala", ".groovy"}

// resolveSpring turns the modules' properties into prefixes and resolves the
// ${placeholders} of mapping annotations.
func (c *routeCtx) resolveSpring() {
	modules := map[string]bool{}
	for _, p := range c.props {
		modules[p.module] = true
	}
	for _, m := range sortedMapKeys(modules) {
		for _, r := range jvmPropRules {
			if !c.ruleAppliesToStack(r, c.spring.stack[m]) {
				continue
			}
			vals := c.propValues(m, r.keys...)
			if len(vals) == 0 {
				continue
			}
			v, ok, amb := uniqueValue(vals)
			if amb {
				c.note(r.framework, m, "two different values for "+r.keys[0]+" in module "+m+"; no prefix applied")
				continue
			}
			if !ok {
				continue
			}
			val, resolved := resolvePropValue(v.value)
			if !resolved {
				c.note(r.framework, v.site.File, "the value of "+r.keys[0]+" ("+v.value+") cannot be resolved; no prefix applied")
				continue
			}
			files := c.moduleFiles(m, jvmExts...)
			if r.framework == "quarkus-rest" {
				files = withoutFiles(files, c.spring.routes) // Reactive Routes ignore quarkus.rest.path
			}
			if len(files) == 0 {
				continue
			}
			c.t.AddRoutePrefix(graph.RoutePrefix{Framework: r.framework, Layer: r.layer, Files: files, Prefix: val, Sites: []graph.PrefixSite{v.site}})
		}
	}
	for _, ref := range c.spring.refs {
		m := c.moduleDir(ref.file)
		v, ok, amb := uniqueValue(c.propValues(m, ref.key))
		if amb {
			c.note("spring", ref.file, "the placeholder ${"+ref.key+"} has two values in module "+m)
			continue
		}
		if !ok {
			continue
		}
		val, resolved := resolvePropValue(v.value)
		if !resolved {
			continue
		}
		c.t.RouteProps = append(c.t.RouteProps, graph.RouteProp{File: ref.file, Key: ref.key, Value: val, Site: v.site})
	}
}

// ruleAppliesToStack: Spring ignores the servlet properties in a WebFlux
// application and spring.webflux.base-path in an MVC one. A module whose build
// file names neither starter keeps every rule.
func (c *routeCtx) ruleAppliesToStack(r propRule, st webStack) bool {
	switch r.framework {
	case "spring", "spring-servlet":
		return !st.reactive()
	case "spring-webflux":
		return !st.servlet()
	}
	return true
}

func withoutFiles(files []string, drop map[string]bool) []string {
	out := files[:0:0]
	for _, f := range files {
		if !drop[f] {
			out = append(out, f)
		}
	}
	return out
}

var placeholderValueRe = regexp.MustCompile(`^\$\{[^:}]*:([^}]*)\}$`)

// resolvePropValue reads a property value as a path: a literal is itself, a
// whole-value ${ENV:default} is its default, anything else with a placeholder
// is unresolved.
func resolvePropValue(v string) (string, bool) {
	if !strings.Contains(v, "${") {
		return v, true
	}
	if m := placeholderValueRe.FindStringSubmatch(v); m != nil && !strings.Contains(m[1], "${") {
		return m[1], true
	}
	return "", false
}

var (
	mappingAnnotationRe = regexp.MustCompile(`@(?:Request|Get|Post|Put|Delete|Patch)Mapping\s*\(([^)]*)\)`)
	placeholderKeyRe    = regexp.MustCompile(`\$\{\s*([A-Za-z0-9_.\-]+)\s*(?::[^}]*)?\}`)
	applicationPathRe   = regexp.MustCompile(`@ApplicationPath\s*\(\s*(?:value\s*=\s*)?(?:"([^"]*)"|([A-Za-z_][\w.]*))\s*\)`)
)

// scanJVMSource reads the annotations a prefix hangs on: @ApplicationPath and
// the ${placeholders} of mapping annotations.
func (c *routeCtx) scanJVMSource(f routeScanFile) {
	module := c.moduleDir(f.path)
	if ext := strings.ToLower(path.Ext(f.path)); ext == ".java" || ext == ".kt" {
		c.scanJaxrsSource(f)
		c.scanIfaceSource(f)
	}
	if strings.Contains(f.src, "Mapping") && strings.Contains(f.src, "${") {
		seen := map[string]bool{}
		for _, m := range mappingAnnotationRe.FindAllStringSubmatch(f.src, -1) {
			for _, k := range placeholderKeyRe.FindAllStringSubmatch(m[1], -1) {
				if !seen[k[1]] {
					seen[k[1]] = true
					c.spring.refs = append(c.spring.refs, placeholderRef{file: f.path, key: k[1]})
				}
			}
		}
	}
	if strings.Contains(f.src, "@Route") && quarkusRouteRe.MatchString(f.src) && !pathAnnotRe.MatchString(f.src) {
		if c.spring.routes == nil {
			c.spring.routes = map[string]bool{}
		}
		c.spring.routes[f.path] = true
	}
	if strings.Contains(f.src, "@ApplicationPath") {
		for _, m := range applicationPathRe.FindAllStringSubmatchIndex(f.src, -1) {
			app := jaxrsApp{module: module, site: siteAt(f, m[0])}
			if m[2] >= 0 {
				app.value = f.src[m[2]:m[3]]
			} else {
				app.ident = f.src[m[4]:m[5]]
			}
			c.jaxrs.apps = append(c.jaxrs.apps, app)
		}
	}
}

var (
	webServletRe  = regexp.MustCompile(`(?s)<servlet>(.*?)</servlet>`)
	webMappingRe  = regexp.MustCompile(`(?s)<servlet-mapping>(.*?)</servlet-mapping>`)
	xmlNameRe     = regexp.MustCompile(`<servlet-name>\s*([^<\s]+)\s*</servlet-name>`)
	servletClsRe  = regexp.MustCompile(`<servlet-class>\s*([^<\s]+)\s*</servlet-class>`)
	xmlPatternRe  = regexp.MustCompile(`<url-pattern>\s*([^<\s]+)\s*</url-pattern>`)
	contextRootRe = regexp.MustCompile(`<context-root>\s*([^<\s]*)\s*</context-root>`)
	finalNameRe   = regexp.MustCompile(`<finalName>\s*([^<\s$]+)\s*</finalName>`)
	packagingRe   = regexp.MustCompile(`<packaging>\s*war\s*</packaging>`)
)

// jaxrsServletClasses are the servlets that serve JAX-RS resources.
var jaxrsServletClasses = []string{
	"org.glassfish.jersey.servlet.ServletContainer", "org.jboss.resteasy.plugins.server.servlet.HttpServletDispatcher",
	"org.jboss.resteasy.plugins.server.servlet.Filter30Dispatcher", "org.apache.cxf.jaxrs.servlet.CXFNonSpringJaxrsServlet",
	"com.sun.jersey.spi.container.servlet.ServletContainer", "org.apache.wink.server.internal.servlet.RestServlet",
}

// scanXML reads web.xml, jboss-web.xml and a war module's pom.xml.
func (c *routeCtx) scanXML(f routeScanFile) {
	module := c.moduleDir(f.path)
	switch path.Base(f.path) {
	case "web.xml":
		c.scanWebXML(f, module)
	case "jboss-web.xml":
		if m := contextRootRe.FindStringSubmatchIndex(f.src); m != nil {
			if c.jaxrs.roots == nil {
				c.jaxrs.roots = map[string][]valued{}
			}
			c.jaxrs.roots[module] = append(c.jaxrs.roots[module], valued{f.src[m[2]:m[3]], siteAt(f, m[0])})
		}
	case "pom.xml":
		c.scanBuildStack(f)
		if packagingRe.MatchString(f.src) {
			if m := finalNameRe.FindStringSubmatchIndex(f.src); m != nil {
				if c.jaxrs.wars == nil {
					c.jaxrs.wars = map[string]valued{}
				}
				c.jaxrs.wars[path.Dir(f.path)] = valued{f.src[m[2]:m[3]], siteAt(f, m[0])}
			}
		}
	}
}

func (c *routeCtx) scanWebXML(f routeScanFile, module string) {
	isJaxrs := map[string]bool{}
	for _, m := range webServletRe.FindAllStringSubmatch(f.src, -1) {
		name := xmlNameRe.FindStringSubmatch(m[1])
		cls := servletClsRe.FindStringSubmatch(m[1])
		if name == nil {
			continue
		}
		if cls != nil && hasKey(jaxrsServletClasses, cls[1]) {
			isJaxrs[name[1]] = true
		} else if strings.Contains(m[1], "javax.ws.rs.Application") || strings.Contains(m[1], "jakarta.ws.rs.Application") {
			isJaxrs[name[1]] = true
		}
	}
	for _, m := range webMappingRe.FindAllStringSubmatchIndex(f.src, -1) {
		block := f.src[m[2]:m[3]]
		name := xmlNameRe.FindStringSubmatch(block)
		pat := xmlPatternRe.FindStringSubmatchIndex(block)
		if name == nil || pat == nil || !isJaxrs[name[1]] {
			continue
		}
		val := block[pat[2]:pat[3]]
		c.jaxrs.servlets = append(c.jaxrs.servlets, valued{value: val, site: siteAt(f, m[2]+pat[0])})
		c.jaxrs.servletM = append(c.jaxrs.servletM, module)
	}
}

// resolveJaxrs gives each JAX-RS module its application path (a web.xml
// mapping beats the annotation) and, when the module states one explicitly, its
// WAR context root.
func (c *routeCtx) resolveJaxrs() {
	type app struct{ vals []valued }
	byModule := map[string]*app{}
	for i, s := range c.jaxrs.servlets {
		m := c.jaxrs.servletM[i]
		if byModule[m] == nil {
			byModule[m] = &app{}
		}
		s.value = strings.TrimSuffix(strings.TrimSuffix(s.value, "*"), "/")
		byModule[m].vals = append(byModule[m].vals, s)
	}
	annotated := map[string][]valued{}
	for _, a := range c.jaxrs.apps {
		v := a.value
		if a.ident != "" {
			var ok bool
			if v, ok = c.constPath(a.ident); !ok {
				c.note("jaxrs", a.site.File, "@ApplicationPath("+a.ident+") is not a literal; no prefix applied")
				continue
			}
		}
		annotated[a.module] = append(annotated[a.module], valued{v, a.site})
	}
	modules := map[string]bool{}
	for m := range byModule {
		modules[m] = true
	}
	for m := range annotated {
		modules[m] = true
	}
	for _, m := range sortedMapKeys(modules) {
		vals := annotated[m]
		if a := byModule[m]; a != nil {
			vals = a.vals
		}
		v, ok, amb := uniqueValue(vals)
		if amb {
			c.note("jaxrs", m, "two different JAX-RS application paths in module "+m+"; no prefix applied")
			continue
		}
		if !ok {
			continue
		}
		files := c.moduleFiles(m, jvmExts...)
		if len(files) == 0 {
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "jaxrs", Layer: graph.RouteLayerApp, Files: files, Prefix: v.value, Sites: []graph.PrefixSite{v.site}})
		c.jaxrsContextRoot(m, files)
	}
}

// jaxrsContextRoot adds the WAR context root of a JAX-RS module: an explicit
// <context-root> of jboss-web.xml, or the finalName of a war build (ROOT is
// the root context). Only what the build states is used.
func (c *routeCtx) jaxrsContextRoot(module string, files []string) {
	if v, ok, amb := uniqueValue(c.jaxrs.roots[module]); ok {
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "jaxrs-war", Layer: graph.RouteLayerContext, Files: files, Prefix: v.value, Sites: []graph.PrefixSite{v.site}})
		return
	} else if amb {
		c.note("jaxrs-war", module, "two different context roots in module "+module+"; no prefix applied")
		return
	}
	w, ok := c.jaxrs.wars[module]
	if !ok {
		return
	}
	root := "/" + w.value
	if strings.EqualFold(w.value, "ROOT") {
		return // the root context: no prefix
	}
	c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "jaxrs-war", Layer: graph.RouteLayerContext, Files: files, Prefix: root, Sites: []graph.PrefixSite{w.site}})
}

// constPath resolves a constant name to a path value when the repository
// defines exactly one constant of that name (the last segment of a qualified
// name) and its value is a path.
func (c *routeCtx) constPath(expr string) (string, bool) {
	name := expr
	class := ""
	if i := strings.LastIndex(expr, "."); i >= 0 {
		class, name = expr[:i], expr[i+1:]
		if j := strings.LastIndex(class, "."); j >= 0 {
			class = class[j+1:]
		}
	}
	var hits []graph.StringConst
	for _, k := range c.constsNamed(name) {
		if class == "" || strings.EqualFold(k.Class, class) {
			hits = append(hits, k)
		}
	}
	if len(hits) == 0 {
		return "", false
	}
	for _, h := range hits[1:] {
		if h.Value != hits[0].Value {
			return "", false
		}
	}
	return hits[0].Value, true
}
