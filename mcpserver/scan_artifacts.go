package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// ---------------------------------------------------------------------------
// chronicle_scan_checkout_batch — orchestrator claims work for artifact-pool wave
// ---------------------------------------------------------------------------

func scanCheckoutBatchTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_checkout_batch",
		mcp.WithDescription("Claim up to limit scan_file obligations and return a slim checkout for artifact-pool extractors. Orchestrator-only — subagents must NOT call this."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("limit", mcp.Description("Max obligations to claim (default 8)")),
		mcp.WithString("obligation_type", mcp.Description("Obligation type (default scan_file)")),
		mcp.WithBoolean("include_fact_schema", mcp.Description("If true, inline fact_schema in response (default false — use fact_schema_path to save context)")),
		mcp.WithBoolean("include_items", mcp.Description("If true, inline items[] in response (default false — read items_path to save context)")),
	)
}

func scanCheckoutBatchHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		limit := intParam(args, "limit")
		if limit <= 0 {
			limit = graph.DefaultBatchSize
		}
		effectiveLimit := graph.EffectiveCheckoutLimit(limit)
		obligationType := strParam(args, "obligation_type")
		if obligationType == "" {
			obligationType = "scan_file"
		}

		run, err := g.Store().GetActiveScanRun(domain)
		if err != nil || run == nil {
			if last, lerr := g.Store().GetLatestScanRun(domain); lerr == nil && last != nil && last.Status == "completed" {
				return errorResult(fmt.Errorf("no active scan run for domain %s — the last scan completed and the graph is ready to query; do not check out extraction work", domain)), nil
			}
			return errorResult(fmt.Errorf("no active scan run for domain %s — start one via chronicle_command(command=\"scan\")", domain)), nil
		}

		batches, err := g.ScanCheckoutBatches(run.RevisionID, obligationType, limit)
		if err != nil {
			return errorResult(err), nil
		}
		if len(batches) == 0 {
			return jsonResult(map[string]any{"item_count": 0, "items": []any{}}), nil
		}
		batch := batches[0]

		factSchema := prompts.FactSchema + agentFactSchemaNotes
		schemaName := "fact_schema.md"
		if obligationType == "trace_flow" {
			factSchema = prompts.FlowTracing
			schemaName = "flow_schema.md"
		}
		schemaPath := filepath.Join(batch.WorkDir, schemaName)
		if err := os.WriteFile(schemaPath, []byte(factSchema), 0o644); err != nil {
			return errorResult(fmt.Errorf("write schema: %w", err)), nil
		}

		resp := map[string]any{
			"revision_id":              run.RevisionID,
			"domain":                   domain,
			"scan_mode":                "artifact-pool",
			"outbox_dir":               batch.OutboxDir,
			"work_dir":                 batch.WorkDir,
			"fact_schema_path":         schemaPath,
			"items_path":               batch.ItemsPath,
			"item_count":               batch.ItemCount,
			"requested_limit":          limit,
			"effective_limit":          effectiveLimit,
			"truncated":                batch.Truncated || limit > effectiveLimit,
			"remaining_after_checkout": batch.RemainingAfter,
			"artifact_filename":        "path/with/slashes → path__with__slashes.json",
			"artifact_facts_fmt":       "facts must be a JSON array of fact objects (same as fact_schema output), not a string",
			"deterministic_hint":       "each item may include deterministic_candidates_path — read and merge with LLM facts",
		}
		if boolParam(args, "include_items") {
			resp["items"] = batch.Items
		}
		if boolParam(args, "include_fact_schema") {
			resp["fact_schema"] = factSchema
		}
		return jsonResult(resp), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_commit_scan_outbox — orchestrator commits extractor artifacts to DB
// ---------------------------------------------------------------------------

// hasFlowFacts reports whether a facts JSON array contains a flow fact.
// Parses rather than substring-matches: artifact JSON arrives in whatever
// formatting the agent used (pretty-printed, key-reordered).
func hasFlowFacts(factsJSON string) bool {
	var facts []struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(factsJSON), &facts); err != nil {
		return false
	}
	for _, f := range facts {
		if f.Kind == "flow" {
			return true
		}
	}
	return false
}

