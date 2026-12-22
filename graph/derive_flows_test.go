package graph

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// setupFlowTestGraph creates a graph backed by the defaults registry (which has flow
// layer, use_case node type, TRIGGERS_FLOW and REQUIRES edge types).
func setupFlowTestGraph(t *testing.T) (*Graph, int64) {
	t.Helper()
	g := setupGraphDefaults(t)
	revID := makeRevision(t, g)
	return g, revID
}

// upsertTestNode is a helper to upsert a node in the test graph.
func upsertTestNode(t *testing.T, g *Graph, revID int64, key, layer, nodeType, domain, name string) {
	t.Helper()
	_, err := g.UpsertNode(validate.NodeInput{
		NodeKey:   key,
		Layer:     layer,
		NodeType:  nodeType,
		DomainKey: domain,
		Name:      name,
	}, revID)
	if err != nil {
		t.Fatalf("UpsertNode(%q): %v", key, err)
	}
}

// upsertTestEdge is a helper to upsert an edge in the test graph.
func upsertTestEdge(t *testing.T, g *Graph, revID int64, fromKey, toKey, edgeType, fromLayer, toLayer string) {
	t.Helper()
	_, err := g.UpsertEdge(validate.EdgeInput{
		FromNodeKey:    fromKey,
		ToNodeKey:      toKey,
		EdgeType:       edgeType,
		DerivationKind: "hard",
		FromLayer:      fromLayer,
		ToLayer:        toLayer,
	}, revID)
	if err != nil {
		t.Fatalf("UpsertEdge(%q->%q %s): %v", fromKey, toKey, edgeType, err)
	}
}

// listFlowNodes returns all flow:use_case nodes in the domain.
func listFlowNodes(t *testing.T, g *Graph, domain string) []store.NodeRow {
	t.Helper()
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domain, NodeType: "use_case"})
	if err != nil {
		t.Fatalf("ListNodes(use_case): %v", err)
	}
	return nodes
}

// listEdgesOfType returns all active edges of a given type.
func listEdgesOfType(t *testing.T, g *Graph, edgeType string) []store.EdgeRow {
	t.Helper()
	active := true
	edges, err := g.store.ListEdges(store.EdgeFilter{EdgeType: edgeType, Active: &active})
	if err != nil {
		t.Fatalf("ListEdges(%s): %v", edgeType, err)
	}
	return edges
}

// edgeToNodeKeys is a set of (from->to) edge pairs for quick membership checks.
func edgeToSet(edges []store.EdgeRow) map[string]bool {
	out := make(map[string]bool, len(edges))
	for _, e := range edges {
		out[e.FromNodeKey+"->"+e.ToNodeKey] = true
	}
	return out
}

// --- Tests ---

// TestDeriveFlows_BasicCase: endpoint POST /arena/attack exposed by ArenaController which injects
// ArenaService; ArenaService injects PrismaService + TomClient.
// Expected: flow "attack (POST /arena/attack)", TRIGGERS_FLOW from endpoint,
// REQUIRES exactly {ArenaService, PrismaService, TomClient}.
func TestDeriveFlows_BasicCase(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "tom-and-jerry"

	// Endpoint
	epKey := "contract:endpoint:" + domain + ":post:/arena/attack"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "POST /arena/attack")

	// Controller
	ctrlKey := "code:controller:" + domain + ":arenacontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "ArenaController")

	// Providers
	arenaSvcKey := "code:provider:" + domain + ":arenaservice"
	upsertTestNode(t, g, revID, arenaSvcKey, "code", "provider", domain, "ArenaService")
	prismaKey := "code:provider:" + domain + ":prismaservice"
	upsertTestNode(t, g, revID, prismaKey, "code", "provider", domain, "PrismaService")
	tomClientKey := "code:provider:" + domain + ":tomclient"
	upsertTestNode(t, g, revID, tomClientKey, "code", "provider", domain, "TomClient")

	// Edges
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, arenaSvcKey, "INJECTS", "code", "code")
	upsertTestEdge(t, g, revID, arenaSvcKey, prismaKey, "INJECTS", "code", "code")
	upsertTestEdge(t, g, revID, arenaSvcKey, tomClientKey, "INJECTS", "code", "code")

	// Derive flows
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	// Verify: exactly one flow node
	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		t.Fatalf("want 1 flow node, got %d: %v", len(flows), flows)
	}

	flow := flows[0]
	wantName := "attack (POST /arena/attack)"
	if flow.Name != wantName {
		t.Errorf("flow name = %q, want %q", flow.Name, wantName)
	}
	wantKey := "flow:use_case:" + domain + ":post:/arena/attack"
	if flow.NodeKey != wantKey {
		t.Errorf("flow key = %q, want %q", flow.NodeKey, wantKey)
	}
	if flow.Layer != "flow" {
		t.Errorf("flow layer = %q, want \"flow\"", flow.Layer)
	}
	if flow.NodeType != "use_case" {
		t.Errorf("flow node_type = %q, want \"use_case\"", flow.NodeType)
	}

	// Verify: TRIGGERS_FLOW edge from endpoint to flow
	triggers := listEdgesOfType(t, g, "TRIGGERS_FLOW")
	triggerSet := edgeToSet(triggers)
	triggerEdge := epKey + "->" + wantKey
	if !triggerSet[triggerEdge] {
		t.Errorf("missing TRIGGERS_FLOW edge %q; got %v", triggerEdge, triggers)
	}

	// Verify: REQUIRES edges - flow → {ArenaService, PrismaService, TomClient}
	requires := listEdgesOfType(t, g, "REQUIRES")
	requiresTo := make(map[string]bool)
	for _, e := range requires {
		if e.FromNodeKey == wantKey {
			requiresTo[e.ToNodeKey] = true
		}
	}
	wantProviders := []string{arenaSvcKey, prismaKey, tomClientKey}
	for _, pKey := range wantProviders {
		if !requiresTo[pKey] {
			t.Errorf("flow missing REQUIRES edge to %q; got requires: %v", pKey, requiresTo)
		}
	}
	if len(requiresTo) != len(wantProviders) {
		t.Errorf("flow has %d REQUIRES edges, want %d; edges: %v", len(requiresTo), len(wantProviders), requiresTo)
	}
}

