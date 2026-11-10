package graph

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// blobEnv is a graph on a persistent store plus a directory standing in for the
// working tree: writing a file there is "checking out" that content.
type blobEnv struct {
	g    *Graph
	s    *store.Store
	root string
	seq  int
}

func newBlobEnv(t *testing.T) *blobEnv {
	t.Helper()
	g, s, _ := setupTestGraph(t)
	root := t.TempDir()
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	return &blobEnv{g: g, s: s, root: root}
}

func (e *blobEnv) rev(t *testing.T) int64 {
	t.Helper()
	e.seq++
	r, err := e.s.CreateRevision("testapp", "", "sha"+string(rune('a'+e.seq)), "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// checkout writes the file as the tree being scanned and returns its blob.
func (e *blobEnv) checkout(t *testing.T, rel, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(e.root, rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, rel), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := gitutil.FileBlobSHA(e.root, rel)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *blobEnv) read(t *testing.T, rev int64, file, blob, facts string) {
	t.Helper()
	if _, _, err := e.s.SaveExtractionAt(rev, "testapp", file, blob, "extracted", "provider", facts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
}

func (e *blobEnv) resolve(t *testing.T, rev int64) {
	t.Helper()
	if _, err := e.g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
}

func (e *blobEnv) names(t *testing.T) string {
	t.Helper()
	nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "testapp"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range nodes {
		out = append(out, n.NodeKey)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func (e *blobEnv) edgeCount(t *testing.T) int {
	t.Helper()
	edges, err := e.s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(edges)
}

func callsFacts(svc string) string {
	return `[{"kind":"calls_service","to":"` + svc + `","method":"go"}]`
}

func TestResolve_DoesNotUseExtractionFromAnotherBranch(t *testing.T) {
	e := newBlobEnv(t)
	// main: svc.ts calls billing; read and resolved in revision 1.
	mainBlob := e.checkout(t, "src/svc.ts", "call('billing')\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/svc.ts", mainBlob, callsFacts("ExternalBillingService"))
	e.resolve(t, r1)

	// feature: svc.ts calls ledger instead; revision 2 read it and was
	// interrupted before resolve.
	featBlob := e.checkout(t, "src/svc.ts", "call('ledger')\n")
	r2 := e.rev(t)
	e.read(t, r2, "src/svc.ts", featBlob, callsFacts("ExternalLedgerService"))

	// back on main: revision 3, svc.ts still covered at main's blob.
	e.checkout(t, "src/svc.ts", "call('billing')\n")
	r3 := e.rev(t)
	e.resolve(t, r3)

	got := e.names(t)
	if !strings.Contains(strings.ToLower(got), "billing") {
		t.Fatalf("graph lost billing:\n%s", got)
	}
	if strings.Contains(strings.ToLower(got), "ledger") {
		t.Fatalf("graph took a reading made on another branch:\n%s", got)
	}
	rows, _ := e.s.ListExtractions(r2, "testapp")
	if len(rows) != 1 || rows[0].Status != "extracted" {
		t.Fatalf("the feature branch's row must be left as it is, got %+v", rows)
	}
}

func TestResolve_SkipsExtractionForDifferentBlob(t *testing.T) {
	e := newBlobEnv(t)
	oldBlob := e.checkout(t, "src/svc.ts", "call('ledger')\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/svc.ts", oldBlob, callsFacts("ExternalLedgerService"))

	e.checkout(t, "src/svc.ts", "call('something else')\n")
	r2 := e.rev(t)
	e.resolve(t, r2)

	if got := e.names(t); strings.Contains(strings.ToLower(got), "ledger") {
		t.Fatalf("resolved a reading of other content:\n%s", got)
	}
	rows, _ := e.s.ListExtractions(r1, "testapp")
	if len(rows) != 1 || rows[0].Status != "extracted" {
		t.Fatalf("row must be left as it is, got %+v", rows)
	}
}

func TestResolve_ResumeUsesMatchingBlob(t *testing.T) {
	files := map[string]string{
		"src/a.ts": "a\n", "src/b.ts": "b\n", "src/c.ts": "c\n",
	}
	facts := map[string]string{
		"src/a.ts": callsFacts("ExternalAlphaService"),
		"src/b.ts": callsFacts("ExternalBetaService"),
		"src/c.ts": callsFacts("ExternalGammaService"),
	}

	// Uninterrupted: all three read and resolved in one revision.
	ref := newBlobEnv(t)
	rr := ref.rev(t)
	for f, c := range files {
		ref.read(t, rr, f, ref.checkout(t, f, c), facts[f])
	}
	ref.resolve(t, rr)

	// Interrupted: a and b read in revision 1, never resolved; a commit touches
	// only c; run 2 reads c and resolves.
	e := newBlobEnv(t)
	r1 := e.rev(t)
	for _, f := range []string{"src/a.ts", "src/b.ts"} {
		e.read(t, r1, f, e.checkout(t, f, files[f]), facts[f])
	}
	r2 := e.rev(t)
	e.read(t, r2, "src/c.ts", e.checkout(t, "src/c.ts", files["src/c.ts"]), facts["src/c.ts"])
	e.resolve(t, r2)

	if got, want := e.names(t), ref.names(t); got != want {
		t.Fatalf("resumed scan nodes differ from an uninterrupted one\ngot:\n%s\nwant:\n%s", got, want)
	}
	if got, want := e.edgeCount(t), ref.edgeCount(t); got != want {
		t.Fatalf("edges = %d, want %d", got, want)
	}
	rows, _ := e.s.ListExtractions(r1, "testapp")
	for _, r := range rows {
		if r.Status != "resolved" {
			t.Fatalf("adopted row %s must be closed, got %q", r.FilePath, r.Status)
		}
	}
}

func TestResolve_OlderSameBlobRowIsClosedByTheOwnReading(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/a.ts", "a\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/a.ts", blob, callsFacts("ExternalAlphaService"))
	r2 := e.rev(t)
	e.read(t, r2, "src/a.ts", blob, callsFacts("ExternalAlphaService"))
	e.resolve(t, r2)
	rows, _ := e.s.ListExtractions(r1, "testapp")
	if len(rows) != 1 || rows[0].Status != "resolved" {
		t.Fatalf("the superseded same-blob row must be closed, got %+v", rows)
	}
}

func TestResolve_DoesNotAdoptReadingOfFileNowOutOfScope(t *testing.T) {
	e := newBlobEnv(t)
	if err := os.MkdirAll(filepath.Join(e.root, ".depbot"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "domains:\n  testapp:\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\n"
	if err := os.WriteFile(filepath.Join(e.root, ".depbot", "chronicle.domain.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	inBlob := e.checkout(t, "src/in.ts", "in\n")
	outBlob := e.checkout(t, "lib/out.ts", "out\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/in.ts", inBlob, callsFacts("ExternalAlphaService"))
	e.read(t, r1, "lib/out.ts", outBlob, callsFacts("ExternalOutService"))
	r2 := e.rev(t)
	e.resolve(t, r2)

	got := strings.ToLower(e.names(t))
	if !strings.Contains(got, "alpha") {
		t.Fatalf("in-scope reading was not adopted:\n%s", got)
	}
	if strings.Contains(got, "out") {
		t.Fatalf("a reading of an out-of-scope file was adopted:\n%s", got)
	}
}

func TestSaveFileExtraction_StoresTheBlobOnDisk(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/a.ts", "a\n")
	r1 := e.rev(t)
	for _, save := range []func() error{
		func() error {
			_, err := e.g.SaveFileExtraction(r1, "testapp", "src/a.ts", "extracted", "provider", callsFacts("ExternalAlphaService"), "")
			return err
		},
		func() error {
			_, err := e.g.SaveFileExtractionWithVote(r1, "testapp", "src/a.ts", "extracted", "provider", callsFacts("ExternalBetaService"), "", "llm_vote", "g", 0)
			return err
		},
	} {
		if err := save(); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ := e.s.ListExtractions(r1, "testapp")
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if r.BlobSHA == "" || r.BlobSHA != blob {
			t.Fatalf("blob_sha = %q, want %q", r.BlobSHA, blob)
		}
	}
}
