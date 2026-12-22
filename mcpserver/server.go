package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/live"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
	"github.com/alexdx2/chronicle-core/version"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

var manifestFilePath string
var adminPortValue int
var adminURLNote string
var liveCheckEnabled bool

// AdminPortNone marks "no admin dashboard runs in this process" — hosts that
// serve the toolset without starting the dashboard (chronicle-pro's
// single-repo serve, `mcp serve --no-admin`) set it so chronicle_admin_url and
// chronicle_scan_status report the truth instead of a default URL.
const AdminPortNone = -1

func SetManifestPath(p string) { manifestFilePath = p }
func SetAdminPort(p int)       { adminPortValue = p }
func SetLiveCheck(v bool)      { liveCheckEnabled = v }

// SetAdminURLNote sets an extra sentence appended to the "no dashboard
// running" message under AdminPortNone. Embedding hosts use it to point at
// their own way of starting a dashboard (e.g. `chronicle-pro admin`).
func SetAdminURLNote(s string) { adminURLNote = s }

// adminUnavailableMessage is what the admin-URL surfaces say under
// AdminPortNone: honest about the absence, plus the host's pointer if set.
func adminUnavailableMessage() string {
	msg := "No admin dashboard is running in this mode."
	if adminURLNote != "" {
		msg += " " + adminURLNote
	}
	return msg
}

// NewServer creates a new MCP server exposing all graph operations as tools.
func NewServer(g *graph.Graph) *server.MCPServer {
	s := server.NewMCPServer("chronicle", version.Version,
		server.WithHooks(clientDetectionHooks()))
	s.AddTools(Tools(g)...)
	return s
}

// ---------------------------------------------------------------------------
// Parameter helpers
// ---------------------------------------------------------------------------

func strParam(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

func intParam(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	}
	return 0
}

func int64Param(args map[string]any, key string) int64 {
	switch v := args[key].(type) {
	case float64:
		return int64(v)
	}
	return 0
}

func float64Param(args map[string]any, key string) float64 {
	v, _ := args[key].(float64)
	return v
}

func boolParam(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

// manualEvidenceConfidence returns the confidence for the manual evidence row
// auto-created on node/edge upsert. The caller's confidence input expresses
// itself through evidence (trust is derived from evidence, not column writes);
// absent or zero falls back to 0.9.
func manualEvidenceConfidence(c float64) float64 {
	if c <= 0 {
		return 0.9
	}
	return c
}

func jsonResult(v any) *mcp.CallToolResult {
	data, _ := json.Marshal(v)
	return mcp.NewToolResultText(string(data))
}

// resolveKey resolves a node_key parameter — accepts either a full key or a name.
func resolveKey(g *graph.Graph, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("node_key is required")
	}
	return g.ResolveNodeKey(raw)
}

func errorResult(err error) *mcp.CallToolResult {
	if store.IsCorruptionError(err) {
		return mcp.NewToolResultError(err.Error() + "\n\n" + store.RecoveryHint)
	}
	return mcp.NewToolResultError(err.Error())
}

// ---------------------------------------------------------------------------
// chronicle_revision_create
// ---------------------------------------------------------------------------

func revisionCreateTool() mcp.Tool {
	return mcp.NewTool("chronicle_revision_create",
		mcp.WithDescription("Create a new graph revision to track a scan pass. Call this at the start of every scan. Use trigger='manual' for human-initiated scans. Mode is 'full' for complete rescan or 'incremental' for partial. Returns revision_id to use in subsequent import calls."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithString("after_sha", mcp.Required(), mcp.Description("Git after SHA")),
		mcp.WithString("before_sha", mcp.Description("Git before SHA")),
		mcp.WithString("trigger", mcp.Description("Trigger kind (full_scan, manual, git_hook, push_webhook, release_webhook, ci_pipeline)")),
		mcp.WithString("mode", mcp.Description("Mode (full or incremental)")),
		mcp.WithBoolean("autopilot", mcp.Description("Lab: auto-answer all scan checkpoints (no interactive confirm)")),
		mcp.WithString("answers", mcp.Description("Lab: JSON object {checkpoint_id: answer}, e.g. {\"phase1_summary\":\"skip flows\"}. Default answer is 'proceed'.")),
		mcp.WithString("base_domain", mcp.Description("Lab: inherit scan include/exclude/tech from this manifest domain; 'domain' may be a synthetic lab key like tom-and-jerry__haiku-3x1")),
	)
}

func revisionCreateHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		afterSHA := strParam(args, "after_sha")
		beforeSHA := strParam(args, "before_sha")
		trigger := strParam(args, "trigger")
		mode := strParam(args, "mode")

		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		if afterSHA == "" {
			return errorResult(fmt.Errorf("after_sha is required")), nil
		}
		if trigger == "" {
			trigger = "manual"
		}
		if mode == "" {
			mode = "full"
		}

		metadata := "{}"
		autopilot := boolParam(args, "autopilot")
		answersJSON := strParam(args, "answers")
		baseDomain := strParam(args, "base_domain")
		if autopilot || answersJSON != "" || baseDomain != "" {
			answers := map[string]string{}
			if answersJSON != "" {
				if err := json.Unmarshal([]byte(answersJSON), &answers); err != nil {
					return errorResult(fmt.Errorf("answers must be a JSON object of strings: %w", err)), nil
				}
			}
			lab := store.LabConfig{Autopilot: autopilot, Answers: answers, BaseDomain: baseDomain}
			b, _ := json.Marshal(map[string]any{"lab": lab})
			metadata = string(b)
		}

		// Claimed, not created. This is the first call of every scan, and the
		// commit it names may already carry a row: the post-commit hook's
		// refresh and structural phase both write one, and so does a surface
		// import. A second INSERT for one commit is a UNIQUE(domain_key,
		// git_after_sha) failure, which would fail the scan at step one on a
		// repo whose hook is doing exactly what it was installed to do.
		id, created, err := g.Store().ClaimRevision(store.RevisionClaim{
			DomainKey:   domain,
			BeforeSHA:   beforeSHA,
			AfterSHA:    afterSHA,
			TriggerKind: trigger,
			Mode:        mode,
			Metadata:    metadata,
			Merge:       store.MergeableRevisionMetadata(metadata),
			Branch:      gitutil.BranchAt(serverRepoDir(), afterSHA),
		})
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"revision_id": id, "created": created}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_node_upsert
// ---------------------------------------------------------------------------

func nodeUpsertTool() mcp.Tool {
	return mcp.NewTool("chronicle_node_upsert",
		mcp.WithDescription("Create or update a graph node. Upsert by node_key — if the key exists, mutable fields (name, file_path, confidence, metadata) are updated. Immutable fields (layer, node_type, domain) must match or the upsert is rejected. Key format: layer:type:domain:qualified_name (all lowercase)."),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Revision ID")),
		mcp.WithString("name", mcp.Required(), mcp.Description("Node name")),
		mcp.WithString("node_key", mcp.Description("Node key (auto-generated if omitted)")),
		mcp.WithString("layer", mcp.Description("Layer (code, service, contract, flow, ownership, infra, ci)")),
		mcp.WithString("node_type", mcp.Description("Node type")),
		mcp.WithString("domain", mcp.Description("Domain key")),
		mcp.WithString("repo_name", mcp.Description("Repository name")),
		mcp.WithString("file_path", mcp.Description("File path")),
		mcp.WithString("metadata", mcp.Description("JSON metadata string")),
		mcp.WithNumber("confidence", mcp.Description("Confidence [0,1]")),
	)
}

func nodeUpsertHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}

		confidence := float64Param(args, "confidence")
		input := validate.NodeInput{
			NodeKey:    strParam(args, "node_key"),
			Layer:      strParam(args, "layer"),
			NodeType:   strParam(args, "node_type"),
			DomainKey:  strParam(args, "domain"),
			Name:       strParam(args, "name"),
			RepoName:   strParam(args, "repo_name"),
			FilePath:   strParam(args, "file_path"),
			Metadata:   strParam(args, "metadata"),
			Confidence: confidence,
		}

		id, err := g.UpsertNode(input, revisionID)
		if err != nil {
			return errorResult(err), nil
		}

		// Evidence-first: a manual upsert is itself an assertion by the operator.
		// Fetch by ID — the node_key may have been auto-generated or normalized.
		// Evidence failures surface as tool errors: the evidence write journals
		// an event, and a silently dropped event corrupts replay.
		// The caller's confidence expresses itself through this evidence row —
		// the direct column write above is a transient seed that the recompute
		// (inside AddNodeEvidence) overwrites.
		if node, nerr := g.Store().GetNodeByID(id); nerr == nil {
			if _, err := g.AddNodeEvidence(node.NodeKey, validate.EvidenceInput{
				TargetKind:       "node",
				SourceKind:       "manual",
				Locator:          node.NodeKey,
				ExtractorID:      "mcp:node_upsert",
				ExtractorVersion: "1.0",
				AssertionKind:    "manual_assertion",
				Confidence:       manualEvidenceConfidence(confidence),
				RevisionID:       revisionID,
			}); err != nil {
				return errorResult(fmt.Errorf("node upserted (id=%d) but evidence write failed: %w", id, err)), nil
			}
		}
		return jsonResult(map[string]any{"node_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_node_list
// ---------------------------------------------------------------------------

func nodeListTool() mcp.Tool {
	return mcp.NewTool("chronicle_node_list",
		mcp.WithDescription("List graph nodes with optional filters. Filter by layer (code/service/contract/etc), node_type, domain, or status (active/stale/deleted)."),
		mcp.WithString("layer", mcp.Description("Filter by layer")),
		mcp.WithString("node_type", mcp.Description("Filter by node type")),
		mcp.WithString("domain", mcp.Description("Filter by domain key")),
		mcp.WithString("status", mcp.Description("Filter by status")),
	)
}

func nodeListHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		filter := store.NodeFilter{
			Layer:    strParam(args, "layer"),
			NodeType: strParam(args, "node_type"),
			Domain:   strParam(args, "domain"),
			Status:   strParam(args, "status"),
		}
		nodes, err := g.Store().ListNodes(filter)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(nodes), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_node_get
// ---------------------------------------------------------------------------

func nodeGetTool() mcp.Tool {
	return mcp.NewTool("chronicle_node_get",
		mcp.WithDescription("Get a single node by key with all its evidence entries. Use to inspect a specific entity and see what evidence supports its existence in the graph."),
		mcp.WithString("node_key", mcp.Required(), mcp.Description("Node key")),
	)
}

func nodeGetHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		nodeKey := strParam(args, "node_key")
		if nodeKey == "" {
			return errorResult(fmt.Errorf("node_key is required")), nil
		}

		node, err := g.Store().GetNodeByKey(nodeKey)
		if err != nil {
			return errorResult(err), nil
		}
		evidence, err := g.Store().ListEvidenceByNode(node.NodeID)
		if err != nil {
			return errorResult(err), nil
		}
		result := map[string]any{
			"node":     node,
			"evidence": evidence,
		}
		// Live check: verify evidence assertions against current files on disk.
		if liveCheckEnabled {
			if changed := g.LiveCheckEvidence(evidence); len(changed) > 0 {
				result["_changed"] = changed
			}
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_edge_upsert
// ---------------------------------------------------------------------------

func edgeUpsertTool() mcp.Tool {
	return mcp.NewTool("chronicle_edge_upsert",
		mcp.WithDescription("Create or update a graph edge. Upsert by edge_key (auto-generated as from->to:type if not provided). The from/to nodes must already exist. Edge type and layers are validated against the type registry. Derivation: hard (AST-level), linked (convention-based), inferred (guessed), unknown."),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Revision ID")),
		mcp.WithString("derivation_kind", mcp.Required(), mcp.Description("Derivation kind (hard, linked, inferred, unknown)")),
		mcp.WithString("from_node_key", mcp.Description("From node key")),
		mcp.WithString("to_node_key", mcp.Description("To node key")),
		mcp.WithString("edge_type", mcp.Description("Edge type")),
		mcp.WithString("edge_key", mcp.Description("Edge key (auto-generated if omitted)")),
		mcp.WithString("metadata", mcp.Description("JSON metadata string")),
		mcp.WithNumber("confidence", mcp.Description("Confidence [0,1]")),
	)
}

func edgeUpsertHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}

		fromNodeKey := strParam(args, "from_node_key")
		toNodeKey := strParam(args, "to_node_key")

		// Look up from/to nodes to get layers for validation.
		var fromLayer, toLayer string
		if fromNodeKey != "" {
			fromNode, err := g.Store().GetNodeByKey(fromNodeKey)
			if err != nil {
				return errorResult(fmt.Errorf("from_node_key: %w", err)), nil
			}
			fromLayer = fromNode.Layer
		}
		if toNodeKey != "" {
			toNode, err := g.Store().GetNodeByKey(toNodeKey)
			if err != nil {
				return errorResult(fmt.Errorf("to_node_key: %w", err)), nil
			}
			toLayer = toNode.Layer
		}

		confidence := float64Param(args, "confidence")
		input := validate.EdgeInput{
			EdgeKey:        strParam(args, "edge_key"),
			FromNodeKey:    fromNodeKey,
			ToNodeKey:      toNodeKey,
			EdgeType:       strParam(args, "edge_type"),
			DerivationKind: strParam(args, "derivation_kind"),
			FromLayer:      fromLayer,
			ToLayer:        toLayer,
			Metadata:       strParam(args, "metadata"),
			Confidence:     confidence,
		}

		id, err := g.UpsertEdge(input, revisionID)
		if err != nil {
			return errorResult(err), nil
		}

		// Evidence-first: a manual upsert is itself an assertion by the operator.
		// Evidence failures surface as tool errors (journal integrity).
		// The caller's confidence expresses itself through this evidence row —
		// the direct column write above is a transient seed that the recompute
		// (inside AddEdgeEvidence) overwrites.
		edgeKey := input.EdgeKey
		if edgeKey == "" {
			edgeKey = validate.BuildEdgeKey(fromNodeKey, toNodeKey, input.EdgeType)
		}
		if _, err := g.AddEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind:       "edge",
			SourceKind:       "manual",
			Locator:          edgeKey,
			ExtractorID:      "mcp:edge_upsert",
			ExtractorVersion: "1.0",
			AssertionKind:    "manual_assertion",
			Confidence:       manualEvidenceConfidence(confidence),
			RevisionID:       revisionID,
		}); err != nil {
			return errorResult(fmt.Errorf("edge upserted (id=%d) but evidence write failed: %w", id, err)), nil
		}
		return jsonResult(map[string]any{"edge_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_edge_list
// ---------------------------------------------------------------------------

func edgeListTool() mcp.Tool {
	return mcp.NewTool("chronicle_edge_list",
		mcp.WithDescription("List graph edges with optional filters. Filter by source node, target node, or edge type. Returns all matching edges with derivation kind and confidence."),
		mcp.WithString("from_node_key", mcp.Description("Filter by from node key")),
		mcp.WithString("to_node_key", mcp.Description("Filter by to node key")),
		mcp.WithString("edge_type", mcp.Description("Filter by edge type")),
	)
}

func edgeListHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		filter := store.EdgeFilter{
			EdgeType: strParam(args, "edge_type"),
		}

		if fromKey := strParam(args, "from_node_key"); fromKey != "" {
			fromNode, err := g.Store().GetNodeByKey(fromKey)
			if err != nil {
				return errorResult(fmt.Errorf("from_node_key: %w", err)), nil
			}
			filter.FromNodeID = fromNode.NodeID
		}
		if toKey := strParam(args, "to_node_key"); toKey != "" {
			toNode, err := g.Store().GetNodeByKey(toKey)
			if err != nil {
				return errorResult(fmt.Errorf("to_node_key: %w", err)), nil
			}
			filter.ToNodeID = toNode.NodeID
		}

		edges, err := g.Store().ListEdges(filter)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(edges), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_evidence_add
// ---------------------------------------------------------------------------

func evidenceAddTool() mcp.Tool {
	return mcp.NewTool("chronicle_evidence_add",
		mcp.WithDescription("Add provenance evidence for a node or edge. Include assertion_kind and assertion JSON for mechanical verification — evidence is verified at creation time against the actual file. If the assertion is not found, evidence is marked 'rejected' with low confidence. For user corrections: use polarity='negative' with checked_scope. Extractor_id should identify the agent (e.g. 'claude-code', 'codex')."),
		mcp.WithString("extractor_id", mcp.Required(), mcp.Description("Extractor ID")),
		mcp.WithString("extractor_version", mcp.Required(), mcp.Description("Extractor version")),
		mcp.WithString("target_kind", mcp.Description("Target kind: node or edge")),
		mcp.WithString("source_kind", mcp.Description("Source kind: 'file' for code evidence, 'user_feedback' for user corrections")),
		mcp.WithString("node_key", mcp.Description("Node key (for target_kind=node)")),
		mcp.WithString("edge_key", mcp.Description("Edge key (for target_kind=edge)")),
		mcp.WithString("repo_name", mcp.Description("Repository name")),
		mcp.WithString("file_path", mcp.Description("File path")),
		mcp.WithString("commit_sha", mcp.Description("Commit SHA")),
		mcp.WithNumber("line_start", mcp.Description("Start line number")),
		mcp.WithNumber("line_end", mcp.Description("End line number")),
		mcp.WithNumber("confidence", mcp.Description("Confidence [0,1]")),
		mcp.WithString("polarity", mcp.Description("Evidence polarity: positive (default) or negative. Use negative to explicitly record that a relationship was confirmed removed.")),
		mcp.WithNumber("revision_id", mcp.Description("Revision ID for this evidence")),
		mcp.WithString("assertion", mcp.Description("JSON assertion object describing what was observed (e.g. {\"package\": \"@foo/bar\", \"sections\": [\"dependencies\"]})")),
		mcp.WithString("assertion_kind", mcp.Description("Assertion kind: manifest_dependency, import_specifier, call_expression, decorator, yaml_key_exists, prisma_model, text_contains, manifest_line (a line of a dependency manifest, written by the deterministic deps pass)")),
	)
}

func evidenceAddHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		extractorID := strParam(args, "extractor_id")
		extractorVersion := strParam(args, "extractor_version")
		if extractorID == "" {
			return errorResult(fmt.Errorf("extractor_id is required")), nil
		}
		if extractorVersion == "" {
			return errorResult(fmt.Errorf("extractor_version is required")), nil
		}

		input := validate.EvidenceInput{
			TargetKind:       strParam(args, "target_kind"),
			SourceKind:       strParam(args, "source_kind"),
			RepoName:         strParam(args, "repo_name"),
			FilePath:         strParam(args, "file_path"),
			CommitSHA:        strParam(args, "commit_sha"),
			ExtractorID:      extractorID,
			ExtractorVersion: extractorVersion,
			LineStart:        intParam(args, "line_start"),
			LineEnd:          intParam(args, "line_end"),
			Confidence:       float64Param(args, "confidence"),
			Polarity:         strParam(args, "polarity"),
			RevisionID:       int64Param(args, "revision_id"),
			Assertion:        strParam(args, "assertion"),
			AssertionKind:    strParam(args, "assertion_kind"),
		}

		if input.SourceKind == graph.CertifiedSourceKind {
			return errorResult(fmt.Errorf("source_kind %q is written only by chronicle_certify", input.SourceKind)), nil
		}

		nodeKey := strParam(args, "node_key")
		edgeKey := strParam(args, "edge_key")

		var id int64
		var err error
		switch input.TargetKind {
		case "node":
			if nodeKey == "" {
				return errorResult(fmt.Errorf("node_key is required when target_kind=node")), nil
			}
			id, err = g.AddNodeEvidence(nodeKey, input)
		case "edge":
			if edgeKey == "" {
				return errorResult(fmt.Errorf("edge_key is required when target_kind=edge")), nil
			}
			id, err = g.AddEdgeEvidence(edgeKey, input)
		default:
			return errorResult(fmt.Errorf("target_kind must be 'node' or 'edge'")), nil
		}
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"evidence_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_evidence_verify
// ---------------------------------------------------------------------------

func evidenceVerifyTool() mcp.Tool {
	return mcp.NewTool("chronicle_evidence_verify",
		mcp.WithDescription("Mechanically verify stale evidence in a file using native parsers and tree-sitter. Checks whether evidence assertions still hold without the agent re-reading the file. Auto-repairs moved locators. Returns per-evidence results. Call this on files returned by invalidate_changed before deciding whether to re-read them."),
		mcp.WithString("file_path", mcp.Required(), mcp.Description("File path to verify evidence for")),
		mcp.WithNumber("revision_id", mcp.Description("Current revision ID (for tracking)")),
		mcp.WithString("domain", mcp.Description("Domain key")),
	)
}

func evidenceVerifyHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		filePath := strParam(args, "file_path")
		if filePath == "" {
			return errorResult(fmt.Errorf("file_path is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		domain := strParam(args, "domain")

		result, err := g.VerifyFileEvidence(filePath, revisionID, domain)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_resolve_review
// ---------------------------------------------------------------------------

func resolveReviewTool() mcp.Tool {
	return mcp.NewTool("chronicle_resolve_review",
		mcp.WithDescription("Resolve a needs_review edge or node. Use after mechanical verification identifies edges that lost all evidence. Resolution options: confirmed_valid (edge still exists, provide new positive evidence with assertion), confirmed_removed (edge gone, requires negative evidence with checked_scope), replaced_by (dependency moved, requires replacement_target_key), deferred (will check later, requires reason)."),
		mcp.WithString("target_kind", mcp.Required(), mcp.Description("Target kind: edge or node")),
		mcp.WithString("target_key", mcp.Required(), mcp.Description("Edge key or node key to resolve")),
		mcp.WithString("resolution", mcp.Required(), mcp.Description("Resolution: confirmed_valid, confirmed_removed, replaced_by, deferred")),
		mcp.WithString("reason", mcp.Required(), mcp.Description("Reason for the resolution")),
		mcp.WithString("evidence", mcp.Description("JSON evidence object (required for confirmed_valid, confirmed_removed, replaced_by)")),
		mcp.WithString("replacement_target_key", mcp.Description("New edge/node key that replaces this one (required for replaced_by)")),
		mcp.WithNumber("revision_id", mcp.Description("Current revision ID")),
	)
}

func resolveReviewHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		targetKind := strParam(args, "target_kind")
		targetKey := strParam(args, "target_key")
		resolution := strParam(args, "resolution")
		reason := strParam(args, "reason")
		evidenceJSON := strParam(args, "evidence")
		replacementKey := strParam(args, "replacement_target_key")
		revisionID := int64Param(args, "revision_id")

		if targetKind == "" || targetKey == "" || resolution == "" || reason == "" {
			return errorResult(fmt.Errorf("target_kind, target_key, resolution, and reason are all required")), nil
		}

		result, err := g.ResolveReview(targetKind, targetKey, resolution, reason, evidenceJSON, replacementKey, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_file_groups
// ---------------------------------------------------------------------------

const (
	fileGroupsDefaultLimit = 200
	fileGroupsMaxLimit     = 1000
)

func fileGroupsTool() mcp.Tool {
	return mcp.NewTool("chronicle_file_groups",
		mcp.WithDescription("Project file tree, one directory per entry with its filenames. node_modules/dist/build/vendor and other always-excluded paths never appear. Paginated: pass limit (default 200 dirs, max 1000) and cursor (opaque, from the previous response's next_cursor) to page through large trees; next_cursor is \"\" on the last page. Response: {tree, total_files, total_dirs, next_cursor}. Use this to understand project structure, identify technologies, and find build boundaries."),
		mcp.WithString("cursor", mcp.Description("Opaque pagination cursor from a previous response's next_cursor. Omit to start from the beginning.")),
		mcp.WithNumber("limit", mcp.Description("Max directories to return in this page (default 200, capped at 1000).")),
	)
}

func fileGroupsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		rootDir := graph.ProjectRoot()
		entries, totalFiles, err := graph.BuildFileTree(rootDir)
		if err != nil {
			return errorResult(err), nil
		}

		limit := int(int64Param(args, "limit"))
		if limit <= 0 {
			limit = fileGroupsDefaultLimit
		}
		if limit > fileGroupsMaxLimit {
			limit = fileGroupsMaxLimit
		}

		startIdx := 0
		if cursor := strParam(args, "cursor"); cursor != "" {
			decoded, err := base64.StdEncoding.DecodeString(cursor)
			if err != nil {
				return errorResult(fmt.Errorf("invalid cursor: %w", err)), nil
			}
			afterPath := string(decoded)
			// entries are sorted ascending by Path (BuildFileTree) — resume
			// strictly after the last path returned on the previous page.
			startIdx = sort.Search(len(entries), func(i int) bool {
				return entries[i].Path > afterPath
			})
		}

		endIdx := startIdx + limit
		if endIdx > len(entries) {
			endIdx = len(entries)
		}
		page := entries[startIdx:endIdx]

		nextCursor := ""
		if endIdx < len(entries) {
			nextCursor = base64.StdEncoding.EncodeToString([]byte(page[len(page)-1].Path))
		}

		return jsonResult(map[string]any{
			"tree":        page,
			"total_files": totalFiles,
			"total_dirs":  len(entries),
			"next_cursor": nextCursor,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_discover_files
// ---------------------------------------------------------------------------

func discoverFilesTool() mcp.Tool {
	return mcp.NewTool("chronicle_discover_files",
		mcp.WithDescription("Discover all architecture-relevant files in the project. Returns categorized file list (manifests, schemas, services, controllers, resolvers, gateways, modules, configs, clients, async handlers). Creates scan obligations for each file — finalize will warn about any unprocessed files. Call this BEFORE scanning to get the complete file list."),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("votes_needed", mcp.Description("How many independent extraction passes per file (default 1; user may choose any N, e.g. 3 or 5)")),
		mcp.WithString("scope", mcp.Description("Lab: JSON array of globs; obligations limited to files matching scope AND manifest include")),
	)
}

func discoverFilesHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		revisionID := int64Param(args, "revision_id")
		domain := strParam(args, "domain")
		if revisionID == 0 || domain == "" {
			return errorResult(fmt.Errorf("revision_id and domain are required")), nil
		}

		// Parse votes_needed early — needed for obligation multiplication
		votesNeeded := int(int64Param(args, "votes_needed"))
		if votesNeeded < 1 {
			votesNeeded = 1
		}

		// Load manifest for scan config + per-file domain assignment
		rootDir := graph.ProjectRoot()
		var m *manifest.Manifest
		if loaded, err := manifest.LoadFile(filepath.Join(paths.Dir(), "chronicle.domain.yaml")); err == nil {
			m = loaded
		}

		// Lab: apply base_domain manifest inheritance for synthetic domains
		labCfg, _ := g.Store().LabConfigForRevision(revisionID)
		if labCfg.BaseDomain != "" && m != nil {
			if !m.ReplaceDomainsWithClone(labCfg.BaseDomain, domain) {
				return errorResult(fmt.Errorf("base_domain %q not found in manifest", labCfg.BaseDomain)), nil
			}
		}

		// Parse optional scope filter — accepts a JSON-encoded string OR a raw []any array.
		var scope []string
		switch sv := args["scope"].(type) {
		case []any:
			// Caller passed a native JSON array (e.g. from tool-call parsing).
			for _, v := range sv {
				if s, ok := v.(string); ok && s != "" {
					scope = append(scope, s)
				}
			}
		case string:
			if sv != "" {
				if err := json.Unmarshal([]byte(sv), &scope); err != nil {
					return errorResult(fmt.Errorf("scope must be a JSON array of globs: %w", err)), nil
				}
			}
		}

		result, err := g.DiscoverFilesOpts(rootDir, domain, revisionID, m, graph.DiscoverOpts{VotesNeeded: votesNeeded, Scope: scope})
		if err != nil {
			// SQ-Contract 4: the >200-files-no-config refusal now lives in
			// DiscoverFilesOpts (config is known there, and it runs BEFORE
			// any write — CLI and MCP both get atomicity). The handler keeps
			// shaping the same error JSON it always returned.
			var noCfg *graph.ErrNoScanConfig
			if errors.As(err, &noCfg) {
				return jsonResult(map[string]any{
					"error":       "No scan config found. Call chronicle_save_manifest first to define scan.include/exclude patterns.",
					"total_files": noCfg.TotalFiles,
					"hint":        "Use chronicle_file_groups to see directory structure, then save a manifest with scan.include targeting architecture files only.",
				}), nil
			}
			return errorResult(err), nil
		}

		scanCfg := (*manifest.ScanConfig)(nil)
		if m != nil {
			merged := m.MergedScanConfig()
			scanCfg = &merged
		}
		if scanCfg == nil || (len(scanCfg.Include) == 0 && len(scanCfg.Exclude) == 0) {
			result.ScanConfig = map[string]any{
				"warning": "No scan.include/exclude in chronicle.domain.yaml. ALL git-tracked files returned. Consider adding scan config to manifest.",
			}
		}

		// NOTE: Repository/service node creation from manifest removed in v2.
		// The scan pipeline (Task 4) will create domain-scoped nodes per file.

		// Total obligations = files * votes (scan run tracks obligations, not unique files)
		totalObligations := result.TotalFiles
		if votesNeeded > 1 {
			totalObligations = result.TotalFiles * votesNeeded
		}

		// Create or update scan run — transition to confirm_scope (checkpoint)
		var activeRunID int64
		run, _ := g.Store().GetActiveScanRun(domain)
		if run == nil {
			runID, err := g.Store().CreateScanRun(revisionID, domain, votesNeeded)
			if err != nil {
				return errorResult(fmt.Errorf("create scan run: %w", err)), nil
			}
			if err := g.Store().TransitionScanRun(runID, "confirm_scope", totalObligations); err != nil {
				return errorResult(fmt.Errorf("transition to confirm_scope: %w", err)), nil
			}
			activeRunID = runID
		} else {
			if err := g.Store().TransitionScanRun(run.RunID, "confirm_scope", totalObligations); err != nil {
				return errorResult(fmt.Errorf("transition to confirm_scope: %w", err)), nil
			}
			activeRunID = run.RunID
		}

		// Lab autopilot: mark scan run so it bypasses interactive checkpoints
		if labCfg.Autopilot && activeRunID > 0 {
			_ = g.Store().SetScanRunAutopilot(activeRunID)
		}

		// Return summary (not full file list — can be huge)
		response := map[string]any{
			"domain":            domain,
			"total_files":       result.TotalFiles,
			"total_obligations": totalObligations,
			"total_git_files":   result.TotalGit,
			"excluded":          result.Excluded,
			"by_directory":      result.ByDirectory,
			"by_extension":      result.ByExtension,
			"votes_needed":      votesNeeded,
			"scope":             scope,
			"estimated_reads":   totalObligations,
			"scan_config":       result.ScanConfig,
		}
		// Only include file list if small enough
		if result.TotalFiles <= 50 {
			response["files"] = result.Files
		} else {
			response["files_hint"] = fmt.Sprintf("%d files discovered. Use chronicle_scan_next_file to process them.", result.TotalFiles)
		}
		return jsonResult(response), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_confirm
// ---------------------------------------------------------------------------

func scanConfirmTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_confirm",
		mcp.WithDescription("Confirm a scan checkpoint. When scan_next_file returns a checkpoint (action='confirm'), show it to the user and call this tool with their answer to proceed. The scan is blocked until confirmed."),
		mcp.WithNumber("scan_run_id", mcp.Required(), mcp.Description("Scan run ID from the checkpoint response")),
		mcp.WithString("checkpoint_id", mcp.Required(), mcp.Description("Checkpoint ID (e.g. 'scope')")),
		mcp.WithString("answer", mcp.Required(), mcp.Description("User's answer (e.g. 'yes', 'adjust scope')")),
	)
}

func scanConfirmHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		runID := int64Param(args, "scan_run_id")
		checkpointID := strParam(args, "checkpoint_id")
		answer := strParam(args, "answer")

		if runID == 0 || checkpointID == "" || answer == "" {
			return errorResult(fmt.Errorf("scan_run_id, checkpoint_id, and answer are required")), nil
		}

		out, err := applyCheckpointAnswer(g, runID, checkpointID, answer)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(out), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_next_file
// ---------------------------------------------------------------------------

func scanNextFileTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_next_file",
		mcp.WithDescription("Get the next scan action. Returns what to do: extract files, resolve, trace flows, or done. Call in a loop until done=true. MCP controls the workflow — just follow the action."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
	)
}

func scanNextFileHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		domain := strParam(req.GetArguments(), "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}

		// Load manifest for tech + infrastructure + candidate boundaries
		var tech []string
		var infra []manifest.InfraEntry
		var candidates []string
		if m, err := manifest.LoadFile(filepath.Join(paths.Dir(), "chronicle.domain.yaml")); err == nil {
			tech = m.Tech
			infra = m.Infrastructure
			// Derive candidate service boundaries from include patterns
			for _, d := range m.Domains {
				for _, pattern := range d.Scan.Include {
					// Extract top-level directory from pattern (e.g. "tom-api/**" → "tom-api")
					parts := strings.SplitN(pattern, "/", 2)
					if len(parts) > 0 && parts[0] != "**" && parts[0] != "*" {
						candidates = append(candidates, parts[0])
					}
				}
			}
		}

		action, err := g.ScanNextAction(domain, tech...)
		if err != nil {
			return errorResult(err), nil
		}

		// Lab autopilot: auto-answer checkpoints instead of blocking.
		// Bounded loop — a misconfigured answer that doesn't transition
		// (needs_answer) must not spin forever.
		for i := 0; i < 4 && action != nil && action.Checkpoint != nil; i++ {
			run, rerr := g.Store().GetActiveScanRun(domain)
			if rerr != nil || run == nil {
				break
			}
			labCfg, lerr := g.Store().LabConfigForRevision(run.RevisionID)
			if lerr != nil || !labCfg.Autopilot {
				break
			}
			answer, ok := labCfg.Answers[action.Checkpoint.ID]
			if !ok {
				answer = "proceed"
			}
			out, aerr := applyCheckpointAnswer(g, run.RunID, action.Checkpoint.ID, answer)
			if aerr != nil {
				// Unknown checkpoint id — record it and stop; never block silently.
				_, _ = g.Store().AddDiscovery(store.Discovery{
					DomainKey:   domain,
					Category:    "unknown_pattern",
					Severity:    "warning",
					Title:       fmt.Sprintf("autopilot: unknown checkpoint %q", action.Checkpoint.ID),
					Description: fmt.Sprintf("autopilot: unknown checkpoint %q (answer %q): %v", action.Checkpoint.ID, answer, aerr),
					Source:      "system",
					Confidence:  1.0,
				})
				break
			}
			_ = g.Store().AppendScanRunAutoConfirm(run.RunID, action.Checkpoint.ID, answer)
			if status, _ := out["status"].(string); status == "needs_answer" || status == "needs_change" {
				action.Reason = fmt.Sprintf("autopilot: answer %q for checkpoint %q returned %s — fix the answers map", answer, action.Checkpoint.ID, status)
				break
			}
			if status, _ := out["status"].(string); status == "skipped" {
				return jsonResult(map[string]any{
					"domain": domain,
					"action": "none",
					"done":   true,
					"reason": "autopilot: flow tracing skipped, scan complete — finalize with snapshot_create + stale_mark",
				}), nil
			}
			action, err = g.ScanNextAction(domain, tech...)
			if err != nil {
				return errorResult(err), nil
			}
		}

		if len(infra) > 0 {
			action.Infrastructure = infra
		}
		if len(candidates) > 0 {
			action.CandidateBoundaries = candidates
		}
		return jsonResult(action), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_file_extracted
// ---------------------------------------------------------------------------

func fileExtractedTool() mcp.Tool {
	return mcp.NewTool("chronicle_file_extracted",
		mcp.WithDescription("Report extraction results for a single file. Called by scan agents after reading a file."),
		mcp.WithString("file_path", mcp.Required(), mcp.Description("File path that was processed")),
		mcp.WithString("status", mcp.Required(), mcp.Description("Result status: extracted, no_runtime_architecture, config_only, type_only, generated, skipped, failed")),
		mcp.WithString("from_type", mcp.Description("File's role: 'module' (wires components), 'controller' (defines endpoints), omit for provider (default)")),
		mcp.WithString("facts", mcp.Description("JSON array of extracted facts (for status=extracted)")),
		mcp.WithString("error_message", mcp.Description("Error description (for status=failed)")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("obligation_id", mcp.Description("Obligation ID from scan_next_file response. Marks this obligation as completed.")),
		mcp.WithString("vote_group", mcp.Description("Vote group ID (for multi-agent voting mode)")),
		mcp.WithNumber("vote_index", mcp.Description("Vote index within group (1, 2, 3...)")),
	)
}

func fileExtractedHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		filePath := strParam(args, "file_path")
		status := strParam(args, "status")
		fromType := strParam(args, "from_type")
		factsJSON := strParam(args, "facts")
		errorMsg := strParam(args, "error_message")
		revisionID := int64Param(args, "revision_id")
		domain := strParam(args, "domain")
		voteGroup := strParam(args, "vote_group")
		voteIndex := int(int64Param(args, "vote_index"))
		obligationID := int64Param(args, "obligation_id")

		if filePath == "" || status == "" || revisionID == 0 || domain == "" {
			return errorResult(fmt.Errorf("file_path, status, revision_id, and domain are required")), nil
		}

		factsJSON, dropped, cerr := cleanModelFacts(g, newFlowGate(g, revisionID), filePath, obligationID, factsJSON)
		if cerr != nil {
			return errorResult(fmt.Errorf("%s: %w", filePath, cerr)), nil
		}

		// The parser's facts join the answer here too, as on the batch and
		// outbox paths.
		if mergesASTFacts[status] {
			factsJSON, fromType, status = mergeParserFacts(g, filePath, status, factsJSON, fromType, loadManifestTech(paths.Dir()))
		}

		// Both voting and normal mode: write to DB.
		// In voting mode, vote_group + vote_index are stored so mergeVotedExtractions
		// can combine them during resolve.
		var id int64
		var err error
		if voteGroup != "" {
			id, err = g.SaveFileExtractionWithVote(revisionID, domain, filePath, status, fromType, factsJSON, errorMsg, "llm_vote", voteGroup, voteIndex)
		} else {
			id, err = g.SaveFileExtraction(revisionID, domain, filePath, status, fromType, factsJSON, errorMsg)
		}
		if err != nil {
			return errorResult(err), nil
		}
		recordScanCoverage(g, domain, filePath, status)

		// Satisfy obligations + update progress
		_ = g.SatisfyFileObligation(revisionID, filePath)
		if voteGroup != "" {
			if obligationID > 0 {
				_ = g.Store().SatisfyObligationByID(obligationID)
			}
		} else {
			_ = g.Store().SatisfyObligation(revisionID, "scan_file", filePath)
			_ = g.Store().SatisfyObligation(revisionID, "trace_flow", filePath)
			if obligationID > 0 {
				_ = g.Store().SatisfyObligationByID(obligationID)
			}
		}
		if run, _ := g.Store().GetActiveScanRun(domain); run != nil {
			g.Store().IncrementScanRunExtracted(run.RunID)
		}

		out := map[string]any{
			"extraction_id": id,
			"file_path":     filePath,
			"status":        status,
		}
		if dropped > 0 {
			out["dropped_facts"] = dropped
		}
		return jsonResult(out), nil
	}
}

// recordScanCoverage upserts a file_coverage row for the agent scan extractor
// after a file_extracted report: BlobSHA is the git blob of filePath's
// content on disk AT REPORT TIME (not at whatever later moment resolve runs),
// read relative to the project root — the same root chronicle_file_groups and
// other source-reading tools use. Best-effort and shared by both file report
// paths (fileExtractedHandler here and commitOneFileExtracted in
// scan_artifacts.go, which build their scan_extractions row independently —
// see task-2-report.md) so the coverage/blob logic itself is written once.
//
// A file that cannot be read (deleted between report and now, sandboxed
// caller with no filesystem access, ...) still gets a coverage row with an
// empty blob: the report's status is still worth recording, and an empty blob
// reads as "unknown", never as a false match.
func recordScanCoverage(g *graph.Graph, domain, filePath, status string) {
	blob, _ := gitutil.FileBlobSHA(graph.ProjectRoot(), filePath)
	_ = g.Store().UpsertCoverage(store.CoverageRow{
		DomainKey:        domain,
		FilePath:         filePath,
		ExtractorID:      "chronicle-scan",
		ExtractorVersion: fmt.Sprintf("fact-schema@%d", store.FactSchemaVersion),
		Status:           status,
		BlobSHA:          blob,
	})
}

// ---------------------------------------------------------------------------
// chronicle_resolve_extractions
// ---------------------------------------------------------------------------

func resolveExtractionsTool() mcp.Tool {
	return mcp.NewTool("chronicle_resolve_extractions",
		mcp.WithDescription("Resolve all pending file extractions into graph nodes, edges, and evidence. Call after all scan agents have reported their findings. MCP builds the graph from collected facts — deduplicates entities, resolves cross-file references, creates evidence with assertions. Returns what was created and what needs review."),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithBoolean("allow_degraded", mcp.Description("If true, resolve when each open file has at least one extraction (marks remaining obligations skipped). Interactive scans only.")),
	)
}

// ---------------------------------------------------------------------------
// chronicle_import_extractions — reads JSON files from .depbot/tmp/ and imports to DB
// ---------------------------------------------------------------------------

func importExtractionsTool() mcp.Tool {
	return mcp.NewTool("chronicle_import_extractions",
		mcp.WithDescription("Import all extraction JSON files from .depbot/tmp/ into the database. Call this after all extraction agents finish. Single-writer — no DB contention."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
	)
}

func importExtractionsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		revisionID := int64Param(args, "revision_id")

		tmpDir := filepath.Join(paths.DirAt(graph.ProjectRoot()), "tmp")

		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			return errorResult(fmt.Errorf("read tmp dir: %w", err)), nil
		}

		imported := 0
		errors := 0
		gates := map[int64]flowGate{}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}

			data, err := os.ReadFile(filepath.Join(tmpDir, entry.Name()))
			if err != nil {
				errors++
				continue
			}

			var ext struct {
				FilePath   string `json:"file_path"`
				Status     string `json:"status"`
				FromType   string `json:"from_type"`
				Facts      string `json:"facts"`
				Error      string `json:"error"`
				RevisionID int64  `json:"revision_id"`
				Domain     string `json:"domain"`
				VoteGroup  string `json:"vote_group"`
				VoteIndex  int    `json:"vote_index"`
			}
			if err := json.Unmarshal(data, &ext); err != nil {
				errors++
				continue
			}

			// Use revision_id from the request, not from the file (in case of mismatch)
			rev := revisionID
			if rev == 0 {
				rev = ext.RevisionID
			}
			dom := domain
			if dom == "" {
				dom = ext.Domain
			}

			role := "single"
			if ext.VoteGroup != "" {
				role = "llm_vote"
			}

			fg, ok := gates[rev]
			if !ok {
				fg = newFlowGate(g, rev)
				gates[rev] = fg
			}
			cleanFacts, _, cerr := cleanModelFacts(g, fg, ext.FilePath, 0, ext.Facts)
			if cerr != nil {
				errors++
				if errors <= 3 {
					fmt.Fprintf(os.Stderr, "import error: %s: %v\n", ext.FilePath, cerr)
				}
				continue
			}

			_, err = g.SaveFileExtractionWithVote(rev, dom, ext.FilePath, ext.Status, ext.FromType, cleanFacts, ext.Error, role, ext.VoteGroup, ext.VoteIndex)
			if err != nil {
				errors++
				// Log first few errors for debugging
				if errors <= 3 {
					fmt.Fprintf(os.Stderr, "import error: %s: %v\n", ext.FilePath, err)
				}
				continue
			}

			// Satisfy obligations
			_ = g.SatisfyFileObligation(rev, ext.FilePath)
			_ = g.Store().SatisfyObligation(rev, "scan_file", ext.FilePath)
			_ = g.Store().SatisfyObligation(rev, "trace_flow", ext.FilePath)

			imported++
		}

		// Increment scan run progress
		if run, _ := g.Store().GetActiveScanRun(domain); run != nil {
			for i := 0; i < imported; i++ {
				g.Store().IncrementScanRunExtracted(run.RunID)
			}
		}

		// Clean up tmp dir after successful import
		if errors == 0 {
			os.RemoveAll(tmpDir)
		}

		return jsonResult(map[string]any{
			"imported": imported,
			"errors":   errors,
			"dir":      tmpDir,
		}), nil
	}
}

func resolveExtractionsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		revisionID := int64Param(args, "revision_id")
		domain := strParam(args, "domain")

		if revisionID == 0 || domain == "" {
			return errorResult(fmt.Errorf("revision_id and domain are required")), nil
		}

		allowDegraded := boolParam(args, "allow_degraded")

		// Load manifest for scan.include_dev_deps the same way discovery loads
		// it for scan.include/exclude (mcpserver/server.go:678) — the resolver
		// itself stays manifest-agnostic and only sees the derived bool.
		includeDevDeps := false
		if m, err := manifest.LoadFile(filepath.Join(paths.Dir(), "chronicle.domain.yaml")); err == nil {
			if cfg, ok := m.ScanConfigFor(domain); ok {
				includeDevDeps = cfg.IncludeDevDeps
			}
		}

		// The twin fold judges the whole domain, so it runs once, on the resolve that closes an MCP full scan:
		// the domain's active scan run in phase2_resolve, on this revision. The revision's mode does not decide
		// it (a commit an incremental writer claimed first keeps that mode at equal rank), and neither does
		// any earlier resolve of the scan (phase1_resolve, endpoint_reconcile). The two ways a run closes with
		// no resolve (no flow trigger files, "skip flows") repair the identities where they complete the run.
		// An update (incremental) workflow has no scan run, so it never folds.
		//
		// The documented phase-2 sequence (mcpserver/stages.go) makes that resolve while the run is still in
		// phase2_extract: the AfterAgents order is resolve, then scan_next_file (done=true), then snapshot_create,
		// and scan_next_file moves the run to phase2_resolve only when it is asked. A resolve made in
		// phase2_extract with no trace_flow obligation left open is the closing one: the run moves to
		// phase2_resolve here, then closes below.
		fullScan := false
		if run, _ := g.Store().GetActiveScanRun(domain); run != nil && run.Phase == "phase2_extract" && run.RevisionID == revisionID {
			g.Store().SkipExhaustedObligations(revisionID, "trace_flow") // the sweep every claim and peek runs
			if pending, err := g.Store().CountPendingObligations(revisionID, "trace_flow"); err == nil && pending == 0 {
				if err := g.Store().TransitionScanRun(run.RunID, "phase2_resolve", 0); err != nil {
					return errorResult(fmt.Errorf("transition to phase2_resolve: %w", err)), nil
				}
			}
		}
		if run, _ := g.Store().GetActiveScanRun(domain); run != nil && run.Phase == "phase2_resolve" && run.RevisionID == revisionID {
			fullScan = true
		}
		result, err := g.ResolveExtractionsWithOptions(domain, revisionID, graph.ResolveOptions{AllowDegraded: allowDegraded, IncludeDevDeps: includeDevDeps, RepairFileNodes: fullScan})
		if err != nil {
			return errorResult(err), nil
		}

		// Transition scan run based on current phase
		if run, _ := g.Store().GetActiveScanRun(domain); run != nil {
			switch run.Phase {
			case "phase1_resolve":
				resolvedCount := result.ExtractionsResolved
				if resolvedCount == 0 {
					if n, err := g.CountResolvedExtractions(revisionID, domain); err == nil {
						resolvedCount = n
					}
				}
				_ = g.Store().SetScanRunResolved(run.RunID, resolvedCount)
				if err := g.Store().TransitionScanRun(run.RunID, "phase1_review", 0); err != nil {
					return errorResult(fmt.Errorf("transition to phase1_review: %w", err)), nil
				}
			case "endpoint_reconcile":
				if err := g.Store().TransitionScanRun(run.RunID, "phase2_select", 0); err != nil {
					return errorResult(fmt.Errorf("transition to phase2_select: %w", err)), nil
				}
			case "phase2_resolve":
				if err := g.Store().CompleteScanRun(run.RunID); err != nil {
					return errorResult(fmt.Errorf("complete scan run: %w", err)), nil
				}
			}
		}

		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_import_all
// ---------------------------------------------------------------------------

func importAllTool() mcp.Tool {
	return mcp.NewTool("chronicle_import_all",
		mcp.WithDescription("Import nodes, edges, evidence. Valid items are written; invalid items are skipped and returned in 'rejected' array with error details and suggested fixes. Check 'rejected' in the response — if non-empty, fix and re-import the rejected items. KEEP PAYLOADS SMALL — max ~15 nodes per call."),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Revision ID")),
		mcp.WithString("payload", mcp.Required(), mcp.Description("JSON string containing nodes, edges, and evidence arrays")),
		mcp.WithBoolean("dry_run", mcp.Description("If true, validate the entire payload without writing. Returns errors and suggested fixes.")),
	)
}

func importAllHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}
		payloadStr := strParam(args, "payload")
		if payloadStr == "" {
			return errorResult(fmt.Errorf("payload is required")), nil
		}

		var payload graph.ImportPayload
		if err := json.Unmarshal([]byte(payloadStr), &payload); err != nil {
			return errorResult(fmt.Errorf("invalid payload JSON: %w", err)), nil
		}

		// Dry run mode: validate only, no writes
		if boolParam(args, "dry_run") {
			result, err := g.ImportAllDryRun(payload, revisionID)
			if err != nil {
				return errorResult(err), nil
			}
			return jsonResult(result), nil
		}

		// Warn on large payloads — Claude should stream smaller batches
		if len(payloadStr) > 15000 {
			result, err := g.ImportAll(payload, revisionID)
			if err != nil {
				return errorResult(err), nil
			}
			resp := map[string]any{
				"nodes_created":    result.NodesCreated,
				"edges_created":    result.EdgesCreated,
				"evidence_created": result.EvidenceCreated,
				"warning":          fmt.Sprintf("Payload was %dKB — please use smaller batches (< 15 nodes per call). Read one file, import immediately, move on.", len(payloadStr)/1024),
			}
			if len(result.Rejected) > 0 {
				resp["rejected"] = result.Rejected
			}
			return jsonResult(resp), nil
		}

		result, err := g.ImportAll(payload, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// view_url helpers (view algebra V2)
// ---------------------------------------------------------------------------

// keyDomain extracts the domain segment of a canonical node key
// (layer:type:domain:qualified_name).
func keyDomain(key string) string {
	parts := strings.SplitN(key, ":", 4)
	if len(parts) == 4 {
		return parts[2]
	}
	return ""
}

// viewSpecURL encodes a ViewSpec into a dashboard deep link:
// <adminBase>/#v/<base64url(compact spec JSON)>. The #v route is the V3
// frontend; emitting the URL now is forward-compatible.
func viewSpecURL(spec viewmodel.ViewSpec) string {
	data, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s/#v/%s", adminBaseURL(), base64.RawURLEncoding.EncodeToString(data))
}

// depthSpec bounds a preset's expansion to the depth the caller asked for,
// so the diagram link shows the same neighbourhood as the answer.
func depthSpec(spec viewmodel.ViewSpec, depth int) viewmodel.ViewSpec {
	if depth > 0 && spec.Expand != nil {
		spec.Expand.Depth = depth
	}
	return spec
}

// withViewURL re-shapes a struct result into a generic map and appends
// view_url — the equivalent diagram of the query result. The original
// fields are untouched.
func withViewURL(result any, spec viewmodel.ViewSpec) any {
	data, err := json.Marshal(result)
	if err != nil {
		return result
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return result
	}
	m["view_url"] = viewSpecURL(spec)
	return m
}

// ---------------------------------------------------------------------------
// chronicle_query_deps
// ---------------------------------------------------------------------------

func queryDepsTool() mcp.Tool {
	return mcp.NewTool("chronicle_query_deps",
		mcp.WithDescription("Query forward dependencies — what does this node depend on? BFS traversal of outgoing edges. Accepts name or full node_key. Result includes view_url — a dashboard deep link to the equivalent dependency diagram (forward-looking #v route)."),
		mcp.WithString("node_key", mcp.Required(), mcp.Description("Node key OR name (e.g. 'OrderService')")),
		mcp.WithString("derivation", mcp.Description("Comma-separated derivation kinds to follow")),
		mcp.WithNumber("depth", mcp.Description("Maximum BFS depth (default 3)")),
	)
}

func queryDepsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		nodeKey, err := resolveKey(g, strParam(args, "node_key"))
		if err != nil {
			return errorResult(err), nil
		}
		depth := intParam(args, "depth")
		if depth == 0 {
			depth = 3
		}
		var derivationFilter []string
		if d := strParam(args, "derivation"); d != "" {
			for _, part := range strings.Split(d, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					derivationFilter = append(derivationFilter, part)
				}
			}
		}

		nodes, err := g.QueryDeps(nodeKey, depth, derivationFilter)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{
			"nodes":    nodes,
			"view_url": viewSpecURL(depthSpec(viewmodel.PresetSpec("deps", keyDomain(nodeKey), nodeKey), depth)),
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_query_reverse_deps
// ---------------------------------------------------------------------------

func queryReverseDepsTool() mcp.Tool {
	return mcp.NewTool("chronicle_query_reverse_deps",
		mcp.WithDescription("Query reverse dependencies — who depends on this node? BFS traversal of incoming edges. Accepts name or full node_key."),
		mcp.WithString("node_key", mcp.Required(), mcp.Description("Node key OR name (e.g. 'SocketService')")),
		mcp.WithString("derivation", mcp.Description("Comma-separated derivation kinds to follow")),
		mcp.WithNumber("depth", mcp.Description("Maximum BFS depth (default 3)")),
	)
}

func queryReverseDepsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		nodeKey, err := resolveKey(g, strParam(args, "node_key"))
		if err != nil {
			return errorResult(err), nil
		}
		depth := intParam(args, "depth")
		if depth == 0 {
			depth = 3
		}
		var derivationFilter []string
		if d := strParam(args, "derivation"); d != "" {
			for _, part := range strings.Split(d, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					derivationFilter = append(derivationFilter, part)
				}
			}
		}

		nodes, err := g.QueryReverseDeps(nodeKey, depth, derivationFilter)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(nodes), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_query_stats
