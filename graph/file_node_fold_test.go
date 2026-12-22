package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

func (st *fileNodeStand) node(typ, stem, file, status string, rev int64) store.NodeRow {
	st.t.Helper()
	n := store.NodeRow{NodeKey: "code:" + typ + ":" + fnDomain + ":" + stem, Layer: "code",
		NodeType: typ, DomainKey: fnDomain, Name: stem, FilePath: file, Status: status,
		LastSeenRevisionID: rev, Metadata: "{}"}
	id, err := st.s.UpsertNode(n)
	if err != nil {
		st.t.Fatal(err)
	}
	n.NodeID = id
	return n
}

// edge writes an active edge with one valid row of the file, and the given
// extra rows.
func (st *fileNodeStand) edge(from, to store.NodeRow, typ, file string, line int, extra ...store.EvidenceRow) (string, int64) {
	st.t.Helper()
	key := from.NodeKey + "->" + to.NodeKey + ":" + typ
	id, err := st.s.UpsertEdge(store.EdgeRow{EdgeKey: key, FromNodeID: from.NodeID, ToNodeID: to.NodeID,
		FromNodeKey: from.NodeKey, ToNodeKey: to.NodeKey, EdgeType: typ, DerivationKind: "hard", Active: true})
	if err != nil {
		st.t.Fatal(err)
	}
	rows := append([]store.EvidenceRow{{FilePath: file, ExtractorID: "test-scan", LineStart: line}}, extra...)
	for _, ev := range rows {
		ev.TargetKind, ev.EdgeID, ev.SourceKind, ev.Confidence = "edge", id, "file", 0.9
		if _, err := st.s.AddEvidence(ev); err != nil {
			st.t.Fatal(err)
		}
	}
	return key, id
}

// Two twins of one file and the relationships between them: whichever end
// moves, a fold that would leave both ends on the keeper closes the edge (and
// every row it holds), never an active loop.
func TestFileNodeFoldNeverLeavesALoopOnTheKeeper(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/ribbon.ts": "export class Ribbon {}\n", "src/spool.ts": ""})
	rev := st.revision()
	const file = "src/ribbon.ts"
	keeper := st.node("controller", "src/ribbon", file, "active", rev)
	d1 := st.node("provider", "src/ribbon", file, "active", rev)
	d2 := st.node("module", "src/ribbon", file, "active", rev)
	peer := st.node("provider", "src/spool", "src/spool.ts", "active", rev)
	loops := map[string]int64{}
	stale := store.EvidenceRow{FilePath: file, ExtractorID: "older-reader", LineStart: 9, EvidenceStatus: "stale"}
	k, id := st.edge(d1, keeper, "INJECTS", file, 1, stale)
	loops[k] = id
	k, id = st.edge(keeper, d1, "DEPENDS_ON", file, 2)
	loops[k] = id
	k, id = st.edge(d1, d2, "USES_MODEL", file, 3)
	loops[k] = id
	k, id = st.edge(d2, d2, "IMPORTS", file, 4)
	loops[k] = id
	keepKey, _ := st.edge(keeper, peer, "INJECTS", file, 5)

	if _, err := st.g.SaveFileExtraction(rev, fnDomain, file, "extracted", "controller", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
		t.Fatal(err)
	}

	on := true
	active, err := st.s.ListEdges(store.EdgeFilter{Active: &on})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range active {
		if e.FromNodeID == e.ToNodeID {
			t.Errorf("active loop %s", e.EdgeKey)
		}
	}
	for key, id := range loops {
		if on, err := st.s.EdgeActiveByID(id); err != nil || on {
			t.Errorf("edge %s: active=%v, %v", key, on, err)
		}
		evs, err := st.s.ListEvidenceByEdge(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "stale" || ev.EvidenceStatus == "revalidated" {
				t.Errorf("edge %s keeps a %s row", key, ev.EvidenceStatus)
			}
		}
	}
	if e, err := st.s.GetEdgeByKey(keepKey); err != nil || !e.Active {
		t.Errorf("the keeper's edge to the peer: %+v, %v", e, err)
	}
	if got := len(ledgerRowsOf(st.g, CodeFileEdgeSelfLoop)); got != 4 {
		t.Errorf("%s rows = %d, want 4", CodeFileEdgeSelfLoop, got)
	}
	if got := len(ledgerRowsOf(st.g, CodeFileNodeFold)); got != 2 {
		t.Errorf("%s rows = %d, want 2", CodeFileNodeFold, got)
	}
	st.verify()
}

