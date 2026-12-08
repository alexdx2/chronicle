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
	"github.com/alexdx2/chronicle-core/verify"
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

// Scans that retire deleted facts and change channel grades must leave a
// journal that replays to the live graph.
func TestJournalVerify_AfterFullScan(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	root := t.TempDir()
	src := filepath.Join("..", "fixtures", "tom-and-jerry")
	copyTree(t, src, root)
	edit := func(rel, from, to string) {
		t.Helper()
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
	const producerFile = "arena-api/src/arena/battle-result.producer.ts"
	edit(producerFile, "// In production: this.kafka.producer.send({ topic: TOPIC, messages: [...] })",
		"await this.kafka.producer.send({ topic: 'battle-results', messages: [] });")
	// a channel needs a call on a value from outside the repository (spec W9 H2): the producer's client is imported
	edit(producerFile, "import { Injectable } from '@nestjs/common';", "import { Injectable } from '@nestjs/common'; import { kafka } from 'kafka-client';")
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
	mustChannelGrade := func(key, want string) {
		t.Helper()
		edge, err := st.GetEdgeByKey(key)
		if err != nil || !edge.Active {
			t.Fatalf("want %s active, got %+v (%v)", key, edge, err)
		}
		rows, err := st.ListEvidenceByEdge(edge.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if (row.EvidenceStatus == "valid" || row.EvidenceStatus == "revalidated") &&
				verify.IsChannelNameAssertion(row.AssertionKind, []byte(row.Assertion)) {
				if row.VerificationStatus != want {
					t.Errorf("edge %s grade = %s, want %s", key, row.VerificationStatus, want)
				}
				return
			}
		}
		t.Errorf("edge %s has no live model channel assertion", key)
	}

	if _, err := scan.FullScan(context.Background(), g, opts); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	const topicKey = "contract:topic:tom-and-jerry:battle-started"
	const startedEdge = "code:provider:tom-and-jerry:arena-api/src/arena/arena-service->" + topicKey + ":PUBLISHES_TOPIC"
	const producerEdge = "code:provider:tom-and-jerry:arena-api/src/arena/battle-result-producer->contract:topic:tom-and-jerry:battle-results:PUBLISHES_TOPIC"
	const notifKey = "code:provider:tom-and-jerry:spectators-api/src/spectators/notification-service"
	mustStatus(t, g, topicKey, "active")
	// The model restates battle-started with no line. The file only has
	// publish(event), a computed name, so the claim is inconclusive, not unsupported.
	mustChannelGrade(startedEdge, "unsupported")
	mustChannelGrade(producerEdge, "verified")
	verifyJournal(t, g)

	// The producer changes destinations while the model keeps its old answer.
	// A new publish call confirms the previously unsupported battle-started claim.
	edit(producerFile, "topic: 'battle-results'", "topic: 'battle-results-v2'")
	edit("arena-api/src/arena/arena.service.ts", "import { Injectable } from '@nestjs/common';", "import { Injectable } from '@nestjs/common'; import { kafka } from 'kafka-client';")
	edit("arena-api/src/arena/arena.service.ts", "const tom = await",
		"await kafka.producer.send({ channel: 'battle-started' });\n    const tom = await")
	// Two files go away: the node and edges only they backed are retired.
	gitIn(t, root, "rm", "-q", "spectators-api/src/spectators/notification.service.ts", "arena-api/src/arena/tom.client.ts")
	gitIn(t, root, "commit", "-qam", "change topics")

	if _, err := scan.FullScan(context.Background(), g, opts); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	mustStatus(t, g, topicKey, "active")
	mustChannelGrade(startedEdge, "verified")
	mustChannelGrade(producerEdge, "unverified")
	mustStatus(t, g, notifKey, "stale")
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
