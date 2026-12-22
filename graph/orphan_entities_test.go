package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func orphanNodeStatus(t *testing.T, s *store.Store, keyPart string) string {
	t.Helper()
	nodes, err := s.ListNodes(store.NodeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == keyPart || n.NodeKey == keyPart {
			return n.Status
		}
	}
	t.Fatalf("no node %q", keyPart)
	return ""
}

// The last evidence-backed edge of an endpoint goes inactive (the controller no
// longer declares the route): the node stayed active on its file-less creation
// row, with the flow it triggered.
func TestOrphanEndpointGoesWithItsFlow(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	const file = "svc/orders.controller.ts"
	facts := `[{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller","confidence":0.95}]`
	g.SaveFileExtraction(rev, "testapp", file, "extracted", "controller", facts, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if err := g.DeriveFlows("testapp", rev); err != nil {
		t.Fatal(err)
	}
	ep := "contract:endpoint:testapp:get:/orders"
	if orphanNodeStatus(t, s, ep) != "active" {
		t.Fatal("seed: endpoint not active")
	}
	if edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "TRIGGERS_FLOW"}); len(edges) != 1 || !edges[0].Active {
		t.Fatalf("seed: derived flow missing: %+v", edges)
	}
	// The reading no longer states the route: the file's rows are superseded and the edge
	// recomputes inactive. No file was "re-read" through RetireUnbackedByFiles, so
	// nothing walks to the endpoint node: its creation row keeps it active.
	edge := ""
	if edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"}); len(edges) == 1 {
		edge = edges[0].EdgeKey
		evs, _ := s.ListEvidenceByEdge(edges[0].EdgeID)
		for _, ev := range evs {
			if ev.FilePath == file {
				if _, err := s.SupersedeEvidenceNotIn(file, ev.ExtractorID, nil, rev); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := g.RecalculateEdgeTrust(edges[0].EdgeID); err != nil {
			t.Fatal(err)
		}
	}
	if e, _ := s.GetEdgeByKey(edge); e == nil || e.Active {
		t.Fatalf("seed: the edge stays active: %+v", e)
	}
	if got := orphanNodeStatus(t, s, ep); got != "active" {
		t.Fatalf("seed: the endpoint is %s without the orphan pass: the shape is not the one measured", got)
	}
	if err := g.retireOrphanReferencedEntities("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, ep); got != "stale" {
		t.Fatalf("endpoint status = %s, want stale", got)
	}
	flows, _ := s.ListNodes(store.NodeFilter{NodeType: "use_case"})
	for _, f := range flows {
		if f.Status == "active" {
			t.Errorf("flow %s stays active after its endpoint went", f.NodeKey)
		}
	}
	wantLedger(t, g, CodeOrphanReferenced, OutcomeDropped, "")
	// A second run changes nothing and revives nothing.
	if err := g.retireOrphanReferencedEntities("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, ep); got != "stale" {
		t.Fatalf("after a second resolve: %s, want stale", got)
	}
}