// TestDeriveFlows_Cycle: A→B→A (INJECTS cycle) → terminates, both included once.
func TestDeriveFlows_Cycle(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "cycle-domain"

	epKey := "contract:endpoint:" + domain + ":post:/do/thing"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "POST /do/thing")

	ctrlKey := "code:controller:" + domain + ":mycontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "MyController")

	svcAKey := "code:provider:" + domain + ":servicea"
	upsertTestNode(t, g, revID, svcAKey, "code", "provider", domain, "ServiceA")
	svcBKey := "code:provider:" + domain + ":serviceb"
	upsertTestNode(t, g, revID, svcBKey, "code", "provider", domain, "ServiceB")

	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, svcAKey, "INJECTS", "code", "code")
	// Cycle: A→B→A
	upsertTestEdge(t, g, revID, svcAKey, svcBKey, "INJECTS", "code", "code")
	upsertTestEdge(t, g, revID, svcBKey, svcAKey, "INJECTS", "code", "code")

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		t.Fatalf("want 1 flow node, got %d", len(flows))
	}

	// Both ServiceA and ServiceB should appear exactly once in REQUIRES
	requires := listEdgesOfType(t, g, "REQUIRES")
	flowKey := flows[0].NodeKey
	requiresTo := make(map[string]bool)
	for _, e := range requires {
		if e.FromNodeKey == flowKey {
			requiresTo[e.ToNodeKey] = true
		}
	}

	if !requiresTo[svcAKey] {
		t.Errorf("ServiceA missing from REQUIRES; got %v", requiresTo)
	}
	if !requiresTo[svcBKey] {
		t.Errorf("ServiceB missing from REQUIRES; got %v", requiresTo)
	}
	if len(requiresTo) != 2 {
		t.Errorf("want 2 REQUIRES edges, got %d: %v", len(requiresTo), requiresTo)
	}
}

// TestDeriveFlows_Idempotent: re-running DeriveFlows must not create duplicate nodes or edges.
//
// This also pins the safety property ensureFlowNode's already-exists branch
// now depends on: calling addCreationEvidence unconditionally (so a flow node
// loaded from a snapshot, with no evidence of its own, gets it back) must not
// duplicate evidence on an ordinary repeated scan where the flow node already
// has it. AddEvidence's dedup lookup keys on (target_kind, node_id,
// source_kind, file_path, extractor_id, polarity) — identical across the two
// DeriveFlows calls below for the same flow node — so the second call must
// revalidate the existing row, not insert a second one. If this ever regresses
// (dedup stops holding for this tuple), the fix in ensureFlowNode would turn
// every ordinary incremental scan into an evidence leak, so this is checked
// with the same weight as the node/edge duplication checks below it.
func TestDeriveFlows_Idempotent(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "idempotent-domain"

	epKey := "contract:endpoint:" + domain + ":get:/health"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /health")
	ctrlKey := "code:controller:" + domain + ":healthcontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "HealthController")
	svcKey := "code:provider:" + domain + ":healthservice"
	upsertTestNode(t, g, revID, svcKey, "code", "provider", domain, "HealthService")

	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, svcKey, "INJECTS", "code", "code")

	// Run twice
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows (1st): %v", err)
	}

	flowsAfterFirst := listFlowNodes(t, g, domain)
	if len(flowsAfterFirst) != 1 {
		t.Fatalf("want 1 flow node after 1st run, got %d", len(flowsAfterFirst))
	}
	evidenceAfterFirst, err := g.store.ListEvidenceByNode(flowsAfterFirst[0].NodeID)
	if err != nil {
		t.Fatalf("ListEvidenceByNode after 1st run: %v", err)
	}
	if len(evidenceAfterFirst) != 1 {
		t.Fatalf("want 1 evidence row on the flow node after 1st run, got %d: %+v", len(evidenceAfterFirst), evidenceAfterFirst)
	}

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows (2nd): %v", err)
	}

	// Exactly 1 flow node
	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		t.Errorf("want 1 flow node after 2 runs, got %d", len(flows))
	}

	// The critical assertion: the flow node's evidence count must NOT grow on
	// the second run — dedup must revalidate the existing row, not duplicate it.
	evidenceAfterSecond, err := g.store.ListEvidenceByNode(flows[0].NodeID)
	if err != nil {
		t.Fatalf("ListEvidenceByNode after 2nd run: %v", err)
	}
	if len(evidenceAfterSecond) != 1 {
		t.Fatalf("want 1 evidence row on the flow node after 2 runs (dedup should revalidate, not duplicate), got %d: %+v",
			len(evidenceAfterSecond), evidenceAfterSecond)
	}
	if evidenceAfterSecond[0].EvidenceID != evidenceAfterFirst[0].EvidenceID {
		t.Errorf("evidence row identity changed across runs: 1st run evidence_id=%d, 2nd run evidence_id=%d — expected the same row to be revalidated in place",
			evidenceAfterFirst[0].EvidenceID, evidenceAfterSecond[0].EvidenceID)
	}

	// Exactly 1 TRIGGERS_FLOW edge
	triggers := listEdgesOfType(t, g, "TRIGGERS_FLOW")
	if len(triggers) != 1 {
		t.Errorf("want 1 TRIGGERS_FLOW edge after 2 runs, got %d: %v", len(triggers), triggers)
	}

	// Exactly 1 REQUIRES edge
	active := true
	requires, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", Active: &active})
	if len(requires) != 1 {
		t.Errorf("want 1 REQUIRES edge after 2 runs, got %d: %v", len(requires), requires)
	}

	// Same dedup property must hold for the TRIGGERS_FLOW edge's own
	// derive-flows evidence (addEdgeCreationEvidence is called unconditionally
	// on every run, unrelated to this fix, but was never directly checked for
	// duplication either).
	triggerEvidence, err := g.store.ListEvidenceByEdge(triggers[0].EdgeID)
	if err != nil {
		t.Fatalf("ListEvidenceByEdge(TRIGGERS_FLOW) after 2 runs: %v", err)
	}
	if len(triggerEvidence) != 1 {
		t.Errorf("want 1 evidence row on the TRIGGERS_FLOW edge after 2 runs, got %d: %+v", len(triggerEvidence), triggerEvidence)
	}
}