// flowGate knows which files of a revision are being read for flow tracing
// (phase 2): only their answers may carry flow facts.
type flowGate struct {
	files map[string]bool
	ids   map[int64]bool
}

func newFlowGate(g *graph.Graph, revisionID int64) flowGate {
	fg := flowGate{files: map[string]bool{}, ids: map[int64]bool{}}
	obs, err := g.Store().ListAllObligations(revisionID)
	if err != nil {
		return fg
	}
	for _, o := range obs {
		if o.ObligationType == "trace_flow" {
			fg.files[o.TargetKey] = true
			fg.ids[o.ObligationID] = true
		}
	}
	return fg
}

func (fg flowGate) allows(filePath string, obligationID int64) bool {
	return fg.files[filePath] || (obligationID > 0 && fg.ids[obligationID])
}

// cleanModelFacts is the one gate between a model's answer and the store:
// origin is stripped, unknown kinds dropped, the count capped. Flow facts
// survive only for a file with a trace_flow obligation (phase 2).
func cleanModelFacts(g *graph.Graph, fg flowGate, filePath string, obligationID int64, factsJSON string) (string, int, error) {
	return graph.CleanModelFactsNoted(factsJSON, fg.allows(filePath, obligationID), func(raw json.RawMessage, code, detail string) {
		var head struct {
			Kind string `json:"kind"`
			Line int    `json:"line"`
		}
		_ = json.Unmarshal(raw, &head)
		g.Ledger().Add(graph.Disposition{File: filePath, Line: head.Line, Kind: head.Kind, Origin: graph.OriginModel, Stage: graph.StageClean,
			Raw: raw, Outcome: graph.OutcomeDropped, Code: code, Detail: detail})
	})
}

