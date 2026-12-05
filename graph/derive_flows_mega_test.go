package graph

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func megaFixture(t *testing.T, domain string, n int) (*Graph, int64, string) {
	t.Helper()
	g, revID := setupFlowTestGraph(t)
	ctrlKey := "code:controller:" + domain + ":ctrl"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "Ctrl")
	provKey := "code:provider:" + domain + ":svc"
	upsertTestNode(t, g, revID, provKey, "code", "provider", domain, "Svc")
	upsertTestEdge(t, g, revID, ctrlKey, provKey, "INJECTS", "code", "code")
	for i := 0; i < n; i++ {
		addEndpoint(t, g, revID, domain, ctrlKey, i)
	}
	return g, revID, ctrlKey
}

func addEndpoint(t *testing.T, g *Graph, revID int64, domain, ctrlKey string, i int) {
	t.Helper()
	epKey := fmt.Sprintf("contract:endpoint:%s:get:/items/%d", domain, i)
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, fmt.Sprintf("GET /items/%d", i))
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
}

func retireEndpoint(t *testing.T, g *Graph, domain string, i int) {
	t.Helper()
	n, err := g.store.GetNodeByKey(fmt.Sprintf("contract:endpoint:%s:get:/items/%d", domain, i))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.store.SetNodeStatus(n.NodeID, "stale"); err != nil {
		t.Fatal(err)
	}
}

func flowIsMega(t *testing.T, g *Graph, domain string, i int) bool {
	t.Helper()
	f, err := g.store.GetNodeByKey(fmt.Sprintf("flow:use_case:%s:get:/items/%d", domain, i))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(f.Metadata), &meta)
	return meta["requires_mode"] == "controller_ambiguous"
}

// mega returns how many derived flows of the domain are in controller_ambiguous mode.
func megaFlows(t *testing.T, g *Graph, domain string) (mega, total int) {
	t.Helper()
	for _, f := range listFlowNodes(t, g, domain) {
		if f.Status != "active" {
			continue
		}
		total++
		var meta map[string]any
		_ = json.Unmarshal([]byte(f.Metadata), &meta)
		if meta["requires_mode"] == "controller_ambiguous" {
			mega++
		}
	}
	return
}

// Tracing one flow must not flip the mode of the others: the threshold counts
// every endpoint of the controller, traced ones included.
func TestDeriveFlows_TracedFlowDoesNotFlipMegaMode(t *testing.T) {
	g, revID, _ := megaFixture(t, "mega1", 9)
	if err := g.DeriveFlows("mega1", revID); err != nil {
		t.Fatal(err)
	}
	if m, n := megaFlows(t, g, "mega1"); m != 9 || n != 9 {
		t.Fatalf("setup: 9 endpoints must be mega, got %d/%d", m, n)
	}
	// A traced flow claims the flow of /items/0 (renamed by the trace).
	flow, err := g.store.GetNodeByKey("flow:use_case:mega1:get:/items/0")
	if err != nil {
		t.Fatal(err)
	}
	flow.Name = "Browse items (traced)"
	if _, err := g.store.UpsertNode(*flow); err != nil {
		t.Fatal(err)
	}
	if err := g.DeriveFlows("mega1", revID); err != nil {
		t.Fatal(err)
	}
	for _, f := range listFlowNodes(t, g, "mega1") {
		if f.Name == "Browse items (traced)" {
			continue // left alone by the pass
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(f.Metadata), &meta)
		if meta["requires_mode"] != "controller_ambiguous" {
			t.Fatalf("tracing one flow flipped %s out of mega mode: %s", f.NodeKey, f.Metadata)
		}
	}
	for _, r := range listEdgesOfType(t, g, "REQUIRES") {
		if r.FromNodeKey != "flow:use_case:mega1:get:/items/0" && r.ToNodeKey == "code:provider:mega1:svc" {
			t.Fatalf("a flow cloned the DI closure after the trace: %s -> %s", r.FromNodeKey, r.ToNodeKey)
		}
	}
}

