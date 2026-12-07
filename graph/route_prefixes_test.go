package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func prefixTable(ps ...RoutePrefix) *ConfigHosts {
	c := &ConfigHosts{}
	for _, p := range ps {
		c.AddRoutePrefix(p)
	}
	return c
}

var site = PrefixSite{File: "svc/application.yml", Line: 3, Text: "context-path: /api"}

func TestApplyRoutePrefix(t *testing.T) {
	cases := []struct {
		name string
		tbl  *ConfigHosts
		file string
		in   string
		want string
	}{
		{"joins a directory prefix", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}}), "svc/A.java", "/orders", "/api/orders"},
		{"idempotent", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}}), "svc/A.java", "/api/orders", "/api/orders"},
		{"never doubles", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}}), "svc/A.java", "/api", "/api"},
		{"other directory untouched", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}}), "other/A.java", "/orders", "/orders"},
		{"root path", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Sites: []PrefixSite{site}}), "A.java", "/", "/api"},
		{"layers join outermost first", prefixTable(
			RoutePrefix{Layer: RouteLayerApp, Dir: ".", Prefix: "/rest", Sites: []PrefixSite{site}},
			RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/ctx", Sites: []PrefixSite{site}},
		), "A.java", "/x", "/ctx/rest/x"},
		{"a part of the chain the path already has is not doubled", prefixTable(
			RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Sites: []PrefixSite{site}},
			RoutePrefix{Layer: RouteLayerVersion, Files: []string{"A.ts"}, Prefix: "/v1", Sites: []PrefixSite{site}},
		), "A.ts", "/api/cats", "/api/v1/cats"},
		{"exact file beats directory", prefixTable(
			RoutePrefix{Layer: RouteLayerMount, Dir: ".", Prefix: "/dir", Sites: []PrefixSite{site}},
			RoutePrefix{Layer: RouteLayerMount, Files: []string{"a.js"}, Prefix: "/file", Sites: []PrefixSite{site}},
		), "a.js", "/x", "/file/x"},
		{"deeper directory beats shallower", prefixTable(
			RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/root", Sites: []PrefixSite{site}},
			RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/svc", Sites: []PrefixSite{site}},
		), "svc/a.java", "/x", "/svc/x"},
		{"two different prefixes of one rank: no guess", prefixTable(
			RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/one", Sites: []PrefixSite{site}},
			RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/two", Sites: []PrefixSite{site}},
		), "svc/a.java", "/x", "/x"},
		{"exclude skips the prefix", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Exclude: []string{"/health", "/docs/*"}, Sites: []PrefixSite{site}}), "a.ts", "/health", "/health"},
		{"exclude wildcard", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Exclude: []string{"/docs/*"}, Sites: []PrefixSite{site}}), "a.ts", "/docs/x", "/docs/x"},
		{"a registration prefix replaces the router's own", prefixTable(RoutePrefix{Layer: RouteLayerMount, Files: []string{"v.py"}, Prefix: "/v2", Replace: "/own", Sites: []PrefixSite{site}}), "v.py", "/own/list", "/v2/list"},
		{"extension filter", prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: ".", Exts: []string{".java"}, Prefix: "/api", Sites: []PrefixSite{site}}), "a.ts", "/x", "/x"},
	}
	for _, c := range cases {
		got := c.tbl.ApplyRoutePrefix(c.file, c.in)
		if got.Path != c.want {
			t.Errorf("%s: %s -> %q, want %q", c.name, c.in, got.Path, c.want)
		}
		if got.Path != c.in && len(got.Sites) == 0 {
			t.Errorf("%s: applied with no evidence", c.name)
		}
	}
}

func TestApplyRoutePrefix_PlaceholdersAndRewrites(t *testing.T) {
	c := prefixTable()
	c.RouteProps = []RouteProp{{File: "A.java", Key: "api.base", Value: "/v2", Site: site}}
	c.RouteRewrites = []RouteRewrite{{File: "B.cs", Old: "{version:apiVersion}", New: "1", Site: site}}
	if got := c.ApplyRoutePrefix("A.java", "/${api.base}/orders"); got.Path != "/v2/orders" || len(got.Sites) != 1 {
		t.Errorf("placeholder: %+v", got)
	}
	if got := c.ApplyRoutePrefix("A.java", "/${unknown:fallback}/orders"); got.Path != "/${unknown:fallback}/orders" && got.Path != "/fallback/orders" {
		t.Errorf("default: %+v", got)
	}
	if got := c.ApplyRoutePrefix("A.java", "/${nothing}/x"); got.Path != "/${nothing}/x" {
		t.Errorf("an unresolvable placeholder must stay: %+v", got)
	}
	if got := c.ApplyRoutePrefix("B.cs", "/api/v{version:apiVersion}/items"); got.Path != "/api/v1/items" {
		t.Errorf("rewrite: %+v", got)
	}
}

