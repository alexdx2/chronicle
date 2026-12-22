package store

import "testing"

// FoldEdgeInto hands over what the duplicate holds, each row with the status it
// has: a live row of either polarity is restated live, a row that waits for
// verification (stale) is restated stale, a closed row stays on the duplicate.
func TestFoldEdgeIntoRestatesLiveNegativeAndStaleRows(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, dupID := seedNodesAndEdge(t, s, revID)
	cID, err := s.UpsertNode(NodeRow{NodeKey: "code:module:dom:c", Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "c", Status: "active", LastSeenRevisionID: revID, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	const twinKey = "code:module:dom:a->code:module:dom:c:IMPORTS"
	twinID, err := s.UpsertEdge(EdgeRow{EdgeKey: twinKey, FromNodeID: aID, ToNodeID: cID, EdgeType: "IMPORTS",
		DerivationKind: "hard", Active: true, LastSeenRevisionID: revID, Metadata: "{}",
		FromNodeKey: "code:module:dom:a", ToNodeKey: "code:module:dom:c"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(edge int64, file string, line int, polarity, status string) {
		t.Helper()
		if _, err := s.AddEvidence(EvidenceRow{TargetKind: "edge", EdgeID: edge, SourceKind: "file", FilePath: file,
			LineStart: line, ExtractorID: "reader", Confidence: 0.9, EvidencePolarity: polarity, EvidenceStatus: status,
			ValidFromRevisionID: revID}); err != nil {
			t.Fatal(err)
		}
	}
	add(twinID, "twin.ts", 1, "positive", "valid")
	add(dupID, "pos.ts", 2, "positive", "valid")
	add(dupID, "neg.ts", 3, "negative", "valid")
	add(dupID, "wait.ts", 4, "positive", "stale")
	add(dupID, "twin.ts", 1, "positive", "stale") // the twin states it already: not restated, never revalidated by it
	add(dupID, "old.ts", 5, "positive", "invalidated")
	dup, err := s.GetEdgeByKey("code:module:dom:a->code:module:dom:b:IMPORTS")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FoldEdgeInto(*dup, twinKey); err != nil {
		t.Fatal(err)
	}

	type row struct{ file, polarity, status string }
	rowsOf := func(edge int64) map[row]bool {
		t.Helper()
		evs, err := s.ListEvidenceByEdge(edge)
		if err != nil {
			t.Fatal(err)
		}
		out := map[row]bool{}
		for _, ev := range evs {
			out[row{ev.FilePath, ev.EvidencePolarity, ev.EvidenceStatus}] = true
		}
		return out
	}
	twin := rowsOf(twinID)
	for _, want := range []row{{"twin.ts", "positive", "valid"}, {"pos.ts", "positive", "valid"},
		{"neg.ts", "negative", "valid"}, {"wait.ts", "positive", "stale"}} {
		if !twin[want] {
			t.Errorf("twin lacks %+v: %v", want, twin)
		}
	}
	if len(twin) != 4 {
		t.Errorf("twin rows = %v, want exactly the four above", twin)
	}
	for r := range rowsOf(dupID) {
		if r.status == "valid" || r.status == "stale" || r.status == "revalidated" {
			t.Errorf("the duplicate still holds %+v", r)
		}
	}
	if active, err := s.EdgeActiveByID(dupID); err != nil || active {
		t.Errorf("duplicate active = %v, %v", active, err)
	}
	if active, err := s.EdgeActiveByID(twinID); err != nil || !active {
		t.Errorf("twin active = %v, %v", active, err)
	}
}

func foldTwinFixture(t *testing.T) (s *Store, revID, twinID, dupID int64, twinKey string, dup *EdgeRow) {
	t.Helper()
	s = openJournalTestStore(t)
	revID, _ = s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, dupID := seedNodesAndEdge(t, s, revID)
	cID, err := s.UpsertNode(NodeRow{NodeKey: "code:module:dom:c", Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "c", Status: "active", LastSeenRevisionID: revID, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	twinKey = "code:module:dom:a->code:module:dom:c:IMPORTS"
	twinID, err = s.UpsertEdge(EdgeRow{EdgeKey: twinKey, FromNodeID: aID, ToNodeID: cID, EdgeType: "IMPORTS",
		DerivationKind: "hard", Active: true, LastSeenRevisionID: revID, Metadata: "{}",
		FromNodeKey: "code:module:dom:a", ToNodeKey: "code:module:dom:c"})
	if err != nil {
		t.Fatal(err)
	}
	dup, err = s.GetEdgeByKey("code:module:dom:a->code:module:dom:b:IMPORTS")
	if err != nil {
		t.Fatal(err)
	}
	return
}

func foldAdd(t *testing.T, s *Store, revID, edge int64, file string, line int, status string) {
	t.Helper()
	if _, err := s.AddEvidence(EvidenceRow{TargetKind: "edge", EdgeID: edge, SourceKind: "file", FilePath: file,
		LineStart: line, ExtractorID: "reader", Confidence: 0.9, EvidencePolarity: "positive", EvidenceStatus: status,
		ValidFromRevisionID: revID}); err != nil {
		t.Fatal(err)
	}
}

func foldStatusesOf(t *testing.T, s *Store, edge int64, file string) []string {
	t.Helper()
	evs, err := s.ListEvidenceByEdge(edge)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.FilePath == file {
			out = append(out, ev.EvidenceStatus)
		}
	}
	return out
}

// The twin's matching row is closed (superseded): the duplicate's stale claim is not lost, the row goes
// back to stale, with a journaled status change (item 27).
func TestFoldEdgeIntoReopensAClosedTwinRowAsStale(t *testing.T) {
	s, revID, twinID, dupID, twinKey, dup := foldTwinFixture(t)
	foldAdd(t, s, revID, twinID, "shared.ts", 7, "valid")
	evs, _ := s.ListEvidenceByEdge(twinID)
	if _, err := s.SupersedeEvidenceIDs("shared.ts", []int64{evs[0].EvidenceID}, revID, "test"); err != nil {
		t.Fatal(err)
	}
	foldAdd(t, s, revID, dupID, "shared.ts", 7, "stale")
	if err := s.FoldEdgeInto(*dup, twinKey); err != nil {
		t.Fatal(err)
	}
	if got := foldStatusesOf(t, s, twinID, "shared.ts"); len(got) != 1 || got[0] != "stale" {
		t.Errorf("twin rows of shared.ts = %v, want one stale row", got)
	}
}

// The twin's matching row is live and stale: it already states the claim, and the fold must not turn it
// back to valid (it covers the skip itself).
func TestFoldEdgeIntoLeavesAStaleTwinRowStale(t *testing.T) {
	s, revID, twinID, dupID, twinKey, dup := foldTwinFixture(t)
	foldAdd(t, s, revID, twinID, "shared.ts", 7, "stale")
	foldAdd(t, s, revID, dupID, "shared.ts", 7, "stale")
	if err := s.FoldEdgeInto(*dup, twinKey); err != nil {
		t.Fatal(err)
	}
	if got := foldStatusesOf(t, s, twinID, "shared.ts"); len(got) != 1 || got[0] != "stale" {
		t.Errorf("twin rows of shared.ts = %v, want one stale row", got)
	}
}
