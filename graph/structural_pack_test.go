package graph

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/store"
)

// srOldPackRows writes what an earlier pack stated for one file, through the
// resolver the phase itself uses, stamped with version "1" on the revision at head.
func srOldPackRows(t *testing.T, g *Graph, s *store.Store, f *srFiles, head, file, source string) {
	t.Helper()
	revID, err := g.structuralRevisionAt(srDomain, head)
	if err != nil {
		t.Fatal(err)
	}
	r := structural.ExtractFile(file, []byte(source), []string{"nestjs"})
	if _, err := s.SaveStructuralExtraction(revID, srDomain, file, "extracted", r.FromType, r.FactsJSON, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractionsWithOptions(srDomain, revID, ResolveOptions{
		Deterministic: true, ExtractorID: structural.ExtractorID, ExtractorVersion: "1",
		ExtractionRole: store.StructuralExtractionRole, DerivedPasses: &structuralDerivedPasses,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: file,
		ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "blob"}); err != nil {
		t.Fatal(err)
	}
}

// A restored graph has coverage rows on the old pack and no content records:
// the backlog is read off the coverage row too (item 11).
func TestStructuralBacklogCountsCoverageOnAnOldPackAfterRestore(t *testing.T) {
	g, s, f := srSetup(t)
	pack := rules.PackVersion
	for _, p := range []string{srController, srService, "src/old.ts", "src/current.ts", "src/both.ts"} {
		version := "1"
		if p == "src/current.ts" {
			version = pack
		}
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: p,
			ExtractorID: structural.ExtractorID, ExtractorVersion: version, Status: "extracted", BlobSHA: "b"}); err != nil {
			t.Fatal(err)
		}
	}
	// A model coverage row of the same file proves nothing about the structural pack.
	_ = s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: "src/model-only.ts", ExtractorID: "chronicle-scan", ExtractorVersion: "fact-schema@3", Status: "model_facts"})
	// A file with a content record on the current pack is not owed, whatever its coverage says.
	if err := s.SetStructuralHash(srDomain, "src/both.ts", "h", pack, 1); err != nil {
		t.Fatal(err)
	}
	// A content record on an older pack counts once, as the older of the two.
	if err := s.SetStructuralHash(srDomain, "src/old.ts", "h", "0", 1); err != nil {
		t.Fatal(err)
	}
	files, err := s.FilesWithStructuralHashNotOnPack(srDomain, pack, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"src/old.ts", srController, srService}
	if len(files) != len(want) {
		t.Fatalf("backlog = %v, want %v (oldest pack first)", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("backlog = %v, want %v", files, want)
		}
	}
	if n, _ := s.CountStructuralHashesNotOnPack(srDomain, pack); n != 3 {
		t.Fatalf("count = %d, want 3", n)
	}

	// The phase drains it from the coverage rows alone and ends complete.
	f.content["src/old.ts"] = "export const a = 1;\n"
	res := srRun(t, g, srInput(f, "head-1"))
	if !res.Complete || res.Backlog != 0 || res.Processed < 2 {
		t.Fatalf("drain: %+v", res)
	}
	if n, _ := s.CountStructuralHashesNotOnPack(srDomain, pack); n != 0 {
		t.Fatalf("backlog after the drain = %d", n)
	}
}

func TestStructuralBacklogBatchDefersCoverageFilesAndCountsThemOnce(t *testing.T) {
	g, s, f := srSetup(t)
	for _, p := range []string{srController, srService} {
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: p,
			ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
			t.Fatal(err)
		}
	}
	in := srInput(f, "head-1")
	in.BacklogBatch = 1
	res := srRun(t, g, in)
	if res.Processed != 1 || res.Backlog != 1 || res.Complete {
		t.Fatalf("first batch: %+v, want 1 processed and exactly 1 still owed", res)
	}
}

// The backlog drained at the commit that wrote the old-pack rows reuses their
// revision; a row of the old pack the new reading does not restate must not be
// kept because of that revision (item 12).
func TestStructuralKeepDoesNotKeepAnOldPackRowByItsRevision(t *testing.T) {
	g, s, f := srSetup(t)
	srOldPackRows(t, g, s, f, "head-1", srController, srControllerTwoRoutes)
	if e := srEdge(t, s, srPostEdge); !e.Active {
		t.Fatal("the old pack's POST route is not in the graph")
	}
	// The file at this commit declares one route; its content record says the old pack looked at it.
	f.content[srController] = srControllerOneRoute
	if err := s.SetStructuralHash(srDomain, srController, "stale", "1", 1); err != nil {
		t.Fatal(err)
	}
	res := srRun(t, g, srInput(f, "head-1"))
	if !res.Complete || res.Processed != 1 {
		t.Fatalf("drain: %+v", res)
	}
	for _, e := range srEdgeEvidence(t, s, srPostEdge) {
		if e.ExtractorID == structural.ExtractorID && e.EvidenceStatus != "superseded" {
			t.Errorf("old-pack evidence %d of the removed route is %q, want superseded", e.EvidenceID, e.EvidenceStatus)
		}
	}
	if e := srEdge(t, s, srPostEdge); e.Active {
		t.Error("the removed route stays active: the old pack's rows were kept by their revision")
	}
	if e := srEdge(t, s, srGetEdge); !e.Active {
		t.Error("the restated route went inactive")
	}
}

