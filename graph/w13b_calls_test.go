package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
)

// W13b: every call that is kept leaves a record (address contract v1, role
// "call") on the evidence row at the call site, and a call whose base address
// is a name nothing in the repository binds is kept as a reference.

// w13Cfg writes the files under a temp root (the cwd) and returns a config
// table whose code index reads them.
func w13Cfg(t *testing.T, files map[string]string) *ConfigHosts {
	t.Helper()
	writeTree(t, files)
	idx := &CodeIndex{}
	types := NewIndexTypes()
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if strings.HasSuffix(p, ".env") {
			continue
		}
		idx.AddFile(lexis.Scan(p, []byte(files[p]), nil), types)
	}
	idx.Finish(types)
	return &ConfigHosts{Code: idx}
}

// w13Row is one evidence row at a call site with its assertion read.
type w13Row struct {
	edgeType string
	to       string
	file     string
	line     int
	raw      string
	as       map[string]any
}

func (r w13Row) addr() map[string]any {
	a, _ := r.as["addr"].(map[string]any)
	return a
}

// w13Rows lists the active CALLS_SERVICE and CALLS_ENDPOINT edges' evidence rows
// that stand on a source file (the config-file row of a config-derived call
// confirms the value and is no call site).
func w13Rows(t *testing.T, s *store.Store) []w13Row {
	t.Helper()
	var out []w13Row
	for _, typ := range []string{"CALLS_SERVICE", "CALLS_ENDPOINT"} {
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: typ})
		for _, e := range edges {
			if !e.Active {
				continue
			}
			ev, _ := s.ListEvidenceByEdge(e.EdgeID)
			for _, r := range ev {
				if r.ASTRule == store.ConfigValueRule {
					continue
				}
				row := w13Row{edgeType: typ, to: e.ToNodeKey, file: r.FilePath, line: r.LineStart, raw: r.Assertion}
				_ = json.Unmarshal([]byte(r.Assertion), &row.as)
				out = append(out, row)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.edgeType != b.edgeType {
			return a.edgeType < b.edgeType
		}
		if a.to != b.to {
			return a.to < b.to
		}
		return a.line < b.line
	})
	return out
}

func w13RowsTo(rows []w13Row, edgeType, to string) []w13Row {
	var out []w13Row
	for _, r := range rows {
		if r.edgeType == edgeType && r.to == to {
			out = append(out, r)
		}
	}
	return out
}

func w13NoExternals(t *testing.T, s *store.Store) {
	t.Helper()
	if ext := externalNames(t, s); len(ext) != 0 {
		t.Errorf("external_system nodes = %v, want none", ext)
	}
	if got := activeEdgesOf(t, s, "CALLS_SERVICE"); len(got) != 0 {
		t.Errorf("CALLS_SERVICE edges = %v, want none", got)
	}
}

func w13RefNode(t *testing.T, s *store.Store, method, path, addressee string) string {
	t.Helper()
	key, _ := referenceKey("demo", method, path, addressee)
	n, err := s.GetNodeByKey(key)
	if err != nil || n == nil || n.Status != "external" {
		t.Fatalf("reference node %s = %+v (%v), want status external", key, n, err)
	}
	return key
}

func w13Str(a map[string]any, k string) (string, bool) {
	v, ok := a[k]
	if !ok {
		return "", false
	}
	s, isStr := v.(string)
	return s, isStr
}

func w13Via(t *testing.T, a map[string]any) []map[string]any {
	t.Helper()
	raw, ok := a["via"].([]any)
	if !ok {
		t.Fatalf("no via in %v", a)
	}
	var out []map[string]any
	for _, v := range raw {
		out = append(out, v.(map[string]any))
	}
	return out
}

func w13WantKeys(t *testing.T, a map[string]any, absent ...string) {
	t.Helper()
	if a == nil {
		t.Fatal("no addr record")
	}
	if a["v"] != float64(1) || a["role"] != "call" {
		t.Errorf("addr v/role = %v/%v", a["v"], a["role"])
	}
	for _, k := range absent {
		if _, has := a[k]; has {
			t.Errorf("addr has %q = %v, want the key absent", k, a[k])
		}
	}
}

