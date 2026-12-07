package graph

import (
	"strings"
	"testing"
)

func rp(t string) *RoutePath { return &RoutePath{Text: t} }

func rsite(file string, node int, local string, verbs ...string) RouteSite {
	s := RouteSite{File: file, Line: 1, Text: "x", Node: node, Verbs: verbs}
	if local != "" {
		s.Local = rp(local)
	}
	return s
}

func composed(c *ConfigHosts) []string {
	var out []string
	for _, r := range c.ComposedRoutes(nil) {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func TestRouteComposition(t *testing.T) {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{
			{File: "a.js", Kind: "var", Name: "app"},                  // 0
			{File: "u.js", Kind: "var", Name: "users", Own: rp("/u")}, // 1
			{File: "u.js", Kind: "var", Name: "twice"},                // 2
			{File: "v.js", Kind: "var", Name: "loop"},                 // 3
		},
		Mounts: []RouteMount{
			{From: 0, To: 1, Prefix: rp("/api")},
			{From: 0, To: 2, Prefix: rp("/a")}, {From: 0, To: 2, Prefix: rp("/b")},
			{From: 3, To: 3, Prefix: rp("/x")},
		},
		Sites: []RouteSite{
			rsite("u.js", 1, "/{id}", "GET"),
			rsite("u.js", 2, "/t", "GET"),
			rsite("v.js", 3, "/l", "GET"),
		},
	}}
	got := strings.Join(composed(c), "\n")
	for _, want := range []string{"GET /api/u/{id}", "GET /a/t", "GET /b/t", "GET /l"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "/x/") {
		t.Errorf("a mount cycle must not compose: %s", got)
	}
}

func TestRouteMountReplaceDropsOwnPrefix(t *testing.T) {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes:  []RouteNode{{Kind: "var", Name: "app"}, {Kind: "var", Name: "bp", Own: rp("/documents")}},
		Mounts: []RouteMount{{From: 0, To: 1, Prefix: rp("/api/documents"), Replace: true}},
		Sites:  []RouteSite{rsite("r.py", 1, "/{doc}", "GET")},
	}}
	if got := composed(c); len(got) != 1 || got[0] != "GET /api/documents/{doc}" {
		t.Errorf("replace: %q", got)
	}
}

func TestRouteNeedsMountAndClientSitesServeNothing(t *testing.T) {
	s := rsite("S.java", 0, "", "GET")
	s.NeedsMount = true
	cl := rsite("C.java", 1, "/x", "GET")
	cl.Client = true
	c := &ConfigHosts{RouteModel: &RouteModel{Nodes: []RouteNode{{Kind: "type"}, {Kind: "type"}}, Sites: []RouteSite{s, cl}}}
	if got := composed(c); len(got) != 0 {
		t.Errorf("served %q", got)
	}
	c.RouteModel.Mounts = []RouteMount{{From: -1, To: 0, Prefix: rp("/export")}}
	c.RouteModel.in = nil
	if got := composed(c); len(got) != 1 || got[0] != "GET /export" {
		t.Errorf("a mounted servlet: %q", got)
	}
}

func TestRouteUnitPrefixesAroundTheMounts(t *testing.T) {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes:  []RouteNode{{File: "c.ts", Kind: "type", Own: rp("cats")}},
		Mounts: nil,
		Sites:  []RouteSite{rsite("c.ts", 0, ":id", "GET")},
	}}
	c.AddRoutePrefix(RoutePrefix{Framework: "g", Layer: RouteLayerContext, Files: []string{"c.ts"}, Prefix: "/api", Sites: []PrefixSite{{File: "m.ts", Line: 1, Text: "x"}}, Exclude: []string{"/health"}})
	c.AddRoutePrefix(RoutePrefix{Framework: "v", Layer: RouteLayerVersion, Files: []string{"c.ts"}, Prefix: "/v1", Sites: []PrefixSite{{File: "m.ts", Line: 2, Text: "y"}}})
	if got := composed(c); len(got) != 1 || got[0] != "GET /api/v1/cats/:id" {
		t.Errorf("context, version, class, local: %q", got)
	}
}

func TestRouteSegsCompareParameterSpellings(t *testing.T) {
	if strings.Join(routeSegs("/a/{id}/b"), "/") != strings.Join(routeSegs("/a/:x/b"), "/") || !segsHaveSuffix(routeSegs("/q/<int:id>"), routeSegs("/:id")) {
		t.Error("parameter spellings differ")
	}
}

func TestRouteSubRouterNothingMountsServesNothing(t *testing.T) {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{
			{File: "a.py", Kind: "var", Name: "app"},
			{File: "u.py", Kind: "var", Name: "users", Own: rp("/users"), Sub: true},
			{File: "l.py", Kind: "var", Name: "legacy", Sub: true},
		},
		Mounts: []RouteMount{{From: 0, To: 1, Prefix: rp("/api")}},
		Sites: []RouteSite{
			rsite("a.py", 0, "/health", "GET"),
			rsite("u.py", 1, "/{id}", "GET"),
			rsite("l.py", 2, "/profile", "GET"),
		},
	}}
	got := strings.Join(composed(c), "\n")
	if !strings.Contains(got, "GET /api/users/{id}") || !strings.Contains(got, "GET /health") || strings.Contains(got, "profile") {
		t.Errorf("composed:\n%s", got)
	}
}
