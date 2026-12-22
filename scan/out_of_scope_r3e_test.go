package scan

import (
	"context"
	"github.com/alexdx2/chronicle-core/store"
	"strings"
	"testing"
)

func r3eActiveWith(t *testing.T, e *scanEnv, fragment string) []string {
	t.Helper()
	var out []string
	for k, st := range r3dNodes(t, e) {
		if st == "active" && strings.Contains(k, fragment) {
			out = append(out, k)
		}
	}
	return out
}

// Item 58: the route engine adds a composed route of a file with no coverage row (a file the profile dropped
// or whose extraction failed), but never of a file the domain's manifest scope excludes. Retirement and a fresh
// scan agree: the excluded file's endpoint stays retired when an unrelated in-scope file is scanned again.
func TestOutOfScope_TheRouteEngineDoesNotAddRoutesOfAnExcludedFile(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"legacy/old.ts": "route('GET', '/legacy/ping', a)\n",
		"src/new.ts":    "route('GET', '/fresh', b)\n",
	}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [typescript]\n")
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{
		"legacy/old.ts": r3dAnswer("/legacy/ping"),
		"src/new.ts":    r3dAnswer("/fresh"),
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if len(r3eActiveWith(t, e, "/legacy/ping")) == 0 {
		t.Fatalf("setup: %v", r3dNodes(t, e))
	}

	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/**/*.ts\"]\ntech: [typescript]\n")
	head := commitAllT(t, e.root, "narrow")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	if _, _, _, err := env.VerifyPhase(e.g, "d", head, head, true); err != nil {
		t.Fatal(err)
	}
	if got := r3eActiveWith(t, e, "/legacy/ping"); len(got) != 0 {
		t.Fatalf("the sweep left %v", got)
	}

	writeT(t, e.root, "src/new.ts", "route('GET', '/fresh', b)\n// touched\n")
	commitAllT(t, e.root, "edit an unrelated file")
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if got := r3eActiveWith(t, e, "legacy"); len(got) != 0 {
		t.Errorf("scan --full brought back facts of the excluded file: %v", got)
	}
	afterEdit := r3dNodes(t, e)

	// a fresh scan under the narrowed manifest gives the same
	f := newScanRepoT(t, map[string]string{
		"legacy/old.ts": "route('GET', '/legacy/ping', a)\n",
		"src/new.ts":    "route('GET', '/fresh', b)\n// touched\n",
	}, false)
	writeT(t, f.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/**/*.ts\"]\ntech: [typescript]\n")
	commitAllT(t, f.root, "manifest")
	if _, err := FullScan(context.Background(), f.g, fullOpts(f, b)); err != nil {
		t.Fatal(err)
	}
	if got := r3eActiveWith(t, f, "legacy"); len(got) != 0 {
		t.Errorf("a fresh scan under the narrowed manifest holds %v", got)
	}
	var fresh, edited []string
	for k, st := range r3dNodes(t, f) {
		if st == "active" {
			fresh = append(fresh, k)
		}
	}
	for k, st := range afterEdit {
		if st == "active" {
			edited = append(edited, k)
		}
	}
	if len(fresh) != len(edited) {
		t.Errorf("history matters: fresh scan %v, narrowed graph %v", fresh, edited)
	}
}

// Item 62: a producer whose channel name comes from configuration keeps an active PUBLISHES_TOPIC edge after its
// file leaves the scope: the configuration row the producer's reading wrote is anchored at appsettings.json, out
// of the file supersede's reach. The retirement leaves no active edge whose from-node it retired.
func TestOutOfScope_ProducerWithConfigChannelLeavesNoActiveEdge(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"appsettings.json":        "{ \"Kafka\": { \"Topics\": { \"Orders\": \"orders\" } } }\n",
		"Kafka/OrdersProducer.cs": "class P { async Task F(IConfiguration _cfg) { await _producer.ProduceAsync(_cfg[\"Kafka:Topics:Orders\"], msg); } }\n",
		"Other/Keep.cs":           "class Keep { }\n",
	}, false)
	manifest := func(inc string) string {
		return "domains:\n  d:\n    scan:\n      include: [" + inc + "]\ntech: [dotnet]\n"
	}
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", manifest(`"**/*.cs"`))
	commitAllT(t, e.root, "manifest")
	b := &answerBackend{answers: map[string]string{
		"Kafka/OrdersProducer.cs": `{"status":"extracted","from_type":"service","facts":[{"kind":"produces","to":"Kafka:Topics:Orders","from_type":"service"}]}`,
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	publishes := func() []string {
		var out []string
		edges, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
		if err != nil {
			t.Fatal(err)
		}
		for _, ed := range edges {
			if ed.Active {
				out = append(out, ed.EdgeKey)
			}
		}
		return out
	}
	if len(publishes()) != 1 {
		t.Fatalf("setup: active PUBLISHES_TOPIC edges %v", publishes())
	}

	// What a graph restored from an older scan holds: the edge stands on the configuration-value row the
	// producer's own reading wrote (anchored at appsettings.json) and on nothing at the producer's file.
	if err := e.s.Exec(`UPDATE graph_evidence SET evidence_status = 'superseded' WHERE file_path = 'Kafka/OrdersProducer.cs'
		AND edge_id IN (SELECT edge_id FROM graph_edges WHERE edge_type = 'PUBLISHES_TOPIC')`); err != nil {
		t.Fatal(err)
	}
	if len(publishes()) != 1 {
		t.Fatalf("setup: the edge went with the row: %v", publishes())
	}
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", manifest(`"Other/**"`))
	commitAllT(t, e.root, "narrow")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	// the retirement alone, before the sweep's verification phase can stale the configuration row
	head := gitT(t, e.root, "rev-parse", "HEAD")
	gone, err := env.outOfScopePaths(e.s, "d", head)
	if err != nil || len(gone) == 0 {
		t.Fatalf("out of scope paths %v: %v", gone, err)
	}
	if _, err := e.g.RetireOutOfScopeFiles("d", head, gone); err != nil {
		t.Fatal(err)
	}
	if got := publishes(); len(got) != 0 {
		t.Errorf("an active PUBLISHES_TOPIC edge outlives its retired producer: %v", got)
	}
	nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "d", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.FilePath == "Kafka/OrdersProducer.cs" {
			t.Errorf("node of the excluded producer is active: %s", n.NodeKey)
		}
	}
}