// ---------------------------------------------------------------------------

func queryStatsTool() mcp.Tool {
	return mcp.NewTool("chronicle_query_stats",
		mcp.WithDescription("Get aggregate graph statistics for a domain: node/edge counts, breakdown by layer, edge type, derivation kind, active vs stale. Use to verify scan completeness."),
		mcp.WithString("domain", mcp.Description("Domain key (empty = all domains)")),
	)
}

func queryStatsHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")

		stats, err := g.QueryStats(domain)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(stats), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_snapshot_create
// ---------------------------------------------------------------------------

func snapshotCreateTool() mcp.Tool {
	return mcp.NewTool("chronicle_snapshot_create",
		mcp.WithDescription("Record a point-in-time snapshot after a scan completes. Captures node and edge counts. Call after chronicle_import_all and chronicle_stale_mark to close the scan lifecycle."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Revision ID")),
		mcp.WithNumber("node_count", mcp.Required(), mcp.Description("Node count")),
		mcp.WithNumber("edge_count", mcp.Required(), mcp.Description("Edge count")),
		mcp.WithString("kind", mcp.Description("Snapshot kind (full or incremental)")),
	)
}

func snapshotCreateHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}
		kind := strParam(args, "kind")
		if kind == "" {
			kind = "full"
		}

		snap := store.SnapshotRow{
			RevisionID: revisionID,
			DomainKey:  domain,
			Kind:       kind,
			NodeCount:  intParam(args, "node_count"),
			EdgeCount:  intParam(args, "edge_count"),
		}
		id, err := g.Store().CreateSnapshot(snap)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"snapshot_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_stale_mark