// TestDeriveFlows_NoProviders: endpoint with controller that injects nothing →
// flow with 0 REQUIRES still created (but 1 TRIGGERS_FLOW).
func TestDeriveFlows_NoProviders(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "no-providers-domain"

	epKey := "contract:endpoint:" + domain + ":get:/ping"
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /ping")
	ctrlKey := "code:controller:" + domain + ":pingcontroller"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "PingController")

	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	// No INJECTS edges from the controller

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 1 {
		t.Fatalf("want 1 flow node, got %d", len(flows))
	}
	if flows[0].Name != "ping (GET /ping)" {
		t.Errorf("flow name = %q, want %q", flows[0].Name, "ping (GET /ping)")
	}

	triggers := listEdgesOfType(t, g, "TRIGGERS_FLOW")
	if len(triggers) != 1 {
		t.Errorf("want 1 TRIGGERS_FLOW edge, got %d", len(triggers))
	}

	active := true
	requires, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", Active: &active})
	if len(requires) != 0 {
		t.Errorf("want 0 REQUIRES edges, got %d: %v", len(requires), requires)
	}
}

// TestDeriveFlows_MultipleEndpoints: multiple endpoints on one controller → one flow per endpoint.
func TestDeriveFlows_MultipleEndpoints(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "multi-ep-domain"

	ctrl := "code:controller:" + domain + ":arenacontroller"
	upsertTestNode(t, g, revID, ctrl, "code", "controller", domain, "ArenaController")

	svc := "code:provider:" + domain + ":arenaservice"
	upsertTestNode(t, g, revID, svc, "code", "provider", domain, "ArenaService")
	upsertTestEdge(t, g, revID, ctrl, svc, "INJECTS", "code", "code")

	// Three endpoints
	endpoints := []struct {
		key      string
		name     string
		wantFlow string
	}{
		{"contract:endpoint:" + domain + ":post:/arena/attack", "POST /arena/attack", "attack (POST /arena/attack)"},
		{"contract:endpoint:" + domain + ":get:/arena/history", "GET /arena/history", "history (GET /arena/history)"},
		{"contract:endpoint:" + domain + ":ws:/watch-battle", "WS /watch-battle", "watch-battle (WS /watch-battle)"},
	}
	for _, ep := range endpoints {
		upsertTestNode(t, g, revID, ep.key, "contract", "endpoint", domain, ep.name)
		upsertTestEdge(t, g, revID, ctrl, ep.key, "EXPOSES_ENDPOINT", "code", "contract")
	}

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 3 {
		t.Fatalf("want 3 flow nodes, got %d: %v", len(flows), flows)
	}

	// Collect flow names for assertion
	names := make([]string, len(flows))
	for i, f := range flows {
		names[i] = f.Name
	}
	sort.Strings(names)

	wantNames := []string{
		"attack (POST /arena/attack)",
		"history (GET /arena/history)",
		"watch-battle (WS /watch-battle)",
	}
	sort.Strings(wantNames)

	for i, want := range wantNames {
		if names[i] != want {
			t.Errorf("flow[%d] name = %q, want %q", i, names[i], want)
		}
	}

	// Each flow should have exactly one REQUIRES (to ArenaService)
	active := true
	requires, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", Active: &active})
	if len(requires) != 3 {
		t.Errorf("want 3 REQUIRES edges, got %d", len(requires))
	}
}

// TestDeriveFlowName tests the name derivation helper directly.
func TestDeriveFlowName(t *testing.T) {
	cases := []struct {
		endpointName string
		want         string
	}{
		{"POST /arena/attack", "attack (POST /arena/attack)"},
		{"GET /stats/leaderboard", "leaderboard (GET /stats/leaderboard)"},
		{"WS /watch-battle", "watch-battle (WS /watch-battle)"},
		{"GET /", "/ (GET /)"},
		{"DELETE /users/{id}", "{id} (DELETE /users/{id})"},
	}
	for _, tc := range cases {
		got := deriveFlowName(tc.endpointName)
		if got != tc.want {
			t.Errorf("deriveFlowName(%q) = %q, want %q", tc.endpointName, got, tc.want)
		}
	}
}

