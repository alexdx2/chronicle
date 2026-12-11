package snapshot

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 1b: the key of a reference to an addressee
// (contract:endpoint:<domain>:<method>-<addressee>:<path>) is a key the codec,
// the loader and the event journal keep as it is.
func TestW13b_ReferenceKeyRoundTripsThroughSnapshotAndJournal(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := testRegistry(t)
	g := graph.New(st, reg)
	rev, err := st.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	facts, _ := json.Marshal([]graph.Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${ORDERS_URL}/health", Method: "GET", Line: 3},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK_URL}/health", Method: "GET", Line: 4},
	})
	if _, err := g.SaveFileExtraction(rev, "demo", "src/c.ts", "extracted", "", string(facts), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("demo", rev); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"contract:endpoint:demo:get-billing:/api/v1/invoices",
		"contract:endpoint:demo:get-orders_url:/health",
		"contract:endpoint:demo:get-stock_url:/health",
	}
	refs := func(s *store.Store) map[string]string {
		nodes, err := s.ListNodes(store.NodeFilter{Domain: "demo", NodeType: "endpoint"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, n := range nodes {
			if n.Status == "external" {
				out[n.NodeKey] = n.Name + " " + n.Metadata
			}
		}
		return out
	}
	live := refs(st)
	var keys []string
	for k := range live {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, "\n") != strings.Join(want, "\n") {
		t.Fatalf("reference nodes = %v, want %v", keys, want)
	}

	// the journal replays to the same graph
	res, err := g.VerifyJournal()
	if err != nil {
		t.Fatal(err)
	}
	if res.NoJournal || !res.Diff.Clean() {
		t.Errorf("journal verify (no journal %v):\n%s", res.NoJournal, res.Diff)
	}

	// export, encode, decode, load, export again
	snap, err := FromStore(st, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var first bytes.Buffer
	if err := Encode(&first, snap); err != nil {
		t.Fatal(err)
	}
	dec, _, err := Decode(bytes.NewReader(first.Bytes()), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	g2, closer, err := Load(dec, reg, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	again := refs(g2.Store())
	for _, k := range want {
		if again[k] != live[k] || again[k] == "" {
			t.Errorf("%s after load = %q, live %q", k, again[k], live[k])
		}
		if !strings.Contains(again[k], `"addressee"`) {
			t.Errorf("%s lost its addressee: %q", k, again[k])
		}
	}
	snap2, err := FromStore(g2.Store(), ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var second bytes.Buffer
	if err := Encode(&second, snap2); err != nil {
		t.Fatal(err)
	}
	if id1, id2 := contentIDOf(t, first.Bytes()), contentIDOf(t, second.Bytes()); id1 != id2 {
		t.Errorf("export after load differs: %s vs %s", id1, id2)
	}
}
