package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 3: an endpoint says what it knows about its own path (address contract v1, role "endpoint"): the
// path the route site writes, what the layers in front of it add, and whether that front part is complete.

// w13pRow is the first evidence row of an EXPOSES_ENDPOINT edge, with its assertion read.
type w13pRow struct {
	to   string
	file string
	raw  string
	as   map[string]any
}

func (r w13pRow) addr() map[string]any {
	a, _ := r.as["addr"].(map[string]any)
	return a
}

// w13pRows lists the evidence rows of the active EXPOSES_ENDPOINT edges that stand on the route site (a row that
// only vouches for a prefix declared elsewhere is no route site).
func w13pRows(t *testing.T, s *store.Store) []w13pRow {
	t.Helper()
	var out []w13pRow
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	for _, e := range edges {
		if !e.Active {
			continue
		}
		ev, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, r := range ev {
			if r.ASTRule == store.ConfigValueRule {
				continue
			}
			row := w13pRow{to: e.ToNodeKey, file: r.FilePath, raw: r.Assertion}
			_ = json.Unmarshal([]byte(r.Assertion), &row.as)
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].to+out[i].raw < out[j].to+out[j].raw })
	return out
}

func w13pOne(t *testing.T, s *store.Store) w13pRow {
	t.Helper()
	rows := w13pRows(t, s)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	return rows[0]
}

// w13pModel is a router `users` (own prefix /scope) mounted under the app at /mount, one GET site in it.
func w13pModel(mountPrefix *RoutePath, ownPrefix string) *RouteModel {
	own := (*RoutePath)(nil)
	if ownPrefix != "" {
		own = rp(ownPrefix)
	}
	return &RouteModel{
		Nodes: []RouteNode{
			{File: "app.js", Kind: "var", Name: "app"},
			{File: "users.js", Kind: "var", Name: "users", Own: own},
		},
		Mounts: []RouteMount{{From: 0, To: 1, Prefix: mountPrefix, Site: PrefixSite{File: "app.js", Line: 3, Text: "app.use(base, users)"}}},
		Sites:  []RouteSite{{File: "users.js", Line: 2, Text: "users.get('/items/:id', h)", Node: 1, Verbs: []string{"GET"}, Local: rp("/items/:id")}},
	}
}

func w13pClaim(path string) srcFacts {
	return srcFacts{"users.js", []Fact{{Kind: "endpoint", Method: "GET", Target: path, FromType: "controller", Line: 2}}}
}

func w13pWant(t *testing.T, a map[string]any, want string) {
	t.Helper()
	if got := mustJSON(a); got != want {
		t.Errorf("record = %s\nwant     %s", got, want)
	}
}

// 1: a route registered under a scope prefix and a mount, all literal: the record has the site's own text, the
// mount and the scope in front, and says the front part is complete; the node is what it was.
func TestW13p3RecordOfAComposedRoute(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: w13pModel(rp("/mount"), "/scope")}
	_, s, _ := resolveFiles(t, cfg, w13pClaim("/mount/scope/items/:id"))
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/mount/scope/items/:id" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":true,"base_path":"/mount/scope","declared_path":"/items/{}","method":"GET","role":"endpoint","v":1}`)
}

// 2: a route on a scope nothing is seen to mount, with no prefix anywhere: the engine read no layer in front of
// the site. That is the absence of a mount it could read, not knowledge that the scope is a root (a router handed
// to a call the engine does not read is mounted all the same), so the record says nothing about the layers.
func TestW13p3RecordOfARootRoute(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{{File: "app.js", Kind: "var", Name: "app"}},
		Sites: []RouteSite{{File: "app.js", Line: 2, Text: "app.get('/health', h)", Node: 0, Verbs: []string{"GET"}, Local: rp("/health")}},
	}}
	_, s, _ := resolveFiles(t, cfg, srcFacts{"app.js", []Fact{{Kind: "endpoint", Method: "GET", Target: "/health", FromType: "controller", Line: 2}}})
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/health" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"declared_path":"/health","method":"GET","role":"endpoint","v":1}`)
}

