package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/headless"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
)

// The two ways a graph follows a commit, as the command line runs them:
//
//	U: chronicle refresh -> chronicle extract --base HEAD~1 -> (graph update)
//	F: chronicle scan --full
//
// Whatever the commit did to the code is what must happen to the graph, on
// both, and nothing else.

const (
	tjDomain       = "tom-and-jerry"
	tomClientFile  = "arena-api/src/arena/tom.client.ts"
	tomClientKey   = "code:provider:tom-and-jerry:arena-api/src/arena/tom-client"
	tomCallsSvc    = tomClientKey + "->service:service:tom-and-jerry:tom-api:CALLS_SERVICE"
	tomCallsStatus = tomClientKey + "->contract:endpoint:tom-and-jerry:get:/tom/status:CALLS_ENDPOINT"
	tomCallsWeapon = tomClientKey + "->contract:endpoint:tom-and-jerry:get:/tom/weapons:CALLS_ENDPOINT"
)

// The default the client file spells (`|| 'http://tom-api:...'`) is a binding of the owning
// service; its only evidence is that file, so it goes with the file.
const tomBinds = "service:service:tom-and-jerry:arena-api->service:service:tom-and-jerry:tom-api:BINDS_ADDRESS"

// updateStand is the fixture as a git repository with one full scan behind it.
type updateStand struct {
	t    *testing.T
	root string
	fake string // a private copy of the fake answers; a scenario may edit it
	st   *store.Store
	g    *graph.Graph
}

func newUpdateStand(t *testing.T) *updateStand {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	root := t.TempDir()
	copyTree(t, filepath.Join("..", "fixtures", "tom-and-jerry"), root)
	os.RemoveAll(filepath.Join(root, ".depbot"))
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "fixture")
	fake := t.TempDir()
	answers, err := filepath.Glob(filepath.Join("testdata", "journal-scan", "*.json"))
	if err != nil || len(answers) == 0 {
		t.Fatalf("no fake answers: %v", err)
	}
	for _, p := range answers {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fake, filepath.Base(p)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	s := &updateStand{t: t, root: root, fake: fake}
	s.reopen()
	t.Cleanup(func() { s.st.Close() })
	return s
}

// reopen starts a new process, as far as the graph can tell: every command of
// the command line opens the database and builds its Graph anew, so nothing a
// previous command left in memory (the config table a full scan installs, a
// resolver cache) is there for the next one.
func (s *updateStand) reopen() {
	s.t.Helper()
	if s.st != nil {
		s.st.Close()
	}
	st, err := store.Open(filepath.Join(s.root, ".depbot", "chronicle.db"))
	if err != nil {
		s.t.Fatal(err)
	}
	reg, err := registry.LoadDefaults()
	if err != nil {
		s.t.Fatal(err)
	}
	s.st, s.g = st, graph.New(st, reg)
}

