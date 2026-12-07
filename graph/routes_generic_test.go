package graph

import (
	"strings"
	"testing"
)

func endpointKeysOf(t *testing.T, cfg *ConfigHosts, facts ...srcFacts) []string {
	t.Helper()
	_, s, _ := resolveFiles(t, cfg, facts...)
	var keys []string
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	return keys
}

// A "method" that names an operation of one endpoint (a query, a mutation) is no route, in a schema
// document as well as in code: the endpoint is the route.
func TestRoutes_OperationClaimsAreNoRoutes(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: orderModel("svc/OrderController.java")}
	keys := endpointKeysOf(t, cfg,
		srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}},
		srcFacts{"svc/schema.graphql", []Fact{
			{Kind: "endpoint", Method: "Query", Target: "trackingByOrder", FromType: "provider"},
			{Kind: "endpoint", Method: "Mutation", Target: "recordCheckpoint", FromType: "provider"},
		}},
	)
	wantOnly(t, "endpoints", keys, "contract:endpoint:demo:get:/orders")
}

// A spec document states the path without the prefixes the code adds: the served route is the endpoint.
func TestRoutes_DocumentedRouteIsTheServedOne(t *testing.T) {
	cfg := prefixTable(RoutePrefix{Layer: RouteLayerContext, Dir: "svc", Prefix: "/insurance", Sites: []PrefixSite{psite}})
	cfg.RouteModel = orderModel("svc/OrderController.java")
	keys := endpointKeysOf(t, cfg,
		srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}},
		srcFacts{"svc/openapi.yaml", []Fact{
			{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "provider"},
			{Kind: "endpoint", Method: "POST", Target: "/other", FromType: "provider"},
		}},
	)
	got := strings.Join(keys, " ")
	if strings.Contains(got, "demo:get:/orders") {
		t.Errorf("the spec's bare path stands beside the served one: %v", keys)
	}
	if !strings.Contains(got, "contract:endpoint:demo:get:/insurance/orders") {
		t.Errorf("the served route is missing: %v", keys)
	}
}

// The names a channel goes by: one spelling of a hole, the last segment of a naming-service path.
func TestCanonChannelName_HolesAndNamingPaths(t *testing.T) {
	for in, want := range map[string]string{
		"ledger.<region>.posted":     "ledger.{region}.posted",
		"ledger.%s.posted":           "ledger.{}.posted",
		"java:/jms/queue/ErpSync":    "ErpSync",
		"java:comp/env/jms/Orders":   "Orders",
		"orders.created.v1":          "orders.created.v1",
		"https://example.com/a/b":    "https://example.com/a/b",
		"projects/p/topics/fraud-in": "fraud-in",
	} {
		if got := canonChannelName(in); got != want {
			t.Errorf("canonChannelName(%q) = %q, want %q", in, got, want)
		}
	}
}
