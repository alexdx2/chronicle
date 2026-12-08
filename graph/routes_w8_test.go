package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// C3: a document of a unit whose code registers routes only confirms a served route.
func TestRoutesW8_DocumentOfAUnitWithCodeRoutesIsOnlyAConfirmation(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: orderModel("svc/OrderController.java")}
	cfg.RouteModel.UnitDirs = []string{"svc"}
	keys := endpointKeysOf(t, cfg,
		srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}},
		srcFacts{"svc/openapi.yaml", []Fact{
			{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "provider"},
			{Kind: "endpoint", Method: "POST", Target: "/planned", FromType: "provider"},
		}},
	)
	wantOnly(t, "endpoints", uniq(keys), "contract:endpoint:demo:get:/orders")
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func TestRoutesW8_DocumentOfAUnitWithoutCodeRoutesStands(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: orderModel("svc/OrderController.java")}
	cfg.RouteModel.UnitDirs = []string{"svc", "docs"}
	keys := endpointKeysOf(t, cfg,
		srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}},
		srcFacts{"docs/openapi.yaml", []Fact{{Kind: "endpoint", Method: "POST", Target: "/planned", FromType: "provider"}}},
	)
	wantOnly(t, "endpoints", keys, "contract:endpoint:demo:get:/orders", "contract:endpoint:demo:post:/planned")
}

func TestRoutesW8_WildcardServedRouteConfirmsSubPaths(t *testing.T) {
	if !segsMatch([]string{"files", "a", "b"}, []string{"files", "*"}) || segsMatch([]string{"other", "a"}, []string{"files", "*"}) {
		t.Error("a wildcard route confirms the paths under it and no others")
	}
	if !segsMatch([]string{"a", ":"}, []string{"a", ":"}) || segsMatch([]string{"a"}, []string{"a", "b"}) {
		t.Error("an exact route confirms itself")
	}
}

// C1: a claim longer than the composed path by literal segments the code shows keeps its path.
func TestRoutesW8_ExtraSegmentsOfAClaim(t *testing.T) {
	extra, ok := extraSegments("/api/v1/orders/{id}", "/orders/:id")
	if !ok || strings.Join(extra, "/") != "api/v1" {
		t.Errorf("extra = %v %v", extra, ok)
	}
	if _, ok := extraSegments("/{tenant}/orders", "/orders"); ok {
		t.Error("a parameter is no literal segment")
	}
	if _, ok := extraSegments("/orders", "/orders"); ok {
		t.Error("an equal path has nothing extra")
	}
	if _, ok := extraSegments("/orders", "/x/orders"); ok {
		t.Error("a longer composed path is not shortened by the claim")
	}
	f := lexis.Scan("a.ts", []byte("// /nope/\nconst base = '/api/v1'\n"), nil)
	if line, _ := segLine(f, "api"); line != 2 {
		t.Errorf("segLine api = %d", line)
	}
	if line, _ := segLine(f, "nope"); line != 0 {
		t.Errorf("a comment shows no segment, got line %d", line)
	}
}

// C2: "" and "/" are the same local; a claim /x matches a site whose scope prefix ends with x.
func TestRoutesW8_EmptyLocalsAreOneLocal(t *testing.T) {
	cand := routeCand{paths: []string{"/api/x"}, in: []string{"/x"}}
	for _, local := range []*RoutePath{{Text: ""}, {Text: "/"}} {
		if !tailCompatible("/x", cand, 0, local, nil) {
			t.Errorf("claim /x vs local %q", local.Text)
		}
	}
}

// W9 R4: a site the engine composed and reached is a fact also in a file the scan has no coverage row for.
func TestRoutesW9_SiteInAFileOutsideTheScopeIsAdded(t *testing.T) {
	m := &RouteModel{
		Nodes:  []RouteNode{{File: "main.go", Kind: "var", Name: "app"}, {File: "deep/handlers/a.go", Kind: "var", Name: "h"}},
		Mounts: []RouteMount{{From: 0, To: 1, Prefix: &RoutePath{Text: "/pre"}}},
		Sites:  []RouteSite{{File: "deep/handlers/a.go", Line: 3, Text: `h.Get("/a", fn)`, Node: 1, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/a"}}},
	}
	keys := endpointKeysOf(t, &ConfigHosts{RouteModel: m}, srcFacts{"main.go", []Fact{}})
	wantOnly(t, "endpoints", keys, "contract:endpoint:demo:get:/pre/a")
}
