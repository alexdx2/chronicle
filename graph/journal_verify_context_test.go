package graph

import (
	"os"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/paths"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// Invalidating a verified row in a context makes a stale copy of it; the copy
// keeps what verification said, so the live db and its replay agree.
func TestJournalVerify_ContextModeInvalidationOfVerifiedRow(t *testing.T) {
	g := setupGraphDefaults(t)
	root := t.TempDir()
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	if err := os.WriteFile(filepath.Join(root, "a.ts"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	revID := makeRevision(t, g)
	const dom = "test-domain"
	a := "code:controller:" + dom + ":a"
	b := "code:controller:" + dom + ":b"
	for _, k := range []string{a, b} {
		if _, err := g.UpsertNode(validate.NodeInput{NodeKey: k, Layer: "code", NodeType: "controller", DomainKey: dom, Name: k}, revID); err != nil {
			t.Fatal(err)
		}
	}
	edgeID, err := g.UpsertEdge(validate.EdgeInput{FromNodeKey: a, ToNodeKey: b, EdgeType: "IMPORTS",
		DerivationKind: "hard", FromLayer: "code", ToLayer: "code"}, revID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Store().AddEvidence(store.EvidenceRow{
		TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "a.ts", LineStart: 2,
		ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.9, Metadata: "{}",
		ValidFromRevisionID: revID, VerificationStatus: "verified", VerificationReason: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	ctxID, err := g.Store().CreateContext(dom, "branch", "ref", 0, revID)
	if err != nil {
		t.Fatal(err)
	}
	rev2, err := g.Store().CreateRevisionWithContext(dom, "", "def", "manual", "incremental", "{}", ctxID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := g.Store().MarkEvidenceStaleByFilesVersioned([]string{"a.ts"}, rev2, ctxID); err != nil {
		t.Fatal(err)
	}
	res, err := g.VerifyJournal()
	if err != nil {
		t.Fatal(err)
	}
	if !res.Diff.Clean() {
		t.Errorf("replay diverges: %s", res.Diff.String())
	}
}
