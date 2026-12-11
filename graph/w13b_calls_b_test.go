package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// W13b part 1b: a call keeps the NAMES its address is read from, never a copy
// of what the names are bound to (address contract, Amendment 1), and one
// reference node stands for one ADDRESSEE, method and path.

// w13RefMeta is the metadata of a reference node.
func w13RefMeta(t *testing.T, s *store.Store, key string) map[string]any {
	t.Helper()
	n, err := s.GetNodeByKey(key)
	if err != nil || n == nil {
		t.Fatalf("node %s: %v", key, err)
	}
	m := map[string]any{}
	_ = json.Unmarshal([]byte(n.Metadata), &m)
	return m
}

// w13ActiveRefs lists the active reference nodes (endpoint nodes with status
// external) of the domain "demo" by key.
func w13ActiveRefs(t *testing.T, s *store.Store, domain string) []string {
	t.Helper()
	nodes, err := s.ListNodes(store.NodeFilter{Domain: domain, NodeType: "endpoint", Status: "external"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range nodes {
		out = append(out, n.NodeKey)
	}
	return out
}

const w13Clinics = "export async function f() {\n  return fetch(`${environment.clinicsServiceUrl}/api/v1/clinics`);\n}\n"

// 2 (task test 2): the key's value is a loopback default: the record holds no
// host (no word made from the key's name), the callee is on the via item and
// the value is no part of the record (W13b part 2: the loopback value is no binding
// either). The arrow keeps pointing at the node named after
// the key (nothing else of the graph changes).
func TestW13b_LoopbackDefaultGivesNoHostButTheCalleeOfTheName(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/clinics.ts": w13Clinics})
	cfg.Add("environment.clinicsServiceUrl", "http://localhost:8082", "src/environments/environment.ts")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/clinics.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${environment.clinicsServiceUrl}/api/v1/clinics", Method: "GET", Line: 2}}})
	rows := w13Rows(t, s)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:clinics")
	if len(svc) != 1 {
		t.Fatalf("CALLS_SERVICE rows = %+v", rows)
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "host", "port", "base_path", "host_pattern")
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["callee"] != "clinics" || via[0]["name"] != "environment.clinicsServiceUrl" {
		t.Errorf("via = %v", via)
	}
	for _, k := range []string{"value", "file", "line"} {
		if _, has := via[0][k]; has {
			t.Errorf("via[0] has %q: a call holds no value", k)
		}
	}
	key := w13RefNode(t, s, "GET", "/api/v1/clinics", "environment.clinicsServiceUrl")
	if got := w13RowsTo(rows, "CALLS_ENDPOINT", key); len(got) != 1 || mustJSON(got[0].addr()) != mustJSON(a) {
		t.Errorf("reference rows = %+v", got)
	}
}

// 3 (task test 3): a name that says nothing but "address" has no callee key at
// all (never "" and never a word of the address words). BASE_URL read from the
// environment and `baseUrl` read as a configuration key (a key with a prefix such as `environment.baseUrl` has the word of its container: calleeNameFromConfigKey reads the segments from the last).
func TestW13b_AddressOnlyNameHasNoCallee(t *testing.T) {
	for _, c := range []struct{ name, expr, src string }{
		{"BASE_URL", "${BASE}/api/v1/x", "const BASE = process.env.BASE_URL;\nexport async function f() {\n  return fetch(`${BASE}/api/v1/x`);\n}\n"},
		{"baseUrl", "${config.baseUrl}/api/v1/x", "export async function f() {\n  return fetch(`${config.baseUrl}/api/v1/x`);\n}\n"},
	} {
		cfg := w13Cfg(t, map[string]string{"src/x.ts": c.src, ".env": "BASE_URL=http://sched:8080\n"})
		cfg.Add(c.name, "http://sched:8080", ".env")
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/x.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: c.expr, Method: "GET", Line: 3}}})
		var recs []w13Row
		for _, r := range w13Rows(t, s) {
			if r.addr() != nil {
				recs = append(recs, r)
			}
		}
		if len(recs) == 0 {
			t.Fatalf("%s: no record", c.name)
		}
		for _, r := range recs {
			via := w13Via(t, r.addr())
			if via[0]["name"] != c.name {
				t.Errorf("%s: via = %v", c.name, via)
			}
			if v, has := via[0]["callee"]; has {
				t.Errorf("%s: callee = %v, want the key absent", c.name, v)
			}
			w13WantKeys(t, r.addr(), "host", "port", "base_path")
		}
	}
}

