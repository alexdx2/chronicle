package graph

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// Tests of the W8 review (items 1.7, 3.1, 3.2, 3.3), through the resolver steps: applyRouteModel,
// the channel resolver and the value resolver, with the exact results asserted.

func ledgerRows(g *Graph, code string) []Disposition {
	var out []Disposition
	for _, d := range g.ledger.Rows() {
		if d.Code == code {
			out = append(out, d)
		}
	}
	return out
}

func w8WriteRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// 1.7: the decisions of the route reader are written once per repository, for the files a resolve reads.
func TestRoutesW8_ReaderDecisionsAreLedgerRowsOnce(t *testing.T) {
	model := orderModel("svc/a.ts")
	model.Ledger = []RouteLedger{
		{File: "svc/a.ts", Line: 1, Code: CodeReachNoRoot, Detail: "unit svc has routes and no root"},
		{File: "svc/other.ts", Line: 1, Code: CodeReachNoRoot, Detail: "another unit"},
	}
	cfg := &ConfigHosts{RouteModel: model}
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	for i := 0; i < 2; i++ { // two resolves of the one repository
		rev, _ := s.CreateRevision("demo", "s", "", "manual", "full", "{}")
		if _, err := g.SaveFileExtraction(rev, "demo", "svc/a.ts", "extracted", "", `[{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller"}]`, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
	}
	rows := ledgerRows(g, CodeReachNoRoot)
	if len(rows) != 1 || rows[0].File != "svc/a.ts" {
		t.Errorf("%s rows = %+v, want one row, of the file the resolves read", CodeReachNoRoot, rows)
	}
}

// 1.7: an identifier in the position of a prefix that reads as no path is not guessed, and says so.
func TestRoutesW8_UnreadablePrefixIsAmbiguousInTheLedger(t *testing.T) {
	model := &RouteModel{
		Nodes: []RouteNode{{File: "svc/a.ts", Kind: "var", Name: "r"}},
		Sites: []RouteSite{{File: "svc/a.ts", Line: 2, Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/users"}}},
		Mounts: []RouteMount{{From: -1, To: 0, Prefix: &RoutePath{Text: "BASE", Expr: true, Guess: true, File: "svc/a.ts", Line: 3},
			Site: PrefixSite{File: "svc/a.ts", Line: 3, Text: "app.use(BASE, r)"}}},
	}
	g, s, _ := resolveFiles(t, &ConfigHosts{RouteModel: model},
		srcFacts{"svc/a.ts", []Fact{{Kind: "endpoint", Method: "GET", Target: "/users", FromType: "controller", Line: 2}}})
	wantOnly(t, "endpoints", uniq(w8EndpointKeys(t, s)), "contract:endpoint:demo:get:/users")
	rows := ledgerRows(g, CodeMountAmbiguous)
	if len(rows) != 1 || rows[0].Line != 3 {
		t.Errorf("%s rows = %+v, want one at the mount line", CodeMountAmbiguous, rows)
	}
}

func w8EndpointKeys(t *testing.T, s *store.Store) []string {
	var keys []string
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		keys = append(keys, e[strings.Index(e, "->")+3:])
	}
	return keys
}

// 3.1 (C1): the claim's extra leading segments need a path literal that writes them; an import path or a
// name that merely spells the word shows nothing.
func TestRoutesW8_ClaimExtendsOnlyOnPathLiterals(t *testing.T) {
	run := func(src string) []string {
		root := w8WriteRepo(t, map[string]string{"svc/routes.ts": src})
		model := &RouteModel{
			Nodes: []RouteNode{{File: "svc/routes.ts", Kind: "var", Name: "app"}},
			Sites: []RouteSite{{File: "svc/routes.ts", Line: 3, Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/orders"}}},
		}
		cfg := &ConfigHosts{Root: root, RouteModel: model}
		_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/routes.ts", []Fact{{Kind: "endpoint", Method: "GET", Target: "/api/orders", FromType: "controller", Line: 3}}})
		return w8EndpointKeys(t, s)
	}
	wantOnly(t, "no evidence", run("import x from './api/x'\nconst api = 1\napp.get('/orders', h)\n"), "contract:endpoint:demo:get:/orders")
	wantOnly(t, "a path literal", run("const base = '/api'\n\napp.get('/orders', h)\n"), "contract:endpoint:demo:get:/api/orders")
}

// 3.2: a channel name written as a call is resolved first; only a name nothing resolves is dropped.
func TestChannelsW8_ExpressionResolvedBeforeItIsDropped(t *testing.T) {
	run := func(expr string) (*Graph, []string) {
		g, s, revID := setupTestGraph(t)
		cfg := &ConfigHosts{}
		cfg.AddChannelValue("ORDERS_TOPIC", "orders-v2", "svc/application.yml")
		g.SetConfigHosts("testapp", cfg)
		facts := `[{"kind":"produces","to":` + strconvQuote(expr) + `,"from_type":"provider","line":2}]`
		g.SaveFileExtraction(revID, "testapp", "svc/a.ts", "extracted", "provider", facts, "")
		if _, err := g.ResolveExtractions("testapp", revID); err != nil {
			t.Fatal(err)
		}
		var to []string
		for _, e := range activeEdgesOf(t, s, "PUBLISHES_TOPIC") {
			to = append(to, e[strings.Index(e, "->")+3:])
		}
		return g, to
	}
	_, to := run(`os.getenv("ORDERS_TOPIC")`)
	wantOnly(t, "configured expression", to, "contract:topic:testapp:orders-v2")
	g, to := run(`os.getenv("OTHER_TOPIC")`)
	wantOnly(t, "unresolved expression", to)
	if got := ledgerRows(g, CodeChannelExpr); len(got) != 1 {
		t.Errorf("%s rows = %d, want 1", CodeChannelExpr, len(got))
	}
}

// the resolution the drop waits for: a configured name is read, an unbound one is not
func TestChannelsW8_ExpressionResolver(t *testing.T) {
	g, _, _ := setupTestGraph(t)
	cfg := &ConfigHosts{}
	cfg.AddChannelValue("ORDERS_TOPIC", "orders-v2", "svc/application.yml")
	g.domainConfig = cfg
	if !g.channelExprResolves("svc/a.ts", `os.getenv("ORDERS_TOPIC")`) || g.channelExprResolves("svc/a.ts", `os.getenv("OTHER_TOPIC")`) || g.channelExprResolves("svc/a.ts", "topicFor(order)") {
		t.Error("a call expression resolves when a configured channel backs it, and only then")
	}
}

func strconvQuote(s string) string { return strconv.Quote(s) }

// 3.3 (K8): a lookup by a name the repository does not call a service is no base.
func TestCallsW8_LocalBaseNeedsAServiceName(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import requests\n\nclass C:\n    def base(self):\n        return self.settings.get(\"timeout\")\n\n    def owner(self, i):\n        return requests.get(self.base() + \"/owners/\" + i)\n"
		_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "8 GET {_}/owners/{i}") // an address with no known base, not one named "timeout"
	})
}
