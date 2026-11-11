package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/paths"
)

// Whatever way an answer reaches the store, "nothing to extract" does not erase
// what the parser found in a controller: the stored row carries its endpoints.
// (The outbox path has TestCommitScanOutbox_NonExtractedStatusKeepsASTFacts.)
func TestParserFactsMergedOnEveryEntryPoint(t *testing.T) {
	for _, status := range []string{"no_runtime_architecture", "config_only", "type_only"} {
		for _, path := range []string{"batch", "single"} {
			t.Run(path+"/"+status, func(t *testing.T) {
				root := t.TempDir()
				if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "src", "tom.controller.ts"), []byte(twoRouteController), 0o644); err != nil {
					t.Fatal(err)
				}
				paths.SetProjectRoot(root)
				t.Cleanup(func() { paths.SetProjectRoot("") })
				g := newSearchTestGraph(t)
				rev, _ := g.Store().CreateRevision("orders", "", "sha", "manual", "full", "{}")

				if path == "batch" {
					items, _ := json.Marshal([]map[string]any{{
						"file_path": "src/tom.controller.ts", "status": status, "facts": []any{},
					}})
					callToolText(t, fileExtractedBatchHandler(g), map[string]any{
						"domain": "orders", "revision_id": float64(rev), "items": string(items),
					})
				} else {
					callToolText(t, fileExtractedHandler(g), map[string]any{
						"file_path": "src/tom.controller.ts", "status": status,
						"revision_id": float64(rev), "domain": "orders", "facts": "[]",
					})
				}

				rows, err := g.Store().ListUnresolvedExtractions(rev, "orders")
				if err != nil || len(rows) != 1 {
					t.Fatalf("rows = %v err %v", rows, err)
				}
				if rows[0].Status != "extracted" {
					t.Errorf("stored status = %q, want extracted", rows[0].Status)
				}
				var facts []map[string]any
				if err := json.Unmarshal([]byte(rows[0].FactsJSON), &facts); err != nil {
					t.Fatal(err)
				}
				endpoints := 0
				for _, f := range facts {
					if f["kind"] == "endpoint" && f["origin"] == "ast" {
						endpoints++
					}
				}
				if endpoints != 2 {
					t.Errorf("parser endpoints = %d in %s, want 2", endpoints, rows[0].FactsJSON)
				}
			})
		}
	}
}
