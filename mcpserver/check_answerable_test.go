package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/validate"
	mcplib "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// productionAnswerableHandler is the handler exactly as Tools() registers it
// (repoDir "" — freshness falls back to the server's repo dir), with the
// server repo dir pointed at dir.
func productionAnswerableHandler(t *testing.T, g *graph.Graph, dir string) server.ToolHandlerFunc {
	t.Helper()
	prev := paths.GitDir()
	paths.SetGitDir(dir)
	t.Cleanup(func() { paths.SetGitDir(prev) })
	for _, st := range Tools(g) {
		if st.Tool.Name == "chronicle_check_answerable" {
			if _, ok := st.Tool.InputSchema.Properties["repo_dir"]; ok {
				t.Fatal("chronicle_check_answerable still takes a caller-controlled repo_dir")
			}
			return st.Handler
		}
	}
	t.Fatal("chronicle_check_answerable not registered")
	return nil
}

func answerableCall(t *testing.T, h server.ToolHandlerFunc, args map[string]any) AnswerabilityResult {
	t.Helper()
	var req mcplib.CallToolRequest
	req.Params.Arguments = args
	raw, err := h(context.Background(), req)
	if err != nil || raw.IsError {
		t.Fatalf("check_answerable: err=%v res=%+v", err, raw)
	}
	var res AnswerabilityResult
	if err := json.Unmarshal([]byte(raw.Content[0].(mcplib.TextContent).Text), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func hasReason(res AnswerabilityResult, sub string) bool {
	for _, r := range res.Reasons {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

// seedAnswerable: a scan revision at HEAD with one evidenced node.
func seedAnswerable(t *testing.T, g *graph.Graph, repoDir string) (int64, string) {
	t.Helper()
	rev, err := g.Store().CreateRevision("orders", "", gitHead(t, repoDir), "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	key := "service:service:orders:orders-api"
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: key, Layer: "service", NodeType: "service", DomainKey: "orders", Name: "OrdersAPI"}, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNodeEvidence(key, validate.EvidenceInput{
		TargetKind: "node", SourceKind: "file", ExtractorID: "chronicle-scan",
		ExtractorVersion: "1.0", AssertionKind: "declaration", Locator: "a.ts:1", Confidence: 0.9, RevisionID: rev,
	}); err != nil {
		t.Fatal(err)
	}
	return rev, key
}

// Production path: no repo_dir argument. Freshness must still be consulted, so
// a commit made after the scan makes the graph stale, not "answerable".
func TestCheckAnswerable_ProductionPathConsultsFreshness(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	seedAnswerable(t, g, repoDir)

	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if !res.Answerable || res.Status != "answerable" || res.Freshness == nil {
		t.Fatalf("fresh evidenced graph: want answerable with a freshness report, got %+v", res)
	}

	if err := os.WriteFile(filepath.Join(repoDir, "b.ts"), []byte("export const b = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "b.ts"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "b"}} {
		if out, err := exec.Command("git", append([]string{"-C", repoDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	res = answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || res.Status != "partial" || !hasReason(res, "relative to git HEAD") {
		t.Fatalf("stale graph: want partial/answerable=false with a HEAD reason, got %+v", res)
	}
}

func TestCheckAnswerable_UnfinishedScanAndUnresolvedExtractions(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	st := g.Store()

	runID, err := st.CreateScanRun(rev, "orders")
	if err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || res.Status != "partial" || !hasReason(res, "not finished") {
		t.Fatalf("open scan run: got %+v", res)
	}

	if _, err := st.SaveExtraction(rev, "orders", "a.ts", "extracted", "typescript", `[]`, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteScanRun(runID); err != nil {
		t.Fatal(err)
	}
	res = answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || !hasReason(res, "not yet resolved") || hasReason(res, "not finished") {
		t.Fatalf("unresolved extraction: got %+v", res)
	}

	if err := st.MarkExtractionsResolved(rev, "orders"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveExtraction(rev, "orders", "b.ts", "failed", "typescript", `[]`, "boom"); err != nil {
		t.Fatal(err)
	}
	res = answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || !hasReason(res, "failed extraction") {
		t.Fatalf("failed file: got %+v", res)
	}
}

func TestCheckAnswerable_FailedScanRun(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	if _, err := g.Store().CreateScanRun(rev, "orders"); err != nil {
		t.Fatal(err)
	}
	// Nothing in the store API marks a run failed except reset; set it the way
	// a failed run reads, through a second connection to the same file.
	raw, err := sql.Open("sqlite", filepath.Join(repoDir, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE scan_runs SET status='failed'`); err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || !hasReason(res, "failed in phase") {
		t.Fatalf("failed scan run: got %+v", res)
	}
}

// One verified node must not make a graph "complete": the score is a ratio.
func TestCheckAnswerable_CompletenessIsARatio(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: "service:service:orders:bare", Layer: "service", NodeType: "service", DomainKey: "orders", Name: "Bare"}, rev); err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if (res.CompletenessScore == nil || *res.CompletenessScore != 0.5) || res.Answerable {
		t.Fatalf("1 evidenced + 1 bare node: want score 0.5 and not answerable, got score %v answerable %v reasons %v", res.CompletenessScore, res.Answerable, res.Reasons)
	}
}

func TestCheckAnswerableAndCertifyHandlers(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	sha := gitHead(t, repoDir)

	// Empty graph is unanswerable.
	var req mcplib.CallToolRequest
	req.Params.Arguments = map[string]any{"domain": "orders"}
	rawRes, err := checkAnswerableHandler(g, repoDir)(context.Background(), req)
	if err != nil || rawRes.IsError {
		t.Fatalf("empty check failed: err=%v res=%+v", err, rawRes)
	}
	var res AnswerabilityResult
	if err := json.Unmarshal([]byte(rawRes.Content[0].(mcplib.TextContent).Text), &res); err != nil {
		t.Fatal(err)
	}
	if res.Answerable || res.Status != "unanswerable" {
		t.Fatalf("expected unanswerable on empty graph, got %+v", res)
	}

	// Add a node with file evidence (draft, not certified) and matching HEAD revision.
	revID, err := g.Store().CreateRevision("orders", "", sha, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	nodeKey := "service:service:orders:orders-api"
	if _, err := g.UpsertNode(validate.NodeInput{
		NodeKey: nodeKey, Layer: "service", NodeType: "service", DomainKey: "orders", Name: "OrdersAPI",
	}, revID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNodeEvidence(nodeKey, validate.EvidenceInput{
		TargetKind: "node", SourceKind: "file", ExtractorID: "chronicle-scan",
		ExtractorVersion: "1.0", AssertionKind: "declaration", Locator: "a.ts:1", Confidence: 0.9, RevisionID: revID,
	}); err != nil {
		t.Fatal(err)
	}

	// With require_certified=true, a draft node is rejected as unanswerable.
	req.Params.Arguments = map[string]any{
		"domain":            "orders",
		"target":            nodeKey,
		"require_certified": true,
	}
	rawRes, err = checkAnswerableHandler(g, repoDir)(context.Background(), req)
	if err != nil || rawRes.IsError {
		t.Fatalf("draft check failed: err=%v res=%+v", err, rawRes)
	}
	res = AnswerabilityResult{}
	_ = json.Unmarshal([]byte(rawRes.Content[0].(mcplib.TextContent).Text), &res)
	if res.Answerable || res.Status != "unanswerable" || res.TargetCertification != "draft" {
		t.Fatalf("expected draft unanswerable when require_certified=true, got %+v", res)
	}

	// Human certifies the node through chronicle_certify.
	var certReq mcplib.CallToolRequest
	certReq.Params.Arguments = map[string]any{
		"target_kind": "node",
		"target_key":  "OrdersAPI",
		"decision":    "certified",
		"reviewer":    "alex",
		"reason":      "verified service boundary",
	}
	certRaw, err := certifyHandler(g)(context.Background(), certReq)
	if err != nil || certRaw.IsError {
		t.Fatalf("certifyHandler failed: err=%v res=%+v", err, certRaw)
	}

	// Now require_certified=true succeeds with answerable + completeness_score == 1.0.
	rawRes, err = checkAnswerableHandler(g, repoDir)(context.Background(), req)
	if err != nil || rawRes.IsError {
		t.Fatalf("certified check failed: err=%v res=%+v", err, rawRes)
	}
	res = AnswerabilityResult{}
	_ = json.Unmarshal([]byte(rawRes.Content[0].(mcplib.TextContent).Text), &res)
	if !res.Answerable || res.Status != "answerable" || res.TargetCertification != "certified" {
		t.Fatalf("expected certified answerable, got %+v", res)
	}

	// Rejecting the target flips answerability back to unanswerable.
	certReq.Params.Arguments = map[string]any{
		"target_kind": "node",
		"target_key":  "OrdersAPI",
		"decision":    "rejected",
		"reviewer":    "alex",
		"reason":      "deprecated",
	}
	if certRaw, err := certifyHandler(g)(context.Background(), certReq); err != nil || certRaw.IsError {
		t.Fatalf("reject certifyHandler failed: err=%v res=%+v", err, certRaw)
	}
	req.Params.Arguments = map[string]any{
		"domain":            "orders",
		"target":            nodeKey,
		"require_certified": false,
	}
	rawRes, err = checkAnswerableHandler(g, repoDir)(context.Background(), req)
	if err != nil || rawRes.IsError {
		t.Fatalf("rejected check failed: err=%v res=%+v", err, rawRes)
	}
	res = AnswerabilityResult{}
	_ = json.Unmarshal([]byte(rawRes.Content[0].(mcplib.TextContent).Text), &res)
	if res.Answerable || res.Status != "unanswerable" || res.TargetCertification != "rejected" {
		t.Fatalf("expected rejected unanswerable, got %+v", res)
	}
}

func TestCheckAnswerable_UnreadableCoverageHasUnknownCompleteness(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	seedAnswerable(t, g, repoDir)
	raw, err := sql.Open("sqlite", filepath.Join(repoDir, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("DROP TABLE graph_evidence"); err != nil {
		t.Fatal(err)
	}

	for _, args := range []map[string]any{
		{"domain": "orders"},
		{"target": "service:service:orders:orders-api"},
	} {
		var req mcplib.CallToolRequest
		req.Params.Arguments = args
		res, err := h(context.Background(), req)
		if err != nil || res.IsError {
			t.Fatalf("check: %v %v", res, err)
		}
		var payload struct {
			Status       string   `json:"status"`
			Completeness *float64 `json:"completeness_score"`
			Reasons      []string `json:"reasons"`
		}
		body := res.Content[0].(mcplib.TextContent).Text
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Status == "answerable" || payload.Completeness != nil || !strings.Contains(strings.Join(payload.Reasons, "\n"), "evidence coverage could not be read") {
			score := "unknown"
			if payload.Completeness != nil {
				score = fmt.Sprint(*payload.Completeness)
			}
			t.Errorf("%v: status=%s completeness=%s reasons=%v", args, payload.Status, score, payload.Reasons)
		}
	}
}