// setAnswer replaces the fake model's answer for one file.
func (s *updateStand) setAnswer(rel string, answer map[string]any) {
	s.t.Helper()
	b, err := json.Marshal(answer)
	if err != nil {
		s.t.Fatal(err)
	}
	name := strings.ReplaceAll(rel, "/", "__") + ".json"
	if err := os.WriteFile(filepath.Join(s.fake, name), b, 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// answer reads the fake model's answer for one file.
func (s *updateStand) answer(rel string) map[string]any {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.fake, strings.ReplaceAll(rel, "/", "__")+".json"))
	if err != nil {
		s.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *updateStand) edit(rel string, change func(string) string) {
	s.t.Helper()
	p := filepath.Join(s.root, rel)
	b, err := os.ReadFile(p)
	if err != nil {
		s.t.Fatal(err)
	}
	after := change(string(b))
	if after == string(b) {
		s.t.Fatalf("%s: the edit changed nothing", rel)
	}
	if err := os.WriteFile(p, []byte(after), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *updateStand) commit(msg string) {
	s.t.Helper()
	gitIn(s.t, s.root, "commit", "-qam", msg)
}

// fullScan is `chronicle scan --full --model fake:<dir>`: the scan and the
// graph.jsonl export that follows it.
func (s *updateStand) fullScan() {
	s.t.Helper()
	s.reopen()
	_, err := scan.FullScan(context.Background(), s.g, scan.FullOptions{
		RepoRoot: s.root, ProjectPath: tjDomain, Backend: llm.NewFake(s.fake), Concurrency: 1,
	})
	if err != nil {
		s.t.Fatalf("full scan: %v", err)
	}
	s.graphUpdate()
}

// refreshExtract is `chronicle refresh`, `chronicle extract --base HEAD~1
// --model fake:<dir>` and `chronicle graph update`, through the functions the
// three commands are wrappers of.
func (s *updateStand) refreshExtract() *headless.RunResult {
	s.t.Helper()
	chronicleDir := filepath.Join(s.root, ".depbot")
	env := scan.Env{RepoDir: s.root, ManifestPath: filepath.Join(chronicleDir, "chronicle.domain.yaml")}
	s.reopen()
	if _, _, _, structuralErr, err := env.Refresh(s.g, scan.RefreshOptions{}); err != nil || structuralErr != nil {
		s.t.Fatalf("refresh: %v / structural: %v", err, structuralErr)
	}

	s.reopen()
	m, err := manifest.LoadFile(env.ManifestPath)
	if err != nil {
		s.t.Fatalf("manifest: %v", err)
	}
	o := scan.ExtractOptions{
		RepoRoot: s.root, ChronicleDir: chronicleDir, Manifest: m,
		Base: "HEAD~1", Head: "HEAD", Radius: 1, MaxFiles: 80, MaxBytes: 1 << 20,
		Backend: llm.NewFake(s.fake), Concurrency: 1,
	}
	plan, err := scan.PlanExtract(s.g, o)
	if err != nil {
		s.t.Fatalf("extract plan: %v", err)
	}
	res, err := scan.Extract(context.Background(), s.g, o, plan)
	if err != nil {
		s.t.Fatalf("extract: %v", err)
	}
	s.graphUpdate()
	return res
}

// graphUpdate is `chronicle graph update`. The export drops an edge whose end
// is not an exported node and says so; after an update that is a fact the
// graph lost, so no scenario may produce one.
func (s *updateStand) graphUpdate() {
	s.t.Helper()
	s.reopen()
	var warnings []string
	path := filepath.Join(s.root, ".depbot", "graph.jsonl")
	if _, _, err := scan.GraphUpdate(s.st, s.g.Registry(), path, false, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		s.t.Fatalf("graph update: %v", err)
	}
	for _, w := range warnings {
		if strings.Contains(w, "dangling_edge") {
			s.t.Errorf("graph update: %s", w)
		}
	}
}

// activeSets is what a reader of the graph sees: the keys of the active nodes
// and of the active edges.
type activeSets struct{ nodes, edges map[string]bool }

func (s *updateStand) active() activeSets {
	s.t.Helper()
	out := activeSets{nodes: map[string]bool{}, edges: map[string]bool{}}
	nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain})
	if err != nil {
		s.t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Status == "active" {
			out.nodes[n.NodeKey] = true
		}
	}
	on := true
	edges, err := s.st.ListEdges(store.EdgeFilter{Active: &on})
	if err != nil {
		s.t.Fatal(err)
	}
	for _, e := range edges {
		out.edges[e.EdgeKey] = true
	}
	return out
}

// setDiff returns what after gained and lost against before, sorted.
func setDiff(before, after map[string]bool) (gained, lost []string) {
	for k := range after {
		if !before[k] {
			gained = append(gained, k)
		}
	}
	for k := range before {
		if !after[k] {
			lost = append(lost, k)
		}
	}
	sort.Strings(gained)
	sort.Strings(lost)
	return gained, lost
}

// mustChange asserts the exact difference between two active sets.
func mustChange(t *testing.T, before, after activeSets, nodesGained, nodesLost, edgesGained, edgesLost []string) {
	t.Helper()
	check := func(what string, got, want []string) {
		t.Helper()
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n  got  %d:\n    %s\n  want %d:\n    %s", what,
				len(got), strings.Join(got, "\n    "), len(want), strings.Join(want, "\n    "))
		}
	}
	ng, nl := setDiff(before.nodes, after.nodes)
	eg, el := setDiff(before.edges, after.edges)
	check("active nodes gained", ng, nodesGained)
	check("active nodes lost", nl, nodesLost)
	check("active edges gained", eg, edgesGained)
	check("active edges lost", el, edgesLost)
}