// 4 (task test 4): a literal URL stays as it was, and its reference is
// addressed to the host.
func TestW13b_LiteralUrlReferenceIsAddressedToTheHost(t *testing.T) {
	src := "export async function f() {\n  return fetch('http://billing:8080/api/v1/invoices');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2}}})
	key := w13RefNode(t, s, "GET", "/api/v1/invoices", "billing")
	if !strings.Contains(key, ":get-billing:/api/v1/invoices") {
		t.Errorf("reference key %s", key)
	}
	n, _ := s.GetNodeByKey(key)
	if n.Name != "GET /api/v1/invoices" {
		t.Errorf("name = %q, want METHOD /path", n.Name)
	}
	if m := w13RefMeta(t, s, key); m["addressee"] != "billing" {
		t.Errorf("metadata = %v", m)
	}
	svc := w13RowsTo(w13Rows(t, s), "CALLS_SERVICE", "service:external_system:demo:billing")
	if len(svc) != 1 {
		t.Fatalf("rows = %+v", w13Rows(t, s))
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "via")
	if a["host"] != "billing" || a["port"] != "8080" || a["base_path"] != "" {
		t.Errorf("addr = %v", a)
	}
}

// 5 (task test 5): one file asks `GET /health` of two services through two
// variables: two reference nodes, each with its own edge, row and via.
func TestW13b_SamePathToTwoVariablesIsTwoReferences(t *testing.T) {
	src := "export async function f() {\n  await fetch(`${ORDERS_URL}/health`);\n  return fetch(`${STOCK_URL}/health`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/h.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/h.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${ORDERS_URL}/health", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK_URL}/health", Method: "GET", Line: 3},
	}})
	rows := w13Rows(t, s)
	seen := map[string]bool{}
	for _, v := range []string{"ORDERS_URL", "STOCK_URL"} {
		key := w13RefNode(t, s, "GET", "/health", v)
		seen[key] = true
		n, _ := s.GetNodeByKey(key)
		if n.Name != "GET /health" {
			t.Errorf("%s: name = %q", v, n.Name)
		}
		if m := w13RefMeta(t, s, key); m["addressee"] != v {
			t.Errorf("%s: metadata = %v", v, m)
		}
		got := w13RowsTo(rows, "CALLS_ENDPOINT", key)
		if len(got) != 1 {
			t.Fatalf("%s: rows = %+v", v, got)
		}
		if via := w13Via(t, got[0].addr()); len(via) != 1 || via[0]["name"] != v {
			t.Errorf("%s: via = %v", v, via)
		}
	}
	if len(seen) != 2 {
		t.Errorf("reference keys = %v, want two", seen)
	}
	if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 2 {
		t.Errorf("reference nodes = %v, want two", refs)
	}
}

// 6 (task test 6): two files ask the same addressee the same method and path:
// one reference node, two evidence rows (one per caller edge).
func TestW13b_SameAddresseeSameCallFromTwoFilesIsOneReference(t *testing.T) {
	one := "export async function f() {\n  return fetch(`${ORDERS_URL}/health`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/a.ts": one, "src/b.ts": one})
	_, s, _ := resolveFiles(t, cfg,
		srcFacts{"src/a.ts", []Fact{{Kind: "http_call", From: "A", FromType: "provider", Target: "${ORDERS_URL}/health", Method: "GET", Line: 2}}},
		srcFacts{"src/b.ts", []Fact{{Kind: "http_call", From: "B", FromType: "provider", Target: "${ORDERS_URL}/health", Method: "GET", Line: 2}}})
	key := w13RefNode(t, s, "GET", "/health", "ORDERS_URL")
	if m := w13RefMeta(t, s, key); m["addressee"] != "ORDERS_URL" {
		t.Errorf("metadata = %v, want the addressee as written", m)
	}
	if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 1 {
		t.Errorf("reference nodes = %v, want one", refs)
	}
	got := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", key)
	files := map[string]bool{}
	for _, r := range got {
		files[r.file] = true
	}
	if len(got) != 2 || len(files) != 2 {
		t.Errorf("rows on the reference = %+v, want one per file", got)
	}
}

