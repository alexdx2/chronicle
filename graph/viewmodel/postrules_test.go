package viewmodel

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/store"
)

type prFixture struct {
	t   *testing.T
	st  *store.Store
	rev int64
	ids map[string]int64
}

func newPRFixture(t *testing.T) *prFixture {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/p.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rev, _ := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	return &prFixture{t: t, st: st, rev: rev, ids: map[string]int64{}}
}

func (f *prFixture) node(key, layer, ntype, name, file string) int64 {
	return f.nodeMeta(key, layer, ntype, name, file, "{}")
}

func (f *prFixture) nodeMeta(key, layer, ntype, name, file, meta string) int64 {
	id, err := f.st.UpsertNode(store.NodeRow{NodeKey: key, Layer: layer, NodeType: ntype, DomainKey: "d", Name: name,
		FilePath: file, Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: meta, LastSeenRevisionID: f.rev})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ids[key] = id
	return id
}

func (f *prFixture) edge(from, to, typ string) {
	if _, err := f.st.UpsertEdge(store.EdgeRow{EdgeKey: from + "->" + to + ":" + typ, FromNodeID: f.ids[from], ToNodeID: f.ids[to],
		FromNodeKey: from, ToNodeKey: to, EdgeType: typ, DerivationKind: "hard", Active: true, Confidence: 0.9, Freshness: 1, TrustScore: 0.9,
		Metadata: "{}", LastSeenRevisionID: f.rev}); err != nil {
		f.t.Fatal(err)
	}
}

func drawn(v *View) (cards []VNode) {
	for _, n := range v.Nodes {
		if n.RenderMode != "hidden" {
			cards = append(cards, n)
		}
	}
	return cards
}

func hiddenCount(v *View, reason string) int {
	n := 0
	for _, h := range v.Hidden {
		if h.Reason == reason {
			n += h.Count
		}
	}
	return n
}

// Task 7: 27 packages on the fixture's C2 were 27 cards in a row.
func TestPostRules_PackagesHiddenOnC2(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:controller:d:api/src/c", "code", "controller", "c", "api/src/c.ts")
	for i := 0; i < 27; i++ {
		f.node(fmt.Sprintf("code:package:d:npm:pkg-%02d", i), "code", "package", fmt.Sprintf("pkg-%02d", i), "")
		f.edge("service:service:d:api", fmt.Sprintf("code:package:d:npm:pkg-%02d", i), "DEPENDS_ON")
	}
	for _, preset := range []string{"c1", "c2", "c3", "services", "api"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range drawn(v) {
			if n.Type == "package" {
				t.Errorf("%s draws package %s (%s)", preset, n.Name, n.RenderMode)
			}
		}
	}
}

