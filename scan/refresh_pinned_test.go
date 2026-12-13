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

func TestPinnedReader_ReadsTheCommitThroughOneProcess(t *testing.T) {
	root, pinned, _, _ := scanRepo(t)
	writeT(t, root, "src/empty.ts", "")
	writeT(t, root, "src/a.ts", "export const a = 'changed';\n")
	commitAllT(t, root, "later")
	r := newPinnedReader(root, pinned)
	defer r.Close()
	if b, err := r.Read("src/a.ts"); err != nil || string(b) != "export const a = 1;\n" {
		t.Errorf("a.ts = %q, %v, want the pinned commit's bytes", b, err)
	}
	if _, err := r.Read("src/empty.ts"); err == nil {
		t.Errorf("a file the pinned commit lacks was read")
	}
	if b, err := r.Read("src/a.ts"); err != nil || len(b) == 0 {
		t.Errorf("a read after a miss = %q, %v", b, err)
	}
	r2 := newPinnedReader(root, "HEAD")
	defer r2.Close()
	if b, err := r2.Read("src/empty.ts"); err != nil || b == nil || len(b) != 0 {
		t.Errorf("empty file = %v, %v, want empty and not nil", b, err)
	}
}

// A tracked bundle outside the skipped directories is no candidate of the full scan's code index; it must
// not make the aliased builder ambiguous for a refresh either.
func TestStructuralPhase_ImportIndexSkipsBundlesAndOversizeFiles(t *testing.T) {
	big := "export const builder = 1;" + strings.Repeat("x", 13000) + "\n" // one 13 KB line
	huge := strings.Repeat("export const y = 1;\n", 20000)                   // over the size limit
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