// Item 14: a refresh re-judges the parser's producer rows of the files it reads
// under the current pack, and only those.
func TestStructuralRefreshRejudgesLegacyParserProducerRows(t *testing.T) {
	g, s, f := srSetup(t)
	const live, spec = "src/notify.service.ts", "src/legacy.spec.ts"
	f.content[live] = "import { Kafka } from 'kafkajs';\nexport class Notify { constructor(private bus: Bus) {} send() { this.bus.publish('orders.created', 1); } }\n"
	f.content[spec] = "import { Kafka } from 'kafkajs';\nexport class T { go() { this.bus.publish('orders.created', 1); } }\n"
	// What an earlier full scan stored: parser rows (origin ast) and one model row.
	facts := func(topics ...string) string {
		out := "["
		for i, topic := range topics {
			if i > 0 {
				out += ","
			}
			origin := `,"origin":"ast"`
			if topic == "model-topic" {
				origin = ""
			}
			out += `{"kind":"produces","to":"` + topic + `","transport":"kafka","from_type":"provider"` + origin + `}`
		}
		return out + "]"
	}
	g.SaveFileExtraction(1, srDomain, live, "extracted", "provider", facts("orders.created", "ghost-topic", "model-topic"), "")
	if _, err := g.ResolveExtractions(srDomain, 1); err != nil {
		t.Fatal(err)
	}
	// Rows from before the test-path ruling: the resolve no longer writes a producer of a test file, whoever
	// states it, so they are stored as they stood (the parser's, the corroborated one, the model's).
	seedLegacyProducerRow(t, g, s, spec, "test-topic", legacyASTExtractorID, "")
	seedLegacyProducerRow(t, g, s, spec, "model-test-topic", legacyModelExtractorID, "")
	statusOf := func(topic string) (live, other int) {
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
		for _, e := range edges {
			if e.ToNodeKey != "contract:topic:"+srDomain+":"+topic {
				continue
			}
			evs, _ := s.ListEvidenceByEdge(e.EdgeID)
			for _, ev := range evs {
				if ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated" {
					live++
				} else {
					other++
				}
			}
		}
		return
	}
	for _, topic := range []string{"orders-created", "ghost-topic", "model-topic", "test-topic", "model-test-topic"} {
		if l, _ := statusOf(topic); l == 0 {
			t.Fatalf("seed: topic %s has no live row", topic)
		}
	}
	res := srRun(t, g, srInput(f, "head-1", live, spec))
	if res.Failed != nil {
		t.Fatalf("failed: %v", res.Failed)
	}
	if l, _ := statusOf("orders-created"); l == 0 {
		t.Error("a topic the current reading restates lost its parser row")
	}
	if l, _ := statusOf("model-topic"); l == 0 {
		t.Error("a model (chronicle-scan) row was judged by the structural phase")
	}
	if l, o := statusOf("ghost-topic"); l != 0 || o == 0 {
		t.Errorf("ghost-topic: live=%d other=%d, want superseded (the reading has no such producer call)", l, o)
	}
	if l, o := statusOf("test-topic"); l != 0 || o == 0 {
		t.Errorf("test-topic: live=%d other=%d, want superseded (test path)", l, o)
	}
	if l, o := statusOf("model-test-topic"); l != 0 || o == 0 {
		t.Errorf("model-test-topic: live=%d other=%d, want superseded (a producer of a test file is no architecture whoever states it)", l, o)
	}
	// and the topics nothing stands behind any more leave with their rows
	for _, topic := range []string{"ghost-topic", "test-topic", "model-test-topic"} {
		nodes, _ := s.ListNodes(store.NodeFilter{NodeType: "topic"})
		for _, n := range nodes {
			if n.NodeKey == "contract:topic:"+srDomain+":"+topic && n.Status == "active" {
				t.Errorf("%s is still active with no evidenced edge", topic)
			}
		}
	}
	wantLedger(t, g, CodeProducerNotRestated, OutcomeDropped, live)
	wantLedger(t, g, CodeProducerTestPath, OutcomeDropped, spec)
}

