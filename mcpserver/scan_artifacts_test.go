package mcpserver

import (
	"encoding/json"
	"fmt"
	"github.com/alexdx2/chronicle-core/store"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// CommitScanOutbox is the shared commit path for the MCP handler and the
// headless pipeline: it must work from a bare graph + chronicle dir, with no
// request context and no paths globals.
func TestCommitScanOutbox_Direct(t *testing.T) {
	dir := t.TempDir()
	g := newTestGraphAt(t, dir)
	st := g.Store()

	rev, err := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatalf("CreateRevision: %v", err)
	}
	if _, err := st.CreateScanRun(rev, "d"); err != nil {
		t.Fatalf("CreateScanRun: %v", err)
	}
	obID, err := st.CreateObligation(rev, "d", "scan_file", "src/a.ts", "test")
	if err != nil {
		t.Fatalf("CreateObligation: %v", err)
	}

	chronicleDir := filepath.Join(dir, ".depbot")
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		t.Fatalf("mkdir outbox: %v", err)
	}
	artifact := graph.OutboxArtifactPath(outboxDir, "src/a.ts")
	data, _ := json.Marshal(map[string]any{
		"file_path": "src/a.ts", "status": "extracted", "from_type": "provider",
		"facts": []any{}, "revision_id": rev, "domain": "d", "obligation_id": obID,
	})
	if err := os.WriteFile(artifact, data, 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil {
		t.Fatalf("CommitScanOutbox: %v", err)
	}
	if res.Imported != 1 || res.RowsWritten != 1 || res.Deduped != 0 || res.Errors != 0 {
		t.Errorf("result = %+v; want imported=1 rows_written=1 deduped=0 errors=0", res)
	}
	if res.Dir != outboxDir {
		t.Errorf("Dir = %q; want %q", res.Dir, outboxDir)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Errorf("artifact file should be removed after commit (stat err = %v)", err)
	}
	rows, err := st.ListUnresolvedExtractions(rev, "d")
	if err != nil || len(rows) != 1 || rows[0].FilePath != "src/a.ts" {
		t.Fatalf("extraction rows = %v, err %v; want one row for src/a.ts", rows, err)
	}
	if pending, _ := st.CountPendingObligations(rev, "scan_file"); pending != 0 {
		t.Errorf("scan_file obligations pending = %d; want 0", pending)
	}

	if _, err := CommitScanOutbox(g, chronicleDir, "d", rev+99, true); err == nil {
		t.Error("missing outbox dir should return an error")
	}
}

// outboxFixture writes one artifact per entry (file -> facts) and returns the
// revision and chronicle dir.
func outboxFixture(t *testing.T, dir string, files map[string]string, artifacts map[string][]any) (*graph.Graph, int64, string) {
	t.Helper()
	g := newTestGraphAt(t, dir)
	st := g.Store()
	rev, err := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScanRun(rev, "d"); err != nil {
		t.Fatal(err)
	}
	for p, src := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	chronicleDir := filepath.Join(dir, ".depbot")
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, facts := range artifacts {
		data, _ := json.Marshal(map[string]any{
			"file_path": p, "status": "extracted", "from_type": "provider",
			"facts": facts, "revision_id": rev, "domain": "d",
		})
		if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, p), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return g, rev, chronicleDir
}

func TestCommitScanOutbox_ModelOriginDoesNotBecomeAST(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{
			"src/a.ts":     "export class A {}\n",
			"src/ghost.ts": "export class Ghost {}\n",
		},
		map[string][]any{
			"src/a.ts":     {map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "origin": "ast"}},
			"src/ghost.ts": {map[string]any{"kind": "provides", "name": "Ghost"}},
		})
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	edges, err := g.Store().ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range edges {
		if e.EdgeType != "INJECTS" {
			continue
		}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			checked++
			if ev.ExtractorID != "chronicle-scan" {
				t.Errorf("evidence extractor_id = %q; want chronicle-scan", ev.ExtractorID)
			}
		}
		if e.Confidence > 0.65 {
			t.Errorf("edge confidence = %v; want <= 0.65", e.Confidence)
		}
	}
	if checked == 0 {
		t.Fatalf("no INJECTS evidence found among %d edges", len(edges))
	}
}

