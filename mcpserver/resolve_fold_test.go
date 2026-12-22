package mcpserver

import (
	"encoding/json"
	"fmt"
	"github.com/alexdx2/chronicle-core/paths"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
)

// foldStand is a repository with one source file, a graph with a twin pair of nodes for it, and the revision at a
// commit the test names the mode of.
type foldStand struct {
	g    *graph.Graph
	s    *store.Store
	rev  int64
	keys []string
}

func newFoldStand(t *testing.T, mode string) *foldStand {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "ribbon.ts"), []byte("export const r = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setProjectRootForTest(t, dir)
	g := newTestGraphAt(t, dir)
	s := g.Store()
	rev, err := s.CreateRevision("d", "", "abc123", "manual", mode, "{}")
	if err != nil {
		t.Fatal(err)
	}
	st := &foldStand{g: g, s: s, rev: rev}
	for _, typ := range []string{"module", "provider"} {
		n := store.NodeRow{NodeKey: "code:" + typ + ":d:src/ribbon", Layer: "code", NodeType: typ, DomainKey: "d",
			Name: "ribbon", FilePath: "src/ribbon.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
		if _, err := s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
		st.keys = append(st.keys, n.NodeKey)
	}
	return st
}

func (st *foldStand) folded(t *testing.T) int {
	t.Helper()
	n := 0
	for _, k := range st.keys {
		if node, err := st.s.GetNodeByKey(k); err == nil && node.Status == "deleted" {
			n++
		}
	}
	return n
}

func (st *foldStand) resolve(t *testing.T) {
	t.Helper()
	callToolText(t, resolveExtractionsHandler(st.g), map[string]any{"revision_id": float64(st.rev), "domain": "d", "allow_degraded": true})
}

// The twin fold runs once, on the resolve that closes an MCP full scan (the domain's active scan run in
// phase2_resolve), whatever mode the commit's revision holds: a revision an incremental writer claimed first keeps
// "incremental" at equal rank, and the full workflow on it must still fold (item 45).
func TestMCPFullScanFoldsTwinsOnceOnTheClosingResolve(t *testing.T) {
	st := newFoldStand(t, "incremental")
	runID, err := st.s.CreateScanRun(st.rev, "d")
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"phase1_resolve", "endpoint_reconcile"} {
		if err := st.s.TransitionScanRun(runID, phase, 0); err != nil {
			t.Fatal(err)
		}
		st.resolve(t)
		if n := st.folded(t); n != 0 {
			t.Fatalf("the %s resolve folded %d twins: only the closing resolve folds", phase, n)
		}
	}
	if err := st.s.TransitionScanRun(runID, "phase2_resolve", 0); err != nil {
		t.Fatal(err)
	}
	st.resolve(t)
	if n := st.folded(t); n != 1 {
		t.Fatalf("the closing resolve folded %d of the two twins, want 1", n)
	}
	if run, _ := st.s.GetActiveScanRun("d"); run != nil {
		t.Errorf("the scan run is still active: %+v", run)
	}
	// every later resolve of the revision is an ordinary one: nothing folds again, nothing moves
	st.resolve(t)
	if n := st.folded(t); n != 1 {
		t.Errorf("a later resolve changed the fold: %d folded", n)
	}
}

// A scan that closes without a resolve (the user skips flow tracing) folds where it completes the run.
func TestMCPFullScanThatSkipsFlowsFoldsAtTheCheckpoint(t *testing.T) {
	st := newFoldStand(t, "incremental")
	runID, err := st.s.CreateScanRun(st.rev, "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.s.TransitionScanRun(runID, "phase2_confirm", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := applyCheckpointAnswer(st.g, runID, "phase1_summary", "skip flows"); err != nil {
		t.Fatal(err)
	}
	if n := st.folded(t); n != 1 {
		t.Fatalf("skipping flows folded %d of the two twins, want 1", n)
	}
}

// An update (incremental) workflow has no scan run, so its resolve never folds, and neither does a resolve of a
// revision whose mode says full when no MCP full scan is closing.
func TestMCPUpdateResolveDoesNotFoldTwins(t *testing.T) {
	for _, mode := range []string{"incremental", "full"} {
		t.Run(mode, func(t *testing.T) {
			st := newFoldStand(t, mode)
			st.resolve(t)
			if n := st.folded(t); n != 0 {
				t.Errorf("%s revision with no scan run: %d twins folded, want 0", mode, n)
			}
		})
	}
}

