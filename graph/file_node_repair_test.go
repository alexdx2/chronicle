package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func TestFileNodeRepairPathResolution(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{
		"src/Bright.tile.ts": "", "src/iris/index.tsx": "",
		"src/fan.ts": "", "src/fan.tsx": "",
		"src/hub.ts": "", "src/hub/index.ts": "",
		"src/empty/readme.md": "", "src/exact": "", "src/exact.ts": "",
	})
	for _, tc := range []struct {
		path, want string
		ambiguous  int
	}{
		{"src/Bright.tile", "src/Bright.tile.ts", 0},
		{"src/Bright.tile.ts", "src/Bright.tile.ts", 0},
		{"src/iris", "src/iris/index.tsx", 0},
		{"src/fan", "", 2},
		{"src/hub", "", 2},
		{"src/empty", "", 0},
		{"src/missing", "", 0},
		{"src/exact", "src/exact", 0},
		{"../src/Bright.tile", "", 0},
	} {
		t.Run(tc.path, func(t *testing.T) {
			m := st.g.matchSourcePath(tc.path)
			if m.file != tc.want || len(m.candidates) != tc.ambiguous {
				t.Fatalf("match = %+v, want %q with %d ambiguous candidates", m, tc.want, tc.ambiguous)
			}
		})
	}
}

func TestFileNodeRepairKeeper(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/ribbon.ts": ""})
	defer st.g.fileTypesBegin(true, false)()
	const file = "src/ribbon.ts"
	group := []fileNodeCandidate{
		{node: store.NodeRow{NodeKey: "code:controller:testapp:src/ribbon", NodeType: "controller", FilePath: file, Status: "active"}},
		{node: store.NodeRow{NodeKey: "code:provider:testapp:src/ribbon", NodeType: "provider", FilePath: "src/ribbon", Status: "active"}},
	}
	check := func(want int) {
		t.Helper()
		if got := st.g.chooseFileNode(fnDomain, file, group); got != want {
			t.Fatalf("keeper = %s, want %s", group[got].node.NodeKey, group[want].node.NodeKey)
		}
	}
	check(0) // exact path
	group[1].evidence = []store.EvidenceRow{{ExtractorID: "chronicle-structural", EvidenceStatus: "valid", FilePath: file}}
	check(1) // any live row
	group[0].evidence = []store.EvidenceRow{{ExtractorID: "chronicle-structural", EvidenceStatus: "valid", FilePath: file}}
	group[1].evidence[0].ExtractorID = "chronicle-scan"
	check(1) // live model evidence
	group[1].evidence[0].EvidenceStatus = "superseded"
	check(0)
	group[1].evidence[0].EvidenceStatus = "valid"
	st.g.noteOwnReading(file, "controller")
	check(0) // the current reading's type wins over earlier evidence
}

// An import binds to what the scan index knows (the files this resolve read),
// never to whatever file the checkout happens to hold: the documented intent is
// an empty file path until the graph has read the target. The checkout is the
// repair's business, for the paths a node already stores.
func TestFileNodeImportMapBindsOnlyToTheScanIndex(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{
		"src/knot.tsx": "", "src/mesh.ts": "", "src/bundle/index.ts": "",
	})
	defer st.g.fileTypesBegin(true, false)()
	st.g.scanFileIndex = st.g.buildScanFileIndex([]store.ExtractionRow{{FilePath: "src/knot.tsx", FromType: "provider"}})
	defer func() { st.g.scanFileIndex = scanFileIndex{} }()
	cases := []struct{ name, spec, want string }{
		{"indexed with its extension", "src/knot.tsx", "src/knot.tsx"},
		{"on disk, not read by this resolve", "src/bundle", ""},
		{"on disk with an extension, not read", "src/mesh.ts", ""},
		{"nowhere", "src/unread", ""},
	}
	rev := st.revision()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, id := st.g.resolveViaImportMapThenClassName(fnDomain, rev, "Knot", map[string]string{"Knot": tc.spec})
			if id == 0 {
				t.Fatalf("import %q bound to nothing", tc.spec)
			}
			n, err := st.s.GetNodeByID(id)
			if err != nil || n.FilePath != tc.want {
				t.Fatalf("import %q bound to %+v, want file %q, err %v", tc.spec, n, tc.want, err)
			}
		})
	}
	if got := st.g.knownFile(fnDomain, "src/bundle"); got != "" {
		t.Fatalf("knownFile asked the checkout: %q", got)
	}
}