// Enter above 8, leave only at 6 or fewer; in between the stored mode stays.
func TestDeriveFlows_MegaModeHasHysteresis(t *testing.T) {
	// Entering: 9 endpoints go mega, a controller that never was stays plain at 7 and 8.
	g, revID, ctrl := megaFixture(t, "hyst", 8)
	if err := g.DeriveFlows("hyst", revID); err != nil {
		t.Fatal(err)
	}
	if flowIsMega(t, g, "hyst", 0) {
		t.Fatal("8 endpoints are not above the threshold")
	}
	addEndpoint(t, g, revID, "hyst", ctrl, 8)
	if err := g.DeriveFlows("hyst", revID); err != nil {
		t.Fatal(err)
	}
	if m, n := megaFlows(t, g, "hyst"); m != 9 || n != 9 {
		t.Fatalf("9 endpoints enter the mode: %d/%d", m, n)
	}
	// Leaving: 8 and 7 endpoints stay mega, 6 leaves.
	retireEndpoint(t, g, "hyst", 8)
	if err := g.DeriveFlows("hyst", revID); err != nil {
		t.Fatal(err)
	}
	if !flowIsMega(t, g, "hyst", 0) {
		t.Fatal("8 endpoints after being mega must stay mega")
	}
	retireEndpoint(t, g, "hyst", 7)
	if err := g.DeriveFlows("hyst", revID); err != nil {
		t.Fatal(err)
	}
	if !flowIsMega(t, g, "hyst", 0) {
		t.Fatal("7 endpoints after being mega must stay mega")
	}
	retireEndpoint(t, g, "hyst", 6)
	if err := g.DeriveFlows("hyst", revID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ { // the flows of the endpoints still there
		f, err := g.store.GetNodeByKey(fmt.Sprintf("flow:use_case:hyst:get:/items/%d", i))
		if err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(f.Metadata), &meta)
		if _, ok := meta["requires_mode"]; ok {
			t.Fatalf("6 endpoints must leave the mode: %s still has %s", f.NodeKey, f.Metadata)
		}
	}
}

// A flow an earlier build derived for what is now a static asset is retired
// together with its derived edges.
func TestDeriveFlows_RetiresFlowsOfStaticAssets(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "assets"
	ctrlKey := "code:controller:" + domain + ":ctrl"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "Ctrl")
	assetKey := "contract:endpoint:" + domain + ":get:/assets/logo.svg"
	upsertTestNode(t, g, revID, assetKey, "contract", "endpoint", domain, "GET /assets/logo.svg")
	upsertTestEdge(t, g, revID, ctrlKey, assetKey, "EXPOSES_ENDPOINT", "code", "contract")

	// What the previous build left: the derived flow, its trigger and its requires.
	flowKey := "flow:use_case:" + domain + ":get:/assets/logo.svg"
	upsertTestNode(t, g, revID, flowKey, "flow", "use_case", domain, deriveFlowName("GET /assets/logo.svg"))
	upsertTestEdge(t, g, revID, assetKey, flowKey, "TRIGGERS_FLOW", "contract", "flow")
	upsertTestEdge(t, g, revID, flowKey, ctrlKey, "REQUIRES", "flow", "code")
	for _, ek := range []string{assetKey + "->" + flowKey + ":TRIGGERS_FLOW", flowKey + "->" + ctrlKey + ":REQUIRES"} {
		if err := g.addEdgeCreationEvidence(ek, revID, "", "chronicle:derive_flows", "system_generated", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	fn, err := g.store.GetNodeByKey(flowKey)
	if err != nil {
		t.Fatal(err)
	}
	if fn.Status == "active" {
		t.Fatalf("the derived flow of a static asset is still active")
	}
	for _, et := range []string{"TRIGGERS_FLOW", "REQUIRES"} {
		if es := listEdgesOfType(t, g, et); len(es) != 0 {
			t.Fatalf("%s edges left behind: %+v", et, es)
		}
	}
	_ = store.NodeRow{}
}