// The documented phase-2 sequence (mcpserver/stages.go), through the handlers an agent calls: the checkpoint
// answer that confirms flow tracing, scan_next_file (which names a trigger file), scan_checkout_batch
// (obligation_type trace_flow), commit_scan_outbox, resolve, scan_next_file ("should return done=true"). Every
// trigger file is traced, the closing resolve folds once and completes the run (item 53). The file scan_next_file
// names used to be claimed with a lease no checkout could hand out again, so one obligation stayed open and the
// run never closed (item 64; the same at HEAD).
func TestMCPDocumentedPhase2SequenceFoldsOnTheResolveAfterTheLastFlow(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d trigger files", n), func(t *testing.T) {
			st := newFoldStand(t, "incremental")
			root := paths.Root()
			files := []string{"src/ribbon.ts"}
			for i := 2; i <= n; i++ {
				f := fmt.Sprintf("src/flow%d.ts", i)
				if err := os.WriteFile(filepath.Join(root, f), []byte(fmt.Sprintf("export const f%d = %d;\n", i, i)), 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			runID, err := st.s.CreateScanRun(st.rev, "d")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.s.TransitionScanRun(runID, "phase2_confirm", n); err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if _, err := st.s.CreateObligation(st.rev, "d", "trace_flow", f, "trigger file"); err != nil {
					t.Fatal(err)
				}
			}

			// the checkpoint answer confirms flow tracing; a resolve with a flow open is an ordinary one
			callToolText(t, scanConfirmHandler(st.g), map[string]any{"scan_run_id": float64(runID), "checkpoint_id": "phase1_summary", "answer": "yes"})
			st.resolve(t)
			if k := st.folded(t); k != 0 {
				t.Fatalf("a resolve with %d flows open folded %d twins", n, k)
			}

			next := callToolText(t, scanNextFileHandler(st.g), map[string]any{"domain": "d"})
			if !strings.Contains(next, `"action":"trace_flow"`) {
				t.Fatalf("scan_next_file in phase2_extract: %s, want a trace_flow action", next)
			}
			batch := callToolText(t, scanCheckoutBatchHandler(st.g), map[string]any{"domain": "d", "obligation_type": "trace_flow", "limit": float64(8), "include_items": true})
			var checkout struct {
				ItemCount int    `json:"item_count"`
				OutboxDir string `json:"outbox_dir"`
				Items     []struct {
					FilePath string `json:"file_path"`
				} `json:"items"`
			}
			if err := json.Unmarshal([]byte(batch), &checkout); err != nil {
				t.Fatalf("checkout answer: %v: %s", err, batch)
			}
			if checkout.ItemCount != n {
				t.Fatalf("checkout_batch handed out %d of %d trigger files: %s", checkout.ItemCount, n, batch)
			}
			for _, it := range checkout.Items {
				writeOutboxArtifact(t, checkout.OutboxDir, it.FilePath, "extracted", "", []map[string]any{{
					"kind": "flow", "flow_name": "Flow of " + it.FilePath, "trigger": "POST /" + strings.TrimSuffix(filepath.Base(it.FilePath), ".ts"),
					"method": "run", "requires": []string{}, "steps": []string{"do the work"},
				}}, "d", st.rev)
			}
			commit := callToolText(t, commitScanOutboxHandler(st.g), map[string]any{"domain": "d", "revision_id": float64(st.rev), "remove_after": false})
			if pending, _ := st.s.CountPendingObligations(st.rev, "trace_flow"); pending != 0 {
				t.Fatalf("%d trace_flow obligations still open after the commit: %s", pending, commit)
			}

			rows, err := st.s.ListExtractions(st.rev, "d")
			if err != nil {
				t.Fatal(err)
			}
			flows := 0
			for _, r := range rows {
				if strings.Contains(r.FactsJSON, `"kind":"flow"`) {
					flows++
				}
			}
			if flows != n {
				t.Fatalf("%d of %d trigger files were traced", flows, n)
			}

			st.resolve(t)
			if k := st.folded(t); k != 1 {
				t.Fatalf("the resolve after the last flow folded %d of the two twins, want 1", k)
			}
			if run, _ := st.s.GetActiveScanRun("d"); run != nil {
				t.Errorf("the scan run is still active after the closing resolve: %+v", run)
			}
			out := callToolText(t, scanNextFileHandler(st.g), map[string]any{"domain": "d"})
			if !strings.Contains(out, `"done":true`) {
				t.Errorf("scan_next_file after the closing resolve: %s, want done=true", out)
			}
			st.resolve(t)
			if k := st.folded(t); k != 1 {
				t.Errorf("a later resolve changed the fold: %d folded", k)
			}
		})
	}
}