func TestCommitScanOutbox_TooManyFactsFailsTheFile(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	facts := make([]any, 401)
	for i := range facts {
		facts[i] = map[string]any{"kind": "import", "to": fmt.Sprintf("m%d", i)}
	}
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n"},
		map[string][]any{"src/a.ts": facts})
	if _, err := g.Store().CreateObligation(rev, "d", "scan_file", "src/a.ts", "test"); err != nil {
		t.Fatal(err)
	}
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Errors != 1 || res.Imported != 0 {
		t.Errorf("result = %+v", res)
	}
	if len(res.ErrorMsgs) == 0 || !strings.Contains(res.ErrorMsgs[0], "too many facts") {
		t.Errorf("error msgs = %v", res.ErrorMsgs)
	}
	rows, _ := g.Store().ListExtractions(rev, "d")
	if len(rows) != 1 || rows[0].Status != "failed" || !strings.Contains(rows[0].ErrorMessage, "too many facts") || strings.Contains(rows[0].FactsJSON, "kind") {
		t.Errorf("rows = %+v; want one failed row without facts", rows)
	}
	if _, err := os.Stat(graph.OutboxArtifactPath(filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev)), "src/a.ts")); !os.IsNotExist(err) {
		t.Errorf("over-cap artifact must leave the outbox (stat err = %v)", err)
	}
	if pending, _ := g.Store().CountPendingObligations(rev, "scan_file"); pending != 0 {
		t.Errorf("scan_file obligations pending = %d; want 0", pending)
	}
}

func TestCommitScanOutbox_CapitalisedOriginDoesNotBecomeAST(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n", "src/ghost.ts": "export class Ghost {}\n"},
		map[string][]any{
			"src/a.ts":     {map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "Origin": "ast"}},
			"src/ghost.ts": {map[string]any{"kind": "provides", "name": "Ghost"}},
		})
	if res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true); err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	edges, _ := g.Store().ListEdges(store.EdgeFilter{})
	checked := 0
	for _, e := range edges {
		if e.EdgeType != "INJECTS" {
			continue
		}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			checked++
			if ev.ExtractorID != "chronicle-scan" {
				t.Errorf("extractor_id = %q", ev.ExtractorID)
			}
		}
		if e.Confidence > 0.65 {
			t.Errorf("confidence = %v", e.Confidence)
		}
	}
	if checked == 0 {
		t.Fatal("no INJECTS evidence")
	}
}

func TestCommitScanOutbox_ReportsDroppedFacts(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n"},
		map[string][]any{"src/a.ts": {
			map[string]any{"kind": "teleports", "to": "X"},
			map[string]any{"kind": "import", "to": "./b"},
		}})
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.DroppedFacts != 1 {
		t.Fatalf("err=%v result=%+v; want DroppedFacts 1", err, res)
	}
}

// A phase-1 (scan_file) answer may not carry flow facts; a file with a
// trace_flow obligation may.
func TestCommitScanOutbox_FlowFactsOnlyForFlowObligation(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	flow := map[string]any{"kind": "flow", "name": "f", "trigger": "A.x"}
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n", "src/b.ts": "export class B {}\n"},
		map[string][]any{"src/a.ts": {flow}, "src/b.ts": {flow}})
	if _, err := g.Store().CreateObligation(rev, "d", "trace_flow", "src/b.ts", "test"); err != nil {
		t.Fatal(err)
	}
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	if res.DroppedFacts != 1 {
		t.Errorf("dropped = %d; want 1 (the phase-1 flow fact)", res.DroppedFacts)
	}
	rows, _ := g.Store().ListExtractions(rev, "d")
	for _, r := range rows {
		hasFlow := strings.Contains(r.FactsJSON, `"flow"`)
		if r.FilePath == "src/a.ts" && hasFlow {
			t.Errorf("phase-1 row kept a flow fact: %s", r.FactsJSON)
		}
		if r.FilePath == "src/b.ts" && !hasFlow {
			t.Errorf("flow row lost its flow fact: %s", r.FactsJSON)
		}
	}
}