// A path repair that moves a node to the key its file now has leaves the old
// key as an alias of the node, so a reference that still spells it reaches the
// node, and writes a ledger row.
func TestFileNodeRekeyKeepsTheOldKeyAsAlias(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/help/index.ts": "export class Help {}\n"})
	rev := st.revision()
	barrel := st.node("provider", "src/help", "src/help", "active", rev)
	if _, err := st.g.SaveFileExtraction(rev, fnDomain, "src/help/index.ts", "extracted", "provider", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
		t.Fatal(err)
	}
	// The repair moved the stored path; a reference that names the file by the
	// key its path now spells (an import of the directory) moves the node.
	st.g.ensuredNodeIDs = map[int64]bool{}
	if id := st.g.ensureNodeID(fnDomain, rev, "code:provider:"+fnDomain+":src/help/index", "index", "src/help/index.ts"); id != barrel.NodeID {
		t.Fatalf("ensureNodeID = %d, want the barrel node %d", id, barrel.NodeID)
	}
	moved, err := st.s.GetNodeByID(barrel.NodeID)
	if err != nil || moved.NodeKey != "code:provider:"+fnDomain+":src/help/index" || moved.FilePath != "src/help/index.ts" {
		t.Fatalf("barrel node: %+v, %v", moved, err)
	}
	aliases, err := st.s.ListAliasesByNode(barrel.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range aliases {
		found = found || (a.AliasKind == foldedFileAlias && a.Alias == barrel.NodeKey)
	}
	if !found {
		t.Errorf("the old key %s is no alias of the node: %+v", barrel.NodeKey, aliases)
	}
	if row := wantLedger(t, st.g, CodeFileNodeRekeyed, OutcomeRewritten, "src/help/index.ts"); row.Detail != barrel.NodeKey || row.Result != moved.NodeKey {
		t.Errorf("ledger row %+v", row)
	}
	st.verify()
}

// A later reading that states another type moves the same node (the retype
// branch of ensureFoldedFileNode): one ledger row names the move.
func TestFileNodeRetypeWritesALedgerRow(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/ribbon.ts": "export class Ribbon {}\n"})
	rev := st.revision()
	const file = "src/ribbon.ts"
	keeper := st.node("controller", "src/ribbon", file, "active", rev)
	st.node("provider", "src/ribbon", file, "active", rev)
	st.scan(map[string][2]string{file: {"controller", "[]"}})
	if n, err := st.s.GetNodeByID(keeper.NodeID); err != nil || n.NodeKey != keeper.NodeKey || n.Status != "active" {
		t.Fatalf("first resolve: %+v, %v", n, err)
	}

	if rows := ledgerRowsOf(st.g, CodeFileNodeRekeyed); len(rows) != 0 {
		t.Fatalf("rekey rows before the retype: %+v", rows)
	}
	st.scan(map[string][2]string{file: {"provider", "[]"}})
	n, err := st.s.GetNodeByID(keeper.NodeID)
	if err != nil || n.NodeKey != "code:provider:"+fnDomain+":src/ribbon" || n.Status != "active" {
		t.Fatalf("the node did not move to the stated type: %+v, %v", n, err)
	}
	if rows := ledgerRowsOf(st.g, CodeFileNodeRekeyed); len(rows) != 1 {
		t.Fatalf("rekey rows after the retype: %+v", rows)
	}
	row := wantLedger(t, st.g, CodeFileNodeRekeyed, OutcomeRewritten, file)
	if row.Detail != keeper.NodeKey || row.Result != n.NodeKey {
		t.Errorf("ledger row %+v", row)
	}
	if len(st.nodesOf("src/ribbon")) != 1 {
		t.Errorf("nodes of the file: %v", describe(st.nodesOf("src/ribbon")))
	}
	st.verify()
}

// The sole active node at the key the file's type conventionally gets is the
// keeper when no reading states a type, whatever evidence the others carry.
func TestFileNodeKeeperIsTheSoleConventionalActiveKey(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/ribbon.ts": ""})
	defer st.g.fileTypesBegin(true, false)()
	const file = "src/ribbon.ts"
	model := []store.EvidenceRow{{ExtractorID: "chronicle-scan", EvidenceStatus: "valid", FilePath: file, SourceKind: "file"}}
	group := func(first, second string) []fileNodeCandidate {
		return []fileNodeCandidate{
			{node: store.NodeRow{NodeKey: "code:" + first + ":" + fnDomain + ":src/ribbon", NodeType: first, FilePath: file, Status: "active"}},
			{node: store.NodeRow{NodeKey: "code:" + second + ":" + fnDomain + ":src/ribbon-old", NodeType: second, FilePath: file, Status: "active"},
				evidence: model},
		}
	}
	if got := st.g.chooseFileNode(fnDomain, file, group("controller", "provider")); got != 0 {
		t.Errorf("keeper = %d, want the node at the conventional key (the other has live model evidence)", got)
	}
	// Two conventional active keys decide nothing: the evidence rule follows.
	two := group("controller", "provider")
	two[1].node.NodeKey = "code:provider:" + fnDomain + ":src/ribbon"
	if got := st.g.chooseFileNode(fnDomain, file, two); got != 1 {
		t.Errorf("keeper = %d, want 1 (live model evidence decides between two conventional keys)", got)
	}
	// A stale node at the conventional key is not the owner.
	staleOwner := group("controller", "provider")
	staleOwner[0].node.Status = "stale"
	if got := st.g.chooseFileNode(fnDomain, file, staleOwner); got != 1 {
		t.Errorf("keeper = %d, want 1 (the stale node cannot keep the file)", got)
	}
}

// A reference that still spells a folded key reaches the keeper through every
// writer of the resolve: edge and node evidence, the creation rows, the
// restatement of file nodes, and a reference by key, which leaves a ledger row.
func TestFileNodeFoldedKeyRedirects(t *testing.T) {
	st := newFileNodeStand(t, map[string]string{"src/ribbon.ts": "export class Ribbon {}\n", "src/spool.ts": ""})
	rev := st.revision()
	const file = "src/ribbon.ts"
	keeper := st.node("controller", "src/ribbon", file, "active", rev)
	twin := st.node("provider", "src/ribbon", file, "active", rev)
	peer := st.node("provider", "src/spool", "src/spool.ts", "active", rev)
	keeperEdge := keeper.NodeKey + "->" + peer.NodeKey + ":INJECTS"
	twinEdge, _ := st.edge(twin, peer, "INJECTS", file, 1)
	if _, err := st.g.SaveFileExtraction(rev, fnDomain, file, "extracted", "controller", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
		t.Fatal(err)
	}
	if n, err := st.s.GetNodeByKey(twin.NodeKey); err != nil || n.Status != "deleted" {
		t.Fatalf("twin: %+v, %v", n, err)
	}
	defer st.g.fileTypesBegin(true, false)()
	if err := st.g.loadFoldedFileKeys(); err != nil {
		t.Fatal(err)
	}
	nodeRows := func() int {
		evs, err := st.s.ListEvidenceByNode(keeper.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		return len(evs)
	}
	edgeRows := func() int {
		e, err := st.s.GetEdgeByKey(keeperEdge)
		if err != nil {
			t.Fatalf("keeper's edge: %v", err)
		}
		evs, err := st.s.ListEvidenceByEdge(e.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		return len(evs)
	}
	input := func(f string, line int) validate.EvidenceInput {
		return validate.EvidenceInput{SourceKind: "file", FilePath: f, LineStart: line, ExtractorID: "test-redirect", ExtractorVersion: "1", Confidence: 0.9}
	}

	before := edgeRows()
	if _, err := st.g.resolverEdgeEvidence(twinEdge, input(file, 11)); err != nil {
		t.Fatalf("edge evidence through the folded key: %v", err)
	}
	if edgeRows() != before+1 {
		t.Errorf("resolverEdgeEvidence did not land on the keeper's edge")
	}
	before = edgeRows()
	if err := st.g.addEdgeCreationEvidenceAs(twinEdge, rev, file, "chronicle:resolve:test", "referenced_edge", "x", "", ""); err != nil {
		t.Fatal(err)
	}
	if edgeRows() != before+1 {
		t.Errorf("addEdgeCreationEvidenceAs did not land on the keeper's edge")
	}
	before = nodeRows()
	if _, err := st.g.resolverNodeEvidence(twin.NodeKey, input(file, 12)); err != nil {
		t.Fatalf("node evidence through the folded key: %v", err)
	}
	if nodeRows() != before+1 {
		t.Errorf("resolverNodeEvidence did not land on the keeper")
	}
	before = nodeRows()
	if err := st.g.addCreationEvidenceAs(twin.NodeKey, rev, "ribbon", file, "chronicle:resolve:test", "referenced_entity", "", ""); err != nil {
		t.Fatal(err)
	}
	if nodeRows() != before+1 {
		t.Errorf("addCreationEvidenceAs did not land on the keeper")
	}
	if n, err := st.s.GetNodeByKey(twin.NodeKey); err != nil || n.Status != "deleted" {
		t.Errorf("a writer revived the tombstone: %+v, %v", n, err)
	}

	// A reference by key (no file) is answered with the keeper and says so.
	st.g.ensuredNodeIDs = map[int64]bool{}
	if got := st.g.ensureNodeID(fnDomain, rev, twin.NodeKey, "ribbon", ""); got != keeper.NodeID {
		t.Fatalf("ensureNodeID(%s) = %d, want %d", twin.NodeKey, got, keeper.NodeID)
	}
	if row := wantLedger(t, st.g, CodeFileNodeRedirect, OutcomeRewritten, file); row.Detail != twin.NodeKey || row.Result != keeper.NodeKey {
		t.Errorf("redirect row %+v", row)
	}

	// restateFileNodes: a reading that states the folded type for the file asks
	// for the folded key; the keeper answers (it is the same node that takes the
	// stated type), no twin is minted.
	st.g.scanFileIndex = st.g.buildScanFileIndex([]store.ExtractionRow{{FilePath: file, FromType: "provider"}})
	defer func() { st.g.scanFileIndex = scanFileIndex{} }()
	st.g.restateFileNodes(fnDomain, rev)
	moved, err := st.s.GetNodeByID(keeper.NodeID)
	if err != nil || moved.NodeKey != twin.NodeKey || moved.Status != "active" || moved.FilePath != file {
		t.Errorf("restateFileNodes left the keeper as %+v, %v; want the same node at %s", moved, err, twin.NodeKey)
	}
	if got := st.nodesOf("src/ribbon"); len(got) != 1 || got[0].NodeID != keeper.NodeID {
		t.Errorf("restateFileNodes left %v, want the one keeper", describe(got))
	}
}

// The repair probes the checkout for every file node: only the resolves that
// judge the whole domain ask for it (the plain full resolve, a structural
// sweep), not each resolve of a model scan or of a refresh.
func TestFileNodeRepairRunsOnlyOnFullResolvesAndSweeps(t *testing.T) {
	const file = "src/ribbon.ts"
	setup := func(t *testing.T) (*fileNodeStand, store.NodeRow, int64) {
		st := newFileNodeStand(t, map[string]string{file: "export class Ribbon {}\n"})
		rev := st.revision()
		st.node("controller", "src/ribbon", file, "active", rev)
		twin := st.node("provider", "src/ribbon", file, "active", rev)
		if _, err := st.g.SaveFileExtraction(rev, fnDomain, file, "extracted", "controller", "[]", ""); err != nil {
			t.Fatal(err)
		}
		return st, twin, rev
	}
	folded := func(st *fileNodeStand, twin store.NodeRow) bool {
		n, err := st.s.GetNodeByKey(twin.NodeKey)
		return err == nil && n.Status == "deleted"
	}
	t.Run("model scan resolve", func(t *testing.T) {
		st, twin, rev := setup(t)
		if _, err := st.g.ResolveExtractionsWithOptions(fnDomain, rev, ResolveOptions{AllowDegraded: true}); err != nil {
			t.Fatal(err)
		}
		if folded(st, twin) || len(ledgerRowsOf(st.g, CodeFileNodeFold)) != 0 {
			t.Errorf("a model scan's resolve ran the repair")
		}
	})
	t.Run("structural refresh resolve", func(t *testing.T) {
		st, twin, _ := setup(t)
		rev := st.revision()
		if _, err := st.s.SaveStructuralExtraction(rev, fnDomain, file, "extracted", "controller", "[]", "", ""); err != nil {
			t.Fatal(err)
		}
		opts := ResolveOptions{Deterministic: true, ExtractorVersion: "1", ExtractionRole: store.StructuralExtractionRole}
		if _, err := st.g.ResolveExtractionsWithOptions(fnDomain, rev, opts); err != nil {
			t.Fatal(err)
		}
		if folded(st, twin) {
			t.Errorf("a refresh's resolve ran the repair")
		}
		opts.RepairFileNodes = true // a sweep
		if _, err := st.g.ResolveExtractionsWithOptions(fnDomain, rev, opts); err != nil {
			t.Fatal(err)
		}
		if !folded(st, twin) {
			t.Errorf("a sweep's resolve did not run the repair")
		}
	})
	t.Run("full resolve", func(t *testing.T) {
		st, twin, rev := setup(t)
		if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
			t.Fatal(err)
		}
		if !folded(st, twin) {
			t.Errorf("the full resolve did not run the repair")
		}
	})
}
