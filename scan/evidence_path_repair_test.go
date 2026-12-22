package scan

import (
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
)

const (
	epCtrlBoth = "import { Controller, Get, Post } from '@nestjs/common'\n@Controller('parcels')\nexport class ParcelsController {\n  @Get('list') list() { return [] }\n  @Post('make') make() { return 1 }\n}\n"
	epCtrlGet  = "import { Controller, Get } from '@nestjs/common'\n@Controller('parcels')\nexport class ParcelsController {\n  @Get('list') list() { return [] }\n}\n"
	epLegacy   = "import { Controller, Get } from '@nestjs/common'\n@Controller('legacy')\nexport class LegacyController {\n  @Get() ping() { return 1 }\n}\n"
)

// extensionless rewrites the path of every live chronicle-structural row of file to the path without its
// extension: the legacy state of a graph written before import binding resolved extensions (the only legacy
// rows measured; scan and ast rows at a legacy path are left alone). It returns how many rows it moved.
func extensionless(t *testing.T, e *scanEnv, file string) int {
	t.Helper()
	bare := strings.TrimSuffix(file, ".ts")
	var n int
	if err := e.s.QueryRowScan(`SELECT COUNT(*) FROM graph_evidence WHERE file_path = '`+file+`'
		AND extractor_id = 'chronicle-structural' AND evidence_status IN ('valid','revalidated')`, &n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("setup: no live structural row at %s", file)
	}
	if err := e.s.Exec(`UPDATE graph_evidence SET file_path = ? WHERE file_path = ?
		AND extractor_id = 'chronicle-structural'`, bare, file); err != nil {
		t.Fatal(err)
	}
	return n
}

func activeOfFile(t *testing.T, e *scanEnv, file string) []string {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range ns {
		if n.FilePath == file {
			out = append(out, n.NodeKey)
		}
	}
	return out
}

