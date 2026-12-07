package e2e

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A deleted file's own node is no longer active, with the edges only it stated.
// One of two files that share a stem going away leaves the other the plain key
// (by the fixed rule of TestOneNodePerFile_PlainKeyOwnerIsFixed), with at most
// one node_rekey. Both update paths end with a journal that replays.
func TestUpdatePaths_DeletedFileRetiresItsNode(t *testing.T) {
	t.Run("single file", func(t *testing.T) {
		bothPaths(t, func(s *updateStand) {
			gitIn(s.t, s.root, "rm", "-q", tomClientFile)
			s.commit("delete the client")
		}, func(t *testing.T, s *updateStand, before, after activeSets) {
			if !before.nodes[tomClientKey] {
				t.Fatalf("base scan has no active node %s", tomClientKey)
			}
			if after.nodes[tomClientKey] {
				t.Errorf("the deleted file's node %s is still active", tomClientKey)
			}
			for _, k := range []string{tomCallsSvc, tomCallsStatus} {
				if after.edges[k] {
					t.Errorf("edge %s is still active", k)
				}
			}
			for k := range after.edges {
				if strings.HasPrefix(k, tomClientKey+"->") {
					t.Errorf("an active edge still starts at the deleted node: %s", k)
				}
			}
		})
	})

	const (
		tsFile   = "src/handler.ts"
		jsFile   = "src/handler.js"
		plainKey = "code:provider:" + tjDomain + ":src/handler"
		extKey   = "code:provider:" + tjDomain + ":src/handler-js"
	)
	answer := map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "http_call", "method": "GET", "target": "https://stock.example.com/items"},
	}}
	for _, gone := range []string{tsFile, jsFile} {
		for _, path := range []string{"U", "F"} {
			t.Run("two files, "+gone+" deleted/"+path, func(t *testing.T) {
				s := newRepoStand(t, map[string]string{
					"package.json": shopPackage,
					"src/util.js":  "module.exports = {};\n", // keeps .js in the scan's scope
					tsFile:         "export class Handler {\n  run() { return fetch('https://stock.example.com/items'); }\n}\n",
					jsFile:         "class Handler {\n  run() { return fetch('https://stock.example.com/items'); }\n}\nmodule.exports = Handler;\n",
				}, map[string]map[string]any{tsFile: answer, jsFile: answer})
				s.fullScan()
				before := s.active()
				if !before.nodes[plainKey] || !before.nodes[extKey] {
					t.Fatalf("base scan lacks %s or %s: %v", plainKey, extKey, before.nodes)
				}
				base := rekeyEvents(t, s)
				gitIn(t, s.root, "rm", "-q", gone)
				s.commit("delete " + gone)
				if path == "U" {
					s.refreshExtract()
				} else {
					s.fullScan()
				}
				after := s.active()
				kept := jsFile
				if gone == jsFile {
					kept = tsFile
				}
				nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain, Layer: "code", Status: "active"})
				if err != nil {
					t.Fatal(err)
				}
				var got []store.NodeRow
				for _, n := range nodes {
					if n.FilePath == tsFile || n.FilePath == jsFile {
						got = append(got, n)
					}
				}
				if len(got) != 1 || got[0].FilePath != kept || got[0].NodeKey != plainKey {
					t.Errorf("active nodes of the two files = %v, want only %s of %s", nodeKeys(got), plainKey, kept)
				}
				if after.nodes[extKey] {
					t.Errorf("%s is still active", extKey)
				}
				if n := rekeyEvents(t, s) - base; n > 1 {
					t.Errorf("%d node_rekey events after the deletion, want at most 1", n)
				}
				verifyJournal(t, s.g)
			})
		}
	}
}
