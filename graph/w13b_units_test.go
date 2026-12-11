package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 2: deployment units carry their names, every address value is a binding.

// w13uEdges lists the active BINDS_ADDRESS edges with their rows read.
type w13uRow struct {
	Var, Value, Environment, File, Origin string
	Line                                  int
}
type w13uEdge struct {
	from, to string
	rows     []w13uRow
}

func w13uBindEdges(t *testing.T, s *store.Store) []w13uEdge {
	t.Helper()
	edges, err := s.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS"})
	if err != nil {
		t.Fatal(err)
	}
	var out []w13uEdge
	for _, e := range edges {
		if !e.Active {
			continue
		}
		var md struct {
			Bindings []w13uRow `json:"bindings"`
		}
		if err := json.Unmarshal([]byte(e.Metadata), &md); err != nil {
			t.Fatalf("metadata %s: %v", e.Metadata, err)
		}
		out = append(out, w13uEdge{from: e.FromNodeKey, to: e.ToNodeKey, rows: md.Bindings})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].from+out[i].to < out[j].from+out[j].to })
	return out
}

// w13uUnitRecords reads the unit records of a node's evidence rows.
func w13uUnitRecords(t *testing.T, s *store.Store, key string) []map[string]any {
	t.Helper()
	n, err := s.GetNodeByKey(key)
	if err != nil || n == nil {
		t.Fatalf("node %s: %v %v", key, n, err)
	}
	evs, err := s.ListEvidenceByNode(n.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, ev := range evs {
		var as map[string]any
		if json.Unmarshal([]byte(ev.Assertion), &as) != nil {
			continue
		}
		if a, ok := as["addr"].(map[string]any); ok && a["role"] == "unit" {
			out = append(out, a)
		}
	}
	return out
}

// 1 (graph side): a declared unit has its node whether or not it binds an address, with a record
// that holds exactly what the document gave.
func TestW13u_DeclaredUnitsHaveNodeAndRecord(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.AddUnit(DeployUnit{Name: "acme-sync", Site: PrefixSite{File: "docker-compose.yml", Line: 4, Text: "sync:"},
		Names: []UnitName{{"sync", "unit"}, {"sync-1", "container"}, {"sync.local", "hostname"}, {"syncer", "network_alias"}},
		Image: "ghcr.io/acme/acme-sync", Build: "../sync", Ports: []string{"80", "9000"}})
	cfg.AddUnit(DeployUnit{Name: "bare", Site: PrefixSite{File: "docker-compose.yml", Line: 12, Text: "bare:"}, Names: []UnitName{{"bare", "unit"}}})
	_, s, _ := resolveFiles(t, cfg)
	for _, name := range []string{"acme-sync", "bare"} {
		n, err := s.GetNodeByKey("service:service:demo:" + name)
		if err != nil || n == nil || n.Status != "external" {
			t.Fatalf("unit %s: node %+v %v, want an external service node", name, n, err)
		}
	}
	recs := w13uUnitRecords(t, s, "service:service:demo:acme-sync")
	if len(recs) != 1 {
		t.Fatalf("records = %v", recs)
	}
	const want = `{"build":"../sync","image":"ghcr.io/acme/acme-sync","names":[{"kind":"unit","name":"sync"},{"kind":"container","name":"sync-1"},{"kind":"hostname","name":"sync.local"},{"kind":"network_alias","name":"syncer"}],"ports":["80","9000"],"role":"unit","v":1}`
	if got := mustJSON(recs[0]); got != want {
		t.Errorf("record = %s\nwant     %s", got, want)
	}
	bare := w13uUnitRecords(t, s, "service:service:demo:bare")
	if len(bare) != 1 {
		t.Fatalf("bare records = %v", bare)
	}
	for _, k := range []string{"image", "build", "ports"} {
		if _, has := bare[0][k]; has {
			t.Errorf("the bare unit's record has %q: %v", k, bare[0])
		}
	}
}

// 3/9 (graph side): the rows of an address table name no unit: one edge from the node of the
// document, every row has origin deploy, no service node is made for the file.
func TestW13u_AddressTableRowsComeFromTheDocument(t *testing.T) {
	cfg := &ConfigHosts{}
	for i, v := range []string{"ORDERS_URL", "BILLING_URL", "STOCK_URL"} {
		cfg.AddBinding(EnvBinding{Var: v, Value: "http://" + strings.ToLower(v[:len(v)-4]) + ":8080", Env: "prod", NoUnit: true, Origin: BindOriginDeploy,
			Site: PrefixSite{File: "deploy/envs/prod.env", Line: i + 1, Text: v + "=x"}, Target: strings.ToLower(v[:len(v)-4])})
	}
	_, s, _ := resolveFiles(t, cfg)
	edges := w13uBindEdges(t, s)
	if len(edges) != 3 {
		t.Fatalf("edges = %+v", edges)
	}
	for _, e := range edges {
		if !strings.HasPrefix(e.from, "code:") || strings.HasPrefix(e.from, "service:") {
			t.Errorf("source %s is not the document's node", e.from)
		}
		for _, r := range e.rows {
			if r.Origin != "deploy" || r.File != "deploy/envs/prod.env" || r.Environment != "prod" {
				t.Errorf("row = %+v", r)
			}
		}
	}
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo", Layer: "service", NodeType: "service"})
	if len(nodes) != 0 {
		t.Errorf("a service node was made for a file: %+v", nodes)
	}
}

// 9 (existing unit-environment test): the unit bindings carry origin deploy.
func TestW13u_UnitBindingRowsSayDeploy(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.AddBinding(EnvBinding{Unit: "acme-pricer", Var: "RATES_URL", Value: "http://acme-rates:80", Env: "base", Target: "acme-rates",
		Site: PrefixSite{File: "values.yaml", Line: 3, Text: "value: http://acme-rates:80"}})
	_, s, _ := resolveFiles(t, cfg)
	edges := w13uBindEdges(t, s)
	if len(edges) != 1 || len(edges[0].rows) != 1 || edges[0].rows[0].Origin != "deploy" {
		t.Fatalf("edges = %+v", edges)
	}
}

// w13uOrders is a repository with one service (its package manifest) and a call that reads a name.
func w13uOrders(t *testing.T, files map[string]string, extra ...srcFacts) (*ConfigHosts, []srcFacts) {
	t.Helper()
	cfg := w13Cfg(t, files)
	fs := []srcFacts{{"package.json", []Fact{{Kind: "declares_service", To: "shop", FromType: "file"}}}}
	return cfg, append(fs, extra...)
}

const w13uCaller = "export async function orders() {\n  return fetch(`${settings.ordersUrl}/api/v1/orders`);\n}\n"

func w13uCallFact() srcFacts {
	return srcFacts{"src/orders.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${settings.ordersUrl}/api/v1/orders", Method: "GET", Line: 2}}}
}

