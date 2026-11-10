package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
)

// One service whose model answers name two real hosts and four things that are
// no host (a function, a member of deps, a class imported from a package, a
// local file): C2 draws the two calls and nothing else, and the journal of the
// scan replays.
func TestC2_OnlyNetworkPeersGetAnHTTPArrow(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"name":"calls-svc","version":"1.0.0","dependencies":{"@acme/genai":"^1.0.0"}}`+"\n")
	write("src/lib/run.ts", "export function run() { return 1 }\n")
	write("src/caller.ts", `import { AcmeGenAI } from '@acme/genai'
import { run } from './lib/run.js'

export async function fetchDraft(base: string) {
  return fetch(base + '/draft')
}

export async function work(deps: { loadCall(id: string): Promise<void> }) {
  await fetch('https://api.telnyx.com/v2/calls', { method: 'POST' })
  await fetch('https://api.openai.com/v1/chat/completions', { method: 'POST' })
  await fetchDraft('x')
  await deps.loadCall('1')
  const ai = new AcmeGenAI({})
  await ai.live.connect({})
  run()
}
`)
	fake := t.TempDir()
	answer := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(fake, strings.ReplaceAll(rel, "/", "__")+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	answer("default", `{"status":"no_runtime_architecture","facts":[]}`)
	answer("package.json", `{"status":"extracted","from_type":"manifest","facts":[{"kind":"declares_service","to":"calls-svc"}]}`)
	answer("src/caller.ts", `{"status":"extracted","from_type":"provider","facts":[
		{"kind":"http_call","method":"POST","target":"https://api.telnyx.com/v2/calls"},
		{"kind":"http_call","method":"POST","target":"https://api.openai.com/v1/chat/completions"},
		{"kind":"http_call","method":"GET","target":"fetchDraft"},
		{"kind":"calls_service","method":"loadCall","to":"deps.loadCall"},
		{"kind":"calls_service","method":"live.connect","to":"AcmeGenAI"},
		{"kind":"calls_service","method":"run","to":"run.js"}]}`)
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "synthetic service")

	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	st, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New(st, reg)
	const domain = "calls-svc"
	if _, err := scan.FullScan(context.Background(), g, scan.FullOptions{
		RepoRoot: root, ProjectPath: domain, Backend: llm.NewFake(fake), Concurrency: 1,
	}); err != nil {
		t.Fatalf("full scan: %v", err)
	}

	var ext []string
	nodes, err := st.ListNodes(store.NodeFilter{NodeType: "external_system", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		ext = append(ext, n.Name)
	}
	if strings.Join(ext, ",") != "api.openai.com,api.telnyx.com" {
		t.Errorf("active external systems = %v, want the two hosts", ext)
	}

	v, err := viewmodel.BuildPreset(st, "c2", nodes[0].DomainKey, "")
	if err != nil {
		t.Fatal(err)
	}
	text := viewmodel.RenderText(v)
	var arrows []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, ": HTTP") {
			arrows = append(arrows, strings.TrimSpace(line))
		}
	}
	if len(arrows) != 2 || !strings.Contains(arrows[0], "api.openai.com") || !strings.Contains(arrows[1], "api.telnyx.com") {
		t.Errorf("HTTP arrows on c2 = %q, want exactly the two hosts\n%s", arrows, text)
	}
	for _, junk := range []string{"fetchDraft", "deps.loadCall", "AcmeGenAI [", "run.js"} {
		if strings.Contains(text, junk) {
			t.Errorf("c2 draws %q\n%s", junk, text)
		}
	}
	verifyJournal(t, g)
}