func commitScanOutboxTool() mcp.Tool {
	return mcp.NewTool("chronicle_commit_scan_outbox",
		mcp.WithDescription("Import extraction JSON artifacts from .depbot/scan-outbox/{revision_id}/ into the database and satisfy obligations. Orchestrator-only single-writer commit step after a wave finishes."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithBoolean("remove_after", mcp.Description("Remove imported artifact files after success (default true)")),
	)
}

// OutboxCommitResult is the outcome of CommitScanOutbox. The JSON names are
// the chronicle_commit_scan_outbox tool's result keys.
type OutboxCommitResult struct {
	// Field order is alphabetical by JSON key: the handler used to marshal a
	// map, so this keeps its output byte-identical.
	Deduped int    `json:"deduped"`
	Dir     string `json:"dir"`
	// DroppedFacts counts model facts removed by CleanModelFacts.
	DroppedFacts int      `json:"dropped_facts,omitempty"`
	ErrorMsgs    []string `json:"error_msgs"`
	Errors       int      `json:"errors"`
	Imported     int      `json:"imported"`
	// ModelEmpty lists the files whose answer held no fact and to which the
	// deterministic merge added at least one.
	ModelEmpty []string `json:"model_empty,omitempty"`
	// EmptyRereads lists the files whose fresh answer was empty where the stored
	// reading of the same revision and blob held facts: that reading was kept
	// (and its row's metadata.empty_rereads incremented), not overwritten.
	EmptyRereads []string `json:"empty_rereads,omitempty"`
	// ModelFacts is, per file, how many of the model's facts survived the
	// cleaner (counted before the parser's facts are merged in).
	ModelFacts map[string]int `json:"model_facts,omitempty"`
	// ModelFactKinds is, per file, how many of those facts there are of each kind.
	ModelFactKinds map[string]map[string]int `json:"model_fact_kinds,omitempty"`
	// DroppedByFile is, per file, how many of the model's facts the cleaner
	// removed (the sum is DroppedFacts).
	DroppedByFile map[string]int `json:"dropped_by_file,omitempty"`
	// UnstatedFiles lists the files whose answer in this commit put no new
	// reading of the file into the store: the row was deduplicated against a
	// reading already there (which keeps its own status), or only a flow row was
	// written. Such a file's earlier facts stand; they must not be staled.
	UnstatedFiles []string `json:"unstated_files,omitempty"`
	RowsWritten   int      `json:"rows_written"`
}

// CommitScanOutbox imports every artifact in <chronicleDir>/scan-outbox/<revisionID>/
// for domain and satisfies obligations. It depends only on its arguments (no
// request context, no paths globals) so the MCP handler and a headless CLI
// share one commit path.
func CommitScanOutbox(g *graph.Graph, chronicleDir, domain string, revisionID int64, removeAfter bool) (*OutboxCommitResult, error) {
	return commitScanOutbox(g, chronicleDir, domain, revisionID, removeAfter, false)
}

// CommitFreshScanOutbox replaces prior readings when a headless run explicitly
// rereads a file. The default agent outbox retains first-writer deduplication.
func CommitFreshScanOutbox(g *graph.Graph, chronicleDir, domain string, revisionID int64, removeAfter bool) (*OutboxCommitResult, error) {
	return commitScanOutbox(g, chronicleDir, domain, revisionID, removeAfter, true)
}

func commitScanOutbox(g *graph.Graph, chronicleDir, domain string, revisionID int64, removeAfter, fresh bool) (*OutboxCommitResult, error) {
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", revisionID))
	entries, err := os.ReadDir(outboxDir)
	if err != nil {
		return nil, fmt.Errorf("read outbox %s: %w", outboxDir, err)
	}

	// Load manifest tech list for AST rule selection (best-effort; empty → defaults).
	var manifestTech []string
	if m, err := manifest.LoadFile(filepath.Join(chronicleDir, "chronicle.domain.yaml")); err == nil {
		manifestTech = m.Tech
	}

	fg := newFlowGate(g, revisionID)
	imported := 0
	rowsWritten := 0
	deduped := 0
	droppedFacts := 0
	var modelEmpty []string
	var emptyRereads []string
	modelFactCounts := map[string]int{}
	modelFactKinds := map[string]map[string]int{}
	droppedByFile := map[string]int{}
	stated := map[string]bool{}   // a non-flow row was written for the file
	answered := map[string]bool{} // an answer for the file reached the store
	errors := 0
	var errMsgs []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(outboxDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			errors++
			continue
		}

		ext, err := parseOutboxArtifact(data)
		if err != nil {
			errors++
			errMsgs = append(errMsgs, entry.Name()+": invalid json: "+err.Error())
			continue
		}
		if ext.FilePath == "" || ext.Status == "" {
			errors++
			errMsgs = append(errMsgs, entry.Name()+": missing file_path or status")
			continue
		}
		factsJSON, err := factsJSONString(ext.Facts)
		if err != nil {
			errors++
			errMsgs = append(errMsgs, ext.FilePath+": "+err.Error())
			continue
		}

		// What a model may send: no origin, schema kinds only, a bounded count.
		// Before the merge, which is the only writer of origin.
		// An answer over the cap closes the file as failed (row, obligations,
		// artifact) so the run goes on and the next run reads it again.
		var overCap error
		factsJSON, dropped, err := cleanModelFacts(g, fg, ext.FilePath, ext.ObligationID, factsJSON)
		if err != nil {
			overCap = err
			ext.Status, ext.FromType, factsJSON = "failed", "", ""
			ext.ErrorMessage, ext.Error = err.Error(), ""
		}
		droppedFacts += dropped
		if dropped > 0 {
			droppedByFile[ext.FilePath] += dropped
		}

		// Phase-2 flow artifacts are saved under role="flow" and skip the
		// AST merge: prepended AST import facts used to flip the artifact's
		// primary kind to "import", making the dedup match the phase-1 row
		// and silently discard the flow facts (otopoint field finding).
		// Detection must PARSE the facts — agents write pretty-printed JSON
		// (`"kind": "flow"` with a space), a compact substring check misses it.
		isFlow := hasFlowFacts(factsJSON)

		// Merge server-side AST facts with LLM facts for TypeScript and Prisma files.
		// This ensures deterministic AST imports/from_type are present regardless of
		// extractor model quality (evidence-first principle).
		// An answer that says there is nothing to extract (no_runtime_architecture,
		// config_only, type_only) does not erase what the parser found: the merge
		// runs for those too, and a file that then holds facts is "extracted".
		if overCap == nil {
			modelFactCounts[ext.FilePath] = countFactsJSON(factsJSON)
			if kinds := countFactKinds(factsJSON); len(kinds) > 0 {
				modelFactKinds[ext.FilePath] = kinds
			}
		}
		if mergesASTFacts[ext.Status] && !isFlow {
			modelFacts := countFactsJSON(factsJSON)
			factsJSON, ext.FromType, ext.Status = mergeParserFacts(g, ext.FilePath, ext.Status, factsJSON, ext.FromType, manifestTech)
			// An import alone is not something the model missed: the parser
			// states every import of every file.
			if modelFacts == 0 && hasNonImportFact(factsJSON) {
				modelEmpty = append(modelEmpty, ext.FilePath)
			}
		}

		errMsg := ext.ErrorMessage
		if errMsg == "" {
			errMsg = ext.Error
		}
		dom := domain
		if ext.Domain != "" {
			dom = ext.Domain
		}

		role := "single"
		switch {
		case isFlow:
			role = "flow"
		case ext.VoteGroup != "":
			role = "llm_vote"
		}
		blob := ext.BlobSHA
		if blob == "" {
			// MCP agent path: the artifact does not say what it read. The file
			// on disk now is the best answer; unreadable stays "" (unknown —
			// never reused by another revision).
			blob, _ = gitutil.FileBlobSHA(graph.ProjectRoot(), ext.FilePath)
		}
		var extID int64
		var written bool
		if fresh {
			var keptPrior bool
			extID, written, keptPrior, err = g.Store().ReplaceExtractionAtReport(revisionID, dom, ext.FilePath, blob, ext.Status, ext.FromType, factsJSON, errMsg, role, ext.VoteGroup, ext.VoteIndex)
			if keptPrior {
				// An empty re-read of unchanged content: the reading that held
				// facts stays; the discrepancy is on its row and in the result.
				emptyRereads = append(emptyRereads, ext.FilePath)
				fmt.Fprintf(os.Stderr, "[chronicle] empty re-read of %s (revision %d): kept the earlier reading that held facts\n", ext.FilePath, revisionID)
			}
		} else {
			extID, written, err = g.Store().SaveExtractionAt(revisionID, dom, ext.FilePath, blob, ext.Status, ext.FromType, factsJSON, errMsg, role, ext.VoteGroup, ext.VoteIndex)
		}
		if err != nil {
			errors++
			if len(errMsgs) < 3 {
				errMsgs = append(errMsgs, ext.FilePath+": "+err.Error())
			}
			continue
		}
		answered[ext.FilePath] = true
		if written && role != "flow" && overCap == nil {
			stated[ext.FilePath] = true
		}
		if written {
			rowsWritten++
			// Who asserted these facts: the resolver stamps it on the evidence.
			if ext.Model != "" {
				if err := g.Store().UpdateExtractionMetadata(extID, map[string]any{"model": ext.Model}); err != nil {
					errors++
					if len(errMsgs) < 3 {
						errMsgs = append(errMsgs, ext.FilePath+": "+err.Error())
					}
					continue
				}
			}
		} else {
			deduped++
		}

		_ = g.SatisfyFileObligation(revisionID, ext.FilePath)
		_ = g.Store().SatisfyObligation(revisionID, "scan_file", ext.FilePath)
		_ = g.Store().SatisfyObligation(revisionID, "trace_flow", ext.FilePath)
		if ext.ObligationID > 0 {
			_ = g.Store().SatisfyObligationByID(ext.ObligationID)
		}

		if removeAfter {
			_ = os.Remove(path)
		}
		if overCap != nil {
			errors++
			errMsgs = append(errMsgs, ext.FilePath+": "+overCap.Error())
			continue
		}
		imported++
	}

	if run, _ := g.Store().GetActiveScanRun(domain); run != nil {
		for i := 0; i < imported; i++ {
			g.Store().IncrementScanRunExtracted(run.RunID)
		}
	}

	var unstated []string
	for p := range answered {
		if !stated[p] {
			unstated = append(unstated, p)
		}
	}
	sort.Strings(unstated)
	return &OutboxCommitResult{
		UnstatedFiles:  unstated,
		Imported:       imported,
		RowsWritten:    rowsWritten,
		Deduped:        deduped,
		Errors:         errors,
		Dir:            outboxDir,
		ErrorMsgs:      errMsgs,
		DroppedFacts:   droppedFacts,
		DroppedByFile:  droppedByFile,
		ModelEmpty:     modelEmpty,
		EmptyRereads:   emptyRereads,
		ModelFacts:     modelFactCounts,
		ModelFactKinds: modelFactKinds,
	}, nil
}

