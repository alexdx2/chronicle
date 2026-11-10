package mcpserver

import (
	"encoding/json"
	"fmt"
	"github.com/alexdx2/chronicle-core/store"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// CommitScanOutbox is the shared commit path for the MCP handler and the
// headless pipeline: it must work from a bare graph + chronicle dir, with no
// request context and no paths globals.
func TestCommitScanOutbox_Direct(t *testing.T) {
	dir := t.TempDir()
	g := newTestGraphAt(t, dir)
	st := g.Store()

	rev, err := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatalf("CreateRevision: %v", err)
	}
	if _, err := st.CreateScanRun(rev, "d"); err != nil {
		t.Fatalf("CreateScanRun: %v", err)
	}
	obID, err := st.CreateObligation(rev, "d", "scan_file", "src/a.ts", "test")
	if err != nil {
		t.Fatalf("CreateObligation: %v", err)
	}

	chronicleDir := filepath.Join(dir, ".depbot")
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		t.Fatalf("mkdir outbox: %v", err)
	}
	artifact := graph.OutboxArtifactPath(outboxDir, "src/a.ts")
	data, _ := json.Marshal(map[string]any{
		"file_path": "src/a.ts", "status": "extracted", "from_type": "provider",
		"facts": []any{}, "revision_id": rev, "domain": "d", "obligation_id": obID,
	})
	if err := os.WriteFile(artifact, data, 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil {
		t.Fatalf("CommitScanOutbox: %v", err)
	}
	if res.Imported != 1 || res.RowsWritten != 1 || res.Deduped != 0 || res.Errors != 0 {
		t.Errorf("result = %+v; want imported=1 rows_written=1 deduped=0 errors=0", res)
	}
	if res.Dir != outboxDir {
		t.Errorf("Dir = %q; want %q", res.Dir, outboxDir)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Errorf("artifact file should be removed after commit (stat err = %v)", err)
	}
	rows, err := st.ListUnresolvedExtractions(rev, "d")
	if err != nil || len(rows) != 1 || rows[0].FilePath != "src/a.ts" {
		t.Fatalf("extraction rows = %v, err %v; want one row for src/a.ts", rows, err)
	}
	if pending, _ := st.CountPendingObligations(rev, "scan_file"); pending != 0 {
		t.Errorf("scan_file obligations pending = %d; want 0", pending)
	}

	if _, err := CommitScanOutbox(g, chronicleDir, "d", rev+99, true); err == nil {
		t.Error("missing outbox dir should return an error")
	}
}

// outboxFixture writes one artifact per entry (file -> facts) and returns the
// revision and chronicle dir.
func outboxFixture(t *testing.T, dir string, files map[string]string, artifacts map[string][]any) (*graph.Graph, int64, string) {
	t.Helper()
	g := newTestGraphAt(t, dir)
	st := g.Store()
	rev, err := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScanRun(rev, "d"); err != nil {
		t.Fatal(err)
	}
	for p, src := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	chronicleDir := filepath.Join(dir, ".depbot")
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, facts := range artifacts {
		data, _ := json.Marshal(map[string]any{
			"file_path": p, "status": "extracted", "from_type": "provider",
			"facts": facts, "revision_id": rev, "domain": "d",
		})
		if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, p), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return g, rev, chronicleDir
}

func TestCommitScanOutbox_ModelOriginDoesNotBecomeAST(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{
			"src/a.ts":     "export class A {}\n",
			"src/ghost.ts": "export class Ghost {}\n",
		},
		map[string][]any{
			"src/a.ts":     {map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "origin": "ast"}},
			"src/ghost.ts": {map[string]any{"kind": "provides", "name": "Ghost"}},
		})
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	edges, err := g.Store().ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range edges {
		if e.EdgeType != "INJECTS" {
			continue
		}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			checked++
			if ev.ExtractorID != "chronicle-scan" {
				t.Errorf("evidence extractor_id = %q; want chronicle-scan", ev.ExtractorID)
			}
		}
		if e.Confidence > 0.65 {
			t.Errorf("edge confidence = %v; want <= 0.65", e.Confidence)
		}
	}
	if checked == 0 {
		t.Fatalf("no INJECTS evidence found among %d edges", len(edges))
	}
}

func TestCommitScanOutbox_TooManyFactsFailsTheFile(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	facts := make([]any, 401)
	for i := range facts {
		facts[i] = map[string]any{"kind": "import", "to": fmt.Sprintf("m%d", i)}
	}
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n"},
		map[string][]any{"src/a.ts": facts})
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Errors != 1 || res.Imported != 0 || res.RowsWritten != 0 {
		t.Errorf("result = %+v", res)
	}
	if len(res.ErrorMsgs) == 0 || !strings.Contains(res.ErrorMsgs[0], "too many facts") {
		t.Errorf("error msgs = %v", res.ErrorMsgs)
	}
	if rows, _ := g.Store().ListExtractions(rev, "d"); len(rows) != 0 {
		t.Errorf("rows written: %d", len(rows))
	}
}