// 10: the repository's own configuration is a binding; the call holds the name and no value.
func TestW13u_OwnConfigValueIsABindingNotACallField(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/orders.ts": w13uCaller, "config/app.yml": "# c\nordersUrl: http://orders:8080/api\n"}, w13uCallFact())
	cfg.Add("ordersUrl", "http://orders:8080/api", "config/app.yml")
	w13mReader(cfg, "config/app.yml", ReaderNamed, "src/orders.ts", 1) // the document is read (W13b part 4); how is not this test's matter
	_, s, _ := resolveFiles(t, cfg, fs...)
	a := w13cAt(t, s, "src/orders.ts", 2)
	via := w13Via(t, a)
	if len(via) != 1 {
		t.Fatalf("via = %v (record %v)", via, a)
	}
	for _, k := range []string{"value", "file", "line"} {
		if _, has := via[0][k]; has {
			t.Errorf("via[0] has %q: %v", k, via[0])
		}
	}
	name, _ := via[0]["name"].(string)
	edges := w13uBindEdges(t, s)
	if len(edges) != 1 || edges[0].from != "service:service:demo:shop" {
		t.Fatalf("edges = %+v", edges)
	}
	rows := edges[0].rows
	if len(rows) != 1 || rows[0].Var != name || rows[0].Origin != "config" || rows[0].Value != "http://orders:8080/api" ||
		rows[0].File != "config/app.yml" || rows[0].Line != 2 || rows[0].Environment != "base" {
		t.Errorf("rows = %+v (name %q)", rows, name)
	}
}