// mergeParserFacts is the one place the parser's deterministic facts join a
// file's answer, for every way an answer reaches the store (outbox commit,
// batch report, single report). A status that says there is nothing to extract
// (no_runtime_architecture, config_only, type_only) does not erase what the
// parser found, and a file that then holds facts is "extracted". Flow answers
// and other statuses come back as they are.
func mergeParserFacts(g *graph.Graph, filePath, status, factsJSON, fromType string, manifestTech []string) (string, string, string) {
	if !mergesASTFacts[status] || hasFlowFacts(factsJSON) {
		return factsJSON, fromType, status
	}
	factsJSON, fromType = graph.MergeASTFactsJSONNoted(filePath, factsJSON, fromType, manifestTech, g.Ledger())
	if status != "extracted" && countFactsJSON(factsJSON) > 0 {
		status = "extracted"
	}
	return factsJSON, fromType, status
}

// loadManifestTech reads the tech list of the domain manifest in chronicleDir
// (best-effort; empty selects the default rules).
func loadManifestTech(chronicleDir string) []string {
	if m, err := manifest.LoadFile(filepath.Join(chronicleDir, "chronicle.domain.yaml")); err == nil {
		return m.Tech
	}
	return nil
}

// mergesASTFacts are the artifact statuses whose file gets the parser's facts.
var mergesASTFacts = map[string]bool{
	"extracted": true, "no_runtime_architecture": true, "config_only": true, "type_only": true,
}

