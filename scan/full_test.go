package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

const testManifest = "domains:\n  d:\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\n"

// scanEnv is a committed temp repo with an open store in its .depbot dir.
type scanEnv struct {
	root string
	g    *graph.Graph
	s    *store.Store
}

// newScanRepoT commits files (plus a one-domain manifest when withManifest) and
// opens a store at <root>/.depbot/chronicle.db with the project root set.
func newScanRepoT(t *testing.T, files map[string]string, withManifest bool) *scanEnv {
	t.Helper()
	root := t.TempDir()
	gitT(t, root, "init", "-q", "-b", "main")
	gitT(t, root, "config", "user.email", "t@example.com")
	gitT(t, root, "config", "user.name", "t")
	gitT(t, root, "config", "commit.gpgsign", "false")
	for rel, content := range files {
		writeT(t, root, rel, content)
	}
	if withManifest {
		writeT(t, root, ".depbot/chronicle.domain.yaml", testManifest)
	}
	commitAllT(t, root, "base")
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	s, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &scanEnv{root: root, g: newGraphT(t, s), s: s}
}

func fiveFiles() map[string]string {
	f := map[string]string{}
	for i := 1; i <= 5; i++ {
		f[fmt.Sprintf("src/f%d.ts", i)] = fmt.Sprintf("export const f%d = %d;\n", i, i)
	}
	return f
}

// countingBackend answers from the fake fixtures and counts model calls per file.
type countingBackend struct {
	mu          sync.Mutex
	calls       map[string]int  // file path -> Complete calls
	failPaths   map[string]bool // these files get a non-JSON reply
	hangPaths   map[string]bool // these files never answer until the context ends
	cancelAfter int             // >0: cancel() after this many answers were served
	cancel      context.CancelFunc
	served      int
}

func (b *countingBackend) Name() string  { return "fake" }
func (b *countingBackend) Model() string { return "fake" }

func (b *countingBackend) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return llm.Response{}, err
	}
	first, _, _ := strings.Cut(req.User, "\n")
	path := strings.TrimPrefix(first, "File: ")
	b.mu.Lock()
	if b.calls == nil {
		b.calls = map[string]int{}
	}
	b.calls[path]++
	hang, fail := b.hangPaths[path], b.failPaths[path]
	b.mu.Unlock()
	if hang {
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}
	if fail {
		return llm.Response{Text: "this is not json"}, nil
	}
	resp, err := llm.NewFake("testdata/fake").Complete(ctx, req)
	if err != nil {
		return resp, err
	}
	b.mu.Lock()
	b.served++
	trip := b.cancelAfter > 0 && b.served >= b.cancelAfter && b.cancel != nil
	b.mu.Unlock()
	if trip {
		b.cancel()
	}
	return resp, nil
}

func (b *countingBackend) total() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.calls {
		n += c
	}
	return n
}

func (b *countingBackend) callsFor(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[path]
}

func fullOpts(e *scanEnv, b llm.Backend) FullOptions {
	return FullOptions{RepoRoot: e.root, ProjectPath: "proj", Backend: b, Concurrency: 1}
}

func TestFullScan_BootstrapsAndExtractsEverything(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), false)
	b := &countingBackend{}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.ManifestCreated || !rep.Complete || len(rep.Domains) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	d := rep.Domains[0]
	if d.Domain != "proj" || d.InScope != 5 || d.Sent != 5 || d.Extracted != 5 || d.AlreadyCovered != 0 {
		t.Fatalf("domain = %+v", d)
	}
	if d.Structural == nil || d.Structural.Processed < 1 {
		t.Fatalf("structural = %+v", d.Structural)
	}
	if b.total() != 5 {
		t.Fatalf("model calls = %d, want 5", b.total())
	}
	if rep.HeadSHA != gitT(t, e.root, "rev-parse", "HEAD") {
		t.Fatalf("HeadSHA = %q", rep.HeadSHA)
	}
	cov, err := e.s.ListCoverage("proj")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range cov {
		if c.ExtractorID == "chronicle-scan" {
			n++
			if c.BlobSHA == "" {
				t.Errorf("coverage of %s has no blob sha", c.FilePath)
			}
		}
	}
	if n != 5 {
		t.Fatalf("chronicle-scan coverage rows = %d, want 5 (%+v)", n, cov)
	}
}

func TestFullScan_ResumeSkipsCoveredFiles(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b1 := &countingBackend{cancelAfter: 3, cancel: cancel}
	rep, err := FullScan(ctx, e.g, fullOpts(e, b1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if rep == nil || rep.Complete {
		t.Fatalf("partial report = %+v", rep)
	}
	if b1.total() != 3 {
		t.Fatalf("first run calls = %d, want 3", b1.total())
	}

	b2 := &countingBackend{}
	rep, err = FullScan(context.Background(), e.g, fullOpts(e, b2))
	if err != nil {
		t.Fatal(err)
	}
	if b2.total() != 2 {
		t.Fatalf("second run calls = %d, want 2", b2.total())
	}
	d := rep.Domains[0]
	if d.AlreadyCovered != 3 || d.Sent != 2 || !rep.Complete {
		t.Fatalf("second run: domain = %+v complete = %v", d, rep.Complete)
	}

	b3 := &countingBackend{}
	rep, err = FullScan(context.Background(), e.g, fullOpts(e, b3))
	if err != nil {
		t.Fatal(err)
	}
	if b3.total() != 0 || rep.Domains[0].Sent != 0 || rep.Domains[0].AlreadyCovered != 5 || !rep.Complete {
		t.Fatalf("third run: calls = %d, domain = %+v", b3.total(), rep.Domains[0])
	}
	if !containsStr(rep.Limitations, "nothing to extract: every in-scope file already covered at its current blob") {
		t.Fatalf("limitations = %v", rep.Limitations)
	}
}

func TestFullScan_FailedFileRetriedNotSilentlyDone(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	b1 := &countingBackend{failPaths: map[string]bool{"src/f2.ts": true}}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b1))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failed) != 1 || rep.Failed[0].Path != "src/f2.ts" || rep.Failed[0].Error == "" {
		t.Fatalf("Failed = %+v", rep.Failed)
	}
	if rep.Complete {
		t.Fatal("a run with a failed file must not be complete")
	}
	if !containsStr(rep.Limitations, "1 files failed extraction and will be retried by the next run") {
		t.Fatalf("limitations = %v", rep.Limitations)
	}
	cov, _ := e.s.ListCoverage("d")
	for _, c := range cov {
		if c.FilePath == "src/f2.ts" && c.ExtractorID == "chronicle-scan" {
			t.Fatalf("failed file has coverage: %+v", c)
		}
	}

	b2 := &countingBackend{}
	rep, err = FullScan(context.Background(), e.g, fullOpts(e, b2))
	if err != nil {
		t.Fatal(err)
	}
	if b2.total() != 1 || b2.callsFor("src/f2.ts") != 1 {
		t.Fatalf("second run calls = %v, want exactly src/f2.ts", b2.calls)
	}
	if len(rep.Failed) != 0 || !rep.Complete {
		t.Fatalf("second run: failed = %+v complete = %v", rep.Failed, rep.Complete)
	}
}