func TestFileNodeRepairFullResolve(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{
		"src/ribbon.ts":    "export class Ribbon {}\n",
		"src/spool.ts":     "export class Spool {}\n",
		"src/fan.ts":       "export class Fan {}\n",
		"src/fan.tsx":      "export const Fan = () => null\n",
		"src/case/Leaf.ts": "", "src/case/leaf.ts": "",
	})
	rev := st.revision()
	node := func(typ, stem, file, status string) store.NodeRow {
		t.Helper()
		n := store.NodeRow{NodeKey: "code:" + typ + ":" + fnDomain + ":" + stem, Layer: "code",
			NodeType: typ, DomainKey: fnDomain, Name: stem, FilePath: file, Status: status,
			LastSeenRevisionID: rev, Metadata: "{}"}
		id, err := st.s.UpsertNode(n)
		if err != nil {
			t.Fatal(err)
		}
		n.NodeID = id
		return n
	}
	keeper := node("controller", "src/ribbon", "src/ribbon", "active")
	twin := node("provider", "src/ribbon", "src/ribbon.ts", "active")
	stale := node("module", "src/ribbon", "src/ribbon.ts", "stale")
	peer := node("provider", "src/spool", "src/spool.ts", "active")
	guards := []store.NodeRow{
		node("provider", "src/fan", "src/fan.ts", "active"),
		node("module", "src/fan", "src/fan.tsx", "active"),
		node("controller", "src/fan", "src/fan", "active"),
		node("provider", "missing", "src/missing", "active"),
		node("provider", "portable", "", "active"),
		node("package", "src/ribbon", "src/ribbon.ts", "active"),
		node("provider", "src/case/leaf", "src/case/Leaf.ts", "active"),
		node("module", "src/case/leaf", "src/case/leaf.ts", "active"),
	}

	edge := func(from, to store.NodeRow, typ string, line int) string {
		t.Helper()
		key := from.NodeKey + "->" + to.NodeKey + ":" + typ
		id, err := st.s.UpsertEdge(store.EdgeRow{EdgeKey: key, FromNodeID: from.NodeID, ToNodeID: to.NodeID,
			FromNodeKey: from.NodeKey, ToNodeKey: to.NodeKey, EdgeType: typ, DerivationKind: "hard", Active: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: id, SourceKind: "file",
			FilePath: "src/ribbon.ts", ExtractorID: "test-scan", LineStart: line, Confidence: 0.9})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	duplicateKey := edge(keeper, peer, "INJECTS", 1)
	oldDuplicate := edge(twin, peer, "INJECTS", 2)
	edge(peer, twin, "DEPENDS_ON", 3)
	edge(stale, peer, "USES_MODEL", 4)
	for _, ev := range []store.EvidenceRow{
		{NodeID: twin.NodeID, FilePath: "src/ribbon.ts", EvidenceStatus: "valid", ExtractorID: "chronicle-scan"},
		{NodeID: twin.NodeID, FilePath: "src/spool.ts", EvidenceStatus: "valid", ExtractorID: "chronicle-scan"},
		{NodeID: twin.NodeID, FilePath: "src/ribbon.ts", EvidenceStatus: "stale", ExtractorID: "older-reader"},
		{NodeID: stale.NodeID, FilePath: "src/ribbon.ts", EvidenceStatus: "superseded", ExtractorID: "chronicle:resolve:ensure_node"},
	} {
		ev.TargetKind, ev.SourceKind, ev.Confidence = "node", "file", 0.9
		if _, err := st.s.AddEvidence(ev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.g.SaveFileExtraction(rev, fnDomain, "src/ribbon.ts", "extracted", "controller", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
		t.Fatal(err)
	}

	for _, want := range guards {
		got, err := st.s.GetNodeByKey(want.NodeKey)
		if err != nil || got.FilePath != want.FilePath || got.Status != want.Status {
			t.Fatalf("guard node %s changed: %+v, %v", want.NodeKey, got, err)
		}
	}
	for _, old := range []store.NodeRow{twin, stale} {
		if got, err := st.s.GetNodeByKey(old.NodeKey); err != nil || got.Status != "deleted" {
			t.Fatalf("folded node %s: %+v, %v", old.NodeKey, got, err)
		}
	}
	if got, err := st.s.GetNodeByKey(keeper.NodeKey); err != nil || got.Status != "active" || got.FilePath != "src/ribbon.ts" || got.NodeID != keeper.NodeID {
		t.Fatalf("keeper: %+v, %v", got, err)
	}
	evs, err := st.s.ListEvidenceByNode(keeper.NodeID)
	if err != nil || len(evs) != 1 || evs[0].ExtractorID != "chronicle-scan" || evs[0].FilePath != "src/ribbon.ts" || !fileNodeLiveEvidence(evs[0]) {
		t.Fatalf("keeper node evidence: %+v, %v", evs, err)
	}
	if e, err := st.s.GetEdgeByKey(oldDuplicate); err != nil || e.Active {
		t.Fatalf("folded edge should remain as inactive history: %+v, %v", e, err)
	}
	active := true
	edges, err := st.s.ListEdges(store.EdgeFilter{Active: &active})
	if err != nil || len(edges) != 3 {
		t.Fatalf("active edges: %+v, %v", edges, err)
	}
	wantEdges := map[string]int{
		duplicateKey: 2,
		peer.NodeKey + "->" + keeper.NodeKey + ":DEPENDS_ON": 1,
		keeper.NodeKey + "->" + peer.NodeKey + ":USES_MODEL": 1,
	}
	for _, e := range edges {
		want, expected := wantEdges[e.EdgeKey]
		if !expected {
			t.Fatalf("unexpected active edge %s", e.EdgeKey)
		}
		rowEvidence, err := st.s.ListEvidenceByEdge(e.EdgeID)
		if err != nil || len(rowEvidence) != want {
			t.Fatalf("edge %s: evidence %+v, %v", e.EdgeKey, rowEvidence, err)
		}
		delete(wantEdges, e.EdgeKey)
	}
	if len(wantEdges) != 0 {
		t.Fatalf("expected active edges that were not seen: %v", wantEdges)
	}
	for code, want := range map[string]int{CodeFileNodeFold: 2, CodeFilePathResolved: 1, CodeFilePathAmbiguous: 1, CodeFilePathMissing: 1} {
		if got := len(ledgerRowsOf(st.g, code)); got != want {
			t.Errorf("%s rows = %d, want %d", code, got, want)
		}
	}

	// Simulate replaying a fact that still carries a folded key in a later
	// resolve. It must name the same owner ID even without a file hint.
	defer st.g.fileTypesBegin(true, false)()
	if err := st.g.loadFoldedFileKeys(); err != nil {
		t.Fatal(err)
	}
	st.g.ensuredNodeIDs = map[int64]bool{}
	if got := st.g.ensureNodeID(fnDomain, rev, stale.NodeKey, stale.Name, ""); got != keeper.NodeID {
		t.Fatalf("historical key resolved to %d, want %d", got, keeper.NodeID)
	}
	if err := st.g.reconcileFactNodes(fnDomain, rev); err != nil {
		t.Fatal(err)
	}
	if got, err := st.s.GetNodeByKey(stale.NodeKey); err != nil || got.Status != "deleted" {
		t.Fatalf("historical reference revived tombstone: %+v, %v", got, err)
	}
	result, err := st.g.VerifyJournal()
	if err != nil || !result.Diff.Clean() {
		t.Fatalf("journal replay: %+v, %v", result, err)
	}
}

// An unresolvable stored path is logged once per node and stored path, across runs: a second sweep on
// a fresh Graph finds the same node as unresolvable and says nothing, a changed stored path says it
// again (item 28).
func TestFilePathMissingIsLoggedOncePerNodeAndStoredPathAcrossRuns(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/real.ts": ""})
	rev := st.revision()
	node := store.NodeRow{NodeKey: "code:provider:" + fnDomain + ":src/lost", Layer: "code", NodeType: "provider", DomainKey: fnDomain,
		Name: "Lost", FilePath: "src/lost", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
	if _, err := st.s.UpsertNode(node); err != nil {
		t.Fatal(err)
	}
	sweep := func() int {
		t.Helper()
		g := New(st.s, st.g.reg)  // a new run: nothing of the last one is in memory
		g.Ledger().SetPersisted() // a run whose ledger goes to a file: it consumes the once-only marker
		if err := g.RepairFileIdentities(fnDomain, rev, nil); err != nil {
			t.Fatal(err)
		}
		return len(ledgerRowsOf(g, CodeFilePathMissing))
	}
	if n := sweep(); n != 1 {
		t.Fatalf("first sweep: %d rows, want 1", n)
	}
	if n := sweep(); n != 0 {
		t.Errorf("second sweep logged the same node and path again: %d rows", n)
	}
	if n := sweep(); n != 0 {
		t.Errorf("third sweep: %d rows", n)
	}
	node.FilePath = "src/lost-elsewhere"
	if _, err := st.s.UpsertNode(node); err != nil {
		t.Fatal(err)
	}
	if n := sweep(); n != 1 {
		t.Errorf("a changed stored path logs again: %d rows, want 1", n)
	}
}

// Item 54: a run that does not write its ledger to a file (a sweep, an MCP resolve) states the row in its
// in-memory ledger and leaves the marker, so the first run that keeps its ledger still states it.
func TestFilePathMissingMarkerWaitsForARunThatKeepsItsLedger(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/real.ts": ""})
	rev := st.revision()
	node := store.NodeRow{NodeKey: "code:provider:" + fnDomain + ":src/lost", Layer: "code", NodeType: "provider", DomainKey: fnDomain,
		Name: "Lost", FilePath: "src/lost", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
	if _, err := st.s.UpsertNode(node); err != nil {
		t.Fatal(err)
	}
	run := func(persisted bool) int {
		t.Helper()
		g := New(st.s, st.g.reg)
		if persisted {
			g.Ledger().SetPersisted()
		}
		if err := g.RepairFileIdentities(fnDomain, rev, nil); err != nil {
			t.Fatal(err)
		}
		return len(ledgerRowsOf(g, CodeFilePathMissing))
	}
	for i := 0; i < 2; i++ {
		if n := run(false); n != 1 {
			t.Fatalf("run %d without a ledger file: %d rows, want 1 (the row is in memory every time)", i+1, n)
		}
	}
	if n := run(true); n != 1 {
		t.Errorf("first run with a ledger file: %d rows, want 1", n)
	}
	if n := run(true); n != 0 {
		t.Errorf("second run with a ledger file: %d rows, want 0", n)
	}
}
