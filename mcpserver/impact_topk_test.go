package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/validate"
	mcplib "github.com/mark3labs/mcp-go/mcp"
)

// A negative or oversized top_k from a tool caller must not mean "all".
func TestImpactHandler_TopKIsClamped(t *testing.T) {
	g, _ := newTestGraphInGitRepo(t)
	rev, err := g.Store().CreateRevision("orders", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	seed := "service:service:orders:core"
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: seed, Layer: "service", NodeType: "service", DomainKey: "orders", Name: "core"}, rev); err != nil {
		t.Fatal(err)
	}
	total := graph.DefaultImpactTopK + 25
	for i := 0; i < total; i++ {
		k := fmt.Sprintf("code:controller:orders:c%d", i)
		if _, err := g.UpsertNode(validate.NodeInput{NodeKey: k, Layer: "code", NodeType: "controller", DomainKey: "orders", Name: k}, rev); err != nil {
			t.Fatal(err)
		}
		if _, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: k, ToNodeKey: seed, EdgeType: "CALLS_SERVICE", DerivationKind: "hard", FromLayer: "code", ToLayer: "service"}, rev); err != nil {
			t.Fatal(err)
		}
	}
	for _, topK := range []float64{-1, -100, 0} {
		var req mcplib.CallToolRequest
		req.Params.Arguments = map[string]any{"node_key": seed, "depth": 1, "top_k": topK}
		res, err := impactHandler(g)(context.Background(), req)
		if err != nil || res.IsError {
			t.Fatalf("top_k %v: %v %+v", topK, err, res)
		}
		var out struct {
			Impacts       []json.RawMessage `json:"impacts"`
			TotalImpacted int               `json:"total_impacted"`
			Truncated     bool              `json:"truncated"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(mcplib.TextContent).Text), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Impacts) != graph.DefaultImpactTopK || out.TotalImpacted != total || !out.Truncated {
			t.Fatalf("top_k %v: returned %d, total %d, truncated %v; want %d returned of %d", topK, len(out.Impacts), out.TotalImpacted, out.Truncated, graph.DefaultImpactTopK, total)
		}
	}
}