const w13Slots = "const BASE = process.env.SLOTS_BASE;\nexport async function slot(id: string) {\n  return fetch(`${BASE}/api/v1/slots/${id}`);\n}\n"

func w13SlotsFact(file string) srcFacts {
	return srcFacts{file, []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${BASE}/api/v1/slots/{id}", Method: "GET", Line: 3}}}
}

// 1: a base address read from an environment variable nothing binds: kept as a
// reference, the variable's name in via, no host, no base path, no node named
// after the variable.
func TestW13b_UnboundEnvBaseIsAKeptReference(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/slots.ts": w13Slots})
	g, s, res := resolveFiles(t, cfg, w13SlotsFact("src/slots.ts"))
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved = %+v", res.Unresolved)
	}
	key := w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
	w13NoExternals(t, s)
	rows := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", key)
	if len(rows) != 1 {
		t.Fatalf("rows on the reference edge = %+v", rows)
	}
	r := rows[0]
	if r.line != 3 {
		t.Errorf("row at line %d, want 3", r.line)
	}
	a := r.addr()
	w13WantKeys(t, a, "host", "base_path", "port", "host_pattern")
	if a["method"] != "GET" || a["code_path"] != "/api/v1/slots/{}" {
		t.Errorf("method/code_path = %v/%v", a["method"], a["code_path"])
	}
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["name"] != "SLOTS_BASE" || via[0]["kind"] != "env" || via[0]["part"] != "base" {
		t.Errorf("via = %v", via)
	}
	if _, has := via[0]["value"]; has {
		t.Errorf("via carries a value for a name nothing binds: %v", via[0])
	}
	wantLedger(t, g, CodeCallUnboundBase, OutcomeKept, "src/slots.ts")
}

// 1b: the variable's name says it holds an address: the call stays what it was
// (an arrow to the external system the name stands for), and now carries the
// record and the reference.
func TestW13b_AddressNamedEnvBaseKeepsItsArrowAndCarriesTheRecord(t *testing.T) {
	src := strings.ReplaceAll(w13Slots, "SLOTS_BASE", "SLOTS_URL")
	cfg := w13Cfg(t, map[string]string{"src/slots.ts": src})
	_, s, _ := resolveFiles(t, cfg, w13SlotsFact("src/slots.ts"))
	rows := w13Rows(t, s)
	var svc []w13Row
	for _, r := range rows {
		if r.edgeType == "CALLS_SERVICE" {
			svc = append(svc, r)
		}
	}
	if len(svc) != 1 {
		t.Fatalf("CALLS_SERVICE rows = %+v", rows)
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "host", "base_path")
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["name"] != "SLOTS_URL" || via[0]["kind"] != "env" {
		t.Errorf("via = %v", via)
	}
	key := w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "SLOTS_URL")
	if got := w13RowsTo(rows, "CALLS_ENDPOINT", key); len(got) != 1 || got[0].addr() == nil {
		t.Errorf("reference edge rows = %+v", got)
	}
}

