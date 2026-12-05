package scan

import (
	"context"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"path/filepath"
	"strings"
	"testing"
)

type captureExtractBackend struct{ requests []llm.Request }

func (b *captureExtractBackend) Name() string  { return "fake" }
func (b *captureExtractBackend) Model() string { return "context-test" }
func (b *captureExtractBackend) Complete(_ context.Context, r llm.Request) (llm.Response, error) {
	b.requests = append(b.requests, r)
	return llm.Response{Text: `{"status":"no_runtime_architecture","facts":[]}`}, nil
}
func TestExtractCarriesConfigAndTestContext(t *testing.T) {
	e := newScanRepoT(t, map[string]string{"src/a.test.ts": "fetch(process.env.BILLING_URL)", ".env": "BILLING_URL=https://billing.example.com"}, true)
	m, err := manifest.LoadFile(filepath.Join(e.root, ".depbot/chronicle.domain.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m.Domains[0].Scan.Tests = []string{"**/*.test.ts"}
	b := &captureExtractBackend{}
	_, err = Extract(context.Background(), e.g, ExtractOptions{RepoRoot: e.root, ChronicleDir: filepath.Join(e.root, ".depbot"), Manifest: m, Backend: b, Concurrency: 1}, &ExtractPlan{Domain: "d", Head: "HEAD", Files: []string{"src/a.test.ts"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.requests) != 1 {
		t.Fatalf("requests %d", len(b.requests))
	}
	for _, want := range []string{"billing.example.com", "This file is a test"} {
		if !strings.Contains(b.requests[0].System, want) {
			t.Errorf("prompt lacks %s", want)
		}
	}
}
