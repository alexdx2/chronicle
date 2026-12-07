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
	cfg.RouteModel = &RouteModel{
		Nodes:  []RouteNode{{File: "res/Documents.java", Kind: "type", Name: "Documents"}, {File: "res/Claims.java", Kind: "type", Name: "Claims", Own: rp("claims")}},
		Mounts: []RouteMount{{From: 1, To: 0, Prefix: rp("{claimId}/documents"), Site: PrefixSite{File: "res/Claims.java", Line: 9, Text: `@Path("{claimId}/documents")`}}},
		Sites: []RouteSite{
			{File: "res/Documents.java", Line: 3, Text: "@GET", Node: 0, Verbs: []string{"GET"}, NeedsMount: true},
			{File: "res/Documents.java", Line: 8, Text: "@POST", Node: 0, Verbs: []string{"POST"}, NeedsMount: true},
		},
	}
	_, s, _ := resolveFiles(t, cfg, srcFacts{"res/Documents.java", []Fact{}})
	wantOnly(t, "endpoints", endpointKeys(t, s),
		"contract:endpoint:demo:get:/claims/api/claims/:claimid/documents",
		"contract:endpoint:demo:post:/claims/api/claims/:claimid/documents")
}

// A model endpoint no registration site backs is dropped; its other facts stay, the
// non-HTTP ones too.
func TestResolver_ClaimsWithNoSiteAreDropped(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{{File: "srv/router.go", Kind: "var", Name: "r"}},
		Sites: []RouteSite{
			{File: "srv/router.go", Line: 22, Text: `r.Get("/healthz", h)`, Node: 0, Verbs: []string{"GET"}, Local: rp("/healthz")},
			{File: "srv/router.go", Line: 31, Text: `r.Get("/geo", h)`, Node: 0, Verbs: []string{"GET"}, Local: rp("/geo")},
		},
	}}
	_, s, _ := resolveFiles(t, cfg,
		srcFacts{"srv/router.go", []Fact{
			{Kind: "endpoint", Method: "ANY", Target: "/api/geo", FromType: "service", Line: 24}, // a Mount call
			{Kind: "endpoint", Method: "ANY", Target: "/geo", FromType: "service", Line: 30},
			{Kind: "endpoint", Method: "GET", Target: "/healthz", FromType: "service", Line: 22},
			{Kind: "endpoint", Method: "GET", Target: "/geo", FromType: "service", Line: 31}, // a real GET /geo is not a mount
		}},
		srcFacts{"ctl/Policies.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/insurance/policy/{id}", FromType: "controller"}}},
	)
	wantOnly(t, "endpoints", endpointKeys(t, s),
		"contract:endpoint:demo:get:/geo",
		"contract:endpoint:demo:get:/healthz")
}

// A route the engine adds is a fact of its declaring line: the evidence asserts the
// text of that line, and each site that composes the path is a second row.
func TestResolver_ComposedRouteEvidence(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{{File: "crm/urls.py", Kind: "var", Name: "router", Own: rp("customers"), OwnSite: PrefixSite{File: "crm/views.py", Line: 12, Text: "@action(detail=True)"}}},
		Sites: []RouteSite{{File: "crm/urls.py", Line: 6, Text: `router.register("customers", CustomerViewSet)`, Node: 0, Verbs: []string{"GET"}, Local: rp("")}},
	}}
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