// 2: the same call when a file of the repository binds the variable. W13b part
// 1b (Amendment 1): the record keeps the NAME, never a copy of what the name is
// bound to: the host, port and base path of the value are the binding's (Pro
// reads them there); the only copy of the value is via[0].value.
func TestW13b_BoundEnvBaseKeepsTheNameNotTheValue(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"src/slots.ts": w13Slots,
		".env":         "# slots\nSLOTS_BASE=http://sched:8080/internal\n",
	})
	cfg.Add("SLOTS_BASE", "http://sched:8080/internal", ".env")
	_, s, _ := resolveFiles(t, cfg, w13SlotsFact("src/slots.ts"))
	rows := w13Rows(t, s)
	key := w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
	got := w13RowsTo(rows, "CALLS_ENDPOINT", key)
	if len(got) != 1 {
		t.Fatalf("reference edge rows = %+v (all %+v)", got, rows)
	}
	a := got[0].addr()
	w13WantKeys(t, a, "host", "port", "base_path", "host_pattern")
	for k, want := range map[string]string{"code_path": "/api/v1/slots/{}", "method": "GET"} {
		if v, ok := w13Str(a, k); !ok || v != want {
			t.Errorf("%s = %v, want %q", k, a[k], want)
		}
	}
	via := w13Via(t, a)
	if len(via) != 1 {
		t.Fatalf("via = %v", via)
	}
	v := via[0]
	if v["name"] != "SLOTS_BASE" || v["kind"] != "env" || v["part"] != "base" || v["callee"] != "slots" {
		t.Errorf("via[0] = %v", v)
	}
	for _, k := range []string{"value", "file", "line"} {
		if _, has := v[k]; has {
			t.Errorf("via[0] has %q: a call holds no value (W13b part 2)", k)
		}
	}
	// the arrow to the host carries the same record (and keeps pointing where part 1 pointed it)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:sched")
	if len(svc) != 1 || svc[0].addr() == nil {
		t.Fatalf("CALLS_SERVICE rows = %+v", svc)
	}
	w13WantKeys(t, svc[0].addr(), "host", "port", "base_path")
	if mustJSON(svc[0].addr()) != mustJSON(a) {
		t.Errorf("the arrow's record %s differs from the reference's %s", mustJSON(svc[0].addr()), mustJSON(a))
	}
}

// 3: a host and a port, each a variable nothing binds: one via item per piece.
func TestW13b_HostAndPortVariablesAreTwoViaItems(t *testing.T) {
	src := "const HOST = process.env.FLEET_NAME;\nconst PORT = process.env.FLEET_PORT;\nexport async function f() {\n  return fetch(`http://${HOST}:${PORT}/x/y`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://${HOST}:${PORT}/x/y", Method: "GET", Line: 4}}})
	key := w13RefNode(t, s, "GET", "/x/y", "FLEET_NAME")
	w13NoExternals(t, s)
	got := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", key)
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	a := got[0].addr()
	w13WantKeys(t, a, "host", "port", "base_path")
	via := w13Via(t, a)
	if len(via) != 2 {
		t.Fatalf("via = %v", via)
	}
	if via[0]["part"] != "host" || via[0]["name"] != "FLEET_NAME" || via[0]["kind"] != "env" || via[0]["symbol"] != "HOST" ||
		via[1]["part"] != "port" || via[1]["name"] != "FLEET_PORT" || via[1]["kind"] != "env" {
		t.Errorf("via = %v", via)
	}
}

// 3a: the same with variables whose names say they hold an address: the call
// keeps its arrow to the system the name stands for, the record has both pieces.
func TestW13b_AddressNamedHostAndPortKeepTheArrowWithTwoViaItems(t *testing.T) {
	src := "const HOST = process.env.FLEET_HOST;\nconst PORT = process.env.FLEET_PORT;\nexport async function f() {\n  return fetch(`http://${HOST}:${PORT}/x/y`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://${HOST}:${PORT}/x/y", Method: "GET", Line: 4}}})
	svc := w13RowsTo(w13Rows(t, s), "CALLS_SERVICE", "service:external_system:demo:fleet")
	if len(svc) != 1 {
		t.Fatalf("rows = %+v", w13Rows(t, s))
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "host", "port", "base_path")
	via := w13Via(t, a)
	if len(via) != 2 || via[0]["part"] != "host" || via[0]["name"] != "FLEET_HOST" || via[1]["part"] != "port" || via[1]["name"] != "FLEET_PORT" {
		t.Errorf("via = %v", via)
	}
}