func TestDeriveFlows_SkipsStaticAssetsAndGuardsMegaControllerDI(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "guarddom"

	ctrlKey := "code:controller:" + domain + ":megactrl"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "MegaController")

	diOnlyKey := "code:provider:" + domain + ":dionlysvc"
	upsertTestNode(t, g, revID, diOnlyKey, "code", "provider", domain, "DIOnlyService")
	upsertTestEdge(t, g, revID, ctrlKey, diOnlyKey, "INJECTS", "code", "code")

	directOutKey := "service:service:" + domain + ":directservice"
	upsertTestNode(t, g, revID, directOutKey, "service", "service", domain, "DirectService")
	upsertTestEdge(t, g, revID, ctrlKey, directOutKey, "CALLS_SERVICE", "code", "service")

	// Static asset endpoints must not generate flow nodes.
	for _, ep := range []struct{ key, name string }{
		{"contract:endpoint:" + domain + ":ui:/mobile/android-icon-144.png", "UI /mobile/android-icon-144.png"},
		{"contract:endpoint:" + domain + ":get:/assets/logo.svg", "GET /assets/logo.svg?v=1"},
	} {
		upsertTestNode(t, g, revID, ep.key, "contract", "endpoint", domain, ep.name)
		upsertTestEdge(t, g, revID, ctrlKey, ep.key, "EXPOSES_ENDPOINT", "code", "contract")
	}

	// 10 real endpoints on one controller (> maxUnscopedControllerEndpoints = 8).
	for i := 0; i < 10; i++ {
		epKey := fmt.Sprintf("contract:endpoint:%s:get:/items/%d", domain, i)
		upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, fmt.Sprintf("GET /items/%d", i))
		upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	}

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatalf("DeriveFlows: %v", err)
	}

	flows := listFlowNodes(t, g, domain)
	if len(flows) != 10 {
		t.Fatalf("want 10 flows (static assets excluded), got %d", len(flows))
	}
	for _, f := range flows {
		if strings.Contains(f.NodeKey, ".png") || strings.Contains(f.NodeKey, ".svg") {
			t.Errorf("static asset spawned flow: %s", f.NodeKey)
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(f.Metadata), &meta)
		if meta["requires_mode"] != "controller_ambiguous" {
			t.Errorf("expected requires_mode=controller_ambiguous in %s metadata, got %s", f.NodeKey, f.Metadata)
		}
	}

	// Each flow REQUIRES the controller and nothing else: no cloned DI closure,
	// no cloned outbound targets.
	reqs := listEdgesOfType(t, g, "REQUIRES")
	if len(reqs) != 10 {
		t.Fatalf("expected 10 REQUIRES edges (one per flow, to the controller), got %d", len(reqs))
	}
	for _, r := range reqs {
		if r.ToNodeKey != ctrlKey {
			t.Fatalf("mega-controller flow %s REQUIRES %s, want only the controller", r.FromNodeKey, r.ToNodeKey)
		}
	}
}

func hasImpact(t *testing.T, g *Graph, seed, wantPrefix string) []string {
	t.Helper()
	res, err := g.QueryImpact(seed, ImpactOptions{TopK: -1})
	if err != nil {
		t.Fatalf("QueryImpact(%s): %v", seed, err)
	}
	var hits []string
	for _, im := range res.Impacts {
		if strings.HasPrefix(im.NodeKey, wantPrefix) {
			hits = append(hits, im.NodeKey)
		}
	}
	return hits
}

// A derived REQUIRES must not give reverse reachability that the underlying
// edge kind forbids: PUBLISHES_TOPIC is in no_reverse_impact, so impact(topic)
// must not reach the publisher's flows, mega-controller or not. A reverse-
// traversable target (CALLS_SERVICE) still reaches the flows, through the
// controller.
func TestDeriveFlows_MegaControllerImpactKeepsNoReverseKinds(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "megaimpact"
	ctrlKey := "code:controller:" + domain + ":megactrl"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "MegaController")
	topicKey := "contract:topic:" + domain + ":orders-created"
	upsertTestNode(t, g, revID, topicKey, "contract", "topic", domain, "orders-created")
	upsertTestEdge(t, g, revID, ctrlKey, topicKey, "PUBLISHES_TOPIC", "code", "contract")
	svcKey := "service:service:" + domain + ":billing"
	upsertTestNode(t, g, revID, svcKey, "service", "service", domain, "Billing")
	upsertTestEdge(t, g, revID, ctrlKey, svcKey, "CALLS_SERVICE", "code", "service")
	for i := 0; i < 10; i++ {
		epKey := fmt.Sprintf("contract:endpoint:%s:get:/items/%d", domain, i)
		upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, fmt.Sprintf("GET /items/%d", i))
		upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	}
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	if n := len(listFlowNodes(t, g, domain)); n != 10 {
		t.Fatalf("want 10 flows, got %d", n)
	}

	if hits := hasImpact(t, g, topicKey, "flow:"); len(hits) != 0 {
		t.Errorf("impact(topic) reaches the publisher's flows: %v", hits)
	}
	if hits := hasImpact(t, g, topicKey, "contract:endpoint:"); len(hits) != 0 {
		t.Errorf("impact(topic) reaches the publisher's endpoints: %v", hits)
	}
	// Real transitive reachability is kept: billing -> controller -> flows.
	if hits := hasImpact(t, g, svcKey, "flow:"); len(hits) != 10 {
		t.Errorf("impact(service called by the controller) reaches %d flows, want 10: %v", len(hits), hits)
	}
}

