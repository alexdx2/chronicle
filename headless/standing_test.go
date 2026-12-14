package headless

import (
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// rereadPub reads src/pub.ts once with an answer that states the topic, then
// commits an unrelated file and reads src/pub.ts again, unchanged, with an
// answer that states nothing.
func rereadPub(t *testing.T, e *runEnv, second func(in *RunInput)) *RunResult {
	t.Helper()
	stated := `{"status":"extracted","from_type":"provider","facts":[{"kind":"produces","to":"orders-v2","transport":"kafka","line":3}]}`
	b := &answerBackend{answers: map[string]string{"src/pub.ts": stated}}
	write(t, e.root, "src/pub.ts", "import { Kafka } from 'kafkajs'\nconst producer = new Kafka({ brokers: [] }).producer()\nproducer.send({ topic: 'orders-v2', messages: [] })\n")
	commitAll(t, e.root, "pub")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/pub.ts")); err != nil {
		t.Fatal(err)
	}
	if found, active, n := topicState(t, e, "orders-v2"); !found || !active || n != 1 {
		t.Fatalf("setup: found=%v active=%v edges=%d", found, active, n)
	}
	write(t, e.root, "src/other.ts", "export const o = 1\n")
	commitAll(t, e.root, "other")
	e.newHead(t)
	b.set("src/pub.ts", producesAnswer(""))
	in := e.input(b, "src/pub.ts")
	if second != nil {
		second(&in)
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A reading that leaves out what the unchanged code still says is not a
// statement that it is gone: the same instructions read the same text, and
// the earlier reading's row is borne out by the file as it is now.
func TestRun_RereadOfUnchangedCodeKeepsWhatTheAnswerOmits(t *testing.T) {
	e := newRunEnv(t)
	res := rereadPub(t, e, nil)
	if _, active, n := topicState(t, e, "orders-v2"); !active || n != 1 {
		t.Errorf("topic active=%v edges=%d after an empty re-read of unchanged code, want active with 1 edge", active, n)
	}
	if res.Retired.Edges != 0 || res.Retired.Nodes != 0 {
		t.Errorf("retired = %+v, want nothing", res.Retired)
	}
	if res.Standing == 0 {
		t.Errorf("standing rows = 0, want the earlier reading's rows counted")
	}
}

// New instructions ask a different question: what the new reading does not
// state is withdrawn, whatever the file still holds.
func TestRun_RereadWithNewInstructionsWithdrawsWhatTheAnswerOmits(t *testing.T) {
	e := newRunEnv(t)
	res := rereadPub(t, e, func(in *RunInput) { in.VersionSuffix = "+next" })
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Errorf("topic active=%v edges=%d after a re-read under new instructions, want retired", active, n)
	}
	if res.Standing != 0 {
		t.Errorf("standing rows = %d, want 0 under new instructions", res.Standing)
	}
	if _, err := e.g.RefreshFromDiff("d", e.head, []string{"src/pub.ts"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Errorf("sweep undid the new reading: topic active=%v edges=%d", active, n)
	}
}

// An undecided check of a retired WS exposure used to put the contract back
// in the MR diff. Leaving its row stale also asks for a new reading on every
// sweep, even though a successful reading already withdrew it.
func TestRun_WithdrawnExposureStaysOutOfRefresh(t *testing.T) {
	e := newRunEnv(t)
	const file = "src/ws.ts"
	const stated = `{"status":"extracted","from_type":"controller","facts":[{"kind":"endpoint","method":"WS","target":"/order.update"}]}`
	b := &answerBackend{answers: map[string]string{file: stated}}
	write(t, e.root, file, "router.get('/health', handler)\nexport const message = 'order.update'\n")
	commitAll(t, e.root, "message")
	read := func(answer string) {
		t.Helper()
		e.newHead(t)
		b.set(file, answer)
		if _, err := Run(context.Background(), e.input(b, file)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		edges, err := e.g.Store().ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
		if err != nil || len(edges) != 1 || edges[0].Active != want {
			t.Fatalf("want one exposure with active=%v, got %+v, %v", want, edges, err)
		}
	}
	read(stated)
	check(true)
	write(t, e.root, "src/other.ts", "export const other = 1\n")
	commitAll(t, e.root, "other")
	read(endpointsAnswer())
	check(false)
	for range 2 {
		res, err := e.g.RefreshFromDiff("d", e.head, []string{file}, nil)
		if err != nil {
			t.Fatal(err)
		}
		check(false)
		if len(res.PendingSemantic) != 0 {
			t.Fatalf("successful re-read still pending: %+v", res.Invalidated.AutoVerified)
		}
	}
	if v, err := e.g.VerifyJournal(); err != nil || v.NoJournal || !v.Diff.Clean() {
		t.Fatalf("journal after sweeps: %+v, %v", v, err)
	}
	write(t, e.root, "src/other.ts", "export const other = 2\n")
	commitAll(t, e.root, "restated")
	read(stated)
	check(true)
}

// A change elsewhere in the file leaves the cited line as it was: the earlier
// reading's row still stands although the new answer leaves it out.
func TestRun_RereadOfChangedFileKeepsWhatTheCitedLineStillSays(t *testing.T) {
	e := newRunEnv(t)
	stated := `{"status":"extracted","from_type":"provider","facts":[{"kind":"produces","to":"orders-v2","transport":"kafka","line":3}]}`
	b := &answerBackend{answers: map[string]string{"src/pub.ts": stated}}
	src := "import { Kafka } from 'kafkajs'\nconst producer = new Kafka({ brokers: [] }).producer()\nproducer.send({ topic: 'orders-v2', messages: [] })\n"
	write(t, e.root, "src/pub.ts", src)
	commitAll(t, e.root, "pub")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/pub.ts")); err != nil {
		t.Fatal(err)
	}
	write(t, e.root, "src/pub.ts", src+"export const retries = 3\n")
	commitAll(t, e.root, "retries")
	e.newHead(t)
	b.set("src/pub.ts", producesAnswer(""))
	res, err := Run(context.Background(), e.input(b, "src/pub.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, active, n := topicState(t, e, "orders-v2"); !active || n != 1 {
		t.Errorf("topic active=%v edges=%d, want active with 1 edge", active, n)
	}
	if res.Standing == 0 {
		t.Errorf("standing rows = 0")
	}
}

// A model is named in code in another case than the fact states (an ORM
// client's accessor): the earlier reading's row, which the verifier confirmed
// on that line, stands through a re-read that leaves it out. The same word in
// a comment of an unchanged line does not keep its row.
func TestRun_RereadKeepsAModelTheCodeNamesInAnotherCase(t *testing.T) {
	e := newRunEnv(t)
	stated := `{"status":"extracted","from_type":"provider","facts":[` +
		`{"kind":"uses_model","to":"StepSetting","line":2},` +
		`{"kind":"uses_model","to":"Customer","line":3}]}`
	b := &answerBackend{answers: map[string]string{"src/top.ts": stated}}
	write(t, e.root, "src/top.ts", "import { prisma } from './db'\n"+
		"export const steps = (projectId: string) => prisma.stepSetting.findMany({ where: { projectId } })\n"+
		"/** Every row in the reader's language, with the project's own customer word. */\n"+
		"export const label = 1\n")
	commitAll(t, e.root, "top")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/top.ts")); err != nil {
		t.Fatal(err)
	}
	usesModel := func(name string) int {
		t.Helper()
		edges, err := e.g.Store().ListEdges(store.EdgeFilter{EdgeType: "USES_MODEL"})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ed := range edges {
			if ed.Active && strings.Contains(strings.ToLower(ed.ToNodeKey), name) {
				n++
			}
		}
		return n
	}
	if usesModel("step") != 1 || usesModel("customer") != 1 {
		t.Fatalf("setup: step=%d customer=%d active USES_MODEL edges, want 1 each", usesModel("step"), usesModel("customer"))
	}
	write(t, e.root, "src/other.ts", "export const o = 1\n")
	commitAll(t, e.root, "other")
	e.newHead(t)
	b.set("src/top.ts", producesAnswer(""))
	res, err := Run(context.Background(), e.input(b, "src/top.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if usesModel("step") != 1 {
		t.Errorf("StepSetting edge retired by a re-read that left it out; the code still names it on the cited line")
	}
	if usesModel("customer") != 0 {
		t.Errorf("Customer edge kept on a comment's word")
	}
	if res.Standing == 0 {
		t.Errorf("standing rows = 0")
	}
}

func TestFinishReadings_KeepsImporterDeclaredEntitiesAlive(t *testing.T) {
	e := newRunEnv(t)
	s := e.g.Store()
	rev, err := s.CreateRevision("d", "", e.head, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	const (
		fromKey = "ui:screen:d:orders"
		toKey   = "code:provider:d:orders"
		edgeKey = fromKey + "->" + toKey + ":CALLS_SERVICE"
	)
	var fromID, toID, edgeID int64
	if err := s.WithTx(func(tx *store.Store) error {
		var err error
		fromID, err = tx.UpsertNode(store.NodeRow{
			NodeKey: fromKey, Layer: "ui", NodeType: "screen", DomainKey: "d",
			Name: "orders", FilePath: "src/a.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		toID, err = tx.UpsertNode(store.NodeRow{
			NodeKey: toKey, Layer: "code", NodeType: "provider", DomainKey: "d",
			Name: "orders", FilePath: "src/other.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		edgeID, err = tx.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
			FromNodeKey: fromKey, ToNodeKey: toKey,
			EdgeType: "CALLS_SERVICE", DerivationKind: "hard",
			Active: true, LastSeenRevisionID: rev, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		for _, r := range []store.EvidenceRow{
			{
				TargetKind: "node", NodeID: fromID, SourceKind: "declared",
				FilePath: "src/a.ts", LineStart: 1, ExtractorID: "okeep-surface",
				ExtractorVersion: "1", Confidence: 0.95, EvidenceStatus: "valid",
				EvidencePolarity: "positive", AssertionKind: "decision", Metadata: "{}", ValidFromRevisionID: rev,
			},
			{
				TargetKind: "node", NodeID: fromID, SourceKind: "file",
				FilePath: "src/a.ts", LineStart: 2, ExtractorID: "chronicle-scan",
				ExtractorVersion: "1", Confidence: 0.85, EvidenceStatus: "stale",
				EvidencePolarity: "positive", Metadata: "{}", ValidFromRevisionID: rev,
			},
			{
				TargetKind: "node", NodeID: toID, SourceKind: "file",
				FilePath: "src/other.ts", LineStart: 1, ExtractorID: "chronicle-scan",
				ExtractorVersion: "1", Confidence: 0.85, EvidenceStatus: "valid",
				EvidencePolarity: "positive", Metadata: "{}", ValidFromRevisionID: rev,
			},
			{
				TargetKind: "edge", EdgeID: edgeID, SourceKind: "declared",
				FilePath: "src/a.ts", LineStart: 1, ExtractorID: "okeep-surface",
				ExtractorVersion: "1", Confidence: 0.95, EvidenceStatus: "valid",
				EvidencePolarity: "positive", AssertionKind: "decision", Metadata: "{}", ValidFromRevisionID: rev,
			},
			{
				TargetKind: "edge", EdgeID: edgeID, SourceKind: "file",
				FilePath: "src/a.ts", LineStart: 3, ExtractorID: "chronicle-scan",
				ExtractorVersion: "1", Confidence: 0.85, EvidenceStatus: "stale",
				EvidencePolarity: "positive", Metadata: "{}", ValidFromRevisionID: rev,
			},
		} {
			if _, err := tx.AddEvidence(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := e.g.FinishReadings("d", []string{"src/a.ts"}, rev); err != nil {
		t.Fatal(err)
	}

	n, err := s.GetNodeByID(fromID)
	if err != nil || n.Status != "active" {
		t.Fatalf("declared node status = %v (err=%v), want active", n, err)
	}
	ed, err := s.GetEdgeByKey(edgeKey)
	if err != nil || !ed.Active {
		t.Fatalf("declared edge = %+v (err=%v), want active=true", ed, err)
	}
	checkRows := func(kind string, rows []store.EvidenceRow) {
		t.Helper()
		seenDeclared, seenScan := false, false
		for _, r := range rows {
			switch r.SourceKind {
			case "declared":
				seenDeclared = true
				if r.EvidenceStatus != "valid" {
					t.Errorf("%s declared row status = %s, want valid", kind, r.EvidenceStatus)
				}
			case "file":
				seenScan = true
				if r.EvidenceStatus != "superseded" {
					t.Errorf("%s stale scan row status = %s, want superseded", kind, r.EvidenceStatus)
				}
			}
		}
		if !seenDeclared || !seenScan {
			t.Fatalf("%s missing rows: declared=%v scan=%v", kind, seenDeclared, seenScan)
		}
	}
	nRows, err := s.ListEvidenceByNode(fromID)
	if err != nil {
		t.Fatal(err)
	}
	checkRows("node", nRows)
	eRows, err := s.ListEvidenceByEdge(edgeID)
	if err != nil {
		t.Fatal(err)
	}
	checkRows("edge", eRows)

	vr, err := e.g.VerifyJournal()
	if err != nil {
		t.Fatal(err)
	}
	if vr.NoJournal || !vr.Diff.Clean() {
		t.Fatalf("journal replay diverges (NoJournal=%v):\n%s", vr.NoJournal, vr.Diff.String())
	}
}