func TestFullScan_ChangedFileIsReextracted(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, &countingBackend{})); err != nil {
		t.Fatal(err)
	}
	writeT(t, e.root, "src/f1.ts", "export const f1 = 100;\n")
	commitAllT(t, e.root, "change f1")
	b := &countingBackend{}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if b.total() != 1 || b.callsFor("src/f1.ts") != 1 {
		t.Fatalf("calls = %v, want exactly src/f1.ts", b.calls)
	}
	if d := rep.Domains[0]; d.AlreadyCovered != 4 || d.Sent != 1 || !rep.Complete {
		t.Fatalf("domain = %+v complete = %v", d, rep.Complete)
	}
}

func TestFullScan_NeverOverwritesExistingManifest(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), false)
	const custom = "domains:\n  d:\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\npublishers:\n  allowed_signers: |\n    ci ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample\n"
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", custom)
	commitAllT(t, e.root, "manifest")
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, &countingBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(manifestPathOf(e.root))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != custom {
		t.Fatalf("manifest changed:\n%s", got)
	}
	if rep.ManifestCreated {
		t.Fatal("ManifestCreated for an existing manifest")
	}
}

func TestFullScan_NoExtractRunsStructuralOnly(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	b := &countingBackend{}
	o := fullOpts(e, b)
	o.NoExtract = true
	rep, err := FullScan(context.Background(), e.g, o)
	if err != nil {
		t.Fatal(err)
	}
	d := rep.Domains[0]
	if b.total() != 0 || d.Sent != 0 || d.Structural == nil || d.Structural.Processed < 1 {
		t.Fatalf("calls = %d, domain = %+v", b.total(), d)
	}
	if !rep.Complete {
		t.Fatalf("structural-only run should be complete: %+v", rep)
	}
}

func TestFullScan_MetricsReported(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	var got []FileMetric
	o := fullOpts(e, &countingBackend{})
	o.OnFiles = func(ms []FileMetric) { got = append(got, ms...) }
	rep, err := FullScan(context.Background(), e.g, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("OnFiles metrics = %d, want 5", len(got))
	}
	for _, m := range got {
		if m.Bytes <= 0 || m.Parts != 1 || m.Status != "extracted" || m.Model != "fake:fake" || m.At.IsZero() {
			t.Fatalf("metric = %+v", m)
		}
	}
	if !reflect.DeepEqual(rep.Metrics, got) {
		t.Fatalf("report metrics differ from OnFiles:\n%+v\n%+v", rep.Metrics, got)
	}
}

func TestFullScan_FileTimeoutCountsAsFailed(t *testing.T) {
	files := fiveFiles()
	files["src/slow.ts"] = "export const slow = 1;\n"
	e := newScanRepoT(t, files, true)
	o := fullOpts(e, &countingBackend{hangPaths: map[string]bool{"src/slow.ts": true}})
	o.FileTimeout = 80 * time.Millisecond
	rep, err := FullScan(context.Background(), e.g, o)
	if err != nil {
		t.Fatalf("a per-file timeout must not fail the scan: %v", err)
	}
	if len(rep.Failed) != 1 || rep.Failed[0].Path != "src/slow.ts" || !strings.HasPrefix(rep.Failed[0].Error, "timeout:") {
		t.Fatalf("Failed = %+v", rep.Failed)
	}
	if d := rep.Domains[0]; d.Extracted != 5 || d.Sent != 6 {
		t.Fatalf("domain = %+v", d)
	}
	if rep.Complete {
		t.Fatal("must not be complete with a failed file")
	}
}

func TestFullScan_SkippedFilesAreNotFailures(t *testing.T) {
	files := fiveFiles()
	files["src/blob.ts"] = "export const x = 1;\x00\x00\n"
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, &countingBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failed) != 0 || !rep.Complete {
		t.Fatalf("failed = %+v complete = %v", rep.Failed, rep.Complete)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Path != "src/blob.ts" || !strings.Contains(rep.Skipped[0].Error, "binary") {
		t.Fatalf("Skipped = %+v", rep.Skipped)
	}
}

func TestFullScan_SeveralDomainsEachOwnTheirFiles(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"src/a.ts": "export const a = 1;\n",
		"lib/b.ts": "export const b = 1;\n",
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml",
		"domains:\n  d1:\n    scan:\n      include: [\"src/**\"]\n  d2:\n    scan:\n      include: [\"lib/**\"]\ntech: [typescript]\n")
	commitAllT(t, e.root, "manifest")
	b := &countingBackend{}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Domains) != 2 || b.total() != 2 || !rep.Complete {
		t.Fatalf("domains = %+v calls = %d", rep.Domains, b.total())
	}
	for _, d := range rep.Domains {
		if d.InScope != 1 || d.Sent != 1 {
			t.Fatalf("domain = %+v", d)
		}
	}

	b = &countingBackend{}
	o := fullOpts(e, b)
	o.Domain = "d2"
	rep, err = FullScan(context.Background(), e.g, o)
	if err != nil || len(rep.Domains) != 1 || rep.Domains[0].Domain != "d2" {
		t.Fatalf("one domain: %+v %v", rep, err)
	}
	o.Domain = "nope"
	if _, err := FullScan(context.Background(), e.g, o); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown domain error = %v", err)
	}
}

