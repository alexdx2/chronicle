package graph

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// A file in a skipped directory (editor history) is outside the scan: a diff that touches it must not ask
// an agent to read it again (PendingSemantic), while a source file with the same kind of evidence is asked for.
func TestRefreshFromDiff_PendingSemanticLeavesOutSkippedDirectories(t *testing.T) {
	tmp := t.TempDir()
	s, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)

	history := "src/.history/orders_2025.ts"
	source := "src/orders.ts"
	for _, f := range []string{history, source} {
		full := filepath.Join(tmp, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("export const changed = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rev0, _ := s.CreateRevision("test", "", "sha0", "manual", "full", "{}")
	for _, f := range []string{history, source} {
		id, err := s.UpsertNode(store.NodeRow{
			NodeKey: "code:package:test:" + filepath.Base(f), Name: filepath.Base(f),
			Layer: "code", NodeType: "package", DomainKey: "test",
			Status: "active", Confidence: 0.9, TrustScore: 0.9, Metadata: "{}",
			FirstSeenRevisionID: rev0, LastSeenRevisionID: rev0,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddEvidence(store.EvidenceRow{
			TargetKind: "node", NodeID: id, SourceKind: "file", FilePath: f, LineStart: 1, LineEnd: 1,
			ExtractorID: "chronicle-scan", AssertionKind: "referenced_entity",
			Assertion:  `{"kind":"referenced_entity","name":"x"}`,
			Confidence: 0.85, EvidenceStatus: "valid", EvidencePolarity: "positive",
			BlobSHA: "oldblob", VerificationStatus: "unsupported",
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := g.RefreshFromDiffAt("test", "sha1", []string{history, source}, nil, func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join(tmp, filepath.FromSlash(p)))
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.PendingSemantic, source) {
		t.Fatalf("the source file must be pending (the control): %v", res.PendingSemantic)
	}
	if slices.Contains(res.PendingSemantic, history) {
		t.Fatalf("an editor-history file must not be pending: %v", res.PendingSemantic)
	}
}
