package graph

import (
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// A sweep re-checks every file of an unchanged commit. A row the re-check
// cannot decide (no verifier for its assertion, its text on several lines)
// was written from these very bytes: it goes back as it was, and its node
// stays. A decided re-check, a file whose bytes changed and a row an earlier
// reading had already withdrawn are judged as before.
func TestRefreshSweep_UndecidedRowsOfUnchangedBytesStay(t *testing.T) {
	tmp := t.TempDir()
	s, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)

	file := filepath.Join(tmp, "orders.ts")
	content := []byte("const a = prisma.user.findMany({ select: { id: true } })\n" +
		"const b = prisma.order.findMany({ select: { id: true } })\n")
	blob, _ := gitutil.BlobSHA(tmp, content)
	older, _ := gitutil.BlobSHA(tmp, []byte("const a = 1\n"))

	rev0, _ := s.CreateRevision("test", "", "sha0", "manual", "full", "{}")
	node := func(name string) int64 {
		t.Helper()
		id, err := s.UpsertNode(store.NodeRow{
			NodeKey: "code:package:test:" + name, Name: name,
			Layer: "code", NodeType: "package", DomainKey: "test",
			Status: "active", Confidence: 0.9, TrustScore: 0.9, Metadata: "{}",
			FirstSeenRevisionID: rev0, LastSeenRevisionID: rev0,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	row := func(nodeID int64, kind, assertion string, line int, blobSHA, status, verification string) int64 {
		t.Helper()
		id, err := s.AddEvidence(store.EvidenceRow{
			TargetKind: "node", NodeID: nodeID,
			SourceKind: "file", FilePath: file, LineStart: line, LineEnd: line,
			ExtractorID: "chronicle-ast", AssertionKind: kind, Assertion: assertion,
			Confidence: 0.85, EvidenceStatus: status, EvidencePolarity: "positive",
			BlobSHA: blobSHA, VerificationStatus: verification,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	referenced := node("referenced")
	refRow := row(referenced, "referenced_entity", `{"kind":"referenced_entity","name":"referenced"}`, 0, blob, "valid", "unsupported")
	repeated := node("repeated")
	repRow := row(repeated, "text_contains", `{"substring":"id"}`, 1, blob, "valid", "verified")
	withdrawn := node("withdrawn")
	wdRow := row(withdrawn, "text_contains", `{"substring":"id"}`, 2, blob, "stale", "verified")
	changed := node("changed")
	chRow := row(changed, "referenced_entity", `{"kind":"referenced_entity","name":"changed"}`, 0, older, "valid", "unsupported")

	commit := func(string) ([]byte, error) { return content, nil }
	if _, err := g.RefreshFromDiffAt("test", "sha1", []string{file}, nil, commit); err != nil {
		t.Fatal(err)
	}

	status := func(nodeID, evID int64) (string, string) {
		t.Helper()
		rows, err := s.ListEvidenceByNode(nodeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.EvidenceID == evID {
				return r.EvidenceStatus, r.VerificationStatus
			}
		}
		t.Fatalf("evidence %d not found", evID)
		return "", ""
	}
	cases := []struct {
		name               string
		node, ev           int64
		wantStatus, wantVS string
	}{
		{"no verifier, unchanged bytes", referenced, refRow, "valid", "unsupported"},
		{"text on several lines, unchanged bytes", repeated, repRow, "valid", "verified"},
		{"withdrawn before the sweep", withdrawn, wdRow, "stale", "ambiguous"},
		{"no verifier, bytes changed since", changed, chRow, "stale", "unsupported"},
	}
	for _, c := range cases {
		st, vs := status(c.node, c.ev)
		if st != c.wantStatus || vs != c.wantVS {
			t.Errorf("%s: evidence %s/%s, want %s/%s", c.name, st, vs, c.wantStatus, c.wantVS)
		}
	}
	for _, c := range []struct {
		name string
		id   int64
		want string
	}{{"referenced", referenced, "active"}, {"repeated", repeated, "active"}} {
		n, err := s.GetNodeByID(c.id)
		if err != nil {
			t.Fatal(err)
		}
		if n.Status != c.want {
			t.Errorf("node %s status %s, want %s", c.name, n.Status, c.want)
		}
	}
}