// hasNonImportFact reports whether a JSON array of facts holds a fact of a
// kind other than import.
func hasNonImportFact(factsJSON string) bool {
	var fs []struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal([]byte(factsJSON), &fs) != nil {
		return false
	}
	for _, f := range fs {
		if f.Kind != "import" {
			return true
		}
	}
	return false
}

// countFactsJSON is the number of elements of a JSON array of facts.
// countFactKinds counts the facts of an answer by their "kind" (the model's
// facts only: it is called before the parser's facts are merged in).
func countFactKinds(factsJSON string) map[string]int {
	var fs []struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal([]byte(factsJSON), &fs) != nil {
		return nil
	}
	out := map[string]int{}
	for _, f := range fs {
		if f.Kind != "" {
			out[f.Kind]++
		}
	}
	return out
}

func countFactsJSON(factsJSON string) int {
	var fs []json.RawMessage
	if json.Unmarshal([]byte(factsJSON), &fs) != nil {
		return 0
	}
	return len(fs)
}

func commitScanOutboxHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		revisionID := int64Param(args, "revision_id")
		removeAfter := true
		if v, ok := args["remove_after"].(bool); ok {
			removeAfter = v
		}
		if domain == "" || revisionID == 0 {
			return errorResult(fmt.Errorf("domain and revision_id are required")), nil
		}

		res, err := CommitScanOutbox(g, paths.DirAt(graph.ProjectRoot()), domain, revisionID, removeAfter)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(res), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_file_extracted_batch — orchestrator commits multiple files in one call
// ---------------------------------------------------------------------------

func fileExtractedBatchTool() mcp.Tool {
	return mcp.NewTool("chronicle_file_extracted_batch",
		mcp.WithDescription("Report extraction results for multiple files in one call. Orchestrator-only in artifact-pool mode — EXCEPT when the client cannot write outbox files (read-only sandbox): then this is the supported extraction-reporting path. Each item: {file_path, status, from_type, facts, obligation_id}. status MUST be one of: extracted, no_runtime_architecture, config_only, type_only, generated, skipped, failed. facts may be a JSON array or a pre-encoded JSON string. Check the per-item 'failures' array in the response and fix+resubmit failed items."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Required(), mcp.Description("Current revision ID")),
		mcp.WithString("items", mcp.Required(), mcp.Description("JSON array of file_extracted payloads")),
	)
}

func fileExtractedBatchHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		revisionID := int64Param(args, "revision_id")
		itemsJSON := strParam(args, "items")
		if domain == "" || revisionID == 0 || itemsJSON == "" {
			return errorResult(fmt.Errorf("domain, revision_id, and items are required")), nil
		}

		var items []map[string]any
		if err := json.Unmarshal([]byte(itemsJSON), &items); err != nil {
			return errorResult(fmt.Errorf("invalid items JSON: %w", err)), nil
		}

		committed := 0
		droppedFacts := 0
		var failures []string
		for _, item := range items {
			item["revision_id"] = float64(revisionID)
			item["domain"] = domain
			res, dropped, err := commitOneFileExtractedCounting(g, ctx, item)
			droppedFacts += dropped
			if err != nil {
				failures = append(failures, fmt.Sprintf("%v: %v", item["file_path"], err))
				continue
			}
			if res != nil && res.IsError {
				// Surface the REAL per-item error — a bare "tool error" is
				// unactionable and killed the 2026-07-18 Codex field run.
				failures = append(failures, fmt.Sprintf("%v: %s", item["file_path"], errorResultText(res)))
				continue
			}
			committed++
		}

		return jsonResult(map[string]any{
			"committed":     committed,
			"total":         len(items),
			"failures":      failures,
			"dropped_facts": droppedFacts,
		}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_mark_failed — orchestrator marks stuck obligations failed
// ---------------------------------------------------------------------------

func scanMarkFailedTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_mark_failed",
		mcp.WithDescription("Mark a scan obligation as failed/skipped and clear its claim. Orchestrator-only salvage action."),
		mcp.WithNumber("obligation_id", mcp.Required(), mcp.Description("Obligation ID to mark failed")),
		mcp.WithString("reason", mcp.Description("Failure reason")),
	)
}

func scanMarkFailedHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		obligationID := int64Param(args, "obligation_id")
		reason := strParam(args, "reason")
		if obligationID == 0 {
			return errorResult(fmt.Errorf("obligation_id is required")), nil
		}
		if reason == "" {
			reason = "orchestrator_mark_failed"
		}
		if err := g.Store().MarkObligationFailed(obligationID, reason); err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{"obligation_id": obligationID, "status": "skipped"}), nil
	}
}

// ---------------------------------------------------------------------------
// chronicle_scan_review_candidates — post-resolve review pass file list
// ---------------------------------------------------------------------------

func scanReviewCandidatesTool() mcp.Tool {
	return mcp.NewTool("chronicle_scan_review_candidates",
		mcp.WithDescription("List files that may need a second extraction pass after resolve (low confidence or unresolved refs)."),
		mcp.WithString("domain", mcp.Required(), mcp.Description("Domain key")),
		mcp.WithNumber("revision_id", mcp.Description("Revision ID (defaults to active scan run)")),
	)
}

// validExtractionStatus mirrors the scan_extractions CHECK constraint so
// agents get a named-values error instead of a SQLite constraint failure.
var validExtractionStatus = map[string]bool{
	"extracted": true, "no_runtime_architecture": true, "config_only": true,
	"type_only": true, "generated": true, "skipped": true, "failed": true,
	"resolved": true,
}

// errorResultText extracts the human-readable message from an error result.
func errorResultText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok && tc.Text != "" {
			return tc.Text
		}
	}
	return "unknown error"
}

func commitOneFileExtracted(g *graph.Graph, ctx context.Context, item map[string]any) (*mcp.CallToolResult, error) {
	res, _, err := commitOneFileExtractedCounting(g, ctx, item)
	return res, err
}