// Task 7: collapsed_group with no frame is hidden with a reason, not drawn.
func TestPostRules_CollapsedGroupWithoutFrameHidden(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:controller:d:api/src/c", "code", "controller", "c", "api/src/c.ts")
	f.node("code:module:d:lib/shared", "code", "module", "shared", "lib/shared.ts")
	v, err := BuildPreset(f.st, "c3", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range v.Nodes {
		if n.Key == "code:module:d:lib/shared" && (n.RenderMode != "hidden" || (n.SalienceReason != reasonNoFrame && n.SalienceReason != "hierarchy")) {
			t.Errorf("frame-less module: %+v", n)
		}
	}
}

// Task 8: C2 draws service conversations, not injections, and a provider
// no service owns is not a container.
func TestEdgeClasses_SyncExcludesInjects(t *testing.T) {
	kinds := expandEdgeKinds([]string{"sync"})
	if kinds["INJECTS"] {
		t.Error("sync must not include INJECTS")
	}
	if !kinds["CALLS_SERVICE"] || !kinds["CALLS_ENDPOINT"] {
		t.Error("sync must include CALLS_SERVICE and CALLS_ENDPOINT")
	}
	if !expandEdgeKinds([]string{"internal"})["INJECTS"] {
		t.Error("internal must include INJECTS")
	}
}

func TestC2_UnownedProviderHidden(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:controller:d:api/src/c", "code", "controller", "c", "api/src/c.ts")
	f.node("code:provider:d:stray", "code", "provider", "stray", "")
	f.node("code:provider:d:api/src/s", "code", "provider", "s", "api/src/s.ts")
	f.edge("code:controller:d:api/src/c", "code:provider:d:api/src/s", "INJECTS")
	f.edge("code:provider:d:api/src/s", "code:provider:d:stray", "INJECTS")
	c2, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range drawn(c2) {
		if n.Key == "code:provider:d:stray" {
			t.Errorf("c2 draws the unowned provider: %+v", n)
		}
	}
	if hiddenCount(c2, reasonUnowned) != 1 {
		t.Errorf("hidden summary = %+v, want 1 unowned", c2.Hidden)
	}
	for _, e := range c2.Edges {
		if e.Kind == "INJECTS" {
			t.Errorf("c2 draws an injects arrow: %+v", e)
		}
	}
	c3, err := BuildPreset(f.st, "c3", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, n := range drawn(c3) {
		seen = seen || n.Key == "code:provider:d:stray"
	}
	if !seen {
		t.Error("c3 must still draw the unowned provider")
	}
}

// Task 9: the budget demotes the least salient cards first, never frames,
// never what the reader asked for; and it says so.
func TestBudget_DemotesLowestTierFirst(t *testing.T) {
	f := newPRFixture(t)
	for s := 0; s < 5; s++ {
		svc := fmt.Sprintf("service:service:d:svc-%d", s)
		f.node(svc, "service", "service", fmt.Sprintf("svc-%d", s), fmt.Sprintf("svc-%d/package.json", s))
		for i := 0; i < 20; i++ {
			k := fmt.Sprintf("code:provider:d:svc-%d/src/p%02d", s, i)
			f.node(k, "code", "provider", fmt.Sprintf("p%d-%02d", s, i), fmt.Sprintf("svc-%d/src/p%02d.ts", s, i))
			if i > 0 {
				f.edge(fmt.Sprintf("code:provider:d:svc-%d/src/p00", s), k, "INJECTS")
			}
		}
	}
	v, err := BuildPreset(f.st, "c3", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	cards := drawn(v)
	if len(cards) > PresetBudget("c3") {
		t.Errorf("c3 draws %d cards, budget %d", len(cards), PresetBudget("c3"))
	}
	if hiddenCount(v, reasonBudget) != 100-len(cards) {
		t.Errorf("hidden by budget = %d, want %d; hidden=%+v", hiddenCount(v, reasonBudget), 100-len(cards), v.Hidden)
	}
	// The hubs (p00 of every service, degree 19) survive; leaves go first.
	for s := 0; s < 5; s++ {
		found := false
		for _, n := range cards {
			found = found || n.Key == fmt.Sprintf("code:provider:d:svc-%d/src/p00", s)
		}
		if !found {
			t.Errorf("hub of svc-%d demoted before its leaves", s)
		}
	}
	noted := false
	for _, n := range v.Notes {
		noted = noted || strings.HasPrefix(n, "readability budget:")
	}
	if !noted {
		t.Errorf("no budget note: %v", v.Notes)
	}
	if len(v.Groups) != 5 {
		t.Errorf("frames must survive the budget: %d", len(v.Groups))
	}
	// Deterministic: the same view twice.
	v2, _ := BuildPreset(f.st, "c3", "d", "")
	if RenderText(v) != RenderText(v2) {
		t.Error("budget demotion is not deterministic")
	}
}

func TestBudget_FramesNeverDemoted(t *testing.T) {
	f := newPRFixture(t)
	for s := 0; s < 60; s++ {
		svc := fmt.Sprintf("service:service:d:svc-%02d", s)
		f.node(svc, "service", "service", fmt.Sprintf("svc-%02d", s), fmt.Sprintf("svc-%02d/package.json", s))
		c := fmt.Sprintf("code:controller:d:svc-%02d/src/c", s)
		f.node(c, "code", "controller", "c", fmt.Sprintf("svc-%02d/src/c.ts", s))
		if s > 0 {
			f.edge(c, "service:service:d:svc-00", "CALLS_SERVICE")
		}
	}
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Groups) != 60 {
		t.Errorf("collapsed frames demoted: %d of 60 left", len(v.Groups))
	}
	if hiddenCount(v, reasonBudget) != 0 {
		t.Errorf("nothing to demote on an all-frames view, got %d", hiddenCount(v, reasonBudget))
	}
}

func TestBudget_PinnedAndPathNodesKept(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	for i := 0; i < 80; i++ {
		k := fmt.Sprintf("code:provider:d:svc/src/p%02d", i)
		f.node(k, "code", "provider", fmt.Sprintf("p%02d", i), fmt.Sprintf("svc/src/p%02d.ts", i))
	}
	pinKey := "code:provider:d:svc/src/p79" // a leaf: first to go without the pin
	spec := PresetSpec("c3", "d", "")
	spec.Pin = []string{pinKey}
	v, err := BuildView(f.st, spec)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, n := range drawn(v) {
		kept = kept || n.Key == pinKey
	}
	if !kept {
		t.Error("pinned node demoted by the budget")
	}
}

func (f *prFixture) edgeID(key string) int64 {
	e, err := f.st.GetEdgeByKey(key)
	if err != nil || e == nil {
		f.t.Fatalf("edge %s: %v", key, err)
	}
	return e.EdgeID
}

// An api or data lens on a graph without endpoints or models must say so,
// not hand the reader a blank canvas (found by the diagrams audit).
func TestEmptyLens_SaysWhatIsMissing(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:provider:d:api/src/s", "code", "provider", "s", "api/src/s.ts")
	for preset, want := range map[string]string{"api": "endpoints", "data": "data models"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], want) {
			t.Errorf("%s notes = %v, want one naming %q", preset, v.Notes, want)
		}
	}
}