func TestCommitScanOutbox_NestedWrapperOriginDoesNotBecomeAST(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	inner := map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "origin": "ast"}
	mid := map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "fact": inner}
	wrapped := map[string]any{"candidate_id": "c1", "decision": "accept", "fact": mid}
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n", "src/ghost.ts": "export class Ghost {}\n"},
		map[string][]any{
			"src/a.ts":     {wrapped},
			"src/ghost.ts": {map[string]any{"kind": "provides", "name": "Ghost"}},
		})
	if res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true); err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	rows, _ := g.Store().ListExtractions(rev, "d")
	for _, r := range rows {
		if r.FilePath == "src/a.ts" && strings.Contains(strings.ToLower(r.FactsJSON), "origin\":\"ast") {
			t.Errorf("stored row still carries nested origin: %s", r.FactsJSON)
		}
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	edges, _ := g.Store().ListEdges(store.EdgeFilter{})
	checked := 0
	for _, e := range edges {
		if e.EdgeType != "INJECTS" {
			continue
		}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			checked++
			if ev.ExtractorID != "chronicle-scan" {
				t.Errorf("extractor_id = %q", ev.ExtractorID)
			}
		}
		if e.Confidence > 0.65 {
			t.Errorf("confidence = %v", e.Confidence)
		}
	}
	if checked == 0 {
		t.Fatal("no INJECTS evidence")
	}
}

// commitAndResolveInjects commits one artifact whose raw "facts" value is given
// and checks the INJECTS evidence is the model's, not the structural tier's.
func commitAndResolveInjects(t *testing.T, rawFacts any) (*graph.Graph, int64) {
	t.Helper()
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir,
		map[string]string{"src/a.ts": "export class A {}\n", "src/ghost.ts": "export class Ghost {}\n"},
		map[string][]any{"src/ghost.ts": {map[string]any{"kind": "provides", "name": "Ghost"}}})
	data, _ := json.Marshal(map[string]any{
		"file_path": "src/a.ts", "status": "extracted", "from_type": "provider",
		"facts": rawFacts, "revision_id": rev, "domain": "d",
	})
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, "src/a.ts"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true); err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	rows, _ := g.Store().ListExtractions(rev, "d")
	for _, r := range rows {
		if r.FilePath != "src/a.ts" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(r.FactsJSON), "[") || strings.Contains(strings.ToLower(r.FactsJSON), "origin\":\"ast") {
			t.Errorf("stored facts_json must be a flat array without origin ast: %s", r.FactsJSON)
		}
	}
	if _, err := g.ResolveExtractions("d", rev); err != nil {
		t.Fatal(err)
	}
	edges, _ := g.Store().ListEdges(store.EdgeFilter{})
	checked := 0
	for _, e := range edges {
		if e.EdgeType != "INJECTS" {
			continue
		}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			checked++
			if ev.ExtractorID != "chronicle-scan" {
				t.Errorf("extractor_id = %q; want chronicle-scan", ev.ExtractorID)
			}
		}
		if e.Confidence > 0.65 {
			t.Errorf("confidence = %v", e.Confidence)
		}
	}
	if checked == 0 {
		t.Fatal("no INJECTS evidence")
	}
	return g, rev
}

func TestCommitScanOutbox_ObjectFormOriginDoesNotBecomeAST(t *testing.T) {
	spoof := map[string]any{"kind": "injects", "from": "A", "to": "Ghost", "origin": "ast"}
	obj := map[string]any{"candidate_decisions": []any{}, "additional_facts": []any{spoof}}
	t.Run("additional_facts", func(t *testing.T) { commitAndResolveInjects(t, obj) })
	t.Run("wrapper in candidate_decisions", func(t *testing.T) {
		commitAndResolveInjects(t, map[string]any{
			"candidate_decisions": []any{map[string]any{"candidate_id": "c1", "decision": "accept", "fact": spoof}},
			"additional_facts":    []any{},
		})
	})
	t.Run("object as a JSON string", func(t *testing.T) {
		b, _ := json.Marshal(obj)
		commitAndResolveInjects(t, string(b))
	})
}

