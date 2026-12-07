package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func endpointKeys(t *testing.T, s *store.Store) []string {
	t.Helper()
	var keys []string
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	return sortedStrings(keys)
}

// A route composed from declarations lands on the file that declares it, gets
// the file's own context path and application path, and keeps a segment that
// merely equals a prefix segment (/claims under the context root /claims).
func TestResolver_ComposedRouteEndpoint(t *testing.T) {
	cfg := prefixTable(
		RoutePrefix{Framework: "jaxrs-war", Layer: RouteLayerContext, Files: []string{"res/Documents.java"}, Prefix: "/claims", Sites: []PrefixSite{{File: "res/jboss-web.xml", Line: 2, Text: "<context-root>/claims</context-root>"}}},
		RoutePrefix{Framework: "jaxrs", Layer: RouteLayerApp, Files: []string{"res/Documents.java"}, Prefix: "/api", Sites: []PrefixSite{{File: "res/App.java", Line: 4, Text: `@ApplicationPath("/api")`}}},
	)
	cfg.AddRouteEndpoint(RouteEndpoint{File: "res/Documents.java", Line: 3, Method: "GET", Path: "/claims/{claimId}/documents", Text: "@GET",
		Sites: []PrefixSite{{File: "res/Claims.java", Line: 9, Text: `@Path("{claimId}/documents")`}}})
	cfg.AddRouteEndpoint(RouteEndpoint{File: "res/Documents.java", Line: 8, Method: "POST", Path: "/claims/{claimId}/documents", Text: "@POST"})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"res/Documents.java", []Fact{}})
	wantOnly(t, "endpoints", endpointKeys(t, s),
		"contract:endpoint:demo:get:/claims/api/claims/:claimid/documents",
		"contract:endpoint:demo:post:/claims/api/claims/:claimid/documents")
}

// The model's fact for a router mount, a locator or an interface-implementing
// controller is dropped; its other facts stay, and so do the facts of other files.
func TestResolver_DroppedModelEndpoints(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.AddRouteDrop(RouteDrop{File: "srv/router.go", Method: "ANY", Paths: []string{"/geo", "/api/geo"}})
	cfg.AddRouteDrop(RouteDrop{File: "srv/router.go", LineFrom: 24, LineTo: 25})
	cfg.AddRouteDrop(RouteDrop{File: "ctl/Policies.java", All: true})
	_, s, _ := resolveFiles(t, cfg,
		srcFacts{"srv/router.go", []Fact{
			{Kind: "endpoint", Method: "ANY", Target: "/api/geo", FromType: "service", Line: 24},
			{Kind: "endpoint", Method: "ANY", Target: "/geo", FromType: "service", Line: 30},
			{Kind: "endpoint", Method: "GET", Target: "/healthz", FromType: "service", Line: 22},
			{Kind: "endpoint", Method: "GET", Target: "/geo", FromType: "service", Line: 31}, // a real GET /geo is not a mount
		}},
		srcFacts{"ctl/Policies.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/insurance/policy/{id}", FromType: "controller"}}},
		srcFacts{"other/A.go", []Fact{{Kind: "endpoint", Method: "ANY", Target: "/api/geo", FromType: "service"}}},
	)
	wantOnly(t, "endpoints", endpointKeys(t, s),
		"contract:endpoint:demo:any:/api/geo", // other/A.go: another file is not touched
		"contract:endpoint:demo:get:/geo",
		"contract:endpoint:demo:get:/healthz")
}

// A composed endpoint is a fact of its declaring line: the evidence asserts the
// text of that line, and each site that composes the path is a second row.
func TestResolver_ComposedRouteEvidence(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.AddRouteEndpoint(RouteEndpoint{File: "crm/urls.py", Line: 6, Method: "GET", Path: "/customers", Text: `router.register("customers", CustomerViewSet)`,
		Sites: []PrefixSite{{File: "crm/views.py", Line: 12, Text: "@action(detail=True)"}}})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"crm/urls.py", []Fact{}})
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if len(edges) != 1 {
		t.Fatalf("edges = %d", len(edges))
	}
	evs, _ := s.ListEvidenceByEdge(edges[0].EdgeID)
	var own, site bool
	for _, ev := range evs {
		switch ev.FilePath {
		case "crm/urls.py":
			own = strings.Contains(ev.Assertion, "router.register") && ev.LineStart == 6
		case "crm/views.py":
			site = ev.LineStart == 12 && strings.Contains(ev.Assertion, "@action")
		}
	}
	if !own || !site {
		t.Errorf("evidence rows: own=%v site=%v in %+v", own, site, evs)
	}
}

func TestApplyRoutePrefixExact(t *testing.T) {
	tbl := prefixTable(
		RoutePrefix{Layer: RouteLayerContext, Dir: ".", Prefix: "/claims", Sites: []PrefixSite{site}},
		RoutePrefix{Layer: RouteLayerApp, Dir: ".", Prefix: "/api", Sites: []PrefixSite{site}},
	)
	if got := tbl.ApplyRoutePrefixExact("A.java", "/claims/{id}/documents").Path; got != "/claims/api/claims/{id}/documents" {
		t.Errorf("exact = %q", got)
	}
	if got := tbl.ApplyRoutePrefix("A.java", "/claims/{id}/documents").Path; got != "/claims/api/{id}/documents" {
		t.Errorf("idempotent join = %q", got)
	}
}