// 7 (task test 7): the repository serves GET /api/v1/items and calls
// GET ${STOCK_URL}/api/v1/items: the own endpoint stays active and is not the
// target, the reference exists, and nothing is dropped as an own key.
func TestW13b_CallWithAnAddresseeKeepsTheOwnEndpointAndGetsItsOwnReference(t *testing.T) {
	src := "export async function f() {\n  return fetch(`${STOCK_URL}/api/v1/items`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK_URL}/api/v1/items", Method: "GET", Line: 2}}},
		srcFacts{"src/items.controller.ts", []Fact{{Kind: "endpoint", Method: "GET", Target: "/api/v1/items", FromType: "controller"}}})
	own, _ := normalizeEndpointKey("demo", "GET", "/api/v1/items")
	if n, err := s.GetNodeByKey(own); err != nil || n.Status != "active" {
		t.Fatalf("own endpoint = %+v (%v)", n, err)
	}
	ref := w13RefNode(t, s, "GET", "/api/v1/items", "STOCK_URL")
	for _, e := range activeEdgesOf(t, s, "CALLS_ENDPOINT") {
		if strings.HasSuffix(e, " -> "+own) {
			t.Errorf("a call with an addressee is linked to the own endpoint: %s", e)
		}
	}
	if got := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", ref); len(got) != 1 {
		t.Errorf("rows on the reference = %+v", got)
	}
	if rows := ledgerRowsOf(g, CodeCallRefOwnKey); len(rows) != 0 {
		t.Errorf("%s rows = %d, want 0", CodeCallRefOwnKey, len(rows))
	}
}

// 8 (task test 8): a literal host and a variable with the same path are two
// references: the addressees differ as the code writes them.
func TestW13b_LiteralHostAndVariableWithOnePathAreTwoReferences(t *testing.T) {
	src := "export async function f() {\n  await fetch('http://billing/api/x');\n  return fetch(`${BILLING_URL}/api/x`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing/api/x", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${BILLING_URL}/api/x", Method: "GET", Line: 3},
	}})
	a := w13RefNode(t, s, "GET", "/api/x", "billing")
	b := w13RefNode(t, s, "GET", "/api/x", "BILLING_URL")
	if a == b {
		t.Fatalf("one key for two addressees: %s", a)
	}
	if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 2 {
		t.Errorf("reference nodes = %v, want two", refs)
	}
}

// the key: readable, one function, lower case, a character the key cannot hold is "-"
func TestW13b_ReferenceKeyForm(t *testing.T) {
	for _, c := range []struct{ method, path, addressee, key, name string }{
		{"get", "/health", "", "contract:endpoint:d:get:/health", "GET /health"},
		{"GET", "/Health/{id}", "Orders_URL", "contract:endpoint:d:get-orders_url:/health/:id", "GET /Health/:id"},
		{"POST", "/a", "Billing.Svc.Example", "contract:endpoint:d:post-billing-svc-example:/a", "POST /a"},
		{"", "/a", "services:Fleet:Url", "contract:endpoint:d:get-services-fleet-url:/a", "GET /a"},
		{"GET", "/a", "cfg.slotsServiceUrl", "contract:endpoint:d:get-cfg-slotsserviceurl:/a", "GET /a"},
		{"GET", "/a", "[::1]", "contract:endpoint:d:get----1-:/a", "GET /a"},
	} {
		key, name := referenceKey("d", c.method, c.path, c.addressee)
		if key != c.key || name != c.name {
			t.Errorf("referenceKey(%q,%q,%q) = %q, %q; want %q, %q", c.method, c.path, c.addressee, key, name, c.key, c.name)
		}
		if again := canonicalNodeKey(key); again != key {
			t.Errorf("%s is not a fixed point of the key rule: %s", key, again)
		}
	}
	if k1, _ := normalizeEndpointKey("d", "GET", "/health"); k1 != "contract:endpoint:d:get:/health" {
		t.Errorf("an endpoint's key changed: %s", k1)
	}
}