// 3b: a name the trace does not end at an environment variable is a symbol.
func TestW13b_UntracedBaseIsASymbolVia(t *testing.T) {
	src := "export async function f(cfg: any, id: string) {\n  return fetch(`${cfg.slotsServiceUrl}/api/v1/slots/${id}`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${cfg.slotsServiceUrl}/api/v1/slots/{id}", Method: "GET", Line: 2}}})
	key := w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "cfg.slotsServiceUrl")
	got := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", key)
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	via := w13Via(t, got[0].addr())
	if len(via) != 1 || via[0]["kind"] != "symbol" || via[0]["name"] != "cfg.slotsServiceUrl" || via[0]["part"] != "base" {
		t.Errorf("via = %v", via)
	}
}

// 4: a call written as one literal URL: host, port, an empty base path, no via.
func TestW13b_LiteralUrlRecord(t *testing.T) {
	src := "export async function f() {\n  return fetch('http://billing:8080/api/v1/invoices');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2}}})
	rows := w13Rows(t, s)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:billing")
	if len(svc) != 1 {
		t.Fatalf("CALLS_SERVICE rows = %+v", rows)
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "via", "host_pattern")
	if v, ok := w13Str(a, "base_path"); !ok || v != "" {
		t.Errorf("base_path = %v (present %v), want the empty string", a["base_path"], ok)
	}
	for k, want := range map[string]string{"host": "billing", "port": "8080", "code_path": "/api/v1/invoices", "method": "GET"} {
		if v, ok := w13Str(a, k); !ok || v != want {
			t.Errorf("%s = %v, want %q", k, a[k], want)
		}
	}
	key := w13RefNode(t, s, "GET", "/api/v1/invoices", "billing")
	ref := w13RowsTo(rows, "CALLS_ENDPOINT", key)
	if len(ref) != 1 || ref[0].addr() == nil || ref[0].line != 2 {
		t.Fatalf("reference rows = %+v", ref)
	}
	if b, _ := json.Marshal(ref[0].addr()); string(b) != mustJSON(a) {
		t.Errorf("the reference row's record %s differs from the arrow's %s", b, mustJSON(a))
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 5: two calls to two hosts with different paths in one file: each row keeps
// its own pair.
func TestW13b_TwoCallsOfOneFileKeepTheirOwnHostAndPath(t *testing.T) {
	src := "export async function f() {\n  await fetch('http://sched:8080/api/v1/slots');\n  return fetch('http://crew:9090/api/v1/shifts');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://sched:8080/api/v1/slots", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://crew:9090/api/v1/shifts", Method: "GET", Line: 3},
	}})
	rows := w13Rows(t, s)
	for _, c := range []struct {
		path, host, port string
		line             int
	}{{"/api/v1/slots", "sched", "8080", 2}, {"/api/v1/shifts", "crew", "9090", 3}} {
		key := w13RefNode(t, s, "GET", c.path, c.host)
		got := w13RowsTo(rows, "CALLS_ENDPOINT", key)
		if len(got) != 1 {
			t.Fatalf("%s: rows = %+v", c.path, got)
		}
		a := got[0].addr()
		if a["host"] != c.host || a["port"] != c.port || a["code_path"] != c.path || got[0].line != c.line {
			t.Errorf("%s: host %v port %v code_path %v line %d", c.path, a["host"], a["port"], a["code_path"], got[0].line)
		}
	}
}

// 6: a call a pass of the engine injects ends with the record and the
// reference of the model's own claim of it.
func TestW13b_InjectedCallEndsWithTheSameRecordAndReference(t *testing.T) {
	src := "export async function f() {\n  return fetch('http://billing:8080/api/v1/invoices');\n}\n"
	record := func(origin string) (string, string) {
		cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2, Origin: origin}}})
		rows := w13Rows(t, s)
		key := w13RefNode(t, s, "GET", "/api/v1/invoices", "billing")
		svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:billing")
		ref := w13RowsTo(rows, "CALLS_ENDPOINT", key)
		if len(svc) != 1 || len(ref) != 1 {
			t.Fatalf("origin %q: rows = %+v", origin, rows)
		}
		return mustJSON(svc[0].addr()), mustJSON(ref[0].addr())
	}
	wantSvc, wantRef := record("")
	for _, origin := range []string{callSiteOrigin, configUseOrigin} {
		gotSvc, gotRef := record(origin)
		if gotSvc != wantSvc || gotRef != wantRef || gotSvc == "null" {
			t.Errorf("origin %q: records %s / %s, want %s / %s", origin, gotSvc, gotRef, wantSvc, wantRef)
		}
	}
}