const w13uDefaultSrc = "const STOCK = process.env.STOCK_URL ?? \"http://stock:9000\";\nexport async function stock() {\n  return fetch(`${STOCK}/api/v1/stock`);\n}\n"

// 11: a default in the code is a row of origin default at the line of the default.
func TestW13u_DefaultInCodeIsABinding(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/stock.ts": w13uDefaultSrc},
		srcFacts{"src/stock.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK}/api/v1/stock", Method: "GET", Line: 3}}})
	_, s, _ := resolveFiles(t, cfg, fs...)
	a := w13cAt(t, s, "src/stock.ts", 3)
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["name"] != "STOCK_URL" {
		t.Fatalf("via = %v", via)
	}
	if _, has := via[0]["value"]; has {
		t.Errorf("the record holds a value: %v", via[0])
	}
	edges := w13uBindEdges(t, s)
	if len(edges) != 1 || len(edges[0].rows) != 1 {
		t.Fatalf("edges = %+v", edges)
	}
	r := edges[0].rows[0]
	if r.Origin != "default" || r.Environment != "base" || r.Var != "STOCK_URL" || r.Value != "http://stock:9000" || r.File != "src/stock.ts" || r.Line != 1 {
		t.Errorf("row = %+v", r)
	}
}

// 12: a loopback default is no binding, no value in the record, the record keeps name and callee.
func TestW13u_LoopbackDefaultIsNoBinding(t *testing.T) {
	src := strings.ReplaceAll(w13uDefaultSrc, "http://stock:9000", "http://localhost:8082")
	cfg, fs := w13uOrders(t, map[string]string{"src/stock.ts": src},
		srcFacts{"src/stock.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK}/api/v1/stock", Method: "GET", Line: 3}}})
	_, s, _ := resolveFiles(t, cfg, fs...)
	via := w13Via(t, w13cAt(t, s, "src/stock.ts", 3))
	if len(via) != 1 || via[0]["name"] != "STOCK_URL" || via[0]["callee"] != "stock" {
		t.Fatalf("via = %v", via)
	}
	if _, has := via[0]["value"]; has {
		t.Errorf("the record holds a value: %v", via[0])
	}
	if edges := w13uBindEdges(t, s); len(edges) != 0 {
		t.Errorf("a loopback value became a binding: %+v", edges)
	}
}