// the end-to-end contract of the pass: a model fact without the prefix lands on
// the prefixed node, vouched by a second evidence row on the declaring file.
func TestResolver_JoinsRoutePrefixWithSecondEvidenceRow(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api",
		Sites: []PrefixSite{{File: "svc/src/main/resources/application.yml", Line: 3, Text: "context-path: /api"}}})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/src/main/java/OrderController.java", []Fact{
		{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"},
		{Kind: "endpoint", Method: "POST", Target: "/api/orders", FromType: "controller"}, // already prefixed
	}})
	got := activeEdgesOf(t, s, "EXPOSES_ENDPOINT")
	var keys []string
	for _, e := range got {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	wantOnly(t, "endpoints", keys, "contract:endpoint:demo:get:/api/orders", "contract:endpoint:demo:post:/api/orders")
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	for _, e := range edges {
		evs, _ := s.ListEvidenceByEdge(e.EdgeID)
		cfgRows, own := 0, 0
		for _, ev := range evs {
			switch {
			case ev.ASTRule == store.ConfigValueRule:
				cfgRows++
				if ev.FilePath != "svc/src/main/resources/application.yml" || ev.LineStart != 3 {
					t.Errorf("config row on %s:%d", ev.FilePath, ev.LineStart)
				}
			case ev.FilePath == "svc/src/main/java/OrderController.java":
				own++
			}
		}
		wantCfg := 1
		if strings.Contains(e.ToNodeKey, ":post:") {
			wantCfg = 0 // the file states the whole path itself
		}
		if cfgRows != wantCfg || own != 1 {
			t.Errorf("%s: config rows %d (want %d), own rows %d", e.ToNodeKey, cfgRows, wantCfg, own)
		}
	}
}

// The file's own row asserts the path the file shows, not the joined one.
func TestResolver_OwnEvidenceAssertsTheInFilePath(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}})
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if len(edges) != 1 {
		t.Fatalf("edges = %d", len(edges))
	}
	evs, _ := s.ListEvidenceByEdge(edges[0].EdgeID)
	for _, ev := range evs {
		if ev.FilePath == "svc/OrderController.java" && !strings.Contains(ev.Assertion, `"substring":"/orders"`) {
			t.Errorf("own row asserts %s", ev.Assertion)
		}
	}
}

// When the declaration disappears the endpoint retires with it.
func TestResolver_PrefixEndpointRetiresWhenDeclarationGoes(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}})
	if got := activeEdgesOf(t, s, "EXPOSES_ENDPOINT"); len(got) != 1 {
		t.Fatalf("edges = %v", got)
	}
	if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{site.File}); err != nil {
		t.Fatal(err)
	}
	revID, _ := s.CreateRevision("demo", "s2", "", "manual", "incremental", "{}")
	if _, _, err := s.RetireUnbackedByFiles("demo", []string{site.File}, revID); err != nil {
		t.Fatal(err)
	}
	if got := activeEdgesOf(t, s, "EXPOSES_ENDPOINT"); len(got) != 0 {
		t.Errorf("endpoint survived the loss of its prefix: %v", got)
	}
}

// A gateway route (config-use origin) is the file's own text and is not joined.
func TestResolver_GatewayRouteIsNotPrefixed(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Sites: []PrefixSite{site}})
	cfg.Routes = []GatewayRoute{{File: "gw/application.yml", ID: "r", URI: "http://orders:8080", URILine: 2, Paths: []GatewayPath{{Pattern: "/orders/**", Line: 3}}}}
	_, s, _ := resolveFiles(t, cfg, srcFacts{"gw/App.java", []Fact{}})
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		if strings.Contains(e, "/api/") {
			t.Errorf("gateway route was prefixed: %s", e)
		}
	}
}

