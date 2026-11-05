package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/mark3labs/mcp-go/server"
)

func toolNames(t *testing.T, s *server.MCPServer) []string {
	t.Helper()
	resp := s.HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	raw, _ := json.Marshal(resp)
	var out struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("tools/list: %v (%s)", err, raw)
	}
	names := make([]string, 0, len(out.Result.Tools))
	for _, tl := range out.Result.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	return names
}

// A tool registered in NewServer (tests) but not in NewServerWithLogging
// (the CLI) passes every test and is missing in production, and the other
// way round is a tool nobody tests. CLAUDE.md asks contributors to remember
// both places; this test remembers for them.
func TestToolRegistration_ParityBetweenServers(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg, _ := registry.LoadDefaults()
	g := graph.New(st, reg)
	logStore, err := store.Open(filepath.Join(dir, "log.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer logStore.Close()

	plain := toolNames(t, NewServer(g))
	logged := toolNames(t, NewServerWithLogging(g, logStore))
	if len(plain) == 0 {
		t.Fatal("NewServer registers no tools")
	}
	have := map[string]bool{}
	for _, n := range logged {
		have[n] = true
	}
	for _, n := range plain {
		if !have[n] {
			t.Errorf("tool %s is registered in NewServer but not in NewServerWithLogging (invisible in production)", n)
		}
	}
	want := map[string]bool{}
	for _, n := range plain {
		want[n] = true
	}
	for _, n := range logged {
		if !want[n] {
			t.Errorf("tool %s is registered in NewServerWithLogging but not in NewServer (untested)", n)
		}
	}
}
