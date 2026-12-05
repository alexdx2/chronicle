package mcpserver

import (
	"context"
	"github.com/alexdx2/chronicle-core/freshness"
	"strings"
	"testing"

	mcplib "github.com/mark3labs/mcp-go/mcp"
)

// Only chronicle_certify writes source_kind=certified.
func TestEvidenceAddRejectsCertifiedSourceKind(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	rev, key := seedAnswerable(t, g, repoDir)
	var req mcplib.CallToolRequest
	req.Params.Arguments = map[string]any{
		"extractor_id": "claude-code", "extractor_version": "1", "target_kind": "node",
		"node_key": key, "source_kind": "certified", "confidence": 0.95, "revision_id": float64(rev),
	}
	res, err := evidenceAddHandler(g)(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(mcplib.TextContent).Text, "chronicle_certify") {
		t.Fatalf("evidence_add accepted source_kind=certified: %+v", res)
	}
	n, _ := g.Store().GetNodeByKey(key)
	evs, _ := g.Store().ListEvidenceByNode(n.NodeID)
	for _, e := range evs {
		if e.SourceKind == "certified" {
			t.Fatalf("certified row written through evidence_add: %+v", e)
		}
	}
}

// QueryToolNames feeds the knowledge line appended to query results: it must
// not name a tool that does not exist, and must name the query tools this
// server really registers.
func TestFreshnessQueryToolNamesAreRealTools(t *testing.T) {
	g, _ := newTestGraphInGitRepo(t)
	registered := map[string]bool{}
	for _, st := range Tools(g) {
		registered[st.Tool.Name] = true
	}
	proOnly := map[string]bool{"chronicle_wiki_federated": true, "chronicle_wiki_page": true}
	for _, n := range freshness.QueryToolNames {
		if !registered[n] && !proOnly[n] {
			t.Errorf("freshness.QueryToolNames lists %q, which no server registers", n)
		}
	}
	if !registered["chronicle_check_answerable"] || !registered["chronicle_certify"] {
		t.Error("chronicle_certify / chronicle_check_answerable not registered")
	}
}