// When a controller drops back under the threshold (or a traced flow claims
// endpoints) the previous pass's REQUIRES edges are retired and requires_mode
// is removed; going back over restores both.
func TestDeriveFlows_ModeChangeRetiresStaleRequiresAndFixesMetadata(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "modechg"
	ctrlKey := "code:controller:" + domain + ":ctrl"
	provKey := "code:provider:" + domain + ":prov"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "Ctrl")
	upsertTestNode(t, g, revID, provKey, "code", "provider", domain, "Prov")
	upsertTestEdge(t, g, revID, ctrlKey, provKey, "INJECTS", "code", "code")
	var eps []string
	for i := 0; i < 9; i++ {
		epKey := fmt.Sprintf("contract:endpoint:%s:get:/r/%d", domain, i)
		eps = append(eps, epKey)
		upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, fmt.Sprintf("GET /r/%d", i))
		upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	}
	derive := func() {
		t.Helper()
		if err := g.DeriveFlows(domain, revID); err != nil {
			t.Fatal(err)
		}
	}
	// The flows of the endpoints this test deletes are no longer derived over;
	// their leftovers are not what the test is about.
	deleted := map[string]bool{}
	requiresTargets := func() map[string]int {
		out := map[string]int{}
		for _, r := range listEdgesOfType(t, g, "REQUIRES") {
			if deleted[r.FromNodeKey] {
				continue
			}
			out[r.ToNodeKey]++
		}
		return out
	}
	modes := func() (mega, plain int) {
		for _, f := range listFlowNodes(t, g, domain) {
			if deleted[f.NodeKey] {
				continue
			}
			var meta map[string]any
			_ = json.Unmarshal([]byte(f.Metadata), &meta)
			if _, ok := meta["requires_mode"]; ok {
				mega++
			} else {
				plain++
			}
		}
		return
	}
	setStatus := func(i int, status string) {
		t.Helper()
		n, err := g.store.GetNodeByKey(eps[i])
		if err != nil {
			t.Fatal(err)
		}
		n.Status = status
		if _, err := g.store.UpsertNode(*n); err != nil {
			t.Fatal(err)
		}
		deleted[fmt.Sprintf("flow:use_case:%s:get:/r/%d", domain, i)] = status == "deleted"
	}

	derive() // 9 endpoints > 8: mega
	if got := requiresTargets(); got[ctrlKey] != 9 || got[provKey] != 0 {
		t.Fatalf("mega mode: REQUIRES targets = %v", got)
	}
	if m, p := modes(); m != 9 || p != 0 {
		t.Fatalf("mega mode metadata: mega=%d plain=%d", m, p)
	}

	// Two endpoints removed: 7 left. Between the thresholds the mode that was
	// stored stays (hysteresis).
	setStatus(8, "deleted")
	setStatus(7, "deleted")
	derive()
	if got := requiresTargets(); got[ctrlKey] != 7 || got[provKey] != 0 {
		t.Fatalf("7 endpoints after mega must stay mega: %v", got)
	}

	// One more removed: 6 left, at or below the leave threshold. Closure mode again.
	setStatus(6, "deleted")
	derive()
	if got := requiresTargets(); got[ctrlKey] != 0 || got[provKey] != 6 {
		t.Fatalf("closure mode must retire the controller REQUIRES edges: %v", got)
	}
	if m, _ := modes(); m != 0 {
		t.Fatalf("requires_mode left behind on %d flows after leaving mega mode", m)
	}

	// Back over the threshold: closure edges retired, mode restored.
	setStatus(6, "active")
	setStatus(7, "active")
	setStatus(8, "active")
	derive()
	if got := requiresTargets(); got[ctrlKey] != 9 || got[provKey] != 0 {
		t.Fatalf("re-entering mega mode: REQUIRES targets = %v", got)
	}
	if m, _ := modes(); m != 9 {
		t.Fatalf("requires_mode missing after re-entering mega mode: %d", m)
	}
}

// The threshold counts every endpoint of the controller, traced ones included:
// tracing three of ten flows must not move the other seven out of mega mode.
func TestDeriveFlows_ThresholdCountsTracedFlowEndpoints(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "tracedthr"
	ctrlKey := "code:controller:" + domain + ":ctrl"
	provKey := "code:provider:" + domain + ":prov"
	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "Ctrl")
	upsertTestNode(t, g, revID, provKey, "code", "provider", domain, "Prov")
	upsertTestEdge(t, g, revID, ctrlKey, provKey, "INJECTS", "code", "code")
	for i := 0; i < 10; i++ {
		epKey := fmt.Sprintf("contract:endpoint:%s:get:/r/%d", domain, i)
		upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, fmt.Sprintf("GET /r/%d", i))
		upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
		if i < 3 { // a traced flow already owns these: renamed node
			upsertTestNode(t, g, revID, "flow:use_case:"+domain+":get:/r/"+fmt.Sprint(i), "flow", "use_case", domain, "traced checkout "+fmt.Sprint(i))
		}
	}
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	for _, f := range listFlowNodes(t, g, domain) {
		if strings.HasPrefix(f.Name, "traced") {
			continue
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(f.Metadata), &meta)
		if _, ok := meta["requires_mode"]; !ok {
			t.Errorf("%s is not in mega mode though its controller exposes 10 endpoints", f.NodeKey)
		}
	}
	got := map[string]int{}
	for _, r := range listEdgesOfType(t, g, "REQUIRES") {
		got[r.ToNodeKey]++
	}
	if got[ctrlKey] != 7 || got[provKey] != 0 {
		t.Fatalf("REQUIRES targets = %v, want the 7 derived flows to require the controller only", got)
	}
}

// IsStaticAssetEndpointPath names literal static files only. A route that
// merely ends in a file extension is a route.
func TestIsStaticAssetEndpointPath(t *testing.T) {
	assets := []string{
		"UI /mobile/android-icon-144.png",
		"GET /assets/logo.svg?v=1",
		"GET /static/js/app.js",
		"GET /favicon.ico",
		"GET /public/fonts/inter.woff2",
		"GET /assets/app.mjs",
		"GET /static/app.js.map",
		"UI /bundle.cjs",
	}
	routes := []string{
		"GET /invoices/:id.pdf",
		"GET /invoices/{id}.pdf",
		"GET /export.zip",
		"GET /reports/2024.pdf",
		"GET /api/users.json",
		"GET /static/:name.png",
		"POST /upload/avatar.png",
		"GET /items/12",
		"UI /pricing.html", // a page entry
		"UI /docs/index.htm",
		"UI /manifest.webmanifest",
		"GET /static/manual.pdf", // documents and media are routes under a static dir too
		"GET /assets/export.csv",
		"GET /media/intro.mp4",
		"GET /public/bundle.zip",
		"GET /static/page.html",
		"GET /sw.js", // a root-level script may be a route
		"",
	}
	for _, a := range assets {
		if !IsStaticAssetEndpointPath(a) {
			t.Errorf("%q should be a static asset", a)
		}
	}
	for _, r := range routes {
		if IsStaticAssetEndpointPath(r) {
			t.Errorf("%q is a route, not a static asset", r)
		}
	}
}

