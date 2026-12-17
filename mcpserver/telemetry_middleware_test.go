package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/telemetry"
	mcplib "github.com/mark3labs/mcp-go/mcp"
)

func TestTelemetryMiddleware_LoggingFeedbackAndNoDoubleLog(t *testing.T) {
	tlog := filepath.Join(t.TempDir(), "telemetry.jsonl")
	rec := telemetry.NewRecorder(tlog)
	defer telemetry.SetDefault(rec)()

	prevMeta := telemetry.GetProcessMeta()
	t.Cleanup(func() { telemetry.SetProcessMeta(prevMeta) })
	telemetry.SetProcessMeta(telemetry.ProcessMeta{Server: "chronicle", Mode: "single", CWD: "/repo"})

	setConnectedClientForTest(t, "codex")
	SetKnowledgeLiner(fixedLiner("knowledge: repo scanned@abc · current"))
	t.Cleanup(func() { SetKnowledgeLiner(nil) })

	g := newSearchTestGraph(t)
	s := NewServerWithLogging(g, g.Store())

	// 1. Call chronicle_node_search via MCP HandleMessage -> empty result, fresh.
	rawResp := s.HandleMessage(context.Background(), json.RawMessage(`{
		"jsonrpc":"2.0","id":1,"method":"tools/call",
		"params":{"name":"chronicle_node_search","arguments":{"q":"missingSymbol"}}
	}`))
	if rawResp == nil {
		t.Fatal("nil MCP response")
	}

	// 2. Call chronicle_feedback with valid verdict and invalid verdict.
	fbRes, err := FeedbackHandler()(context.Background(), callReq("chronicle_feedback", map[string]any{
		"verdict":  "inaccurate",
		"tool":     "chronicle_node_search",
		"node_key": "code:file:x",
		"note":     "missing symbol",
	}))
	if err != nil || fbRes.IsError {
		t.Fatalf("feedback call failed: err=%v res=%+v", err, fbRes)
	}
	badRes, err := FeedbackHandler()(context.Background(), callReq("chronicle_feedback", map[string]any{
		"verdict": "bogus",
	}))
	if err != nil || !badRes.IsError {
		t.Fatalf("expected invalid verdict error, got err=%v res=%+v", err, badRes)
	}

	// 3. Stacked WrapWithTelemetry + WrapWithLogging must emit exactly ONE event.
	st := newTestStore(t)
	stacked := WrapWithTelemetry("chronicle_impact", WrapWithLogging(st, "chronicle_impact",
		func(ctx context.Context, req mcplib.CallToolRequest) (*mcplib.CallToolResult, error) {
			return mcplib.NewToolResultText(`{"total_impacted":2}`), nil
		}))
	if _, err := stacked(context.Background(), callReq("chronicle_impact", map[string]any{"node_key": "k"})); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(tlog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want exactly 3 telemetry events (search, feedback, impact), got %d:\n%s", len(lines), data)
	}

	var evSearch, evFeedback, evImpact telemetry.Event
	_ = json.Unmarshal([]byte(lines[0]), &evSearch)
	_ = json.Unmarshal([]byte(lines[1]), &evFeedback)
	_ = json.Unmarshal([]byte(lines[2]), &evImpact)

	if evSearch.Kind != telemetry.KindMCPCall || evSearch.Tool != "chronicle_node_search" || !evSearch.EmptyResult || evSearch.Freshness != "fresh" || evSearch.Client != "codex" {
		t.Fatalf("unexpected search telemetry: %+v", evSearch)
	}
	if evFeedback.Kind != telemetry.KindFeedback || evFeedback.Verdict != "inaccurate" || evFeedback.TargetTool != "chronicle_node_search" {
		t.Fatalf("unexpected feedback telemetry: %+v", evFeedback)
	}
	if evImpact.Kind != telemetry.KindMCPCall || evImpact.Tool != "chronicle_impact" || evImpact.ResultCount == nil || *evImpact.ResultCount != 2 || evImpact.Freshness != "fresh" {
		t.Fatalf("unexpected stacked impact telemetry: %+v", evImpact)
	}
}
