package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/telemetry"
	"github.com/alexdx2/chronicle-core/version"
	mcplib "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// serverInstructions is sent in the MCP initialize response. Codex and other
// clients following OpenAI's guidance weight the first 512 characters when
// deciding how to use a server — the entry point and the pipeline-tool warning
// must stay inside that window.
const serverInstructions = `Chronicle is an evidence-backed knowledge graph of this codebase (services, endpoints, models, dependencies). The graph is the source of truth.

START HERE: call chronicle_command(command="help") to list workflows, then chronicle_command(command="<name>") and follow the returned instructions exactly. Do NOT call scan-pipeline tools (chronicle_scan_*, chronicle_import_*, chronicle_commit_scan_outbox, chronicle_resolve_extractions, chronicle_revision_create) outside those instructions — calling them cold corrupts scan state.

QUERY TOOLS (safe to call directly, anytime): chronicle_node_search, chronicle_query_deps, chronicle_query_reverse_deps, chronicle_impact, chronicle_query_path, chronicle_subgraph, chronicle_insights, chronicle_query_stats, chronicle_check_answerable, chronicle_admin_url, chronicle_dashboard_state.

chronicle_check_answerable: preflight before relying on an answer. It reports freshness against git HEAD, files that failed or were never read, scan runs that did not finish, extractions not yet resolved and evidence gaps; answerable is true only when it found none of them.
chronicle_certify: records a human decision (certified or rejected) on a node or edge. It is a label, not proof: it does not change trust scores or fact quality, a rejection does not remove the fact from query results, and a certification whose underlying evidence is gone reads certified_stale.

If the user refers to what they see in the dashboard ("this node", "here", "the red one"), call chronicle_dashboard_state first.

CORE PRINCIPLE: The graph represents real architecture extracted from code.
If something is wrong in the graph — fix the graph (import correct nodes/edges), not just the visualization.
Diagrams, queries, and impact analysis all read from the graph. Patching outputs without fixing the graph hides bugs.

When the user reports an error (missing connection, wrong dependency, missing service):
1. Verify in the graph — use chronicle_node_list, chronicle_query_deps, chronicle_query_path
2. If the graph is wrong — fix it with chronicle_import_all (add/correct nodes and edges)
3. Then rebuild the output (diagram, query result, etc.) from the corrected graph`

type telemetryState struct {
	logged bool
}

type telemetryStateKey struct{}

func ensureTelemetryState(ctx context.Context) (context.Context, *telemetryState) {
	if st, ok := ctx.Value(telemetryStateKey{}).(*telemetryState); ok && st != nil {
		return ctx, st
	}
	st := &telemetryState{}
	return context.WithValue(ctx, telemetryStateKey{}, st), st
}

// WrapWithTelemetry records one local telemetry event per MCP tool invocation
// without writing to a per-repo SQLite store. Place WrapWithTelemetry OUTSIDE
// WrapWithKnowledge so Freshness is extracted from the appended knowledge line.
// Stacking with WrapWithLogging in either order guarantees at-most-once
// telemetry recording via shared context state.
func WrapWithTelemetry(name string, h server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcplib.CallToolRequest) (*mcplib.CallToolResult, error) {
		ctx, st := ensureTelemetryState(ctx)
		start := time.Now()
		var result *mcplib.CallToolResult
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic in %s: %v", name, r)
				}
			}()
			result, err = h(ctx, req)
		}()
		if !st.logged {
			st.logged = true
			durationMs := time.Since(start).Milliseconds()
			recordMCPTelemetry(name, req.GetArguments(), result, err, durationMs)
		}
		return result, err
	}
}