func TestDeriveFlows_ReclaimsStaleRenamedFlowWithoutLiveEvidence(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "reclaim"
	ctrlKey := "code:controller:" + domain + ":api"
	provKey := "code:provider:" + domain + ":svc"
	epKey := "contract:endpoint:" + domain + ":get:/calls/:id/draft"
	flowKey := "flow:use_case:" + domain + ":get:/calls/:id/draft"

	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "API")
	upsertTestNode(t, g, revID, provKey, "code", "provider", domain, "Svc")
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /calls/:id/draft")
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, provKey, "INJECTS", "code", "code")

	flowID, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: flowKey, Layer: "flow", NodeType: "use_case", DomainKey: domain,
		Name: "Old traced draft name", FilePath: "old/use-draft.ts", Status: "stale",
		LastSeenRevisionID: revID, Metadata: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.AddEvidence(store.EvidenceRow{
		TargetKind: "node", NodeID: flowID, SourceKind: "file", FilePath: "old/use-draft.ts",
		ExtractorID: "chronicle-scan", EvidenceStatus: "superseded", EvidencePolarity: "positive",
		Confidence: 0.7,
	}); err != nil {
		t.Fatal(err)
	}
	ctrlID, _ := g.store.GetNodeIDByKey(ctrlKey)
	epID, _ := g.store.GetNodeIDByKey(epKey)
	if _, err := g.store.UpsertEdge(store.EdgeRow{
		EdgeKey: epKey + "->" + flowKey + ":TRIGGERS_FLOW", FromNodeID: epID, ToNodeID: flowID,
		FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
		DerivationKind: "hard", Active: false, LastSeenRevisionID: revID, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	flow, err := g.store.GetNodeByKey(flowKey)
	if err != nil {
		t.Fatal(err)
	}
	if flow.Status != "active" || flow.Name != "draft (GET /calls/:id/draft)" || flow.FilePath != "" {
		t.Fatalf("reclaimed flow = status:%q name:%q file:%q", flow.Status, flow.Name, flow.FilePath)
	}
	if got := listEdgesOfType(t, g, "TRIGGERS_FLOW"); len(got) != 1 || got[0].FromNodeID != epID || got[0].ToNodeID != flowID {
		t.Fatalf("TRIGGERS_FLOW = %+v", got)
	}
	reqs := listEdgesOfType(t, g, "REQUIRES")
	if len(reqs) != 1 || reqs[0].ToNodeKey != provKey {
		t.Fatalf("REQUIRES = %+v (ctrlID=%d)", reqs, ctrlID)
	}
	// Second pass must remain idempotent.
	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	if got := listEdgesOfType(t, g, "TRIGGERS_FLOW"); len(got) != 1 || got[0].FromNodeID != epID || got[0].ToNodeID != flowID {
		t.Fatalf("TRIGGERS_FLOW after 2nd pass = %+v", got)
	}
	if reqs = listEdgesOfType(t, g, "REQUIRES"); len(reqs) != 1 || reqs[0].ToNodeKey != provKey {
		t.Fatalf("REQUIRES after 2nd pass = %+v", reqs)
	}
}

func TestDeriveFlows_PreservesStaleTracedFlowWithStaleEvidence(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "preservestale"
	ctrlKey := "code:controller:" + domain + ":api"
	provKey := "code:provider:" + domain + ":svc"
	epKey := "contract:endpoint:" + domain + ":get:/calls/:id/draft"
	flowKey := "flow:use_case:" + domain + ":get:/calls/:id/draft"

	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "API")
	upsertTestNode(t, g, revID, provKey, "code", "provider", domain, "Svc")
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /calls/:id/draft")
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")
	upsertTestEdge(t, g, revID, ctrlKey, provKey, "INJECTS", "code", "code")

	flowID, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: flowKey, Layer: "flow", NodeType: "use_case", DomainKey: domain,
		Name: "Traced draft pending rescan", FilePath: "src/use-draft.ts", Status: "stale",
		LastSeenRevisionID: revID, Metadata: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.AddEvidence(store.EvidenceRow{
		TargetKind: "node", NodeID: flowID, SourceKind: "file", FilePath: "src/use-draft.ts",
		ExtractorID: "chronicle-scan", EvidenceStatus: "stale", EvidencePolarity: "positive",
		Confidence: 0.7,
	}); err != nil {
		t.Fatal(err)
	}
	epID, _ := g.store.GetNodeIDByKey(epKey)
	if _, err := g.store.UpsertEdge(store.EdgeRow{
		EdgeKey: epKey + "->" + flowKey + ":TRIGGERS_FLOW", FromNodeID: epID, ToNodeID: flowID,
		FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
		DerivationKind: "hard", Active: false, LastSeenRevisionID: revID, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}

	for pass := 1; pass <= 2; pass++ {
		if err := g.DeriveFlows(domain, revID); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		flow, err := g.store.GetNodeByKey(flowKey)
		if err != nil {
			t.Fatal(err)
		}
		if flow.Status != "stale" || flow.Name != "Traced draft pending rescan" || flow.FilePath != "src/use-draft.ts" {
			t.Fatalf("pass %d overwrote stale traced flow: %+v", pass, flow)
		}
		if got := listEdgesOfType(t, g, "TRIGGERS_FLOW"); len(got) != 0 {
			t.Fatalf("pass %d revived TRIGGERS_FLOW on stale traced flow: %+v", pass, got)
		}
		if got := listEdgesOfType(t, g, "REQUIRES"); len(got) != 0 {
			t.Fatalf("pass %d added REQUIRES on stale traced flow: %+v", pass, got)
		}
	}
}

func TestDeriveFlows_RestoresTriggersFlowForActiveTracedFlow(t *testing.T) {
	setup := func(t *testing.T) (*Graph, int64, string, string, string, string, int64, int64) {
		t.Helper()
		g, revID := setupFlowTestGraph(t)
		domain := "tracedtrig"
		ctrlKey := "code:controller:" + domain + ":api"
		epKey := "contract:endpoint:" + domain + ":post:/twilio/incoming"
		flowKey := "flow:use_case:" + domain + ":post:/twilio/incoming"
		tracedStepKey := "code:provider:" + domain + ":step"

		upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "API")
		upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "POST /twilio/incoming")
		upsertTestNode(t, g, revID, tracedStepKey, "code", "provider", domain, "Step")
		upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")

		flowID, err := g.store.UpsertNode(store.NodeRow{
			NodeKey: flowKey, Layer: "flow", NodeType: "use_case", DomainKey: domain,
			Name: "Handle incoming call", FilePath: "src/server.ts", Status: "active",
			LastSeenRevisionID: revID, Metadata: "{}",
		})
		if err != nil {
			t.Fatal(err)
		}
		epID, _ := g.store.GetNodeIDByKey(epKey)
		stepID, _ := g.store.GetNodeIDByKey(tracedStepKey)
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: flowKey + "->" + tracedStepKey + ":REQUIRES", FromNodeID: flowID, ToNodeID: stepID,
			FromNodeKey: flowKey, ToNodeKey: tracedStepKey, EdgeType: "REQUIRES",
			DerivationKind: "hard", Active: true, LastSeenRevisionID: revID, Metadata: "{}",
		}); err != nil {
			t.Fatal(err)
		}
		return g, revID, domain, epKey, flowKey, tracedStepKey, epID, flowID
	}

	t.Run("missing edge creates inferred TRIGGERS_FLOW with derive_flows evidence", func(t *testing.T) {
		g, revID, domain, _, flowKey, tracedStepKey, epID, flowID := setup(t)
		for pass := 1; pass <= 2; pass++ {
			if err := g.DeriveFlows(domain, revID); err != nil {
				t.Fatalf("pass %d: %v", pass, err)
			}
			flow, err := g.store.GetNodeByKey(flowKey)
			if err != nil {
				t.Fatal(err)
			}
			if flow.Name != "Handle incoming call" || flow.FilePath != "src/server.ts" {
				t.Fatalf("pass %d mutated traced flow metadata: %+v", pass, flow)
			}
			got := listEdgesOfType(t, g, "TRIGGERS_FLOW")
			if len(got) != 1 || got[0].FromNodeID != epID || got[0].ToNodeID != flowID || got[0].DerivationKind != "inferred" {
				t.Fatalf("pass %d TRIGGERS_FLOW = %+v, want active inferred edge", pass, got)
			}
			evs, err := g.store.ListEvidenceByEdge(got[0].EdgeID)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 1 || evs[0].ExtractorID != "chronicle:derive_flows" {
				t.Fatalf("pass %d TRIGGERS_FLOW evidence = %+v, want 1 derive_flows row", pass, evs)
			}
			if reqs := listEdgesOfType(t, g, "REQUIRES"); len(reqs) != 1 || reqs[0].ToNodeKey != tracedStepKey {
				t.Fatalf("pass %d traced REQUIRES mutated: %+v", pass, reqs)
			}
		}
	})

	t.Run("inactive hard edge is reactivated preserving fields", func(t *testing.T) {
		g, revID, domain, epKey, flowKey, tracedStepKey, epID, flowID := setup(t)
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: epKey + "->" + flowKey + ":TRIGGERS_FLOW", FromNodeID: epID, ToNodeID: flowID,
			FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
			DerivationKind: "hard", Active: false, LastSeenRevisionID: revID,
			Confidence: 0.99, Freshness: 0.95, TrustScore: 0.97, Metadata: `{"custom":1}`,
		}); err != nil {
			t.Fatal(err)
		}
		for pass := 1; pass <= 2; pass++ {
			if err := g.DeriveFlows(domain, revID); err != nil {
				t.Fatalf("pass %d: %v", pass, err)
			}
			got := listEdgesOfType(t, g, "TRIGGERS_FLOW")
			if len(got) != 1 || got[0].DerivationKind != "hard" || got[0].Metadata != `{"custom":1}` || got[0].Confidence != 0.99 {
				t.Fatalf("pass %d reactivated edge lost fields: %+v", pass, got)
			}
			evs, err := g.store.ListEvidenceByEdge(got[0].EdgeID)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 0 {
				t.Fatalf("pass %d unexpectedly added derive_flows evidence to reactivated edge: %+v", pass, evs)
			}
			if reqs := listEdgesOfType(t, g, "REQUIRES"); len(reqs) != 1 || reqs[0].ToNodeKey != tracedStepKey {
				t.Fatalf("pass %d traced REQUIRES mutated: %+v", pass, reqs)
			}
		}
	})

	t.Run("inactive edge with refuting evidence stays inactive", func(t *testing.T) {
		g, revID, domain, epKey, flowKey, _, epID, flowID := setup(t)
		edgeKey := epKey + "->" + flowKey + ":TRIGGERS_FLOW"
		edgeID, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: epID, ToNodeID: flowID,
			FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
			DerivationKind: "hard", Active: false, LastSeenRevisionID: revID,
			Confidence: 0.9, Metadata: "{}",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.store.AddEvidence(store.EvidenceRow{
			TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "src/server.ts",
			ExtractorID: "chronicle-scan", EvidenceStatus: "stale", EvidencePolarity: "positive",
			VerificationStatus: "rejected", Confidence: 0.7,
		}); err != nil {
			t.Fatal(err)
		}
		if err := g.DeriveFlows(domain, revID); err != nil {
			t.Fatal(err)
		}
		if got := listEdgesOfType(t, g, "TRIGGERS_FLOW"); len(got) != 0 {
			t.Fatalf("refuted inactive TRIGGERS_FLOW was revived: %+v", got)
		}
	})

	t.Run("inactive versioned edge (valid_from > 0) is reactivated in place", func(t *testing.T) {
		g, revID, domain, epKey, flowKey, _, epID, flowID := setup(t)
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: epKey + "->" + flowKey + ":TRIGGERS_FLOW", FromNodeID: epID, ToNodeID: flowID,
			FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
			DerivationKind: "hard", Active: false, ValidFromRevisionID: revID, LastSeenRevisionID: revID,
			Confidence: 0.99, Freshness: 0.95, TrustScore: 0.97, Metadata: `{"custom":1}`,
		}); err != nil {
			t.Fatal(err)
		}
		if err := g.DeriveFlows(domain, revID); err != nil {
			t.Fatalf("DeriveFlows failed on versioned inactive edge: %v", err)
		}
		got := listEdgesOfType(t, g, "TRIGGERS_FLOW")
		if len(got) != 1 || got[0].DerivationKind != "hard" || got[0].Metadata != `{"custom":1}` || got[0].Confidence != 0.99 {
			t.Fatalf("reactivated versioned edge = %+v", got)
		}
	})

	t.Run("inactive edge with negative polarity evidence stays inactive", func(t *testing.T) {
		g, revID, domain, epKey, flowKey, _, epID, flowID := setup(t)
		edgeID, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: epKey + "->" + flowKey + ":TRIGGERS_FLOW", FromNodeID: epID, ToNodeID: flowID,
			FromNodeKey: epKey, ToNodeKey: flowKey, EdgeType: "TRIGGERS_FLOW",
			DerivationKind: "hard", Active: false, LastSeenRevisionID: revID,
			Confidence: 0.9, Metadata: "{}",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.store.AddEvidence(store.EvidenceRow{
			TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "src/server.ts",
			ExtractorID: "chronicle-scan", EvidenceStatus: "valid", EvidencePolarity: "negative",
			Confidence: 0.8,
		}); err != nil {
			t.Fatal(err)
		}
		if err := g.DeriveFlows(domain, revID); err != nil {
			t.Fatal(err)
		}
		if got := listEdgesOfType(t, g, "TRIGGERS_FLOW"); len(got) != 0 {
			t.Fatalf("negative-polarity inactive TRIGGERS_FLOW was revived: %+v", got)
		}
	})

	t.Run("closed store propagates error from flowClaimedByTrace", func(t *testing.T) {
		g, _, _, _, flowKey, _, _, _ := setup(t)
		if err := g.store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := g.flowClaimedByTrace(flowKey, "other"); err == nil {
			t.Fatal("expected error from flowClaimedByTrace on closed store, got nil")
		}
	})
}