// Round 3f, item 71: a trace_flow obligation claimed five times is exhausted. scan_next_file used to peek past the
// sweep ClaimObligations makes, so CountPendingObligations kept counting it and the run waited in phase2_extract
// forever (answer "wait", no closing resolve). The peek runs the same sweep: the run moves on and the resolve
// closes it.
func TestMCPExhaustedTraceFlowObligationDoesNotHoldTheRunInPhase2(t *testing.T) {
	st := newFoldStand(t, "incremental")
	runID, err := st.s.CreateScanRun(st.rev, "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.s.TransitionScanRun(runID, "phase2_confirm", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.s.CreateObligation(st.rev, "d", "trace_flow", "src/ribbon.ts", "trigger file"); err != nil {
		t.Fatal(err)
	}
	if err := st.s.Exec(`UPDATE scan_obligations SET attempt_count = 5 WHERE revision_id = ? AND obligation_type = 'trace_flow'`, st.rev); err != nil {
		t.Fatal(err)
	}
	callToolText(t, scanConfirmHandler(st.g), map[string]any{"scan_run_id": float64(runID), "checkpoint_id": "phase1_summary", "answer": "yes"})

	next := callToolText(t, scanNextFileHandler(st.g), map[string]any{"domain": "d"})
	if strings.Contains(next, `"action":"wait"`) || strings.Contains(next, `"action":"trace_flow"`) {
		t.Fatalf("scan_next_file with only an exhausted trace_flow obligation: %s, want it to move on to the resolve", next)
	}
	st.resolve(t)
	if run, _ := st.s.GetActiveScanRun("d"); run != nil {
		t.Errorf("the scan run is still active after the closing resolve: phase %s", run.Phase)
	}
}

// Round 3g, item 78: the resolve's own checks run the exhausted-obligation sweep too. Two trigger files are traced
// and the third trace_flow obligation was claimed five times; the documented order resolve -> scan_next_file ->
// snapshot_create must close the run at the FIRST resolve (no "scan incomplete"), fold once, and scan_next_file
// then answers done.
func TestMCPFirstResolveClosesTheRunWhenAnExhaustedTraceFlowObligationIsStillOpen(t *testing.T) {
	st := newFoldStand(t, "incremental")
	runID, err := st.s.CreateScanRun(st.rev, "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.s.TransitionScanRun(runID, "phase2_confirm", 3); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"src/ribbon.ts", "src/flow2.ts", "src/flow3.ts"} {
		if _, err := st.s.CreateObligation(st.rev, "d", "trace_flow", f, "trigger file"); err != nil {
			t.Fatal(err)
		}
	}
	open, err := st.s.ListOpenObligations(st.rev)
	if err != nil || len(open) != 3 {
		t.Fatalf("setup: %v %d", err, len(open))
	}
	for _, o := range open[:2] {
		if err := st.s.SatisfyObligationByID(o.ObligationID); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.s.Exec(`UPDATE scan_obligations SET attempt_count = 5 WHERE obligation_id = ?`, open[2].ObligationID); err != nil {
		t.Fatal(err)
	}
	callToolText(t, scanConfirmHandler(st.g), map[string]any{"scan_run_id": float64(runID), "checkpoint_id": "phase1_summary", "answer": "yes"})

	out := callToolText(t, resolveExtractionsHandler(st.g), map[string]any{"revision_id": float64(st.rev), "domain": "d"})
	if strings.Contains(out, "scan incomplete") {
		t.Fatalf("the first resolve answered: %s", out)
	}
	if k := st.folded(t); k != 1 {
		t.Errorf("the first resolve folded %d of the two twins, want 1", k)
	}
	if run, _ := st.s.GetActiveScanRun("d"); run != nil {
		t.Errorf("the scan run is still active after the first resolve: phase %s", run.Phase)
	}
	if next := callToolText(t, scanNextFileHandler(st.g), map[string]any{"domain": "d"}); !strings.Contains(next, `"done":true`) {
		t.Errorf("scan_next_file after the closing resolve: %s, want done=true", next)
	}
}
