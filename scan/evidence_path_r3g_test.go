package scan

import (
	"bytes"
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
)

const r3gCtrl = "import { Controller, Get, Post } from '@nestjs/common'\n@Controller('parcels')\nexport class ParcelsController {\n  @Get('list') list() { return [] }\n  @Post('make') make() { return 1 }\n}\n"

func r3gRepo() map[string]string {
	return map[string]string{
		"package.json":                      `{"name":"parcels","dependencies":{"@nestjs/core":"10.0.0","@nestjs/common":"10.0.0"}}`,
		"README.md":                         "parcels\n",
		"src/parcels/parcels.controller.ts": r3gCtrl,
	}
}

// structuralRowsOf lists "<owner> <status> <file>" of every chronicle-structural evidence row of a snapshot
// whose file is exactly prefix ("" lists them all).
func structuralRowsOf(s *snapshot.Snapshot, prefix string) []string {
	var out []string
	for _, n := range s.Nodes {
		for _, ev := range n.Evidence {
			if ev.Extractor == "chronicle-structural" && (prefix == "" || ev.File == prefix) {
				out = append(out, n.ID+" "+ev.Status+" "+ev.File)
			}
		}
	}
	for _, ed := range s.Edges {
		for _, ev := range ed.Evidence {
			if ev.Extractor == "chronicle-structural" && (prefix == "" || ev.File == prefix) {
				out = append(out, ed.ID+" "+ev.Status+" "+ev.File)
			}
		}
	}
	sort.Strings(out)
	return out
}

func statusOfNodes(s *snapshot.Snapshot) map[string]string {
	m := map[string]string{}
	for _, n := range s.Nodes {
		m[n.ID] = n.Status
	}
	return m
}

// Round 3g, item 73a: a restored base whose structural rows stand at the extension-less path of an unchanged
// controller. The incremental build reads the real file in that run (its hash is not there to drop), so the
// controller and both endpoints stand on valid rows at the real path, and a second build changes nothing.
func TestIncrementalBuildReadsTheFileOfClosedLegacyRows(t *testing.T) {
	const file = "src/parcels/parcels.controller.ts"
	root, head1 := newCodeRepoT(t, r3gRepo())
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	base := decodeT(t, first.Files)
	bare := strings.TrimSuffix(file, ".ts")
	moved := 0
	for i := range base.Nodes {
		for j := range base.Nodes[i].Evidence {
			if ev := &base.Nodes[i].Evidence[j]; ev.Extractor == "chronicle-structural" && ev.File == file {
				ev.File = bare
				moved++
			}
		}
	}
	for i := range base.Edges {
		for j := range base.Edges[i].Evidence {
			if ev := &base.Edges[i].Evidence[j]; ev.Extractor == "chronicle-structural" && ev.File == file {
				ev.File = bare
				moved++
			}
		}
	}
	if moved == 0 {
		t.Fatal("setup: no structural row to move")
	}
	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, base); err != nil {
		t.Fatal(err)
	}
	baseFiles := first.Files
	baseFiles.Graph = buf.Bytes()

	writeT(t, root, "README.md", "parcels, second edition\n")
	head2 := commitAllT(t, root, "readme only")
	in := buildIn(root, head2, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: head1, Files: baseFiles}
	built, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !built.Incremental {
		t.Fatal("the build was not incremental")
	}
	got := decodeT(t, built.Files)
	live := 0
	for _, r := range structuralRowsOf(got, file) {
		if strings.Contains(r, " valid ") {
			live++
		}
	}
	if live == 0 {
		t.Errorf("no valid chronicle-structural row at %s: %v", file, structuralRowsOf(got, bare))
	}
	for _, r := range structuralRowsOf(got, bare) {
		if strings.Contains(r, " valid ") || strings.Contains(r, " revalidated ") {
			t.Errorf("a legacy row is still live: %s", r)
		}
	}
	st := statusOfNodes(got)
	for _, k := range []string{"code:controller:proj:src/parcels/parcels-controller", "contract:endpoint:proj:get:/parcels/list", "contract:endpoint:proj:post:/parcels/make"} {
		if st[k] != "active" {
			t.Errorf("%s is %q, want active", k, st[k])
		}
	}

	// a second incremental build from that result changes nothing
	writeT(t, root, "README.md", "parcels, third edition\n")
	head3 := commitAllT(t, root, "readme again")
	in2 := buildIn(root, head3, t.TempDir(), &factsBackend{})
	in2.Base = &Base{CodeSha: head2, Files: built.Files}
	again, err := BuildSnapshot(t.Context(), in2)
	if err != nil {
		t.Fatal(err)
	}
	g2 := decodeT(t, again.Files)
	if a, b := strings.Join(structuralRowsOf(got, ""), "\n"), strings.Join(structuralRowsOf(g2, ""), "\n"); a != b {
		t.Errorf("the second incremental build changed the structural rows:\n%s\n--\n%s", a, b)
	}
	st2 := statusOfNodes(g2)
	for k, v := range st {
		if st2[k] != v {
			t.Errorf("the second build changed %s: %s -> %s", k, v, st2[k])
		}
	}
}

