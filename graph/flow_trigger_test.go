package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A trigger is a topic only when it names a known topic/queue or uses an
// explicit event verb/prefix. "UI /dashboard", "SSE /x", "CRON ..." keep the
// pre-classifier behaviour: an entry point, first token the method.
func TestClassifyFlowTrigger_OnlyKnownOrExplicitIsAsync(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	d := "trig"
	upsertTestNode(t, g, revID, "contract:topic:"+d+":orders-created", "contract", "topic", d, "orders.created")
	// Queue nodes are minted by the resolver straight into the store.
	if _, err := g.Store().UpsertNode(store.NodeRow{NodeKey: "contract:queue:" + d + ":billing-jobs", Layer: "contract", NodeType: "queue", DomainKey: d, Name: "billing-jobs", Status: "active", LastSeenRevisionID: revID}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		trigger  string
		kind     string
		keyHas   string
		flowHas  string
		wantNode bool // the trigger node already exists
	}{
		{"UI /dashboard", "endpoint", "contract:endpoint:" + d + ":ui:/dashboard", "flow:use_case:" + d + ":ui:/dashboard", false},
		{"SSE /stream", "endpoint", "contract:endpoint:" + d + ":sse:/stream", "flow:use_case:" + d + ":sse:/stream", false},
		{"CRON 0 3 * * *", "endpoint", "contract:endpoint:" + d + ":cron:", "flow:use_case:" + d + ":cron:", false},
		{"POST /tom/arm", "endpoint", "contract:endpoint:" + d + ":post:/tom/arm", "flow:use_case:" + d + ":post:/tom/arm", false},
		{"/health", "endpoint", "contract:endpoint:" + d + ":get:/health", "flow:use_case:" + d + ":get:/health", false},
		{"orders.created", "topic", "contract:topic:" + d + ":orders-created", "flow:use_case:" + d + ":topic:orders-created", true},
		{"billing-jobs", "queue", "contract:queue:" + d + ":billing-jobs", "flow:use_case:" + d + ":queue:billing-jobs", true},
		{"CONSUME orders.created", "topic", "contract:topic:" + d + ":orders-created", "flow:use_case:" + d + ":topic:orders-created", true},
		{"topic:payments.failed", "topic", "contract:topic:" + d + ":payments-failed", "flow:use_case:" + d + ":topic:payments-failed", false},
		{"event:user.signed-up", "topic", "contract:topic:" + d + ":user-signed-up", "flow:use_case:" + d + ":topic:user-signed-up", false},
	}
	for _, c := range cases {
		kind, key, _, _, flow := g.classifyFlowTrigger(d, revID, c.trigger, "some flow")
		if kind != c.kind || !strings.HasPrefix(key, c.keyHas) || !strings.HasPrefix(flow, c.flowHas) {
			t.Errorf("%q: kind=%s key=%s flow=%s; want kind=%s key~%s flow~%s", c.trigger, kind, key, flow, c.kind, c.keyHas, c.flowHas)
		}
		if c.kind == "endpoint" && (strings.Contains(key, "contract:topic:") || strings.Contains(flow, ":topic:")) {
			t.Errorf("%q minted a topic identity: %s / %s", c.trigger, key, flow)
		}
	}
}

// End to end: a UI trigger yields one flow on the endpoint key and no phantom
// topic node; an unresolved requires name is counted and reported, and mints
// nothing.
func TestResolveFlow_NoPhantomTopicAndUnresolvedRequiresCounted(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	d := "trig2"
	upsertTestNode(t, g, revID, "code:provider:"+d+":orderservice", "code", "provider", d, "OrderService")
	saveFlowExtraction(t, g, revID, d, "web/dashboard.tsx",
		`[{"kind":"flow","flow_name":"Open dashboard","trigger":"UI /dashboard","method":"open","requires":["OrderService","GhostService","OtherGhost"],"steps":["load"]}]`)
	res, err := g.ResolveExtractions(d, revID)
	if err != nil {
		t.Fatal(err)
	}
	topics, _ := g.Store().ListNodes(store.NodeFilter{Domain: d, NodeType: "topic"})
	if len(topics) != 0 {
		t.Fatalf("a UI trigger minted topic nodes: %+v", topics)
	}
	flows := listFlowNodes(t, g, d)
	if len(flows) != 1 || flows[0].NodeKey != "flow:use_case:"+d+":ui:/dashboard" {
		t.Fatalf("flows = %+v", flows)
	}
	if res.UnresolvedRequires != 2 {
		t.Fatalf("UnresolvedRequires = %d, want 2 (GhostService, OtherGhost)", res.UnresolvedRequires)
	}
	seen := map[string]bool{}
	for _, u := range res.Unresolved {
		if u.Kind == "flow_requires" {
			seen[u.Target] = true
		}
	}
	if !seen["GhostService"] || !seen["OtherGhost"] || seen["OrderService"] {
		t.Fatalf("unresolved flow_requires = %v", seen)
	}
	if n, _ := g.Store().GetNodeByKey("code:provider:" + d + ":ghostservice"); n != nil {
		t.Fatalf("phantom provider minted: %+v", n)
	}
}

// In tier 2 the non-external and code/service preferences decide; the key is
// only the last tie-break.
func TestResolveFlowRequiredNode_PreferencesBeatKeyOrder(t *testing.T) {
	nodes := []store.NodeRow{
		{NodeKey: "a:external:d:pay", Name: "Pay", Layer: "service", Status: "external", NodeID: 1},
		{NodeKey: "b:contract:d:pay", Name: "Pay", Layer: "contract", Status: "active", NodeID: 2},
		{NodeKey: "z:code:d:pay", Name: "Pay", Layer: "code", Status: "active", NodeID: 3},
		{NodeKey: "c:other:d:pay", Name: "Pay", Layer: "data", Status: "active", NodeID: 4},
	}
	got, ok := resolveFlowRequiredNode(nodes, "d", "Pay")
	if !ok || got.NodeID != 3 {
		t.Fatalf("picked %+v (ok=%v), want the active code node z:code:d:pay despite its later key", got, ok)
	}
	// Equal on both preferences: the key breaks the tie.
	nodes = []store.NodeRow{
		{NodeKey: "x:code:d:pay", Name: "Pay", Layer: "code", Status: "active", NodeID: 1},
		{NodeKey: "m:code:d:pay", Name: "Pay", Layer: "code", Status: "active", NodeID: 2},
	}
	if got, _ := resolveFlowRequiredNode(nodes, "d", "Pay"); got.NodeID != 2 {
		t.Fatalf("tie must go to the smaller key, got %+v", got)
	}
}