// bothPaths runs one scenario on a fresh stand for each update path.
func bothPaths(t *testing.T, change func(s *updateStand), want func(t *testing.T, s *updateStand, before, after activeSets)) {
	t.Helper()
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newUpdateStand(t)
			s.fullScan()
			before := s.active()
			if len(before.nodes) < 100 || len(before.edges) < 150 {
				t.Fatalf("base scan is too small to mean anything: %d nodes, %d edges", len(before.nodes), len(before.edges))
			}
			// The base graph holds what the scenarios are about.
			for _, k := range []string{tomCallsSvc, tomCallsStatus} {
				if !before.edges[k] {
					t.Fatalf("base scan has no active edge %s", k)
				}
			}
			if !before.nodes["service:service:tom-and-jerry:tom-api"] {
				t.Fatal("base scan has no active service tom-api")
			}
			change(s)
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			want(t, s, before, s.active())
			verifyJournal(t, s.g)
		})
	}
}

// A comment appended to a file changes its blob and nothing it states.
func TestUpdatePaths_TouchChangesNothing(t *testing.T) {
	bothPaths(t, func(s *updateStand) {
		s.edit(tomClientFile, func(src string) string { return src + "// touched\n" })
		s.commit("touch")
	}, func(t *testing.T, s *updateStand, before, after activeSets) {
		mustChange(t, before, after, nil, nil, nil, nil)
	})
}

// A new call in a file is one new edge; the calls the file already made stay.
func TestUpdatePaths_NewCallAddsOnlyTheCall(t *testing.T) {
	bothPaths(t, func(s *updateStand) {
		s.edit(tomClientFile, func(src string) string {
			i := strings.LastIndex(src, "}")
			return src[:i] + "\n  async getWeapons() {\n    const response = await fetch(`${TOM_API_URL}/tom/weapons`);\n    return response.json();\n  }\n}\n"
		})
		a := s.answer(tomClientFile)
		a["facts"] = append(a["facts"].([]any), map[string]any{"kind": "http_call", "method": "GET", "target": "http://tom-api:3001/tom/weapons"})
		s.setAnswer(tomClientFile, a)
		s.commit("new call")
	}, func(t *testing.T, s *updateStand, before, after activeSets) {
		mustChange(t, before, after, nil, nil, []string{tomCallsWeapon}, nil)
	})
}

// A deleted file states nothing: the two calls only it made are retired, and
// so is the file's own node with the edges that touch it (the module that
// contains it, the service that injects it, the flows that require it). Nothing
// else changes, on either update path.
func TestUpdatePaths_DeletedFileRetiresItsFacts(t *testing.T) {
	const arena = "arena-api/src/arena/"
	lost := []string{
		tomCallsStatus, tomCallsSvc, tomBinds,
		"code:module:tom-and-jerry:" + arena + "arena-module->" + tomClientKey + ":CONTAINS",
		"code:provider:tom-and-jerry:" + arena + "arena-service->" + tomClientKey + ":INJECTS",
	}
	for _, flow := range []string{"get:/arena/history", "get:/arena/score", "post:/arena/attack", "post:/arena/trap", "ws:/watch-battle"} {
		lost = append(lost, "flow:use_case:tom-and-jerry:"+flow+"->"+tomClientKey+":REQUIRES")
	}
	bothPaths(t, func(s *updateStand) {
		gitIn(s.t, s.root, "rm", "-q", tomClientFile)
		s.commit("delete the client")
	}, func(t *testing.T, s *updateStand, before, after activeSets) {
		mustChange(t, before, after, nil, []string{tomClientKey}, nil, lost)
	})
}