func recordMCPTelemetry(toolName string, params map[string]any, result *mcplib.CallToolResult, callErr error, durationMs int64) {
	rec := telemetry.Default()
	if rec == nil {
		return
	}
	isErr := callErr != nil || (result != nil && result.IsError)
	errSummary := ""
	if callErr != nil {
		errSummary = callErr.Error()
	} else if result != nil && result.IsError {
		errSummary = firstBlockText(result)
	}
	// chronicle_feedback writes its own structured KindFeedback event cleanly;
	// avoid cluttering tool usage counts with a companion mcp_call on success.
	if toolName == "chronicle_feedback" && !isErr {
		return
	}

	firstTxt := firstBlockText(result)
	kLine := knowledgeBlockText(result)
	sig := telemetry.InspectMCPResult(toolName, firstTxt, kLine, isErr)
	rec.Record(telemetry.Event{
		Kind:         telemetry.KindMCPCall,
		Client:       ConnectedClient(),
		Tool:         toolName,
		Query:        telemetry.ExtractQuery(toolName, params),
		DurationMs:   durationMs,
		IsError:      isErr,
		ErrorSummary: errSummary,
		ResultCount:  sig.ResultCount,
		EmptyResult:  sig.EmptyResult,
		Freshness:    sig.Freshness,
		Answerable:   sig.Answerable,
		Incomplete:   sig.Incomplete,
	})
	if fb := telemetry.ImplicitFeedback(toolName, params, isErr); fb != nil {
		fb.Client = ConnectedClient()
		rec.Record(*fb)
	}
}

func knowledgeBlockText(result *mcplib.CallToolResult) string {
	if result == nil || len(result.Content) == 0 {
		return ""
	}
	tc, ok := result.Content[len(result.Content)-1].(mcplib.TextContent)
	if ok && strings.HasPrefix(tc.Text, knowledgePrefix) {
		return tc.Text
	}
	return ""
}

// WrapWithLogging wraps h with the same request logging core's own toolset
// gets (mcp_request_log row + debug JSONL + post-import auto-discovery).
// Exported for embedders — chronicle-pro's single-repo superset wraps its own
// tools with it so the request log covers the whole merged toolset.
func WrapWithLogging(logStore *store.Store, name string, h server.ToolHandlerFunc) server.ToolHandlerFunc {
	return loggingWrap(logStore, name, h)
}

func loggingWrap(logStore *store.Store, toolName string, next server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcplib.CallToolRequest) (*mcplib.CallToolResult, error) {
		ctx, st := ensureTelemetryState(ctx)
		start := time.Now()
		var result *mcplib.CallToolResult
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic in %s: %v", toolName, r)
				}
			}()
			result, err = next(ctx, req)
		}()
		durationMs := int(time.Since(start).Milliseconds())

		entry := store.RequestLogEntry{
			ToolName:   toolName,
			DurationMs: durationMs,
		}

		paramsBytes, _ := json.Marshal(req.GetArguments())
		entry.ParamsJSON = string(paramsBytes)

		if err != nil {
			entry.ErrorMessage = err.Error()
			entry.Summary = truncate(err.Error(), 80)
		} else if result != nil && result.IsError {
			for _, c := range result.Content {
				if tc, ok := c.(mcplib.TextContent); ok {
					entry.ErrorMessage = tc.Text
					entry.Summary = truncate(tc.Text, 80)
					break
				}
			}
		} else if result != nil {
			for _, c := range result.Content {
				if tc, ok := c.(mcplib.TextContent); ok {
					entry.ResultJSON = tc.Text
					entry.Summary = makeSummary(toolName, tc.Text)
					break
				}
			}
		}

		logStore.LogRequest(entry) //nolint:errcheck

		// Debug mode: write to JSONL file
		if dl := GetDebugLogger(); dl != nil {
			var params map[string]any
			json.Unmarshal(paramsBytes, &params) //nolint:errcheck
			dl.LogToolCall(toolName, params, entry.Summary, durationMs, entry.ErrorMessage)
		}

		// Auto-discovery: after import_all, analyze for low-trust edges and gaps
		if toolName == "chronicle_import_all" && err == nil && entry.ErrorMessage == "" {
			go autoDiscover(logStore, entry.ResultJSON)
		}

		appendKnowledge(toolName, result, err, entry.ResultJSON)

		if !st.logged {
			st.logged = true
			recordMCPTelemetry(toolName, req.GetArguments(), result, err, int64(durationMs))
		}

		return result, err
	}
}

