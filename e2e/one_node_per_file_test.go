package e2e

import (
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
)

// One file, one node, and one rule for what type that node is: the type the
// model's reading of the file states, else the type the node already has, else
// the structural default or what the class name suggests. The scenarios run
// through the commands (full scan; refresh -> extract -> graph update), each
// ending with a journal that replays to the live graph.

const (
	shopPackage    = "{\n  \"name\": \"shop-api\",\n  \"version\": \"1.0.0\"\n}\n"
	ordersFile     = "src/orders.controller.ts"
	billingFile    = "src/billing.service.ts"
	ordersQName    = ":src/orders-controller"
	billingSource  = "import { OrdersController } from './orders.controller';\n\nexport class BillingService {\n  constructor(private readonly orders: OrdersController) {}\n\n  total() { return this.orders.list().length; }\n}\n"
	ordersSource   = "export class OrdersController {\n  list() { return []; }\n}\n"
	ordersMqttSrc  = "import { connect } from 'mqtt';\n\nconst client = connect('mqtt://broker');\n\nexport class OrdersController {\n  list() { client.publish('orders.listed', 'x'); return []; }\n}\n"
	pricingFile    = "src/pricing.client.ts"
	pricingQName   = ":src/pricing-client"
	pricingSource  = "export class PricingClient {\n  quote(sku: string) { return fetch('/prices/' + sku); }\n}\n"
	quotesFile     = "src/quotes.controller.ts"
	quotesSource   = "import { PricingClient } from './pricing.client';\n\nexport class QuotesController {\n  constructor(private readonly pricing: PricingClient) {}\n\n  get(sku: string) { return this.pricing.quote(sku); }\n}\n"
	pricingCtrlKey = "code:controller:" + tjDomain + pricingQName
)

var billingAnswer = map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
	map[string]any{"kind": "import", "to": "./orders.controller", "symbols": []any{"OrdersController"}},
	map[string]any{"kind": "injects", "to": "OrdersController"},
}}

// rekeyEvents is how many node_rekey events the journal holds so far.
func rekeyEvents(t *testing.T, s *updateStand) int {
	t.Helper()
	var n int
	if err := s.st.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey'`, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rekeyEventsOf is how many of them moved the node of one file.
func rekeyEventsOf(t *testing.T, s *updateStand, qname string) int {
	t.Helper()
	var n int
	if err := s.st.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey' AND subject_key LIKE '%`+qname+`'`, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// activeCodeNodesOf lists the active code nodes whose key names the file.
func activeCodeNodesOf(t *testing.T, s *updateStand, qname string) []store.NodeRow {
	t.Helper()
	nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain, Layer: "code", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.NodeRow
	for _, n := range nodes {
		if strings.HasSuffix(n.NodeKey, qname) {
			out = append(out, n)
		}
	}
	return out
}

func nodeKeys(nodes []store.NodeRow) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.NodeKey+" (file "+n.FilePath+")")
	}
	return out
}

func appendComment(src string) string { return src + "// touched\n" }

