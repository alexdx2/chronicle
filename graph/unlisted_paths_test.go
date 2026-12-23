package graph

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// A component whose file was deleted can be left with one live row: the one that says "an import named it", at
// the extension-less spelling of the import. That path is gone. A path no commit carries that live code still
// imports, a path one or several files of the commit match, and a node with a reading of its own are not.
func TestUnlistedCodeReaderPaths_NamingRowAlone(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	g := New(s, reg)

	node := func(path, layer, typ string) int64 {
		t.Helper()
		id, err := s.UpsertNode(store.NodeRow{NodeKey: layer + ":" + typ + ":d:" + path, Layer: layer, NodeType: typ,
			DomainKey: "d", Name: path, FilePath: path, Status: "active", Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	row := func(e store.EvidenceRow) {
		t.Helper()
		e.SourceKind, e.ExtractorVersion, e.Confidence, e.EvidencePolarity = "file", "1", 0.9, "positive"
		if _, err := s.AddEvidence(e); err != nil {
			t.Fatal(err)
		}
	}
	named := func(id int64, path string) {
		row(store.EvidenceRow{TargetKind: "node", NodeID: id, FilePath: path, ExtractorID: ensureNodeExtractor})
	}
	edge := func(from, to int64, file string) {
		t.Helper()
		id, err := s.UpsertEdge(store.EdgeRow{EdgeKey: filepath.Base(file) + ":" + string(rune('a'+to)), FromNodeID: from, ToNodeID: to,
			EdgeType: "INJECTS", DerivationKind: "hard", Active: true, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		if file != "" {
			row(store.EvidenceRow{TargetKind: "edge", EdgeID: id, FilePath: file, ExtractorID: "chronicle-scan"})
		}
	}

	live := node("src/live.ts", "code", "provider")
	deleted := node("src/deleted.ts", "code", "provider")
	row(store.EvidenceRow{TargetKind: "node", NodeID: live, FilePath: "src/live.ts", ExtractorID: "chronicle-scan"})
	row(store.EvidenceRow{TargetKind: "node", NodeID: deleted, FilePath: "src/deleted.ts", ExtractorID: "chronicle-scan"})

	for path, wire := range map[string]func(id int64){
		"src/ghost":         func(int64) {},
		"src/ghost-by-gone": func(id int64) { edge(deleted, id, "src/deleted.ts") }, // only a deleted file imports it
		"src/ghost-no-rows": func(id int64) { edge(live, id, "") },                  // an edge no row backs
		"generated/client":  func(id int64) { edge(live, id, "src/live.ts") },
		"src/present":       func(int64) {},
		"src/twofold":       func(int64) {},
	} {
		id := node(path, "code", "provider")
		named(id, path)
		wire(id)
	}
	ep := node("src/route", "contract", "endpoint")
	named(ep, "src/route")

	commit := map[string]bool{"src/live.ts": true, "src/present.ts": true, "src/twofold.ts": true, "src/twofold.tsx": true}
	got, err := g.UnlistedCodeReaderPaths("d", func(p string) (string, bool) { return "b", commit[p] })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"src/deleted.ts", "src/ghost", "src/ghost-by-gone", "src/ghost-no-rows"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gone paths = %v, want %v", got, want)
	}
}
