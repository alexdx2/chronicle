package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/store"
)

// Spec W6: a call that matches no endpoint of the repository is still a call.
// The shapes below are minimal ones of the failures measured on the Larkspur
// library (declarative clients, path-only calls) and spring-petclinic
// (browser code of the gateway calling `/api/customer/owners`).

// w6Resolve resolves the given files' facts in a repository of the given Maven
// modules, with the config table cfg (may be nil).
func w6Resolve(t *testing.T, modules []string, cfg *ConfigHosts, files ...srcFacts) (*Graph, *store.Store, *ResolveExtractionsResult) {
	t.Helper()
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	var rep deps.Report
	for _, m := range modules {
		rep.Publishes = append(rep.Publishes, deps.Package{Name: "org.acme:" + m, Ecosystem: "maven", File: m + "/pom.xml", Line: 3, Text: "artifactId", App: true})
	}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		g.SetConfigHosts("demo", cfg)
	}
	for _, f := range files {
		b, _ := json.Marshal(f.facts)
		if _, err := g.SaveFileExtraction(rev, "demo", f.path, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	res, err := g.ResolveExtractions("demo", rev)
	if err != nil {
		t.Fatal(err)
	}
	return g, s, res
}

func w6Edges(t *testing.T, s *store.Store, typ, fromContains string) []store.EdgeRow {
	t.Helper()
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: typ})
	var out []store.EdgeRow
	for _, e := range edges {
		if e.Active && strings.Contains(e.FromNodeKey, fromContains) {
			out = append(out, e)
		}
	}
	return out
}

func w6Unmatched(t *testing.T, e store.EdgeRow) []unmatchedCall {
	t.Helper()
	var meta struct {
		Calls []unmatchedCall `json:"unmatched_calls"`
	}
	_ = json.Unmarshal([]byte(e.Metadata), &meta)
	return meta.Calls
}

