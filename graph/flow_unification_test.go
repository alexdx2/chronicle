package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// Traced flows and derived flows used different key formats for the same
// entry point (post__tom_arm vs post:/tom/arm), so every traced flow created
// a duplicate node next to the derived one (observed on otopoint-claude:
// use cases grew 534→600 instead of enriching in place). Traced flows must
// land on the derived node's key, and the traced name/requires win.

func saveFlowExtraction(t *testing.T, g *Graph, revID int64, domain, filePath, factsJSON string) {
	t.Helper()
	if _, _, err := g.Store().SaveExtractionWithOutcome(revID, domain, filePath, "extracted", "", factsJSON, "", "flow", "", 0); err != nil {
		t.Fatalf("save flow extraction: %v", err)
	}
}

func TestFlowUnification_TracedClaimsDerivedNode(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "uni"

	epKey := "contract:endpoint:" + domain + ":post:/tom/arm"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "POST /tom/arm")
	ctrlKey := "code:controller:" + domain + ":tomcontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "TomController")
	svcKey := "code:provider:" + domain + ":tomservice"
	upsertTestNode(t, g, revID, svcKey, "code", "provider", domain, "TomService")
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, svcKey, "INJECTS", "code", "code")

	// Phase-1 state: derived flow exists.
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}
	if flows := listFlowNodes(t, g, domain); len(flows) != 1 {
		t.Fatalf("precondition: want 1 derived flow, got %d", len(flows))
	}

	// Phase-2: traced flow for the same trigger.
	saveFlowExtraction(t, g, revID, domain, "tom-api/src/tom/tom.controller.ts",
		`[{"kind":"flow","flow_name":"Arm Tom with weapon","trigger":"POST /tom/arm","method":"arm","requires":["TomService"],"steps":["Validate weapon","Arm the cat"]}]`)
	if _, err := g.ResolveExtractions(domain, revID); err != nil {
		t.Fatalf("ResolveExtractions: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		keys := []string{}
		for _, f := range flows {
			keys = append(keys, f.NodeKey)
		}
		t.Fatalf("want 1 unified flow node, got %d: %v", len(flows), keys)
	}
	if flows[0].Name != "Arm Tom with weapon" {
		t.Errorf("flow name = %q; traced name must win over derived", flows[0].Name)
	}
	if flows[0].NodeKey != "flow:use_case:"+domain+":post:/tom/arm" {
		t.Errorf("flow key = %q; want the derived-format key", flows[0].NodeKey)
	}

	// Traced REQUIRES present on the unified node.
	active := true
	edges, _ := g.Store().ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", Active: &active})
	found := false
	for _, e := range edges {
		if e.FromNodeKey == flows[0].NodeKey && e.ToNodeKey == svcKey {
			found = true
		}
	}
	if !found {
		t.Error("traced REQUIRES edge missing on unified flow node")
	}
}

func TestFlowUnification_DeriveDoesNotClobberTraced(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "uni2"

	epKey := "contract:endpoint:" + domain + ":get:/status"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /status")
	ctrlKey := "code:controller:" + domain + ":statuscontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "StatusController")
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")

	// Traced flow first.
	saveFlowExtraction(t, g, revID, domain, "src/status.controller.ts",
		`[{"kind":"flow","flow_name":"Check Tom status","trigger":"GET /status","method":"getStatus"}]`)
	if _, err := g.ResolveExtractions(domain, revID); err != nil {
		t.Fatalf("ResolveExtractions: %v", err)
	}

	// DeriveFlows again (runs after every resolve) must not rename or duplicate.
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		t.Fatalf("want 1 flow node after re-derive, got %d", len(flows))
	}
	if flows[0].Name != "Check Tom status" {
		t.Errorf("derive clobbered traced name: %q", flows[0].Name)
	}
	if !strings.HasPrefix(flows[0].NodeKey, "flow:use_case:"+domain+":get:/status") {
		t.Errorf("unexpected flow key: %q", flows[0].NodeKey)
	}
}