// 13: two services of one repository, each with its own configuration file that binds the same key
// to a different host: two edges, each from the service that owns its file.
func TestW13u_EachServiceBindsItsOwnConfig(t *testing.T) {
	files := map[string]string{
		"a/src/orders.ts": w13uCaller, "a/config/app.yml": "ordersUrl: http://orders-a:8080\n",
		"b/src/orders.ts": w13uCaller, "b/config/app.yml": "ordersUrl: http://orders-b:8080\n",
	}
	cfg := w13Cfg(t, files)
	cfg.Add("ordersUrl", "http://orders-a:8080", "a/config/app.yml")
	cfg.Add("ordersUrl", "http://orders-b:8080", "b/config/app.yml")
	w13mReader(cfg, "a/config/app.yml", ReaderNamed, "a/src/orders.ts", 1)
	w13mReader(cfg, "b/config/app.yml", ReaderNamed, "b/src/orders.ts", 1)
	fs := []srcFacts{
		{"a/package.json", []Fact{{Kind: "declares_service", To: "svc-a", FromType: "file"}}},
		{"b/package.json", []Fact{{Kind: "declares_service", To: "svc-b", FromType: "file"}}},
		{"a/src/orders.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${settings.ordersUrl}/api/v1/orders", Method: "GET", Line: 2}}},
		{"b/src/orders.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${settings.ordersUrl}/api/v1/orders", Method: "GET", Line: 2}}},
	}
	_, s, _ := resolveFiles(t, cfg, fs...)
	edges := w13uBindEdges(t, s)
	got := map[string]string{}
	for _, e := range edges {
		for _, r := range e.rows {
			got[e.from] = r.File
		}
	}
	if len(edges) != 2 || got["service:service:demo:svc-a"] != "a/config/app.yml" || got["service:service:demo:svc-b"] != "b/config/app.yml" {
		t.Errorf("edges = %+v", edges)
	}
}

// 14: a repository that declares no service at all is one unit: the row of a document its code reads hangs on
// the document's own node (a repository that has services and a document none of them owns:
// TestW13m_DocumentOutsideEveryServiceOfARepositoryThatHasServicesIsNoBinding).
func TestW13u_ConfigFileOfARepositoryWithNoServiceHangsOnTheFile(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"x/config/app.yml": "ordersUrl: http://orders:8080\n"})
	cfg.Add("ordersUrl", "http://orders:8080", "x/config/app.yml")
	w13mReader(cfg, "x/config/app.yml", ReaderNamed, "x/src/load.ts", 1)
	g, s, _ := resolveFiles(t, cfg)
	edges := w13uBindEdges(t, s)
	if len(edges) != 1 || len(edges[0].rows) != 1 || edges[0].from != "code:file:demo:x/config/app" {
		t.Fatalf("edges = %+v", edges)
	}
	if r := edges[0].rows[0]; r.Var != "ordersUrl" || r.Origin != "config" || r.File != "x/config/app.yml" || r.Line != 1 {
		t.Errorf("row = %+v", r)
	}
	wantLedger(t, g, CodeBindOwnAdd, OutcomeAdded, "x/config/app.yml")
	if n := len(ledgerRowsOf(g, CodeBindNoOwner)); n != 0 {
		t.Errorf("no-owner rows = %d", n)
	}
}