// 9 (task test 9): a graph that holds a reference under the key of the build
// before (no addressee) and an arrow to it, with its row at the call site:
// resolved again with this code the call is stated under the new key, the old
// row goes stale with the file and the retirement leaves no active old-key
// reference.
func TestW13b_OldKeyReferenceIsRetiredWhenTheCallIsStatedUnderTheNewKey(t *testing.T) {
	e := newBlobEnv(t)
	idx := &CodeIndex{}
	types := NewIndexTypes()
	idx.AddFile(lexis.Scan("src/slots.ts", []byte(w13Slots), nil), types)
	idx.Finish(types)
	e.g.SetConfigHosts("testapp", &ConfigHosts{Code: idx})
	facts := `[{"kind":"http_call","from":"Client","from_type":"provider","method":"GET","target":"${BASE}/api/v1/slots/{id}","line":3}]`
	b1 := e.checkout(t, "src/slots.ts", w13Slots)
	r1 := e.rev(t)
	e.read(t, r1, "src/slots.ts", b1, facts)
	e.resolve(t, r1)

	oldKey, _ := normalizeEndpointKey("testapp", "GET", "/api/v1/slots/{id}")
	newKey, _ := referenceKey("testapp", "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
	if oldKey == newKey {
		t.Fatalf("the reference of an addressee has the key without one: %s", newKey)
	}
	// what the build before wrote: the node under the old key, an arrow to it, and its row
	var from store.EdgeRow
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, ed := range edges {
		if ed.Active && ed.ToNodeKey == newKey {
			from = ed
		}
	}
	if from.FromNodeKey == "" {
		t.Fatalf("no arrow to %s after the first resolve", newKey)
	}
	oldID, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: oldKey, Layer: "contract", NodeType: "endpoint", DomainKey: "testapp",
		Name: "GET /api/v1/slots/:id", Status: "external", FirstSeenRevisionID: r1, LastSeenRevisionID: r1,
		Confidence: 0.8, Freshness: 1, TrustScore: 0.8, Metadata: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldEdge := from.FromNodeKey + "->" + oldKey + ":CALLS_ENDPOINT"
	if _, err := e.s.UpsertEdge(store.EdgeRow{
		EdgeKey: oldEdge, FromNodeID: from.FromNodeID, ToNodeID: oldID,
		FromNodeKey: from.FromNodeKey, ToNodeKey: oldKey,
		EdgeType: "CALLS_ENDPOINT", DerivationKind: "linked", Active: true,
		LastSeenRevisionID: r1, Confidence: 0.8, Freshness: 1, TrustScore: 0.8, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.resolverEdgeEvidence(oldEdge, validate.EvidenceInput{
		TargetKind: "edge", SourceKind: "file", FilePath: "src/slots.ts", LineStart: 3, LineEnd: 3,
		ExtractorID: "chronicle-scan", ExtractorVersion: "1.0", Confidence: 0.8, RevisionID: r1,
		AssertionKind: "text_contains", Assertion: `{"substring":"/api/v1/slots/{id}","method":"GET","url":"${BASE}/api/v1/slots/{id}"}`,
	}); err != nil {
		t.Fatal(err)
	}

	// the file is read again (the code is the same, the text is not): the rows
	// that stood on it go stale, the new resolve states the call again
	edited := w13Slots + "// read again\n"
	b2 := e.checkout(t, "src/slots.ts", edited)
	r2 := e.rev(t)
	files := []string{"src/slots.ts"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.read(t, r2, "src/slots.ts", b2, facts)
	e.resolve(t, r2)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, r2); err != nil {
		t.Fatal(err)
	}
	if n, err := e.s.GetNodeByKey(oldKey); err == nil && (n.Status == "external" || n.Status == "active") {
		t.Errorf("the old-key reference is still %s", n.Status)
	}
	if ed, err := e.s.GetEdgeByKey(oldEdge); err == nil && ed.Active {
		t.Errorf("the arrow to the old-key reference is still active")
	}
	if n, err := e.s.GetNodeByKey(newKey); err != nil || n.Status != "external" {
		t.Errorf("the new reference = %+v (%v), want status external", n, err)
	}
	if ed, err := e.s.GetEdgeByKey(from.FromNodeKey + "->" + newKey + ":CALLS_ENDPOINT"); err != nil || !ed.Active {
		t.Errorf("the arrow to the new reference = %+v (%v), want it active", ed, err)
	}
}

// the callee of a via item: the word the name itself names, for an item of part
// base or host whatever its kind; a symbol from its last member.
func TestW13b_ViaCallee(t *testing.T) {
	for _, c := range []struct {
		v    callVia
		want string
	}{
		{callVia{Name: "CLINICS_SERVICE_URL", Kind: "env", Part: "base"}, "clinics"},
		{callVia{Name: "clinicsServiceUrl", Kind: "config", Part: "base"}, "clinics"},
		{callVia{Name: "VITE_GATEWAY_URL", Kind: "env", Part: "base"}, "gateway"},
		{callVia{Name: "FLEET_HOST", Kind: "env", Part: "host"}, "fleet"},
		{callVia{Name: "settings.clinicsServiceUrl", Kind: "symbol", Part: "base"}, "clinics"},
		{callVia{Name: "cfg?.urls[\"fleet\"]", Kind: "symbol", Part: "base"}, "fleet"},
		{callVia{Name: "cfg.url", Kind: "symbol", Part: "base"}, ""},
		{callVia{Name: "BASE_URL", Kind: "env", Part: "base"}, ""},
		{callVia{Name: "baseUrl", Kind: "config", Part: "base"}, ""},
		{callVia{Name: "FLEET_PORT", Kind: "env", Part: "port"}, ""},
		{callVia{Name: "FLEET_SCHEME", Kind: "env", Part: "scheme"}, ""},
	} {
		if got := c.v.callee(); got != c.want {
			t.Errorf("callee(%+v) = %q, want %q", c.v, got, c.want)
		}
		rec := callAddr{Via: []callVia{c.v}}.record()
		item := rec["via"].([]map[string]any)[0]
		if v, has := item["callee"]; has != (c.want != "") || has && v != c.want {
			t.Errorf("record of %+v has callee %v (present %v), want %q", c.v, v, has, c.want)
		}
	}
}

// the addressee of a call: the literal host, else the first via item of part
// base or host, else none.
func TestW13b_Addressee(t *testing.T) {
	for _, c := range []struct {
		a    callAddr
		want string
	}{
		{callAddr{Host: "billing", Port: "8080"}, "billing"},
		{callAddr{Via: []callVia{{Name: "ORDERS_URL", Kind: "env", Part: "base"}}}, "ORDERS_URL"},
		{callAddr{Via: []callVia{{Name: "FLEET_PORT", Kind: "env", Part: "port"}, {Name: "FLEET_NAME", Kind: "env", Part: "host"}}}, "FLEET_NAME"},
		{callAddr{Via: []callVia{{Name: "FLEET_PORT", Kind: "env", Part: "port"}}}, ""},
		{callAddr{CodePath: "/x"}, ""},
		{callAddr{Host: "sched", Via: []callVia{{Name: "SLOTS_BASE", Kind: "env", Part: "base"}}}, "sched"},
	} {
		if got := c.a.addressee(); got != c.want {
			t.Errorf("addressee(%+v) = %q, want %q", c.a, got, c.want)
		}
	}
}