func TestFlowTracing_RetiresDerivedRequiresRejectsPhantomsAndSupportsAsyncTopic(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "traced2"

	epKey := "contract:endpoint:" + domain + ":post:/orders"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "POST /orders")
	ctrlKey := "code:controller:" + domain + ":ordersctrl"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "OrdersCtrl")
	realSvc := "code:provider:" + domain + ":ordersvc"
	upsertTestNode(t, g, revID, realSvc, "code", "provider", domain, "OrderService")
	unusedDI := "code:provider:" + domain + ":auditservice"
	upsertTestNode(t, g, revID, unusedDI, "code", "provider", domain, "AuditService")
	topicKey := "contract:topic:" + domain + ":order.created"
	upsertTestNode(t, g, revID, topicKey, "contract", "topic", domain, "order.created")

	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, realSvc, "INJECTS", "code", "code")
	upsertTestEdge(t, g, revID, ctrlKey, unusedDI, "INJECTS", "code", "code")

	// Phase 1 derives both OrderService and AuditService.
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	// Phase 2 traces POST /orders (only OrderService, plus a hallucinated name and steps)
	// AND an async topic consumer for "order.created".
	saveFlowExtraction(t, g, revID, domain, "src/orders.controller.ts",
		`[{"kind":"flow","flow_name":"Submit Order","trigger":"POST /orders","method":"submit","requires":["OrderService","HallucinatedService"],"steps":["Validate order","Call OrderService"]}]`)
	saveFlowExtraction(t, g, revID, domain, "src/order.consumer.ts",
		`[{"kind":"flow","flow_name":"Handle Order Created","trigger":"order.created","method":"handleOrderCreated","requires":["OrderService"],"steps":["Read order event","Update projection"]}]`)

	if _, err := g.ResolveExtractions(domain, revID); err != nil {
		t.Fatalf("ResolveExtractions: %v", err)
	}

	// Re-running DeriveFlows preserves both traced flows without re-cloning AuditService.
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("re-DeriveFlows: %v", err)
	}

	// HallucinatedService must NOT exist as a phantom node.
	if n, err := g.Store().GetNodeByKey("code:provider:" + domain + ":hallucinatedservice"); err == nil && n != nil {
		t.Fatalf("phantom node minted for unverified requires entry: %+v", n)
	}
	// GET /order.created must NOT be minted as an HTTP endpoint.
	if n, err := g.Store().GetNodeByKey("contract:endpoint:" + domain + ":get:/order.created"); err == nil && n != nil {
		t.Fatalf("async topic trigger incorrectly minted HTTP endpoint: %+v", n)
	}

	// Derived AuditService REQUIRES edge must be retired; traced OrderService stays active.
	active := true
	httpFlowKey := "flow:use_case:" + domain + ":post:/orders"
	allReqs, _ := g.Store().ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", Active: &active})
	var httpReqs []store.EdgeRow
	for _, e := range allReqs {
		if e.FromNodeKey == httpFlowKey {
			httpReqs = append(httpReqs, e)
		}
	}
	if len(httpReqs) != 1 || httpReqs[0].ToNodeKey != realSvc {
		t.Fatalf("expected only %s active on traced flow, got %+v", realSvc, httpReqs)
	}

	// Steps persisted in metadata on traced HTTP flow.
	httpNode, err := g.Store().GetNodeByKey(httpFlowKey)
	if err != nil {
		t.Fatalf("get http flow node: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(httpNode.Metadata), &meta); err != nil || meta["trigger_kind"] != "endpoint" {
		t.Fatalf("unexpected flow metadata: %s (err=%v)", httpNode.Metadata, err)
	}
	if steps, ok := meta["steps"].([]any); !ok || len(steps) != 2 {
		t.Fatalf("expected 2 steps in flow metadata, got %+v", meta["steps"])
	}

	// Async topic flow binds onto topicKey via TRIGGERS_FLOW.
	wantTopicKey := canonicalNodeKey(topicKey)
	topicFlowKey := canonicalNodeKey("flow:use_case:" + domain + ":topic:order.created")
	allTF, _ := g.Store().ListEdges(store.EdgeFilter{EdgeType: "TRIGGERS_FLOW", Active: &active})
	var tfEdges []store.EdgeRow
	for _, e := range allTF {
		if e.FromNodeKey == wantTopicKey && e.ToNodeKey == topicFlowKey {
			tfEdges = append(tfEdges, e)
		}
	}
	if len(tfEdges) != 1 {
		t.Fatalf("expected TRIGGERS_FLOW from %s to %s, got %+v (all=%+v)", wantTopicKey, topicFlowKey, tfEdges, allTF)
	}
}