// The model's claim is checked against the path the file shows: a correctly
// prefixed endpoint is not unsupported, a path the file does not show still is.
func TestResolve_PrefixedModelEndpointIsVerifiedByItsInFilePart(t *testing.T) {
	e := newBlobEnv(t)
	e.g.SetConfigHosts("testapp", prefixTable(RoutePrefix{Framework: "express", Layer: RouteLayerMount, Files: []string{"src/routes.ts"}, Prefix: "/api",
		Sites: []PrefixSite{{File: "src/app.ts", Line: 5, Text: "app.use('/api', routes)"}}}))
	file := "src/routes.ts"
	blob := e.checkout(t, file, "router.get('/orders/:id', order)\n")
	r := e.rev(t)
	e.read(t, r, file, blob, `[
		{"kind":"endpoint","target":"/orders/{id}","method":"GET","line":1},
		{"kind":"endpoint","target":"/ghost","method":"GET","line":1}
	]`)
	result, err := e.g.ResolveExtractions("testapp", r)
	if err != nil {
		t.Fatal(err)
	}
	if result.UnsupportedEndpoints != 1 {
		t.Errorf("unsupported endpoints = %d, want 1 (only /ghost)", result.UnsupportedEndpoints)
	}
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp", NodeType: "endpoint"})
	var names []string
	for _, n := range nodes {
		names = append(names, n.NodeKey)
	}
	wantOnly(t, "endpoint nodes", sortedStrings(names), "contract:endpoint:testapp:get:/api/ghost", "contract:endpoint:testapp:get:/api/orders/:id")
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// A gateway route is ANY; the nginx upstream names its server without a scheme,
// and the evidence line holds what the file really says.
func TestResolver_GatewayRouteKeepsANYAndUpstreamText(t *testing.T) {
	cfg := &ConfigHosts{Routes: []GatewayRoute{{File: "nginx/nginx.conf", ID: "nginx location /api/orders/", URI: "http://orders:8080", URIText: "orders:8080", URILine: 3,
		Paths: []GatewayPath{{Pattern: "/api/orders/", Line: 6}}}}}
	_, s, _ := resolveFiles(t, cfg, srcFacts{"gw/App.java", []Fact{
		{Kind: "endpoint", Method: "ANY", Target: "/proxy/x", FromType: "service"},
		{Kind: "endpoint", Target: "/plain", FromType: "service"},
	}})
	var keys []string
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	wantOnly(t, "endpoints", sortedStrings(keys),
		"contract:endpoint:demo:any:/api/orders",
		"contract:endpoint:demo:any:/proxy/x",
		"contract:endpoint:demo:get:/plain")
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	for _, e := range edges {
		evs, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			if ev.FilePath == "nginx/nginx.conf" && !strings.Contains(ev.Assertion, "orders:8080") {
				t.Errorf("evidence asserts %s", ev.Assertion)
			}
		}
	}
}

// Review finding 1: a context path / global prefix is an HTTP thing. gRPC,
// GraphQL operations and WebSocket events do not get it.
func TestResolver_PrefixIsOnlyForHTTPMethods(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "nest", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}})
	cases := []struct{ method, want string }{
		{"GET", "contract:endpoint:demo:get:/api/orders"},
		{"", "contract:endpoint:demo:get:/api/orders"},
		{"ANY", "contract:endpoint:demo:any:/api/orders"},
		{"GRPC", "contract:endpoint:demo:grpc:/orders.orderservice/list"},
		{"QUERY", "contract:endpoint:demo:query:/orders"},
		{"MUTATION", "contract:endpoint:demo:mutation:/orders"},
		{"SUBSCRIPTION", "contract:endpoint:demo:subscription:/orders"},
		{"WS", "contract:endpoint:demo:ws:/orders"},
	}
	for _, c := range cases {
		target := "/orders"
		if c.method == "GRPC" {
			target = "/orders.OrderService/List" // a gRPC route is package.Service/Method (spec W4)
		}
		_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.ts", []Fact{{Kind: "endpoint", Method: c.method, Target: target, FromType: "controller"}}})
		var keys []string
		for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
			keys = append(keys, e[strings.Index(e, "->")+3:])
		}
		wantOnly(t, "method "+c.method, keys, c.want)
	}
}

// Review finding 5: the model already wrote the version segment; the chain is
// [api, v1] and the path starts with v1, not with api. Nothing is doubled.
func TestApplyRoutePrefix_ChainSegmentsAlreadyInThePathAreNotDoubled(t *testing.T) {
	tbl := prefixTable(
		RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Sites: []PrefixSite{site}},
		RoutePrefix{Layer: RouteLayerVersion, Files: []string{"A.ts"}, Prefix: "/v1", Sites: []PrefixSite{site}},
	)
	for _, c := range []struct{ in, want string }{
		{"/v1/orders", "/api/v1/orders"},
		{"/orders", "/api/v1/orders"},
		{"/api/v1/orders", "/api/v1/orders"},
		{"/api/orders", "/api/v1/orders"},
		{"/orders/v1", "/api/v1/orders/v1"},
	} {
		if got := tbl.ApplyRoutePrefix("A.ts", c.in).Path; got != c.want {
			t.Errorf("%s -> %q, want %q", c.in, got, c.want)
		}
	}
}