func TestLimitationsFor(t *testing.T) {
	if got := limitationsFor(true, 0); !reflect.DeepEqual(got, []string{"trace_flow phase not run"}) {
		t.Fatalf("clean = %v", got)
	}
	var got []string
	got = limitationsFor(false, 2)
	if !containsStr(got, "structural pass did not complete") || !containsStr(got, "2 files failed extraction and will be retried by the next run") {
		t.Fatalf("failed = %v", got)
	}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// A tracked file that is not a regular file of the working copy (symlink,
// submodule, one that cannot be statted) is not sent, and not silent: it is in
// the report's Skipped with its reason.
func TestFullScan_IrregularFilesAreReportedSkipped(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	if err := os.Symlink("f1.ts", filepath.Join(e.root, "src", "link.ts")); err != nil {
		t.Fatal(err)
	}
	gitT(t, e.root, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("ab", 20)+",src/sub")
	if err := os.MkdirAll(filepath.Join(e.root, "src", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, e.root, "add", "src/link.ts")
	gitT(t, e.root, "commit", "-q", "-m", "irregular")
	if err := os.Remove(filepath.Join(e.root, "src", "f5.ts")); err != nil { // tracked, gone from disk
		t.Fatal(err)
	}
	b := &countingBackend{}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	why := map[string]string{}
	for _, s := range rep.Skipped {
		why[s.Path] = s.Error
	}
	if len(rep.Skipped) != 3 || !strings.Contains(why["src/link.ts"], "symlink") ||
		!strings.Contains(why["src/sub"], "submodule") || !strings.Contains(why["src/f5.ts"], "cannot stat") {
		t.Fatalf("Skipped = %+v", rep.Skipped)
	}
	if b.total() != 4 || b.callsFor("src/link.ts") != 0 || b.callsFor("src/sub") != 0 {
		t.Fatalf("calls = %v", b.calls)
	}
	if len(rep.Failed) != 0 || !rep.Complete {
		t.Fatalf("a skip is not a failure: failed %+v complete %v", rep.Failed, rep.Complete)
	}
}

func TestFullScan_OnFileDoneReportsEveryFileBeforeItsWave(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	var mu sync.Mutex
	done := map[string]string{}
	atWave := -1
	o := fullOpts(e, &countingBackend{})
	o.OnFileDone = func(p, st string) { mu.Lock(); done[p] = st; mu.Unlock() }
	o.OnFiles = func(ms []FileMetric) {
		mu.Lock()
		defer mu.Unlock()
		if atWave < 0 {
			atWave = len(done)
		}
	}
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	if len(done) != 5 || atWave != 5 {
		t.Fatalf("OnFileDone files = %d, seen before first wave callback = %d; want 5/5", len(done), atWave)
	}
}

func TestFullScan_PlainRunWritesDeterministicDependencies(t *testing.T) {
	files := fiveFiles()
	files["package.json"] = `{"name":"acme-api","version":"1.0.0","dependencies":{"@nestjs/common":"^10.0.0","kafkajs":"^2.0.0"}}`
	e := newScanRepoT(t, files, true)
	o := fullOpts(e, &countingBackend{})
	o.NoExtract = true
	for i := 0; i < 2; i++ { // second run: idempotent
		if _, err := FullScan(context.Background(), e.g, o); err != nil {
			t.Fatal(err)
		}
	}
	nodes, _ := e.s.ListNodes(store.NodeFilter{})
	have := map[string]bool{}
	for _, n := range nodes {
		have[n.NodeKey] = true
	}
	for _, want := range []string{"@nestjs/common", "kafkajs"} {
		found := false
		for k := range have {
			if strings.HasPrefix(k, "code:package:") && strings.HasSuffix(k, ":npm:"+want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no code:package node for %s in %v", want, have)
		}
	}
	edges, _ := e.s.ListEdges(store.EdgeFilter{})
	dep := 0
	for _, ed := range edges {
		if ed.EdgeType == "DEPENDS_ON" && ed.Active && strings.HasPrefix(ed.ToNodeKey, "code:package:") {
			dep++
		}
	}
	if dep != 2 {
		t.Fatalf("DEPENDS_ON to code:package = %d, want 2", dep)
	}
}

// answerBackend answers each file from a map the test edits between runs.
type answerBackend struct {
	mu      sync.Mutex
	answers map[string]string
	calls   map[string]int
	// cancelAfter > 0: cancel() once that many answers were served.
	cancelAfter int
	cancel      context.CancelFunc
	served      int
}

func (b *answerBackend) Name() string  { return "fake" }
func (b *answerBackend) Model() string { return "fake" }
func (b *answerBackend) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return llm.Response{}, err
	}
	first, _, _ := strings.Cut(req.User, "\n")
	path := strings.TrimPrefix(first, "File: ")
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls == nil {
		b.calls = map[string]int{}
	}
	b.calls[path]++
	text, ok := b.answers[path]
	if !ok {
		text = `{"status":"extracted","from_type":"provider","facts":[]}`
	}
	b.served++
	if b.cancelAfter > 0 && b.served >= b.cancelAfter && b.cancel != nil {
		b.cancel()
	}
	return llm.Response{Text: text, Model: "fake", Usage: llm.Usage{InputTokens: 10, OutputTokens: 10}}, nil
}

func ctrlAnswer(paths ...string) string {
	var facts []string
	for _, p := range paths {
		facts = append(facts, `{"kind":"endpoint","method":"GET","target":"`+p+`","from_type":"controller"}`)
	}
	return `{"status":"extracted","from_type":"controller","facts":[` + strings.Join(facts, ",") + `]}`
}

func activeEndpoints(t *testing.T, e *scanEnv) (nodes, edges []string) {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", NodeType: "endpoint", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		nodes = append(nodes, n.NodeKey)
	}
	es, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		if ed.Active {
			edges = append(edges, ed.EdgeKey)
		}
	}
	return
}

func TestFullScan_RemovedEndpointIsRetired(t *testing.T) {
	files := fiveFiles()
	files["src/ctrl.ts"] = "route('GET', '/a', a)\nroute('GET', '/b', b)\n"
	e := newScanRepoT(t, files, true)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": ctrlAnswer("/a", "/b")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	nodes, edges := activeEndpoints(t, e)
	if len(nodes) != 2 || len(edges) != 2 {
		t.Fatalf("setup: nodes %v edges %v", nodes, edges)
	}
	writeT(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\n")
	commitAllT(t, e.root, "drop b")
	b.answers["src/ctrl.ts"] = ctrlAnswer("/a")
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	nodes, edges = activeEndpoints(t, e)
	if len(nodes) != 1 || !strings.HasSuffix(nodes[0], "/a") || len(edges) != 1 || !strings.Contains(edges[0], "/a:") {
		t.Fatalf("after re-read: nodes %v edges %v, want only /a", nodes, edges)
	}
	if rep.Domains[0].Retired < 1 {
		t.Errorf("Retired = %d, want >= 1", rep.Domains[0].Retired)
	}
}

func TestFullScan_DeletedFileRetiresItsFacts(t *testing.T) {
	files := fiveFiles()
	files["src/ctrl.ts"] = "route('GET', '/a', a)\n"
	e := newScanRepoT(t, files, true)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": ctrlAnswer("/a")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 1 || len(edges) != 1 {
		t.Fatalf("setup: nodes %v edges %v", nodes, edges)
	}
	gitT(t, e.root, "rm", "-q", "src/ctrl.ts")
	gitT(t, e.root, "commit", "-q", "-m", "rm ctrl")
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	nodes, edges := activeEndpoints(t, e)
	if len(nodes) != 0 || len(edges) != 0 {
		t.Errorf("after delete: nodes %v edges %v, want none", nodes, edges)
	}
	provs, err := e.s.ListNodes(store.NodeFilter{Domain: "d", NodeType: "controller", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range provs {
		if strings.Contains(n.NodeKey, "src/ctrl") {
			t.Errorf("controller of the deleted file is still active: %s", n.NodeKey)
		}
	}
	cov, err := e.s.ListCoverage("d")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cov {
		if c.FilePath == "src/ctrl.ts" {
			t.Errorf("coverage row of the deleted file remains: %+v", c)
		}
	}
	if rep.Domains[0].Retired < 1 {
		t.Errorf("Retired = %d, want >= 1", rep.Domains[0].Retired)
	}
}

func TestFullScan_ResumeSameHeadRetiresNothing(t *testing.T) {
	files := fiveFiles()
	files["src/ctrl.ts"] = "route('GET', '/a', a)\nroute('GET', '/b', b)\n"
	e := newScanRepoT(t, files, true)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": ctrlAnswer("/a", "/b")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	n1, e1 := activeEndpoints(t, e)
	allNodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	n2, e2 := activeEndpoints(t, e)
	allNodes2, _ := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if rep.Domains[0].Retired != 0 || !reflect.DeepEqual(n1, n2) || !reflect.DeepEqual(e1, e2) || len(allNodes) != len(allNodes2) {
		t.Errorf("resume changed the graph: retired %d, nodes %v -> %v, edges %v -> %v, all %d -> %d",
			rep.Domains[0].Retired, n1, n2, e1, e2, len(allNodes), len(allNodes2))
	}
}

func graphSets(t *testing.T, e *scanEnv) (nodes, edges []string) {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		nodes = append(nodes, n.NodeKey)
	}
	es, err := e.s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		if ed.Active {
			edges = append(edges, ed.EdgeKey)
		}
	}
	sort.Strings(nodes)
	sort.Strings(edges)
	return
}

