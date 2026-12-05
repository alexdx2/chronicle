package mcpserver

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// A fresh headless commit whose answer for a file is empty does not overwrite
// the reading of the same revision and blob that held facts; the result names it.
func TestCommitFreshScanOutbox_EmptyRereadKeepsPriorReading(t *testing.T) {
	g, _ := newTestGraphInGitRepo(t)
	st := g.Store()
	rev, err := st.CreateRevision("orders", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	facts := `[{"kind":"endpoint","method":"GET","target":"/orders"}]`
	if _, _, err := st.SaveExtractionAt(rev, "orders", "a.ts", "blob1", "extracted", "", facts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outbox := filepath.Join(dir, "scan-outbox", strconv.FormatInt(rev, 10))
	if err := os.MkdirAll(outbox, 0o755); err != nil {
		t.Fatal(err)
	}
	art := `{"file_path":"a.ts","status":"no_runtime_architecture","facts":[],"blob_sha":"blob1","revision_id":` + strconv.FormatInt(rev, 10) + `,"domain":"orders"}`
	if err := os.WriteFile(filepath.Join(outbox, "a.json"), []byte(art), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CommitFreshScanOutbox(g, dir, "orders", rev, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.EmptyRereads) != 1 || res.EmptyRereads[0] != "a.ts" {
		t.Fatalf("EmptyRereads = %v, want [a.ts]; result %+v", res.EmptyRereads, res)
	}
	rows, err := st.ListExtractions(rev, "orders")
	if err != nil || len(rows) != 1 || rows[0].FactsJSON != facts {
		t.Fatalf("the reading that held facts was overwritten: %+v %v", rows, err)
	}
}
