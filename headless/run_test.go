package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alexdx2/chronicle-core/extract/deterministic"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// runEnv is a committed temp repo with a real store under .depbot/.
type runEnv struct {
	root string
	g    *graph.Graph
	m    *manifest.Manifest
	head string
}

func newRunEnv(t *testing.T) *runEnv {
	t.Helper()
	root := newRepo(t)
	write(t, root, "src/bad.ts", "export const bad = 1;\n")
	write(t, root, "src/big.ts", "export const big = 1;\n")
	write(t, root, "src/arr.ts", "export const arr = 1;\n")
	write(t, root, "src/app/[id]/page.tsx", "export default function P() { return null }\n")
	commitAll(t, root, "more sources")
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })

	s, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return &runEnv{
		root: root,
		g:    graph.New(s, reg),
		m: &manifest.Manifest{
			Tech:    []string{"typescript"},
			Domains: []manifest.DomainEntry{{Key: "d", Name: "d", Scan: manifest.ScanConfig{Include: []string{"src/**"}}}},
		},
		head: strings.TrimSpace(string(out)),
	}
}

func (e *runEnv) input(b llm.Backend, files ...string) RunInput {
	return RunInput{
		G: e.g, RepoRoot: e.root, ChronicleDir: filepath.Join(e.root, ".depbot"),
		Domain: "d", Manifest: e.m, HeadSHA: e.head, Files: files, Backend: b, Concurrency: 2,
	}
}

func TestRun_FakeBackend_EndToEnd(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/a.ts", "src/app/[id]/page.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Extracted != 1 || res.Failed != 0 {
		t.Fatalf("extracted/failed = %d/%d, want 1/0 (%+v)", res.Extracted, res.Failed, res.Files)
	}
	if res.Commit == nil || res.Commit.Imported != 2 || res.Commit.Errors != 0 {
		t.Fatalf("commit = %+v", res.Commit)
	}
	if res.Resolve == nil || res.Finalize == nil {
		t.Fatalf("resolve/finalize missing: %+v / %+v", res.Resolve, res.Finalize)
	}
	if res.Totals.InputTokens <= 0 || res.Totals.OutputTokens <= 0 {
		t.Errorf("totals = %+v", res.Totals)
	}
	if res.CostKnown {
		t.Error("fake backend cost must be unknown")
	}
	if len(res.Limitations) != 2 || res.Model != "fake:fake" {
		t.Errorf("limitations/model = %v / %q", res.Limitations, res.Model)
	}
	rev, err := e.g.Store().GetRevision(res.RevisionID)
	if err != nil || rev == nil {
		t.Fatalf("GetRevision: %v %v", rev, err)
	}
	if rev.TriggerKind != "ci_pipeline" || !strings.Contains(rev.Metadata, `"kind":"headless"`) {
		t.Errorf("revision = %+v; want ci_pipeline with metadata kind headless", rev)
	}
	// Commit records coverage with the blob of the file on disk.
	cov, err := e.g.Store().ListCoverage("d")
	if err != nil || len(cov) != 2 || cov[0].FilePath != "src/a.ts" || cov[0].BlobSHA == "" || cov[1].BlobSHA == "" {
		t.Errorf("coverage = %+v, err %v; want rows for both files, each with a blob", cov, err)
	}
	// Every stored reading is tied to the blob of the bytes it read.
	rows, err := e.g.Store().ListExtractions(res.RevisionID, "d")
	if err != nil || len(rows) == 0 {
		t.Fatalf("extractions = %+v, err %v", rows, err)
	}
	for _, r := range rows {
		if want, _ := gitutil.FileBlobSHA(e.root, r.FilePath); r.BlobSHA == "" || r.BlobSHA != want {
			t.Errorf("%s: blob_sha = %q, want %q", r.FilePath, r.BlobSHA, want)
		}
	}
	// The outbox was drained.
	if left, _ := filepath.Glob(filepath.Join(e.root, ".depbot", "scan-outbox", "*", "*.json")); len(left) != 0 {
		t.Errorf("outbox not drained: %v", left)
	}
}

func TestRun_InvalidResponseBecomesFailed(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/bad.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 1 || res.Extracted != 0 {
		t.Fatalf("extracted/failed = %d/%d, want 0/1", res.Extracted, res.Failed)
	}
	rows, err := e.g.Store().ListExtractions(res.RevisionID, "d")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "failed" || !strings.Contains(rows[0].ErrorMessage, "prose") {
		t.Fatalf("rows = %+v; want one failed row mentioning prose", rows)
	}
	if res.Files[0].Status != "failed" {
		t.Errorf("file status = %q", res.Files[0].Status)
	}
	// Two attempts: usage covers the retry.
	one, _ := llm.NewFake("testdata/fake").Complete(context.Background(), BuildPrompt("", "src/bad.ts", []byte("export const bad = 1;\n"), nil))
	if res.Files[0].Usage.InputTokens <= one.Usage.InputTokens {
		t.Errorf("usage %+v does not include the retry", res.Files[0].Usage)
	}
}