// 15: incremental. The configuration value changes host: the old binding is retired, the new one
// is active, the call's evidence row and reference node are unchanged.
func TestW13u_ConfigValueChangesHostIncrementally(t *testing.T) {
	e := newBlobEnv(t)
	call := "export async function orders() {\n  return fetch(`${settings.ordersUrl}/api/v1/orders`);\n}\n"
	idx := &CodeIndex{}
	cfg := &ConfigHosts{Code: idx, Root: e.root}
	cfg.Add("ordersUrl", "http://orders:8080", "config/app.yml")
	w13mReader(cfg, "config/app.yml", ReaderNamed, "src/orders.ts", 1)
	e.g.SetConfigHosts("testapp", cfg)
	callBlob := e.checkout(t, "src/orders.ts", call)
	pkgBlob := e.checkout(t, "package.json", "{}")
	cfgBlob := e.checkout(t, "config/app.yml", "ordersUrl: http://orders:8080\n")
	r1 := e.rev(t)
	e.read(t, r1, "package.json", pkgBlob, `[{"kind":"declares_service","to":"shop","from_type":"file"}]`)
	e.read(t, r1, "src/orders.ts", callBlob, `[{"kind":"http_call","from":"Client","from_type":"provider","method":"GET","target":"${settings.ordersUrl}/api/v1/orders","line":2}]`)
	e.read(t, r1, "config/app.yml", cfgBlob, `[]`)
	e.resolve(t, r1)
	first := w13uBindEdges(t, e.s)
	if len(first) != 1 || first[0].rows[0].Value != "http://orders:8080" {
		t.Fatalf("first = %+v", first)
	}
	callRowsBefore := w13uRowsText(t, e.s)

	// the configuration file changes host; the code file is not read again
	cfg2 := &ConfigHosts{Code: idx, Root: e.root}
	cfg2.Add("ordersUrl", "http://orders-v2:8080", "config/app.yml")
	w13mReader(cfg2, "config/app.yml", ReaderNamed, "src/orders.ts", 1)
	e.g.SetConfigHosts("testapp", cfg2)
	cfgBlob2 := e.checkout(t, "config/app.yml", "ordersUrl: http://orders-v2:8080\n")
	r2 := e.rev(t)
	files := []string{"config/app.yml"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.read(t, r2, "config/app.yml", cfgBlob2, `[]`)
	e.resolve(t, r2)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, r2); err != nil {
		t.Fatal(err)
	}
	second := w13uBindEdges(t, e.s)
	if len(second) != 1 || !strings.HasSuffix(second[0].to, ":orders-v2") || second[0].rows[0].Value != "http://orders-v2:8080" {
		t.Fatalf("second = %+v (first %+v)", second, first)
	}
	callRowsAfter := w13uRowsText(t, e.s)
	if strings.Join(callRowsBefore, "\n") != strings.Join(callRowsAfter, "\n") {
		t.Errorf("the call's rows changed:\n%s\n--\n%s", strings.Join(callRowsBefore, "\n"), strings.Join(callRowsAfter, "\n"))
	}
}

// w13uRowsText lists the call-site rows of the reference edges (type, target, file:line, record).
func w13uRowsText(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	for _, r := range w13Rows(t, s) {
		if r.edgeType != "CALLS_ENDPOINT" {
			continue
		}
		out = append(out, r.edgeType+" "+r.to+" "+r.file+":"+itoa(r.line)+" "+mustJSON(r.addr()))
	}
	sort.Strings(out)
	return out
}

// 8 (graph side): a table row that goes away is retired with its evidence when the file is read again.
func TestW13u_TableRowRemovedIsRetired(t *testing.T) {
	e := newBlobEnv(t)
	mk := func(rows ...string) *ConfigHosts {
		c := &ConfigHosts{Root: e.root}
		for i, v := range rows {
			c.AddBinding(EnvBinding{Var: v, Value: "http://" + strings.ToLower(v) + ":80", Env: "prod", NoUnit: true, Origin: BindOriginDeploy,
				Site: PrefixSite{File: "deploy/envs/prod.env", Line: i + 1, Text: v + "=http://" + strings.ToLower(v) + ":80"}, Target: strings.ToLower(v)})
		}
		return c
	}
	e.g.SetConfigHosts("testapp", mk("ORDERS_URL", "STOCK_URL"))
	b1 := e.checkout(t, "deploy/envs/prod.env", "ORDERS_URL=http://orders_url:80\nSTOCK_URL=http://stock_url:80\n")
	r1 := e.rev(t)
	e.read(t, r1, "deploy/envs/prod.env", b1, `[]`)
	e.resolve(t, r1)
	if got := w13uBindEdges(t, e.s); len(got) != 2 {
		t.Fatalf("first = %+v", got)
	}
	e.g.SetConfigHosts("testapp", mk("ORDERS_URL"))
	b2 := e.checkout(t, "deploy/envs/prod.env", "ORDERS_URL=http://orders_url:80\n")
	r2 := e.rev(t)
	files := []string{"deploy/envs/prod.env"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.read(t, r2, "deploy/envs/prod.env", b2, `[]`)
	e.resolve(t, r2)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, r2); err != nil {
		t.Fatal(err)
	}
	got := w13uBindEdges(t, e.s)
	if len(got) != 1 || got[0].rows[0].Var != "ORDERS_URL" {
		t.Errorf("after = %+v", got)
	}
}
