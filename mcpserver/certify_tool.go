package mcpserver

import (
	"context"
	"fmt"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func certifyTool() mcp.Tool {
	return mcp.NewTool("chronicle_certify",
		mcp.WithDescription("Record a reviewer's decision ('certified' or 'rejected') on a node or edge as a label row. The tool records the decision and the reviewer name the caller supplies; it cannot verify who the caller is. A certification is a label, not proof: it does not change TrustScore, fact quality, evidence counts or whether the fact is active, and a rejection does not remove the fact from query results. 'certified' is refused when the target has no live observation evidence. One decision stands per target: the latest one replaces the previous one, whatever its polarity or reviewer. The result reports the certification status derived from the evidence rows (certified, certified_stale, rejected, verified, draft)."),
		mcp.WithString("target_kind", mcp.Required(), mcp.Description("node or edge")),
		mcp.WithString("target_key", mcp.Required(), mcp.Description("Canonical node_key (or search name for nodes) or edge_key")),
		mcp.WithString("decision", mcp.Required(), mcp.Description("certified or rejected")),
		mcp.WithString("reviewer", mcp.Description("Reviewer identity (default: human)")),
		mcp.WithString("reason", mcp.Description("Human rationale for certification/rejection")),
		mcp.WithNumber("revision_id", mcp.Description("Optional revision id")),
	)
}

func certifyHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		targetKind := strParam(args, "target_kind")
		targetKey := strParam(args, "target_key")
		decision := strParam(args, "decision")
		reviewer := strParam(args, "reviewer")
		reason := strParam(args, "reason")
		revID := int64Param(args, "revision_id")
		if targetKind == "" || targetKey == "" || decision == "" {
			return errorResult(fmt.Errorf("target_kind, target_key, and decision are required")), nil
		}
		if targetKind == "node" {
			if resolved, rerr := resolveKey(g, targetKey); rerr == nil && resolved != "" {
				targetKey = resolved
			}
		}
		res, err := g.CertifyTarget(targetKind, targetKey, decision, reviewer, reason, revID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(res), nil
	}
}