// An endpoint method removed from a controller leaves the graph with the flow
// derived from it, and with nothing else.
func TestUpdatePaths_RemovedEndpointIsRetired(t *testing.T) {
	const file = "arena-api/src/arena/arena.controller.ts"
	const endpoint = "contract:endpoint:tom-and-jerry:get:/arena/score"
	const flow = "flow:use_case:tom-and-jerry:get:/arena/score"
	bothPaths(t, func(s *updateStand) {
		s.edit(file, func(src string) string {
			return strings.Replace(src, "  @Get('score')\n  getScore() {\n    return this.arenaService.getScore();\n  }\n", "", 1)
		})
		a := s.answer(file)
		var kept []any
		for _, f := range a["facts"].([]any) {
			if f.(map[string]any)["target"] != "/arena/score" {
				kept = append(kept, f)
			}
		}
		a["facts"] = kept
		s.setAnswer(file, a)
		s.commit("remove GET /arena/score")
	}, func(t *testing.T, s *updateStand, before, after activeSets) {
		nodesGained, nodesLost := setDiff(before.nodes, after.nodes)
		if strings.Join(nodesLost, "\n") != endpoint+"\n"+flow {
			t.Errorf("active nodes lost:\n    %s\n  want the endpoint and its flow", strings.Join(nodesLost, "\n    "))
		}
		if len(nodesGained) > 0 {
			t.Errorf("active nodes gained: %v", nodesGained)
		}
		edgesGained, edgesLost := setDiff(before.edges, after.edges)
		if len(edgesGained) > 0 {
			t.Errorf("active edges gained: %v", edgesGained)
		}
		if len(edgesLost) == 0 {
			t.Error("no edge was retired")
		}
		// Every retired edge touches the endpoint or its flow.
		for _, k := range edgesLost {
			if !strings.Contains(k, endpoint) && !strings.Contains(k, flow) {
				t.Errorf("retired an edge that is not the endpoint's: %s", k)
			}
		}
		exposes := "code:controller:tom-and-jerry:arena-api/src/arena/arena-controller->" + endpoint + ":EXPOSES_ENDPOINT"
		if after.edges[exposes] {
			t.Errorf("%s is still active", exposes)
		}
	})
}

// The answers a real model gave on this fixture: a package manifest declares
// its service, a client states the same call twice (the http call and
// calls_service), a module names the service as its parent. The http call's
// host is the domain's own service; no placeholder for it may be left behind
// with edges on it, and the journal must replay to the live graph after the
// scan and after a rescan that re-reads the clients.
func TestJournalVerify_AfterScanWithSiblingServiceCalls(t *testing.T) {
	s := newUpdateStand(t)
	for _, svc := range []string{"tom-api", "jerry-api"} {
		s.setAnswer(svc+"/package.json", map[string]any{"status": "extracted", "facts": []any{
			map[string]any{"kind": "declares_service", "to": svc},
		}})
	}
	s.setAnswer("tom-api/src/tom/tom.module.ts", map[string]any{"status": "extracted", "from_type": "module", "facts": []any{
		map[string]any{"kind": "parent", "to": "tom-api", "reason": "module file under tom-api/"},
	}})
	s.setAnswer(tomClientFile, map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://tom-api:3001/tom/status"},
		map[string]any{"kind": "calls_service", "method": "getStatus", "to": "tom-api"},
	}})
	s.setAnswer("arena-api/src/arena/jerry.client.ts", map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://jerry-api:3002/jerry/status"},
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://jerry-api:3002/jerry/traps"},
		map[string]any{"kind": "calls_service", "method": "getStatus", "to": "jerry-api"},
	}})
	s.setAnswer("spectators-api/src/spectators/spectator.service.ts", map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://tom-api:3001/tom/status"},
		map[string]any{"kind": "calls_service", "method": "none", "to": "tom-api"},
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://jerry-api:3002/jerry/status"},
		map[string]any{"kind": "calls_service", "method": "none", "to": "jerry-api"},
	}})

	noPlaceholderEdges := func() {
		t.Helper()
		on := true
		edges, err := s.st.ListEdges(store.EdgeFilter{Active: &on})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			for _, svc := range []string{"tom-api", "jerry-api"} {
				if strings.Contains(e.EdgeKey, "service:external_system:tom-and-jerry:"+svc) {
					t.Errorf("active edge on the placeholder of the domain's own service: %s", e.EdgeKey)
				}
			}
		}
	}

	s.fullScan()
	after := s.active()
	for _, k := range []string{
		tomCallsSvc,
		tomClientKey[:len(tomClientKey)-len("tom-client")] + "jerry-client->service:service:tom-and-jerry:jerry-api:CALLS_SERVICE",
		"code:provider:tom-and-jerry:spectators-api/src/spectators/spectator-service->service:service:tom-and-jerry:tom-api:CALLS_SERVICE",
		"service:service:tom-and-jerry:tom-api->code:module:tom-and-jerry:tom-api/src/tom/tom-module:CONTAINS",
	} {
		if !after.edges[k] {
			t.Errorf("no active edge %s", k)
		}
	}
	noPlaceholderEdges()
	verifyJournal(t, s.g)

	// Rescan: the clients are read again and state the same.
	for _, rel := range []string{tomClientFile, "arena-api/src/arena/jerry.client.ts", "spectators-api/src/spectators/spectator.service.ts"} {
		s.edit(rel, func(src string) string { return src + "// touched\n" })
	}
	s.commit("touch the clients")
	s.fullScan()
	mustChange(t, after, s.active(), nil, nil, nil, nil)
	noPlaceholderEdges()
	verifyJournal(t, s.g)
}

