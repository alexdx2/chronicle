package graph

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

func TestNormalizeNodeType_AliasAndFallback(t *testing.T) {
	reg, _ := registry.LoadDefaults()
	cases := []struct {
		layer, in, want string
		mapped          bool
	}{
		{"code", "service", "provider", true},
		{"code", "entry point", "provider", true},
		{"code", "Entry_Point", "provider", true},
		{"code", "controller", "controller", false},
		{"code", "Controller", "controller", true},
		{"code", "", "provider", true},
		{"code", "whatever-else", "provider", true},
		{"contract", "route", "endpoint", true},
		{"contract", "foo", "endpoint", true},
		{"data", "model", "model", false},
		{"infra", "postgres", "database", true},
	}
	for _, c := range cases {
		got, mapped := NormalizeNodeType(reg, c.layer, c.in)
		if got != c.want || mapped != c.mapped {
			t.Errorf("NormalizeNodeType(%s, %q) = %q,%v; want %q,%v", c.layer, c.in, got, mapped, c.want, c.mapped)
		}
	}
}

// A model that reads a Go file says from_type "service" for an injectable
// struct and "entry point" for main(). Neither is a registry type: the
// resolver must mint `code:provider:…` for both and never a `code:service:`
// or `code:entry point:` key.
func TestResolve_LLMFromTypeOutsideRegistryMintsProvider(t *testing.T) {
	tmpDir := t.TempDir()
	s, err := store.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg, _ := registry.LoadDefaults()
	g := New(s, reg)
	revID, _ := s.CreateRevision("d", "scan_types", "", "manual", "full", "{}")

	producer, _ := json.Marshal([]Fact{
		{Kind: "produces", From: "OddsProducer", FromType: "service", To: "odds-updated", Transport: "kafka"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "bookmaker-api/odds_producer.go", "extracted", "service", string(producer), ""); err != nil {
		t.Fatal(err)
	}
	main, _ := json.Marshal([]Fact{
		{Kind: "injects", From: "main", FromType: "entry point", To: "OddsProducer"},
	})
	if _, err := g.SaveFileExtraction(revID, "d", "bookmaker-api/main.go", "extracted", "entry point", string(main), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatalf("ResolveExtractions: %v", err)
	}
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "d"})
	var keys []string
	for _, n := range nodes {
		if n.Layer != "code" {
			continue
		}
		keys = append(keys, n.NodeKey)
		if !reg.IsValidNodeType(n.Layer, n.NodeType) {
			t.Errorf("node %s has node_type %q outside the registry", n.NodeKey, n.NodeType)
		}
		if strings.HasPrefix(n.NodeKey, "code:service:") || strings.HasPrefix(n.NodeKey, "code:entry point:") {
			t.Errorf("minted a key with a non-registry type: %s", n.NodeKey)
		}
	}
	found := false
	for _, k := range keys {
		if k == "code:provider:d:bookmaker-api/odds-producer" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected code:provider:d:bookmaker-api/odds-producer among %v", keys)
	}
}