func orphanEdgeOff(t *testing.T, g *Graph, s *store.Store, edgeType, file string, rev int64) {
	t.Helper()
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: edgeType})
	if len(edges) != 1 {
		t.Fatalf("%s edges: %+v", edgeType, edges)
	}
	evs, _ := s.ListEvidenceByEdge(edges[0].EdgeID)
	for _, ev := range evs {
		if ev.FilePath == file {
			if _, err := s.SupersedeEvidenceNotIn(file, ev.ExtractorID, nil, rev); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := g.RecalculateEdgeTrust(edges[0].EdgeID); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetEdgeByKey(edges[0].EdgeKey); e.Active {
		t.Fatalf("seed: %s stays active", edgeType)
	}
}

func TestOrphanTopicGoesAndAServedOneStays(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	const junk, real = "svc/notify.ts", "svc/billing.ts"
	g.SaveFileExtraction(rev, "testapp", junk, "extracted", "provider", `[{"kind":"produces","to":"junk-topic","transport":"kafka","from_type":"provider"}]`, "")
	g.SaveFileExtraction(rev, "testapp", real, "extracted", "provider", `[{"kind":"produces","to":"orders.created","transport":"kafka","from_type":"provider"},{"kind":"consumes","to":"orders.created","transport":"kafka","from_type":"provider"}]`, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	for _, e := range edges {
		if e.ToNodeKey == "contract:topic:testapp:junk-topic" {
			evs, _ := s.ListEvidenceByEdge(e.EdgeID)
			for _, ev := range evs {
				if _, err := s.SupersedeEvidenceNotIn(junk, ev.ExtractorID, nil, rev); err != nil {
					t.Fatal(err)
				}
			}
			if err := g.RecalculateEdgeTrust(e.EdgeID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := orphanNodeStatus(t, s, "contract:topic:testapp:junk-topic"); got != "active" {
		t.Fatalf("seed: junk topic is %s", got)
	}
	if err := g.retireOrphanReferencedEntities("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, "contract:topic:testapp:junk-topic"); got != "stale" {
		t.Fatalf("junk topic = %s, want stale", got)
	}
	if got := orphanNodeStatus(t, s, "contract:topic:testapp:orders-created"); got != "active" {
		t.Fatalf("a topic with evidenced edges = %s, want active", got)
	}
}

// A topic whose publisher is gone but that another file still consumes with evidence, and a topic with a row of its own that names a file
// (declared in a spec), stay.
func TestOrphanPassKeepsWhatIsStillBackedOrDeclared(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	g.SaveFileExtraction(rev, "testapp", "svc/a.ts", "extracted", "provider", `[{"kind":"produces","to":"shared","transport":"kafka","from_type":"provider"},{"kind":"produces","to":"in-spec","transport":"kafka","from_type":"provider"}]`, "")
	g.SaveFileExtraction(rev, "testapp", "svc/b.ts", "extracted", "provider", `[{"kind":"consumes","to":"shared","transport":"kafka","from_type":"provider"}]`, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	for _, e := range edges {
		evs, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			if _, err := s.SupersedeEvidenceNotIn("svc/a.ts", ev.ExtractorID, nil, rev); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.RecalculateEdgeTrust(e.EdgeID); err != nil {
			t.Fatal(err)
		}
	}
	spec, err := s.GetNodeByKey("contract:topic:testapp:in-spec")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvidence(store.EvidenceRow{
		TargetKind: "node", NodeID: spec.NodeID, SourceKind: "file", FilePath: "docs/asyncapi.yaml", LineStart: 3,
		ExtractorID: "asyncapi", ExtractorVersion: "1", Confidence: 0.9, EvidenceStatus: "valid",
		EvidencePolarity: "positive", ValidFromRevisionID: rev, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.retireOrphanReferencedEntities("testapp", rev); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"contract:topic:testapp:shared", "contract:topic:testapp:in-spec"} {
		if got := orphanNodeStatus(t, s, key); got != "active" {
			t.Errorf("%s = %s, want active", key, got)
		}
	}
}

// The plain refresh retires orphans too (the merge-request CI path).
func TestRefreshRetiresOrphanReferencedEntities(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	g.SaveFileExtraction(rev, "testapp", "svc/notify.ts", "extracted", "provider", `[{"kind":"produces","to":"junk-topic","transport":"kafka","from_type":"provider"}]`, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	orphanEdgeOff(t, g, s, "PUBLISHES_TOPIC", "svc/notify.ts", rev)
	if got := orphanNodeStatus(t, s, "contract:topic:testapp:junk-topic"); got != "active" {
		t.Fatalf("seed: %s", got)
	}
	if _, err := g.RefreshFromDiffAt("testapp", "sha-refresh", []string{"README.ts"}, nil, func(string) ([]byte, error) { return []byte("x"), nil }); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, "contract:topic:testapp:junk-topic"); got != "stale" {
		t.Fatalf("after refresh: %s, want stale", got)
	}
}

func TestOrphanPassKeepsUnrefutedStaleProducer(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	const file = "svc/parcel.ts"
	const topic = "contract:topic:testapp:parcel-events"
	g.SaveFileExtraction(rev, "testapp", file, "extracted", "provider", `[{"kind":"produces","to":"parcel-events","transport":"kafka","from_type":"provider"}]`, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{file}); err != nil {
		t.Fatal(err)
	}
	if err := g.retireOrphanReferencedEntities("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, topic); got != "active" {
		t.Errorf("topic backed by pending verification = %s, want active", got)
	}
	if rows := ledgerRowsOf(g, CodeOrphanReferenced); len(rows) != 0 {
		t.Errorf("recorded a drop for an active topic: %+v", rows)
	}
}

func TestResolveRetiresEndpointWithOnlyCreationEvidence(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	const file = "svc/parcel.controller.ts"
	const ep = "contract:endpoint:testapp:get:/parcels"
	g.SaveFileExtraction(rev, "testapp", file, "extracted", "controller", `[{"kind":"endpoint","method":"GET","target":"/parcels","from_type":"controller","confidence":0.95}]`, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	orphanEdgeOff(t, g, s, "EXPOSES_ENDPOINT", file, rev)
	if got := orphanNodeStatus(t, s, ep); got != "active" {
		t.Fatalf("seed endpoint = %s, want active", got)
	}
	next, err := s.CreateRevision("testapp", "", "no-route", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	g.SaveFileExtraction(next, "testapp", file, "extracted", "controller", "[]", "")
	if _, err := g.ResolveExtractions("testapp", next); err != nil {
		t.Fatal(err)
	}
	if got := orphanNodeStatus(t, s, ep); got != "stale" {
		t.Errorf("endpoint after resolve = %s, want stale", got)
	}
	if row := wantLedger(t, g, CodeOrphanReferenced, OutcomeDropped, ""); row.Result != ep {
		t.Errorf("orphan result = %q, want %q", row.Result, ep)
	}
}