// A service that becomes a node only after the call to it was resolved: the
// call is first resolved while the callee has no manifest (and so no active
// service: it lost its caller, then its manifest), the manifest arrives in the
// same commit as the call, and the dependency pass
// declares the service after the model's readings were resolved. The call then
// sits on a placeholder whose twin on the service already exists from the
// scans before, and the merge pass has to fold one into the other. The journal
// must replay to the live graph after every step, and after a rescan.
func TestJournalVerify_ServiceDeclaredAfterItsCaller(t *testing.T) {
	const svc = "service:service:tom-and-jerry:tom-api"
	const placeholderCall = tomClientKey + "->service:external_system:tom-and-jerry:tom-api:CALLS_SERVICE"
	s := newUpdateStand(t)
	withCall := s.answer(tomClientFile)

	s.fullScan()
	base := s.active()
	if !base.nodes[svc] || !base.edges[tomCallsSvc] {
		t.Fatalf("base scan: service active=%v, call active=%v", base.nodes[svc], base.edges[tomCallsSvc])
	}
	verifyJournal(t, s.g)

	// The only caller of the service stops calling it.
	s.edit(tomClientFile, func(src string) string {
		return strings.Replace(src, "const response = await fetch(`${TOM_API_URL}/tom/status`);", "const response = await Promise.resolve(new Response('{}'));", 1)
	})
	s.setAnswer(tomClientFile, map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{}})
	s.commit("the caller stops calling tom-api")
	s.fullScan()
	if a := s.active(); a.edges[tomCallsSvc] || !a.nodes[svc] {
		t.Fatalf("after the call was removed: call active=%v, service active=%v", a.edges[tomCallsSvc], a.nodes[svc])
	}
	verifyJournal(t, s.g)

	// Then the service loses its manifest.
	gitIn(t, s.root, "rm", "-q", "tom-api/package.json")
	s.commit("tom-api loses its manifest")
	s.fullScan()
	gone := s.active()
	if gone.nodes[svc] || gone.edges[tomCallsSvc] {
		t.Fatalf("after the removal: service active=%v, call active=%v — the scenario needs both gone", gone.nodes[svc], gone.edges[tomCallsSvc])
	}
	verifyJournal(t, s.g)

	// Both come back in one commit: the call is resolved before the
	// dependency pass declares the service again.
	gitIn(t, s.root, "checkout", "-q", "HEAD~2", "--", "tom-api/package.json", tomClientFile)
	s.setAnswer(tomClientFile, withCall)
	s.commit("tom-api and the call come back")
	s.fullScan()
	back := s.active()
	if !back.nodes[svc] {
		t.Errorf("the service did not come back")
	}
	if !back.edges[tomCallsSvc] {
		t.Errorf("the call to the service did not come back")
	}
	if back.edges[placeholderCall] {
		t.Errorf("the call is active on the placeholder")
	}
	// The scenario is only worth its name if the merge pass had to fold: the
	// placeholder edge was written and then switched off.
	if e, err := s.st.GetEdgeByKey(placeholderCall); err != nil || e.Active {
		t.Fatalf("the merge fallback was not reached: placeholder edge %v, err %v", e, err)
	}
	mustChange(t, base, back, nil, nil, nil, nil)
	verifyJournal(t, s.g)

	// A rescan that reads the caller again changes nothing.
	s.edit(tomClientFile, func(src string) string { return src + "// touched\n" })
	s.commit("touch the caller")
	s.fullScan()
	mustChange(t, back, s.active(), nil, nil, nil, nil)
	verifyJournal(t, s.g)
}