func TestRun_TopLevelArrayIsAccepted(t *testing.T) {
	e := newRunEnv(t)
	dir := t.TempDir()
	write(t, dir, "src__arr.ts.json", `[{"kind":"import","to":"./a","from_type":"provider"}]`)
	res, err := Run(context.Background(), e.input(llm.NewFake(dir), "src/arr.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Extracted != 1 || res.Failed != 0 || res.Files[0].Status != "extracted" {
		t.Fatalf("result = %+v", res)
	}
}

type errBackend struct{}

func (errBackend) Name() string  { return "err" }
func (errBackend) Model() string { return "err" }
func (errBackend) Complete(context.Context, llm.Request) (llm.Response, error) {
	return llm.Response{}, errors.New("boom 503")
}

func TestRun_ProviderErrorAndNotDiscoverable(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(errBackend{}, "src/a.ts", "src/missing.ts"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FileUsage{}
	for _, f := range res.Files {
		got[f.Path] = f
	}
	if got["src/a.ts"].Status != "provider_error" || !strings.Contains(got["src/a.ts"].Error, "boom") {
		t.Errorf("a.ts = %+v", got["src/a.ts"])
	}
	if got["src/missing.ts"].Status != "skipped" || got["src/missing.ts"].Error != "not discoverable" {
		t.Errorf("missing.ts = %+v", got["src/missing.ts"])
	}
	if res.Failed != 1 {
		t.Errorf("Failed = %d, want 1", res.Failed)
	}
}

func TestRun_CancelledContext(t *testing.T) {
	e := newRunEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, e.input(llm.NewFake("testdata/fake"), "src/a.ts")); err == nil {
		t.Fatal("cancelled context should return an error")
	}
}

func TestBuildPrompt_FirstLineIsFile(t *testing.T) {
	req := BuildPrompt("GUIDE-TEXT", "src/a.ts", []byte("export const a = 1;\n"),
		[]deterministic.Candidate{{Kind: "import", To: "./b"}})
	if !strings.HasPrefix(req.User, "File: src/a.ts\n") {
		t.Fatalf("User = %q", req.User)
	}
	for _, want := range []string{`"to":"./b"`, "<<<FILE\nexport const a = 1;\n\nFILE>>>"} {
		if !strings.Contains(req.User, want) {
			t.Errorf("User missing %q:\n%s", want, req.User)
		}
	}
	if !strings.HasPrefix(req.System, "GUIDE-TEXT") || !strings.Contains(req.System, "## Output contract") {
		t.Errorf("System = %q", req.System)
	}
	none := BuildPrompt("g", "src/a.ts", nil, nil)
	if !strings.Contains(none.User, "candidates (merge the confident ones, drop the wrong ones):\nnone\n") {
		t.Errorf("no-candidates prompt: %q", none.User)
	}
}

func TestRun_EmptyFilesDoesNothing(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(errBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	if res.RevisionID != 0 || len(res.Files) != 0 || res.Totals.InputTokens != 0 ||
		len(res.Limitations) != 1 || res.Limitations[0] != "no files to extract" {
		t.Fatalf("result = %+v", res)
	}
	if revs, _ := e.g.Store().GetRevisionBySHA("d", e.head); revs != nil {
		t.Errorf("a revision was claimed: %+v", revs)
	}
}

// blockingBackend holds every call until the context is cancelled.
type blockingBackend struct{}

func (blockingBackend) Name() string  { return "block" }
func (blockingBackend) Model() string { return "block" }
func (blockingBackend) Complete(ctx context.Context, _ llm.Request) (llm.Response, error) {
	<-ctx.Done()
	return llm.Response{}, ctx.Err()
}

// A cancelled run leaves claimed obligations behind, but re-discovery on the
// same head resets them, so a rerun extracts normally instead of silently
// doing nothing.
func TestRun_RerunAfterCancelledRunExtracts(t *testing.T) {
	e := newRunEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	if _, err := Run(ctx, e.input(blockingBackend{}, "src/a.ts")); err == nil {
		t.Fatal("first run should end with the cancellation")
	}
	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/a.ts"))
	if err != nil || res.Extracted != 1 || res.Commit.Imported != 1 {
		t.Fatalf("rerun: err %v res %+v", err, res)
	}
}

// cancelOnSecond answers the first call from the fake, then cancels the run.
type cancelOnSecond struct {
	inner  llm.Backend
	cancel context.CancelFunc
	calls  int
}

func (c *cancelOnSecond) Name() string  { return "fake" }
func (c *cancelOnSecond) Model() string { return "fake" }
func (c *cancelOnSecond) Complete(ctx context.Context, r llm.Request) (llm.Response, error) {
	c.calls++
	if c.calls == 2 {
		c.cancel()
		return llm.Response{}, ctx.Err()
	}
	return c.inner.Complete(ctx, r)
}

func TestRun_CancelMidWaveKeepsCompletedWork(t *testing.T) {
	e := newRunEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &cancelOnSecond{inner: llm.NewFake("testdata/fake"), cancel: cancel}
	in := e.input(b, "src/a.ts", "src/arr.ts")
	in.Concurrency = 1
	res, err := Run(ctx, in)
	if !errors.Is(err, context.Canceled) || res == nil {
		t.Fatalf("res = %v, err = %v; want partial result and context.Canceled", res, err)
	}
	counts := map[string]int{}
	for _, f := range res.Files {
		counts[f.Status]++
	}
	if len(res.Files) != 2 || counts["cancelled"] != 1 || counts["failed"] != 0 || counts["extracted"]+counts["no_runtime_architecture"] != 1 {
		t.Fatalf("files = %+v", res.Files)
	}
	if res.Commit == nil || res.Commit.Imported != 1 {
		t.Fatalf("commit = %+v; want the completed file committed", res.Commit)
	}
	rows, _ := e.g.Store().ListExtractions(res.RevisionID, "d")
	if len(rows) != 1 {
		t.Errorf("extraction rows = %+v; want exactly one", rows)
	}
	if left, _ := filepath.Glob(filepath.Join(e.root, ".depbot", "scan-outbox", "*", "*")); len(left) != 0 {
		t.Errorf("outbox not drained: %v", left)
	}
	// The completed file keeps its coverage row; the cancelled one has none.
	cov, err := e.g.Store().ListCoverage("d")
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, c := range cov {
		covered[c.FilePath] = c.BlobSHA != ""
	}
	for _, f := range res.Files {
		switch f.Status {
		case "cancelled":
			if _, ok := covered[f.Path]; ok {
				t.Errorf("cancelled %s must not have coverage", f.Path)
			}
		default:
			if !covered[f.Path] {
				t.Errorf("completed %s lost its coverage row on the cancel path: %+v", f.Path, cov)
			}
		}
	}
}

func TestRun_RerunWithSatisfiedObligationsSaysSo(t *testing.T) {
	e := newRunEnv(t)
	in := e.input(llm.NewFake("testdata/fake"), "src/a.ts")
	first, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	const msg = "nothing to extract: all files already satisfied for this head"
	for _, l := range first.Limitations {
		if l == msg {
			t.Fatalf("first run did work, must not say %q", msg)
		}
	}
	second, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range second.Limitations {
		found = found || l == msg
	}
	if !found {
		t.Fatalf("second run is a no-op and must say so, limitations = %v", second.Limitations)
	}
}

type longErrBackend struct{}

func (longErrBackend) Name() string  { return "err" }
func (longErrBackend) Model() string { return "err" }
func (longErrBackend) Complete(context.Context, llm.Request) (llm.Response, error) {
	return llm.Response{}, errors.New(strings.Repeat("é", 3000))
}

func TestRun_ProviderErrorIsCappedOnRuneBoundary(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(longErrBackend{}, "src/a.ts"))
	if err != nil {
		t.Fatal(err)
	}
	msg := res.Files[0].Error
	if len(msg) > 2000 || !utf8.ValidString(msg) || len(msg) < 1990 {
		t.Fatalf("error len %d valid=%v", len(msg), utf8.ValidString(msg))
	}
	if got := truncate("aé", 2); got != "a" {
		t.Errorf("truncate mid-rune = %q", got)
	}
}

func TestRun_SkipsLargeAndBinaryFiles(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/big.ts", strings.Repeat("x", 600))
	write(t, e.root, "src/bin.ts", "ab\x00cd")
	commitAll(t, e.root, "big+bin")
	in := e.input(errBackend{}, "src/big.ts", "src/bin.ts")
	in.MaxFileBytes = 500
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FileUsage{}
	for _, f := range res.Files {
		got[f.Path] = f
	}
	if f := got["src/big.ts"]; f.Status != "skipped" || !strings.Contains(f.Error, "file too large (600 bytes > cap 500)") {
		t.Errorf("big = %+v", f)
	}
	if f := got["src/bin.ts"]; f.Status != "skipped" || f.Error != "skipped: binary file" {
		t.Errorf("bin = %+v", f)
	}
	if res.Totals.InputTokens != 0 || res.Failed != 0 {
		t.Errorf("no LLM call expected: %+v", res)
	}
	rows, _ := e.g.Store().ListExtractions(res.RevisionID, "d")
	if len(rows) != 2 || rows[0].Status != "skipped" || rows[1].Status != "skipped" {
		t.Errorf("rows = %+v", rows)
	}
}

func TestRun_DuplicateFilesRunOnce(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/a.ts", "src/a.ts"))
	if err != nil || len(res.Files) != 1 {
		t.Fatalf("err %v files %+v", err, res.Files)
	}
}

// slowFileBackend answers from the fake fixtures, except for src/slow.ts, whose
// call hangs until the context ends. onSlow, when set, runs once the call has
// started.
type slowFileBackend struct {
	inner  llm.Backend
	onSlow func()
	calls  atomic.Int64
}

func (b *slowFileBackend) Name() string  { return "fake" }
func (b *slowFileBackend) Model() string { return "fake" }
func (b *slowFileBackend) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	b.calls.Add(1)
	if strings.HasPrefix(req.User, "File: src/slow.ts\n") {
		if b.onSlow != nil {
			b.onSlow()
		}
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}
	return b.inner.Complete(ctx, req)
}

