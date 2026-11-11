package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// One file, one type, whoever asks. The reading of Services/PricingClient.cs
// states no type for the file, but one of its facts does (an endpoint, from a
// controller), and the class is referred to by name: by itself (two
// calls_service) and by a controller that injects it.
//
// The file's own facts took the type from the first fact that states one; the
// index a reference by name consults kept only the file-level type, found it
// empty and guessed "provider" from the class name. The node was re-keyed
// provider -> controller -> provider … inside one resolve, again on the next
// one, and ended under a different key than the same answer with the type
// stated at file level.
func TestResolve_FileTypeStatedOnlyByAFact_OneKeyNoRekey(t *testing.T) {
	const domain = "testapp"
	const client = "Services/PricingClient.cs"
	const controller = "Controllers/OrdersController.cs"
	facts := `[
		{"kind":"endpoint","method":"GET","target":"/prices","from_type":"controller"},
		{"kind":"calls_service","method":"GetQuoteAsync","to":"PricingClient"},
		{"kind":"calls_service","method":"GetHistoryAsync","to":"PricingClient"}]`
	controllerFacts := `[
		{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller"},
		{"kind":"injects","to":"PricingClient"}]`

	run := func(t *testing.T, fileType string) (string, *Graph, *store.Store) {
		t.Helper()
		g, s, revID := setupTestGraph(t)
		rekeys := func() int {
			var n int
			if err := s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey'`, &n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		resolve := func(revID int64, when string) {
			t.Helper()
			g.SaveFileExtraction(revID, domain, client, "extracted", fileType, facts, "")
			g.SaveFileExtraction(revID, domain, controller, "extracted", "controller", controllerFacts, "")
			if _, err := g.ResolveExtractions(domain, revID); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			if n := rekeys(); n != 0 {
				t.Errorf("%s: %d node_rekey events, want 0", when, n)
			}
		}
		resolve(revID, "first resolve")
		rev2, err := s.CreateRevision(domain, "", "def", "manual", "full", "{}")
		if err != nil {
			t.Fatal(err)
		}
		resolve(rev2, "second resolve")

		nodes, err := s.ListNodes(store.NodeFilter{Domain: domain})
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, n := range nodes {
			if strings.HasSuffix(n.NodeKey, ":services/pricing-client") {
				keys = append(keys, n.NodeKey)
			}
		}
		if len(keys) != 1 {
			t.Fatalf("nodes of %s: %v, want one", client, keys)
		}
		on := true
		edges, err := s.ListEdges(store.EdgeFilter{Active: &on})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			if e.FromNodeID == e.ToNodeID {
				t.Errorf("edge from a node to itself: %s", e.EdgeKey)
			}
		}
		res, err := g.VerifyJournal()
		if err != nil {
			t.Fatalf("journal verify: %v", err)
		}
		if res.NoJournal || !res.Diff.Clean() {
			t.Errorf("replay differs from live (no journal: %v):\n%s", res.NoJournal, res.Diff)
		}
		return keys[0], g, s
	}

	var byFact, byFile string
	t.Run("type stated by a fact", func(t *testing.T) { byFact, _, _ = run(t, "") })
	t.Run("type stated for the file", func(t *testing.T) { byFile, _, _ = run(t, "controller") })
	const want = "code:controller:" + domain + ":services/pricing-client"
	if byFact != want || byFile != want {
		t.Errorf("the file's node: %q with the type on a fact, %q with it on the file; want %q for both", byFact, byFile, want)
	}
}

// The one function both readers use: the file-level type, else the first type
// a fact states, else what a file with facts is by default; through the
// registry. A reading with no type and no facts says nothing.
func TestFileNodeType(t *testing.T) {
	g, _, _ := setupTestGraph(t)
	for _, tc := range []struct {
		fileType string
		facts    []Fact
		want     string
	}{
		{"controller", []Fact{{Kind: "injects", FromType: "provider"}}, "controller"},
		{"service", nil, "provider"},
		{"", []Fact{{Kind: "injects"}, {Kind: "endpoint", FromType: "controller"}}, "controller"},
		{"", []Fact{{Kind: "endpoint", FromType: "Entry_Point"}}, "provider"},
		{"", []Fact{{Kind: "injects"}}, "provider"},
		{"", nil, ""},
	} {
		if got := g.fileNodeType(tc.fileType, tc.facts); got != tc.want {
			t.Errorf("fileNodeType(%q, %d facts) = %q, want %q", tc.fileType, len(tc.facts), got, tc.want)
		}
	}
}

// Three votes on one file — controller, controller, provider — and a later scan
// that re-reads only an importer. The importer's scan finds the file's stored
// reading at its blob; the newest row is the last vote, "provider", so the node
// was renamed. A vote is not a reading of its own: the type most votes state
// stands, and a tie keeps the type the node has.
func TestFileNodeType_VoteRowsUseTheMajority(t *testing.T) {
	e := newBlobEnv(t)
	const orders, billing = "src/orders.controller.ts", "src/billing.service.ts"
	ordersBlob := e.checkout(t, orders, "export class OrdersController {}\n")
	billingBlob := e.checkout(t, billing, "import { OrdersController } from './orders.controller';\nexport class BillingService {}\n")
	billingFacts := `[{"kind":"import","to":"./orders.controller","symbols":["OrdersController"]},{"kind":"injects","to":"OrdersController"}]`
	ordersFacts := `[{"kind":"http_call","method":"GET","target":"https://stock.example.com/items"}]`
	rekeys := func() int {
		var n int
		if err := e.s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey'`, &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	r1 := e.rev(t)
	for i, typ := range []string{"controller", "controller", "provider"} {
		if _, _, err := e.s.SaveExtractionAt(r1, "testapp", orders, ordersBlob, "extracted", typ, ordersFacts, "", "llm_vote", "g", i); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := e.s.SaveExtractionAt(r1, "testapp", billing, billingBlob, "extracted", "provider", billingFacts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	e.resolve(t, r1)
	ofFile := func() []string {
		nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "testapp", Layer: "code", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range nodes {
			if n.FilePath == orders {
				out = append(out, n.NodeKey)
			}
		}
		return out
	}
	const want = "code:controller:testapp:src/orders-controller"
	if got := ofFile(); len(got) != 1 || got[0] != want {
		t.Fatalf("after the file's own scan: nodes of %s = %v, want only %s", orders, got, want)
	}
	base := rekeys()

	r2 := e.rev(t)
	if _, _, err := e.s.SaveExtractionAt(r2, "testapp", billing, billingBlob, "extracted", "provider", billingFacts, "", "single", "", 0); err != nil {
		t.Fatal(err)
	}
	e.resolve(t, r2)
	if got := ofFile(); len(got) != 1 || got[0] != want {
		t.Errorf("after the importer's rescan: nodes of %s = %v, want only %s", orders, got, want)
	}
	if n := rekeys() - base; n != 0 {
		t.Errorf("the importer's rescan wrote %d node_rekey events, want 0", n)
	}
	res, err := e.g.VerifyJournal()
	if err != nil {
		t.Fatalf("journal verify: %v", err)
	}
	if res.NoJournal || !res.Diff.Clean() {
		t.Errorf("replay differs from live (no journal: %v):\n%s", res.NoJournal, res.Diff)
	}
}