// A declarative client method has a path and no host (the client is bound in
// a registration elsewhere); no endpoint of the repository serves it. It is an
// outbound call: an active edge to the boundary endpoint, the call's method and
// path in the edge's metadata, evidence at the annotation line, verified.
func TestUnmatchedCall_DeclarativeClientPathIsAnOutboundEdge(t *testing.T) {
	writeTree(t, map[string]string{
		"est/src/main/java/TariffApi.java": "package x;\n\n@HttpExchange(\"/tariff/api/rates\")\ninterface TariffApi {\n  @GetExchange(\"/{zone}\")\n  Rate rate(String zone);\n}\n",
	})
	// the scan reads the annotation (scan/decl_clients.go); the resolver turns it into the call
	cfg := &ConfigHosts{DeclaredCalls: []DeclaredCall{{
		File: "est/src/main/java/TariffApi.java", Line: 5, Class: "TariffApi", Style: "http_exchange", Method: "GET",
		Path: "/tariff/api/rates/{zone}", Text: `@GetExchange("/{zone}")`,
	}}}
	g, s, res := w6Resolve(t, []string{"est"}, cfg, srcFacts{"est/src/main/java/TariffApi.java", []Fact{{Kind: "import", To: "x"}}})
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", res.Unresolved)
	}
	edges := w6Edges(t, s, "CALLS_ENDPOINT", "tariff-api")
	if len(edges) != 1 {
		t.Fatalf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
	e := edges[0]
	if e.ToNodeKey != "contract:endpoint:demo:get:/tariff/api/rates/:zone" {
		t.Errorf("target = %s", e.ToNodeKey)
	}
	if got := w6Unmatched(t, e); len(got) != 1 || got[0].Method != "GET" || got[0].Path != "/tariff/api/rates/{zone}" {
		t.Errorf("unmatched_calls = %+v (metadata %s)", got, e.Metadata)
	}
	// the target is somebody else's route, not a claim that this repository serves it
	n, _ := s.GetNodeByKey(e.ToNodeKey)
	if n == nil || n.Status != "external" {
		t.Errorf("boundary endpoint = %+v, want status external", n)
	}
	if exp := activeEdgesOf(t, s, "EXPOSES_ENDPOINT"); len(exp) != 0 {
		t.Errorf("an endpoint is exposed: %v", exp)
	}
	// evidence at the call line, text present in the caller file
	if _, err := g.VerifyFileEvidence("est/src/main/java/TariffApi.java", 1, "demo"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.ListEvidenceByEdge(e.EdgeID)
	found := false
	for _, r := range rows {
		if r.FilePath != "est/src/main/java/TariffApi.java" {
			continue
		}
		found = true
		if r.LineStart != 5 || r.EvidenceStatus != "valid" || r.VerificationStatus == "rejected" {
			t.Errorf("evidence line %d status %s/%s: %s", r.LineStart, r.EvidenceStatus, r.VerificationStatus, r.Assertion)
		}
	}
	if !found {
		t.Errorf("no evidence row of the caller file: %+v", rows)
	}
}

// The same call, whichever order the files are read in: a controller of the
// repository that serves the path is the target (never an outbound edge).
func TestUnmatchedCall_ControllerReadAfterTheCallerStillWins(t *testing.T) {
	for _, order := range [][2]string{{"est/a/Client.java", "est/z/Controller.java"}, {"est/z/Client.java", "est/a/Controller.java"}} {
		client, ctrl := order[0], order[1]
		_, s, res := w6Resolve(t, []string{"est"}, nil,
			srcFacts{client, []Fact{{Kind: "http_call", Method: "GET", Target: "/estimates/{id}", Line: 4}}},
			srcFacts{ctrl, []Fact{{Kind: "endpoint", Method: "GET", Target: "/estimates/:zone", FromType: "controller"}}},
		)
		if len(res.Unresolved) != 0 {
			t.Errorf("%v: unresolved %+v", order, res.Unresolved)
		}
		edges := w6Edges(t, s, "CALLS_ENDPOINT", "client")
		if len(edges) != 1 || edges[0].ToNodeKey != "contract:endpoint:demo:get:/estimates/:zone" {
			t.Fatalf("%v: CALLS_ENDPOINT = %v", order, activeEdgesOf(t, s, "CALLS_ENDPOINT"))
		}
		if got := w6Unmatched(t, edges[0]); len(got) != 0 {
			t.Errorf("%v: an own route is not an unmatched call: %+v", order, got)
		}
		if n, _ := s.GetNodeByKey(edges[0].ToNodeKey); n == nil || n.Status != "active" {
			t.Errorf("%v: own endpoint = %+v", order, n)
		}
	}
}

// A calls_endpoint with no endpoint behind it is an outbound call too, with the
// method and path in metadata; the node stays external.
func TestUnmatchedCall_CallsEndpointToNobodysRouteIsOutbound(t *testing.T) {
	_, s, res := w6Resolve(t, []string{"est"}, nil,
		srcFacts{"est/src/main/java/Client.java", []Fact{{Kind: "calls_endpoint", Method: "POST", Target: "/tariff/api/rates", Line: 15}}})
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", res.Unresolved)
	}
	edges := w6Edges(t, s, "CALLS_ENDPOINT", "client")
	if len(edges) != 1 {
		t.Fatalf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
	if got := w6Unmatched(t, edges[0]); len(got) != 1 || got[0].Method != "POST" || got[0].Path != "/tariff/api/rates" {
		t.Errorf("unmatched_calls = %+v", got)
	}
	if n, _ := s.GetNodeByKey(edges[0].ToNodeKey); n == nil || n.Status != "external" {
		t.Errorf("boundary endpoint = %+v", n)
	}
}

// A route that carries an instance value (an id) names no endpoint: nothing is
// minted, the call stays reported as unresolved as before.
func TestUnmatchedCall_PathWithAnInstanceValueMintsNoEndpoint(t *testing.T) {
	_, s, res := w6Resolve(t, []string{"est"}, nil,
		srcFacts{"est/src/main/java/Client.java", []Fact{{Kind: "http_call", Method: "GET", Target: "/owners/4711/pets", Line: 8}}})
	if got := activeEdgesOf(t, s, "CALLS_ENDPOINT"); len(got) != 0 {
		t.Errorf("an endpoint named after an id: %v", got)
	}
	if len(res.Unresolved) != 1 {
		t.Errorf("unresolved = %+v, want the call", res.Unresolved)
	}
	for _, p := range []string{"/api/v2/owners", "/oauth2/token", "/owners/:id", "/owners/{id}"} {
		if pathHasInstanceValue(p) {
			t.Errorf("%s read as an instance value", p)
		}
	}
	for _, p := range []string{"/owners/42", "/users/abc-123", "/x/550e8400-e29b-41d4-a716-446655440000"} {
		if !pathHasInstanceValue(p) {
			t.Errorf("%s not read as an instance value", p)
		}
	}
}

func w6Gateway(routes ...GatewayRoute) *ConfigHosts {
	return &ConfigHosts{
		Routes: routes,
		AppNames: []AppName{
			{Name: "api-gateway", File: "shop-gateway/src/main/resources/application.yml", Manifest: "shop-gateway/pom.xml"},
		},
	}
}

// Browser code the gateway serves calls its own origin with a relative path
// that falls under a wildcard route of the gateway: the route is the target.
// (Spring Cloud Gateway predicate.) No twin endpoint `GET /api/customer/owners`.
func TestUnmatchedCall_BrowserCallUnderAGatewayWildcardLinksToTheRoute(t *testing.T) {
	cfg := w6Gateway(GatewayRoute{File: "shop-gateway/src/main/resources/application.yml", ID: "customers", URI: "lb://customers-service", URILine: 24,
		Paths: []GatewayPath{{Pattern: "/api/customer/**", Line: 26}}})
	for _, kind := range []string{"http_call", "calls_endpoint"} {
		t.Run(kind, func(t *testing.T) {
			_, s, res := w6Resolve(t, []string{"shop-gateway", "shop-customers"}, cfg,
				srcFacts{"shop-gateway/src/main/java/App.java", []Fact{{Kind: "import", To: "x"}}},
				srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: kind, Target: "/api/customer/owners", Method: "GET", Line: 12}}},
			)
			edges := w6Edges(t, s, "CALLS_ENDPOINT", "owners-page")
			if len(edges) != 1 || edges[0].ToNodeKey != "contract:endpoint:demo:any:/api/customer/**" {
				t.Fatalf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
			}
			if got := w6Unmatched(t, edges[0]); len(got) != 0 {
				t.Errorf("a call to an own route is not unmatched: %+v", got)
			}
			if n, _ := s.GetNodeByKey("contract:endpoint:demo:get:/api/customer/owners"); n != nil {
				t.Errorf("twin endpoint minted: %+v", n)
			}
			if len(res.Unresolved) != 0 {
				t.Errorf("unresolved: %+v", res.Unresolved)
			}
		})
	}
}

