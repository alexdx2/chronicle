package scan

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
)

const (
	r3dMain = "import { NestFactory } from '@nestjs/core'\nasync function boot() {\n  const app = await NestFactory.create(AppModule)\n  app.setGlobalPrefix('api')\n  await app.listen(3000)\n}\nboot()\n"
	r3dCtrl = "import { Controller, Get, Post } from '@nestjs/common'\n@Controller('orders')\nexport class OrdersController {\n  @Get() list() { return [] }\n  @Post() make() { return 1 }\n}\n"
)

func r3dManifest(include string) string {
	return "domains:\n  d:\n    scan:\n      include: [" + include + "]\ntech: [nestjs]\n"
}

func r3dEndpointAnswer() string {
	return `{"status":"extracted","from_type":"controller","facts":[` +
		`{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller"},` +
		`{"kind":"endpoint","method":"POST","target":"/orders","from_type":"controller"}]}`
}

func r3dNodeStates(t *testing.T, e *scanEnv, nodeType string) map[string]string {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d", NodeType: nodeType})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, n := range ns {
		out[n.NodeKey] = n.Status
	}
	return out
}

func r3dActive(m map[string]string) []string {
	var out []string
	for k, s := range m {
		if s == "active" {
			out = append(out, k)
		}
	}
	return out
}