func TestPostRules_DeclaredProductHiddenOffC1(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("code:controller:d:api/src/c", "code", "controller", "c", "api/src/c.ts")
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	f.nodeMeta("ui:actor:d:buyer", "ui", "actor", "Buyer", "", `{"declared_by":"manifest","product":"shop"}`)
	for _, preset := range []string{"c2", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, n := range v.Nodes {
			if n.Layer == "ui" {
				found++
				if n.RenderMode != "hidden" || n.SalienceReason != "declared" {
					t.Errorf("%s: %s render=%s reason=%s", preset, n.Key, n.RenderMode, n.SalienceReason)
				}
			}
		}
		if found != 2 || hiddenCount(v, "declared") != 2 {
			t.Errorf("%s: ui nodes=%d hidden=%+v", preset, found, v.Hidden)
		}
	}
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if hiddenCount(v, "declared") != 0 {
		t.Errorf("c1 hides by the declared rule: %+v", v.Hidden)
	}
}

func TestPostRules_SurfaceProductStaysOnC2(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "",
		`{"declared_by":"manifest","kind":"product","address":"shop.example"}`)
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if hiddenCount(v, "declared") != 0 {
		t.Errorf("shared surface+manifest product hidden by the declared rule: %+v", v.Hidden)
	}
	for _, n := range v.Nodes {
		if n.Key == "ui:product:d:shop" && n.SalienceReason == "declared" {
			t.Errorf("node reason = declared")
		}
	}

	g := newPRFixture(t)
	g.node("service:service:d:api", "service", "service", "api", "api/package.json")
	g.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	v, err = BuildPreset(g.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if hiddenCount(v, "declared") != 1 {
		t.Errorf("declared-only product not hidden: %+v", v.Hidden)
	}
}

func TestPostRules_DeclaredRuleKeepsSubjects(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.nodeMeta("ui:actor:d:buyer", "ui", "actor", "Buyer", "", `{"declared_by":"manifest","product":"shop"}`)
	f.edge("service:service:d:api", "ui:actor:d:buyer", "DEPENDS_ON")
	v, err := BuildPreset(f.st, "impact", "d", "ui:actor:d:buyer")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range v.Nodes {
		if n.Key == "ui:actor:d:buyer" {
			found = true
			if n.RenderMode == "hidden" {
				t.Errorf("impact subject hidden: reason=%s", n.SalienceReason)
			}
		}
	}
	if !found {
		t.Fatalf("subject not in view: %+v", v.Nodes)
	}
}

