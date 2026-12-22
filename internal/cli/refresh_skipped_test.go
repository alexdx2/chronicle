package cli

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// seedHistoryAndControllerGraph commits an editor-history copy and a real
// controller, and stores a scan of both at HEAD. It returns the two edges.
func seedHistoryAndControllerGraph(t *testing.T) (dir string, edges []store.EdgeRow, history, normal string) {
	t.Helper()
	dir, _ = structuralRepo(t)
	history, normal = "svc/.history/a.controller_2025.ts", "svc/b.controller.ts"
	const old = "@Controller('clinics') class OldClinics { @Get('old') find() {} }"
	const current = "@Controller('clinics') class Clinics { @Get('current') find() {} }"
	writeCommit(t, dir, history, old, "history copy")
	head := writeCommit(t, dir, normal, current, "current controller")
	s := openRepoStore(t, dir)
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New(s, reg)
	rev, err := s.CreateRevision("d", "", head, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	for file, route := range map[string]string{history: "old", normal: "current"} {
		facts := `[{"kind":"endpoint","method":"GET","target":"` + route + `","from_type":"controller"}]`
		if _, err := g.SaveFileExtraction(rev, "d", file, "extracted", "controller", facts, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	edges, err = s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if err != nil || len(edges) != 2 {
		t.Fatalf("seed edges: %v, %v", edges, err)
	}
	s.Close()
	return dir, edges, history, normal
}

func assertOnlyNormalSurvives(t *testing.T, dir string, edges []store.EdgeRow, normal string) {
	t.Helper()
	s := openRepoStore(t, dir)
	defer s.Close()
	for _, seeded := range edges {
		node, err := s.GetNodeByKey(seeded.FromNodeKey)
		if err != nil {
			t.Fatal(err)
		}
		edge, err := s.GetEdgeByKey(seeded.EdgeKey)
		if err != nil {
			t.Fatal(err)
		}
		wantActive := node.FilePath == normal
		if edge.Active != wantActive || (node.Status == "active") != wantActive {
			t.Errorf("%s: edge active = %t, node status = %s, want active = %t", node.FilePath, edge.Active, node.Status, wantActive)
		}
	}
}

// The merge-request CI path is a plain refresh (no --sweep): what a skipped
// directory's files vouched for goes there too.
func TestPlainRefreshRetiresEditorHistory(t *testing.T) {
	dir, edges, _, normal := seedHistoryAndControllerGraph(t)
	runRefreshIn(t, dir, "--structural-batch=-1")
	assertOnlyNormalSurvives(t, dir, edges, normal)
}

// A diff that edits a file of a skipped directory does not re-verify it: the
// file is gone for the graph.
func TestPlainRefreshDoesNotReverifyAnEditedHistoryFile(t *testing.T) {
	dir, edges, history, normal := seedHistoryAndControllerGraph(t)
	writeCommit(t, dir, history, "@Controller('clinics') class OldClinics { @Get('old') find() { return 1; } }", "edit the history copy")
	runRefreshIn(t, dir, "--structural-batch=-1")
	assertOnlyNormalSurvives(t, dir, edges, normal)
}
