package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// The sweep judges the commit it was given: a later commit that deletes a file does not make the pinned
// commit's file a deleted one, and does not drop it from the files to sweep.
func TestSweepFiles_FollowThePinnedCommitNotTheLiveHead(t *testing.T) {
	root, pinned, env, s := scanRepo(t)
	writeT(t, root, "src/b.ts", "export const b = 2;\n")
	pinned = commitAllT(t, root, "adds b")
	gitT(t, root, "rm", "-q", "src/a.ts")
	commitAllT(t, root, "deletes a") // the live HEAD no longer carries src/a.ts

	touched, _, err := env.sweepFiles(s, "d", pinned)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(touched, ","); got != "src/a.ts,src/b.ts" {
		t.Errorf("sweep files = %q, want src/a.ts,src/b.ts (the pinned tree)", got)
	}
	atCommit, gone, err := splitByPresenceAtCommit(root, pinned, []string{"src/a.ts", "src/zzz.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if len(atCommit) != 1 || atCommit[0] != "src/a.ts" || len(gone) != 1 || gone[0] != "src/zzz.ts" {
		t.Errorf("presence = %v / gone %v, want src/a.ts present and src/zzz.ts gone", atCommit, gone)
	}
	supported, err := env.supportedFilesAtCommit("d", pinned)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(supported, ","); got != "src/a.ts,src/b.ts" {
		t.Errorf("supported files = %q, want the pinned tree's", got)
	}
}

func TestPinnedReader_ReadsTheCommitsBlobs(t *testing.T) {
	root, pinned, _, _ := scanRepo(t)
	writeT(t, root, "src/empty.ts", "")
	writeT(t, root, "src/proof.txt", "plain\n")
	writeT(t, root, "src/with space.ts", "export const s = 1;\n")
	writeT(t, root, "src/a.ts", "export const a = 'changed';\n")
	later := commitAllT(t, root, "later")
	r := newPinnedReader(root, pinned)
	if b, err := r.Read("src/a.ts"); err != nil || string(b) != "export const a = 1;\n" {
		t.Errorf("a.ts = %q, %v, want the pinned commit's bytes", b, err)
	}
	if _, err := r.Read("src/empty.ts"); err == nil {
		t.Errorf("a file the pinned commit lacks was read")
	}
	r2 := newPinnedReader(root, later)
	if b, err := r2.Read("src/empty.ts"); err != nil || b == nil || len(b) != 0 {
		t.Errorf("empty file = %v, %v, want empty and not nil", b, err)
	}
	if _, err := r2.Read("src/proof.txt\r"); err == nil {
		t.Errorf("a path with a carriage return read its sibling")
	}
	if b, err := r2.Read("src/with space.ts"); err != nil || string(b) != "export const s = 1;\n" {
		t.Errorf("path with a space = %q, %v", b, err)
	}
	if _, err := r2.Read("src/nope space.ts"); err == nil {
		t.Errorf("a missing path with a space was read")
	}
	// a trace on stdout is no part of the content, and a large blob does not block
	writeT(t, root, "src/big.ts", strings.Repeat("export const x = 1;\n", 100000))
	big := commitAllT(t, root, "big")
	t.Setenv("GIT_TRACE_PACK_ACCESS", "/dev/stdout")
	t.Setenv("GIT_TRACE", "/dev/stdout")
	if b, err := newPinnedReader(root, big).Read("src/big.ts"); err != nil || len(b) != 20*100000 {
		t.Errorf("big blob under a trace: %d bytes, %v", len(b), err)
	}
}

// A tracked bundle outside the skipped directories is no candidate of the full scan's code index; it must
// not make the aliased builder ambiguous for a refresh either.
func TestStructuralPhase_ImportIndexSkipsBundlesAndOversizeFiles(t *testing.T) {
	big := "export const builder = 1;" + strings.Repeat("x", 13000) + "\n" // one 13 KB line
	huge := strings.Repeat("export const y = 1;\n", 20000)                 // over the size limit
	root, head, env, s := scanRepo(t)
	writeT(t, root, "fixtures/graphql/builder.ts", big)
	writeT(t, root, "fixtures/graphql/huge/graphql/builder.ts", huge)
	writeT(t, root, "src/graphql/builder.ts", gsBuilder)
	head = commitAllT(t, root, "twins")
	var listed []string
	env.StructuralFn = func(_ *graph.Graph, in graph.StructuralInput) (*graph.StructuralResult, error) {
		var err error
		listed, err = in.ListFiles()
		return nil, err
	}
	if _, err := env.StructuralPhase(newGraphT(t, s), "d", head, -1, true); err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, p := range listed {
		has[p] = true
	}
	if !has["src/graphql/builder.ts"] {
		t.Errorf("the real builder is not indexed: %v", listed)
	}
	for _, p := range []string{"fixtures/graphql/builder.ts", "fixtures/graphql/huge/graphql/builder.ts"} {
		if has[p] {
			t.Errorf("%s is indexed although a scan does not read it", p)
		}
	}
}

func TestStructuralSweepScopeSkipsEditorHistory(t *testing.T) {
	root, _, env, _ := scanRepo(t)
	const history = "src/.history/repairs.ts"
	const current = "src/repairs.ts"
	writeT(t, root, history, "export const repairs = 1")
	writeT(t, root, current, "export const repairs = 2")
	head := commitAllT(t, root, "editor history")
	files, err := env.supportedFilesAtCommit("d", head)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range files {
		if p == history {
			t.Fatalf("sweep included %s", p)
		}
		found = found || p == current
	}
	if !found {
		t.Fatalf("sweep missed %s: %v", current, files)
	}
}