// 2b: a mount the engine read that adds no path is a layer all the same: the layers add nothing, and that is known.
func TestW13p3RecordOfARouteUnderAMountWithNoPath(t *testing.T) {
	cfg := &ConfigHosts{RouteModel: w13pModel(nil, "")}
	_, s, _ := resolveFiles(t, cfg, w13pClaim("/items/:id"))
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/items/:id" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":true,"base_path":"","declared_path":"/items/{}","method":"GET","role":"endpoint","v":1}`)
}

// 3: a mount whose prefix is an expression nothing resolves: the record holds the pieces that were resolved and
// says the front part is incomplete; a ledger row names the expression; the node is what the resolved pieces make.
func TestW13p3UnresolvedMountPrefixIsUnknownNotEmpty(t *testing.T) {
	open := &RoutePath{Text: "cfg.prefix", File: "app.js", Line: 3, Expr: true}
	cfg := &ConfigHosts{RouteModel: w13pModel(open, "/scope")}
	g, s, _ := resolveFiles(t, cfg, w13pClaim("/scope/items/:id"))
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/scope/items/:id" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":false,"base_path":"/scope","declared_path":"/items/{}","method":"GET","role":"endpoint","v":1}`)
	rows := ledgerRows(g, CodeBaseMountOpen)
	if len(rows) != 1 || rows[0].File != "app.js" || rows[0].Line != 3 || !strings.Contains(rows[0].Detail, "cfg.prefix") {
		t.Errorf("%s rows = %+v, want one at app.js:3 naming cfg.prefix", CodeBaseMountOpen, rows)
	}
}

// 3b: the own prefix of a scope that is an expression nothing resolves is unknown too.
func TestW13p3UnresolvedScopePrefixIsUnknownNotEmpty(t *testing.T) {
	m := w13pModel(rp("/mount"), "")
	m.Nodes[1].Own = &RoutePath{Text: "cfg.scope", File: "users.js", Line: 1, Expr: true}
	m.Nodes[1].OwnSite = PrefixSite{File: "users.js", Line: 1, Text: "const users = Router({ prefix: cfg.scope })"}
	g, s, _ := resolveFiles(t, &ConfigHosts{RouteModel: m}, w13pClaim("/mount/items/:id"))
	r := w13pOne(t, s)
	w13pWant(t, r.addr(), `{"base_complete":false,"base_path":"/mount","declared_path":"/items/{}","method":"GET","role":"endpoint","v":1}`)
	if rows := ledgerRows(g, CodeBaseScopeOpen); len(rows) != 1 || rows[0].File != "users.js" || rows[0].Line != 1 {
		t.Errorf("%s rows = %+v", CodeBaseScopeOpen, rows)
	}
}

// 6: two different prefixes of one layer apply to the file alike (today's choosePrefixes note): none applies,
// the node is what it was, the record says the front part is not complete, a ledger row says why.
func TestW13p3AmbiguousUnitPrefixIsUnknownNotEmpty(t *testing.T) {
	cfg := prefixTable(
		RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/one", Sites: []PrefixSite{psite}},
		RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/two", Sites: []PrefixSite{psite}},
	)
	cfg.RouteModel = orderModel("svc/OrderController.java")
	g, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}})
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/orders" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":false,"base_path":"","declared_path":"/orders","method":"GET","role":"endpoint","v":1}`)
	if rows := ledgerRows(g, CodeBaseUnitAmbiguous); len(rows) != 1 || rows[0].File != "svc/OrderController.java" {
		t.Errorf("%s rows = %+v", CodeBaseUnitAmbiguous, rows)
	}
}

// 6b: a unit prefix that is an expression nothing settles is unknown, not "no prefix": the node has no prefix, the
// record says the front part is incomplete, a ledger row names the expression and where it is written.
func TestW13p3UnsettledUnitPrefixIsUnknownNotEmpty(t *testing.T) {
	site := PrefixSite{File: "svc/main.ts", Line: 4, Text: "app.setGlobalPrefix(settings.prefix)"}
	cfg := prefixTable(RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Expr: "settings.prefix", Sites: []PrefixSite{site}})
	cfg.RouteModel = orderModel("svc/OrderController.java")
	g, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}})
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/orders" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":false,"base_path":"","declared_path":"/orders","method":"GET","role":"endpoint","v":1}`)
	rows := ledgerRows(g, CodeBaseUnitOpen)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "settings.prefix") || !strings.Contains(rows[0].Detail, "svc/main.ts:4") {
		t.Errorf("%s rows = %+v", CodeBaseUnitOpen, rows)
	}
}

// 6c: an unsettled expression never beats a literal prefix of the same layer (the endpoints are what they were),
// but the record says the layer is not fully known.
func TestW13p3UnsettledUnitPrefixDoesNotShadowALiteral(t *testing.T) {
	cfg := prefixTable(
		RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: ".", Prefix: "/api", Sites: []PrefixSite{psite}},
		RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Expr: "settings.prefix", Sites: []PrefixSite{psite}},
	)
	cfg.RouteModel = orderModel("svc/OrderController.java")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller"}}})
	r := w13pOne(t, s)
	if r.to != "contract:endpoint:demo:get:/api/orders" {
		t.Errorf("node = %s", r.to)
	}
	w13pWant(t, r.addr(), `{"base_complete":false,"base_path":"/api","declared_path":"/orders","method":"GET","role":"endpoint","v":1}`)
}