func TestFullScan_InterruptCommitResumeMatchesUninterrupted(t *testing.T) {
	tree := func() map[string]string {
		f := fiveFiles()
		f["src/ctrl.ts"] = "route('GET', '/a', a)\nroute('GET', '/b', b)\n"
		f["src/w1.ts"] = "// consumes \"jobs\"\n"
		f["src/w2.ts"] = "// consumes \"jobs\"\n"
		return f
	}
	answers := func() map[string]string {
		cons := `{"status":"extracted","from_type":"provider","facts":[{"kind":"consumes","to":"jobs","from_type":"provider"}]}`
		return map[string]string{"src/ctrl.ts": ctrlAnswer("/a", "/b"), "src/w1.ts": cons, "src/w2.ts": cons}
	}

	// Interrupted: the run is cut after about half of the files; its rows are
	// written, nothing is resolved. A commit touching one unrelated file follows.
	ctx, cancel := context.WithCancel(context.Background())
	e := newScanRepoT(t, tree(), true)
	b := &answerBackend{answers: answers(), cancelAfter: 4, cancel: cancel}
	if _, err := FullScan(ctx, e.g, fullOpts(e, b)); err == nil {
		t.Fatal("the interrupted run must report the cancellation")
	}
	cancel()
	if cov, _ := e.s.ListCoverage("d"); len(cov) == 0 {
		t.Fatal("setup: the interrupted run wrote no readings")
	}
	writeT(t, e.root, "src/f1.ts", "export const f1 = 100;\n")
	commitAllT(t, e.root, "touch f1")
	b2 := &answerBackend{answers: answers()}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b2)); err != nil {
		t.Fatal(err)
	}
	gotN, gotE := graphSets(t, e)

	// Reference: the same final tree, scanned once without interruption.
	final := tree()
	final["src/f1.ts"] = "export const f1 = 100;\n"
	ref := newScanRepoT(t, final, true)
	if _, err := FullScan(context.Background(), ref.g, fullOpts(ref, &answerBackend{answers: answers()})); err != nil {
		t.Fatal(err)
	}
	wantN, wantE := graphSets(t, ref)
	if len(wantN) < 5 || len(wantE) < 4 {
		t.Fatalf("setup: reference graph is too small: %d nodes, %d edges", len(wantN), len(wantE))
	}
	if !reflect.DeepEqual(gotN, wantN) {
		t.Errorf("active nodes differ:\n got  %v\n want %v", gotN, wantN)
	}
	if !reflect.DeepEqual(gotE, wantE) {
		t.Errorf("active edges differ:\n got  %v\n want %v", gotE, wantE)
	}
}

func configProbeFiles(host string) map[string]string {
	f := fiveFiles()
	f["src/environment.ts"] = "export const environment = {\n  apiUrl: 'http://" + host + ":8080',\n};\n"
	f["src/orders.service.ts"] = "import { environment } from './environment';\nexport class OrdersService {\n  list() { return this.http.get(`${environment.apiUrl}/orders`); }\n}\n"
	return f
}

const ordersCallAnswer = `{"status":"extracted","from_type":"provider","facts":[{"kind":"http_call","from":"OrdersService","from_type":"provider","target":"${environment.apiUrl}/orders","method":"GET"}]}`

// activeCallsTo lists the active CALLS_SERVICE edges and active external or
// service nodes whose key names host.
func activeCallsTo(t *testing.T, e *scanEnv, host string) (edges, nodes []string) {
	t.Helper()
	es, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		if ed.Active && strings.Contains(ed.EdgeKey, host) {
			edges = append(edges, ed.EdgeKey)
		}
	}
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		if strings.Contains(n.NodeKey, host) {
			nodes = append(nodes, n.NodeKey)
		}
	}
	return
}

