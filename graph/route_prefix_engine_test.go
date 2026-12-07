package graph

import (
	"strings"
	"testing"
)

// The unit-prefix cases of the route engine (what the per-framework prefix pass used to be tested
// with), asserted through the engine: a site of `file` with the local path `in` composed under
// the prefixes of the table.

var psite = PrefixSite{File: "svc/application.yml", Line: 3, Text: "context-path: /api"}

func composeUnder(file, in string, mod func(*ConfigHosts), ps ...RoutePrefix) []string {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{{File: file, Kind: "func", Name: "h"}},
		Sites: []RouteSite{rsite(file, 0, in, "GET")},
	}}
	for _, p := range ps {
		c.AddRoutePrefix(p)
	}
	if mod != nil {
		mod(c)
	}
	var out []string
	for _, r := range c.ComposedRoutes(nil) {
		out = append(out, r.Path)
	}
	return out
}

func TestRoutePrefixEngine_Cases(t *testing.T) {
	ctx := func(dir, prefix string) RoutePrefix {
		return RoutePrefix{Layer: RouteLayerContext, Dir: dir, Prefix: prefix, Sites: []PrefixSite{psite}}
	}
	cases := []struct {
		name string
		file string
		in   string
		ps   []RoutePrefix
		want string
	}{
		{"joins a directory prefix", "svc/A.java", "/orders", []RoutePrefix{ctx("svc", "/api")}, "/api/orders"},
		{"another directory is untouched", "other/A.java", "/orders", []RoutePrefix{ctx("svc", "/api")}, "/orders"},
		{"root directory", "A.java", "/", []RoutePrefix{ctx(".", "/api")}, "/api"},
		{"layers join outermost first", "A.java", "/x", []RoutePrefix{
			{Layer: RouteLayerApp, Dir: ".", Prefix: "/rest", Sites: []PrefixSite{psite}}, ctx(".", "/ctx")}, "/ctx/rest/x"},
		{"exact file beats directory", "a.js", "/x", []RoutePrefix{
			{Layer: RouteLayerMount, Dir: ".", Prefix: "/dir", Sites: []PrefixSite{psite}},
			{Layer: RouteLayerMount, Files: []string{"a.js"}, Prefix: "/file", Sites: []PrefixSite{psite}}}, "/file/x"},
		{"deeper directory beats shallower", "svc/a.java", "/x", []RoutePrefix{ctx(".", "/root"), ctx("svc", "/svc")}, "/svc/x"},
		{"two different prefixes of one rank: no guess", "svc/a.java", "/x", []RoutePrefix{
			{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/one", Sites: []PrefixSite{psite}},
			{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/two", Sites: []PrefixSite{psite}}}, "/x"},
		{"exclude skips the prefix", "a.ts", "/health", []RoutePrefix{
			{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Exclude: []string{"/health", "/docs/*"}, Sites: []PrefixSite{psite}}}, "/health"},
		{"exclude wildcard", "a.ts", "/docs/x", []RoutePrefix{
			{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Exclude: []string{"/docs/*"}, Sites: []PrefixSite{psite}}}, "/docs/x"},
		{"a path outside the exclude is prefixed", "a.ts", "/orders", []RoutePrefix{
			{Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Exclude: []string{"/health"}, Sites: []PrefixSite{psite}}}, "/api/orders"},
		{"extension filter", "a.ts", "/x", []RoutePrefix{
			{Layer: RouteLayerContext, Dir: ".", Exts: []string{".java"}, Prefix: "/api", Sites: []PrefixSite{psite}}}, "/x"},
	}
	for _, c := range cases {
		got := composeUnder(c.file, c.in, nil, c.ps...)
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %s -> %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// claimKeys resolves one endpoint claim `claim` of a controller file whose only site is GET /orders,
// under the prefixes ps, and returns the endpoint keys of the graph.
func claimKeys(t *testing.T, claim string, ps ...RoutePrefix) []string {
	t.Helper()
	cfg := prefixTable(ps...)
	cfg.RouteModel = orderModel("svc/OrderController.java")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{
		{Kind: "endpoint", Method: "GET", Target: claim, FromType: "controller"},
	}})
	var keys []string
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	return keys
}

// A claim that already carries part (or all) of the prefix chain is idempotent: the endpoint is the
// composed one, nothing is doubled; the same claim without a site is dropped, never prefixed anew.
func TestRoutePrefixEngine_ClaimsAlreadyPrefixedAreNotDoubled(t *testing.T) {
	ps := []RoutePrefix{
		{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{psite}},
		{Layer: RouteLayerVersion, Files: []string{"svc/OrderController.java"}, Prefix: "/v1", Sites: []PrefixSite{psite}},
	}
	for _, claim := range []string{"/orders", "/v1/orders", "/api/v1/orders", "/api/orders"} {
		got := claimKeys(t, claim, ps...)
		if len(got) != 1 || got[0] != "contract:endpoint:demo:get:/api/v1/orders" {
			t.Errorf("claim %s -> %v, want the one composed endpoint", claim, got)
		}
	}
	for _, claim := range []string{"/orders/v1", "/api/v1/api/orders"} {
		for _, k := range claimKeys(t, claim, ps...) {
			if k != "contract:endpoint:demo:get:/api/v1/orders" {
				t.Errorf("claim %s produced %s: a claim no site backs must not invent a path", claim, k)
			}
		}
	}
}

// One prefix alone: a claim of the bare path, of the prefixed path and of the prefix itself.
func TestRoutePrefixEngine_ClaimIdempotentUnderOnePrefix(t *testing.T) {
	ps := []RoutePrefix{{Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{psite}}}
	for _, claim := range []string{"/orders", "/api/orders"} {
		if got := claimKeys(t, claim, ps...); len(got) != 1 || got[0] != "contract:endpoint:demo:get:/api/orders" {
			t.Errorf("claim %s -> %v", claim, got)
		}
	}
}

// Two different prefixes of one rank for one directory: nothing is guessed, the site's own path stands.
func TestRoutePrefixEngine_AmbiguousPrefixClaimKeepsTheBarePath(t *testing.T) {
	ps := []RoutePrefix{
		{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/one", Sites: []PrefixSite{psite}},
		{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/two", Sites: []PrefixSite{psite}},
	}
	if got := claimKeys(t, "/orders", ps...); len(got) != 1 || got[0] != "contract:endpoint:demo:get:/orders" {
		t.Errorf("ambiguous prefixes: %v", got)
	}
}

// A placeholder of a route path is the property's value when the module states it once; a default
// written in the placeholder stands when nothing states it; an unresolvable one makes the site serve nothing rather than a path with a placeholder in it.
func TestRoutePrefixEngine_PlaceholdersAndDefaults(t *testing.T) {
	compose := func(in string, props ...RouteProp) []string {
		c := &ConfigHosts{RouteProps: props, RouteModel: &RouteModel{
			Nodes: []RouteNode{{File: "A.java", Kind: "type", Name: "A"}},
			Sites: []RouteSite{rsite("A.java", 0, in, "GET")},
		}}
		c.RouteModel.Sites[0].Local.File = "A.java"
		var out []string
		for _, r := range c.ComposedRoutes(nil) {
			out = append(out, r.Path)
		}
		return out
	}
	prop := RouteProp{File: "A.java", Key: "api.base", Value: "/v2", Site: psite}
	if got := compose("/${api.base}/orders", prop); len(got) != 1 || got[0] != "/v2/orders" {
		t.Errorf("placeholder: %q", got)
	}
	if got := compose("/${unknown:fallback}/orders", prop); len(got) != 1 || got[0] != "/fallback/orders" {
		t.Errorf("default of an unstated placeholder: %q", got)
	}
	if got := compose("/${nothing}/x", prop); len(got) != 0 {
		t.Errorf("an unresolvable placeholder serves no route (nothing is guessed): %q", got)
	}
}

// A registration prefix that replaces the router's own (register_blueprint(bp, url_prefix=..)).
func TestRoutePrefixEngine_MountReplaceKeepsExactFileRank(t *testing.T) {
	c := &ConfigHosts{RouteModel: &RouteModel{
		Nodes:  []RouteNode{{Kind: "var", Name: "app"}, {Kind: "var", Name: "bp", Own: rp("/own")}},
		Mounts: []RouteMount{{From: 0, To: 1, Prefix: rp("/v2"), Replace: true}},
		Sites:  []RouteSite{rsite("v.py", 1, "/list", "GET")},
	}}
	if got := composed(c); len(got) != 1 || got[0] != "GET /v2/list" {
		t.Errorf("replace: %q", got)
	}
}