// ---------------------------------------------------------------------------

func staleMarkTool() mcp.Tool {
	return mcp.NewTool("chronicle_stale_mark",
		mcp.WithDescription("Mark nodes and edges not seen in the current revision as stale. Call after import to flag entities from previous scans that were not re-imported. Stale entities remain queryable but are flagged."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Revision ID threshold")),
	)
}

func staleMarkHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}

		staleNodes, err := g.Store().MarkStaleNodes(domain, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		staleEdges, err := g.Store().MarkStaleEdges(domain, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{
			"stale_nodes": staleNodes,
			"stale_edges": staleEdges,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_invalidate_changed
// ---------------------------------------------------------------------------

func invalidateChangedTool() mcp.Tool {
	return mcp.NewTool("chronicle_invalidate_changed",
		mcp.WithDescription("Mark evidence from changed files as stale, auto-verify assertions using native parsers and tree-sitter, and recalculate trust scores. Returns auto_verified results (what was mechanically confirmed) and needs_claude (files the agent must re-read). Most evidence is re-verified mechanically, without agent intervention."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithString("changed_files", mcp.Required(), mcp.Description("JSON array of changed file paths")),
	)
}

func invalidateChangedHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}
		filesJSON := strParam(args, "changed_files")
		if filesJSON == "" {
			return errorResult(fmt.Errorf("changed_files is required")), nil
		}

		var files []string
		if err := json.Unmarshal([]byte(filesJSON), &files); err != nil {
			return errorResult(fmt.Errorf("changed_files must be a JSON array: %w", err)), nil
		}

		result, err := g.InvalidateChanged(domain, revisionID, files)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_finalize_incremental_scan
// ---------------------------------------------------------------------------

func finalizeIncrementalScanTool() mcp.Tool {
	return mcp.NewTool("chronicle_finalize_incremental_scan",
		mcp.WithDescription("Complete an incremental scan. Returns scan_status (clean/review_required/incomplete), revalidated/stale/contradicted counts, needs_review_edges (edges that lost all evidence), rejected_evidence (assertions that failed verification — extractor hallucinations), uncovered_files, and obligation summary. If scan_status is not 'clean', the agent must resolve the listed issues."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
	)
}

func finalizeIncrementalScanHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			return errorResult(fmt.Errorf("revision_id is required")), nil
		}

		// Hard block: reject if unresolved extractions exist
		unresolved, _ := g.Store().ListUnresolvedExtractions(revisionID, domain)
		if len(unresolved) > 0 {
			return jsonResult(map[string]any{
				"error":            "Cannot finalize: unresolved extractions exist",
				"blocked":          true,
				"unresolved_count": len(unresolved),
				"required_action":  "Call chronicle_resolve_extractions first.",
			}), nil
		}

		result, err := g.FinalizeIncrementalScan(domain, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_query_path
// ---------------------------------------------------------------------------

func queryPathTool() mcp.Tool {
	return mcp.NewTool("chronicle_query_path",
		mcp.WithDescription("Find paths between two nodes. Traverses through Kafka/message topics automatically (producer → topic → consumer). Default mode 'directed' follows data flow. Use 'connected' for undirected exploration. Structural edges (CONTAINS) are admitted by default only when adjacent to a path endpoint (see structural param to widen or exclude them). Returns top-k paths ranked by path score. Result includes view_url — a dashboard deep link to the equivalent path diagram (forward-looking #v route)."),
		mcp.WithString("from_node_key", mcp.Required(), mcp.Description("Source node key OR name (e.g. 'ArenaService')")),
		mcp.WithString("to_node_key", mcp.Required(), mcp.Description("Target node key OR name (e.g. 'SpectatorService')")),
		mcp.WithNumber("max_depth", mcp.Description("Max depth (default 6)")),
		mcp.WithNumber("top_k", mcp.Description("Max paths (default 3)")),
		mcp.WithString("mode", mcp.Description("directed or connected (default directed)")),
		mcp.WithString("derivation", mcp.Description("Comma-separated derivation filter")),
		mcp.WithString("structural", mcp.Description("Structural-edge policy: none | terminals | all (default terminals — CONTAINS allowed only adjacent to path endpoints)")),
	)
}

func queryPathHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		maxDepth := intParam(args, "max_depth")
		if maxDepth == 0 {
			maxDepth = 6
		}
		topK := intParam(args, "top_k")
		if topK == 0 {
			topK = 3
		}
		mode := strParam(args, "mode")
		if mode == "" {
			mode = "directed"
		}
		var filter []string
		if d := strParam(args, "derivation"); d != "" {
			for _, s := range strings.Split(d, ",") {
				s = strings.TrimSpace(s)
				if s != "" {
					filter = append(filter, s)
				}
			}
		}
		structural := strParam(args, "structural")
		if structural == "" {
			structural = "terminals"
		}
		switch structural {
		case "none", "terminals", "all":
		default:
			return errorResult(fmt.Errorf("structural must be none|terminals|all, got %q", structural)), nil
		}
		fromKey, err := resolveKey(g, strParam(args, "from_node_key"))
		if err != nil {
			return errorResult(err), nil
		}
		toKey, err := resolveKey(g, strParam(args, "to_node_key"))
		if err != nil {
			return errorResult(err), nil
		}
		result, err := g.QueryPath(fromKey, toKey, graph.PathOptions{
			MaxDepth: maxDepth, TopK: topK, Mode: mode, DerivationFilter: filter, Structural: structural,
		})
		if err != nil {
			return errorResult(err), nil
		}

		pathSpec := viewmodel.ViewSpec{
			Scope:  viewmodel.ScopeSpec{Domain: keyDomain(fromKey), Nodes: []string{fromKey, toKey}},
			Expand: &viewmodel.ExpandSpec{Mode: "path"},
			Group:  viewmodel.GroupSpec{By: "none"},
			Layout: viewmodel.LayoutSpec{Preset: "path"},
		}
		return jsonResult(withViewURL(result, pathSpec)), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_impact
// ---------------------------------------------------------------------------

func impactTool() mcp.Tool {
	return mcp.NewTool("chronicle_impact",
		mcp.WithDescription("Analyze blast radius of a node change. Reverse dependency traversal with forward expansion to find affected endpoints and topics. Returns impacted components (with impact_score, at most top_k of them) and the affected API surface over ALL impacted components, not only the returned ones. total_impacted is the full count of impacted components before top_k was applied; truncated is true when impacts holds fewer than that. Trust scores >= 80. If result is empty or small, graph may be incomplete — search code. Result includes view_url — a dashboard deep link to the equivalent impact diagram (forward-looking #v route)."),
		mcp.WithString("node_key", mcp.Required(), mcp.Description("Node key OR name (e.g. 'OrderService' or 'data:model:orders:order')")),
		mcp.WithNumber("depth", mcp.Description("Max depth (default 4)")),
		mcp.WithString("derivation", mcp.Description("Comma-separated derivation filter")),
		mcp.WithNumber("min_score", mcp.Description("Minimum impact score (default 0.1)")),
		mcp.WithNumber("top_k", mcp.Description("Max impacted components returned (default 50, at most 500; values below 1 mean the default, values above 500 mean 500)")),
	)
}

func impactHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		depth := intParam(args, "depth")
		if depth == 0 {
			depth = 4
		}
		// A negative top_k means "all" to QueryImpact: never from a caller.
		topK := graph.ClampTopK(intParam(args, "top_k"))
		minScore := float64Param(args, "min_score")
		var filter []string
		if d := strParam(args, "derivation"); d != "" {
			for _, s := range strings.Split(d, ",") {
				s = strings.TrimSpace(s)
				if s != "" {
					filter = append(filter, s)
				}
			}
		}
		nodeKey, err := resolveKey(g, strParam(args, "node_key"))
		if err != nil {
			return errorResult(err), nil
		}
		result, err := g.QueryImpact(nodeKey, graph.ImpactOptions{
			MaxDepth: depth, MinScore: minScore, TopK: topK, DerivationFilter: filter,
		})
		if err != nil {
			return errorResult(err), nil
		}

		return jsonResult(withViewURL(result, depthSpec(viewmodel.PresetSpec("impact", keyDomain(nodeKey), nodeKey), depth))), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_schema
// ---------------------------------------------------------------------------

func schemaTool() mcp.Tool {
	return mcp.NewTool("chronicle_schema",
		mcp.WithDescription("Get the canonical type system: layers, node types, edge types with from/to layer constraints. This is the single source of truth for what's valid. Call before scanning or when unsure about valid types."),
		mcp.WithString("from_layer", mcp.Description("Filter edge types to those allowing this from_layer")),
		mcp.WithString("to_layer", mcp.Description("Filter edge types to those allowing this to_layer")),
		mcp.WithString("include", mcp.Description("Comma-separated sections to include: edges, nodes, layers. Default: all")),
	)
}

func schemaHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		fromLayer := strParam(args, "from_layer")
		toLayer := strParam(args, "to_layer")
		includeStr := strParam(args, "include")

		var include []string
		if includeStr != "" {
			for _, part := range strings.Split(includeStr, ",") {
				include = append(include, strings.TrimSpace(part))
			}
		}

		schema := g.Registry().ToSchemaJSON(fromLayer, toLayer, include)
		return jsonResult(schema), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_extraction_guide
// ---------------------------------------------------------------------------

func extractionGuideTool() mcp.Tool {
	return mcp.NewTool("chronicle_extraction_guide",
		mcp.WithDescription("Get the extraction methodology guide. Call this before scanning to learn HOW to extract entities and relationships. For valid types and constraints, call chronicle_schema()."),
		mcp.WithString("technology", mcp.Description("DEPRECATED — ignored. Use chronicle_extraction_hints for framework-specific tips.")),
	)
}

// technologyDeprecationWarned tracks whether the deprecation warning has been emitted this session.
var technologyDeprecationWarned bool

func extractionGuideHandler() server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		tech := strParam(req.GetArguments(), "technology")
		if tech != "" && !technologyDeprecationWarned {
			technologyDeprecationWarned = true
			// Log deprecation but still return the universal guide
			fmt.Fprintf(os.Stderr, "[chronicle] DEPRECATION: extraction_guide technology=%q param ignored. Use chronicle_schema() for types and chronicle_extraction_hints(technology=%q) for framework tips.\n", tech, tech)
		}
		guide := ExtractionGuide("")
		return mcp.NewToolResultText(guide), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_extraction_hints
// ---------------------------------------------------------------------------

func extractionHintsTool() mcp.Tool {
	return mcp.NewTool("chronicle_extraction_hints",
		mcp.WithDescription("Get optional framework-specific tips for mapping code patterns to Chronicle concepts. NOT authoritative — for valid types, call chronicle_schema()."),
		mcp.WithString("technology", mcp.Required(), mcp.Description("Framework: nestjs, prisma, openapi, django, spring, etc.")),
	)
}

func extractionHintsHandler() server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		tech := strParam(req.GetArguments(), "technology")
		hints := ExtractionHints(tech)
		return mcp.NewToolResultText(hints), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_instruction_packs
// ---------------------------------------------------------------------------

func instructionPacksTool() mcp.Tool {
	return mcp.NewTool("chronicle_instruction_packs",
		mcp.WithDescription("List available instruction packs for scan agents. Returns pack metadata (id, type, description, triggers) without content. Use chronicle_get_instruction_pack to fetch content."),
	)
}

func instructionPacksHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var result []map[string]any

		// Core packs (always loaded — no match section needed)
		for _, p := range prompts.AllPacks() {
			result = append(result, map[string]any{
				"id":          p.ID,
				"type":        "core",
				"description": p.Description,
				"always_load": true,
			})
		}

		// Built-in technology packs — include match sections for agent decision
		for _, tp := range prompts.ListBuiltinTechPacks() {
			entry := map[string]any{
				"id":     tp.ID,
				"type":   "builtin",
				"source": "builtin",
			}
			if tp.Match != "" {
				entry["match"] = tp.Match
			}
			result = append(result, entry)
		}

		// Project-level packs from .depbot/packs/
		if g != nil {
			packIDs, _ := g.Store().ListPackFiles()
			for _, slug := range packIDs {
				entry := map[string]any{
					"id":     slug,
					"type":   "project",
					"source": ".depbot/packs/",
				}
				// Try to extract match section from project pack
				if content, err := g.Store().LoadPackFile(slug); err == nil {
					if match := prompts.ExtractMatchSection(content); match != "" {
						entry["match"] = match
					}
				}
				result = append(result, entry)
			}
		}

		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_get_instruction_pack
// ---------------------------------------------------------------------------

func getInstructionPackTool() mcp.Tool {
	return mcp.NewTool("chronicle_get_instruction_pack",
		mcp.WithDescription("Fetch the full content of an instruction pack by ID. Use when additional framework/language instructions are needed during scanning."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Pack ID from chronicle_instruction_packs (e.g. 'framework/nestjs', 'orm/prisma')")),
	)
}

func getInstructionPackHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := strParam(req.GetArguments(), "id")

		// Special: pack authoring guide
		if id == "guide/pack_authoring" {
			return jsonResult(map[string]any{
				"id":      "guide/pack_authoring",
				"type":    "guide",
				"content": prompts.PackAuthoringGuide,
			}), nil
		}

		// Check core packs
		pack, ok := prompts.GetPack(id)
		if ok {
			return jsonResult(map[string]any{
				"id":      pack.ID,
				"type":    pack.Type,
				"content": pack.Content,
			}), nil
		}

		// 1. Project-level packs (.depbot/packs/) — highest priority
		if g != nil {
			content, err := g.Store().LoadPackFile(id)
			if err == nil && content != "" {
				return jsonResult(map[string]any{
					"id":      id,
					"type":    "project",
					"source":  "project (.depbot/packs/)",
					"content": content,
				}), nil
			}
		}

		// 2. Built-in technology packs — fallback defaults
		if content, ok := prompts.GetTechPackContent(id); ok {
			return jsonResult(map[string]any{
				"id":      id,
				"type":    "builtin",
				"content": content,
			}), nil
		}

		// 3. Legacy: check custom packs in settings table (migration compat)
		if g != nil {
			custom, err := g.Store().GetSetting("custom_pack_" + id)
			if err == nil && custom != "" {
				return jsonResult(map[string]any{
					"id":      id,
					"type":    "custom",
					"content": custom,
					"hint":    "This pack is stored in the database. Re-save it to migrate to .depbot/packs/",
				}), nil
			}
		}

		return mcp.NewToolResultText(`{"error":"unknown instruction pack: ` + id + `"}`), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_save_custom_pack
// ---------------------------------------------------------------------------

func saveCustomPackTool() mcp.Tool {
	return mcp.NewTool("chronicle_save_custom_pack",
		mcp.WithDescription("Save a custom instruction pack for this project. The pack will be used during scanning to guide extraction agents. Use chronicle_get_instruction_pack(id='guide/pack_authoring') for the authoring guide."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Pack ID (e.g. 'custom/django', 'custom/spring-boot')")),
		mcp.WithString("content", mcp.Required(), mcp.Description("Pack content in markdown format")),
	)
}

func saveCustomPackHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := strParam(req.GetArguments(), "id")
		content := strParam(req.GetArguments(), "content")

		if id == "" || content == "" {
			return mcp.NewToolResultText(`{"error":"id and content are required"}`), nil
		}

		// Validate ID
		if idErr := prompts.ValidatePackID(id); idErr != "" {
			return jsonResult(map[string]any{"error": idErr}), nil
		}

		// Validate: packs must not introduce unknown fact kinds
		invalidKinds := prompts.ValidateCustomPack(content)
		if len(invalidKinds) > 0 {
			return jsonResult(map[string]any{
				"error":         "pack introduces unknown fact kinds",
				"invalid_kinds": invalidKinds,
				"hint":          "Only use allowed kinds: endpoint, injects, provides, calls_service, calls_endpoint, uses_model, http_call, model, enum, model_relation, produces, consumes, import",
			}), nil
		}

		// Save to .depbot/packs/{slug}.md
		err := g.Store().SavePackFile(id, content)
		if err != nil {
			return mcp.NewToolResultText(`{"error":"failed to save: ` + err.Error() + `"}`), nil
		}

		return jsonResult(map[string]any{
			"status": "saved",
			"id":     id,
			"path":   g.Store().PacksDir(),
			"hint":   "Pack saved to .depbot/packs/. Add '" + id + "' to manifest tech list to load it during scans.",
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_status
// ---------------------------------------------------------------------------

func scanStatusTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_status",
		mcp.WithDescription("Get the current graph state for a domain. Returns last revision, graph statistics (node/edge counts by layer and type), and last snapshot. Use this before scanning to decide whether to do a full or incremental scan."),
		mcp.WithString("domain", mcp.Description("Domain key (from chronicle.domain.yaml). If omitted, returns a message to check the manifest.")),
	)
}

func scanStatusHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		domain := strParam(req.GetArguments(), "domain")

		// Check if this is a fresh project (no nodes at all)
		allNodes, _ := g.Store().ListNodes(store.NodeFilter{})
		isFirstRun := len(allNodes) == 0

		if domain == "" {
			// Try to detect domain from existing nodes or manifest
			if len(allNodes) > 0 {
				domain = allNodes[0].DomainKey
			}
		}

		result := map[string]any{
			"domain":  domain,
			"version": version.Version,
			"build":   version.BuildHash,
		}

		if isFirstRun {
			result["onboarding"] = map[string]any{
				"is_first_run": true,
				"message":      "This project has never been scanned. I recommend running an onboarding scan.",
				"ask_user":     "Would you like me to scan this project and build a knowledge graph? I'll discover the project structure, extract data models, code dependencies, and API surface.",
				"if_yes":       "Call chronicle_command(command='scan') to start the full scan.",
			}
			// Also include admin dashboard state (URL, or honest absence)
			result["admin_dashboard"] = adminDashboardField()
			return jsonResult(result), nil
		}

		if domain != "" {
			rev, err := g.Store().GetLatestRevision(domain)
			if err != nil {
				result["last_revision"] = nil
			} else {
				result["last_revision"] = rev
			}
			// One freshness answer for every consumer: the same report
			// chronicle_freshness and /api/freshness return, not a second
			// hand-rolled comparison that can disagree with them.
			if rep, err := FreshnessReportForDomain(g, serverRepoDir(), domain); err == nil {
				result["freshness"] = rep
			}

			stats, err := g.QueryStats(domain)
			if err == nil {
				result["graph_stats"] = stats
			}

			snap, err := g.Store().GetLatestSnapshot(domain)
			if err == nil {
				result["last_snapshot"] = snap
			}

			// Check discoveries
			discoveries, _ := g.Store().ListDiscoveries(domain, "")
			result["pending_discoveries"] = len(discoveries)

			// Check glossary
			terms, _ := g.Store().GetGlossary(domain)
			result["glossary_terms"] = len(terms)
		}

		result["admin_dashboard"] = adminDashboardField()

		return jsonResult(result), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_pool_status
// ---------------------------------------------------------------------------

func scanPoolStatusTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_pool_status",
		mcp.WithDescription("Get scan worker pool status. Read-only — does not claim work. Returns remaining, claimable, in-progress counts and spawn recommendations."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
	)
}

func scanPoolStatusHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		domain := strParam(req.GetArguments(), "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}

		run, err := g.Store().GetActiveScanRun(domain)
		if err != nil || run == nil {
			// A finished scan must satisfy the wave-loop exit condition
			// (wave_complete, nothing claimable, nothing in progress) instead
			// of erroring — agents can't otherwise tell "done" from "missing".
			if last, lerr := g.Store().GetLatestScanRun(domain); lerr == nil && last != nil && last.Status == "completed" {
				return jsonResult(map[string]any{
					"state":           "scan_complete",
					"wave_complete":   true,
					"claimable_now":   0,
					"in_progress":     0,
					"remaining_total": 0,
					"revision_id":     last.RevisionID,
					"message":         "The last scan for this domain completed — the graph is ready to query. Do not start extraction waves. For changed files use chronicle_command(command=\"update\").",
				}), nil
			}
			return errorResult(fmt.Errorf("no active scan run for domain %s — start one via chronicle_command(command=\"scan\")", domain)), nil
		}

		scanStatus, err := g.BuildScanRunStatus(run, "scan_file")
		if err != nil {
			return errorResult(err), nil
		}
		status := scanStatus.Obligations

		batchSize := graph.DefaultBatchSize
		maxWorkers := graph.MaxSpawnWorkers
		spawnCount := (status.ClaimableNow + batchSize - 1) / batchSize
		if spawnCount > maxWorkers {
			spawnCount = maxWorkers
		}
		if spawnCount < 0 {
			spawnCount = 0
		}

		allObligations, _ := g.Store().ListAllObligations(run.RevisionID)
		parentFactCount := 0
		// The scan's own rows: the structural phase keeps a standing row per
		// file, and its parent facts are not this scan's progress.
		exts, _ := g.Store().ListScanExtractions(run.RevisionID, domain)
		for _, ext := range exts {
			if strings.Contains(ext.FactsJSON, `"parent"`) {
				parentFactCount++
			}
		}

		return jsonResult(map[string]any{
			"phase":                  run.Phase,
			"scan_mode":              scanStatus.ScanMode,
			"remaining_total":        status.RemainingTotal,
			"claimable_now":          status.ClaimableNow,
			"in_progress":            status.InProgress,
			"completed":              status.Completed,
			"failed":                 status.Failed,
			"expired":                status.Expired,
			"oldest_in_progress_sec": status.OldestInProgressSec,
			"claim_ttl_minutes":      status.ClaimTTLMinutes,
			"spawn_count":            spawnCount,
			"batch_size":             batchSize,
			"max_wave_limit":         graph.ServerMaxWave,
			"votes_needed":           run.VotesNeeded,
			"scan_run_id":            run.RunID,
			"revision_id":            run.RevisionID,
			"total_obligations":      len(allObligations),
			"extractions":            scanStatus.Extractions,
			"graph":                  scanStatus.Graph,
			"quality_warnings":       scanStatus.QualityWarnings,
			"review_candidates":      scanStatus.ReviewCandidates,
			"parent_facts":           parentFactCount,
			"resolved_extractions":   run.Resolved,
			"ready_to_resolve":       scanStatus.ReadyToResolve,
			"wave_complete":          scanStatus.WaveComplete,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_save_manifest
// ---------------------------------------------------------------------------

func saveManifestTool() mcp.Tool {
	return mcp.NewTool("chronicle_save_manifest",
		mcp.WithDescription("Save the domain manifest (chronicle.domain.yaml). Use after auto-discovering the project structure — identify repos, tech stack, and domain name, then save. Auto-discover the structure; never ask the user to manually edit this file."),
		mcp.WithString("content", mcp.Required(), mcp.Description("Full YAML content for chronicle.domain.yaml")),
	)
}

func saveManifestHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		content := strParam(req.GetArguments(), "content")
		if content == "" {
			return errorResult(fmt.Errorf("content is required")), nil
		}
		path := manifestFilePath
		if path == "" {
			path = filepath.Join(paths.Dir(), "chronicle.domain.yaml")
		}
		os.MkdirAll(paths.Dir(), 0755)
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			return errorResult(err), nil
		}

		// Load the manifest and create infra nodes in the graph. The file is
		// already written at this point, but the RESPONSE must reflect
		// whether it's actually usable — a LoadFile failure here used to be
		// swallowed (`if m, err := ...; err == nil { ... }`), so a manifest
		// spelled with dead keys (e.g. the old "domain:"/"repositories:" CLI
		// skeleton — manifest.Load only recognizes "domains:") still got
		// {"status":"saved"} back, and every downstream consumer (dashboards,
		// scans) silently ran against zero domains.
		m, err := manifest.LoadFile(path)
		if err != nil {
			return errorResult(fmt.Errorf("manifest saved to %s but failed to parse: %w", path, err)), nil
		}

		// Prefer the canonical graph domain key (.Key); fall back to the
		// DISPLAY name (.Name) only when .Key is empty (list-format
		// manifests without an explicit key). Same rule as the two other
		// correct readers of this field: graph/discover.go's svcDomain
		// and internal/admin/server.go's domainFromManifest. Using .Name
		// unconditionally here made GetLatestRevision miss the revision
		// that exists under .Key (silently keeping infra nodes at
		// revision 0 on every re-save) and minted infra keys with a
		// display-string domain segment that discover.go's writer for
		// the same manifest entry never produces.
		domainKey := ""
		if len(m.Domains) > 0 {
			domainKey = m.Domains[0].DomainKey()
		}
		// Infra nodes need a revision stamped so they can survive
		// chronicle_stale_mark (last_seen_revision_id must not stay 0).
		// save_manifest runs before the first discover pass for a brand
		// new domain, so there may be no revision yet — keep 0 in that
		// case and let discover.go's later pass (which always has a real
		// revisionID) stamp it. If a revision already exists, use the
		// latest one so a re-save after scanning stays honest too.
		var revisionID int64
		if rev, err := g.Store().GetLatestRevision(domainKey); err == nil {
			revisionID = rev.RevisionID
		}
		reg := g.Registry()
		for _, infra := range m.Infrastructure {
			// Same canonical spelling discover.go writes — this handler is
			// the other writer of manifest infra nodes (SQ-Contract 3).
			// It historically skipped registryValidInfraType and stored
			// the raw manifest type on node_type; unify on the same
			// mapping discover.go uses so the key's type segment and the
			// node_type column agree no matter which writer ran last.
			validType := graph.RegistryValidInfraType(reg, infra.Type)
			keyEntry := infra
			keyEntry.Type = validType
			g.Store().UpsertNode(store.NodeRow{
				NodeKey:  graph.CanonicalNodeKey(keyEntry.InfraNodeKey(domainKey)),
				Layer:    "infra",
				NodeType: validType,
				// Raw address/name verbatim — see discover.go's infra
				// loop for why ownHostsForDomain needs this instead of
				// NodeKey's canonicalized name segment.
				QualifiedName:       infra.AddressOrName(),
				DomainKey:           domainKey,
				Name:                infra.Name,
				Status:              "active",
				FirstSeenRevisionID: revisionID,
				LastSeenRevisionID:  revisionID,
				// Raw declared type, same as discover.go's loop: without it
				// ownHostsForDomain cannot tell a declared third-party API
				// from the domain's own infrastructure.
				Metadata: graph.ManifestInfraMetadata(infra.Type),
			})
		}
		if domainKey != "" {
			if _, err := g.EnsureManifestProduct(domainKey, revisionID, m); err != nil {
				return errorResult(fmt.Errorf("manifest product: %w", err)), nil
			}
		}

		return jsonResult(map[string]string{"status": "saved", "path": path}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_reset_db
// ---------------------------------------------------------------------------

func resetDBTool() mcp.Tool {
	return mcp.NewTool("chronicle_reset_db",
		mcp.WithDescription("Reset the database — drops all tables and recreates the schema. Use when schema has changed or you want a clean re-scan. All existing graph data will be lost."),
	)
}

func resetDBHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if err := g.Store().ResetDB(); err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]string{"status": "reset", "message": "Database reset. All tables recreated. Ready for fresh scan."}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_report_discovery
// ---------------------------------------------------------------------------

func reportDiscoveryTool() mcp.Tool {
	return mcp.NewTool("chronicle_report_discovery",
		mcp.WithDescription("Report a discovery about the codebase. Use this when you learn something new during analysis that should be remembered for future scans. Categories: 'pattern' (new code pattern), 'correction' (previous extraction was wrong), 'insight' (user told you something), 'missing_edge' (relationship exists but wasn't captured), 'unknown_pattern' (code pattern you don't know how to classify)."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithString("category", mcp.Required(), mcp.Description("pattern, correction, insight, missing_edge, unknown_pattern")),
		mcp.WithString("title", mcp.Required(), mcp.Description("Short title for the discovery")),
		mcp.WithString("description", mcp.Required(), mcp.Description("Detailed description of what was discovered")),
		mcp.WithString("source", mcp.Description("Who made this discovery: claude, user, system (default: claude)")),
		mcp.WithNumber("confidence", mcp.Description("How confident 0-1 (default: 0.5)")),
		mcp.WithString("related_nodes", mcp.Description("JSON array of related node_keys")),
	)
}

func reportDiscoveryHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		source := strParam(args, "source")
		if source == "" {
			// Default to the connected client's identity (claude-code, codex,
			// cursor, ...) — discoveries must not all read as "claude".
			source = ConnectedClient()
		}
		if source == "" {
			source = "agent"
		}
		conf := float64Param(args, "confidence")
		if conf == 0 {
			conf = 0.5
		}
		relatedNodes := strParam(args, "related_nodes")
		if relatedNodes == "" {
			relatedNodes = "[]"
		}
		id, err := g.Store().AddDiscovery(store.Discovery{
			DomainKey:    strParam(args, "domain"),
			Category:     strParam(args, "category"),
			Title:        strParam(args, "title"),
			Description:  strParam(args, "description"),
			Source:       source,
			Confidence:   conf,
			RelatedNodes: relatedNodes,
		})
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"discovery_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_get_discoveries
// ---------------------------------------------------------------------------

func getDiscoveriesTool() mcp.Tool {
	return mcp.NewTool("chronicle_get_discoveries",
		mcp.WithDescription("Get previous discoveries about this codebase. Call this before scanning to learn from past analysis sessions — corrections, patterns, insights from the user, and unknown patterns that need investigation."),
		mcp.WithString("domain", mcp.Description("Domain key (optional, filters by domain)")),
		mcp.WithString("category", mcp.Description("Filter by category: pattern, correction, insight, missing_edge, unknown_pattern")),
	)
}

func getDiscoveriesHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		discoveries, err := g.Store().ListDiscoveries(strParam(args, "domain"), strParam(args, "category"))
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(discoveries), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_admin_url
// ---------------------------------------------------------------------------

func adminURLTool() mcp.Tool {
	return mcp.NewTool("chronicle_admin_url",
		mcp.WithDescription("Get the admin dashboard URL. The dashboard shows the knowledge graph, MCP request log, discoveries, and scan metrics in a web browser."),
	)
}

func adminURLHandler() server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if adminPortValue == AdminPortNone {
			return jsonResult(map[string]any{
				"running": false,
				"message": adminUnavailableMessage(),
			}), nil
		}
		port := adminPortValue
		if port == 0 {
			port = 4200
		}
		url := fmt.Sprintf("http://localhost:%d", port)
		return jsonResult(map[string]any{
			"url":     url,
			"port":    port,
			"message": fmt.Sprintf("Admin dashboard is running at %s — open in browser to see the knowledge graph, MCP requests, discoveries, and scan metrics.", url),
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_define_term
// ---------------------------------------------------------------------------

func defineTermTool() mcp.Tool {
	return mcp.NewTool("chronicle_define_term",
		mcp.WithDescription("Define or update a domain language term. Use this to build the project's ubiquitous language glossary. Include anti-patterns to detect naming violations in the codebase."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithString("term", mcp.Required(), mcp.Description("The canonical term (e.g. 'Order', 'Merchant', 'User')")),
		mcp.WithString("description", mcp.Required(), mcp.Description("What this term means in the domain")),
		mcp.WithString("context", mcp.Description("Bounded context (e.g. 'ordering', 'payments', 'auth')")),
		mcp.WithString("aliases", mcp.Description("JSON array of acceptable aliases: [\"Purchase\", \"Booking\"]")),
		mcp.WithString("anti_patterns", mcp.Description("JSON array of names that should NOT be used: [\"Buy\", \"Transaction\"]")),
		mcp.WithString("examples", mcp.Description("JSON array of correct usage examples: [\"OrderService\", \"OrderResolver\"]")),
	)
}

func defineTermHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		t := store.DomainTerm{
			DomainKey:   strParam(args, "domain"),
			Term:        strParam(args, "term"),
			Description: strParam(args, "description"),
			Context:     strParam(args, "context"),
		}
		// Parse JSON arrays
		if s := strParam(args, "aliases"); s != "" {
			json.Unmarshal([]byte(s), &t.Aliases)
		}
		if s := strParam(args, "anti_patterns"); s != "" {
			json.Unmarshal([]byte(s), &t.AntiPatterns)
		}
		if s := strParam(args, "examples"); s != "" {
			json.Unmarshal([]byte(s), &t.Examples)
		}
		id, err := g.Store().UpsertTerm(t)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"term_id": id, "term": t.Term}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_get_glossary
// ---------------------------------------------------------------------------

func getGlossaryTool() mcp.Tool {
	return mcp.NewTool("chronicle_get_glossary",
		mcp.WithDescription("Get the domain language glossary. Returns all defined terms with their aliases, anti-patterns, and descriptions. Use this to understand the project's ubiquitous language."),
		mcp.WithString("domain", mcp.Description("Domain key (optional)")),
	)
}

func getGlossaryHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		terms, err := g.Store().GetGlossary(strParam(req.GetArguments(), "domain"))
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(terms), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_check_language
// ---------------------------------------------------------------------------

func checkLanguageTool() mcp.Tool {
	return mcp.NewTool("chronicle_check_language",
		mcp.WithDescription("Check the knowledge graph for domain language violations. Scans all node names against anti-patterns defined in the glossary. Returns warnings for naming inconsistencies."),
		mcp.WithString("domain", mcp.Description("Domain key (optional)")),
	)
}

func checkLanguageHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		violations, err := g.Store().CheckLanguage(strParam(req.GetArguments(), "domain"))
		if err != nil {
			return errorResult(err), nil
		}
		if violations == nil {
			violations = []store.LanguageViolation{}
		}
		return jsonResult(map[string]any{
			"violations": violations,
			"total":      len(violations),
			"clean":      len(violations) == 0,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_mcp_identity — distinctive MCP build fingerprint
// ---------------------------------------------------------------------------

func mcpIdentityTool() mcp.Tool {
	return mcp.NewTool("chronicle_mcp_identity",
		mcp.WithDescription("Return the running Chronicle MCP server identity: release codename, capability fingerprint, and scan-contract flags. Call before every scan to verify the MCP binary is current — not just semver."),
	)
}

func mcpIdentityHandler() server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		version.StampBuildTime()
		payload := version.IdentityMap()
		payload["connected_client"] = ConnectedClient()
		return jsonResult(payload), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_command — unified command executor
// ---------------------------------------------------------------------------

func commandTool() mcp.Tool {
	return mcp.NewTool("chronicle_command",
		mcp.WithDescription("Execute a Chronicle command. Available commands: scan, query, data, language, impact, deps, path, services, status, version, help. The user may type '/chronicle-scan' or 'chronicle scan' — call this tool with the command name."),
		mcp.WithString("command", mcp.Required(), mcp.Description("Command name: scan, query, data, language, impact, deps, path, services, status, version, help")),
	)
}

func commandHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cmd := strParam(req.GetArguments(), "command")

		if cmd == "version" || cmd == "mcp" || cmd == "mcp-version" || cmd == "mcp_version" {
			version.StampBuildTime()
			payload := version.IdentityMap()
			payload["command"] = "version"
			payload["message"] = "Show the banner to the user. Compare release_codename and fingerprint before scanning."
			return jsonResult(payload), nil
		}

		// Check for custom override in project settings
		instructions := ""
		if customGuideStore != nil {
			if custom, err := customGuideStore.GetSetting("prompt_" + cmd); err == nil && custom != "" {
				instructions = custom
			}
		}
		if instructions == "" && cmd == "scan" && !clientSupportsSubagents() {
			// No Task tool on this client (Codex, Cursor, ...) — serve the
			// solo workflow: same pool mechanics, agent extracts itself.
			instructions = soloScanCommand()
		}
		if instructions == "" {
			var ok bool
			instructions, ok = CommandInstructions[cmd]
			if !ok {
				instructions = CommandInstructions["help"]
			}
		}
		return jsonResult(map[string]any{
			"command":      cmd,
			"instructions": instructions,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_diagram_build
// ---------------------------------------------------------------------------

func diagramBuildTool() mcp.Tool {
	return mcp.NewTool("chronicle_diagram_build",
		mcp.WithDescription(`Build a diagram that answers one architecture question, from the graph, through the view engine — and get it back in three forms at once: "mermaid" (paste into an answer, a PR, a wiki page), "text" (structured, evidence per element) and "url" (the same view live in the dashboard). Every element carries provenance (confidence, evidence count, file:line); hidden nodes are listed with reasons; arrows fold graph edges ("HTTP ×3"). An empty or partial answer (no path, nothing depends on target, a service with no components) says so in "notes" — always an array, empty when there is nothing to explain.

PRIMARY: preset (+ target). Presets are the questions:
- c1      — who is outside and how do we touch them (system box, external systems, declared infra)
- c2      — which deployable containers exist and how they talk (services, topics inside their broker, protocol on every arrow)
- c3      — how one container is built (target = service key or name; modules, components, endpoints, boundary)
- deps    — what target depends on (target = node key), grouped by service
- impact  — what breaks if target changes (target = node key); subject on top, dependents below
- path    — how A reaches B (target = "A,B" node keys), left→right
- flow    — one flow's composition (target = flow node key)
- data     — data models framed by the service that owns them ("owner unknown" frame for the rest), model references as arrows
- api      — who provides each endpoint (framed by its service) and who calls it (the calling components, framed by theirs)
- services — services and how they talk, collapsed
- flows    — a LIST, not a picture: "table" (service → endpoint → handler → flow) in "markdown" and "text"; mermaid is empty
Alternative: view_spec — a full ViewSpec {"scope":{"domain","service"|"nodes"|"flow"},"expand":{"direction","depth","edges","mode":"neighbors|path"},"filter":{"layers","edge_kinds","exclude_types","name","min_confidence"},"group":{"by":"service|module|layer|domain|none"},"collapse":bool,"layout":{"preset"}}.
Or node_keys — a custom selection of real nodes (edges discovered). Everything drawn comes from the graph; there is no hand-authored diagram.

The diagram is also announced to the human's open dashboard as a card they can open; "live.dashboard_open" says whether a dashboard reported in the last 90 s — when false, hand the human the "url". Mark what matters with "marks": the named elements are colored and captioned in the dashboard, the mermaid and the text.`),
		mcp.WithString("title", mcp.Required(), mcp.Description("Diagram title")),
		mcp.WithString("preset", mcp.Description("Named question: c1|c2|c3|deps|impact|path|flow|data|api|services|flows")),
		mcp.WithString("target", mcp.Description("Subject for c3 (service key or name), deps/impact/flow (node key), path (\"A,B\")")),
		mcp.WithString("domain", mcp.Description("Domain key (defaults to the graph's largest domain)")),
		mcp.WithString("view_spec", mcp.Description("Full ViewSpec JSON (view algebra: scope/expand/filter/group/collapse/layout). Used when preset is empty; takes priority over node_keys.")),
		mcp.WithString("node_keys", mcp.Description("JSON array of graph node keys — a custom selection; edges between them are discovered from the graph")),
		mcp.WithString("marks", mcp.Description(`JSON object {"<node or edge key>": {"kind": "breaks|changed|focus|note", "note": "≤200 characters"}} — annotate real elements of the answer: what breaks, what changes, where to look. Marks never add elements: keys this view does not draw come back in "unplaced" (add view_spec.pin or pick deps/impact), keys the graph lacks in "missing". view_spec.marks is accepted too; this parameter wins on the same key; at most 50 after merging.`)),
	)
}

// adminBaseURL returns the absolute base URL of the admin dashboard,
// matching the URL construction used by chronicle_admin_url. Under
// AdminPortNone it still resolves to the default port — view deep links
// need SOME base, and the default is where a later-started dashboard listens.
func adminBaseURL() string {
	port := adminPortValue
	if port <= 0 {
		port = 4200
	}
	return fmt.Sprintf("http://localhost:%d", port)
}

// adminDashboardField is what chronicle_scan_status reports as
// "admin_dashboard": the URL when a dashboard runs (or core's default), the
// honest no-dashboard message under AdminPortNone.
func adminDashboardField() string {
	if adminPortValue == AdminPortNone {
		return adminUnavailableMessage()
	}
	return adminBaseURL()
}

func diagramBuildHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		title := strParam(args, "title")
		if title == "" {
			return errorResult(fmt.Errorf("title is required")), nil
		}
		domain := strParam(args, "domain")
		preset := strParam(args, "preset")
		target := strParam(args, "target")
		viewSpecRaw := strParam(args, "view_spec")

		var nodeKeys []string
		if raw := strParam(args, "node_keys"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &nodeKeys); err != nil {
				return errorResult(fmt.Errorf("invalid node_keys JSON: %w", err)), nil
			}
		}
		if preset == "" && viewSpecRaw == "" && len(nodeKeys) == 0 {
			return errorResult(fmt.Errorf("one of 'preset', 'view_spec' or 'node_keys' is required")), nil
		}

		// Every request is a ViewSpec — the diagram IS the spec evaluated
		// against the graph, and the URL is the spec itself (#v/<spec>): no
		// session to lose, the dashboard rebuilds the view on open.
		var spec viewmodel.ViewSpec
		switch {
		case preset != "":
			if !viewmodel.IsPreset(preset) {
				return errorResult(fmt.Errorf("unknown preset %q (want one of %s)", preset, strings.Join(viewmodel.Presets, "|"))), nil
			}
			if domain == "" {
				domain = largestDomain(g.Store())
			}
			spec = viewmodel.PresetSpec(preset, domain, target)
		case viewSpecRaw != "":
			if err := json.Unmarshal([]byte(viewSpecRaw), &spec); err != nil {
				return errorResult(fmt.Errorf("invalid view_spec JSON: %w", err)), nil
			}
			if spec.Scope.Domain == "" {
				spec.Scope.Domain = domain
			}
			if spec.Scope.Domain == "" {
				spec.Scope.Domain = largestDomain(g.Store())
			}
		default:
			// A view is single-domain: keys from several domains cannot
			// share one diagram here (Chronicle Pro's federation views can).
			domains := map[string]bool{}
			for _, k := range nodeKeys {
				if d := keyDomain(k); d != "" {
					domains[d] = true
				}
			}
			if len(domains) > 1 {
				var list []string
				for d := range domains {
					list = append(list, d)
				}
				sort.Strings(list)
				return errorResult(fmt.Errorf("node_keys span %d domains (%s); a view is single-domain — pass one domain's keys, or use the Pro federation presets", len(list), strings.Join(list, ", "))), nil
			}
			if domain == "" {
				domain = keyDomain(nodeKeys[0])
			}
			if domain == "" {
				domain = largestDomain(g.Store())
			}
			spec = viewmodel.ViewSpec{
				Scope:  viewmodel.ScopeSpec{Domain: domain, Nodes: nodeKeys},
				Group:  viewmodel.GroupSpec{By: "none"},
				Layout: viewmodel.LayoutSpec{Preset: "custom"},
			}
		}

		if raw := strParam(args, "marks"); raw != "" {
			var extra map[string]viewmodel.Mark
			if err := json.Unmarshal([]byte(raw), &extra); err != nil {
				return errorResult(fmt.Errorf("invalid marks JSON: %w", err)), nil
			}
			spec.Marks = mergeMarks(spec.Marks, extra)
		}

		view, err := viewmodel.BuildView(g.Store(), spec)
		if err != nil {
			return errorResult(fmt.Errorf("build view: %w", err)), nil
		}
		view.Title = title
		level := spec.Layout.Preset
		if level == "" {
			level = "custom"
		}

		url := viewSpecURL(view.Spec)
		placed := view.PlacedMarks()
		missing := view.Missing
		if missing == nil {
			missing = []string{}
		}
		unplaced := view.Unplaced
		if unplaced == nil {
			unplaced = []string{}
		}
		notes := view.Notes
		if notes == nil {
			notes = []string{}
		}
		out := map[string]any{
			"title":       title,
			"level":       level,
			"url":         url,
			"mermaid":     viewmodel.RenderMermaid(view),
			"text":        viewmodel.RenderText(view),
			"node_count":  len(view.Nodes),
			"group_count": len(view.Groups),
			"edge_count":  len(view.Edges),
			"missing":     missing,
			"unplaced":    unplaced,
			"notes":       notes,
			"marks":       placed,
		}
		if len(view.Hidden) > 0 {
			out["hidden"] = view.Hidden
		}
		if view.Table != nil {
			out["table"] = view.Table
			out["markdown"] = viewmodel.RenderMarkdown(view)
		}
		out["live"] = publishLiveDiagram(g.Store(), live.SourceMCP, live.Diagram{
			Title: title, Level: level, Target: target, Domain: view.Spec.Scope.Domain, URL: url, Spec: view.Spec,
			Counts: live.Counts{Nodes: len(view.Nodes), Groups: len(view.Groups), Edges: len(view.Edges), Hidden: hiddenCount(view.Hidden)},
			Marks:  len(placed),
		})
		return jsonResult(out), nil
	}
}

// largestDomain picks the domain with the most active nodes — the default
// scope when a caller names none (a single-repo store has exactly one).
func largestDomain(st *store.Store) string {
	nodes, err := st.ListNodes(store.NodeFilter{})
	if err != nil {
		return ""
	}
	counts := map[string]int{}
	for _, n := range nodes {
		if n.Status == "active" {
			counts[n.DomainKey]++
		}
	}
	best, bestN := "", -1
	for d, c := range counts {
		if c > bestN || (c == bestN && d < best) {
			best, bestN = d, c
		}
	}
	return best
}

// ---------------------------------------------------------------------------
// chronicle_salience_explain
// ---------------------------------------------------------------------------

func salienceExplainTool() mcp.Tool {
	return mcp.NewTool("chronicle_salience_explain",
		mcp.WithDescription("Explain why a node renders the way it does on diagrams: the resolved tier/render_mode at a diagram level plus the layer-by-layer salience trace (type policy, role claim + confidence, path noise class, boundary promotion). Use when a node is unexpectedly hidden or shown."),
		mcp.WithString("node_key", mcp.Required(), mcp.Description("Node key to explain")),
		mcp.WithString("level", mcp.Description("Diagram level: default|c2|c3|focus|data|... (default: default)")),
	)
}

func salienceExplainHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		nodeKey := strParam(args, "node_key")
		if nodeKey == "" {
			return errorResult(fmt.Errorf("node_key is required")), nil
		}
		ex, err := viewmodel.ExplainSalience(g.Store(), nodeKey, strParam(args, "level"))
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(ex), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_domain_list
// ---------------------------------------------------------------------------

func domainListTool() mcp.Tool {
	return mcp.NewTool("chronicle_domain_list",
		mcp.WithDescription("List all domains in the knowledge graph with metadata. Returns domain name and node count. Use to understand project structure before building overview diagrams."),
	)
}

func domainListHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		domains, err := g.Store().GetDomains()
		if err != nil {
			return errorResult(err), nil
		}

		result := make([]map[string]any, 0, len(domains))
		for _, d := range domains {
			nodes, err := g.Store().ListNodes(store.NodeFilter{Domain: d, Status: "active"})
			if err != nil {
				continue
			}
			result = append(result, map[string]any{
				"domain":     d,
				"node_count": len(nodes),
			})
		}

		return jsonResult(map[string]any{"domains": result, "count": len(result)}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_resolve_context
// ---------------------------------------------------------------------------

func resolveContextTool() mcp.Tool {
	return mcp.NewTool("chronicle_resolve_context",
		mcp.WithDescription("Resolve the main knowledge context for a domain. Call this at the start of a conversation to determine which context to use for queries. Returns the context matching the 'main' git ref."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
	)
}

func resolveContextHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}

		c, err := g.Store().GetContextByRef(domain, "main")
		if err != nil {
			return jsonResult(map[string]any{
				"context": nil,
				"message": "No context found. Run chronicle scan first.",
			}), nil
		}
		return jsonResult(map[string]any{
			"context_id":       c.ContextID,
			"context_name":     c.Name,
			"head_revision_id": c.HeadRevisionID,
			"head_commit_sha":  c.HeadCommitSHA,
			"status":           c.Status,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_context_list
// ---------------------------------------------------------------------------

func contextListTool() mcp.Tool {
	return mcp.NewTool("chronicle_context_list",
		mcp.WithDescription("List all knowledge contexts for a domain. Returns contexts with their status, head revision, and git ref."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
	)
}

func contextListHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}

		contexts, err := g.Store().ListContexts(domain)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(contexts), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_context_create
// ---------------------------------------------------------------------------

func contextCreateTool() mcp.Tool {
	return mcp.NewTool("chronicle_context_create",
		mcp.WithDescription("Create a new knowledge context for a domain. Use this to create branch-specific contexts for isolated graph work. Optionally fork from an existing context by providing base_context_id and base_revision_id."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithString("name", mcp.Required(), mcp.Description("Context name (e.g. 'main', 'feature/auth-refactor')")),
		mcp.WithString("git_ref", mcp.Required(), mcp.Description("Git ref this context tracks (e.g. 'main', 'feature/auth')")),
		mcp.WithNumber("base_context_id", mcp.Description("Context ID to fork from (optional)")),
		mcp.WithNumber("base_revision_id", mcp.Description("Revision ID to fork from (optional)")),
	)
}

func contextCreateHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		name := strParam(args, "name")
		gitRef := strParam(args, "git_ref")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		if name == "" {
			return errorResult(fmt.Errorf("name is required")), nil
		}
		if gitRef == "" {
			return errorResult(fmt.Errorf("git_ref is required")), nil
		}

		baseContextID := int64Param(args, "base_context_id")
		baseRevisionID := int64Param(args, "base_revision_id")

		id, err := g.Store().CreateContext(domain, name, gitRef, baseContextID, baseRevisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"context_id": id}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_context_archive
// ---------------------------------------------------------------------------

func contextArchiveTool() mcp.Tool {
	return mcp.NewTool("chronicle_context_archive",
		mcp.WithDescription("Archive a knowledge context. Archived contexts are no longer active but their data is preserved. Use when a branch is merged or abandoned."),
		mcp.WithNumber("context_id", mcp.Required(), mcp.Description("Context ID to archive")),
	)
}

func contextArchiveHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		contextID := int64Param(args, "context_id")
		if contextID == 0 {
			return errorResult(fmt.Errorf("context_id is required")), nil
		}

		err := g.Store().ArchiveContext(contextID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"archived": true}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_changelog_query
// ---------------------------------------------------------------------------

func changelogQueryTool() mcp.Tool {
	return mcp.NewTool("chronicle_changelog_query",
		mcp.WithDescription("Query the changelog for a context. Returns a list of changes (node/edge creates, updates, deletes) with optional filters on entity key and revision range. Use to see what changed between revisions."),
		mcp.WithNumber("context_id", mcp.Required(), mcp.Description("Context ID to query changelog for")),
		mcp.WithString("entity_key", mcp.Description("Filter by entity key (node_key or edge_key)")),
		mcp.WithNumber("from_revision", mcp.Description("Include only changes from this revision onward")),
		mcp.WithNumber("to_revision", mcp.Description("Include only changes up to this revision")),
	)
}

func changelogQueryHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		contextID := int64Param(args, "context_id")
		if contextID == 0 {
			return errorResult(fmt.Errorf("context_id is required")), nil
		}

		entityKey := strParam(args, "entity_key")
		fromRevision := int64Param(args, "from_revision")
		toRevision := int64Param(args, "to_revision")

		entries, err := g.Store().QueryChangelog(contextID, entityKey, fromRevision, toRevision)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(entries), nil
	}
}
