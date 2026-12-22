package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
)

func TestFileNodeRepairRestoreSweepUpdate(t *testing.T) {
	const domain = "kite"
	const apiFile, viewFile, relayFile = "src/lattice.ts", "src/Viewer.tsx", "src/relay.ts"
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	paths.SetProjectRoot(repo)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	sources := map[string]string{
		apiFile:             "@Controller('lattice')\nexport class Lattice {}\n",
		viewFile:            "@Module({})\nexport class Viewer {}\n",
		relayFile:           "@Controller('relay')\nexport class Relay {}\n",
		"src/spindle.ts":    "export class Spindle {}\n",
		"src/loom.ts":       "export class Loom {}\n",
		"src/coil/index.ts": "export class Coil {}\n",
	}
	for path, content := range sources {
		writePlainFile(t, repo, path, content)
	}
	const manifest = ".depbot/chronicle.domain.yaml"
	writePlainFile(t, repo, manifest, "domains:\n  kite:\n    name: Kite\n    scan:\n      include: [src/**]\ntech: [nestjs]\n")
	sha := commitAllCLI(t, repo, "synthetic sources")
	// The pinned sweep must disregard a second candidate present only in the
	// working tree.
	writePlainFile(t, repo, "src/lattice.tsx", "export const Lattice = () => null\n")
	dbPath := filepath.Join(repo, ".depbot", "chronicle.db")
	graphPath := filepath.Join(repo, ".depbot", "graph.jsonl")
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rev, err := st.CreateRevision(domain, "", sha, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	node := func(layer, typ, tail, file, status string) store.NodeRow {
		t.Helper()
		n := store.NodeRow{NodeKey: layer + ":" + typ + ":" + domain + ":" + tail,
			Name: filepath.Base(tail), DomainKey: domain, FilePath: file, Status: status,
			Layer: layer, NodeType: typ, LastSeenRevisionID: rev}
		id, err := st.UpsertNode(n)
		if err != nil {
			t.Fatal(err)
		}
		n.NodeID = id
		return n
	}
	api := node("code", "controller", "src/lattice", "src/lattice", "active")
	apiTwin := node("code", "provider", "src/lattice", apiFile, "active")
	view := node("code", "module", "src/viewer", viewFile, "active")
	viewTwin := node("code", "provider", "src/viewer", "src/Viewer", "active")
	relay := node("code", "controller", "src/relay", relayFile, "active")
	relayTwin := node("code", "provider", "src/relay", "src/relay", "stale")
	relayModule := node("code", "module", "src/relay", relayFile, "active")
	spindle := node("code", "provider", "src/spindle", "src/spindle.ts", "active")
	loom := node("code", "provider", "src/loom", "src/loom.ts", "active")
	coil := node("code", "provider", "src/coil", "src/coil", "active")
	endpoint := node("contract", "endpoint", "get:/lattice/pulse", "", "active")
	model := node("data", "model", "winding", "", "active")

	proof := func(owner, file, extractor, status string, id int64, line int) {
		t.Helper()
		blob, err := gitutil.BlobSHA(repo, []byte(sources[file]))
		if err != nil {
			t.Fatal(err)
		}
		ev := store.EvidenceRow{TargetKind: owner, SourceKind: "file", FilePath: file,
			ExtractorID: extractor, ExtractorVersion: "1", EvidenceStatus: status, LineStart: line, LineEnd: line,
			BlobSHA: blob, Confidence: 0.9, ValidFromRevisionID: rev}
		if owner == "node" {
			ev.NodeID = id
		} else {
			ev.EdgeID = id
		}
		if _, err := st.AddEvidence(ev); err != nil {
			t.Fatal(err)
		}
	}
	proof("node", apiFile, "chronicle-structural", "valid", api.NodeID, 1)
	proof("node", apiFile, "chronicle-structural", "valid", apiTwin.NodeID, 2)
	proof("node", viewFile, "chronicle-structural", "valid", view.NodeID, 1)
	proof("node", viewFile, "chronicle:resolve:ensure_node", "superseded", viewTwin.NodeID, 2)
	proof("node", relayFile, "chronicle-structural", "valid", relay.NodeID, 1)
	proof("node", relayFile, "chronicle:resolve:ensure_node", "superseded", relayTwin.NodeID, 1)
	proof("node", relayFile, "chronicle-scan", "valid", relayModule.NodeID, 2)

	edgeKey := func(from, to store.NodeRow, typ string) string { return from.NodeKey + "->" + to.NodeKey + ":" + typ }
	edge := func(from, to store.NodeRow, typ, file string, line int) {
		t.Helper()
		id, err := st.UpsertEdge(store.EdgeRow{EdgeKey: edgeKey(from, to, typ),
			FromNodeID: from.NodeID, ToNodeID: to.NodeID, FromNodeKey: from.NodeKey, ToNodeKey: to.NodeKey,
			EdgeType: typ, DerivationKind: "hard", Active: true, LastSeenRevisionID: rev})
		if err != nil {
			t.Fatal(err)
		}
		proof("edge", file, "synthetic-reader", "valid", id, line)
	}
	edge(api, endpoint, "EXPOSES_ENDPOINT", apiFile, 1)
	edge(api, spindle, "INJECTS", apiFile, 1)
	edge(apiTwin, spindle, "INJECTS", apiFile, 2)
	edge(apiTwin, model, "USES_MODEL", apiFile, 2)
	edge(view, spindle, "CONTAINS", viewFile, 1)
	edge(viewTwin, loom, "CONTAINS", viewFile, 2)
	edge(relay, spindle, "INJECTS", relayFile, 1)
	edge(relayTwin, spindle, "INJECTS", relayFile, 2)
	edge(relayModule, model, "USES_MODEL", relayFile, 2)
	if _, _, err := runGraphUpdate(st, reg, graphPath, false); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	sweep := func() ([]byte, *graph.Ledger) {
		t.Helper()
		if _, err := runGraphRestore(restoreInput{RepoRoot: repo, DBPath: dbPath, GraphPath: graphPath, Registry: reg, Force: true}); err != nil {
			t.Fatal(err)
		}
		s, err := store.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		g := graph.New(s, reg)
		env := scan.Env{RepoDir: repo, ManifestPath: filepath.Join(repo, manifest)}
		if _, _, _, structuralErr, err := env.Refresh(g, scan.RefreshOptions{Sweep: true, StructuralBatch: -1}); err != nil || structuralErr != nil {
			t.Fatalf("refresh: %v, structural: %v", err, structuralErr)
		}
		if _, _, err := runGraphUpdate(s, reg, graphPath, false); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(graphPath)
		if err != nil {
			t.Fatal(err)
		}
		return b, g.Ledger()
	}
	first, ledger := sweep()
	foldCount := graph.OutcomeMerged + " " + graph.CodeFileNodeFold
	if got := graph.LedgerCounts(ledger.Rows())[foldCount]; got != 4 {
		t.Fatalf("first sweep logged %d folds, want 4", got)
	}
	snap, _, err := snapshot.Decode(bytes.NewReader(first), snapshot.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	wantNodes := map[string]string{api.NodeKey: apiFile, view.NodeKey: viewFile, relay.NodeKey: relayFile,
		spindle.NodeKey: spindle.FilePath, loom.NodeKey: loom.FilePath, coil.NodeKey: "src/coil/index.ts",
		endpoint.NodeKey: "", model.NodeKey: ""}
	const flowKey = "flow:use_case:kite:get:/lattice/pulse"
	wantNodes[flowKey] = "" // restore derives the flow from the seeded endpoint
	if len(snap.Nodes) != len(wantNodes) {
		t.Errorf("exported %d nodes, want %d", len(snap.Nodes), len(wantNodes))
	}
	for _, n := range snap.Nodes {
		want, ok := wantNodes[n.ID]
		if !ok || n.Status != "active" || n.File != want {
			t.Errorf("unexpected exported node %s (%s, %q)", n.ID, n.Status, n.File)
		}
	}
	wantEdges := map[string]int{
		edgeKey(api, endpoint, "EXPOSES_ENDPOINT"):           1,
		edgeKey(api, spindle, "INJECTS"):                     2,
		edgeKey(api, model, "USES_MODEL"):                    1,
		edgeKey(view, spindle, "CONTAINS"):                   1,
		edgeKey(view, loom, "CONTAINS"):                      1,
		edgeKey(relay, spindle, "INJECTS"):                   2,
		edgeKey(relay, model, "USES_MODEL"):                  1,
		endpoint.NodeKey + "->" + flowKey + ":TRIGGERS_FLOW": 0,
		flowKey + "->" + spindle.NodeKey + ":REQUIRES":       0,
	}
	if len(snap.Edges) != len(wantEdges) {
		t.Errorf("exported %d edges, want %d", len(snap.Edges), len(wantEdges))
	}
	for _, e := range snap.Edges {
		want, ok := wantEdges[e.ID]
		if !ok || !e.Active || len(e.Evidence) != want {
			t.Errorf("unexpected exported edge %s (active=%t, evidence=%d)", e.ID, e.Active, len(e.Evidence))
		}
	}

	second, ledger := sweep()
	if got := graph.LedgerCounts(ledger.Rows())[foldCount]; got != 0 {
		t.Errorf("second sweep folded %d nodes", got)
	}
	// Graph update always advances the display sequence. ContentID compares
	// the entire canonical graph with that one field zeroed.
	firstID, err := snapshot.ContentID(first, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := snapshot.ContentID(second, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if firstID != secondID {
		t.Errorf("second restore/sweep/update changed the graph content\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

// Item 54: the once-only W7-FILE-PATH-MISSING row is consumed only by a run whose ledger goes to a file. A plain
// `scan --full` (no --ledger-out) keeps the row in memory and leaves the marker; the first `--ledger-out` run
// writes it, and a second one does not write it again.
func TestFilePathMissingMarkerIsConsumedOnlyByARunThatWritesItsLedger(t *testing.T) {
	e := scanRepoEnv(t)
	model := "fake:" + filepath.Join("testdata", "extract-fake")
	round := 0
	run := func(ledgerOut string) {
		t.Helper()
		// a changed file, so that the run reads something and resolves
		round++
		writePlainFile(t, e.root, "src/a.ts", fmt.Sprintf("export const a = %d;\n", 100+round))
		commitAllCLI(t, e.root, fmt.Sprintf("round %d", round))
		var buf bytes.Buffer
		// a new process for each run: nothing of the last one's ledger is in memory
		g := graph.New(e.g.Store(), e.g.Registry())
		code, err := runScanFull(context.Background(), &buf, g, e.root, scanCLIOptions{
			Full: true, Model: model, Concurrency: 1, LedgerOut: ledgerOut,
		}, noEnv)
		if code != 0 || err != nil {
			t.Fatalf("code=%d err=%v\n%s", code, err, buf.String())
		}
	}
	run("") // the domain exists now
	nodes, err := e.g.Store().ListNodes(store.NodeFilter{Layer: "code"})
	if err != nil || len(nodes) == 0 {
		t.Fatalf("no code nodes after the first scan: %v", err)
	}
	domain := ""
	for _, n := range nodes {
		if strings.HasSuffix(n.NodeKey, ":src/a") {
			domain = n.DomainKey // the domain the scan's own manifest names
		}
	}
	if domain == "" {
		t.Fatalf("no node of src/a in %v", nodes)
	}
	lost := store.NodeRow{NodeKey: "code:provider:" + domain + ":src/lost", Layer: "code", NodeType: "provider", DomainKey: domain,
		Name: "Lost", FilePath: "src/lost", Status: "active", Metadata: "{}"}
	if _, err := e.g.Store().UpsertNode(lost); err != nil {
		t.Fatal(err)
	}
	marker := "w7:file-path-unresolved:" + lost.NodeKey
	missingRows := func(path string) int {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("no ledger: %v", err)
		}
		return strings.Count(string(raw), graph.CodeFilePathMissing)
	}
	// every flow that has no ledger file leaves the marker alone
	run("")
	if v, _ := e.g.Store().GetSetting(marker); v != "" {
		t.Fatalf("a run with no ledger file consumed the marker: %q", v)
	}
	first := filepath.Join(t.TempDir(), "first.jsonl")
	run(first)
	if n := missingRows(first); n != 1 {
		t.Fatalf("first --ledger-out run: %d %s rows, want 1", n, graph.CodeFilePathMissing)
	}
	second := filepath.Join(t.TempDir(), "second.jsonl")
	run(second)
	if n := missingRows(second); n != 0 {
		t.Errorf("second --ledger-out run stated the row again: %d", n)
	}
}
