package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// Of two CONTAINS edges that close a cycle, the one that is cut does not depend on map order:
// the walk starts at the lowest node id, so the edge back to it is the one deactivated.
func TestDetectContainsCycles_CutsTheSameEdgeEveryTime(t *testing.T) {
	for run := 0; run < 25; run++ {
		g := setupGraph(t)
		rev := makeRevision(t, g)
		for _, k := range []string{"a", "b"} {
			if _, err := g.UpsertNode(validate.NodeInput{NodeKey: "code:provider:test-domain:" + k, Layer: "code", NodeType: "provider", DomainKey: "test-domain", Name: k}, rev); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range [][2]string{{"a", "b"}, {"b", "a"}} {
			if _, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: "code:provider:test-domain:" + p[0], ToNodeKey: "code:provider:test-domain:" + p[1],
				EdgeType: "CONTAINS", DerivationKind: "hard", FromLayer: "code", ToLayer: "code"}, rev); err != nil {
				t.Fatal(err)
			}
		}
		g.detectContainsCycles("test-domain", rev)
		edges, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CONTAINS"})
		active := map[string]bool{}
		for _, e := range edges {
			from, _ := g.store.GetNodeByID(e.FromNodeID)
			to, _ := g.store.GetNodeByID(e.ToNodeID)
			active[from.Name+">"+to.Name] = e.Active
		}
		if !active["a>b"] || active["b>a"] {
			t.Fatalf("run %d: %v (want a>b kept, b>a cut)", run, active)
		}
	}
}