func TestRun_FileTimeoutMarksFileFailedAndContinues(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/slow.ts", "export const slow = 1;\n")
	commitAll(t, e.root, "slow")
	b := &slowFileBackend{inner: llm.NewFake("testdata/fake")}
	in := e.input(b, "src/a.ts", "src/slow.ts")
	in.FileTimeout = 80 * time.Millisecond
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatalf("a per-file timeout must not fail the run: %v", err)
	}
	var slow, fast *FileUsage
	for i := range res.Files {
		switch res.Files[i].Path {
		case "src/slow.ts":
			slow = &res.Files[i]
		case "src/a.ts":
			fast = &res.Files[i]
		}
	}
	if slow == nil || slow.Status != "failed" || !strings.HasPrefix(slow.Error, "timeout:") {
		t.Fatalf("slow = %+v", slow)
	}
	if fast == nil || fast.Status != "extracted" {
		t.Fatalf("fast = %+v", fast)
	}
	if res.Failed != 1 {
		t.Fatalf("failed = %d, want 1", res.Failed)
	}
}

func TestRun_ParentCancelIsNotATimeout(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/slow.ts", "export const slow = 1;\n")
	commitAll(t, e.root, "slow")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &slowFileBackend{inner: llm.NewFake("testdata/fake"), onSlow: cancel}
	in := e.input(b, "src/a.ts", "src/slow.ts")
	in.FileTimeout = time.Minute // a limit is set, but the parent ends first
	res, err := Run(ctx, in)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for _, f := range res.Files {
		if strings.HasPrefix(f.Error, "timeout:") {
			t.Fatalf("parent cancellation reported as a file timeout: %+v", f)
		}
		if f.Path == "src/slow.ts" && f.Status != "cancelled" {
			t.Fatalf("slow = %+v, want cancelled", f)
		}
	}
}