func liveRowsAt(t *testing.T, e *scanEnv, path string) int {
	t.Helper()
	var n int
	if err := e.s.QueryRowScan(`SELECT COUNT(*) FROM graph_evidence WHERE file_path = '`+path+`'
		AND extractor_id = 'chronicle-structural' AND evidence_status IN ('valid','revalidated')`, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ledgerOf(g *graph.Graph, code string) []graph.Disposition {
	var out []graph.Disposition
	for _, r := range g.Ledger().Rows() {
		if r.Code == code {
			out = append(out, r)
		}
	}
	return out
}

func epRepo(t *testing.T) (*scanEnv, Env, *answerBackend) {
	t.Helper()
	e := newScanRepoT(t, map[string]string{
		"src/legacy/old.controller.ts":      epLegacy,
		"src/parcels/parcels.controller.ts": epCtrlBoth,
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{
		"src/legacy/old.controller.ts":      `{"status":"extracted","from_type":"controller","facts":[{"kind":"endpoint","method":"GET","target":"/legacy","from_type":"controller"}]}`,
		"src/parcels/parcels.controller.ts": `{"status":"extracted","from_type":"controller","facts":[]}`,
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	return e, Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}, b
}

// legacyCopiesOf adds, for every chronicle-structural row of the domain that stands at file (whatever its status),
// a live copy at the extension-less path of file: a restored snapshot written before import binding resolved
// extensions, laid over a graph that an earlier sweep already narrowed. It returns how many rows it added.
func legacyCopiesOf(t *testing.T, e *scanEnv, file string) int {
	t.Helper()
	bare := strings.TrimSuffix(file, ".ts")
	var rows []store.EvidenceRow
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		ev, err := e.s.ListEvidenceByNode(n.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, ev...)
	}
	es, err := e.s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		ev, err := e.s.ListEvidenceByEdge(ed.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, ev...)
	}
	n := 0
	for _, r := range rows {
		if r.ExtractorID != "chronicle-structural" || r.FilePath != file {
			continue
		}
		r.EvidenceID, r.EvidenceUID, r.FilePath, r.EvidenceStatus = 0, "", bare, "valid"
		r.InvalidatedByRevisionID, r.InvalidatedReason = 0, ""
		if _, err := e.s.AddEvidence(r); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n == 0 {
		t.Fatalf("setup: no structural row at %s", file)
	}
	return n
}

// activeKeysMentioning lists the active nodes of the domain whose key or file mentions word.
func activeKeysMentioning(t *testing.T, e *scanEnv, word string) []string {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range ns {
		if strings.Contains(n.NodeKey, word) || strings.Contains(n.FilePath, word) {
			out = append(out, n.NodeKey)
		}
	}
	return out
}

// Round 3f, item 68: a restored graph holds legacy chronicle-structural rows at the extension-less path of a
// file the manifest excludes. They are CLOSED (never restated: a restatement reopens the superseded rows at the
// real path and revives the node, the endpoint and the flow an earlier sweep had retired), whether or not the
// file's coverage is still there, and the file stays retired over two sweeps and a full scan.
func TestEvidencePathRepair_ExtensionlessRowsOfAnExcludedFileStayRetired(t *testing.T) {
	e, env, b := epRepo(t)
	const file = "src/legacy/old.controller.ts"
	if len(activeKeysMentioning(t, e, "legacy")) == 0 {
		t.Fatal("setup: nothing active for the legacy file")
	}
	// an earlier sweep narrowed the graph
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/parcels/**\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "narrow")
	sweepOnce(t, e, env, "d")
	if got := activeKeysMentioning(t, e, "legacy"); len(got) != 0 {
		t.Fatalf("setup: the first sweep left %v active", got)
	}
	// a restored snapshot brings the legacy rows back, and the file's coverage is gone
	moved := legacyCopiesOf(t, e, file)
	if err := e.s.DeleteCoverageFiles("d", []string{file}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		sweepOnce(t, e, env, "d")
		if got := activeKeysMentioning(t, e, "legacy"); len(got) != 0 {
			t.Errorf("sweep %d: the excluded file's nodes are active again: %v", i+1, got)
		}
		if n := liveRowsAt(t, e, strings.TrimSuffix(file, ".ts")); n != 0 {
			t.Errorf("sweep %d: %d live rows still stand at the extension-less path", i+1, n)
		}
		if n := liveRowsAt(t, e, file); n != 0 {
			t.Errorf("sweep %d: %d structural rows of the excluded file were reopened at the real path", i+1, n)
		}
	}
	if got := len(ledgerOf(e.g, graph.CodeEvidencePathOutOfScope)); got != moved {
		t.Errorf("%s rows = %d, want one per closed row (%d)", graph.CodeEvidencePathOutOfScope, got, moved)
	}
	before := len(e.g.Ledger().Rows())
	sweepOnce(t, e, env, "d")
	if len(e.g.Ledger().Rows()) != before {
		t.Errorf("a third sweep wrote ledger rows: %d -> %d", before, len(e.g.Ledger().Rows()))
	}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if got := activeKeysMentioning(t, e, "legacy"); len(got) != 0 {
		t.Errorf("scan --full: the excluded file's nodes are active: %v", got)
	}
	if n := liveRowsAt(t, e, file); n != 0 {
		t.Errorf("scan --full: %d structural rows of the excluded file are live at the real path", n)
	}
}

// An in-scope file is judged by its CURRENT reading: the legacy rows are closed and the file is read again even
// though its structural hash is current, so what it no longer states is gone (POST), what it still states is
// restated at the real path (GET), and a second sweep changes nothing.
func TestEvidencePathRepair_InScopeFileIsReadAgainAndJudgedByItsCurrentReading(t *testing.T) {
	e, env, _ := epRepo(t)
	const file = "src/parcels/parcels.controller.ts"
	post := "contract:endpoint:d:post:/parcels/make"
	get := "contract:endpoint:d:get:/parcels/list"
	states := func() map[string]string {
		m := r3dNodes(t, e)
		return map[string]string{get: m[get], post: m[post]}
	}
	if s := states(); s[get] != "active" || s[post] != "active" {
		t.Fatalf("setup: %v", s)
	}
	// the file is edited to GET only and its hash is current for that content (the earlier sweep read it)
	writeT(t, e.root, file, epCtrlGet)
	commitAllT(t, e.root, "drop post")
	sweepOnce(t, e, env, "d")
	if s := states(); s[post] == "active" || s[get] != "active" {
		t.Fatalf("setup: the plain sweep did not narrow the endpoints: %v", s)
	}
	// ... and a restored snapshot lays the legacy rows of BOTH endpoints at the extension-less path
	moved := legacyCopiesOf(t, e, file)
	_ = moved
	sweepOnce(t, e, env, "d")
	s := states()
	if s[post] == "active" {
		t.Errorf("POST /parcels is active though the current reading does not state it: %v", s)
	}
	if s[get] != "active" {
		t.Errorf("GET /parcels was lost though the current reading still states it: %v", s)
	}
	if n := liveRowsAt(t, e, strings.TrimSuffix(file, ".ts")); n != 0 {
		t.Errorf("%d live rows still stand at the extension-less path", n)
	}
	if n := liveRowsAt(t, e, file); n == 0 {
		t.Errorf("the rows that are still stated are not at the real path")
	}
	if got := len(ledgerOf(e.g, graph.CodeEvidencePathRepaired)); got == 0 {
		t.Errorf("no %s ledger row", graph.CodeEvidencePathRepaired)
	}
	before, rows := len(e.g.Ledger().Rows()), liveRowsAt(t, e, file)
	sweepOnce(t, e, env, "d")
	if len(e.g.Ledger().Rows()) != before || liveRowsAt(t, e, file) != rows || states()[post] == "active" {
		t.Errorf("a second sweep changed something: ledger %d -> %d, rows %d -> %d, %v", before, len(e.g.Ledger().Rows()), rows, liveRowsAt(t, e, file), states())
	}
}

// A row at a path no file matches is closed once, with its own code; a second sweep says nothing.
func TestEvidencePathRepair_AMissingPathIsClosedOnce(t *testing.T) {
	e, env, _ := epRepo(t)
	nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active", Layer: "code"})
	if err != nil || len(nodes) == 0 {
		t.Fatalf("setup: %v %d", err, len(nodes))
	}
	id, err := e.s.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: nodes[0].NodeID, SourceKind: "file",
		FilePath: "src/ghost/nothing", LineStart: 1, ExtractorID: "chronicle-structural", ExtractorVersion: "1",
		ASTRule: "referenced_entity", Confidence: 0.9, EvidencePolarity: "positive"})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		rows, err := e.s.ListEvidenceByNode(nodes[0].NodeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.EvidenceID == id {
				return r.EvidenceStatus
			}
		}
		return "absent"
	}
	if status() != "valid" {
		t.Fatalf("setup: %s", status())
	}
	sweepOnce(t, e, env, "d")
	if status() != "superseded" {
		t.Errorf("the row at a path no file matches is %s, want superseded", status())
	}
	if n := len(ledgerOf(e.g, graph.CodeEvidencePathMissing)); n != 1 {
		t.Errorf("%s rows = %d, want 1", graph.CodeEvidencePathMissing, n)
	}
	sweepOnce(t, e, env, "d")
	if n := len(ledgerOf(e.g, graph.CodeEvidencePathMissing)); n != 1 {
		t.Errorf("a second sweep logged the row again: %d", n)
	}
}

// The full scan runs the same repair before its out-of-scope retirement, and says the retirement of a path once
// (item 61: the structural phase and retireDeleted both used to write the row).
func TestEvidencePathRepair_FullScanRetiresTheExcludedFileWithOneLedgerRowPerPath(t *testing.T) {
	e, _, b := epRepo(t)
	const file = "src/legacy/old.controller.ts"
	extensionless(t, e, file)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/parcels/**\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "narrow")
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if got := activeOfFile(t, e, file); len(got) != 0 {
		t.Errorf("nodes of the excluded file are still active after scan --full: %v", got)
	}
	n := 0
	for _, r := range e.g.Ledger().Rows() {
		if r.Code == graph.CodeStructuralOutOfScope && r.File == file && r.Kind == "file" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%s file rows for %s = %d, want 1", graph.CodeStructuralOutOfScope, file, n)
	}
}
