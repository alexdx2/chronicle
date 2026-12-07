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

// orderModel is the route model of one controller file with one GET /orders site.
func orderModel(file string) *RouteModel {
	return &RouteModel{
		Nodes: []RouteNode{{File: file, Kind: "type", Name: "OrderController"}},
		Sites: []RouteSite{{File: file, Line: 1, Text: `@GetMapping("/orders")`, Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/orders"}}},
	}
}

// the end-to-end contract of the pass: a model fact without the prefix lands on
// the prefixed node, vouched by a second evidence row on the declaring file.
func TestResolver_JoinsRoutePrefixWithSecondEvidenceRow(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api",
		Sites: []PrefixSite{{File: "svc/src/main/resources/application.yml", Line: 3, Text: "context-path: /api"}}})
	cfg.RouteModel = orderModel("svc/src/main/java/OrderController.java")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/src/main/java/OrderController.java", []Fact{
		{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"},
	}})
	got := activeEdgesOf(t, s, "EXPOSES_ENDPOINT")
	var keys []string
	for _, e := range got {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	wantOnly(t, "endpoints", keys, "contract:endpoint:demo:get:/api/orders")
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
		if cfgRows != wantCfg || own != 1 {
			t.Errorf("%s: config rows %d (want %d), own rows %d", e.ToNodeKey, cfgRows, wantCfg, own)
		}
	}
}

// The file's own row asserts the path the file shows, not the joined one.
func TestResolver_OwnEvidenceAssertsTheInFilePath(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Framework: "spring", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}})
	cfg.RouteModel = orderModel("svc/OrderController.java")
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
	cfg.RouteModel = orderModel("svc/OrderController.java")
	cfg.RouteModel = orderModel("svc/OrderController.java")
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

// The model's claim is checked against the sites of the file: the endpoint a site backs is
// composed with the prefix and verified by its in-file part, a path no site shows is dropped.
func TestResolve_PrefixedModelEndpointIsVerifiedByItsInFilePart(t *testing.T) {
	e := newBlobEnv(t)
	cfg := prefixTable(RoutePrefix{Framework: "express", Layer: RouteLayerMount, Files: []string{"src/routes.ts"}, Prefix: "/api",
		Sites: []PrefixSite{{File: "src/app.ts", Line: 5, Text: "app.use('/api', routes)"}}})
	cfg.RouteModel = &RouteModel{
		Nodes: []RouteNode{{File: "src/routes.ts", Kind: "var", Name: "router"}},
		Sites: []RouteSite{{File: "src/routes.ts", Line: 1, Text: "router.get('/orders/:id', order)", Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/orders/:id"}}},
	}
	e.g.SetConfigHosts("testapp", cfg)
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
	if result.UnsupportedEndpoints != 0 {
		t.Errorf("unsupported endpoints = %d, want 0 (/ghost has no site and is dropped)", result.UnsupportedEndpoints)
	}
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp", NodeType: "endpoint"})
	var names []string
	for _, n := range nodes {
		names = append(names, n.NodeKey)
	}
	wantOnly(t, "endpoint nodes", sortedStrings(names), "contract:endpoint:testapp:get:/api/orders/:id")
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
	cfg.RouteModel = orderModel("svc/OrderController.ts")
	cases := []struct{ method, want string }{
		{"GET", "contract:endpoint:demo:get:/api/orders"},
		{"", "contract:endpoint:demo:get:/api/orders"},
		{"ANY", "contract:endpoint:demo:get:/api/orders"}, // the site states the verb
		{"GRPC", "contract:endpoint:demo:grpc:/orders.orderservice/list"},
		// an operation of one endpoint (lexicon routes.operation_methods) is no route: the claim is dropped
		{"QUERY", ""},
		{"MUTATION", ""},
		{"SUBSCRIPTION", ""},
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
		// the site no claim covers is added with the prefix; the non-HTTP claim keeps its own spelling
		want := []string{c.want}
		switch c.method {
		case "GRPC", "WS":
			want = append(want, "contract:endpoint:demo:get:/api/orders")
		case "QUERY", "MUTATION", "SUBSCRIPTION":
			want = []string{"contract:endpoint:demo:get:/api/orders"}
		}
		wantOnly(t, "method "+c.method, sortedStrings(keys), sortedStrings(want)...)
	}
}