func TestRun_FileMetricsBytesPartsFacts(t *testing.T) {
	e := newRunEnv(t)
	const factsSrc = "export class A { constructor(b: B, c: C) {} }\n"
	write(t, e.root, "src/facts.ts", factsSrc)
	write(t, e.root, "src/big.ts", strings.Repeat("// padding line to make the file long enough to split\n", 400))
	commitAll(t, e.root, "metrics")

	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/facts.ts"))
	if err != nil {
		t.Fatal(err)
	}
	f := res.Files[0]
	if f.Status != "extracted" || f.Bytes != int64(len(factsSrc)) || f.Parts != 1 || f.Facts != 2 {
		t.Fatalf("facts.ts = %+v; want extracted, %d bytes, 1 part, 2 facts", f, len(factsSrc))
	}

	in := e.input(llm.NewFake("testdata/fake"), "src/big.ts")
	in.ContextWindow = 4096
	res, err = Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Files[0]; f.Parts <= 1 || f.Bytes < 20000 {
		t.Fatalf("big.ts = %+v; want several parts of a 20 KB file", f)
	}
}

func TestRun_OnFilesCalledPerWaveAfterCoverage(t *testing.T) {
	e := newRunEnv(t)
	var calls, seen int
	in := e.input(llm.NewFake("testdata/fake"), "src/a.ts", "src/arr.ts", "src/bad.ts")
	in.OnFiles = func(files []FileUsage) {
		calls++
		seen += len(files)
		cov, err := e.g.Store().ListCoverage("d")
		if err != nil {
			t.Errorf("ListCoverage: %v", err)
		}
		have := map[string]bool{}
		for _, c := range cov {
			have[c.FilePath] = true
		}
		for _, f := range files {
			if f.Status == "extracted" && !have[f.Path] {
				t.Errorf("OnFiles saw %s before its coverage was recorded", f.Path)
			}
		}
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if calls == 0 || seen != len(res.Files) {
		t.Fatalf("calls %d, files seen %d, result files %d", calls, seen, len(res.Files))
	}
}

func TestRun_OnFileDoneBeforeWaveCommit(t *testing.T) {
	e := newRunEnv(t)
	var mu sync.Mutex
	done := map[string]string{}
	var doneAtFirstOnFiles int
	in := e.input(llm.NewFake("testdata/fake"), "src/a.ts", "src/arr.ts", "src/bad.ts")
	in.OnFileDone = func(path, status string) {
		mu.Lock()
		defer mu.Unlock()
		done[path] = status
	}
	first := true
	in.OnFiles = func(files []FileUsage) {
		mu.Lock()
		defer mu.Unlock()
		if first {
			first = false
			doneAtFirstOnFiles = len(done)
		}
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != len(res.Files) || doneAtFirstOnFiles != len(res.Files) {
		t.Fatalf("OnFileDone saw %d files (%d before the first commit callback), result has %d", len(done), doneAtFirstOnFiles, len(res.Files))
	}
	for _, f := range res.Files {
		if done[f.Path] != f.Status {
			t.Errorf("%s: OnFileDone status %q, result %q", f.Path, done[f.Path], f.Status)
		}
	}
}

// answerBackend answers each file from a map the test edits between runs.
type answerBackend struct {
	mu      sync.Mutex
	answers map[string]string
}

func (b *answerBackend) Name() string  { return "fake" }
func (b *answerBackend) Model() string { return "fake" }
func (b *answerBackend) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	first, _, _ := strings.Cut(req.User, "\n")
	path := strings.TrimPrefix(first, "File: ")
	b.mu.Lock()
	text, ok := b.answers[path]
	b.mu.Unlock()
	if !ok {
		text = `{"status":"extracted","from_type":"provider","facts":[]}`
	}
	return llm.Response{Text: text, Model: "fake", Usage: llm.Usage{InputTokens: 10, OutputTokens: 10}}, nil
}

func (b *answerBackend) set(path, text string) {
	b.mu.Lock()
	b.answers[path] = text
	b.mu.Unlock()
}

func (e *runEnv) newHead(t *testing.T) {
	t.Helper()
	out, err := exec.Command("git", "-C", e.root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	e.head = strings.TrimSpace(string(out))
}

func endpointsAnswer(paths ...string) string {
	var facts []string
	for _, p := range paths {
		facts = append(facts, `{"kind":"endpoint","method":"GET","target":"`+p+`","from_type":"controller"}`)
	}
	return `{"status":"extracted","from_type":"controller","facts":[` + strings.Join(facts, ",") + `]}`
}

func activeNodeByName(t *testing.T, e *runEnv, nodeType, contains string) (found, active bool) {
	t.Helper()
	nodes, err := e.g.Store().ListNodes(store.NodeFilter{Domain: "d", NodeType: nodeType})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if strings.Contains(n.NodeKey, contains) {
			found = true
			if n.Status == "active" {
				active = true
			}
		}
	}
	return
}

func TestRun_RereadFileRetiresVanishedFacts(t *testing.T) {
	e := newRunEnv(t)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": endpointsAnswer("/a", "/b")}}
	write(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\nroute('GET', '/b', b)\n")
	commitAll(t, e.root, "ctrl")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/ctrl.ts")); err != nil {
		t.Fatal(err)
	}
	if found, active := activeNodeByName(t, e, "endpoint", "/b"); !found || !active {
		t.Fatalf("setup: endpoint /b found=%v active=%v", found, active)
	}
	write(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\n")
	commitAll(t, e.root, "drop b")
	e.newHead(t)
	b.set("src/ctrl.ts", endpointsAnswer("/a"))
	res, err := Run(context.Background(), e.input(b, "src/ctrl.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if found, active := activeNodeByName(t, e, "endpoint", "/b"); !found || active {
		t.Errorf("endpoint /b found=%v active=%v, want present but not active", found, active)
	}
	if _, active := activeNodeByName(t, e, "endpoint", "/a"); !active {
		t.Errorf("endpoint /a must stay active")
	}
	edges, err := e.g.Store().ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if err != nil {
		t.Fatal(err)
	}
	var activeA, activeB int
	for _, ed := range edges {
		if !ed.Active {
			continue
		}
		if strings.HasSuffix(ed.EdgeKey, "/b:EXPOSES_ENDPOINT") || strings.Contains(ed.EdgeKey, "/b:") {
			activeB++
		} else if strings.Contains(ed.EdgeKey, "/a:") {
			activeA++
		}
	}
	if activeB != 0 || activeA == 0 {
		t.Errorf("EXPOSES_ENDPOINT active a=%d b=%d (edges %+v)", activeA, activeB, edges)
	}
	if res.Retired.Edges < 1 {
		t.Errorf("Retired = %+v, want Edges >= 1", res.Retired)
	}
}

func TestRun_FactStillStatedElsewhereSurvives(t *testing.T) {
	e := newRunEnv(t)
	cons := func(topic string) string {
		return `{"status":"extracted","from_type":"provider","facts":[{"kind":"consumes","to":"` + topic + `","from_type":"provider"}]}`
	}
	b := &answerBackend{answers: map[string]string{"src/a.ts": cons("t"), "src/b.ts": cons("t")}}
	write(t, e.root, "src/a.ts", "// consumes \"t\"\n")
	write(t, e.root, "src/b.ts", "// consumes \"t\"\n")
	commitAll(t, e.root, "consumers")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/a.ts", "src/b.ts")); err != nil {
		t.Fatal(err)
	}
	if found, active := activeNodeByName(t, e, "topic", ":t"); !found || !active {
		t.Fatalf("setup: topic t found=%v active=%v", found, active)
	}
	write(t, e.root, "src/a.ts", "export const a = 2;\n")
	commitAll(t, e.root, "edit a")
	e.newHead(t)
	b.set("src/a.ts", `{"status":"extracted","from_type":"provider","facts":[]}`)
	if _, err := Run(context.Background(), e.input(b, "src/a.ts")); err != nil {
		t.Fatal(err)
	}
	if _, active := activeNodeByName(t, e, "topic", ":t"); !active {
		t.Errorf("topic t is still consumed by src/b.ts and must stay active")
	}
	edges, err := e.g.Store().ListEdges(store.EdgeFilter{EdgeType: "CONSUMES_TOPIC"})
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, ed := range edges {
		if ed.Active {
			active++
		}
	}
	if active != 1 {
		t.Errorf("active CONSUMES edges = %d, want 1 (b's): %+v", active, edges)
	}
}

func TestRun_OverCapFileFailsOnlyThatFile(t *testing.T) {
	e := newRunEnv(t)
	res, err := Run(context.Background(), e.input(llm.NewFake("testdata/fake"), "src/big.ts", "src/a.ts"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var big, a *FileUsage
	for i := range res.Files {
		switch res.Files[i].Path {
		case "src/big.ts":
			big = &res.Files[i]
		case "src/a.ts":
			a = &res.Files[i]
		}
	}
	if big == nil || a == nil {
		t.Fatalf("files = %+v", res.Files)
	}
	if big.Status != "failed" || !strings.Contains(big.Error, "too many facts") {
		t.Errorf("big = %+v; want failed with too many facts", big)
	}
	if a.Status != "extracted" {
		t.Errorf("a = %+v; want extracted", a)
	}
	if res.Extracted != 1 || res.Failed != 1 {
		t.Errorf("extracted/failed = %d/%d", res.Extracted, res.Failed)
	}
}

func producesAnswer(topic string) string {
	if topic == "" {
		return `{"status":"extracted","from_type":"provider","facts":[]}`
	}
	return `{"status":"extracted","from_type":"provider","facts":[{"kind":"produces","to":"` + topic + `","transport":"kafka"}]}`
}

func topicState(t *testing.T, e *runEnv, contains string) (found, active bool, activeEdges int) {
	t.Helper()
	found, active = activeNodeByName(t, e, "topic", contains)
	edges, err := e.g.Store().ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range edges {
		if ed.Active && strings.Contains(ed.ToNodeKey, contains) {
			activeEdges++
		}
	}
	return
}

func TestRun_RetiredTopicStaysRetiredAfterTrustRecalc(t *testing.T) {
	e := newRunEnv(t)
	b := &answerBackend{answers: map[string]string{"src/pub.ts": producesAnswer("orders-v2")}}
	step := func(src string, ans string) {
		t.Helper()
		write(t, e.root, "src/pub.ts", src)
		commitAll(t, e.root, "pub")
		e.newHead(t)
		b.set("src/pub.ts", ans)
		if _, err := Run(context.Background(), e.input(b, "src/pub.ts")); err != nil {
			t.Fatal(err)
		}
	}
	recalc := func() {
		t.Helper()
		if err := e.g.RecalculateAllTrust(); err != nil {
			t.Fatal(err)
		}
	}
	step("import { emit } from 'queue-lib'\nemit('orders-v2')\n", producesAnswer("orders-v2"))
	if found, active, n := topicState(t, e, "orders-v2"); !found || !active || n != 1 {
		t.Fatalf("setup: found=%v active=%v edges=%d", found, active, n)
	}
	// run 2: the file no longer states it
	step("export const x = 1\n", producesAnswer(""))
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Fatalf("run 2: active=%v edges=%d", active, n)
	}
	recalc()
	// an unrelated third run
	write(t, e.root, "src/other.ts", "export const o = 1\n")
	commitAll(t, e.root, "other")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/other.ts")); err != nil {
		t.Fatal(err)
	}
	recalc()
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Errorf("after recalc and a third run: active=%v edges=%d", active, n)
	}
	// stated again (revived), then dropped again: ends inactive after a recalc
	step("import { emit } from 'queue-lib'\nemit('orders-v2')\n", producesAnswer("orders-v2"))
	if _, active, _ := topicState(t, e, "orders-v2"); !active {
		t.Fatalf("restated topic did not come back")
	}
	step("export const y = 2\n", producesAnswer(""))
	recalc()
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Errorf("revived then dropped: active=%v edges=%d", active, n)
	}
}