// The structural phase treats a file of a skipped directory as gone: no read, no
// extraction, and the rows an earlier pack wrote for it are superseded (the plain
// refresh path; a sweep reaches the same hunk).
func TestStructuralRefreshTreatsASkippedDirectoryFileAsGone(t *testing.T) {
	g, s, f := srSetup(t)
	const history = "src/.history/billing.controller_2025.ts"
	srOldPackRows(t, g, s, f, "head-1", history, srControllerTwoRoutes)
	seeded, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if len(seeded) != 2 || !seeded[0].Active {
		t.Fatalf("seed edges: %+v", seeded)
	}
	edgeKey := seeded[0].EdgeKey
	// f has no content for the file: reading it would be an Unread, not an answer.
	res := srRun(t, g, srInput(f, "head-1", history))
	if f.reads[history] != 0 || len(res.Unread) != 0 || len(res.Failed) != 0 {
		t.Fatalf("the skipped file was read: reads=%d %+v", f.reads[history], res)
	}
	if res.Superseded == 0 {
		t.Errorf("nothing superseded: %+v", res)
	}
	if e, _ := s.GetEdgeByKey(edgeKey); e.Active {
		t.Error("the history copy's route is still active")
	}
	if n, _ := s.CountStructuralHashesNotOnPack(srDomain, rules.PackVersion); n != 0 {
		t.Errorf("the gone file still owes a reading: backlog %d", n)
	}
}

func TestStructuralBacklogDropsCoverageOfMissingCommitFile(t *testing.T) {
	g, s, f := srSetup(t)
	const gone = "src/old-parcel.ts"
	if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: gone,
		ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted"}); err != nil {
		t.Fatal(err)
	}
	in := srInput(f, "head-1")
	in.BlobOf = func(string) (string, bool) { return "", false }
	res := srRun(t, g, in)
	// A later pass of the resolve may open the path through the reader; what
	// matters is that it is not a target: no unread, no failure, no backlog.
	if !res.Complete || res.Backlog != 0 || len(res.Unread) != 0 || len(res.Failed) != 0 {
		t.Fatalf("missing file was retried: %+v, reads %v", res, f.reads)
	}
	rows, err := s.ListCoverage(srDomain)
	if err != nil || len(rows) != 0 {
		t.Fatalf("coverage: %+v, %v", rows, err)
	}
}

func TestStructuralBacklogSurvivesResolveError(t *testing.T) {
	g, s, f := srSetup(t)
	if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: srController,
		ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted"}); err != nil {
		t.Fatal(err)
	}
	in := srInput(f, "head-1")
	orig := structuralResolveFn
	t.Cleanup(func() { structuralResolveFn = orig })
	resolveError := errors.New("injected resolve failure")
	structuralResolveFn = func(*Graph, string, int64, ResolveOptions) (*ResolveExtractionsResult, error) {
		return nil, resolveError
	}
	if _, err := g.StructuralRefresh(in); !errors.Is(err, resolveError) {
		t.Fatalf("expected resolve failure, got %v", err)
	}
	structuralResolveFn = orig
	coverage, err := s.ListCoverage(srDomain)
	if err != nil || len(coverage) != 1 || coverage[0].ExtractorVersion != "1" {
		t.Errorf("interrupted resolve changed coverage: %+v, %v", coverage, err)
	}
	res := srRun(t, g, in)
	if !res.Complete || res.Processed != 1 || f.reads[srController] < 2 {
		t.Fatalf("previous parse was treated as applied: %+v, reads %v", res, f.reads)
	}
}

// seedLegacyProducerRow stores a producer row of an earlier scan as it stood: an active PUBLISHES_TOPIC edge
// from the file's node to the topic, one positive row of the extractor on the file.
func seedLegacyProducerRow(t *testing.T, g *Graph, s *store.Store, file, topic, extractor, blob string) {
	t.Helper()
	stem := strings.TrimSuffix(file, filepath.Ext(file))
	src := g.ensureNodeID(srDomain, 1, "code:provider:"+srDomain+":"+stem, "Legacy", file)
	toKey := "contract:topic:" + srDomain + ":" + topic
	dst := g.ensureNodeID(srDomain, 1, toKey, topic, "")
	edge, err := s.UpsertEdge(store.EdgeRow{EdgeKey: "code:provider:" + srDomain + ":" + stem + "->" + toKey + ":PUBLISHES_TOPIC",
		FromNodeID: src, ToNodeID: dst, EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: edge, FilePath: file, SourceKind: "file",
		ExtractorID: extractor, BlobSHA: blob, AssertionKind: "text_contains", Assertion: `{"substring":"` + topic + `"}`, Confidence: 0.95}); err != nil {
		t.Fatal(err)
	}
}