func TestFullScan_ConfigCommentChangeKeepsDerivedCall(t *testing.T) {
	e := newScanRepoT(t, configProbeFiles("sales-api"), true)
	b := &answerBackend{answers: map[string]string{"src/orders.service.ts": ordersCallAnswer}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	edges, nodes := activeCallsTo(t, e, "sales-api")
	if len(edges) == 0 || len(nodes) == 0 {
		t.Fatalf("setup: derived call missing: edges %v nodes %v", edges, nodes)
	}
	writeT(t, e.root, "src/environment.ts", configProbeFiles("sales-api")["src/environment.ts"]+"// a comment\n")
	commitAllT(t, e.root, "comment in config")
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	edges2, nodes2 := activeCallsTo(t, e, "sales-api")
	if !reflect.DeepEqual(edges, edges2) || !reflect.DeepEqual(nodes, nodes2) {
		t.Errorf("a comment in the config moved the call: edges %v -> %v, nodes %v -> %v", edges, edges2, nodes, nodes2)
	}
	if rep.Domains[0].Retired != 0 {
		t.Errorf("Retired = %d, want 0", rep.Domains[0].Retired)
	}
}

func TestFullScan_ConfigValueChangeMovesDerivedCall(t *testing.T) {
	e := newScanRepoT(t, configProbeFiles("sales-api"), true)
	b := &answerBackend{answers: map[string]string{"src/orders.service.ts": ordersCallAnswer}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if edges, _ := activeCallsTo(t, e, "sales-api"); len(edges) == 0 {
		t.Fatal("setup: derived call missing")
	}
	writeT(t, e.root, "src/environment.ts", configProbeFiles("sales-v2")["src/environment.ts"])
	commitAllT(t, e.root, "new host")
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if edges, _ := activeCallsTo(t, e, "sales-api"); len(edges) != 0 {
		t.Errorf("the old call stays active: %v", edges)
	}
	if edges, _ := activeCallsTo(t, e, "sales-v2"); len(edges) == 0 {
		t.Errorf("no active call to sales-v2")
	}
}

func TestFullScan_InterruptedRereadRetiresOnResume(t *testing.T) {
	files := fiveFiles()
	files["src/ctrl.ts"] = "route('GET', '/a', a)\nroute('GET', '/b', b)\n"
	e := newScanRepoT(t, files, true)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": ctrlAnswer("/a", "/b")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 2 || len(edges) != 2 {
		t.Fatalf("setup: nodes %v edges %v", nodes, edges)
	}
	writeT(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\n")
	for i := 1; i <= 5; i++ {
		writeT(t, e.root, fmt.Sprintf("src/f%d.ts", i), fmt.Sprintf("export const f%d = %d00;\n", i, i))
	}
	commitAllT(t, e.root, "drop b, edit f1-f5")
	b.answers["src/ctrl.ts"] = ctrlAnswer("/a")
	ctx, cancel := context.WithCancel(context.Background())
	b.cancelAfter, b.cancel = 3, cancel
	if _, err := FullScan(ctx, e.g, fullOpts(e, b)); err == nil {
		t.Fatal("the cut run must report the cancellation")
	}
	cancel()
	b.cancelAfter, b.cancel = 0, nil
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	nodes, edges := activeEndpoints(t, e)
	if len(nodes) != 1 || !strings.HasSuffix(nodes[0], "/a") || len(edges) != 1 || !strings.Contains(edges[0], "/a:") {
		t.Errorf("after the resume: nodes %v edges %v, want only /a", nodes, edges)
	}
}

func TestFullScan_InterruptedRereadWithNothingLeftRetiresOnResume(t *testing.T) {
	files := fiveFiles()
	files["src/ctrl.ts"] = "route('GET', '/a', a)\nroute('GET', '/b', b)\n"
	e := newScanRepoT(t, files, true)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": ctrlAnswer("/a", "/b")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	writeT(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\n")
	commitAllT(t, e.root, "drop b")
	b.answers["src/ctrl.ts"] = ctrlAnswer("/a")
	ctx, cancel := context.WithCancel(context.Background())
	b.cancelAfter, b.cancel = 1, cancel
	if _, err := FullScan(ctx, e.g, fullOpts(e, b)); err == nil {
		t.Fatal("the cut run must report the cancellation")
	}
	cancel()
	b.cancelAfter, b.cancel = 0, nil
	if nodes, _ := activeEndpoints(t, e); len(nodes) != 2 {
		t.Fatalf("setup: the cut run resolved: %v", nodes)
	}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Domains[0].Sent != 0 {
		t.Fatalf("sent = %d, want 0 (nothing left to send)", rep.Domains[0].Sent)
	}
	nodes, edges := activeEndpoints(t, e)
	if len(nodes) != 1 || !strings.HasSuffix(nodes[0], "/a") || len(edges) != 1 || !strings.Contains(edges[0], "/a:") {
		t.Errorf("after the resume: nodes %v edges %v, want only /a", nodes, edges)
	}
}

func TestFullScan_InterruptedConfigRereadKeepsDerivedCall(t *testing.T) {
	e := newScanRepoT(t, configProbeFiles("sales-api"), true)
	b := &answerBackend{answers: map[string]string{"src/orders.service.ts": ordersCallAnswer}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	edges, nodes := activeCallsTo(t, e, "sales-api")
	if len(edges) == 0 || len(nodes) == 0 {
		t.Fatalf("setup: derived call missing: edges %v nodes %v", edges, nodes)
	}
	writeT(t, e.root, "src/environment.ts", configProbeFiles("sales-api")["src/environment.ts"]+"// a comment\n")
	writeT(t, e.root, "src/f1.ts", "export const f1 = 100;\n")
	commitAllT(t, e.root, "comment in config, edit f1")
	ctx, cancel := context.WithCancel(context.Background())
	b.cancelAfter, b.cancel = 1, cancel
	if _, err := FullScan(ctx, e.g, fullOpts(e, b)); err == nil {
		t.Fatal("the cut run must report the cancellation")
	}
	cancel()
	b.cancelAfter, b.cancel = 0, nil
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	edges2, nodes2 := activeCallsTo(t, e, "sales-api")
	if !reflect.DeepEqual(edges, edges2) || !reflect.DeepEqual(nodes, nodes2) {
		t.Errorf("the resume moved the call: edges %v -> %v, nodes %v -> %v", edges, edges2, nodes, nodes2)
	}
	if rep.Domains[0].Retired != 0 {
		t.Errorf("Retired = %d, want 0", rep.Domains[0].Retired)
	}
}

const emptyAnswer = `{"status":"no_runtime_architecture","facts":[]}`

func manyFiles(n int) map[string]string {
	f := map[string]string{}
	for i := 1; i <= n; i++ {
		f[fmt.Sprintf("src/f%d.ts", i)] = fmt.Sprintf("export const f%d = %d;\n", i, i)
	}
	return f
}

func allAnswers(files map[string]string, answer string) *answerBackend {
	b := &answerBackend{answers: map[string]string{}}
	for p := range files {
		b.answers[p] = answer
	}
	return b
}

func TestFullScan_AllEmptyAnswersIsIncomplete(t *testing.T) {
	files := manyFiles(12)
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete {
		t.Fatal("a run in which the model found nothing for 12 files must not be complete")
	}
	if !containsStr(rep.Limitations, "the model returned no facts for any of 12 files") {
		t.Fatalf("limitations = %v", rep.Limitations)
	}
	if !containsStr(rep.QualityWarnings, "the model returned no facts for any of 12 files") {
		t.Fatalf("quality_warnings = %v", rep.QualityWarnings)
	}
}

// A repository of deployment manifests: the model reads every document and says each holds configuration only.
// That is an answer, not a silent model: the run is complete, the warning stays. Ten source files answered the
// same way are still a refusal (TestFullScan_AllEmptyAnswersIsIncomplete).
func TestFullScan_ConfigurationDocumentsAnsweredEmptyStayComplete(t *testing.T) {
	files := map[string]string{"src/run.sh": "#!/bin/sh\necho hi\n", "src/smoke.sh": "#!/bin/sh\necho ok\n"}
	for i := 1; i <= 12; i++ {
		files[fmt.Sprintf("src/k8s/cm%d.yaml", i)] = fmt.Sprintf("kind: ConfigMap\nmetadata:\n  name: cm%d\n", i)
	}
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, `{"status":"config_only","facts":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Complete {
		t.Fatalf("documents answered config_only must not make the run incomplete: limitations = %v", rep.Limitations)
	}
	if rep.ModelCoverage.Sent != 14 || rep.ModelCoverage.WithFacts != 0 {
		t.Fatalf("model_coverage = %+v", rep.ModelCoverage)
	}
	if !containsStr(rep.QualityWarnings, "the model returned no facts for any of 14 files") {
		t.Fatalf("quality_warnings = %v", rep.QualityWarnings)
	}
	// the files keep their coverage: a second run sends nothing again
	b := allAnswers(files, `{"status":"config_only","facts":[]}`)
	rep2, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if !rep2.Complete || rep2.ModelCoverage.Sent != 0 {
		t.Fatalf("second run: complete %v, model_coverage %+v", rep2.Complete, rep2.ModelCoverage)
	}
}

func TestFullScan_FewerThanTenFilesAllEmptyWarns(t *testing.T) {
	files := fiveFiles()
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Complete {
		t.Fatalf("five empty files stay complete: limitations = %v", rep.Limitations)
	}
	if want := (ModelCoverage{Sent: 5, WithFacts: 0, Empty: 5}); rep.ModelCoverage != want {
		t.Fatalf("model_coverage = %+v, want %+v", rep.ModelCoverage, want)
	}
	if !containsStr(rep.QualityWarnings, "the model returned no facts for any of 5 files") {
		t.Fatalf("quality_warnings = %v", rep.QualityWarnings)
	}
}

const astRouteSource = `import { Controller, Get } from '@nestjs/common';

@Controller('tom')
export class TomController {
  @Get('status')
  status() { return 'ok'; }
}
`

func coverageFiles() map[string]string {
	f := fiveFiles()
	f["src/tom.controller.ts"] = astRouteSource
	return f
}

func TestFullScan_ModelCoverageCounts(t *testing.T) {
	files := coverageFiles()
	e := newScanRepoT(t, files, true)
	// f1..f3 have facts, f4 is empty, tom.controller.ts is empty but the parser finds its route, f5 fails.
	ab := &answerBackend{answers: map[string]string{
		"src/f1.ts": ctrlAnswer("/a"), "src/f2.ts": ctrlAnswer("/b"), "src/f3.ts": ctrlAnswer("/c"),
		"src/f4.ts": emptyAnswer, "src/tom.controller.ts": emptyAnswer, "src/f5.ts": "not json",
	}}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	want := ModelCoverage{Sent: 6, WithFacts: 3, Empty: 2, EmptyWithCandidates: 1, Failed: 1}
	if rep.ModelCoverage != want {
		t.Fatalf("model_coverage = %+v, want %+v", rep.ModelCoverage, want)
	}
}

func TestFullScan_ModelEmptyIsReported(t *testing.T) {
	files := fiveFiles()
	files["src/tom.controller.ts"] = astRouteSource
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/tom.controller.ts"] = emptyAnswer
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range rep.Metrics {
		if m.Path == "src/tom.controller.ts" {
			found = m.ModelEmpty
		} else if m.ModelEmpty {
			t.Errorf("%s is marked model_empty", m.Path)
		}
	}
	if !found {
		t.Fatalf("metrics = %+v", rep.Metrics)
	}
	if !containsStr(rep.Limitations, "1 files: the model found nothing where the deterministic pass found facts") {
		t.Fatalf("limitations = %v", rep.Limitations)
	}
	if !rep.Complete {
		t.Fatalf("one empty answer keeps the run complete: %v", rep.Limitations)
	}
}

func TestFullScan_AllEmptyRerunIsStillIncomplete(t *testing.T) {
	files := manyFiles(12)
	e := newScanRepoT(t, files, true)
	warn := "the model returned no facts for any of 12 files"
	for run := 1; run <= 2; run++ {
		ab := allAnswers(files, emptyAnswer)
		rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
		if err != nil {
			t.Fatal(err)
		}
		if rep.Complete || rep.ModelCoverage.Sent != 12 || !containsStr(rep.QualityWarnings, warn) {
			t.Fatalf("run %d: complete=%v coverage=%+v warnings=%v", run, rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
		}
	}
	good := &answerBackend{answers: map[string]string{}}
	for p := range files {
		good.answers[p] = ctrlAnswer("/" + p)
	}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, good))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Complete || rep.ModelCoverage.WithFacts != 12 {
		t.Fatalf("third run: complete=%v coverage=%+v limitations=%v", rep.Complete, rep.ModelCoverage, rep.Limitations)
	}
}

func TestFullScan_TenFilesBoundary(t *testing.T) {
	files := manyFiles(10)
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || !containsStr(rep.QualityWarnings, "the model returned no facts for any of 10 files") {
		t.Fatalf("10 empty files: complete=%v warnings=%v", rep.Complete, rep.QualityWarnings)
	}

	e2 := newScanRepoT(t, files, true)
	ab := allAnswers(files, emptyAnswer)
	ab.answers["src/f3.ts"] = ctrlAnswer("/a")
	rep, err = FullScan(context.Background(), e2.g, fullOpts(e2, ab))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Complete || len(rep.QualityWarnings) != 0 {
		t.Fatalf("10 files, one with facts: complete=%v warnings=%v", rep.Complete, rep.QualityWarnings)
	}
}

func TestFullScan_FactsDroppedAtCommitCountAsEmpty(t *testing.T) {
	files := fiveFiles()
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/f1.ts"] = `{"status":"extracted","facts":[{"kind":"banana","to":"x"}]}`
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	if want := (ModelCoverage{Sent: 5, WithFacts: 4, Empty: 1}); rep.ModelCoverage != want {
		t.Fatalf("model_coverage = %+v, want %+v", rep.ModelCoverage, want)
	}
}

func TestFullScan_ImportOnlyMergeIsPlainEmpty(t *testing.T) {
	files := fiveFiles()
	files["src/types.ts"] = "import { Thing } from './f1';\nexport type T = Thing;\n"
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/types.ts"] = emptyAnswer
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Metrics {
		if m.Path == "src/types.ts" && m.ModelEmpty {
			t.Errorf("import-only merge marked model_empty")
		}
	}
	if rep.ModelCoverage.Empty != 1 || rep.ModelCoverage.EmptyWithCandidates != 0 {
		t.Fatalf("model_coverage = %+v", rep.ModelCoverage)
	}
}

func TestFullScan_DroppedFactsWithOtherStatusCountAsEmpty(t *testing.T) {
	files := fiveFiles()
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/f1.ts"] = `{"status":"no_runtime_architecture","facts":[{"kind":"banana","to":"x"}]}`
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	if want := (ModelCoverage{Sent: 5, WithFacts: 4, Empty: 1}); rep.ModelCoverage != want {
		t.Fatalf("model_coverage = %+v, want %+v", rep.ModelCoverage, want)
	}
}

func TestFullScan_AllTypeOnlyWithDroppedFactsIsIncomplete(t *testing.T) {
	files := manyFiles(12)
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, `{"status":"type_only","facts":[{"kind":"banana","to":"x"}]}`)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || rep.ModelCoverage.WithFacts != 0 || !containsStr(rep.QualityWarnings, "the model returned no facts for any of 12 files") {
		t.Fatalf("complete=%v coverage=%+v warnings=%v", rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
	}
}

func TestFullScan_DroppedFactAndCandidatesIsEmptyWithCandidates(t *testing.T) {
	files := fiveFiles()
	files["src/tom.controller.ts"] = astRouteSource
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/tom.controller.ts"] = `{"status":"type_only","facts":[{"kind":"banana","to":"x"}]}`
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	if want := (ModelCoverage{Sent: 6, WithFacts: 5, Empty: 1, EmptyWithCandidates: 1}); rep.ModelCoverage != want {
		t.Fatalf("model_coverage = %+v, want %+v", rep.ModelCoverage, want)
	}
}

func TestFullScan_AllEmptyWithSkippedFileRerunIsStillIncomplete(t *testing.T) {
	files := manyFiles(12)
	files["src/big.ts"] = "export const big = '" + strings.Repeat("x", 300*1024) + "';\n"
	e := newScanRepoT(t, files, true)
	for run := 1; run <= 2; run++ {
		rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
		if err != nil {
			t.Fatal(err)
		}
		if rep.Complete || (run == 1 && len(rep.Skipped) != 1) {
			t.Fatalf("run %d: complete=%v skipped=%v coverage=%+v", run, rep.Complete, rep.Skipped, rep.ModelCoverage)
		}
	}
}

func TestFullScan_InterruptedAllEmptyFirstScanIsIncomplete(t *testing.T) {
	files := manyFiles(14)
	e := newScanRepoT(t, files, true)
	ctx, cancel := context.WithCancel(context.Background())
	ab := allAnswers(files, emptyAnswer)
	ab.cancelAfter, ab.cancel = 2, cancel
	if _, err := FullScan(ctx, e.g, fullOpts(e, ab)); err == nil {
		t.Fatal("the interrupted run must report the cancellation")
	}
	cancel()
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || rep.ModelCoverage.Sent == 0 || !strings.Contains(strings.Join(rep.QualityWarnings, "|"), "the model returned no facts for any of") {
		t.Fatalf("resumed run: complete=%v coverage=%+v warnings=%v", rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
	}
}

func TestFullScan_SecondDomainAllEmptyIsIncomplete(t *testing.T) {
	files := map[string]string{"src/a.ts": "export const a = 1;\n"}
	for i := 1; i <= 12; i++ {
		files[fmt.Sprintf("lib/l%d.ts", i)] = fmt.Sprintf("export const l%d = 1;\n", i)
	}
	e := newScanRepoT(t, files, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml",
		"domains:\n  d1:\n    scan:\n      include: [\"src/**\"]\n  d2:\n    scan:\n      include: [\"lib/**\"]\ntech: [typescript]\n")
	commitAllT(t, e.root, "manifest")
	ab := allAnswers(files, emptyAnswer)
	ab.answers["src/a.ts"] = ctrlAnswer("/a")
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || !containsStr(rep.QualityWarnings, "the model returned no facts for any of 12 files in domain d2") {
		t.Fatalf("complete=%v warnings=%v", rep.Complete, rep.QualityWarnings)
	}
}

func TestFullScan_CleanRunReportsEmptyQualityWarningsList(t *testing.T) {
	files := fiveFiles()
	e := newScanRepoT(t, files, true)
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, ctrlAnswer("/a"))))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rep)
	if !rep.Complete || !strings.Contains(string(raw), `"quality_warnings":[]`) {
		t.Fatalf("complete=%v report=%s", rep.Complete, raw)
	}
}

// corroboratedControllers is n controllers whose one route the parser finds,
// and a backend that answers each with that same endpoint: every model fact
// corroborates a parser fact ("ast+llm", evidence under chronicle-ast).
func corroboratedControllers(n int) (map[string]string, *answerBackend) {
	files := map[string]string{}
	ab := &answerBackend{answers: map[string]string{}}
	for i := 1; i <= n; i++ {
		p := fmt.Sprintf("src/c%d.controller.ts", i)
		files[p] = fmt.Sprintf("import { Controller, Get } from '@nestjs/common';\n\n@Controller('c%d')\nexport class C%dController {\n  @Get('status')\n  status() { return 'ok'; }\n}\n", i, i)
		ab.answers[p] = ctrlAnswer(fmt.Sprintf("/c%d/status", i))
	}
	return files, ab
}

// modelOrigins counts the facts of the scan's stored readings by origin tag.
func modelOrigins(t *testing.T, s *store.Store, domain, head string) map[string]int {
	t.Helper()
	rev, err := s.GetRevisionBySHA(domain, head)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListScanExtractions(rev.RevisionID, domain)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range rows {
		var facts []map[string]any
		if err := json.Unmarshal([]byte(r.FactsJSON), &facts); err != nil {
			continue
		}
		for _, f := range facts {
			o, _ := f["origin"].(string)
			out[o]++
		}
	}
	return out
}

func TestFullScan_HealthyCorroboratedScanStaysCompleteOnRerun(t *testing.T) {
	files, ab := corroboratedControllers(12)
	e := newScanRepoT(t, files, true)
	for run := 1; run <= 3; run++ {
		rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
		if err != nil {
			t.Fatal(err)
		}
		wantSent := 0
		if run == 1 {
			wantSent = 12
		}
		if !rep.Complete || rep.ModelCoverage.Sent != wantSent || len(rep.QualityWarnings) != 0 {
			t.Fatalf("run %d: complete=%v coverage=%+v warnings=%v", run, rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
		}
		if run == 1 {
			// The fixture is what it claims: every model fact corroborates a parser fact.
			if o := modelOrigins(t, e.s, "d", rep.HeadSHA); o["ast+llm"] != 12 || o[""] != 0 {
				t.Fatalf("origins = %v, want 12 ast+llm and no model-only fact", o)
			}
		}
	}
}

// By the stored-readings rule the model "stated something" when a stored
// reading holds a fact that is not the parser's alone — whether or not that
// fact then left evidence in the graph. One such fact among eleven empty
// answers is therefore enough: no run is refused.
func TestFullScan_OneUnanchoredFactDoesNotRefuse(t *testing.T) {
	files := manyFiles(12)
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, emptyAnswer)
	ab.answers["src/f3.ts"] = ctrlAnswer("/a") // survives cleaning; nothing in f3.ts anchors it
	for run := 1; run <= 3; run++ {
		rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
		if err != nil {
			t.Fatal(err)
		}
		wantSent := 0
		if run == 1 {
			wantSent = 12
		}
		if !rep.Complete || rep.ModelCoverage.Sent != wantSent {
			t.Fatalf("run %d: complete=%v coverage=%+v warnings=%v", run, rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
		}
		if strings.Contains(strings.Join(rep.QualityWarnings, "|"), "the model returned no facts for any of") {
			t.Fatalf("run %d: warnings = %v", run, rep.QualityWarnings)
		}
	}
}

func scanCoverageRows(t *testing.T, s *store.Store, domain string) []store.CoverageRow {
	t.Helper()
	all, err := s.ListCoverage(domain)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.CoverageRow
	for _, c := range all {
		if c.ExtractorID == scanExtractorID {
			out = append(out, c)
		}
	}
	return out
}

func TestFullScan_RefusedDomainWithNothingSentStatesReasonAndResends(t *testing.T) {
	files := manyFiles(12)
	e := newScanRepoT(t, files, true)
	warn := "the model returned no facts for any of 12 files"
	var kept []store.CoverageRow // the scan's coverage rows as the last wave of a run left them
	for run := 1; run <= 2; run++ {
		o := fullOpts(e, allAnswers(files, emptyAnswer))
		o.OnFiles = func([]FileMetric) { kept = scanCoverageRows(t, e.s, "d") }
		rep, err := FullScan(context.Background(), e.g, o)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Complete || rep.ModelCoverage.Sent != 12 || !containsStr(rep.QualityWarnings, warn) || !containsStr(rep.Limitations, warn) {
			t.Fatalf("run %d: complete=%v coverage=%+v warnings=%v", run, rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
		}
	}
	// The state a refusal must never leave behind, put back by hand: every file
	// covered at its blob, no reading with a model fact.
	if len(kept) != 12 {
		t.Fatalf("captured %d coverage rows, want 12", len(kept))
	}
	for _, c := range kept {
		if err := e.s.UpsertCoverage(c); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.ModelCoverage.Sent != 0 {
		t.Fatalf("the restored rows must make the run send nothing: %+v", rep.ModelCoverage)
	}
	if rep.Complete || !containsStr(rep.QualityWarnings, warn) || !containsStr(rep.Limitations, warn) {
		t.Fatalf("nothing sent: complete=%v warnings=%v limitations=%v", rep.Complete, rep.QualityWarnings, rep.Limitations)
	}
	if left := scanCoverageRows(t, e.s, "d"); len(left) != 0 {
		t.Fatalf("%d coverage rows left after the refusal", len(left))
	}
	rep, err = FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || rep.ModelCoverage.Sent != 12 {
		t.Fatalf("after the refusal the files are sent again: complete=%v coverage=%+v", rep.Complete, rep.ModelCoverage)
	}
}

func TestFullScan_RefusedDomainClearsOnSameCommitWhenTheModelAnswers(t *testing.T) {
	files, good := corroboratedControllers(12)
	e := newScanRepoT(t, files, true)
	warn := "the model returned no facts for any of"
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, allAnswers(files, emptyAnswer)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete || !strings.Contains(strings.Join(rep.QualityWarnings, "|"), warn) {
		t.Fatalf("run 1: complete=%v warnings=%v", rep.Complete, rep.QualityWarnings)
	}
	if o := modelOrigins(t, e.s, "d", rep.HeadSHA); o["ast"] != 12 || o["ast+llm"] != 0 || o[""] != 0 {
		t.Fatalf("run 1 origins = %v, want 12 parser-only facts", o)
	}
	for run := 2; run <= 3; run++ {
		rep, err = FullScan(context.Background(), e.g, fullOpts(e, good))
		if err != nil {
			t.Fatal(err)
		}
		want := ModelCoverage{}
		if run == 2 {
			want = ModelCoverage{Sent: 12, WithFacts: 12}
		}
		if !rep.Complete || rep.ModelCoverage != want || strings.Contains(strings.Join(rep.QualityWarnings, "|"), warn) {
			t.Fatalf("run %d: complete=%v coverage=%+v warnings=%v", run, rep.Complete, rep.ModelCoverage, rep.QualityWarnings)
		}
		if o := modelOrigins(t, e.s, "d", rep.HeadSHA); o["ast+llm"] != 12 || o["ast"] != 0 {
			t.Fatalf("run %d origins = %v, want 12 ast+llm", run, o)
		}
	}
}

// A fact the commit's cleaner drops (an unknown kind) is counted on the file's
// metric, the way the sanitizer's drops are.
func TestFullScan_CleanerDropsReachTheMetric(t *testing.T) {
	files := fiveFiles()
	e := newScanRepoT(t, files, true)
	ab := allAnswers(files, ctrlAnswer("/a"))
	ab.answers["src/f1.ts"] = `{"status":"extracted","facts":[{"kind":"banana","to":"x"}]}`
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, ab))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range rep.Metrics {
		if m.Path == "src/f1.ts" {
			found = true
			if m.Dropped != 1 {
				t.Errorf("dropped_facts of src/f1.ts = %d, want 1", m.Dropped)
			}
		} else if m.Dropped != 0 {
			t.Errorf("%s dropped_facts = %d, want 0", m.Path, m.Dropped)
		}
	}
	if !found {
		t.Fatal("no metric for src/f1.ts")
	}
}

func TestFullScanRetiresEditorHistory(t *testing.T) {
	const history = "src/.history/repairs.ts"
	const current = "src/repairs.ts"
	files := fiveFiles()
	files[history] = "route('GET', '/old', old)\n"
	files[current] = "route('GET', '/current', current)\n"
	e := newScanRepoT(t, files, true)
	rev, err := e.s.CreateRevision("d", "", gitT(t, e.root, "rev-parse", "HEAD"), "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	for file, target := range map[string]string{history: "/old", current: "/current"} {
		facts := `[{"kind":"endpoint","method":"GET","target":"` + target + `","from_type":"controller"}]`
		if _, err := e.g.SaveFileExtraction(rev, "d", file, "extracted", "controller", facts, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 2 || len(edges) != 2 {
		t.Fatalf("seed endpoints: %v %v", nodes, edges)
	}
	b := &answerBackend{answers: map[string]string{current: ctrlAnswer("/current")}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 1 || len(edges) != 1 || !strings.Contains(nodes[0], "current") {
		t.Fatalf("remaining endpoints: %v %v", nodes, edges)
	}
}

// The incremental snapshot build (incrementalDomain) retires what a skipped
// directory's files vouched for, as a full scan does: a base written before the
// directory was skipped still holds their facts.
func TestIncrementalBuildRetiresSkippedDirectoryFacts(t *testing.T) {
	const history = "src/.history/repairs.ts"
	const current = "src/repairs.ts"
	files := fiveFiles()
	files[history] = "route('GET', '/old', old)\n"
	files[current] = "route('GET', '/current', current)\n"
	e := newScanRepoT(t, files, true)
	head := gitT(t, e.root, "rev-parse", "HEAD")
	rev, err := e.s.CreateRevision("d", "", head, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	for file, target := range map[string]string{history: "/old", current: "/current"} {
		facts := `[{"kind":"endpoint","method":"GET","target":"` + target + `","from_type":"controller"}]`
		if _, err := e.g.SaveFileExtraction(rev, "d", file, "extracted", "controller", facts, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 2 || len(edges) != 2 {
		t.Fatalf("seed endpoints: %v %v", nodes, edges)
	}
	run := &fullRun{g: e.g, head: head}
	dr := &DomainReport{}
	if err := run.retireSkippedDirs(manifest.DomainEntry{Key: "d"}, dr); err != nil {
		t.Fatal(err)
	}
	if nodes, edges := activeEndpoints(t, e); len(nodes) != 1 || len(edges) != 1 || !strings.Contains(nodes[0], "current") {
		t.Fatalf("remaining endpoints: %v %v", nodes, edges)
	}
	if dr.Retired == 0 {
		t.Errorf("the report counts no retirement: %+v", dr)
	}
}