const (
	r3gOrders          = "src/orders/orders.service.ts"
	r3gReports         = "src/reports/reports.service.ts"
	r3gOrdersInjecting = "import { Injectable } from '@nestjs/common'\nimport { PaymentClient } from '../payments/payment.client'\n@Injectable()\nexport class OrdersService {\n  constructor(private readonly payments: PaymentClient) {}\n}\n"
	r3gOrdersPlain     = "import { Injectable } from '@nestjs/common'\n@Injectable()\nexport class OrdersService {\n  total() { return 1 }\n}\n"
)

func r3gInjectsRepo(t *testing.T) (*scanEnv, Env, *answerBackend) {
	t.Helper()
	e := newScanRepoT(t, map[string]string{
		r3gOrders:                        r3gOrdersInjecting,
		"src/payments/payment.client.ts": "import { Injectable } from '@nestjs/common'\n@Injectable()\nexport class PaymentClient { pay() { return 1 } }\n",
		r3gReports:                       "import { Injectable } from '@nestjs/common'\nimport { Mailer } from '../mail/mailer'\n@Injectable()\nexport class ReportsService {\n  constructor(private readonly mailer: Mailer) {}\n}\n",
		"src/mail/mailer.ts":             "import { Injectable } from '@nestjs/common'\n@Injectable()\nexport class Mailer { send() { return 1 } }\n",
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	return e, Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}, b
}

// edgeState says whether the edge ending in the given pair is active and how many live structural rows it has
// at which path.
func edgeState(t *testing.T, e *scanEnv, fromSuffix, edgeType string) (active bool, livePaths []string) {
	t.Helper()
	es, err := e.s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		if ed.EdgeType != edgeType || !strings.Contains(ed.FromNodeKey, fromSuffix) {
			continue
		}
		active = ed.Active
		rows, err := e.s.ListEvidenceByEdge(ed.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ExtractorID == "chronicle-structural" && (r.EvidenceStatus == "valid" || r.EvidenceStatus == "revalidated") {
				livePaths = append(livePaths, r.FilePath)
			}
		}
		return active, livePaths
	}
	t.Fatalf("no %s edge from %s", edgeType, fromSuffix)
	return
}

