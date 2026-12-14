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
// stays. A decided re-check and a file whose bytes changed are judged as
// before. A row an earlier reading had already withdrawn stays as it was found
// when the re-check cannot decide: a WS route the verifier keeps asserted
// wherever its text is does not come back (OKeep shared, 14.12.2026: a review
// reported such a revived route as a contract the merge request added).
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
	wsAssertion := `{"context":"endpoint_path","method":"WS","substring":"/user.findMany"}`
	wsGone := node("ws-gone")
	wsGoneRow := row(wsGone, "text_contains", wsAssertion, 0, blob, "stale", "unverified")
	wsLive := node("ws-live")
	wsLiveRow := row(wsLive, "text_contains", wsAssertion, 0, blob, "valid", "unverified")
	wsRejected := node("ws-rejected")
	wsRejRow := row(wsRejected, "text_contains", wsAssertion, 0, older, "valid", "rejected")
	rejected := node("rejected")
	rejRow := row(rejected, "text_contains", `{"substring":"id"}`, 1, older, "valid", "rejected")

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
		{"withdrawn before the sweep, text on several lines", withdrawn, wdRow, "stale", "verified"},
		{"withdrawn before the sweep, kept asserted anywhere", wsGone, wsGoneRow, "stale", "unverified"},
		{"live before the sweep, kept asserted anywhere", wsLive, wsLiveRow, "valid", "unverified"},
		{"rejected before the sweep, bytes changed, kept asserted anywhere", wsRejected, wsRejRow, "stale", "rejected"},
		{"rejected before the sweep, bytes changed, ambiguous", rejected, rejRow, "stale", "rejected"},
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

