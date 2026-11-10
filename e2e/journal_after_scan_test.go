package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// verifyJournal runs the same validator as `chronicle journal verify`.
func verifyJournal(t *testing.T, g *graph.Graph) {
	t.Helper()
	res, err := g.VerifyJournal()
	if err != nil {
		t.Fatal(err)
	}
	if res.NoJournal {
		t.Fatal("no journal written")
	}
	if d := res.Diff; !d.Clean() {
		t.Errorf("replay diverges from live db (%d only-live, %d only-replay, %d changed)\n%s",
			len(d.OnlyInA), len(d.OnlyInB), len(d.Changed), d.String())
	}
}

// A scan, and a rescan that retires one fact and revives another, must leave a
// journal that replays to the live graph.
func TestJournalVerify_AfterFullScan(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	root := t.TempDir()
	src := filepath.Join("..", "fixtures", "tom-and-jerry")
	copyTree(t, src, root)
	os.RemoveAll(filepath.Join(root, ".depbot"))
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "fixture")

	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	st, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg, err := registry.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New(st, reg)
	backend := llm.NewFake(filepath.Join("testdata", "journal-scan"))
	opts := scan.FullOptions{RepoRoot: root, ProjectPath: "tom-and-jerry", Backend: backend, Concurrency: 1}

	if _, err := scan.FullScan(context.Background(), g, opts); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	const topicKey = "contract:topic:tom-and-jerry:battle-started"
	const notifKey = "code:provider:tom-and-jerry:spectators-api/src/spectators/notification-service"
	// The invented topic is rejected: its edge is off before the journal is read.
	mustStatus(t, g, topicKey, "stale")
	verifyJournal(t, g)

	const producerEdge = "code:provider:tom-and-jerry:arena-api/src/arena/battle-result-producer->contract:topic:tom-and-jerry:battle-results:PUBLISHES_TOPIC"
	mustEdgeActive(t, g, producerEdge, true)

	// Second run: the producer loses its topic literal, so the model restating
	// the fact is rejected by the verifier and the edge is retired while the
	// topic stays active (two consumers still state it); the previously
	// invented battle-started topic becomes true (its node is revived).
	edit := func(rel, from, to string) {
		p := filepath.Join(root, rel)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), from) {
			t.Fatalf("%s has no %q", rel, from)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), from, to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit("arena-api/src/arena/battle-result.producer.ts", "'battle-results'", "process.env.RESULT_TOPIC")
	edit("arena-api/src/arena/arena.service.ts", "const tom = await", "const topic = 'battle-started';\n    const tom = await")
	// Two files go away: the node and edges only they backed are retired.
	gitIn(t, root, "rm", "-q", "spectators-api/src/spectators/notification.service.ts", "arena-api/src/arena/tom.client.ts")
	gitIn(t, root, "commit", "-qam", "change topics")

	if _, err := scan.FullScan(context.Background(), g, opts); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	mustStatus(t, g, topicKey, "active")
	mustStatus(t, g, notifKey, "stale")
	mustEdgeActive(t, g, producerEdge, false)
	mustStatus(t, g, "contract:topic:tom-and-jerry:battle-results", "active")
	verifyJournal(t, g)
}

func mustStatus(t *testing.T, g *graph.Graph, key, want string) {
	t.Helper()
	n, err := g.Store().GetNodeByKey(key)
	if err != nil {
		t.Fatalf("node %s: %v", key, err)
	}
	if n.Status != want {
		t.Errorf("node %s status = %s, want %s (the scenario no longer exercises its path)", key, n.Status, want)
	}
}

func mustEdgeActive(t *testing.T, g *graph.Graph, key string, want bool) {
	t.Helper()
	e, err := g.Store().GetEdgeByKey(key)
	if err != nil {
		t.Fatalf("edge %s: %v", key, err)
	}
	if e.Active != want {
		t.Errorf("edge %s active = %v, want %v", key, e.Active, want)
	}
}
