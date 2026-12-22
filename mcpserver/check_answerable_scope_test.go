package mcpserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/freshness"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "-q", "-m", name)
}

// seedFileNode adds an active node whose evidence cites file (a valid row).
func seedFileNode(t *testing.T, g *graph.Graph, rev int64, domain, name, file string) string {
	t.Helper()
	key := "code:module:" + domain + ":" + name
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: key, Layer: "code", NodeType: "module", DomainKey: domain, Name: name, FilePath: file}, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNodeEvidence(key, validate.EvidenceInput{
		TargetKind: "node", SourceKind: "file", ExtractorID: "chronicle-scan", ExtractorVersion: "1.0",
		AssertionKind: "declaration", FilePath: file, LineStart: 1, Confidence: 0.9, RevisionID: rev,
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestFreshnessVerdictTableCoversEveryStatus(t *testing.T) {
	want := map[string]bool{ // status -> is a reason by itself
		freshness.StatusEmpty: true, freshness.StatusFresh: false, freshness.StatusStructured: false,
		freshness.StatusVerified: false, freshness.StatusStale: true, freshness.StatusDiverged: true,
	}
	if len(freshnessVerdicts) != len(want) {
		t.Fatalf("freshnessVerdicts has %d entries, want %d", len(freshnessVerdicts), len(want))
	}
	for status, reason := range want {
		v, ok := freshnessVerdicts[status]
		if !ok {
			t.Errorf("status %q has no explicit verdict", status)
		}
		if v.Reason != reason || (reason && v.Why == "") {
			t.Errorf("status %q: reason=%v why=%q, want reason=%v", status, v.Reason, v.Why, reason)
		}
	}
}

// A repo whose scan is behind HEAD but whose evidence was refreshed at HEAD
// (status verified) is not partial because of that status.
func TestCheckAnswerable_VerifiedStatusIsNotAReason(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	_ = rev
	commitFile(t, repoDir, "b.ts", "export const b = 2\n")
	if _, err := g.Store().CreateRevision("orders", "", gitHead(t, repoDir), "git_hook", "incremental", "{}"); err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Freshness == nil || res.Freshness.Status != freshness.StatusVerified {
		t.Fatalf("setup: freshness = %+v, want verified", res.Freshness)
	}
	if !res.Answerable || len(res.Reasons) != 0 {
		t.Fatalf("verified status must not be a reason: %+v", res)
	}
}

// Retired nodes are in no denominator and no reason; a stale node that is not
// retired still is one.
func TestCheckAnswerable_RetiredNodesAreNotCounted(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	gone := "code:module:orders:gone"
	if _, err := g.UpsertNode(validate.NodeInput{NodeKey: gone, Layer: "code", NodeType: "module", DomainKey: "orders", Name: "gone"}, rev); err != nil {
		t.Fatal(err)
	}
	if err := g.Store().SetNodeStatus(mustNodeID(t, g, gone), "stale"); err != nil {
		t.Fatal(err)
	}
	if retired, _ := g.Store().RetiredNodeIDs("orders"); !retired[mustNodeID(t, g, gone)] {
		t.Fatal("setup: node is not retired")
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if !res.Answerable || res.Counts.TotalNodes != 1 || res.Counts.StaleNodes != 0 || (res.CompletenessScore == nil || *res.CompletenessScore != 1) {
		t.Fatalf("retired node counted: %+v", res)
	}

	// A stale node whose evidence still stands (awaiting re-verification) is live.
	live := seedFileNode(t, g, rev, "orders", "waiting", "a.ts")
	if err := g.Store().SetNodeStatus(mustNodeID(t, g, live), "stale"); err != nil {
		t.Fatal(err)
	}
	res = answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || res.Counts.StaleNodes != 1 || !hasReason(res, "stale") {
		t.Fatalf("stale node awaiting re-verification: %+v", res)
	}
}

func mustNodeID(t *testing.T, g *graph.Graph, key string) int64 {
	t.Helper()
	n, err := g.Store().GetNodeByKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return n.NodeID
}

// Incomplete evidence of another domain is not this domain's gap, and a
// manifest infrastructure node without evidence rows is not a gap at all.
func TestCheckAnswerable_DomainScopedGapsAndManifestInfra(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	st := g.Store()
	// another domain, with an incomplete row
	otherRev, _ := st.CreateRevision("billing", "", gitHead(t, repoDir), "manual", "full", "{}")
	oid, err := st.UpsertNode(store.NodeRow{NodeKey: "code:module:billing:x", Layer: "code", NodeType: "module", DomainKey: "billing", Name: "x", Status: "active", LastSeenRevisionID: otherRev, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: oid, SourceKind: "file", FilePath: "x.ts", ExtractorID: "", ExtractorVersion: "1", Confidence: 0.8, Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	// manifest infra in "orders"
	if _, err := st.UpsertNode(store.NodeRow{NodeKey: "infra:broker:orders:kafka", Layer: "infra", NodeType: "broker", DomainKey: "orders", Name: "kafka", Status: "active", LastSeenRevisionID: rev, Metadata: graph.ManifestInfraMetadata("kafka")}); err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"domain": "orders"})
	if !res.Answerable {
		t.Fatalf("orders must be answerable: %+v", res.Reasons)
	}
	if res.EvidenceCoverage == nil || res.EvidenceCoverage.IncompleteEvidence != 0 || res.EvidenceCoverage.NodesWithoutEvidence != 0 {
		t.Fatalf("coverage: %+v", res.EvidenceCoverage)
	}
	// and the infra node as a target is not "unobserved"
	res = answerableCall(t, h, map[string]any{"domain": "orders", "target": "infra:broker:orders:kafka"})
	if !res.Answerable {
		t.Fatalf("manifest infra target: %+v", res.Reasons)
	}
}

// A targeted question is limited to what can affect the answer about the
// target: an unrelated stale file elsewhere does not downgrade it, a related
// one does.
func TestCheckAnswerable_TargetIgnoresUnrelatedStaleFile(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	commitFile(t, repoDir, "b.ts", "export const b = 2\n")
	keyA := seedFileNode(t, g, rev, "orders", "mod-a", "a.ts")
	keyB := seedFileNode(t, g, rev, "orders", "mod-b", "b.ts")
	// the scan is at the old commit, evidence for b.ts went stale
	if _, _, _, err := g.Store().MarkEvidenceStaleByFiles([]string{"b.ts"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Store().CreateRevision("orders", "", gitHead(t, repoDir), "git_hook", "incremental", "{}"); err != nil {
		t.Fatal(err)
	}
	dom := answerableCall(t, h, map[string]any{"domain": "orders"})
	if dom.Answerable {
		t.Fatalf("the domain has stale evidence: must be partial, got %+v", dom)
	}
	ra := answerableCall(t, h, map[string]any{"domain": "orders", "target": keyA})
	if !ra.Answerable {
		t.Fatalf("target in a.ts must ignore the unrelated stale b.ts: %+v", ra.Reasons)
	}
	rb := answerableCall(t, h, map[string]any{"target": keyB})
	if rb.Answerable || !hasReason(rb, "b.ts") {
		t.Fatalf("target in b.ts must be partial naming b.ts: %+v", rb)
	}
	if ra.Scope == "" || rb.Scope == "" {
		t.Fatalf("scope not reported: %q %q", ra.Scope, rb.Scope)
	}
}

// A tracked file that backs the scope and is modified in the working tree is a
// reason, unless the graph read exactly that content; a file elsewhere is not.
func TestCheckAnswerable_UncommittedEditsAreAReason(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	keyA := seedFileNode(t, g, rev, "orders", "mod-a", "a.ts")
	commitFile(t, repoDir, "other.ts", "export const o = 1\n")
	if _, err := g.Store().CreateRevision("orders", "", gitHead(t, repoDir), "git_hook", "incremental", "{}"); err != nil {
		t.Fatal(err)
	}
	// head moved but verified: clean tree is answerable
	if res := answerableCall(t, h, map[string]any{"domain": "orders"}); !res.Answerable {
		t.Fatalf("clean tree: %+v", res.Reasons)
	}
	// edit an unrelated tracked file: the target is unaffected
	if err := os.WriteFile(filepath.Join(repoDir, "other.ts"), []byte("export const o = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := answerableCall(t, h, map[string]any{"target": keyA}); !res.Answerable {
		t.Fatalf("unrelated edit must not downgrade the target: %+v", res.Reasons)
	}
	// edit the file that backs the target, without committing
	if err := os.WriteFile(filepath.Join(repoDir, "a.ts"), []byte("export const a = 99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := answerableCall(t, h, map[string]any{"target": keyA})
	if res.Answerable || !hasReason(res, "modified in the working tree") || !hasReason(res, "a.ts") {
		t.Fatalf("uncommitted edit of a backing file: %+v", res)
	}
	res = answerableCall(t, h, map[string]any{"domain": "orders"})
	if res.Answerable || !hasReason(res, "modified in the working tree") {
		t.Fatalf("domain scope must see the uncommitted edit: %+v", res)
	}
	// the scan read exactly this content: not a reason
	blob, err := gitBlob(repoDir, "a.ts")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Store().UpsertCoverage(store.CoverageRow{DomainKey: "orders", FilePath: "a.ts", ExtractorID: "chronicle-structural", ExtractorVersion: rules.PackVersion, Status: "extracted", BlobSHA: blob}); err != nil {
		t.Fatal(err)
	}
	if res := answerableCall(t, h, map[string]any{"target": keyA}); !res.Answerable {
		t.Fatalf("content recorded as read: %+v", res.Reasons)
	}
}

func gitBlob(dir, file string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "hash-object", file).Output()
	return string(out[:len(out)-1]), err
}

// A git failure is itself a reason.
func TestCheckAnswerable_GitFailureIsAReason(t *testing.T) {
	g, _ := newTestGraphInGitRepo(t)
	notGit := t.TempDir()
	rev, err := g.Store().CreateRevision("orders", "", "deadbeef", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	key := seedFileNode(t, g, rev, "orders", "mod-a", "a.ts")
	for _, args := range []struct{ domain, target string }{{"orders", ""}, {"", key}} {
		res, err := EvaluateAnswerability(g, args.domain, args.target, false, notGit)
		if err != nil {
			t.Fatal(err)
		}
		if res.Answerable || !hasReason(*res, "could not be compared with git") {
			t.Fatalf("%+v: no git must be a reason: %+v", args, res.Reasons)
		}
	}
}

// With the scan at HEAD, stale evidence still decides per target: the file of
// the target's own evidence, not another file's.
func TestCheckAnswerable_TargetStaleEvidenceIsPerFile(t *testing.T) {
	g, repoDir := newTestGraphInGitRepo(t)
	h := productionAnswerableHandler(t, g, repoDir)
	rev, _ := seedAnswerable(t, g, repoDir)
	keyA := seedFileNode(t, g, rev, "orders", "mod-a", "a.ts")
	keyB := seedFileNode(t, g, rev, "orders", "mod-b", "b.ts")
	if _, _, _, err := g.Store().MarkEvidenceStaleByFiles([]string{"b.ts"}); err != nil {
		t.Fatal(err)
	}
	if ra := answerableCall(t, h, map[string]any{"target": keyA}); !ra.Answerable {
		t.Fatalf("a.ts target with a stale b.ts elsewhere: %+v", ra.Reasons)
	}
	rb := answerableCall(t, h, map[string]any{"target": keyB})
	if rb.Answerable || !hasReason(rb, "stale evidence") || !hasReason(rb, "b.ts") {
		t.Fatalf("b.ts target: %+v", rb)
	}
}