// autoDiscover creates discoveries for low-trust edges and structural gaps after an import.
func autoDiscover(s *store.Store, resultJSON string) {
	var result map[string]any
	if err := json.Unmarshal([]byte(resultJSON), &result); err != nil {
		return
	}

	// Get domain from nodes
	allNodes, err := s.ListNodes(store.NodeFilter{})
	if err != nil || len(allNodes) == 0 {
		return
	}
	domain := allNodes[0].DomainKey

	// Check for low-trust edges (trust_score = capped confidence × freshness;
	// below 0.7 means uncorroborated, unverified LLM/derived facts).
	// Flow-layer edges (TRIGGERS_FLOW/REQUIRES) are excluded: they are derived
	// by construction (chronicle:derive_flows) and never mechanically
	// verifiable, so a low trust score there is expected, not actionable.
	edges, err := s.ListEdges(store.EdgeFilter{})
	if err != nil {
		return
	}
	lowConfCount := 0
	for _, e := range edges {
		if e.EdgeType == "TRIGGERS_FLOW" || e.EdgeType == "REQUIRES" {
			continue
		}
		if e.TrustScore > 0 && e.TrustScore < 0.7 && e.Active {
			lowConfCount++
		}
	}
	if lowConfCount > 0 {
		s.AddDiscovery(store.Discovery{
			DomainKey:   domain,
			Category:    "missing_edge",
			Title:       fmt.Sprintf("%d low-trust edges detected", lowConfCount),
			Description: fmt.Sprintf("Found %d edges with trust score below 0.7 after import. These relationships are unverified LLM/derived facts — they need verification or corroborating evidence.", lowConfCount),
			Source:      "system",
			Confidence:  0.3,
		})
	}

	// Check for nodes without evidence
	nodes, err := s.ListNodes(store.NodeFilter{Domain: domain, Status: "active"})
	if err != nil {
		return
	}
	noEvidenceCount := 0
	for _, n := range nodes {
		evidence, _ := s.ListEvidenceByNode(n.NodeID)
		observed := 0
		for _, ev := range evidence {
			if store.IsObservationRow(ev) {
				observed++
			}
		}
		if observed == 0 {
			noEvidenceCount++
		}
	}
	if noEvidenceCount > 0 {
		s.AddDiscovery(store.Discovery{
			DomainKey:   domain,
			Category:    "missing_edge",
			Title:       fmt.Sprintf("%d nodes without evidence", noEvidenceCount),
			Description: fmt.Sprintf("Found %d active nodes with no evidence entries. These nodes have no proof of existence — consider adding file_path + line_start evidence.", noEvidenceCount),
			Source:      "system",
			Confidence:  0.5,
		})
	}

	// Check for modules without CONTAINS edges (structural completeness)
	modules := 0
	modulesWithContains := 0
	for _, n := range nodes {
		if n.NodeType == "module" {
			modules++
			for _, e := range edges {
				if e.FromNodeID == n.NodeID && e.EdgeType == "CONTAINS" && e.Active {
					modulesWithContains++
					break
				}
			}
		}
	}
	if modules > 0 && modulesWithContains < modules {
		orphanModules := modules - modulesWithContains
		s.AddDiscovery(store.Discovery{
			DomainKey:   domain,
			Category:    "unknown_pattern",
			Title:       fmt.Sprintf("%d modules without CONTAINS edges", orphanModules),
			Description: "Some modules don't have CONTAINS edges to their providers.",
			Source:      "system",
			Confidence:  0.6,
		})
	}

	// Always log scan summary as a discovery for audit trail
	nodeCount := len(nodes)
	edgeCount := 0
	edgeTypes := make(map[string]int)
	for _, e := range edges {
		if e.Active {
			edgeCount++
			edgeTypes[e.EdgeType]++
		}
	}

	// Check for common gaps
	if edgeTypes["EXPOSES_ENDPOINT"] == 0 {
		controllers := 0
		for _, n := range nodes {
			if n.NodeType == "controller" {
				controllers++
			}
		}
		if controllers > 0 {
			s.AddDiscovery(store.Discovery{
				DomainKey:       domain,
				Category:        "missing_edge",
				Severity:        "critical",
				Title:           fmt.Sprintf("%d controllers but 0 EXPOSES_ENDPOINT edges", controllers),
				Description:     "Controllers exist but no endpoints were extracted.",
				SuggestedAction: "Re-scan with focus on controller files: read each @Get/@Post/@Put/@Delete method and create contract:endpoint nodes",
				Source:          "system",
				Confidence:      0.8,
			})
		}
	}

	if edgeTypes["CALLS_SERVICE"] == 0 && edgeTypes["CALLS_ENDPOINT"] == 0 {
		services := 0
		for _, n := range nodes {
			if n.NodeType == "service" {
				services++
			}
		}
		if services > 1 {
			s.AddDiscovery(store.Discovery{
				DomainKey:       domain,
				Category:        "missing_edge",
				Severity:        "warning",
				Title:           fmt.Sprintf("%d services but no cross-service edges", services),
				Description:     "Multiple services but no CALLS_SERVICE or CALLS_ENDPOINT edges found.",
				SuggestedAction: "Read HTTP client files, look for fetch() with env URLs like *_API_URL, create CALLS_SERVICE edges",
				Source:          "system",
				Confidence:      0.7,
			})
		}
	}

	// Report scan quality summary
	layers := make(map[string]int)
	for _, n := range nodes {
		layers[n.Layer]++
	}
	hasData := layers["data"] > 0
	hasContract := layers["contract"] > 0

	quality := "good"
	gaps := []string{}
	if !hasData {
		gaps = append(gaps, "no data models")
		quality = "incomplete"
	}
	if !hasContract {
		gaps = append(gaps, "no contract endpoints")
		quality = "incomplete"
	}
	if edgeTypes["REFERENCES_MODEL"] == 0 && hasData {
		gaps = append(gaps, "no model relations")
	}
	if edgeTypes["USES_MODEL"] == 0 && hasData {
		gaps = append(gaps, "no USES_MODEL edges")
	}

	if len(gaps) > 0 {
		s.AddDiscovery(store.Discovery{
			DomainKey:   domain,
			Category:    "pattern",
			Title:       fmt.Sprintf("Scan quality: %s — %d nodes, %d edges", quality, nodeCount, edgeCount),
			Description: fmt.Sprintf("Gaps detected: %v. Consider re-scanning with focus on missing areas.", gaps),
			Source:      "system",
			Confidence:  0.9,
		})
	}
}