// sleepBackend takes d per call (or until the context ends).
type sleepBackend struct {
	window int
	d      time.Duration
}

func (*sleepBackend) Name() string         { return "sleep" }
func (*sleepBackend) Model() string        { return "sleep" }
func (s *sleepBackend) ContextWindow() int { return s.window }
func (s *sleepBackend) Complete(ctx context.Context, _ llm.Request) (llm.Response, error) {
	select {
	case <-time.After(s.d):
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
	return llm.Response{Text: `{"status":"extracted","facts":[]}`}, nil
}

func TestRun_TimeLimitScalesWithParts(t *testing.T) {
	e := newRunEnv(t)
	body := strings.Repeat("export const filler = 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx';\n", 400)
	write(t, e.root, "src/long.ts", body)
	commitAll(t, e.root, "long")
	in := e.input(&sleepBackend{window: 8000, d: 60 * time.Millisecond}, "src/long.ts")
	in.FileTimeout = 100 * time.Millisecond
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f := res.Files[0]
	if f.Parts < 3 || f.Status != "extracted" {
		t.Fatalf("file = %+v; want extracted in 3+ parts (3 x 60 ms is over 100 ms)", f)
	}
}

func TestRun_SinglePartStillTimesOut(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/one.ts", "export const one = 1;\n")
	commitAll(t, e.root, "one")
	in := e.input(&sleepBackend{d: 200 * time.Millisecond}, "src/one.ts")
	in.FileTimeout = 100 * time.Millisecond
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f := res.Files[0]
	if f.Status != "failed" || !strings.HasPrefix(f.Error, "timeout:") {
		t.Fatalf("file = %+v", f)
	}
}

// halvingBackend refuses the first request with llm.ErrTruncated (after d) and
// answers every later one after d.
type halvingBackend struct {
	d     time.Duration
	calls atomic.Int64
}

func (*halvingBackend) Name() string  { return "halving" }
func (*halvingBackend) Model() string { return "halving" }
func (h *halvingBackend) Complete(ctx context.Context, _ llm.Request) (llm.Response, error) {
	n := h.calls.Add(1)
	select {
	case <-time.After(h.d):
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
	if n == 1 {
		return llm.Response{}, fmt.Errorf("llm: halving: %w", llm.ErrTruncated)
	}
	return llm.Response{Text: `{"status":"extracted","facts":[]}`}, nil
}

func TestRun_TimeLimitExtendsOnHalving(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/half.ts", strings.Repeat("export const filler = 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx';\n", 90)) // ~6 KB, no window: 1 part
	commitAll(t, e.root, "half")
	// 3 calls x 150 ms = 450 ms+ is over 1 x limit (a sleep never runs short, so
	// that side needs no margin) and 350 ms short of 2 x limit, the room a
	// loaded machine gets for its overshoot.
	hb := &halvingBackend{d: 150 * time.Millisecond}
	in := e.input(hb, "src/half.ts")
	in.FileTimeout = 400 * time.Millisecond
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f := res.Files[0]
	if f.Status != "extracted" || f.Parts != 2 || hb.calls.Load() != 3 {
		t.Fatalf("file = %+v, calls %d; want extracted in 2 parts after 3 calls", f, hb.calls.Load())
	}
}

func TestRun_TimeoutMessageNamesEffectiveLimit(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/long.ts", strings.Repeat("export const filler = 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx';\n", 400))
	commitAll(t, e.root, "long")
	in := e.input(&sleepBackend{window: 12000, d: time.Second}, "src/long.ts")
	in.FileTimeout = 50 * time.Millisecond
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f := res.Files[0]
	want := (50 * time.Millisecond * time.Duration(f.Parts)).String()
	if f.Parts < 2 || f.Status != "failed" || !strings.Contains(f.Error, "within "+want) {
		t.Fatalf("file = %+v; want an error naming %s", f, want)
	}
}

func TestRun_HeaderCutIsRecorded(t *testing.T) {
	e := newRunEnv(t)
	body := "import { Router } from 'router-marker-line-one';\n" +
		strings.Repeat("export const filler = 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx';\n", 400)
	write(t, e.root, "src/long.ts", body)
	commitAll(t, e.root, "long")
	// a roomy window keeps the whole header, a tight one cuts it
	res, err := Run(context.Background(), e.input(&windowBackend{window: 12000}, "src/long.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Files[0]; f.Parts < 2 || f.HeaderCut {
		t.Fatalf("roomy window: %+v", f)
	}
	e2 := newRunEnv(t)
	write(t, e2.root, "src/long.ts", body)
	commitAll(t, e2.root, "long")
	res, err = Run(context.Background(), e2.input(&windowBackend{window: 8000}, "src/long.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Files[0]; f.Parts < 2 || !f.HeaderCut {
		t.Fatalf("tight window: %+v; want HeaderCut", f)
	}
}

func TestRun_EvidenceCarriesModel(t *testing.T) {
	e := newRunEnv(t)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": endpointsAnswer("/a")}}
	write(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\n")
	commitAll(t, e.root, "ctrl")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/ctrl.ts")); err != nil {
		t.Fatal(err)
	}
	var evs []store.EvidenceRow
	nodes, err := e.g.Store().ListNodes(store.NodeFilter{Domain: "d"})
	if err != nil || len(nodes) == 0 {
		t.Fatalf("nodes = %v, err %v", nodes, err)
	}
	for _, n := range nodes {
		rows, err := e.g.Store().ListEvidenceByNode(n.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, rows...)
	}
	edges, err := e.g.Store().ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range edges {
		rows, err := e.g.Store().ListEvidenceByEdge(ed.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, rows...)
	}
	scan := 0
	for _, ev := range evs {
		if ev.ExtractorID != "chronicle-scan" {
			continue
		}
		scan++
		var md map[string]any
		_ = json.Unmarshal([]byte(ev.Metadata), &md)
		if md["model"] != "fake:fake" {
			t.Errorf("chronicle-scan evidence metadata = %s, want model fake:fake", ev.Metadata)
		}
	}
	if scan == 0 {
		t.Fatal("no chronicle-scan evidence found on the endpoint nodes")
	}
}

func TestRun_ContextChangeReplacesFactsAtSameHead(t *testing.T) {
	e := newRunEnv(t)
	b := &answerBackend{answers: map[string]string{"src/ctrl.ts": endpointsAnswer("/a", "/b")}}
	write(t, e.root, "src/ctrl.ts", "route('GET', '/a', a)\nroute('GET', '/b', b)\n")
	commitAll(t, e.root, "ctrl")
	e.newHead(t)
	in := e.input(b, "src/ctrl.ts")
	in.VersionSuffix = ":context-v1"
	if _, err := Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	in.VersionSuffix = ":context-v2"
	in.Backend = errBackend{}
	if _, err := Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if _, active := activeNodeByName(t, e, "endpoint", "/b"); !active {
		t.Fatal("failed reread lost previous facts")
	}
	b.set("src/ctrl.ts", endpointsAnswer("/a"))
	in.Backend = b
	if _, err := Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if _, active := activeNodeByName(t, e, "endpoint", "/b"); active {
		t.Fatal("context change retained obsolete endpoint /b")
	}
	if _, active := activeNodeByName(t, e, "endpoint", "/a"); !active {
		t.Fatal("context change lost endpoint /a")
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 0 {
		t.Fatalf("unchanged context reread files: %+v", res.Files)
	}
	in.VersionSuffix = ":context-v3"
	b.set("src/ctrl.ts", `{"status":"no_runtime_architecture","facts":[]}`)
	if _, err := Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	// An EMPTY successful re-read of the same revision and blob does not
	// overwrite the reading that held facts (it is recorded as a discrepancy).
	if _, active := activeNodeByName(t, e, "endpoint", "/a"); !active {
		t.Fatal("empty fresh answer overwrote the reading that held endpoint /a")
	}
}

// The run sanitizes with the run's own catalog: a project .pack.yaml's
// sanitize rules apply in a real Run (they used to apply only in conformance).
func TestRun_SanitizesWithProjectPackRules(t *testing.T) {
	e := newRunEnv(t)
	write(t, e.root, "src/w.ts", "// marker: Widget\nexport class Gadget {}\n")
	commitAll(t, e.root, "w")
	e.newHead(t)
	answer := `{"status":"extracted","from_type":"service","facts":[` +
		`{"kind":"injects","from":"Gadget","to":"Widget"},{"kind":"injects","from":"Gadget","to":"Sprocket"}]}`
	run := func(cat *prompts.Catalog) *RunResult {
		t.Helper()
		b := &answerBackend{answers: map[string]string{"src/w.ts": answer}}
		in := e.input(b, "src/w.ts")
		in.Catalog = cat
		in.VersionSuffix = fmt.Sprintf(":%p", cat) // a fresh reading each time
		res, err := Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Files) != 1 {
			t.Fatalf("files = %+v", res.Files)
		}
		return res
	}
	if res := run(prompts.BuiltinCatalog()); res.Files[0].Dropped != 0 {
		t.Fatalf("builtin catalog dropped %d facts, want 0", res.Files[0].Dropped)
	}

	dir := t.TempDir()
	spec := "schema_version: 2\nid: marker-types\nmatch:\n  exts: [.ts]\nsanitize:\n  type_decl_patterns:\n    - '(?m)^//[ \\t]*marker:[ \\t]*([A-Za-z]+)'\n"
	if err := os.WriteFile(filepath.Join(dir, "marker-types.pack.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := prompts.BuiltinCatalog()
	if err := cat.AddProjectPacks(dir); err != nil {
		t.Fatal(err)
	}
	if res := run(cat); res.Files[0].Dropped != 1 {
		t.Fatalf("project pack rule must drop the Widget fact in a real run: dropped %d", res.Files[0].Dropped)
	}
}

// A full scan's resolve folds twin nodes of one source file; an incremental run (extract) leaves them to
// the sweep (item 29).
func TestRunFoldsTwinNodesOnlyWhenItIsAFullScan(t *testing.T) {
	for _, full := range []bool{true, false} {
		e := newRunEnv(t)
		rev, err := e.g.Store().CreateRevision("d", "", e.head, "manual", "full", "{}")
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, typ := range []string{"module", "provider"} {
			n := store.NodeRow{NodeKey: "code:" + typ + ":d:src/arr", Layer: "code", NodeType: typ, DomainKey: "d",
				Name: "arr", FilePath: "src/arr.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
			if _, err := e.g.Store().UpsertNode(n); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, n.NodeKey)
		}
		in := e.input(llm.NewFake("testdata/fake"), "src/a.ts")
		in.FullScan = full
		if _, err := Run(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		folded := 0
		for _, k := range keys {
			if n, err := e.g.Store().GetNodeByKey(k); err == nil && n.Status == "deleted" {
				folded++
			}
		}
		if full && folded != 1 || !full && folded != 0 {
			t.Errorf("FullScan=%t: %d twins folded", full, folded)
		}
	}
}
