package graph

import (
	"fmt"
	"strings"

	"github.com/alexdx2/chronicle-core/validate"
)

// Endpoints the config pass derives whole, and model endpoints it supersedes.
//
// Some routes exist only as a composition of several files and annotations: a
// JAX-RS sub-resource reached through a locator method, the routes of a DRF
// router (`register("customers", ViewSet)` is the one line that holds them), an
// operation a controller inherits from an interface. A model that reads one
// file cannot state them, and a prefix applied to what it did state cannot
// create them. The collectors (scan/route_endpoints*.go) read the declarations
// and record each endpoint with the line that declares it; the resolver turns
// them into facts of that line (injectRouteEndpoints). The same declarations
// say which model facts are no routes at all (a router Mount call, a locator
// method, an interface-implementing controller's guesses): those are dropped
// (dropRouteEndpoints). Graph-side code: it never imports truth/*.

// RouteEndpoint is one endpoint the scan composed from declarations.
type RouteEndpoint struct {
	File   string
	Line   int    // 1-based line that declares the route (annotation, register call)
	Method string // "" is GET
	Path   string // the complete path, as the node is made from it
	// Text is what File holds on Line: the evidence anchor of the endpoint.
	Text     string
	FromType string // "controller" unless said otherwise
	Note     string
	// Sites are the other lines the path is composed of (context root,
	// application path, locator, mount): each becomes a second evidence row.
	Sites []PrefixSite
}

// RouteDrop names model endpoint facts of File that are no route. A fact is
// dropped when it matches Method (empty = any) and either All is set, or its
// path (after canonical spelling) is one of Paths, or its line lies in
// [LineFrom, LineTo].
type RouteDrop struct {
	File     string
	Method   string // "" = any method, "ANY" = only the any-method facts
	Paths    []string
	LineFrom int
	LineTo   int
	All      bool
	Reason   string
}

// AddRouteEndpoint records a composed endpoint; one without a file, a line, a
// path or its anchoring text is dropped (nothing would vouch for it).
func (c *ConfigHosts) AddRouteEndpoint(e RouteEndpoint) {
	if e.File == "" || e.Line <= 0 || e.Text == "" || strings.TrimSpace(e.Path) == "" {
		return
	}
	e.Path = "/" + strings.Join(splitRoute(e.Path), "/")
	for _, o := range c.RouteEndpoints {
		if o.File == e.File && o.Line == e.Line && strings.EqualFold(o.Method, e.Method) && o.Path == e.Path {
			return
		}
	}
	c.RouteEndpoints = append(c.RouteEndpoints, e)
}

// AddRouteDrop records model endpoint facts that are no route.
func (c *ConfigHosts) AddRouteDrop(d RouteDrop) {
	if d.File == "" || (!d.All && len(d.Paths) == 0 && d.LineFrom <= 0) {
		return
	}
	c.RouteDrops = append(c.RouteDrops, d)
}

// injectRouteEndpoints adds the composed endpoints to the facts of the file
// that declares them. Like the other injections it only touches a file the
// extraction looked at, so an excluded file gets no fact.
func (g *Graph) injectRouteEndpoints(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || len(c.RouteEndpoints) == 0 {
		return files
	}
	var scanned map[string]bool
	for _, e := range c.RouteEndpoints {
		i, ok := idx[e.File]
		if !ok {
			if scanned == nil {
				scanned = g.coveredFiles(domainKey)
			}
			if !scanned[e.File] {
				g.note(Disposition{File: e.File, Line: e.Line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject,
					Raw: routeEndpointRaw(e), Outcome: OutcomeDropped, Code: CodeAddFileNotScanned,
					Detail: "the scan has no coverage row for the file"})
				continue
			}
			files = append(files, fileFacts{filePath: e.File})
			i = len(files) - 1
			idx[e.File] = i
		}
		key := fmt.Sprintf("%s\x00routeep\x00%d\x00%s\x00%s", e.File, e.Line, strings.ToUpper(e.Method), e.Path)
		if seen[key] {
			continue
		}
		seen[key] = true
		from := e.FromType
		if from == "" {
			from = "controller"
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "endpoint", Method: e.Method, Target: e.Path, FromType: from,
			Origin: configUseOrigin, Line: e.Line, Text: e.Text, EvidenceText: e.Text,
			PrefixSites: e.Sites, ComposedRoute: true, Confidence: 1.0, Note: e.Note,
		})
	}
	return files
}

// dropRouteEndpoints removes, from the model's endpoint facts, the ones a
// collector showed to be no route. Facts the config pass made stay.
func (g *Graph) dropRouteEndpoints(files []fileFacts) {
	c := g.domainConfig
	if c == nil || len(c.RouteDrops) == 0 {
		return
	}
	byFile := map[string][]RouteDrop{}
	for _, d := range c.RouteDrops {
		byFile[d.File] = append(byFile[d.File], d)
	}
	for i := range files {
		drops := byFile[files[i].filePath]
		if len(drops) == 0 {
			continue
		}
		kept := files[i].facts[:0]
		for _, f := range files[i].facts {
			if f.Kind == "endpoint" && f.Origin != configUseOrigin && dropMatches(drops, f) {
				g.noteFact(StagePrecision, files[i].filePath, f, OutcomeDropped, CodeRouteDrop, "a route collector showed the fact to be no route")
				continue
			}
			kept = append(kept, f)
		}
		files[i].facts = kept
	}
}

func dropMatches(drops []RouteDrop, f Fact) bool {
	method := strings.ToUpper(strings.TrimSpace(f.Method))
	if method == "" {
		method = "GET"
	}
	path := validate.CanonicalRoutePath("/" + strings.Join(splitRoute(endpointFactPath(f)), "/"))
	for _, d := range drops {
		if d.Method != "" && !strings.EqualFold(d.Method, method) {
			continue
		}
		if d.All || (d.LineFrom > 0 && f.Line >= d.LineFrom && f.Line <= d.LineTo) {
			return true
		}
		for _, p := range d.Paths {
			if validate.CanonicalRoutePath("/"+strings.Join(splitRoute(p), "/")) == path {
				return true
			}
		}
	}
	return false
}