func makeSummary(toolName, resultJSON string) string {
	var data map[string]any
	if err := json.Unmarshal([]byte(resultJSON), &data); err != nil {
		// Try as array
		var arr []any
		if err2 := json.Unmarshal([]byte(resultJSON), &arr); err2 == nil {
			return fmt.Sprintf("%d items", len(arr))
		}
		return ""
	}

	switch toolName {
	case "chronicle_import_all":
		// Check if this is a dry_run result
		if dryRun, ok := data["dry_run"].(bool); ok && dryRun {
			valid, _ := data["valid"].(bool)
			if valid {
				return "dry_run: valid"
			}
			errs, _ := data["errors"].([]any)
			return fmt.Sprintf("dry_run: %d errors", len(errs))
		}
		n, _ := data["nodes_created"].(float64)
		e, _ := data["edges_created"].(float64)
		ev, _ := data["evidence_created"].(float64)
		rej, _ := data["rejected"].([]any)
		if len(rej) > 0 {
			return fmt.Sprintf("%.0fn %.0fe %.0fev (%d rejected)", n, e, ev, len(rej))
		}
		return fmt.Sprintf("%.0fn %.0fe %.0fev", n, e, ev)
	case "chronicle_revision_create":
		id, _ := data["revision_id"].(float64)
		return fmt.Sprintf("rev #%.0f", id)
	case "chronicle_node_upsert":
		id, _ := data["node_id"].(float64)
		return fmt.Sprintf("node_id: %.0f", id)
	case "chronicle_edge_upsert":
		id, _ := data["edge_id"].(float64)
		return fmt.Sprintf("edge_id: %.0f", id)
	case "chronicle_evidence_add":
		id, _ := data["evidence_id"].(float64)
		return fmt.Sprintf("evidence #%.0f", id)
	case "chronicle_snapshot_create":
		id, _ := data["snapshot_id"].(float64)
		return fmt.Sprintf("snapshot #%.0f", id)
	case "chronicle_stale_mark":
		n, _ := data["stale_nodes"].(float64)
		e, _ := data["stale_edges"].(float64)
		return fmt.Sprintf("%.0f nodes, %.0f edges stale", n, e)
	case "chronicle_query_path":
		paths, _ := data["paths"].([]any)
		if len(paths) == 0 {
			return "0 paths"
		}
		return fmt.Sprintf("%d path(s)", len(paths))
	case "chronicle_impact":
		total, _ := data["total_impacted"].(float64)
		return fmt.Sprintf("%.0f impacted", total)
	case "chronicle_query_stats":
		n, _ := data["node_count"].(float64)
		e, _ := data["edge_count"].(float64)
		return fmt.Sprintf("%.0fn %.0fe", n, e)
	case "chronicle_extraction_guide":
		return "guide returned"
	case "chronicle_extraction_hints":
		tech, _ := data["technology"].(string)
		if tech != "" {
			return "hints: " + tech
		}
		return "hints returned"
	case "chronicle_schema":
		filter, _ := data["filter"].(map[string]any)
		if filter != nil {
			from, _ := filter["from_layer"].(string)
			to, _ := filter["to_layer"].(string)
			parts := []string{}
			if from != "" {
				parts = append(parts, "from="+from)
			}
			if to != "" {
				parts = append(parts, "to="+to)
			}
			return "schema filtered: " + strings.Join(parts, " ")
		}
		return "full schema"
	case "chronicle_scan_status":
		domain, _ := data["domain"].(string)
		if domain != "" {
			return "domain: " + domain
		}
		return "status"
	case "chronicle_node_get":
		return "node details"
	case "chronicle_validate_graph":
		if issues, ok := data["issues"].([]any); ok {
			return fmt.Sprintf("%d issues", len(issues))
		}
		return "validated"
	case "chronicle_invalidate_changed":
		stale, _ := data["stale_evidence"].(float64)
		edges, _ := data["affected_edges"].(float64)
		return fmt.Sprintf("%.0f stale, %.0f edges affected", stale, edges)
	case "chronicle_finalize_incremental_scan":
		reval, _ := data["revalidated"].(float64)
		still, _ := data["still_stale"].(float64)
		contra, _ := data["contradicted"].(float64)
		return fmt.Sprintf("%.0f revalidated, %.0f stale, %.0f contradicted", reval, still, contra)
	default:
		return ""
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// NewServerWithLogging creates an MCP server with request logging to SQLite.
func NewServerWithLogging(g *graph.Graph, logStore *store.Store) *server.MCPServer {
	serverOpts := []server.ServerOption{
		server.WithInstructions(ServerInstructions()),
		server.WithHooks(clientDetectionHooks()),
	}
	s := server.NewMCPServer("chronicle", version.Version, serverOpts...)
	s.AddTools(ToolsWithLogging(g, logStore)...)
	return s
}