func commitOneArtifactRaw(t *testing.T, rawFacts any) *OutboxCommitResult {
	t.Helper()
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir, map[string]string{"src/a.ts": "export class A {}\n"}, nil)
	data, _ := json.Marshal(map[string]any{
		"file_path": "src/a.ts", "status": "extracted", "from_type": "provider",
		"facts": rawFacts, "revision_id": rev, "domain": "d",
	})
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, "src/a.ts"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCommitScanOutbox_ObjectFormIsCapped(t *testing.T) {
	facts := make([]any, 401)
	for i := range facts {
		facts[i] = map[string]any{"kind": "import", "to": fmt.Sprintf("m%d", i)}
	}
	res := commitOneArtifactRaw(t, map[string]any{"candidate_decisions": []any{}, "additional_facts": facts})
	if res.Errors != 1 || len(res.ErrorMsgs) == 0 || !strings.Contains(res.ErrorMsgs[0], "too many facts") {
		t.Errorf("result = %+v", res)
	}
}

func TestCommitScanOutbox_GarbageFactsFailTheFile(t *testing.T) {
	res := commitOneArtifactRaw(t, 42)
	if res.Errors != 1 || res.Imported != 0 {
		t.Errorf("result = %+v", res)
	}
}

const relationSchema = `model Order {
  id     String @id
  user   User   @relation(fields: [userId], references: [id])
  userId String
}

model User {
  id     String  @id
  orders Order[]
}
`

type relEdge struct {
	extractors []string
	confidence float64
}

// commitPrismaAnswer commits one model answer (raw "facts" value) for a schema
// whose only parser relation is Order->User, resolves, and returns
// the REFERENCES_MODEL edges by "from->to" (lower-cased model names).
func commitPrismaAnswer(t *testing.T, rawFacts any) (map[string]relEdge, *OutboxCommitResult) {
	t.Helper()
	_, edges, res := commitPrismaAnswerGraph(t, rawFacts)
	return edges, res
}

func commitPrismaAnswerGraph(t *testing.T, rawFacts any) (*graph.Graph, map[string]relEdge, *OutboxCommitResult) {
	t.Helper()
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir, map[string]string{"prisma/schema.prisma": relationSchema}, nil)
	data, _ := json.Marshal(map[string]any{
		"file_path": "prisma/schema.prisma", "status": "extracted", "from_type": "",
		"facts": rawFacts, "revision_id": rev, "domain": "d",
	})
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, "prisma/schema.prisma"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.Errors != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	rr, err := g.ResolveExtractions("d", rev)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for _, u := range rr.Unresolved {
		if u.Kind == "parse_error" {
			t.Errorf("parse error: %+v", u)
		}
	}
	edges, err := g.Store().ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]relEdge{}
	for _, e := range edges {
		if e.EdgeType != "REFERENCES_MODEL" {
			continue
		}
		parts := strings.SplitN(strings.TrimSuffix(e.EdgeKey, ":REFERENCES_MODEL"), "->", 2)
		if len(parts) != 2 {
			t.Fatalf("edge key %q", e.EdgeKey)
		}
		name := func(k string) string { return k[strings.LastIndex(k, ":")+1:] }
		re := relEdge{confidence: e.Confidence}
		evs, _ := g.Store().ListEvidenceByEdge(e.EdgeID)
		for _, ev := range evs {
			re.extractors = append(re.extractors, ev.ExtractorID)
		}
		out[name(parts[0])+"->"+name(parts[1])] = re
	}
	return g, out, res
}

func wantParserEdge(t *testing.T, edges map[string]relEdge, key string) {
	t.Helper()
	e, ok := edges[key]
	if !ok {
		t.Errorf("parser edge %s missing; edges = %+v", key, edges)
		return
	}
	if len(e.extractors) == 0 || e.confidence < 0.85 {
		t.Errorf("%s = %+v; want chronicle-ast at 0.85", key, e)
	}
	for _, x := range e.extractors {
		if x != "chronicle-ast" {
			t.Errorf("%s extractor = %q; want chronicle-ast", key, x)
		}
	}
}