// 6b: the deterministic pass writes the record on the arrow; it mints no
// reference of a client's guess (TestResolveDeterministic_NoPhantomExternalEndpoint).
func TestW13b_DeterministicPassWritesTheRecordButNoReference(t *testing.T) {
	src := "export async function f() {\n  return fetch('http://billing:8080/api/v1/invoices');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	b, _ := json.Marshal([]Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2}})
	if _, err := g.SaveFileExtraction(revID, "demo", "src/c.ts", "extracted", "", string(b), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractionsWithOptions("demo", revID, ResolveOptions{Deterministic: true, ExtractorVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	rows := w13Rows(t, s)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:billing")
	if len(svc) != 1 || svc[0].addr() == nil || svc[0].addr()["host"] != "billing" {
		t.Fatalf("rows = %+v", rows)
	}
	if got := activeEdgesOf(t, s, "CALLS_ENDPOINT"); len(got) != 0 {
		t.Errorf("the deterministic pass minted a reference: %v", got)
	}
}

// 7: a genuinely external host: the arrow carries the record, no reference.
func TestW13b_ExternalHostHasARecordAndNoReference(t *testing.T) {
	src := "export async function f() {\n  return fetch('https://api.vendor.example/v1/payments');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "https://api.vendor.example/v1/payments", Method: "POST", Line: 2}}})
	rows := w13Rows(t, s)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:external_system:demo:api-vendor-example")
	if len(svc) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	a := svc[0].addr()
	w13WantKeys(t, a, "port", "via")
	if a["host"] != "api.vendor.example" || a["code_path"] != "/v1/payments" || a["method"] != "POST" || a["base_path"] != "" {
		t.Errorf("addr = %v", a)
	}
	if got := activeEdgesOf(t, s, "CALLS_ENDPOINT"); len(got) != 0 {
		t.Errorf("a reference for a third party's endpoint: %v", got)
	}
}

// 8: a version is not an instance value; an id and a UUID still are.
func TestW13b_VersionSegmentIsLiteralInstanceValuesStayUnmatched(t *testing.T) {
	src := "export async function f() {\n  await fetch('http://billing:8080/api/v1/orders');\n  await fetch('http://billing:8080/users/42');\n  return fetch('http://billing:8080/files/550e8400-e29b-41d4-a716-446655440000');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/orders", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/users/42", Method: "GET", Line: 3},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/files/550e8400-e29b-41d4-a716-446655440000", Method: "GET", Line: 4},
	}})
	w13RefNode(t, s, "GET", "/api/v1/orders", "billing")
	if got := activeEdgesOf(t, s, "CALLS_ENDPOINT"); len(got) != 1 {
		t.Errorf("CALLS_ENDPOINT = %v, want only the version path", got)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	var seen []string
	for _, e := range edges {
		var m struct {
			Calls []unmatchedCall `json:"unmatched_calls"`
		}
		_ = json.Unmarshal([]byte(e.Metadata), &m)
		for _, c := range m.Calls {
			seen = append(seen, c.Path)
		}
	}
	sort.Strings(seen)
	if strings.Join(seen, "|") != "/files/550e8400-e29b-41d4-a716-446655440000|/users/42" {
		t.Errorf("unmatched_calls = %v", seen)
	}
}