// 7: a route that did not pass through the composer (a documented route, a gateway route, a file outside the
// route engine): the method and the path the document says, and nothing of layers.
func TestW13p3DocumentedRouteHasNoBase(t *testing.T) {
	_, s, _ := resolveFiles(t, nil, srcFacts{"docs/api.yaml", []Fact{{Kind: "endpoint", Method: "get", Target: "/v1/users/:id", FromType: "controller"}}})
	r := w13pOne(t, s)
	a := r.addr()
	w13pWant(t, a, `{"declared_path":"/v1/users/{}","method":"GET","role":"endpoint","v":1}`)
	for _, k := range []string{"base_path", "base_complete"} {
		if _, has := a[k]; has {
			t.Errorf("the record has %q: %v", k, a)
		}
	}
}

// 8: the record is the same over two runs, and a re-read of the route file with the route removed retires the
// endpoint's evidence and record with it.
func TestW13p3RecordIsDeterministicAndRetiredWithTheRoute(t *testing.T) {
	var first string
	for i := 0; i < 2; i++ {
		cfg := &ConfigHosts{RouteModel: w13pModel(rp("/mount"), "/scope")}
		_, s, _ := resolveFiles(t, cfg, w13pClaim("/mount/scope/items/:id"))
		raw := w13pOne(t, s).raw
		if i == 0 {
			first = raw
		} else if raw != first {
			t.Errorf("the assertion differs over two runs:\n%s\n%s", first, raw)
		}
	}
	e := newBlobEnv(t)
	e.g.SetConfigHosts("testapp", &ConfigHosts{RouteModel: &RouteModel{
		Nodes: []RouteNode{{File: "app.js", Kind: "var", Name: "app"}},
		Sites: []RouteSite{{File: "app.js", Line: 2, Text: "app.get('/health', h)", Node: 0, Verbs: []string{"GET"}, Local: rp("/health")}},
	}})
	const src = "const app = express()\napp.get('/health', h)\n"
	b1 := e.checkout(t, "app.js", src)
	r1 := e.rev(t)
	e.read(t, r1, "app.js", b1, `[{"kind":"endpoint","method":"GET","target":"/health","from_type":"controller","line":2}]`)
	e.resolve(t, r1)
	if rows := w13pRows(t, e.s); len(rows) != 1 || rows[0].addr()["declared_path"] != "/health" {
		t.Fatalf("rows = %+v", rows)
	}
	gone := e.checkout(t, "app.js", "const app = express()\n")
	r2 := e.rev(t)
	files := []string{"app.js"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.g.SetConfigHosts("testapp", &ConfigHosts{RouteModel: &RouteModel{Nodes: []RouteNode{{File: "app.js", Kind: "var", Name: "app"}}}})
	e.read(t, r2, "app.js", gone, `[]`)
	e.resolve(t, r2)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, r2); err != nil {
		t.Fatal(err)
	}
	if got := activeEdgesOf(t, e.s, "EXPOSES_ENDPOINT"); len(got) != 0 {
		t.Errorf("the endpoint edge survived: %v", got)
	}
	if rows := w13pRows(t, e.s); len(rows) != 0 {
		t.Errorf("the record survived: %+v", rows)
	}
}

// The prefix is declared on the line the route is claimed at (a blueprint with its own url prefix): the evidence of
// both is one row (same file, line and extractor), so the row that stays must still carry the record.
func TestW13p3RecordSurvivesAPrefixDeclaredOnTheRouteLine(t *testing.T) {
	site := PrefixSite{File: "svc/OrderController.java", Line: 5, Text: "bp = Blueprint(url_prefix=\"/api\")"}
	cfg := prefixTable(RoutePrefix{Framework: "a", Layer: RouteLayerContext, Dir: "svc", Prefix: "/api", Sites: []PrefixSite{site}})
	cfg.RouteModel = orderModel("svc/OrderController.java")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"svc/OrderController.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/orders", FromType: "controller", Line: 5}}})
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	found := false
	for _, e := range edges {
		ev, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, r := range ev {
			var as map[string]any
			_ = json.Unmarshal([]byte(r.Assertion), &as)
			if a, ok := as["addr"].(map[string]any); ok {
				found = true
				w13pWant(t, a, `{"base_complete":true,"base_path":"/api","declared_path":"/orders","method":"GET","role":"endpoint","v":1}`)
			}
		}
	}
	if !found {
		t.Errorf("no evidence row of the endpoint carries the record")
	}
}