// A model that states an `injects` whose target is a relative import specifier
// ("./lib/helper.ts") rather than a class name: the stem node the resolver
// mints for it and the edge that points at it must go by one key. The key of a
// specifier that starts with "./" used to normalize in two steps ("/lib/helper-ts",
// then "lib/helper-ts"): the node was stored under the second spelling, the
// edge event named the first, and the replay found no such node.
func TestJournalVerify_InjectsTargetIsRelativePathSpecifier(t *testing.T) {
	s := newUpdateStand(t)
	s.setAnswer(tomClientFile, map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "injects", "to": "./lib/helper.ts"},
		map[string]any{"kind": "injects", "to": "../shared/clock.ts"},
	}})
	s.fullScan()

	on := true
	edges, err := s.st.ListEdges(store.EdgeFilter{Active: &on, EdgeType: "INJECTS"})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range edges {
		if !strings.HasPrefix(e.EdgeKey, tomClientKey+"->") {
			continue
		}
		if !strings.Contains(e.EdgeKey, "helper-ts") && !strings.Contains(e.EdgeKey, "clock-ts") {
			continue
		}
		found++
		to, err := s.st.GetNodeByID(e.ToNodeID)
		if err != nil {
			t.Fatal(err)
		}
		if want := tomClientKey + "->" + to.NodeKey + ":INJECTS"; e.EdgeKey != want {
			t.Errorf("edge %s points at node %s: the edge names another key", e.EdgeKey, to.NodeKey)
		}
	}
	if found != 2 {
		t.Fatalf("the scenario needs both injects edges, got %d", found)
	}
	verifyJournal(t, s.g)
}

// A package whose name is also the stem of a source file (the root manifest is
// "tom-api", and some client file is tom-api.ts). The package the manifest
// publishes is a package: it gets its own node, and the PUBLISHES edge stands
// on it. Folding the package into the like-named file put the edge on the file
// while its event named a package node that was never written.
func TestJournalVerify_PackageNamedLikeASourceFile(t *testing.T) {
	s := newUpdateStand(t)
	const rel = "arena-api/src/arena/tom-api.ts"
	if err := os.WriteFile(filepath.Join(s.root, rel), []byte("export const tomApiName = 'tom';\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.setAnswer(rel, map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
		map[string]any{"kind": "import", "to": "./tom.client", "symbols": []any{"TomClient"}},
	}})
	gitIn(t, s.root, "add", rel)
	s.commit("a source file named like the package")
	s.fullScan()

	const pkg = "code:package:tom-and-jerry:npm:tom-api"
	const publishes = "service:service:tom-and-jerry:tom-api->" + pkg + ":PUBLISHES"
	n, err := s.st.GetNodeByKey(pkg)
	if err != nil || n.Status != "active" {
		t.Fatalf("no active package node %s: %v", pkg, err)
	}
	e, err := s.st.GetEdgeByKey(publishes)
	if err != nil {
		t.Fatalf("no edge %s: %v", publishes, err)
	}
	if e.ToNodeID != n.NodeID {
		to, _ := s.st.GetNodeByID(e.ToNodeID)
		t.Errorf("the PUBLISHES edge stands on %v, want the package node", to.NodeKey)
	}
	verifyJournal(t, s.g)
}

// newRepoStand is an updateStand over a repository made of the given files
// instead of the fixture, with one fake answer per file.
func newRepoStand(t *testing.T, files map[string]string, answers map[string]map[string]any) *updateStand {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "base")
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	s := &updateStand{t: t, root: root, fake: t.TempDir()}
	s.setAnswer("default", map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
	for rel, a := range answers {
		s.setAnswer(rel, a)
	}
	s.reopen()
	t.Cleanup(func() { s.st.Close() })
	return s
}

