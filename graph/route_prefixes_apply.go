package graph

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// endpointFactPath is the path an endpoint fact states: the route when it
// starts with "/", else the route joined to the controller base path in From.
//
// "When the LLM emits the class name ("TomController") instead of the route
// prefix ("tom"), normalizeControllerBase recovers the conventional NestJS
// base path. When the route already starts with "/" it is absolute and the
// base is not a meaningful prefix.
func endpointFactPath(fact Fact) string {
	route := fact.Target
	if route == "" {
		route = fact.To
	}
	if strings.HasPrefix(route, "/") {
		return route
	}
	return joinRoutePath(normalizeControllerBase(fact.From), route)
}

// httpPrefixable says whether a context path or global prefix can apply to an
// endpoint of this method. Only HTTP routes carry one: gRPC services, GraphQL
// operations and WebSocket events are not served under a Nest global prefix or a
// Spring context path. An empty method is a GET.
func httpPrefixable(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "", "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE", "CONNECT", "ALL", "ANY":
		return true
	}
	return false
}

// applyRoutePrefixes joins, to every endpoint fact a model (or the parser)
// stated, the route prefix the config pass found for its file. Facts the config
// pass itself made (gateway routes) are the file's own text and stay as they
// are. A prefix is never doubled: a path that already carries it is unchanged.
// What could not be decided (two prefixes for one file) is logged, never
// guessed.
func (g *Graph) applyRoutePrefixes(files []fileFacts) {
	c := g.domainConfig
	if c == nil || (len(c.RoutePrefixes) == 0 && len(c.RouteRewrites) == 0 && len(c.RouteProps) == 0) {
		return
	}
	noted := map[string]bool{}
	for i := range files {
		for j := range files[i].facts {
			f := &files[i].facts[j]
			if g.engineFile(files[i].filePath) || f.Kind != "endpoint" || (f.Origin == configUseOrigin && !f.ComposedRoute) || f.InFilePath != "" || !httpPrefixable(f.Method) {
				continue
			}
			inFile := endpointFactPath(*f)
			res := c.ApplyRoutePrefix(files[i].filePath, inFile)
			if f.ComposedRoute {
				res = c.ApplyRoutePrefixExact(files[i].filePath, inFile)
			}
			if res.Note != "" && !noted[files[i].filePath] {
				noted[files[i].filePath] = true
				log.Printf("route prefix: %s: %s; the path is left as the file shows it", files[i].filePath, res.Note)
			}
			if res.Path == inFile || res.Path == "" {
				continue
			}
			if hasBadPathSegment(res.Path, isJVMFile(files[i].filePath)) && !hasBadPathSegment(inFile, isJVMFile(files[i].filePath)) {
				log.Printf("route prefix: %s: the prefix would put a variable of the program in the path (%s); the path is left as the file shows it", files[i].filePath, res.Path)
				g.noteFact(StagePrecision, files[i].filePath, *f, OutcomeKept, CodePrefixRefused, "the prefix would put a variable of the program in the path: "+res.Path)
				continue
			}
			before := *f
			f.InFilePath = inFile
			f.Target = res.Path
			f.PrefixSites = append(f.PrefixSites, res.Sites...)
			g.noteFact(StagePrecision, files[i].filePath, before, OutcomeRewritten, CodePrefixApplied, inFile+" -> "+res.Path)
		}
	}
}

// routePrefixEvidence adds the second claim of an endpoint whose path got a
// prefix from another file: the declaring line. Like the config row of a
// channel it only vouches (store.ConfigValueRule): when the declaration is
// gone the endpoint retires with it. Returns the number of rows written.
func (g *Graph) routePrefixEvidence(edgeKey string, fact Fact, extractorID string, revisionID int64) int {
	n := 0
	seen := map[PrefixSite]bool{}
	for _, s := range fact.PrefixSites {
		if s.File == "" || s.Text == "" || seen[s] {
			continue
		}
		seen[s] = true
		assertion, _ := json.Marshal(map[string]any{"substring": s.Text, "route_prefix": fact.Target, "in_file": fact.InFilePath})
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: s.File,
			LineStart: s.Line, LineEnd: s.Line,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			ASTRule:    store.ConfigValueRule,
			Confidence: 0.9, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		})
		n++
	}
	return n
}