func TestRefreshSweep_PendingSemanticCoversEarlierStaleRestoredAndEditRevert(t *testing.T) {
	tmp := t.TempDir()
	s, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)

	contentA := []byte("const a = prisma.user.findMany({ select: { id: true } })\n" +
		"const b = prisma.order.findMany({ select: { id: true } })\n")
	contentB := []byte("const a = prisma.user.findMany({ select: { id: true, name: true } })\n" +
		"const b = prisma.order.findMany({ select: { id: true } })\n")
	blobA, _ := gitutil.BlobSHA(tmp, contentA)
	older, _ := gitutil.BlobSHA(tmp, []byte("const a = 1\n"))

	rev0, _ := s.CreateRevision("test", "", "sha0", "manual", "full", "{}")
	addRow := func(name, file, kind, assertion, blobSHA, status, verification string) {
		t.Helper()
		nid, err := s.UpsertNode(store.NodeRow{
			NodeKey: "code:package:test:" + name, Name: name,
			Layer: "code", NodeType: "package", DomainKey: "test",
			Status: "active", Confidence: 0.9, TrustScore: 0.9, Metadata: "{}",
			FirstSeenRevisionID: rev0, LastSeenRevisionID: rev0,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddEvidence(store.EvidenceRow{
			TargetKind: "node", NodeID: nid,
			SourceKind: "file", FilePath: file, LineStart: 1, LineEnd: 1,
			ExtractorID: "chronicle-ast", AssertionKind: kind, Assertion: assertion,
			Confidence: 0.85, EvidenceStatus: status, EvidencePolarity: "positive",
			BlobSHA: blobSHA, VerificationStatus: verification,
		}); err != nil {
			t.Fatal(err)
		}
	}

	unchangedLiveFile := filepath.Join(tmp, "unchanged_live.ts")
	editedStaleFile := filepath.Join(tmp, "edited_stale.ts")
	restoredChangedFile := filepath.Join(tmp, "restored_changed.ts")
	restoredSameFile := filepath.Join(tmp, "restored_same.ts")
	revertedEditFile := filepath.Join(tmp, "reverted_edit.ts")
	rejectedFile := filepath.Join(tmp, "rejected.ts")

	wsAssertion := `{"context":"endpoint_path","method":"WS","substring":"/user.findMany"}`
	addRow("u-live", unchangedLiveFile, "text_contains", wsAssertion, blobA, "valid", "unverified")
	addRow("e-stale", editedStaleFile, "referenced_entity", `{"kind":"referenced_entity","name":"x"}`, older, "stale", "unsupported")
	addRow("m-changed", restoredChangedFile, "referenced_entity", `{"kind":"referenced_entity","name":"y"}`, older, "stale", "missing")
	addRow("m-same", restoredSameFile, "referenced_entity", `{"kind":"referenced_entity","name":"z"}`, blobA, "stale", "missing")
	addRow("rev-ambig", revertedEditFile, "text_contains", `{"substring":"id"}`, blobA, "valid", "verified")
	addRow("r-rej", rejectedFile, "text_contains", wsAssertion, older, "valid", "rejected")

	// Step 1: edit revertedEditFile from contentA -> contentB and refresh without running extract;
	// its ambiguous row becomes stale/ambiguous while retaining BlobSHA=blobA.
	resB, err := g.RefreshFromDiffAt("test", "shaB", []string{revertedEditFile}, nil, func(string) ([]byte, error) {
		return contentB, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resB.PendingSemantic) != 1 || resB.PendingSemantic[0] != revertedEditFile {
		t.Fatalf("after edit to B: PendingSemantic = %v, want [%s]", resB.PendingSemantic, revertedEditFile)
	}

	// Step 2: revert revertedEditFile back to contentA and refresh all files at contentA.
	res, err := g.RefreshFromDiffAt("test", "shaA2", []string{
		unchangedLiveFile, editedStaleFile, restoredChangedFile, restoredSameFile, revertedEditFile, rejectedFile,
	}, nil, func(string) ([]byte, error) {
		return contentA, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{editedStaleFile, restoredChangedFile, restoredSameFile, revertedEditFile}
	if len(res.PendingSemantic) != len(want) {
		t.Fatalf("PendingSemantic = %v, want %v", res.PendingSemantic, want)
	}
	for i := range want {
		if res.PendingSemantic[i] != want[i] {
			t.Fatalf("PendingSemantic = %v, want %v", res.PendingSemantic, want)
		}
	}
}

func TestRefreshSweep_InactiveEdgeExcludedUnlessRestoredMissing(t *testing.T) {
	tmp := t.TempDir()
	s, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)

	content := []byte("const a = prisma.user.findMany({ select: { id: true } })\n")
	blob, _ := gitutil.BlobSHA(tmp, content)
	older, _ := gitutil.BlobSHA(tmp, []byte("const a = 1\n"))
	rev0, _ := s.CreateRevision("test", "", "sha0", "manual", "full", "{}")

	mkNode := func(name string) int64 {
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
	mkInactiveEdge := func(from, to int64, fromName, toName, file, kind, assertion, verification string) {
		t.Helper()
		fromKey := "code:package:test:" + fromName
		toKey := "code:package:test:" + toName
		eid, err := s.UpsertEdge(store.EdgeRow{
			EdgeKey:    fromKey + "->" + toKey + ":EXPOSES_ENDPOINT",
			FromNodeID: from, ToNodeID: to, FromNodeKey: fromKey, ToNodeKey: toKey,
			EdgeType:       "EXPOSES_ENDPOINT",
			DerivationKind: "hard", Active: false, Confidence: 0.5, Freshness: 0.5, TrustScore: 0.25,
			Metadata: "{}", FirstSeenRevisionID: rev0, LastSeenRevisionID: rev0,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateEdgeTrust(eid, 0.5, 0.5, 0.25, "removed"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddEvidence(store.EvidenceRow{
			TargetKind: "edge", EdgeID: eid, SourceKind: "file", FilePath: file,
			LineStart: 0, ExtractorID: "chronicle-scan", AssertionKind: kind, Assertion: assertion,
			Confidence: 0.85, EvidenceStatus: "stale", EvidencePolarity: "positive",
			BlobSHA: older, VerificationStatus: verification,
		}); err != nil {
			t.Fatal(err)
		}
		_ = blob
	}

	a := mkNode("a")
	b := mkNode("b")
	c := mkNode("c")
	inactiveWSFile := filepath.Join(tmp, "inactive_ws.ts")
	restoredMissingEdgeFile := filepath.Join(tmp, "restored_missing_edge.ts")
	wsAssertion := `{"context":"endpoint_path","method":"WS","substring":"/user.findMany"}`
	mkInactiveEdge(a, b, "a", "b", inactiveWSFile, "text_contains", wsAssertion, "unverified")
	mkInactiveEdge(a, c, "a", "c", restoredMissingEdgeFile, "referenced_entity", `{"kind":"referenced_entity","name":"c"}`, "missing")

	res, err := g.RefreshFromDiffAt("test", "sha1", []string{inactiveWSFile, restoredMissingEdgeFile}, nil, func(string) ([]byte, error) {
		return content, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{restoredMissingEdgeFile}
	if len(res.PendingSemantic) != 1 || res.PendingSemantic[0] != want[0] {
		t.Fatalf("PendingSemantic = %v, want %v", res.PendingSemantic, want)
	}
	edges, err := s.ListEdges(store.EdgeFilter{})
	if err != nil || len(edges) != 2 {
		t.Fatalf("edges = %+v, err = %v", edges, err)
	}
	for _, e := range edges {
		if e.Active {
			t.Errorf("inactive edge %s was revived", e.EdgeKey)
		}
	}
}