// A class named *Controller that the model reads as a provider, imported and
// injected by another file. Re-reading only the importer left the import with
// no reading of the controller's file in hand: it guessed "controller" from the
// class name, did not find the file's node under that key, and minted a second
// node beside it, with the importer's edges duplicated onto the twin.
func TestOneNodePerFile_ImporterRescanAddsNoTwin(t *testing.T) {
	variants := map[string]struct {
		source string
		answer map[string]any
	}{
		"stated provider with a fact": {ordersSource, map[string]any{"status": "extracted", "from_type": "provider", "facts": []any{
			map[string]any{"kind": "http_call", "method": "GET", "target": "https://stock.example.com/items"},
		}}},
		"no facts, a channel from a builtin rule": {ordersMqttSrc, map[string]any{"status": "extracted", "facts": []any{}}},
	}
	for name, v := range variants {
		for _, path := range []string{"U", "F"} {
			t.Run(name+"/"+path, func(t *testing.T) {
				s := newRepoStand(t, map[string]string{
					"package.json": shopPackage, ordersFile: v.source, billingFile: billingSource,
				}, map[string]map[string]any{ordersFile: v.answer, billingFile: billingAnswer})
				s.fullScan()
				before := s.active()
				first := activeCodeNodesOf(t, s, ordersQName)
				if len(first) != 1 {
					t.Fatalf("base scan: nodes of %s = %v, want one", ordersFile, nodeKeys(first))
				}
				if first[0].FilePath != ordersFile {
					t.Errorf("base scan: the node's file is %q, want %q", first[0].FilePath, ordersFile)
				}
				verifyJournal(t, s.g)
				rekeysBase := rekeyEvents(t, s)

				s.edit(billingFile, appendComment)
				s.commit("touch the importer")
				if path == "U" {
					s.refreshExtract()
				} else {
					s.fullScan()
				}
				after := s.active()
				got := activeCodeNodesOf(t, s, ordersQName)
				if len(got) != 1 || got[0].NodeKey != first[0].NodeKey || got[0].FilePath != ordersFile {
					t.Errorf("after the importer's rescan: nodes of %s = %v, want only %s", ordersFile, nodeKeys(got), first[0].NodeKey)
				}
				// Nothing changes. The import edge the structural pass of the
				// first scan wrote while the node was still keyed as the class
				// name suggested (an import of a controller: DEPENDS_ON) moved
				// with the node when the model's reading made it a provider:
				// the type of an import edge follows the types of its ends, so
				// the importer's structural re-read restates what is there.
				mustChange(t, before, after, nil, nil, nil, nil)
				if k := "code:provider:" + tjDomain + ":src/billing-service->" + first[0].NodeKey + ":DEPENDS_ON"; first[0].NodeType == "provider" && before.edges[k] {
					t.Errorf("base scan: %s is active: an import of a provider by a provider is INJECTS", k)
				}
				if !after.edges["code:provider:"+tjDomain+":src/billing-service->"+first[0].NodeKey+":INJECTS"] {
					t.Errorf("after the importer's rescan the importer no longer injects %s", first[0].NodeKey)
				}
				if n := rekeyEvents(t, s) - rekeysBase; n != 0 {
					t.Errorf("the importer's rescan wrote %d node_rekey events, want 0", n)
				}
				verifyJournal(t, s.g)

				// Later scans of both files keep it so.
				s.edit(ordersFile, appendComment)
				s.edit(billingFile, appendComment)
				s.commit("touch both")
				s.fullScan()
				if got := activeCodeNodesOf(t, s, ordersQName); len(got) != 1 || got[0].NodeKey != first[0].NodeKey {
					t.Errorf("after a scan of both files: nodes of %s = %v, want only %s", ordersFile, nodeKeys(got), first[0].NodeKey)
				}
				mustChange(t, after, s.active(), nil, nil, nil, nil)
				if n := rekeyEvents(t, s) - rekeysBase; n != 0 {
					t.Errorf("the later scans wrote %d node_rekey events, want 0", n)
				}
				verifyJournal(t, s.g)
			})
		}
	}
}

// The structural pass has no opinion on what a plain TypeScript class is and
// calls it a provider; the model's reading says controller (on the file, or on
// one of its facts). The two used to pull the node back and forth: re-keyed
// twice or three times a scan, typed by whichever read the file last.
func TestFileNodeType_ModelStatedTypeSurvivesStructuralResolve(t *testing.T) {
	facts := []any{map[string]any{"kind": "endpoint", "method": "GET", "target": "/prices", "from_type": "controller"}}
	for name, answer := range map[string]map[string]any{
		"type on a fact":   {"status": "extracted", "facts": facts},
		"type on the file": {"status": "extracted", "from_type": "controller", "facts": facts},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRepoStand(t, map[string]string{
				"package.json": shopPackage, pricingFile: pricingSource, quotesFile: quotesSource,
			}, map[string]map[string]any{
				pricingFile: answer,
				quotesFile: {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "import", "to": "./pricing.client", "symbols": []any{"PricingClient"}},
					map[string]any{"kind": "injects", "to": "PricingClient"},
				}},
			})
			check := func(when string) {
				t.Helper()
				got := activeCodeNodesOf(t, s, pricingQName)
				if len(got) != 1 || got[0].NodeKey != pricingCtrlKey || got[0].NodeType != "controller" {
					t.Errorf("%s: nodes of %s = %v, want only %s", when, pricingFile, nodeKeys(got), pricingCtrlKey)
				}
				verifyJournal(t, s.g)
			}
			s.fullScan()
			if n := rekeyEventsOf(t, s, pricingQName); n > 1 {
				t.Errorf("first scan: %d node_rekey events for %s, want at most 1", n, pricingFile)
			}
			check("first scan")
			base := rekeyEvents(t, s)

			s.edit(quotesFile, appendComment)
			s.commit("touch the importer")
			s.fullScan()
			if n := rekeyEvents(t, s) - base; n != 0 {
				t.Errorf("second scan (importer edited): %d node_rekey events, want 0", n)
			}
			check("second scan")

			s.edit(pricingFile, appendComment)
			s.commit("touch the file itself")
			s.refreshExtract()
			if n := rekeyEvents(t, s) - base; n != 0 {
				t.Errorf("update after the file itself was edited: %d node_rekey events, want 0", n)
			}
			check("update of the file itself")
		})
	}
}