// Round 3g, item 73b: the legacy rows are the only rows of an edge the file no longer states. After ONE sweep the
// edge is inactive; the injection another class still states stays active on a live row at the real path.
func TestEvidencePathRepair_SweepRetiresWhatOnlyTheLegacyRowsBackedAndTheReadingDoesNotState(t *testing.T) {
	e, env, _ := r3gInjectsRepo(t)
	if a, _ := edgeState(t, e, "orders-service", "INJECTS"); !a {
		t.Fatal("setup: the orders injection is not active")
	}
	extensionless(t, e, r3gOrders)
	extensionless(t, e, r3gReports)
	writeT(t, e.root, r3gOrders, r3gOrdersPlain)
	commitAllT(t, e.root, "orders stops injecting")
	sweepOnce(t, e, env, "d")
	if a, live := edgeState(t, e, "orders-service", "INJECTS"); a {
		t.Errorf("the INJECTS edge of the class that no longer injects is active (live rows at %v)", live)
	}
	a, live := edgeState(t, e, "reports-service", "INJECTS")
	if !a {
		t.Errorf("the injection the file still states was retired")
	}
	if len(live) == 0 {
		t.Errorf("the still-stated injection has no live row")
	}
	for _, p := range live {
		if p != r3gReports {
			t.Errorf("a live row of the still-stated injection stands at %s, want %s", p, r3gReports)
		}
	}
	before := len(e.g.Ledger().Rows())
	sweepOnce(t, e, env, "d")
	if a, _ := edgeState(t, e, "reports-service", "INJECTS"); !a || len(e.g.Ledger().Rows()) != before {
		t.Errorf("a second sweep changed something (ledger %d -> %d)", before, len(e.g.Ledger().Rows()))
	}
}

// Round 3g, item 73a: a live-db scan --full with legacy rows only and the file's hash current. The file states
// GET only; after ONE run GET stands on live rows at the real path and POST is retired.
func TestEvidencePathRepair_FullScanReadsTheFileWhoseHashIsCurrent(t *testing.T) {
	e, env, b := epRepo(t)
	const file = "src/parcels/parcels.controller.ts"
	get := "contract:endpoint:d:get:/parcels/list"
	post := "contract:endpoint:d:post:/parcels/make"
	writeT(t, e.root, file, epCtrlGet)
	commitAllT(t, e.root, "drop post")
	sweepOnce(t, e, env, "d") // the hash is current for the GET-only content, POST is retired
	if s := r3dNodes(t, e); s[get] != "active" || s[post] == "active" {
		t.Fatalf("setup: %s %s", s[get], s[post])
	}
	extensionless(t, e, file)
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	s := r3dNodes(t, e)
	if s[get] != "active" {
		t.Errorf("GET /parcels/list is %q after one scan --full, want active", s[get])
	}
	if s[post] == "active" {
		t.Errorf("POST /parcels/make is active though the file does not state it")
	}
	if n := liveRowsAt(t, e, file); n == 0 {
		t.Errorf("no live structural row at the real path")
	}
	if n := liveRowsAt(t, e, strings.TrimSuffix(file, ".ts")); n != 0 {
		t.Errorf("%d live rows at the extension-less path", n)
	}
}