func TestW13b_InstanceValueRule(t *testing.T) {
	literal := []string{"/api/v1/orders", "/api/v2beta1/x", "/oauth2/token", "/ipv4/addresses", "/orders/{id}", "/orders/:id", "/a/getAllInvoicesForTheCustomer/b", "/", ""}
	instance := []string{"/users/42", "/x/550e8400-e29b-41d4-a716-446655440000", "/blobs/0123456789abcdef0123", "/t/3q2-7wEAAdb_x9K4mZpQ1rS8tUvW0yZa", "/users/abc-123"}
	for _, p := range literal {
		if pathLooksDynamic(p) {
			t.Errorf("pathLooksDynamic(%q) = true", p)
		}
		if pathHasInstanceValue(p) {
			t.Errorf("pathHasInstanceValue(%q) = true", p)
		}
	}
	for _, p := range instance {
		if !pathLooksDynamic(p) {
			t.Errorf("pathLooksDynamic(%q) = false", p)
		}
		if !pathHasInstanceValue(p) {
			t.Errorf("pathHasInstanceValue(%q) = false", p)
		}
	}
}

// 9: what no address names stays dropped, with today's codes.
func TestW13b_BareIdentifiersAndNonPeersAreStillDropped(t *testing.T) {
	src := "export async function f(cfg: any) {\n  await fetch('mail/send');\n  await fetch('http://get_orders()/x/y');\n  return fetch(`${cfg.slotsServiceUrl}`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	g, s, res := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "mail/send", Method: "POST", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://get_orders()/x/y", Method: "GET", Line: 3},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "${cfg.slotsServiceUrl}", Method: "GET", Line: 4},
	}})
	if len(res.Unresolved) != 3 {
		t.Errorf("unresolved = %+v", res.Unresolved)
	}
	if got := ledgerRowsOf(g, CodeCallNotPeer); len(got) != 2 {
		t.Errorf("%s rows = %d, want 2", CodeCallNotPeer, len(got))
	}
	if got := ledgerRowsOf(g, CodeCallConfigUnresolved); len(got) != 1 {
		t.Errorf("%s rows = %d, want 1 (a call with no path)", CodeCallConfigUnresolved, len(got))
	}
	if got := ledgerRowsOf(g, CodeCallUnboundBase); len(got) != 0 {
		t.Errorf("%s rows = %d, want 0", CodeCallUnboundBase, len(got))
	}
	for _, typ := range []string{"CALLS_SERVICE", "CALLS_ENDPOINT"} {
		if got := activeEdgesOf(t, s, typ); len(got) != 0 {
			t.Errorf("%s = %v", typ, got)
		}
	}
	w13NoExternals(t, s)
}

