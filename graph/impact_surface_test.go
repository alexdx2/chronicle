package graph

import (
	"fmt"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/store"
)

// buildBigImpact: one service called by n controllers, each exposing one
// endpoint; every tenth also publishes a topic. Written straight through the
// store, in one transaction, so building it is not what the test measures.
func buildBigImpact(t testing.TB, g *Graph, revID int64, n int) string {
	t.Helper()
	domain := "big"
	g.store.SetJournaling(false) // building a few thousand rows is not what is measured
	svcKey := "service:service:big:core"
	err := g.store.WithTx(func(tx *store.Store) error {
		svcID, err := tx.UpsertNode(store.NodeRow{NodeKey: svcKey, Layer: "service", NodeType: "service", DomainKey: domain, Name: "core", Status: "active", LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
		if err != nil {
			return err
		}
		edge := func(fromID, toID int64, fromKey, toKey, typ string) error {
			_, err := tx.UpsertEdge(store.EdgeRow{EdgeKey: fromKey + "->" + toKey + ":" + typ, FromNodeID: fromID, ToNodeID: toID, FromNodeKey: fromKey, ToNodeKey: toKey,
				EdgeType: typ, DerivationKind: "hard", Active: true, LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 0.9, Metadata: "{}"})
			return err
		}
		for i := 0; i < n; i++ {
			ck := fmt.Sprintf("code:controller:big:c%d", i)
			cid, err := tx.UpsertNode(store.NodeRow{NodeKey: ck, Layer: "code", NodeType: "controller", DomainKey: domain, Name: fmt.Sprintf("C%d", i), Status: "active", LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
			if err != nil {
				return err
			}
			if err := edge(cid, svcID, ck, svcKey, "CALLS_SERVICE"); err != nil {
				return err
			}
			ek := fmt.Sprintf("contract:endpoint:big:get:/e%d", i)
			eid, err := tx.UpsertNode(store.NodeRow{NodeKey: ek, Layer: "contract", NodeType: "endpoint", DomainKey: domain, Name: fmt.Sprintf("GET /e%d", i), Status: "active", LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
			if err != nil {
				return err
			}
			if err := edge(cid, eid, ck, ek, "EXPOSES_ENDPOINT"); err != nil {
				return err
			}
			if i%10 == 0 {
				tk := fmt.Sprintf("contract:topic:big:t%d", i)
				tid, err := tx.UpsertNode(store.NodeRow{NodeKey: tk, Layer: "contract", NodeType: "topic", DomainKey: domain, Name: fmt.Sprintf("t%d", i), Status: "active", LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
				if err != nil {
					return err
				}
				if err := edge(cid, tid, ck, tk, "PUBLISHES_TOPIC"); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return svcKey
}

// The affected surface covers every impacted node, also past top_k, and a
// few thousand impacted nodes do not make it slow (it asks the store a fixed
// number of times, not twice per node).
func TestImpact_AffectedSurfaceOverAllImpactsIsBatched(t *testing.T) {
	g, revID := setupFlowTestGraph(t)
	const n = 3000
	svc := buildBigImpact(t, g, revID, n)

	start := time.Now()
	res, err := g.QueryImpact(svc, ImpactOptions{MaxDepth: 1, TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if res.TotalImpacted != n || len(res.Impacts) != 5 || !res.Truncated {
		t.Fatalf("total=%d returned=%d truncated=%v", res.TotalImpacted, len(res.Impacts), res.Truncated)
	}
	if len(res.AffectedSurface.Endpoints) != n || len(res.AffectedSurface.Topics) != n/10 {
		t.Fatalf("surface must cover all %d impacted nodes: endpoints=%d topics=%d", n, len(res.AffectedSurface.Endpoints), len(res.AffectedSurface.Topics))
	}
	for _, e := range res.AffectedSurface.Endpoints[:3] {
		if e.Name == "" || e.ExposedBy == "" || e.NodeKey == "" {
			t.Fatalf("incomplete surface entry %+v", e)
		}
	}
	t.Logf("QueryImpact over %d impacted nodes (top_k 5): %v", n, elapsed)

	surfaceStart := time.Now()
	ids := map[string]int64{}
	all, err := g.QueryImpact(svc, ImpactOptions{MaxDepth: 1, TopK: -1})
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range all.Impacts {
		nd, _ := g.store.GetNodeByKey(im.NodeKey)
		ids[im.NodeKey] = nd.NodeID
	}
	sv, _ := g.store.GetNodeByKey(svc)
	idsDone := time.Now()
	s2, err := g.collectAffectedSurface(sv.NodeID, all.Impacts, ids)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("collectAffectedSurface alone over %d impacts: %v (id lookup for the test: %v)", n, time.Since(idsDone), idsDone.Sub(surfaceStart))
	batched := time.Since(idsDone)
	if len(s2.Endpoints) != n {
		t.Fatalf("endpoints = %d", len(s2.Endpoints))
	}
	oldStart := time.Now()
	ref := g.collectAffectedSurfacePerNode(sv.NodeID, all.Impacts)
	perNode := time.Since(oldStart)
	t.Logf("same surface with two point queries per node: %v (batched: %v)", perNode, batched)
	got, want := surfaceSet(s2), surfaceSet(ref)
	if len(got) != len(want) {
		t.Fatalf("surface differs from the per-node reference: %d vs %d entries", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("surface entry %q: batched %q, reference %q", k, got[k], v)
		}
	}
	if batched > 2*time.Second || batched*2 > perNode {
		t.Fatalf("surface over %d impacts took %v batched vs %v per node: it is not batched", n, batched, perNode)
	}
}

// collectAffectedSurfacePerNode is the previous implementation: two point
// queries per impacted node. It is the reference the batched one must agree
// with, and the baseline of the timing.
func (g *Graph) collectAffectedSurfacePerNode(changedNodeID int64, impacts []ImpactEntry) AffectedSurface {
	impactedIDs := map[int64]string{changedNodeID: "(changed)"}
	for _, imp := range impacts {
		if node, err := g.store.GetNodeByKey(imp.NodeKey); err == nil {
			impactedIDs[node.NodeID] = imp.NodeKey
		}
	}
	seen := map[string]bool{}
	var endpoints, topics []SurfaceEntry
	active := true
	for nodeID, nodeKey := range impactedIDs {
		edges, err := g.store.ListEdges(store.EdgeFilter{FromNodeID: nodeID, Active: &active})
		if err != nil {
			continue
		}
		for _, e := range edges {
			category, ok := surfaceEdgeTypes[e.EdgeType]
			if !ok || !IsRuntimeDep(e) {
				continue
			}
			target, err := g.store.GetNodeByID(e.ToNodeID)
			if err != nil || seen[target.NodeKey] {
				continue
			}
			seen[target.NodeKey] = true
			entry := SurfaceEntry{NodeKey: target.NodeKey, Name: target.Name, ExposedBy: nodeKey}
			if category == "endpoints" {
				endpoints = append(endpoints, entry)
			} else {
				topics = append(topics, entry)
			}
		}
	}
	return AffectedSurface{Endpoints: endpoints, Topics: topics}
}

func surfaceSet(s AffectedSurface) map[string]string {
	out := map[string]string{}
	for _, e := range s.Endpoints {
		out["endpoint "+e.NodeKey] = e.Name + "|" + e.ExposedBy
	}
	for _, e := range s.Topics {
		out["topic "+e.NodeKey] = e.Name + "|" + e.ExposedBy
	}
	return out
}

func TestClampTopK(t *testing.T) {
	for in, want := range map[int]int{-1: DefaultImpactTopK, -1000: DefaultImpactTopK, 0: DefaultImpactTopK, 1: 1, 50: 50, MaxImpactTopK: MaxImpactTopK, MaxImpactTopK + 1: MaxImpactTopK, 1 << 30: MaxImpactTopK} {
		if got := ClampTopK(in); got != want {
			t.Errorf("ClampTopK(%d) = %d, want %d", in, got, want)
		}
	}
}

func BenchmarkImpact_AffectedSurface3000(b *testing.B) {
	g := setupGraphDefaults(b)
	revID := makeRevision(b, g)
	svc := buildBigImpact(b, g, revID, 3000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := g.QueryImpact(svc, ImpactOptions{MaxDepth: 1, TopK: 5}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestImpactSurfaceReturnsStoreFailure(t *testing.T) {
	g, _ := setupFlowTestGraph(t)
	if err := g.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.collectAffectedSurface(1, nil, nil); err == nil {
		t.Fatal("closed database produced an empty successful surface")
	}
}
