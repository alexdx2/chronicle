package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alexdx2/chronicle-core/telemetry"
	mcplib "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// FeedbackTool defines the chronicle_feedback MCP tool so agents and users can
// record explicit accuracy or usefulness signals on Chronicle answers.
func FeedbackTool() mcplib.Tool {
	return mcplib.NewTool("chronicle_feedback",
		mcplib.WithDescription("Record feedback on whether a Chronicle answer was accurate, complete, fresh, and useful (stored locally for quality metrics)."),
		mcplib.WithString("verdict", mcplib.Required(), mcplib.Description("One of: accurate | inaccurate | incomplete | stale | useful | not_useful")),
		mcplib.WithString("tool", mcplib.Description("MCP tool name being rated (optional, e.g. chronicle_node_search, chronicle_impact)")),
		mcplib.WithString("node_key", mcplib.Description("Related node_key (optional)")),
		mcplib.WithString("note", mcplib.Description("Short reason or what was missing/wrong (optional)")),
		mcplib.WithString("event_id", mcplib.Description("Related telemetry event_id (optional)")),
	)
}

func feedbackTool() mcplib.Tool { return FeedbackTool() }

// FeedbackHandler handles chronicle_feedback calls across Core and Pro MCP servers.
func FeedbackHandler() server.ToolHandlerFunc {
	return func(ctx context.Context, req mcplib.CallToolRequest) (*mcplib.CallToolResult, error) {
		args := req.GetArguments()
		verdict := strings.ToLower(strings.TrimSpace(strParam(args, "verdict")))
		if !telemetry.ValidVerdicts[verdict] {
			return mcplib.NewToolResultError(fmt.Sprintf("invalid verdict %q: want one of accurate, inaccurate, incomplete, stale, useful, not_useful", verdict)), nil
		}
		targetTool := strings.TrimSpace(strParam(args, "tool"))
		nodeKey := strings.TrimSpace(strParam(args, "node_key"))
		note := strings.TrimSpace(strParam(args, "note"))
		eventID := strings.TrimSpace(strParam(args, "event_id"))

		rec := telemetry.Default()
		if rec == nil {
			out, _ := json.Marshal(map[string]any{
				"recorded": false,
				"reason":   "telemetry disabled",
				"verdict":  verdict,
			})
			return mcplib.NewToolResultText(string(out)), nil
		}
		recordedID := rec.Record(telemetry.Event{
			Kind:          telemetry.KindFeedback,
			Client:        ConnectedClient(),
			TargetEventID: eventID,
			TargetTool:    targetTool,
			NodeKey:       nodeKey,
			Verdict:       verdict,
			Note:          note,
		})
		out, _ := json.Marshal(map[string]any{
			"recorded": true,
			"event_id": recordedID,
			"verdict":  verdict,
		})
		return mcplib.NewToolResultText(string(out)), nil
	}
}

func feedbackHandler() server.ToolHandlerFunc { return FeedbackHandler() }