func TestDeriveFlows_RetiresUnwantedRestoredInferredRequiresButKeepsHard(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	domain := "restorereq"
	ctrlKey := "code:controller:" + domain + ":api"
	epKey := "contract:endpoint:" + domain + ":get:/health"
	flowKey := "flow:use_case:" + domain + ":get:/health"
	inferredProv := "code:provider:" + domain + ":old-inferred"
	hardProv := "code:provider:" + domain + ":kept-hard"

	upsertTestNode(t, g, revID, ctrlKey, "code", "controller", domain, "API")
	upsertTestNode(t, g, revID, epKey, "contract", "endpoint", domain, "GET /health")
	upsertTestNode(t, g, revID, inferredProv, "code", "provider", domain, "OldInferred")
	upsertTestNode(t, g, revID, hardProv, "code", "provider", domain, "KeptHard")
	upsertTestEdge(t, g, revID, ctrlKey, epKey, "EXPOSES_ENDPOINT", "code", "contract")

	flowID, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: flowKey, Layer: "flow", NodeType: "use_case", DomainKey: domain,
		Name: "health (GET /health)", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	infID, _ := g.store.GetNodeIDByKey(inferredProv)
	hardID, _ := g.store.GetNodeIDByKey(hardProv)
	for _, tc := range []struct {
		key, kind string
		toID      int64
	}{
		{inferredProv, "inferred", infID},
		{hardProv, "hard", hardID},
	} {
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: flowKey + "->" + tc.key + ":REQUIRES", FromNodeID: flowID, ToNodeID: tc.toID,
			FromNodeKey: flowKey, ToNodeKey: tc.key, EdgeType: "REQUIRES",
			DerivationKind: tc.kind, Active: true, LastSeenRevisionID: revID, Metadata: "{}",
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := g.DeriveFlows(domain, revID); err != nil {
		t.Fatal(err)
	}
	reqs := listEdgesOfType(t, g, "REQUIRES")
	if len(reqs) != 1 || reqs[0].ToNodeKey != hardProv {
		t.Fatalf("active REQUIRES = %+v, want only %s", reqs, hardProv)
	}
}