func TestStructuralLegacyProducerProofAndRestatement(t *testing.T) {
	for _, tc := range []struct {
		name, topic, origin, source string
		noReading, keep             bool
	}{
		{"corroborated", "parcel.repacked", "ast+llm", "export class Parcel {}", false, true},
		{"restored", "parcel.repacked", "ast", "export class Parcel {}", true, true},
		{"raw-candidate-dropped", "parcel.repacked", "ast", "res.send('parcel.repacked');", false, false},
		{"exact-topic", "parcel.repacked.v1", "ast", "import { Kafka } from 'kafkajs'; producer.publish('parcel.repacked', 1);", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s, f := srSetup(t)
			const file = "src/parcel.ts"
			f.content[file] = tc.source
			const rev = 1
			facts := `[{"kind":"produces","to":"` + tc.topic + `","transport":"kafka","from_type":"provider","origin":"` + tc.origin + `"}]`
			if !tc.noReading {
				if _, err := g.SaveFileExtraction(rev, srDomain, file, "extracted", "provider", facts, ""); err != nil {
					t.Fatal(err)
				}
				if _, err := g.ResolveExtractions(srDomain, rev); err != nil {
					t.Fatal(err)
				}
			} else {
				// A snapshot can restore evidence without restoring scan readings.
				src := g.ensureNodeID(srDomain, rev, "code:provider:"+srDomain+":src/parcel", "Parcel", file)
				toKey := "contract:topic:" + srDomain + ":parcel-repacked"
				dst := g.ensureNodeID(srDomain, rev, toKey, tc.topic, "")
				edge, err := s.UpsertEdge(store.EdgeRow{EdgeKey: "code:provider:" + srDomain + ":src/parcel->" + toKey + ":PUBLISHES_TOPIC",
					FromNodeID: src, ToNodeID: dst, EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: edge, FilePath: file, SourceKind: "file",
					ExtractorID: legacyASTExtractorID, AssertionKind: "text_contains", Assertion: `{"substring":"parcel.repacked"}`, Confidence: 0.95}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.LiveEdgeEvidenceOfFile(file, legacyASTExtractorID, "PUBLISHES_TOPIC")
			if err != nil || len(before) != 1 {
				t.Fatalf("legacy seed rows: %+v, %v", before, err)
			}
			srRun(t, g, srInput(f, "head-1", file))
			after, err := s.LiveEdgeEvidenceOfFile(file, legacyASTExtractorID, "PUBLISHES_TOPIC")
			if err != nil || (len(after) == 1) != tc.keep {
				t.Fatalf("legacy rows after refresh = %+v, want retained %t, %v", after, tc.keep, err)
			}
			if !tc.keep {
				wantLedger(t, g, CodeProducerNotRestated, OutcomeDropped, file)
			}
		})
	}
}

// A sweep owns the file identity repair also when every structural reading is
// current (nothing is parsed, nothing resolves); a refresh does not run it.
func TestStructuralSweepRepairsFileNodesWhenEveryHashIsCurrent(t *testing.T) {
	g, s, f := srSetup(t)
	blobOf := func(p string) (string, bool) {
		if _, ok := f.content[p]; ok {
			return "blob-" + p, true
		}
		return "", false
	}
	in := srInput(f, "head-1", srController, srService)
	in.BlobOf = blobOf
	srRun(t, g, in)
	rev, err := s.LatestStructuralRevision(srDomain)
	if err != nil {
		t.Fatal(err)
	}
	node, err := s.GetNodeByKey(srControllerNode)
	if err != nil {
		t.Fatal(err)
	}
	twin := store.NodeRow{NodeKey: "code:provider:" + srDomain + ":src/billing-controller", Layer: "code", NodeType: "provider",
		DomainKey: srDomain, Name: "billing", FilePath: srController, Status: "active", LastSeenRevisionID: rev.RevisionID, Metadata: "{}"}
	if _, err := s.UpsertNode(twin); err != nil {
		t.Fatal(err)
	}
	twinStatus := func() string {
		n, err := s.GetNodeByKey(twin.NodeKey)
		if err != nil {
			t.Fatal(err)
		}
		return n.Status
	}

	again := srInput(f, "head-1")
	again.BlobOf = blobOf
	res := srRun(t, g, again)
	if res.Processed != 0 || twinStatus() != "active" {
		t.Fatalf("a refresh with current hashes: processed %d, twin %s", res.Processed, twinStatus())
	}
	again.ReconcileFileNodes = true
	res = srRun(t, g, again)
	if res.Processed != 0 {
		t.Fatalf("the sweep parsed %d files, every hash was current", res.Processed)
	}
	if got := twinStatus(); got != "deleted" {
		t.Fatalf("twin after the sweep = %s, want deleted (folded)", got)
	}
	if kept, err := s.GetNodeByKey(srControllerNode); err != nil || kept.NodeID != node.NodeID || kept.Status != "active" {
		t.Fatalf("keeper: %+v, %v", kept, err)
	}
	wantLedger(t, g, CodeFileNodeFold, OutcomeMerged, srController)
}

// A stale structural row of the same file and topic that this run did not keep is no restatement: the
// parser's standing row of that topic is judged not restated (item 36b).
func TestStructuralRejudgeIgnoresAStaleStructuralRowThatIsNotKept(t *testing.T) {
	g, s, f := srSetup(t)
	const file = "src/notify.service.ts"
	f.content[file] = "export class Notify { send() { return 1; } }\n"
	facts := `[{"kind":"produces","to":"orders.created","transport":"kafka","from_type":"provider","origin":"ast"}]`
	if _, err := g.SaveFileExtraction(1, srDomain, file, "extracted", "provider", facts, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions(srDomain, 1); err != nil {
		t.Fatal(err)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if len(edges) != 1 {
		t.Fatalf("seed edges: %+v", edges)
	}
	// the structural phase of an earlier run stated it and it waits for verification
	if _, err := s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: edges[0].EdgeID, FilePath: file, SourceKind: "file",
		ExtractorID: structural.ExtractorID, AssertionKind: "text_contains", Assertion: `{"substring":"orders.created"}`,
		Confidence: 0.95, EvidenceStatus: "stale"}); err != nil {
		t.Fatal(err)
	}
	srRun(t, g, srInput(f, "head-1", file))
	wantLedger(t, g, CodeProducerNotRestated, OutcomeDropped, file)
	rows, err := s.LiveEdgeEvidenceOfFile(file, legacyASTExtractorID, "PUBLISHES_TOPIC")
	if err != nil || len(rows) != 0 {
		t.Errorf("the parser's row of the topic stands: %+v, %v", rows, err)
	}
}

// The reading that ties a standing parser row to a parser-only fact is the one at the row's own blob: a parser
// reading of another blob of the file proves nothing about it, and a model-corroborated reading at its blob
// leaves it alone (item 36a).
func TestStructuralRejudgeLooksOnlyAtTheReadingOfTheRowsBlob(t *testing.T) {
	const file = "src/notify.service.ts"
	reading := func(origin string) string {
		return `[{"kind":"produces","to":"orders.created","transport":"kafka","from_type":"provider","origin":"` + origin + `"}]`
	}
	for _, tc := range []struct {
		name     string
		readings map[string]string // blob -> origin
		dropped  bool
	}{
		{"parser reading at the row's blob", map[string]string{"blobA": "ast"}, true},
		{"parser reading at another blob only", map[string]string{"blobB": "ast"}, false},
		{"parser reading at another blob, corroborated at the row's", map[string]string{"blobB": "ast", "blobA": "ast+llm"}, false},
		{"corroborated at the row's blob", map[string]string{"blobA": "ast+llm"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s, f := srSetup(t)
			f.content[file] = "export class Notify { send() { return 1; } }\n"
			seedLegacyProducerRow(t, g, s, file, "orders.created", legacyASTExtractorID, "blobA")
			for blob, origin := range tc.readings {
				if _, _, err := s.SaveExtractionAt(1, srDomain, file, blob, "extracted", "provider", reading(origin), "", "", "", 0); err != nil {
					t.Fatal(err)
				}
			}
			srRun(t, g, srInput(f, "head-1", file))
			rows, err := s.LiveEdgeEvidenceOfFile(file, legacyASTExtractorID, "PUBLISHES_TOPIC")
			if err != nil || (len(rows) == 0) != tc.dropped {
				t.Fatalf("rows after the run = %+v (%v), want dropped = %t", rows, err, tc.dropped)
			}
			if got := len(ledgerRowsOf(g, CodeProducerNotRestated)) == 1; got != tc.dropped {
				t.Errorf("%s ledger rows = %d, want one = %t", CodeProducerNotRestated, len(ledgerRowsOf(g, CodeProducerNotRestated)), tc.dropped)
			}
		})
	}
}