// A structural-only scan has no reading of any file: it changes no node's type.
func TestFileNodeType_NoReadingKeepsCurrentType(t *testing.T) {
	s := newRepoStand(t, map[string]string{
		"package.json": shopPackage, pricingFile: pricingSource, quotesFile: quotesSource,
	}, map[string]map[string]any{
		pricingFile: {"status": "extracted", "from_type": "controller", "facts": []any{
			map[string]any{"kind": "endpoint", "method": "GET", "target": "/prices"},
		}},
		quotesFile: {"status": "extracted", "from_type": "controller", "facts": []any{
			map[string]any{"kind": "import", "to": "./pricing.client", "symbols": []any{"PricingClient"}},
			map[string]any{"kind": "injects", "to": "PricingClient"},
		}},
	})
	s.fullScan()
	types := func() map[string]string {
		nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, n := range nodes {
			out[n.NodeKey] = n.NodeType
		}
		return out
	}
	before := types()
	if before[pricingCtrlKey] != "controller" {
		t.Fatalf("base scan: no controller node %s (have %v)", pricingCtrlKey, nodeKeys(activeCodeNodesOf(t, s, pricingQName)))
	}
	base := rekeyEvents(t, s)

	s.edit(pricingFile, appendComment)
	s.edit(quotesFile, appendComment)
	s.commit("touch both")
	s.reopen()
	if _, err := scan.FullScan(context.Background(), s.g, scan.FullOptions{
		RepoRoot: s.root, ProjectPath: tjDomain, Backend: llm.NewFake(s.fake), Concurrency: 1, NoExtract: true,
	}); err != nil {
		t.Fatalf("structural-only scan: %v", err)
	}
	s.graphUpdate()
	if n := rekeyEvents(t, s) - base; n != 0 {
		t.Errorf("structural-only scan: %d node_rekey events, want 0", n)
	}
	after := types()
	for k, typ := range before {
		if got, ok := after[k]; ok && got != typ {
			t.Errorf("%s: type %s -> %s", k, typ, got)
		}
	}
	if got := activeCodeNodesOf(t, s, pricingQName); len(got) != 1 || got[0].NodeKey != pricingCtrlKey {
		t.Errorf("after the structural-only scan: nodes of %s = %v, want only %s", pricingFile, nodeKeys(got), pricingCtrlKey)
	}
	verifyJournal(t, s.g)
}

// Two real files that differ only in their extension are two files and get two
// nodes. They used to share one: found by the extension-less path, the node was
// handed to whichever file was read last, which renamed it and flipped its type
// and file_path on every scan.
func TestOneNodePerFile_TwoFilesSharingAStemKeepTwoNodes(t *testing.T) {
	cases := []struct {
		name, a, b, srcA, srcB string
	}{
		{"ts+js", "src/handler.ts", "src/handler.js",
			"export class Handler {\n  run() { return 1; }\n}\n", "class Handler {\n  run() { return 2; }\n}\nmodule.exports = Handler;\n"},
		{"cs+ts", "src/Orders.cs", "src/Orders.ts",
			"namespace Shop {\n  public class Orders {\n    public int Count() { return 1; }\n  }\n}\n", "export class Orders {\n  count() { return 1; }\n}\n"},
	}
	for _, c := range cases {
		for _, path := range []string{"U", "F"} {
			t.Run(c.name+"/"+path, func(t *testing.T) {
				answer := func(typ string) map[string]any {
					return map[string]any{"status": "extracted", "from_type": typ, "facts": []any{
						map[string]any{"kind": "http_call", "method": "GET", "target": "https://stock.example.com/items"},
					}}
				}
				s := newRepoStand(t, map[string]string{"package.json": shopPackage, c.a: c.srcA, c.b: c.srcB},
					map[string]map[string]any{c.a: answer("provider"), c.b: answer("controller")})
				scanAgain := func() {
					t.Helper()
					if path == "U" {
						s.refreshExtract()
					} else {
						s.fullScan()
					}
				}
				check := func(when string) {
					t.Helper()
					nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain, Layer: "code", Status: "active"})
					if err != nil {
						t.Fatal(err)
					}
					got := map[string][]string{}
					for _, n := range nodes {
						if n.FilePath == c.a || n.FilePath == c.b {
							got[n.FilePath] = append(got[n.FilePath], n.NodeKey)
						}
					}
					if len(got[c.a]) != 1 || len(got[c.b]) != 1 || got[c.a][0] == got[c.b][0] {
						t.Errorf("%s: active nodes by file = %v, want one distinct node for each of %s and %s", when, got, c.a, c.b)
					}
					verifyJournal(t, s.g)
				}
				s.fullScan()
				check("first scan")
				base := rekeyEvents(t, s)
				for i, f := range []string{c.a, c.b, c.a} {
					s.edit(f, appendComment)
					s.commit("touch " + f)
					scanAgain()
					check("scan " + string(rune('2'+i)))
					if n := rekeyEvents(t, s) - base; n != 0 {
						t.Errorf("scan %c: %d node_rekey events since the first scan, want 0", rune('2'+i), n)
					}
				}
			})
		}
	}
}