// The merge request the acceptance stand could not build: a C# client class
// gains a method, and on the re-read the model calls the file a "service" and
// states the class's calls to its own methods as calls_service to itself.
//
// "service" is the registry's provider. The file's own facts were keyed through
// the registry and a reference to the class by name was not, so the file's node
// was re-keyed provider -> service -> provider within one resolve; the call to
// itself was written twice as an edge from the node to itself under two
// spellings, and the next re-key brought both rows to one edge key ("RekeyNode:
// edge_key recompute: UNIQUE constraint failed").
//
// On both update paths the node keeps its key, a class that calls itself gains
// no edge, and the journal replays to the live graph.
func TestUpdatePaths_FileTypeStatedOutsideTheRegistry(t *testing.T) {
	const client = "Services/PricingClient.cs"
	const controller = "Controllers/OrdersController.cs"
	const clientKey = "code:provider:tom-and-jerry:services/pricing-client"
	const injects = "code:controller:tom-and-jerry:controllers/orders-controller->" + clientKey + ":INJECTS"
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, map[string]string{
				"SalesApi.csproj": "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <PropertyGroup>\n    <AssemblyName>SalesApi</AssemblyName>\n  </PropertyGroup>\n</Project>\n",
				client:            "namespace SalesApi.Services;\n\npublic class PricingClient\n{\n    private readonly HttpClient _http;\n    public PricingClient(HttpClient http) => _http = http;\n    public async Task<PriceQuote> GetQuoteAsync(string sku) =>\n        (await _http.GetFromJsonAsync<PriceQuote>($\"/prices/{sku}\"))!;\n}\n",
				controller:        "namespace SalesApi.Controllers;\n\n[ApiController]\n[Route(\"orders\")]\npublic class OrdersController : ControllerBase\n{\n    private readonly PricingClient _pricing;\n    public OrdersController(PricingClient pricing) => _pricing = pricing;\n\n    [HttpGet]\n    public IActionResult List() => Ok();\n}\n",
			}, map[string]map[string]any{
				client: {"status": "extracted", "from_type": "provider", "facts": []any{
					map[string]any{"kind": "injects", "to": "HttpClient"},
					map[string]any{"kind": "http_call", "method": "GET", "target": "/prices/{sku}"},
				}},
				controller: {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
					map[string]any{"kind": "injects", "to": "PricingClient"},
				}},
			})
			s.fullScan()
			before := s.active()
			if !before.nodes[clientKey] || !before.edges[injects] {
				t.Fatalf("base scan lacks %s or %s", clientKey, injects)
			}
			verifyJournal(t, s.g)

			s.edit(client, func(src string) string {
				i := strings.LastIndex(src, "}")
				return src[:i] + "    public async Task<List<PriceQuote>> GetHistoryAsync(string sku) =>\n        (await _http.GetFromJsonAsync<List<PriceQuote>>($\"/prices/{sku}/history\"))!;\n}\n"
			})
			s.setAnswer(client, map[string]any{"status": "extracted", "from_type": "service", "facts": []any{
				map[string]any{"kind": "injects", "to": "HttpClient"},
				map[string]any{"kind": "calls_service", "method": "GetQuoteAsync", "to": "PricingClient"},
				map[string]any{"kind": "calls_service", "method": "GetHistoryAsync", "to": "PricingClient"},
				map[string]any{"kind": "http_call", "method": "GET", "target": "/prices/{sku}"},
				map[string]any{"kind": "http_call", "method": "GET", "target": "/prices/{sku}/history"},
			}})
			s.commit("ask pricing-api for the history")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			after := s.active()
			ng, nl := setDiff(before.nodes, after.nodes)
			eg, el := setDiff(before.edges, after.edges)
			if !after.nodes[clientKey] || !after.edges[injects] {
				t.Errorf("after the update the graph lacks %s or %s", clientKey, injects)
			}
			// the one change is the new call the edit states: an outbound call to a
			// path nobody of the repository serves (spec W6), an edge of its own
			const history = clientKey + "->contract:endpoint:tom-and-jerry:get:/prices/:sku/history:CALLS_ENDPOINT"
			var egOther []string
			for _, e := range eg {
				if e != history {
					egOther = append(egOther, e)
				}
			}
			if len(ng) != 0 || len(nl) != 0 || len(egOther) != 0 || len(el) != 0 {
				t.Errorf("the update changed the graph: nodes +%v -%v, edges +%v -%v", ng, nl, egOther, el)
			}
			for k := range after.nodes {
				if strings.HasSuffix(k, ":services/pricing-client") && k != clientKey {
					t.Errorf("the file has a second node: %s", k)
				}
			}
			on := true
			edges, err := s.st.ListEdges(store.EdgeFilter{Active: &on})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range edges {
				if e.FromNodeID == e.ToNodeID {
					t.Errorf("active edge from a node to itself: %s", e.EdgeKey)
				}
			}
			verifyJournal(t, s.g)
		})
	}
}