// Item 48: narrowing the include so that the file holding the global route prefix leaves the scope must not
// retire the in-scope controller's endpoints. The prefix row (a config-value citation of main.ts, written by
// the reading of the controller) belongs to the controller; only what the scope-gone file's own reading
// stated goes.
func TestOutOfScope_RoutePrefixFileLeavingScopeKeepsInScopeEndpoints(t *testing.T) {
	e := newScanRepoT(t, map[string]string{"main.ts": r3dMain, "src/orders.controller.ts": r3dCtrl}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", r3dManifest(`"**/*.ts"`))
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{"src/orders.controller.ts": r3dEndpointAnswer()}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	prefixed := func() (nodes, edges []string) {
		n, ed := activeEndpoints(t, e)
		for _, k := range n {
			if strings.Contains(k, "/api/orders") {
				nodes = append(nodes, k)
			}
		}
		for _, k := range ed {
			if strings.Contains(k, "/api/orders") {
				edges = append(edges, k)
			}
		}
		return
	}
	if nodes, edges := prefixed(); len(nodes) != 2 || len(edges) != 2 {
		t.Fatalf("setup: the prefix was not applied: nodes %v edges %v", nodes, edges)
	}

	writeT(t, e.root, ".depbot/chronicle.domain.yaml", r3dManifest(`"src/**/*.ts"`))
	head := commitAllT(t, e.root, "narrow")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	for i := 0; i < 2; i++ {
		if _, _, _, err := env.VerifyPhase(e.g, "d", head, head, true); err != nil {
			t.Fatal(err)
		}
		if n, ed := prefixed(); len(n) != 2 || len(ed) != 2 {
			t.Fatalf("sweep %d: nodes %v edges %v, want both endpoints kept", i+1, n, ed)
		}
	}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if n, ed := prefixed(); len(n) != 2 || len(ed) != 2 {
		t.Fatalf("scan --full: nodes %v edges %v, want both endpoints kept", n, ed)
	}

}

func r3dNodes(t *testing.T, e *scanEnv) map[string]string {
	t.Helper()
	ns, err := e.s.ListNodes(store.NodeFilter{Domain: "d"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, n := range ns {
		out[n.NodeKey] = n.Status
	}
	return out
}

func r3dAnswer(paths ...string) string { return ctrlAnswer(paths...) }

// Item 49: the nodes the model made for a file the scope drops (its controller, the endpoint only it states)
// have the resolver's creation row anchored at that file as their only node-level row; they leave with the
// file in ONE sweep. An endpoint that an in-scope file also states stays.
func TestOutOfScope_NodesOfTheScopeGoneFileAreRetired(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"legacy/old.ts": "route('GET', '/legacy/ping', a)\nroute('GET', '/shared', b)\n",
		"src/new.ts":    "route('GET', '/shared', b)\n",
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [typescript]\n")
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{
		"legacy/old.ts": r3dAnswer("/legacy/ping", "/shared"),
		"src/new.ts":    r3dAnswer("/shared"),
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	before := r3dNodes(t, e)
	for _, want := range []string{"contract:endpoint:d:get:/legacy/ping", "contract:endpoint:d:get:/shared"} {
		if before[want] != "active" {
			t.Fatalf("setup: %s is %q; nodes %v", want, before[want], before)
		}
	}

	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/**/*.ts\"]\ntech: [typescript]\n")
	head := commitAllT(t, e.root, "narrow")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	if _, _, _, err := env.VerifyPhase(e.g, "d", head, head, true); err != nil {
		t.Fatal(err)
	}
	after := r3dNodes(t, e)
	for k, st := range after {
		if st != "active" {
			continue
		}
		if strings.Contains(k, "legacy") {
			t.Errorf("node of the scope-gone file is still active: %s", k)
		}
	}
	for _, want := range []string{"contract:endpoint:d:get:/shared", "code:controller:d:src/new"} {
		found := false
		for k, st := range after {
			if strings.HasPrefix(k, want) && st == "active" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s was retired though an in-scope file backs it; nodes %v", want, after)
		}
	}
}

// Item 50: `scan --full --domain a` after a's include was narrowed retires a's facts on the dropped files
// (the retirement used to run only in refresh --sweep, for the refresh base's domain). Another domain's
// facts are not touched.
func TestOutOfScope_FullScanOfOneDomainRetiresItsDroppedFiles(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"a/keep/k.ts": "route('GET', '/keep', k)\n",
		"a/old/o.ts":  "route('GET', '/old', o)\n",
		"b/b.ts":      "route('GET', '/bee', b)\n",
	}, false)
	manifest := func(aInclude string) string {
		return "domains:\n  a:\n    scan:\n      include: [" + aInclude + "]\n  b:\n    scan:\n      include: [\"b/**\"]\ntech: [typescript]\n"
	}
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", manifest(`"a/**"`))
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{
		"a/keep/k.ts": ctrlAnswer("/keep"), "a/old/o.ts": ctrlAnswer("/old"), "b/b.ts": ctrlAnswer("/bee"),
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	active := func(domain string) string {
		ns, err := e.s.ListNodes(store.NodeFilter{Domain: domain, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, n := range ns {
			keys = append(keys, n.NodeKey)
		}
		return strings.Join(keys, " ")
	}
	if got := active("a"); !strings.Contains(got, "/old") || !strings.Contains(got, "/keep") {
		t.Fatalf("setup: a holds %s", got)
	}
	bBefore := active("b")

	writeT(t, e.root, ".depbot/chronicle.domain.yaml", manifest(`"a/keep/**"`))
	commitAllT(t, e.root, "narrow a")
	o := fullOpts(e, b)
	o.Domain = "a"
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	got := active("a")
	if strings.Contains(got, "/old") || strings.Contains(got, "a/old") {
		t.Errorf("a still holds facts of the dropped file: %s", got)
	}
	if !strings.Contains(got, "/keep") {
		t.Errorf("a lost the in-scope facts: %s", got)
	}
	if active("b") != bBefore {
		t.Errorf("domain b changed: %s -> %s", bBefore, active("b"))
	}
}

// Item 55: the item-44 rule end to end. A base snapshot that carries a twin pair of nodes for one source file:
// an incremental snapshot build leaves the pair as it stands (nothing folds, no folded_file_key alias), a full
// scan of the same graph folds it.
func TestIncrementalBuildLeavesTwinsAndFullScanFoldsThem(t *testing.T) {
	files := fiveFiles()
	root, head1 := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	base := decodeT(t, first.Files)
	if len(base.Nodes) == 0 {
		t.Fatal("the base has no nodes")
	}
	domain := base.Nodes[0].Domain
	twinKeys := []string{"code:module:" + domain + ":src/f1", "code:provider:" + domain + ":src/f1"}
	for i, k := range twinKeys {
		base.Nodes = append(base.Nodes, snapshot.Node{Kind: "node", ID: k, Layer: "code", Type: []string{"module", "provider"}[i],
			Domain: domain, Name: "f1", File: "src/f1.ts", Status: "active"})
	}
	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, base); err != nil {
		t.Fatal(err)
	}
	baseFiles := first.Files
	baseFiles.Graph = buf.Bytes()

	writeT(t, root, "src/f2.ts", "export const f2 = 22;\n")
	head2 := commitAllT(t, root, "change f2")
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
	status := map[string]string{}
	for _, n := range got.Nodes {
		status[n.ID] = n.Status
		for _, a := range n.Aliases {
			if a.Kind == "folded_file_key" {
				t.Errorf("incremental build wrote a folded_file_key alias on %s: %+v", n.ID, a)
			}
		}
	}
	for _, k := range twinKeys {
		if s, ok := status[k]; !ok || s == "deleted" {
			t.Errorf("incremental build folded the twin %s (status %q, present %v)", k, s, ok)
		}
	}

	// a full scan of a graph with the same pair folds it
	e := newScanRepoT(t, fiveFiles(), true)
	rev, err := e.s.CreateRevision("d", "", gitT(t, e.root, "rev-parse", "HEAD"), "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, typ := range []string{"module", "provider"} {
		n := store.NodeRow{NodeKey: "code:" + typ + ":d:src/f1", Layer: "code", NodeType: typ, DomainKey: "d",
			Name: "f1", FilePath: "src/f1.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
		if _, err := e.s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, n.NodeKey)
	}
	if _, err := FullScan(t.Context(), e.g, fullOpts(e, &answerBackend{})); err != nil {
		t.Fatal(err)
	}
	folded := 0
	for _, k := range keys {
		if n, err := e.s.GetNodeByKey(k); err != nil || n.Status == "deleted" {
			folded++ // folded into the keeper: the key is gone or a tombstone
		}
	}
	if folded != 1 {
		t.Errorf("full scan folded %d of the two twins, want 1", folded)
	}
}