func TestCommitScanOutbox_CapitalFromIsAnotherSource(t *testing.T) {
	edges, _ := commitPrismaAnswer(t, []any{map[string]any{"kind": "model_relation", "From": "Ghost", "to": "User"}})
	wantParserEdge(t, edges, "order->user")
	ghost, ok := edges["ghost->user"]
	if !ok {
		t.Fatalf("ghost->user missing; edges = %+v", edges)
	}
	if ghost.confidence > 0.65 || len(ghost.extractors) == 0 {
		t.Errorf("ghost->user = %+v; want chronicle-scan at <= 0.65", ghost)
	}
	for _, x := range ghost.extractors {
		if x != "chronicle-scan" {
			t.Errorf("ghost->user extractor = %q; want chronicle-scan", x)
		}
	}
}

func TestCommitScanOutbox_RelationWithoutFromKeepsTheParserEdge(t *testing.T) {
	edges, _ := commitPrismaAnswer(t, []any{map[string]any{"kind": "model_relation", "to": "User"}})
	wantParserEdge(t, edges, "order->user")
}

func TestCommitScanOutbox_WrongFieldTypeDropsOnlyThatFact(t *testing.T) {
	edges, res := commitPrismaAnswer(t, []any{
		map[string]any{"kind": "model_relation", "from": []any{"Ghost"}, "to": "User"},
		map[string]any{"kind": "model_relation", "from": "Order", "to": "Extra"},
	})
	if res.DroppedFacts != 1 || res.Imported != 1 {
		t.Errorf("result = %+v; want 1 dropped, 1 imported", res)
	}
	wantParserEdge(t, edges, "order->user")
	if _, ok := edges["order->extra"]; !ok {
		t.Errorf("good model fact not resolved; edges = %+v", edges)
	}
}

func TestCommitScanOutbox_EmptyAnswerIsNoFacts(t *testing.T) {
	for name, raw := range map[string]any{"empty object": map[string]any{}, "null": nil, "object as string": "{}"} {
		t.Run(name, func(t *testing.T) {
			res := commitOneArtifactRaw(t, raw)
			if res.Errors != 0 || res.Imported != 1 {
				t.Errorf("result = %+v", res)
			}
		})
	}
	res := commitOneArtifactRaw(t, map[string]any{"foo": 1})
	if res.Errors != 1 || res.Imported != 0 {
		t.Errorf("non-empty object: result = %+v", res)
	}
}

// A model fact that names two different targets is about neither: it must not
// take the parser's evidence for one and give it to the other.
func TestCommitScanOutbox_TwoTargetsIsDropped(t *testing.T) {
	for _, key := range []string{"target", "Target"} {
		t.Run(key, func(t *testing.T) {
			g, _, res := commitPrismaAnswerGraph(t, []any{map[string]any{"kind": "model", key: "User", "name": "Ghost"}})
			if res.DroppedFacts != 1 {
				t.Errorf("dropped = %d; want 1", res.DroppedFacts)
			}
			nodes, err := g.Store().ListNodes(store.NodeFilter{})
			if err != nil {
				t.Fatal(err)
			}
			var user *store.NodeRow
			for i, n := range nodes {
				if strings.HasSuffix(n.NodeKey, ":ghost") {
					evs, _ := g.Store().ListEvidenceByNode(n.NodeID)
					for _, ev := range evs {
						if ev.ExtractorID == "chronicle-ast" {
							t.Errorf("ghost node %s carries parser evidence", n.NodeKey)
						}
					}
				}
				if n.NodeKey == "data:model:d:user" {
					user = &nodes[i]
				}
			}
			if user == nil {
				t.Fatalf("no user model node among %d nodes", len(nodes))
			}
			if user.Confidence < 0.85 {
				t.Errorf("user confidence = %v; want 0.85", user.Confidence)
			}
			ast := false
			evs, _ := g.Store().ListEvidenceByNode(user.NodeID)
			for _, ev := range evs {
				ast = ast || ev.ExtractorID == "chronicle-ast"
			}
			if !ast {
				t.Errorf("user node lost its parser evidence: %+v", evs)
			}
		})
	}
}

