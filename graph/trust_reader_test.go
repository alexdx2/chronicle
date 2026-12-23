package graph

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// messyTrustGraph builds a graph whose evidence is in every state trust
// derivation distinguishes. The same seed gives the same graph.
func messyTrustGraph(t *testing.T, seed int64) *Graph {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(seed))
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	var rows []store.EvidenceRow
	evidence := func(kind string, id int64, i int) {
		for k := r.Intn(3); k > 0; k-- {
			e := store.EvidenceRow{
				TargetKind: kind, SourceKind: pick("ast", "file", "declared", "manual", "synthetic"),
				FilePath: fmt.Sprintf("f%d_%d.ts", i, k), LineStart: k,
				ExtractorID: pick("chronicle-scan", "chronicle:structural", "mcp:manual"), ExtractorVersion: "1",
				Confidence: 0.3 + r.Float64()*0.7, EvidenceStatus: pick("valid", "valid", "stale", "superseded", "invalidated", "revalidated"),
				EvidencePolarity:   pick("positive", "positive", "positive", "negative"),
				VerificationStatus: pick("unverified", "verified", "rejected"),
			}
			if kind == "node" {
				e.NodeID = id
			} else {
				e.EdgeID = id
			}
			rows = append(rows, e)
		}
	}
	const n = 80
	ids := make([]int64, n)
	for i := range ids {
		ids[i], err = s.UpsertNode(store.NodeRow{
			NodeKey: fmt.Sprintf("code:module:d:n%02d", i), Layer: "code", NodeType: "module", DomainKey: "d", Name: fmt.Sprint(i),
			Status: pick("active", "active", "stale", "deleted", "external"), Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}",
		})
		if err != nil {
			t.Fatal(err)
		}
		evidence("node", ids[i], i)
	}
	for i := 0; i < 160; i++ {
		a, b := r.Intn(n), r.Intn(n)
		typ := pick("CALLS_SYMBOL", "DEPENDS_ON", "CHANGES_WITH")
		id, err := s.UpsertEdge(store.EdgeRow{
			EdgeKey:    fmt.Sprintf("code:module:d:n%02d->code:module:d:n%02d:%s", a, b, typ),
			FromNodeID: ids[a], ToNodeID: ids[b], EdgeType: typ, DerivationKind: "hard",
			Active: r.Intn(4) > 0, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}",
		})
		if err != nil {
			t.Fatal(err)
		}
		evidence("edge", id, 1000+i)
	}
	if err := s.InsertEvidenceBatch(rows); err != nil {
		t.Fatal(err)
	}
	return New(s, reg)
}

func trustDump(t *testing.T, g *Graph) string {
	t.Helper()
	nodes, err := g.store.ListNodes(store.NodeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	edges, err := g.store.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, n := range nodes {
		out += fmt.Sprintln(n.NodeKey, n.Status, n.Confidence, n.Freshness, n.TrustScore)
	}
	for _, e := range edges {
		out += fmt.Sprintln(e.EdgeKey, e.Active, e.Confidence, e.Freshness, e.TrustScore)
	}
	return out
}

// Recalculating the whole graph from memory gives exactly what recalculating
// every fact on its own from the store gives.
func TestRecalculateAllTrust_SameAsOneByOne(t *testing.T) {
	statuses := map[string]bool{}
	for seed := int64(1); seed <= 12; seed++ {
		all, one := messyTrustGraph(t, seed), messyTrustGraph(t, seed)
		if err := all.RecalculateAllTrust(); err != nil {
			t.Fatal(err)
		}
		edges, _ := one.store.ListEdges(store.EdgeFilter{})
		for _, e := range edges {
			if err := one.RecalculateEdgeTrust(e.EdgeID); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < maxTrustPasses; i++ {
			nodes, _ := one.store.ListNodes(store.NodeFilter{})
			for _, n := range nodes {
				if err := one.RecalculateNodeTrust(n.NodeID); err != nil {
					t.Fatal(err)
				}
			}
		}
		if a, b := trustDump(t, all), trustDump(t, one); a != b {
			t.Fatalf("seed %d: results differ\n--- whole graph\n%s\n--- one by one\n%s", seed, a, b)
		}
		nodes, _ := all.store.ListNodes(store.NodeFilter{})
		for _, n := range nodes {
			statuses[n.Status] = true
		}
	}
	for _, want := range []string{"active", "deleted", "stale", "external"} {
		if !statuses[want] {
			t.Errorf("no node ended up %q: the graphs do not cover that branch", want)
		}
	}
}