func (f *prFixture) classedTopic(key, name, class string) {
	id := f.nodeMeta(key, "contract", "topic", name, "", "{}")
	if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: id, SourceKind: "file", FilePath: "api/src/x.ts", LineStart: 1,
		ExtractorID: "ts", ExtractorVersion: "1", Confidence: 0.9, EvidenceStatus: "valid", EvidencePolarity: "positive", Metadata: "{}"}); err != nil {
		f.t.Fatal(err)
	}
	for _, svc := range []string{"service:service:d:api", "service:service:d:web"} {
		meta := "{}"
		if class != "" {
			meta = `{"channel_class":"` + class + `"}`
		}
		if _, err := f.st.UpsertEdge(store.EdgeRow{EdgeKey: svc + "->" + key + ":PUBLISHES_TOPIC", FromNodeID: f.ids[svc], ToNodeID: f.ids[key],
			FromNodeKey: svc, ToNodeKey: key, EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true, Confidence: 0.9, Freshness: 1, TrustScore: 0.9,
			Metadata: meta, LastSeenRevisionID: f.rev}); err != nil {
			f.t.Fatal(err)
		}
	}
}

func channelFixture(t *testing.T, classes map[string]string) *prFixture {
	f := newPRFixture(t)
	f.node("service:service:d:api", "service", "service", "api", "api/package.json")
	f.node("service:service:d:web", "service", "service", "web", "web/package.json")
	f.node("infra:broker:d:kafka", "infra", "broker", "kafka", "")
	for name, c := range classes {
		f.classedTopic("contract:topic:d:"+name, name, c)
	}
	return f
}

func nodeNamed(v *View, name string) *VNode {
	for i := range v.Nodes {
		if v.Nodes[i].Name == name {
			return &v.Nodes[i]
		}
	}
	return nil
}