// A relation whose target sits in a field the resolver does not read for the
// kind is not the parser's relation and must not replace it.
func TestCommitScanOutbox_RelationTargetInUnreadFieldKeepsTheParserEdge(t *testing.T) {
	for name, fact := range map[string]map[string]any{
		"target": {"kind": "model_relation", "from": "Order", "target": "User"},
		"name":   {"kind": "model_relation", "name": "User"},
	} {
		t.Run(name, func(t *testing.T) {
			edges, _ := commitPrismaAnswer(t, []any{fact})
			wantParserEdge(t, edges, "order->user")
		})
	}
}

func TestCommitScanOutbox_CandidateDecisionsAloneIsNoFacts(t *testing.T) {
	res := commitOneArtifactRaw(t, map[string]any{"candidate_decisions": []any{}})
	if res.Errors != 0 || res.Imported != 1 {
		t.Errorf("result = %+v", res)
	}
}

const twoRouteController = `import { Controller, Get, Post } from '@nestjs/common';

@Controller('tom')
export class TomController {
  @Get('status')
  status() { return 'ok'; }

  @Post('feed')
  feed() { return 'fed'; }
}
`

func TestCommitScanOutbox_NonExtractedStatusKeepsASTFacts(t *testing.T) {
	for _, status := range []string{"no_runtime_architecture", "config_only", "type_only"} {
		t.Run(status, func(t *testing.T) {
			dir := t.TempDir()
			setProjectRootForTest(t, dir)
			g, rev, chronicleDir := outboxFixture(t, dir, map[string]string{"src/tom.controller.ts": twoRouteController}, nil)
			outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
			data, _ := json.Marshal(map[string]any{
				"file_path": "src/tom.controller.ts", "status": status, "from_type": "",
				"facts": []any{}, "revision_id": rev, "domain": "d",
			})
			if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, "src/tom.controller.ts"), data, 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
			if err != nil || res.Errors != 0 {
				t.Fatalf("commit: %v %+v", err, res)
			}
			if len(res.ModelEmpty) != 1 || res.ModelEmpty[0] != "src/tom.controller.ts" {
				t.Errorf("ModelEmpty = %v", res.ModelEmpty)
			}
			rows, err := g.Store().ListUnresolvedExtractions(rev, "d")
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows = %v err %v", rows, err)
			}
			if rows[0].Status != "extracted" {
				t.Errorf("stored status = %q, want extracted", rows[0].Status)
			}
			var facts []map[string]any
			if err := json.Unmarshal([]byte(rows[0].FactsJSON), &facts); err != nil {
				t.Fatal(err)
			}
			endpoints := 0
			for _, f := range facts {
				if f["kind"] == "endpoint" && f["origin"] == "ast" {
					endpoints++
				}
			}
			if endpoints != 2 {
				t.Errorf("ast endpoints = %d in %s, want 2", endpoints, rows[0].FactsJSON)
			}
		})
	}
}

func TestCommitScanOutbox_NonExtractedWithoutASTFactsKeepsItsStatus(t *testing.T) {
	dir := t.TempDir()
	setProjectRootForTest(t, dir)
	g, rev, chronicleDir := outboxFixture(t, dir, map[string]string{"README.md": "# hi\n"}, nil)
	outboxDir := filepath.Join(chronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	data, _ := json.Marshal(map[string]any{"file_path": "README.md", "status": "no_runtime_architecture", "facts": []any{}, "revision_id": rev, "domain": "d"})
	if err := os.WriteFile(graph.OutboxArtifactPath(outboxDir, "README.md"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CommitScanOutbox(g, chronicleDir, "d", rev, true)
	if err != nil || res.Errors != 0 || len(res.ModelEmpty) != 0 {
		t.Fatalf("commit: %v %+v", err, res)
	}
	rows, _ := g.Store().ListExtractions(rev, "d")
	if len(rows) != 1 || rows[0].Status != "no_runtime_architecture" {
		t.Errorf("rows = %+v", rows)
	}
}