// Round 3g, item 73a/c: scan --full as the FIRST run on a narrowed graph: the file is excluded (no hash, no
// coverage), its rows stand at the extension-less path. One run leaves its nodes stale.
func TestEvidencePathRepair_FirstFullScanOfNarrowedGraphRetiresTheExcludedFile(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"src/legacy/old.controller.ts":      epLegacy,
		"src/parcels/parcels.controller.ts": epCtrlGet,
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "manifest")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	sweepOnce(t, e, env, "d") // a structural-only graph, as a restored snapshot of one holds
	const file = "src/legacy/old.controller.ts"
	if len(activeKeysMentioning(t, e, "legacy")) == 0 {
		t.Fatal("setup: nothing active for the legacy file")
	}
	extensionless(t, e, file)
	if err := e.s.DeleteCoverageFiles("d", []string{file}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteStructuralHash("d", file); err != nil {
		t.Fatal(err)
	}
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/parcels/**\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "narrow")
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, &answerBackend{answers: map[string]string{}})); err != nil {
		t.Fatal(err)
	}
	if got := activeKeysMentioning(t, e, "legacy"); len(got) != 0 {
		t.Errorf("one scan --full left the excluded file's nodes active: %v", got)
	}
}

const (
	r3gGone       = "src/gone.service.ts"
	r3gGoneSource = "import { Injectable } from '@nestjs/common'\nimport { Mailer } from './mail/mailer'\nimport { Clock } from './clock'\n@Injectable()\nexport class GoneService {\n  constructor(private readonly mailer: Mailer, private readonly clock: Clock) {}\n}\n"
	r3gKeeper     = "src/keeper.service.ts"
)

func r3gGoneFiles() map[string]string {
	return map[string]string{
		r3gGone:               r3gGoneSource,
		"src/mail/mailer.ts":  "import { Injectable } from '@nestjs/common'\n@Injectable()\nexport class Mailer { send() { return 1 } }\n",
		"src/clock.ts":        "import { Injectable } from '@nestjs/common'\n@Injectable()\nexport class Clock { now() { return 1 } }\n",
		r3gKeeper:             "import { Injectable } from '@nestjs/common'\nimport { Clock } from './clock'\n@Injectable()\nexport class KeeperService {\n  constructor(private readonly clock: Clock) {}\n}\n",
		"src/other/other.ts":  "export const other = 1;\n",
		"README.md":           "gone\n",
		".depbot/.gitkeep":    "",
		"src/other/other2.ts": "export const other2 = 2;\n",
	}
}

func edgeBetween(t *testing.T, e *scanEnv, from, to string) (store.EdgeRow, bool) {
	t.Helper()
	es, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "INJECTS"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range es {
		if strings.HasSuffix(ed.FromNodeKey, from) && strings.HasSuffix(ed.ToNodeKey, to) {
			return ed, true
		}
	}
	return store.EdgeRow{}, false
}

func nodeStatus(t *testing.T, e *scanEnv, suffix string) string {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Layer: "code"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		if strings.HasSuffix(n.NodeKey, suffix) {
			return n.Status
		}
	}
	return "absent"
}

// r3gDeletedBeforeSnapshot builds a graph in which src/gone.service.ts was read (structural rows, one model row)
// and the commit no longer carries it, and no coverage row, hash or reading of it is left: a snapshot restored
// from a commit after the file's deletion. The edge KeeperService -> Clock has a row of the deleted file beside the live one of the carried file.
func r3gDeletedBeforeSnapshot(t *testing.T) (*scanEnv, Env, *answerBackend) {
	t.Helper()
	e := newScanRepoT(t, r3gGoneFiles(), false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [nestjs]\n")
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	mailer, ok := edgeBetween(t, e, "gone-service", "mail/mailer")
	if !ok || !mailer.Active {
		t.Fatalf("setup: the GoneService -> Mailer injection is not active (%v)", ok)
	}
	if _, err := e.s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: mailer.EdgeID, SourceKind: "file", FilePath: r3gGone,
		LineStart: 5, ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.9, EvidencePolarity: "positive"}); err != nil {
		t.Fatal(err)
	}
	// the deleted file's model row also stands on an edge a file the commit carries states: it stays
	keeperClock, ok := edgeBetween(t, e, "keeper-service", "src/clock")
	if !ok || !keeperClock.Active {
		t.Fatalf("setup: the KeeperService -> Clock injection is not active (%v)", ok)
	}
	if _, err := e.s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: keeperClock.EdgeID, SourceKind: "file", FilePath: r3gGone,
		LineStart: 6, ExtractorID: "chronicle-scan", ExtractorVersion: "1", Confidence: 0.9, EvidencePolarity: "positive"}); err != nil {
		t.Fatal(err)
	}
	gitT(t, e.root, "rm", "-q", r3gGone)
	gitT(t, e.root, "commit", "-q", "-m", "delete gone")
	if err := e.s.DeleteCoverageFiles("d", []string{r3gGone}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteStructuralHash("d", r3gGone); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteStructuralExtraction("d", r3gGone); err != nil {
		t.Fatal(err)
	}
	return e, Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}, b
}

// goneEvents counts the journal events written for evidence rows of the deleted file.
func goneEvents(t *testing.T, e *scanEnv) int {
	t.Helper()
	var n int
	if err := e.s.QueryRowScan(`SELECT COUNT(*) FROM graph_changelog WHERE entity_type = 'evidence'
		AND entity_key IN (SELECT evidence_uid FROM graph_evidence WHERE file_path = '`+r3gGone+`')`, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func r3gAssertGoneRetired(t *testing.T, e *scanEnv, flow string) {
	t.Helper()
	if ed, _ := edgeBetween(t, e, "gone-service", "mail/mailer"); ed.Active {
		t.Errorf("%s: the injection only the deleted file stated is still active", flow)
	}
	if st := nodeStatus(t, e, "src/gone-service"); st == "active" {
		t.Errorf("%s: the node of the deleted file is still active", flow)
	}
	if ed, ok := edgeBetween(t, e, "keeper-service", "src/clock"); !ok || !ed.Active {
		t.Errorf("%s: the injection of a file the commit still carries was lost", flow)
	}
	if n := activeStructuralRowsAt(t, e, r3gGone); n != 0 {
		t.Errorf("%s: %d structural rows of the deleted file are still live", flow, n)
	}
}

func activeStructuralRowsAt(t *testing.T, e *scanEnv, path string) int {
	t.Helper()
	var n int
	if err := e.s.QueryRowScan(`SELECT COUNT(*) FROM graph_evidence WHERE file_path = '`+path+`'
		AND extractor_id IN ('chronicle-structural','chronicle-scan','chronicle-ast') AND evidence_status IN ('valid','revalidated')`, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Round 3g, item 80: a live code-reader row on a path the commit does not carry and no coverage row names is a
// deleted file. After ONE sweep the edge only it backed is inactive and the node retired; the edge another live
// reader backs stays; the second sweep reports no deleted file and writes nothing.
func TestSweepRetiresRowsOfAFileDeletedBeforeTheSnapshot(t *testing.T) {
	e, env, _ := r3gDeletedBeforeSnapshot(t)
	if n := activeStructuralRowsAt(t, e, r3gGone); n == 0 {
		t.Fatal("setup: the deleted file has no live code-reader row")
	}
	deleted, _ := sweepOnce(t, e, env, "d")
	if deleted == 0 {
		t.Errorf("the first sweep reports no deleted file")
	}
	r3gAssertGoneRetired(t, e, "sweep")
	before := goneEvents(t, e)
	if before == 0 {
		t.Errorf("the first sweep wrote no journal event for the deleted file's rows")
	}
	if deleted2, _ := sweepOnce(t, e, env, "d"); deleted2 != 0 {
		t.Errorf("the second sweep reports %d deleted files", deleted2)
	}
	if after := goneEvents(t, e); after != before {
		t.Errorf("the second sweep wrote %d journal events for the deleted file's rows", after-before)
	}
}

func TestFullScanRetiresRowsOfAFileDeletedBeforeTheSnapshot(t *testing.T) {
	e, _, b := r3gDeletedBeforeSnapshot(t)
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	r3gAssertGoneRetired(t, e, "scan --full")
	before := goneEvents(t, e)
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	r3gAssertGoneRetired(t, e, "second scan --full")
	if after := goneEvents(t, e); after != before {
		t.Errorf("the second scan --full wrote %d journal events for the deleted file's rows", after-before)
	}
}

func TestIncrementalBuildRetiresRowsOfAFileDeletedBeforeTheSnapshot(t *testing.T) {
	files := r3gGoneFiles()
	files["package.json"] = `{"name":"gone","dependencies":{"@nestjs/common":"10.0.0"}}`
	root, head1 := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	base := decodeT(t, first.Files)
	// the file is deleted by the commit the snapshot is taken at; its coverage went, its rows did not
	gitT(t, root, "rm", "-q", r3gGone)
	gitT(t, root, "commit", "-q", "-m", "delete gone")
	head2 := gitT(t, root, "rev-parse", "HEAD")
	var cov []snapshot.Coverage
	for _, c := range base.Coverage {
		if c.Path != r3gGone {
			cov = append(cov, c)
		}
	}
	base.Coverage = cov
	for i := range base.Edges {
		ed := &base.Edges[i]
		if strings.HasSuffix(ed.ID, "src/clock:INJECTS") && strings.Contains(ed.From, "keeper-service") {
			ed.Evidence = append(ed.Evidence, snapshot.Evidence{ID: "gone-1", Source: "file", File: r3gGone, Extractor: "chronicle-scan",
				ExtractorVersion: "1", Polarity: "positive", Status: "valid", Confidence: 0.9})
		}
	}
	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, base); err != nil {
		t.Fatal(err)
	}
	baseFiles := first.Files
	baseFiles.Graph = buf.Bytes()

	writeT(t, root, "README.md", "gone, second edition\n")
	head3 := commitAllT(t, root, "readme only")
	in := buildIn(root, head3, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: head2, Files: baseFiles}
	built, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !built.Incremental {
		t.Fatal("the build was not incremental")
	}
	check := func(got *snapshot.Snapshot, label string) {
		t.Helper()
		active := map[string]bool{}
		for _, ed := range got.Edges {
			active[ed.ID] = ed.Active
		}
		var mailer, keeper string
		for id := range active {
			switch {
			case strings.Contains(id, "gone-service->") && strings.Contains(id, "mail/mailer"):
				mailer = id
			case strings.Contains(id, "keeper-service->") && strings.Contains(id, "src/clock"):
				keeper = id
			}
		}
		if mailer == "" || active[mailer] {
			t.Errorf("%s: the injection only the deleted file stated is %q active=%v", label, mailer, active[mailer])
		}
		if keeper == "" || !active[keeper] {
			t.Errorf("%s: the injection of a carried file is %q active=%v", label, keeper, active[keeper])
		}
		for _, n := range got.Nodes {
			if strings.HasSuffix(n.ID, "src/gone-service") && n.Status == "active" {
				t.Errorf("%s: the node of the deleted file is still active", label)
			}
		}
	}
	check(decodeT(t, built.Files), "incremental build")

	// a second incremental build from that result finds nothing more
	writeT(t, root, "README.md", "gone, third edition\n")
	head4 := commitAllT(t, root, "readme again")
	in2 := buildIn(root, head4, t.TempDir(), &factsBackend{})
	in2.Base = &Base{CodeSha: head3, Files: built.Files}
	again, err := BuildSnapshot(t.Context(), in2)
	if err != nil {
		t.Fatal(err)
	}
	check(decodeT(t, again.Files), "second incremental build")
}

func TestFullScanRetiresUncoveredRowsAlreadyStaledByAnotherDomain(t *testing.T) {
	e, _, b := r3gDeletedBeforeSnapshot(t)
	// File invalidation is global, but each domain retires its own facts.
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles([]string{r3gGone}); err != nil {
		t.Fatal(err)
	}
	if _, err := FullScan(t.Context(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	r3gAssertGoneRetired(t, e, "second domain")
}

func TestFullScanRetiresDeletedFileDespiteStagedAddition(t *testing.T) {
	e, _, b := r3gDeletedBeforeSnapshot(t)
	writeT(t, e.root, r3gGone, r3gGoneSource)
	gitT(t, e.root, "add", r3gGone)
	if _, err := FullScan(t.Context(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	r3gAssertGoneRetired(t, e, "staged addition")
}

func TestSweepRetiresUncoveredRowsAlreadyStaledByAnotherDomain(t *testing.T) {
	e, env, _ := r3gDeletedBeforeSnapshot(t)
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles([]string{r3gGone}); err != nil {
		t.Fatal(err)
	}
	sweepOnce(t, e, env, "d")
	r3gAssertGoneRetired(t, e, "second domain sweep")
}

func TestSweepClosesStructuralEvidenceWithoutCoverageBeforeRebuild(t *testing.T) {
	e, env, _ := r3gDeletedBeforeSnapshot(t)
	keeper, _ := edgeBetween(t, e, "keeper-service", "src/clock")
	if _, err := e.s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: keeper.EdgeID, SourceKind: "ast", FilePath: r3gGone, LineStart: 7, ExtractorID: "chronicle-structural", ExtractorVersion: "1", Confidence: 0.9, EvidencePolarity: "positive"}); err != nil {
		t.Fatal(err)
	}
	head := gitT(t, e.root, "rev-parse", "HEAD")
	if _, _, _, err := env.VerifyPhase(e.g, "d", head, head, true); err != nil {
		t.Fatal(err)
	}
	r3gAssertGoneRetired(t, e, "verification without structural backlog")
}
