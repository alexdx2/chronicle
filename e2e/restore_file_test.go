package e2e

import (
	"strings"
	"testing"
)

// A file that is deleted and then restored (the commit reverted) leaves the
// graph the way a fresh full scan of the restored tree has it: the edges that
// other, unchanged files state into the file's node come back with the node.
func TestUpdatePaths_DeleteThenRestoreEqualsFreshScan(t *testing.T) {
	update := func(path string, s *updateStand) {
		if path == "U" {
			s.refreshExtract()
		} else {
			s.fullScan()
		}
	}
	equal := func(t *testing.T, got, want activeSets) {
		t.Helper()
		ng, nl := setDiff(want.nodes, got.nodes)
		eg, el := setDiff(want.edges, got.edges)
		if len(ng)+len(nl)+len(eg)+len(el) > 0 {
			t.Errorf("after the restore vs a fresh scan:\n nodes gained %v\n nodes lost %v\n edges gained %v\n edges lost %v",
				ng, nl, eg, el)
		}
	}

	t.Run("fixture", func(t *testing.T) {
		fresh := newUpdateStand(t)
		fresh.fullScan()
		want := fresh.active()
		for _, path := range []string{"U", "F"} {
			t.Run(path, func(t *testing.T) {
				s := newUpdateStand(t)
				s.fullScan()
				gitIn(t, s.root, "rm", "-q", tomClientFile)
				s.commit("delete the client")
				update(path, s)
				if s.active().nodes[tomClientKey] {
					t.Fatalf("%s is still active after the deletion", tomClientKey)
				}
				gitIn(t, s.root, "revert", "--no-edit", "HEAD")
				update(path, s)
				got := s.active()
				if !got.nodes[tomClientKey] {
					t.Errorf("%s is not active after the restore", tomClientKey)
				}
				equal(t, got, want)
				verifyJournal(t, s.g)
			})
		}
	})

	t.Run("two files", func(t *testing.T) {
		const (
			aFile = "src/a.ts"
			bFile = "src/b.ts"
			aKey  = "code:provider:" + tjDomain + ":src/a"
			bKey  = "code:provider:" + tjDomain + ":src/b"
			inj   = aKey + "->" + bKey + ":INJECTS"
		)
		files := map[string]string{
			"package.json": shopPackage,
			aFile:          "import { B } from './b';\nexport class A {\n  constructor(private b: B) {}\n}\n",
			bFile:          "export class B {\n  run() { return 1; }\n}\n",
		}
		answers := map[string]map[string]any{
			aFile: {"status": "extracted", "from_type": "provider", "facts": []any{map[string]any{"kind": "injects", "to": "B"}}},
			bFile: {"status": "extracted", "from_type": "provider", "facts": []any{}},
		}
		fresh := newRepoStand(t, files, answers)
		fresh.fullScan()
		want := fresh.active()
		if !want.nodes[bKey] || !want.edges[inj] {
			t.Fatalf("fresh scan lacks %s or %s: %v", bKey, inj, strings.Join(keysOf(want.edges), ", "))
		}
		for _, path := range []string{"U", "F"} {
			t.Run(path, func(t *testing.T) {
				s := newRepoStand(t, files, answers)
				s.fullScan()
				gitIn(t, s.root, "rm", "-q", bFile)
				s.commit("delete b")
				update(path, s)
				if s.active().nodes[bKey] {
					t.Fatalf("%s is still active after the deletion", bKey)
				}
				gitIn(t, s.root, "revert", "--no-edit", "HEAD")
				update(path, s)
				got := s.active()
				if !got.nodes[bKey] || !got.edges[inj] {
					t.Errorf("after the restore node %s active=%v, edge %s active=%v", bKey, got.nodes[bKey], inj, got.edges[inj])
				}
				equal(t, got, want)
				verifyJournal(t, s.g)
			})
		}
	})
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
