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

	"github.com/alexdx2/chronicle-core/gitutil"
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
	st, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	s := &updateStand{t: t, root: root, fake: fake, st: st, g: graph.New(st, reg)}
	return s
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

// fullScan is `chronicle scan --full --model fake:<dir>`.
func (s *updateStand) fullScan() {
	s.t.Helper()
	_, err := scan.FullScan(context.Background(), s.g, scan.FullOptions{
		RepoRoot: s.root, ProjectPath: tjDomain, Backend: llm.NewFake(s.fake), Concurrency: 1,
	})
	if err != nil {
		s.t.Fatalf("full scan: %v", err)
	}
}

// refreshExtract is `chronicle refresh` followed by `chronicle extract --base
// HEAD~1 --model fake:<dir>`: the calls the two commands make, in their order.
func (s *updateStand) refreshExtract() *headless.RunResult {
	s.t.Helper()
	chronicleDir := filepath.Join(s.root, ".depbot")
	env := scan.Env{RepoDir: s.root, ManifestPath: filepath.Join(chronicleDir, "chronicle.domain.yaml")}
	rev, err := env.RefreshBase(s.st)
	if err != nil {
		s.t.Fatalf("refresh base: %v", err)
	}
	head, err := gitutil.Run(s.root, "rev-parse", "HEAD")
	if err != nil {
		s.t.Fatal(err)
	}
	head = strings.TrimSpace(head)
	if _, _, _, err := env.VerifyPhase(s.g, rev.DomainKey, rev.GitAfterSHA, head, false); err != nil {
		s.t.Fatalf("refresh, phase 1: %v", err)
	}
	if _, err := env.StructuralPhase(s.g, rev.DomainKey, head, 0, false); err != nil {
		s.t.Fatalf("refresh, phase 2: %v", err)
	}

	m, err := manifest.LoadFile(env.ManifestPath)
	if err != nil {
		s.t.Fatalf("manifest: %v", err)
	}
	if len(m.Domains) != 1 {
		s.t.Fatalf("manifest has %d domains", len(m.Domains))
	}
	domain := m.Domains[0].Name
	scanCfg, ok := m.ScanConfigFor(domain)
	if !ok {
		merged := m.MergedScanConfig()
		scanCfg = &merged
	}
	plan, err := headless.BuildPlan(headless.PlanInput{
		G: s.g, RepoRoot: s.root, Domain: domain, Scan: scanCfg,
		Base: "HEAD~1", Head: "HEAD", Radius: 1, MaxFiles: 80, MaxBytes: 1 << 20,
	})
	if err != nil {
		s.t.Fatalf("extract plan: %v", err)
	}
	if err := scan.UseConfigHosts(s.g, s.root, m, domain); err != nil {
		s.t.Fatalf("extract config: %v", err)
	}
	res, err := headless.Run(context.Background(), headless.RunInput{
		G: s.g, RepoRoot: s.root, ChronicleDir: chronicleDir, Domain: domain, Manifest: m,
		HeadSHA: head, Files: plan.Paths(), Backend: llm.NewFake(s.fake), Concurrency: 1,
	})
	if err != nil {
		s.t.Fatalf("extract: %v", err)
	}
	return res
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

// A deleted file states nothing: the two calls only it made are retired.
func TestUpdatePaths_DeletedFileRetiresItsFacts(t *testing.T) {
	bothPaths(t, func(s *updateStand) {
		gitIn(s.t, s.root, "rm", "-q", tomClientFile)
		s.commit("delete the client")
	}, func(t *testing.T, s *updateStand, before, after activeSets) {
		mustChange(t, before, after, nil, nil, nil, []string{tomCallsStatus, tomCallsSvc})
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