func TestPostRules_LocalEventHiddenOnC2(t *testing.T) {
	f := channelFixture(t, map[string]string{"message": "local", "orders": "broker"})
	c2, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if n := nodeNamed(c2, "message"); n == nil || n.RenderMode != "hidden" || n.SalienceReason != "local event" {
		t.Fatalf("c2 message: %+v", n)
	}
	if n := nodeNamed(c2, "orders"); n == nil || n.RenderMode == "hidden" {
		t.Fatalf("c2 orders must be drawn: %+v", n)
	}
	c3, err := BuildPreset(f.st, "c3", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if n := nodeNamed(c3, "message"); n == nil || n.RenderMode == "hidden" {
		t.Fatalf("c3 message must be drawn: %+v", n)
	}
}

func TestPostRules_UnknownChannelDrawnWithSignal(t *testing.T) {
	f := channelFixture(t, map[string]string{"close": "unknown", "orders": "broker"})
	c2, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	n := nodeNamed(c2, "close")
	if n == nil || n.RenderMode == "hidden" {
		t.Fatalf("unknown channel must be drawn: %+v", n)
	}
	if n.Signal != "transport unknown" {
		t.Errorf("signal %q", n.Signal)
	}
	if n.Group == "infra:broker:d:kafka" {
		t.Errorf("unknown channel inside the broker frame")
	}
	if o := nodeNamed(c2, "orders"); o == nil || o.Group != "infra:broker:d:kafka" || o.Signal != "" {
		t.Errorf("broker topic keeps its frame: %+v", o)
	}
}

// A graph scanned before channel classes existed keeps today's rendering.
func TestPostRules_ClasslessGraphUnchanged(t *testing.T) {
	f := channelFixture(t, map[string]string{"orders": ""})
	c2, _ := BuildPreset(f.st, "c2", "d", "")
	if o := nodeNamed(c2, "orders"); o == nil || o.Group != "infra:broker:d:kafka" || o.Signal != "" || o.RenderMode == "hidden" {
		t.Errorf("classless topic changed: %+v", o)
	}
}

// two old classless edges plus one newly classed edge: the topic is not fully rescanned
func mixedFixture(t *testing.T, class string) *prFixture {
	f := channelFixture(t, map[string]string{"orders": ""})
	f.node("service:service:d:third", "service", "service", "third", "third/package.json")
	if _, err := f.st.UpsertEdge(store.EdgeRow{EdgeKey: "service:service:d:third->contract:topic:d:orders:CONSUMES_TOPIC", FromNodeID: f.ids["service:service:d:third"], ToNodeID: f.ids["contract:topic:d:orders"],
		FromNodeKey: "service:service:d:third", ToNodeKey: "contract:topic:d:orders", EdgeType: "CONSUMES_TOPIC", DerivationKind: "hard", Active: true, Confidence: 0.9, Freshness: 1, TrustScore: 0.9,
		Metadata: `{"channel_class":"` + class + `"}`, LastSeenRevisionID: f.rev}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPostRules_MixedClasslessAndUnknownKeepsOldRendering(t *testing.T) {
	f := mixedFixture(t, "unknown")
	c2, _ := BuildPreset(f.st, "c2", "d", "")
	if o := nodeNamed(c2, "orders"); o == nil || o.Group != "infra:broker:d:kafka" || o.Signal != "" || o.ChannelClass != "" {
		t.Errorf("%+v", o)
	}
}

func TestPostRules_MixedClasslessAndLocalIsNotHidden(t *testing.T) {
	f := mixedFixture(t, "local")
	c2, _ := BuildPreset(f.st, "c2", "d", "")
	if o := nodeNamed(c2, "orders"); o == nil || o.RenderMode == "hidden" {
		t.Errorf("%+v", o)
	}
}

// ---- Task 14: the budget demotes the doubtful first ----

// buildBudget builds a preset view with the card budget set through the spec.
func buildBudget(t *testing.T, f *prFixture, preset string, budget int) *View {
	t.Helper()
	spec := PresetSpec(preset, "d", "")
	spec.Layout.Budget = budget
	v, err := BuildView(f.st, spec)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// proven gives a node one valid evidence row, so its card carries no signal.
func (f *prFixture) proven(key string) {
	f.t.Helper()
	if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: f.ids[key], SourceKind: "file", FilePath: "x.ts", LineStart: 1,
		ExtractorID: "ts", ExtractorVersion: "1", Confidence: 0.9, EvidenceStatus: "valid", EvidencePolarity: "positive", Metadata: "{}"}); err != nil {
		f.t.Fatal(err)
	}
}

func drawnNames(v *View) map[string]bool {
	m := map[string]bool{}
	for _, n := range drawn(v) {
		m[n.Name] = true
	}
	return m
}

func TestBudget_SignalledCardsGoFirst(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	for i := 0; i < 6; i++ {
		k := fmt.Sprintf("code:provider:d:svc/src/p%d", i)
		f.node(k, "code", "provider", fmt.Sprintf("p%d", i), fmt.Sprintf("svc/src/p%d.ts", i))
		if i < 3 { // p0..p2 proven; p3..p5 carry "no evidence"
			f.proven(k)
		}
	}
	v := buildBudget(t, f, "c3", 3)
	got := drawnNames(v)
	for _, n := range []string{"p0", "p1", "p2"} {
		if !got[n] {
			t.Errorf("proven card %s demoted before a signalled one; drawn=%v", n, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("drawn %d, want 3: %v", len(got), got)
	}
}

func TestBudget_VendorsOutliveUnresolved(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	// Keys chosen so the plain key order would demote stripe first.
	for _, e := range []struct{ key, name string }{
		{"service:external_system:d:z-stripe", "api.stripe.com"},
		{"service:external_system:d:a-connection", "connection"},
		{"service:external_system:d:b-payment", "payment"},
	} {
		f.node(e.key, "service", "external_system", e.name, "")
		f.proven(e.key)
		f.edge("service:service:d:svc", e.key, "CALLS_SERVICE")
	}
	v := buildBudget(t, f, "c2", 2)
	if got := drawnNames(v); !got["api.stripe.com"] {
		t.Errorf("vendor demoted before unresolved names; drawn=%v hidden=%+v", got, v.Hidden)
	}
}

func TestBudget_HiddenLineNamesDemotedAndCountsSignals(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("code:provider:d:svc/src/p%02d", i)
		f.node(k, "code", "provider", fmt.Sprintf("p%02d", i), fmt.Sprintf("svc/src/p%02d.ts", i))
		if i < 5 {
			f.proven(k)
		}
	}
	v := buildBudget(t, f, "c3", 5)
	var h HiddenEntry
	for _, e := range v.Hidden {
		if e.Reason == reasonBudget {
			h = e
		}
	}
	if h.Count != 15 || h.Signalled != 15 || len(h.Names) != 8 || h.More != 7 {
		t.Fatalf("budget entry = %+v", h)
	}
	want := "15 provider — budget (15 with a signal): p19, p18, p17, p16, p15, p14, p13, p12, … +7"
	if !strings.Contains(RenderText(v), want) {
		t.Errorf("text lacks %q:\n%s", want, RenderText(v))
	}
	if !strings.Contains(RenderMermaid(v), "budget (15 with a signal): p19") {
		t.Errorf("mermaid disagrees with text")
	}
}

func TestBudget_DoesNotChangeQuality(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	for i := 0; i < 12; i++ {
		k := fmt.Sprintf("code:provider:d:svc/src/p%02d", i)
		f.node(k, "code", "provider", fmt.Sprintf("p%02d", i), fmt.Sprintf("svc/src/p%02d.ts", i))
		if i > 0 {
			f.edge("code:provider:d:svc/src/p00", k, "INJECTS")
		}
	}
	var qs []FactQuality
	for _, b := range []int{5, 500} {
		v := buildBudget(t, f, "c3", b)
		if b == 5 && hiddenCount(v, reasonBudget) == 0 {
			t.Fatal("budget 5 hid nothing; the test proves nothing")
		}
		qs = append(qs, v.Quality)
	}
	if qs[0] != qs[1] {
		t.Errorf("quality moved with the budget: %+v vs %+v", qs[0], qs[1])
	}
}

// Declared externals (no rows) are not doubtful: Stripe outlives two
// unresolved names that each carry one valid row.
func TestBudget_DeclaredVendorIsNotDemotedAsDoubt(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:svc", "service", "service", "svc", "svc/package.json")
	for _, e := range []struct {
		key, name string
		rows      bool
	}{
		{"service:external_system:d:z-stripe", "api.stripe.com", false},
		{"service:external_system:d:a-connection", "connection", true},
		{"service:external_system:d:b-payment", "payment", true},
	} {
		f.node(e.key, "service", "external_system", e.name, "")
		if e.rows {
			f.proven(e.key)
		}
		f.edge("service:service:d:svc", e.key, "CALLS_SERVICE")
	}
	v := buildBudget(t, f, "c2", 2)
	if got := drawnNames(v); !got["api.stripe.com"] {
		t.Errorf("declared vendor demoted; drawn=%v hidden=%+v", got, v.Hidden)
	}
	for _, h := range v.Hidden {
		if h.Reason == reasonBudget && h.Signalled != 0 {
			t.Errorf("declared counted as a signal: %+v", h)
		}
	}
}

// Same tier, no doubt: a non-external card with three arrows loses to a
// vendor or an outside-the-fleet service with one, and beats an unresolved
// name (budget keeps one card).
func TestBudget_ClassOrderAroundPlainCards(t *testing.T) {
	for _, c := range []struct{ name, keep string }{
		{"api.stripe.com", "api.stripe.com"}, // vendor beats plain
		{"legacy.vendor-x.com", "plain"},     // plain beats unresolved
		{"connection", "connection"},         // outside the fleet beats plain
	} {
		v := &View{
			Nodes: []VNode{
				{Key: "k:ext", Name: c.name, Type: "external_system", Tier: "primary", RenderMode: "box", Confidence: 0.9, Trust: 0.9, EvidenceCount: 1},
				{Key: "k:plain", Name: "plain", Type: "provider", Layer: "code", Tier: "primary", RenderMode: "box", Confidence: 0.9, Trust: 0.9, EvidenceCount: 1},
			},
			Edges: []VEdge{{From: "k:ext", To: "x1"}, {From: "k:plain", To: "x1"}, {From: "k:plain", To: "x2"}, {From: "k:plain", To: "x3"}},
		}
		applyBudget(v, "c2", nil, manifestkind.ExternalOpts{}, 1)
		got := drawnNames(v)
		if len(got) != 1 || !got[c.keep] {
			t.Errorf("%s: drawn=%v, want only %s", c.name, got, c.keep)
		}
	}
}

func TestC2_NoiseExternalHidden(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.node("service:external_system:d:NotifyClient", "service", "external_system", "NotifyClient", "")
	f.node("service:external_system:d:api.stripe.com", "service", "external_system", "api.stripe.com", "")
	f.edge("service:service:d:a", "service:external_system:d:NotifyClient", "CALLS_SERVICE")
	f.edge("service:service:d:a", "service:external_system:d:api.stripe.com", "CALLS_SERVICE")
	for _, preset := range []string{"c2", "services"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		n := nodeNamed(v, "NotifyClient")
		if n == nil || (n.RenderMode != "hidden" || n.SalienceReason != "noise:identifier") {
			t.Errorf("%s: noise external must be hidden as noise:identifier: %+v", preset, n)
		}
		if s := nodeNamed(v, "api.stripe.com"); s != nil && s.RenderMode == "hidden" {
			t.Errorf("%s: a real vendor must stay drawn: %+v", preset, s)
		}
		for _, e := range v.Edges {
			if strings.Contains(e.To, "NotifyClient") || strings.Contains(e.From, "NotifyClient") {
				t.Errorf("%s: arrow into hidden noise: %+v", preset, e)
			}
		}
	}
}

// Transport is printed on the arrow only when the graph states it.
func TestArrowTransport_OnlyWhenStated(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:provider:d:a/src/p", "code", "provider", "P", "a/src/p.ts")
	f.nodeMeta("contract:topic:d:viaedge", "contract", "topic", "viaedge", "", `{}`)
	f.nodeMeta("contract:topic:d:vianode", "contract", "topic", "vianode", "", `{"transport":"nats"}`)
	f.nodeMeta("contract:topic:d:bare", "contract", "topic", "bare", "", `{}`)
	for _, tp := range []string{"viaedge", "vianode", "bare"} {
		meta := "{}"
		if tp == "viaedge" {
			meta = `{"transport":"nats"}`
		}
		key := "code:provider:d:a/src/p->contract:topic:d:" + tp + ":PUBLISHES_TOPIC"
		if _, err := f.st.UpsertEdge(store.EdgeRow{EdgeKey: key, FromNodeID: f.ids["code:provider:d:a/src/p"], ToNodeID: f.ids["contract:topic:d:"+tp],
			FromNodeKey: "code:provider:d:a/src/p", ToNodeKey: "contract:topic:d:" + tp, EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true,
			Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: meta, LastSeenRevisionID: f.rev}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := BuildPreset(f.st, "c3", "d", "a")
	if err != nil {
		t.Fatal(err)
	}
	out := RenderText(v)
	for tp, want := range map[string]string{"viaedge": "P → viaedge: pub (nats)", "vianode": "P → vianode: pub (nats)", "bare": "P → bare: pub"} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "P → "+tp+": pub") {
				found = true
				if tp == "bare" && strings.Contains(line, "(") && strings.Contains(line, "pub (") {
					t.Errorf("bare topic must print no transport: %q", line)
				}
				if !strings.Contains(line, want) {
					t.Errorf("%s: line %q want %q", tp, line, want)
				}
			}
		}
		if !found {
			t.Errorf("%s: no arrow line in:\n%s", tp, out)
		}
	}
}