// A file whose reading states no type for the file while one of its facts does
// (an endpoint, from a controller), and whose class is named by itself and by
// a controller that injects it. The file's own facts and a reference by name
// derived the type separately, so the node was re-keyed provider -> controller
// -> provider … four times in the first scan and twice more in the next, and
// ended under another key than the same answer with the type on the file.
//
// Through two full scans: no node_rekey event at all, one node under the key
// the file-level variant gives, and a journal that replays to the live graph
// after each scan.
func TestFullScanTwice_FileTypeStatedOnlyByAFact(t *testing.T) {
	const client = "Services/PricingClient.cs"
	const controller = "Controllers/OrdersController.cs"
	const clientKey = "code:controller:tom-and-jerry:services/pricing-client"
	clientFacts := []any{
		map[string]any{"kind": "endpoint", "method": "GET", "target": "/prices", "from_type": "controller"},
		map[string]any{"kind": "calls_service", "method": "GetQuoteAsync", "to": "PricingClient"},
		map[string]any{"kind": "calls_service", "method": "GetHistoryAsync", "to": "PricingClient"},
	}
	for name, clientAnswer := range map[string]map[string]any{
		"type on a fact":   {"status": "extracted", "facts": clientFacts},
		"type on the file": {"status": "extracted", "from_type": "controller", "facts": clientFacts},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRepoStand(t, map[string]string{
				"SalesApi.csproj": "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <PropertyGroup>\n    <AssemblyName>SalesApi</AssemblyName>\n  </PropertyGroup>\n</Project>\n",
				client:            "namespace SalesApi.Services;\n\npublic class PricingClient\n{\n    private readonly HttpClient _http;\n    public PricingClient(HttpClient http) => _http = http;\n    public async Task<PriceQuote> GetQuoteAsync(string sku) =>\n        (await _http.GetFromJsonAsync<PriceQuote>($\"/prices/{sku}\"))!;\n    public Task<PriceQuote> GetHistoryAsync(string sku) => GetQuoteAsync(sku);\n}\n",
				controller:        "namespace SalesApi.Controllers;\n\n[ApiController]\n[Route(\"orders\")]\npublic class OrdersController : ControllerBase\n{\n    private readonly PricingClient _pricing;\n    public OrdersController(PricingClient pricing) => _pricing = pricing;\n\n    [HttpGet]\n    public IActionResult List() => Ok();\n}\n",
			}, map[string]map[string]any{
				client: clientAnswer,
				controller: {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
					map[string]any{"kind": "injects", "to": "PricingClient"},
				}},
			})
			for _, scan := range []string{"first scan", "second scan"} {
				s.fullScan()
				var rekeys int
				if err := s.st.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey'`, &rekeys); err != nil {
					t.Fatal(err)
				}
				if rekeys != 0 {
					t.Errorf("%s: %d node_rekey events in the journal, want 0", scan, rekeys)
				}
				nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain})
				if err != nil {
					t.Fatal(err)
				}
				var keys []string
				for _, n := range nodes {
					if strings.HasSuffix(n.NodeKey, ":services/pricing-client") {
						keys = append(keys, n.NodeKey)
					}
				}
				if len(keys) != 1 || keys[0] != clientKey {
					t.Errorf("%s: nodes of %s = %v, want [%s]", scan, client, keys, clientKey)
				}
				on := true
				edges, err := s.st.ListEdges(store.EdgeFilter{Active: &on})
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range edges {
					if e.FromNodeID == e.ToNodeID {
						t.Errorf("%s: active edge from a node to itself: %s", scan, e.EdgeKey)
					}
				}
				verifyJournal(t, s.g)
			}
		})
	}
}