// 10: the file is read again without the call: the reference and its arrow go
// with their evidence row.
func TestW13b_ReferenceIsRetiredWhenTheCallGoesAway(t *testing.T) {
	e := newBlobEnv(t)
	idx := &CodeIndex{}
	types := NewIndexTypes()
	idx.AddFile(lexis.Scan("src/slots.ts", []byte(w13Slots), nil), types)
	idx.Finish(types)
	e.g.SetConfigHosts("testapp", &ConfigHosts{Code: idx})
	b1 := e.checkout(t, "src/slots.ts", w13Slots)
	r1 := e.rev(t)
	e.read(t, r1, "src/slots.ts", b1, `[{"kind":"http_call","from":"Client","from_type":"provider","method":"GET","target":"${BASE}/api/v1/slots/{id}","line":3}]`)
	e.resolve(t, r1)
	key, _ := referenceKey("testapp", "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
	if got := activeEdgesOf(t, e.s, "CALLS_ENDPOINT"); len(got) != 1 || !strings.HasSuffix(got[0], key) {
		t.Fatalf("CALLS_ENDPOINT = %v", got)
	}
	gone := e.checkout(t, "src/slots.ts", "export {}\n")
	r2 := e.rev(t)
	files := []string{"src/slots.ts"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.read(t, r2, "src/slots.ts", gone, `[]`)
	e.resolve(t, r2)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, r2); err != nil {
		t.Fatal(err)
	}
	if got := activeEdgesOf(t, e.s, "CALLS_ENDPOINT"); len(got) != 0 {
		t.Errorf("the reference edge survived: %v", got)
	}
	if n, err := e.s.GetNodeByKey(key); err == nil && n.Status == "external" {
		t.Errorf("the reference node survived: %+v", n)
	}
}

// A reference is the caller's statement about somebody else's endpoint: when the
// repository serves the same method and path itself, the call is not linked to
// it. W13b part 1b: its key carries the addressee, so it is never the key of
// the endpoint the repository exposes and the call is kept (no W13-CALL-REF-OWN-KEY).
func TestW13b_UnboundBaseNeverLinksToAnEndpointTheRepositoryServes(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/slots.ts": w13Slots})
	g, s, _ := resolveFiles(t, cfg,
		w13SlotsFact("src/slots.ts"),
		srcFacts{"src/slots.controller.ts", []Fact{{Kind: "endpoint", Method: "GET", Target: "/api/v1/slots/:id", FromType: "controller"}}})
	own, _ := normalizeEndpointKey("demo", "GET", "/api/v1/slots/{id}")
	if n, err := s.GetNodeByKey(own); err != nil || n.Status != "active" {
		t.Errorf("the endpoint of the repository = %+v (%v), want it untouched and active", n, err)
	}
	ref := w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
	if ref == own {
		t.Fatalf("the reference has the key of the repository's own endpoint: %s", ref)
	}
	got := activeEdgesOf(t, s, "CALLS_ENDPOINT")
	if len(got) != 1 || !strings.HasSuffix(got[0], " -> "+ref) {
		t.Errorf("CALLS_ENDPOINT = %v, want one edge to the reference %s", got, ref)
	}
	if rows := ledgerRowsOf(g, CodeCallRefOwnKey); len(rows) != 0 {
		t.Errorf("%s rows = %d, want 0", CodeCallRefOwnKey, len(rows))
	}
	wantLedger(t, g, CodeCallUnboundBase, OutcomeKept, "src/slots.ts")
}

// The deterministic pass keeps an unbound-base call as a reference too (a
// path-only call does the same today) and no longer lists it as refused.
func TestW13b_DeterministicPassKeepsAnUnboundBaseCall(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/slots.ts": w13Slots})
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	b, _ := json.Marshal([]Fact{w13SlotsFact("src/slots.ts").facts[0]})
	if _, err := g.SaveFileExtraction(revID, "demo", "src/slots.ts", "extracted", "", string(b), ""); err != nil {
		t.Fatal(err)
	}
	res, err := g.ResolveExtractionsWithOptions("demo", revID, ResolveOptions{Deterministic: true, ExtractorVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.UnresolvedCount != 0 || len(res.Unresolved) != 0 {
		t.Errorf("unresolved = %d %+v", res.UnresolvedCount, res.Unresolved)
	}
	w13RefNode(t, s, "GET", "/api/v1/slots/{id}", "SLOTS_BASE")
}

// 18: an address the wrapper builds from its own parameters leaves the base
// unknown (the call summary spells it `{_}`): the kept call has no host and no
// via item, never a symbol named "_".
func TestW13b_UnknownBaseOfAWrapperCallIsAnAbsentVia(t *testing.T) {
	client := "export async function callUpstream(service: string, method: string, path: string) {\n  const base = MAP[service];\n  return fetch(`${base}${path}`, { method });\n}\nconst MAP: Record<string, string> = { fares: process.env.FARES_SERVICE_URL ?? 'http://tw-fares:8083' };\n"
	use := "import { callUpstream } from './client';\nexport async function checkout() {\n  return callUpstream(\n    'fares',\n    'POST',\n    '/fares-svc/api/v1/tariffs/quote',\n  );\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/client.ts": client, "src/use.ts": use})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/use.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "fares/fares-svc/api/v1/tariffs/quote", Method: "POST", Line: 3}}})
	for _, r := range w13Rows(t, s) {
		a := r.addr()
		if a == nil {
			continue
		}
		if raw, ok := a["via"].([]any); ok {
			for _, v := range raw {
				if n, _ := v.(map[string]any)["name"].(string); n == "_" || n == "" {
					t.Errorf("via item with name %q in %s", n, r.raw)
				}
			}
		}
	}
}
