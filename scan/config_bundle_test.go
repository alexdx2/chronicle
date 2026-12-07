package scan

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

func writeRepoFile(t *testing.T, root, p, body string) {
	t.Helper()
	fp := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// totalAlloc runs fn and returns the bytes it allocated.
func totalAlloc(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// A bundle (one 215 KB line, not named like a minified file) is not lexed: it costs next to nothing
// and the ledger gets a row for it. It used to allocate 1.1 GB.
func TestConfigPass_BundledFileIsSkippedWithALedgerRow(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	for b.Len() < 215*1024 {
		b.WriteString(`a.get("/x",function(e){return fetch("/api/y"+e)});var q=function(r){return r.post("/z",r)};`)
	}
	writeRepoFile(t, root, "public/app.js", b.String())
	writeRepoFile(t, root, "src/routes.ts", "import { Router } from 'express'\nconst r = Router()\nr.get('/ok', h)\n")
	files := []string{"public/app.js", "src/routes.ts"}
	var cfg *graph.ConfigHosts
	alloc := totalAlloc(func() { cfg, _ = ReadConfigHosts(root, files) })
	t.Logf("215 KB single-line file: %d KB allocated by the config pass", alloc>>10)
	if alloc > 64<<20 {
		t.Errorf("a bundled file made the config pass allocate %d MB", alloc>>20)
	}
	var row *graph.SkippedSource
	for i := range cfg.Skipped {
		if cfg.Skipped[i].File == "public/app.js" {
			row = &cfg.Skipped[i]
		}
	}
	if row == nil || row.Code != graph.CodeSkipMinified {
		t.Fatalf("no %s row for the bundle: %+v", graph.CodeSkipMinified, cfg.Skipped)
	}
	if cfg.RouteModel == nil || len(cfg.RouteModel.Sites) != 1 {
		t.Errorf("the real route file must still be read: %+v", cfg.RouteModel)
	}
}

// A file over the size limit is a ledger row too, not only a log line.
func TestConfigPass_OversizeFileIsALedgerRow(t *testing.T) {
	root := t.TempDir()
	writeRepoFile(t, root, "src/big.ts", strings.Repeat("export const a = 1\n", 20000))
	cfg, _ := ReadConfigHosts(root, []string{"src/big.ts"})
	for _, s := range cfg.Skipped {
		if s.File == "src/big.ts" && s.Code == graph.CodeSkipOversize {
			return
		}
	}
	t.Errorf("no %s row: %+v", graph.CodeSkipOversize, cfg.Skipped)
}

// Deeply nested calls copy their span once per level in a naive lexer: the work of a file is bounded.
func TestConfigPass_DeeplyNestedCallsAreBounded(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	depth := 6000
	b.WriteString("const x = ")
	for i := 0; i < depth; i++ {
		b.WriteString("f(\n")
	}
	b.WriteString("1")
	for i := 0; i < depth; i++ {
		b.WriteString("\n)")
	}
	writeRepoFile(t, root, "src/deep.ts", b.String())
	alloc := totalAlloc(func() { ReadConfigHosts(root, []string{"src/deep.ts"}) })
	if alloc > 400<<20 {
		t.Errorf("a %d-level nest allocated %d MB", depth, alloc>>20)
	}
}
