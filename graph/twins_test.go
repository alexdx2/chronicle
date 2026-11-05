package graph

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

func newNameTwinGraph(t *testing.T) (*Graph, *store.Store, int64) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)
	revID, _ := s.CreateRevision("d", "scan_twins", "", "manual", "full", "{}")
	return g, s, revID
}

// A name-only reference (an injected class name) must land on the node that
// owns the file, never mint a path-less twin beside it.
func TestEnsureNodeID_NameOnlyTargetReusesPathNode(t *testing.T) {
	g, s, revID := newNameTwinGraph(t)
	producer, _ := json.Marshal([]Fact{
		{Kind: "produces", From: "OddsProducer", FromType: "provider", To: "odds-updated", Transport: "kafka"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "bookmaker-api/odds_producer.go", "extracted", "provider", string(producer), ""); err != nil {
		t.Fatal(err)
	}
	main, _ := json.Marshal([]Fact{
		{Kind: "injects", From: "main", FromType: "provider", To: "OddsProducer"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "bookmaker-api/main.go", "extracted", "provider", string(main), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatal(err)
	}
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "d", Layer: "code"})
	var withPath, pathless int
	for _, n := range nodes {
		if n.Status != "active" {
			continue
		}
		if n.FilePath == "" {
			pathless++
			t.Errorf("path-less code node minted: %s (name %q)", n.NodeKey, n.Name)
		} else {
			withPath++
		}
	}
	if withPath != 2 || pathless != 0 {
		t.Errorf("want 2 path nodes and 0 twins, got %d/%d", withPath, pathless)
	}
	// And the direct chokepoint, with no file to anchor the reference.
	id := g.ensureNodeID("d", revID, "code:provider:d:odds-producer", "odds.producer", "")
	existing, _ := s.GetNodeByKey("code:provider:d:bookmaker-api/odds-producer")
	if existing == nil || id != existing.NodeID {
		t.Errorf("ensureNodeID by name returned %d, want the path node %v", id, existing)
	}
}

// A produces/consumes target that names a class of this domain is not a
// topic: `battle-result.producer` is the producer, not what it publishes to.
func TestProduces_TargetIsCodeEntityName_NoTopic(t *testing.T) {
	g, s, revID := newNameTwinGraph(t)
	producer, _ := json.Marshal([]Fact{
		{Kind: "produces", From: "BattleResultProducer", FromType: "provider", To: "battle-results", Transport: "kafka"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "arena-api/src/arena/battle-result.producer.ts", "extracted", "provider", string(producer), ""); err != nil {
		t.Fatal(err)
	}
	// A second file names the producer class as if it were a channel.
	caller, _ := json.Marshal([]Fact{
		{Kind: "produces", From: "ArenaService", FromType: "provider", To: "battle-result.producer", Transport: "kafka"},
		{Kind: "consumes", From: "ArenaService", FromType: "provider", To: "BattleResultProducer", Transport: "kafka"},
		// Not channel names at all: markup and a shell command a model read as topics.
		{Kind: "produces", From: "ArenaService", FromType: "provider", To: "<!doctype html><title>OKeep</title>", Transport: "kafka"},
		{Kind: "produces", From: "ArenaService", FromType: "provider", To: "release_command:prisma migrate deploy", Transport: "kafka"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "arena-api/src/arena/arena.service.ts", "extracted", "provider", string(caller), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatal(err)
	}
	topics, _ := s.ListNodes(store.NodeFilter{Domain: "d", NodeType: "topic"})
	for _, n := range topics {
		if n.Name != "battle-results" {
			t.Errorf("unexpected topic %s", n.NodeKey)
		}
	}
	if len(topics) != 1 {
		t.Errorf("want exactly the battle-results topic, got %d", len(topics))
	}
}