// nginx, Envoy and Traefik declare a prefix, not a pattern: what is below the
// prefix, at a segment boundary, is the route's. A path that only starts with
// the same letters is not.
func TestUnmatchedCall_BrowserCallUnderAPrefixRoute(t *testing.T) {
	cfg := w6Gateway(GatewayRoute{File: "shop-gateway/nginx/nginx.conf", ID: "nginx location /api/orders/", URI: "http://orders:8080", URIText: "orders:8080", URILine: 3,
		Paths: []GatewayPath{{Pattern: "/api/orders/", Line: 2}}})
	_, s, _ := w6Resolve(t, []string{"shop-gateway"}, cfg,
		srcFacts{"shop-gateway/src/main/java/App.java", []Fact{{Kind: "import", To: "x"}}},
		srcFacts{gwScripts + "pages/Orders.js", []Fact{{Kind: "calls_endpoint", Target: "/api/orders/list", Method: "GET", Line: 4}}},
		srcFacts{gwScripts + "pages/Other.js", []Fact{{Kind: "calls_endpoint", Target: "/api/orders-archive/list", Method: "GET", Line: 4}}},
	)
	if edges := w6Edges(t, s, "CALLS_ENDPOINT", "pages/orders"); len(edges) != 1 || edges[0].ToNodeKey != "contract:endpoint:demo:any:/api/orders" {
		t.Errorf("under the prefix: %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
	other := w6Edges(t, s, "CALLS_ENDPOINT", "pages/other")
	if len(other) != 1 || strings.Contains(other[0].ToNodeKey, "any:") {
		t.Errorf("beside the prefix: %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
}

// A server file's call is no call to the gateway just because a wildcard
// exists: only the page the gateway serves resolves against its origin.
func TestUnmatchedCall_ServerCodeIsNotLinkedToAGatewayRoute(t *testing.T) {
	cfg := w6Gateway(GatewayRoute{File: "shop-gateway/src/main/resources/application.yml", ID: "customers", URI: "lb://customers-service", URILine: 24,
		Paths: []GatewayPath{{Pattern: "/api/customer/**", Line: 26}}})
	_, s, _ := w6Resolve(t, []string{"shop-gateway"}, cfg,
		srcFacts{"shop-gateway/src/main/java/App.java", []Fact{{Kind: "import", To: "x"}}},
		srcFacts{"shop-gateway/src/main/java/CustomersClient.java", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 9}}},
	)
	edges := w6Edges(t, s, "CALLS_ENDPOINT", "customers-client")
	if len(edges) != 1 || strings.Contains(edges[0].ToNodeKey, "any:") {
		t.Errorf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
}

// An endpoint the precision pass drops (a page script is no server) is never a
// call's target: the call is outbound, and the dropped route is not exposed.
func TestUnmatchedCall_DroppedEndpointIsNotATarget(t *testing.T) {
	writeTree(t, map[string]string{
		gwScripts + "pages/OwnerForm.js": "export function save(o) {\n  return fetch('/api/customer/owners', { method: 'POST', body: o })\n}\n",
	})
	_, s, _ := w6Resolve(t, []string{"shop-gateway"}, nil,
		srcFacts{gwScripts + "pages/OwnerForm.js", []Fact{
			{Kind: "endpoint", Method: "POST", Target: "/api/customer/owners", FromType: "controller", Line: 2},
			{Kind: "calls_endpoint", Method: "POST", Target: "/api/customer/owners", Line: 2},
		}},
	)
	if exp := activeEdgesOf(t, s, "EXPOSES_ENDPOINT"); len(exp) != 0 {
		t.Fatalf("the page script serves a route: %v", exp)
	}
	edges := w6Edges(t, s, "CALLS_ENDPOINT", "owner-form")
	if len(edges) != 1 {
		t.Fatalf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
	if n, _ := s.GetNodeByKey(edges[0].ToNodeKey); n == nil || n.Status != "external" {
		t.Errorf("target = %+v, want the external boundary endpoint", n)
	}
	if got := w6Unmatched(t, edges[0]); len(got) != 1 {
		t.Errorf("unmatched_calls = %+v", got)
	}
}

// A leftover endpoint of a client file (written by an earlier read, still in
// the graph) is not a target either.
func TestUnmatchedCall_LeftoverEndpointOfAClientFileIsNotATarget(t *testing.T) {
	writeTree(t, map[string]string{
		"est/src/test/java/FakeController.java": "class FakeController {}\n",
	})
	_, s, _ := w6Resolve(t, []string{"est"}, nil,
		srcFacts{"est/src/test/java/FakeController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/tariff/x", FromType: "controller", Line: 1}}},
		srcFacts{"est/src/main/java/Client.java", []Fact{{Kind: "http_call", Method: "GET", Target: "/tariff/x", Line: 6}}},
	)
	edges := w6Edges(t, s, "CALLS_ENDPOINT", "client")
	if len(edges) != 1 {
		t.Fatalf("CALLS_ENDPOINT = %v", activeEdgesOf(t, s, "CALLS_ENDPOINT"))
	}
	if got := w6Unmatched(t, edges[0]); len(got) != 1 {
		t.Errorf("a test file's route was taken as the target: %+v", got)
	}
}

// The page's call to its own origin stays an edge to the web entry point; the
// wildcard route is added, nothing is minted as outbound.
func TestUnmatchedCall_BrowserCallKeepsTheEntryPointEdge(t *testing.T) {
	cfg := w6Gateway(GatewayRoute{File: "shop-gateway/src/main/resources/application.yml", ID: "customers", URI: "lb://customers-service", URILine: 24,
		Paths: []GatewayPath{{Pattern: "/api/customer/**", Line: 26}}})
	_, s, _ := w6Resolve(t, []string{"shop-gateway"}, cfg,
		srcFacts{"shop-gateway/src/main/java/App.java", []Fact{{Kind: "import", To: "x"}}},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}}},
		srcFacts{gwScripts + "pages/Health.js", []Fact{{Kind: "http_call", Target: "/actuator/health", Method: "GET", Line: 3}}},
	)
	if !hasEdge(callEdges(t, s), "owners-page", "service:service:demo:shop-gateway") {
		t.Errorf("no CALLS_SERVICE to the web entry point: %v", callEdges(t, s))
	}
	if !hasEdge(callEdges(t, s), "health", "service:service:demo:shop-gateway") {
		t.Errorf("no CALLS_SERVICE to the web entry point for the unrouted path: %v", callEdges(t, s))
	}
	for _, e := range activeEdgesOf(t, s, "CALLS_ENDPOINT") {
		if strings.Contains(e, "health") {
			t.Errorf("a call to the page's own origin was made outbound: %s", e)
		}
	}
}

// A declarative client whose address is a property the repository's config
// files do not hold still names the service by its key (the annotation says
// it); it does not vanish.
func TestUnmatchedCall_DeclarativeClientWithAnUnsetPropertyNamesTheServiceByItsKey(t *testing.T) {
	cfg := &ConfigHosts{DeclaredCalls: []DeclaredCall{{
		File: "est/src/main/java/ClaimsApi.java", Line: 7, Class: "ClaimsApi", Style: "feign", Method: "GET",
		Base: "${claims.url}", Path: "/claims/{id}", Text: `@GetMapping("/claims/{id}")`,
	}}}
	_, s, res := w6Resolve(t, []string{"est"}, cfg, srcFacts{"est/src/main/java/ClaimsApi.java", []Fact{{Kind: "import", To: "x"}}})
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", res.Unresolved)
	}
	if got := externalNames(t, s); len(got) != 1 || got[0] != "service:external_system:demo:claims" {
		t.Errorf("external systems = %v", got)
	}
	if got := w6Edges(t, s, "CALLS_SERVICE", "claims-api"); len(got) != 1 {
		t.Errorf("CALLS_SERVICE = %v", callEdges(t, s))
	}
}