// commitOneFileExtractedCounting also reports how many model facts were dropped.
func commitOneFileExtractedCounting(g *graph.Graph, ctx context.Context, item map[string]any) (*mcp.CallToolResult, int, error) {
	filePath, _ := item["file_path"].(string)
	status, _ := item["status"].(string)
	revisionID := int64Param(item, "revision_id")
	domain, _ := item["domain"].(string)
	if filePath == "" || status == "" || revisionID == 0 || domain == "" {
		return errorResult(fmt.Errorf("each item needs file_path, status, revision_id, domain")), 0, nil
	}
	// Validate status HERE with an actionable message — the store's CHECK
	// constraint otherwise surfaces as an opaque SQLite error the agent
	// cannot self-correct on (2026-07-18 Codex field test: "ok" → dead run).
	if !validExtractionStatus[status] {
		return errorResult(fmt.Errorf("invalid status %q — allowed: extracted, no_runtime_architecture, config_only, type_only, generated, skipped, failed", status)), 0, nil
	}

	fromType, _ := item["from_type"].(string)
	// facts may arrive as a pre-encoded JSON string OR as a plain JSON array
	// (the natural shape for agents). The old string-only assertion silently
	// DROPPED array facts — every LLM fact of a run vanished.
	factsJSON, _ := item["facts"].(string)
	if factsJSON == "" {
		if raw, ok := item["facts"]; ok && raw != nil {
			if b, err := json.Marshal(raw); err == nil && string(b) != "null" && string(b) != `""` {
				factsJSON = string(b)
			}
		}
	}
	errorMsg, _ := item["error_message"].(string)
	if errorMsg == "" {
		errorMsg, _ = item["error"].(string)
	}
	voteGroup, _ := item["vote_group"].(string)
	voteIndex := int(int64Param(item, "vote_index"))
	obligationID := int64Param(item, "obligation_id")

	factsJSON, dropped, cerr := cleanModelFacts(g, newFlowGate(g, revisionID), filePath, obligationID, factsJSON)
	if cerr != nil {
		return errorResult(fmt.Errorf("%s: %w", filePath, cerr)), 0, nil
	}

	// Same server-side AST merge as the outbox commit path — clients reporting
	// via batch (read-only sandboxes) must not get systematically worse graphs.
	// Flow artifacts skip the merge for the same reason the outbox path does.
	if mergesASTFacts[status] {
		factsJSON, fromType, status = mergeParserFacts(g, filePath, status, factsJSON, fromType, loadManifestTech(paths.Dir()))
	}

	var id int64
	var err error
	if voteGroup != "" {
		id, err = g.SaveFileExtractionWithVote(revisionID, domain, filePath, status, fromType, factsJSON, errorMsg, "llm_vote", voteGroup, voteIndex)
	} else {
		id, err = g.SaveFileExtraction(revisionID, domain, filePath, status, fromType, factsJSON, errorMsg)
	}
	if err != nil {
		return errorResult(err), 0, nil
	}
	recordScanCoverage(g, domain, filePath, status)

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
	return jsonResult(out), dropped, nil
}

func scanReviewCandidatesHandler(g *graph.Graph) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strParam(args, "domain")
		if domain == "" {
			return errorResult(fmt.Errorf("domain is required")), nil
		}
		revisionID := int64Param(args, "revision_id")
		if revisionID == 0 {
			run, err := g.Store().GetActiveScanRun(domain)
			if err != nil || run == nil {
				return errorResult(fmt.Errorf("no active scan run for domain %s", domain)), nil
			}
			revisionID = run.RevisionID
		}

		candidates, err := g.ScanReviewCandidates(domain, revisionID)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(map[string]any{
			"revision_id": revisionID,
			"domain":      domain,
			"candidates":  candidates,
			"count":       len(candidates),
		}), nil
	}
}

// agentFactSchemaNotes is what an orchestrating agent needs to know beyond the schema the model scan reads: how to
// write the artifact and what each file status means. The model scan gets the compact schema only (its window is
// small and its output is parsed by the scan itself); an agent reads this file as its only guide, so the notes
// travel with it, outside the schema's size budget.
const agentFactSchemaNotes = `

# Notes for the extracting agent (not part of the model schema)

Output MUST be a valid JSON array of fact objects. Each item matches exactly one template above. Do not output
explanations and do not invent new ` + "`kind`" + ` values.

## status parameter

- ` + "`\"extracted\"`" + ` - at least one architectural fact found
- ` + "`\"type_only\"`" + ` - only type/interface declarations, no runtime code
- ` + "`\"config_only\"`" + ` - only configuration (webpack, tsconfig, jest)
- ` + "`\"generated\"`" + ` - auto-generated code (swagger, codegen)
- ` + "`\"no_runtime_architecture\"`" + ` - no architectural behavior (pure UI with no service/API calls)

Never mark a file as ` + "`type_only`" + ` if it contains service calls, persistence calls, HTTP calls, event publishing, or
request handlers. A file of pure logic with no external effects has no facts: return ` + "`no_runtime_architecture`" + ` with
an empty list.
`
