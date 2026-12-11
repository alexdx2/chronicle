package graph

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 4, who a document's rows belong to (graph side). A value of a document is a binding of the
// service whose code reads it: the owner of the file when it reads the variable, the reading services below
// it otherwise; a repository that declares no service hangs the rows of its documents on the document's own
// node. Environment files beside the code stand in ConfigHosts.EnvDocs: they become bindings and never
// answer a lookup of the resolver.

// w13mEnvDoc adds an entry of an environment file beside the code the way the scan does (scan/config.go):
// to EnvDocs, never to the tables the resolver looks names up in.
func w13mEnvDoc(c *ConfigHosts, key, value, file string) {
	ne, nh := len(c.Entries), len(c.HostValues)
	c.Add(key, value, file)
	for _, e := range c.Entries[ne:] {
		if e.URL != "" {
			c.EnvDocs = append(c.EnvDocs, e)
		}
	}
	c.EnvDocs = append(c.EnvDocs, c.HostValues[nh:]...)
	c.Entries, c.HostValues = c.Entries[:ne], c.HostValues[:nh]
}

// w13mOwners maps "file var" of every binding row to the sorted source nodes that hold it.
func w13mOwners(t *testing.T, s *store.Store) map[string]string {
	t.Helper()
	by := map[string][]string{}
	for _, e := range w13mEdges(t, s) {
		for _, r := range e.rows {
			k := r.File + " " + r.Var
			by[k] = append(by[k], e.from)
		}
	}
	out := map[string]string{}
	for k, v := range by {
		sort.Strings(v)
		out[k] = strings.Join(v, ",")
	}
	return out
}

func w13mServices(names ...string) []srcFacts {
	var fs []srcFacts
	for _, n := range names {
		fs = append(fs, srcFacts{"apps/" + n + "/package.json", []Fact{{Kind: "declares_service", To: n, FromType: "file"}}})
	}
	return fs
}

// A name the code spells whole in a literal reads the variable like a read the lexicon tells.
func TestW13m_ASpelledNameIsAReaderOfTheEnvFile(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{
		"config/prod.env": "PATIENTS_BASE_URL=http://patients:8080\n",
		"src/settings.ml": "let patients = Env.get \"PATIENTS_BASE_URL\"\n",
	})
	w13mEnvDoc(cfg, "PATIENTS_BASE_URL", "http://patients:8080", "config/prod.env")
	cfg.EnvReads = []EnvRead{{Name: "PATIENTS_BASE_URL", File: "src/settings.ml", Line: 1, Spelled: true}}
	g, s, _ := resolveFiles(t, cfg, fs...)
	es := w13mEdges(t, s)
	rows := w13mAllRows(es)
	if len(es) != 1 || es[0].from != "service:service:demo:shop" || len(rows) != 1 || rows[0].Origin != "config" ||
		rows[0].Environment != "prod" || rows[0].Value != "http://patients:8080" || rows[0].Line != 1 {
		t.Fatalf("edges = %+v", es)
	}
	if d := wantLedger(t, g, CodeBindOwnAdd, OutcomeAdded, "config/prod.env"); d.Detail != "read: env at src/settings.ml:1" {
		t.Errorf("own-add detail = %q", d.Detail)
	}
}

// An environment file above the services (the root of a workspace) is the file of every service that reads
// the variable; a service that does not read it gets nothing.
func TestW13m_EnvFileAboveTheServicesBelongsToEachReadingService(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"config/prod.env":       "PATIENTS_BASE_URL=http://patients:8080\nONLY_B_URL=http://billing:8080\n",
		"apps/a/package.json":   "{}\n",
		"apps/a/src/env.ts":     "export const p = process.env.PATIENTS_BASE_URL;\n",
		"apps/b/package.json":   "{}\n",
		"apps/b/src/env.ts":     "export const p = process.env.PATIENTS_BASE_URL;\nexport const q = process.env.ONLY_B_URL;\n",
		"apps/c/package.json":   "{}\n",
		"apps/c/src/nothing.ts": "export const n = 1;\n",
	})
	w13mEnvDoc(cfg, "PATIENTS_BASE_URL", "http://patients:8080", "config/prod.env")
	w13mEnvDoc(cfg, "ONLY_B_URL", "http://billing:8080", "config/prod.env")
	cfg.EnvReads = []EnvRead{
		{Name: "PATIENTS_BASE_URL", File: "apps/a/src/env.ts", Line: 1},
		{Name: "PATIENTS_BASE_URL", File: "apps/b/src/env.ts", Line: 1},
		{Name: "ONLY_B_URL", File: "apps/b/src/env.ts", Line: 2},
	}
	_, s, _ := resolveFiles(t, cfg, w13mServices("a", "b", "c")...)
	got := w13mOwners(t, s)
	want := map[string]string{
		"config/prod.env PATIENTS_BASE_URL": "service:service:demo:a,service:service:demo:b",
		"config/prod.env ONLY_B_URL":        "service:service:demo:b",
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("row %q from %q, want %q", k, got[k], v)
		}
	}
}

// Where several services read the variable of a file nobody owns, the file is theirs whose root shares the
// longest directory path with it.
func TestW13m_EnvFileNobodyOwnsGoesToTheReadersNearestByDirectory(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"apps/a/config/prod.env":  "PATIENTS_BASE_URL=http://patients:8080\n",
		"apps/a/web/package.json": "{}\n",
		"apps/a/web/src/env.ts":   "export const p = process.env.PATIENTS_BASE_URL;\n",
		"apps/b/package.json":     "{}\n",
		"apps/b/src/env.ts":       "export const p = process.env.PATIENTS_BASE_URL;\n",
	})
	w13mEnvDoc(cfg, "PATIENTS_BASE_URL", "http://patients:8080", "apps/a/config/prod.env")
	cfg.EnvReads = []EnvRead{
		{Name: "PATIENTS_BASE_URL", File: "apps/b/src/env.ts", Line: 1},
		{Name: "PATIENTS_BASE_URL", File: "apps/a/web/src/env.ts", Line: 1},
	}
	fs := []srcFacts{
		{"apps/a/web/package.json", []Fact{{Kind: "declares_service", To: "web", FromType: "file"}}},
		{"apps/b/package.json", []Fact{{Kind: "declares_service", To: "b", FromType: "file"}}},
	}
	_, s, _ := resolveFiles(t, cfg, fs...)
	got := w13mOwners(t, s)
	if len(got) != 1 || got["apps/a/config/prod.env PATIENTS_BASE_URL"] != "service:service:demo:web" {
		t.Errorf("rows = %v, want the one row of web", got)
	}
}

// The owner of the file does not read the variable and a service below its root does: the row is the
// reading service's. The owner's own read, where there is one, wins over the service below.
func TestW13m_EnvFileOfAnOwnerThatDoesNotReadItGoesToTheReadingServiceBelow(t *testing.T) {
	files := map[string]string{
		"config/prod.env":     "PATIENTS_BASE_URL=http://patients:8080\nSHOP_OWN_URL=http://stock:8080\n",
		"src/own.ts":          "export const s = process.env.SHOP_OWN_URL;\n",
		"apps/a/package.json": "{}\n",
		"apps/a/src/env.ts":   "export const p = process.env.PATIENTS_BASE_URL;\nexport const s = process.env.SHOP_OWN_URL;\n",
	}
	cfg, fs := w13uOrders(t, files)
	fs = append(fs, w13mServices("a")...)
	w13mEnvDoc(cfg, "PATIENTS_BASE_URL", "http://patients:8080", "config/prod.env")
	w13mEnvDoc(cfg, "SHOP_OWN_URL", "http://stock:8080", "config/prod.env")
	cfg.EnvReads = []EnvRead{
		{Name: "PATIENTS_BASE_URL", File: "apps/a/src/env.ts", Line: 1},
		{Name: "SHOP_OWN_URL", File: "apps/a/src/env.ts", Line: 2},
		{Name: "SHOP_OWN_URL", File: "src/own.ts", Line: 1},
	}
	_, s, _ := resolveFiles(t, cfg, fs...)
	got := w13mOwners(t, s)
	want := map[string]string{
		"config/prod.env PATIENTS_BASE_URL": "service:service:demo:a",
		"config/prod.env SHOP_OWN_URL":      "service:service:demo:shop",
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("row %q from %q, want %q", k, got[k], v)
		}
	}
}

// A bare host, with or without a port, under an address name of an environment file is a row with the
// value as the file writes it; a loopback host is not.
func TestW13m_BareHostOfAnEnvFileIsARowWithTheValueAsWritten(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{
		"config/prod.env": "# hosts\nGRID_HOST=bw-grid.prod.svc.cluster.local\nSAMPLES_GRPC_ADDR=samples:9090\nLOCAL_HOST=localhost\n",
		"src/env.ts":      "const a = process.env.GRID_HOST;\nconst b = process.env.SAMPLES_GRPC_ADDR;\nconst c = process.env.LOCAL_HOST;\n",
	})
	w13mEnvDoc(cfg, "GRID_HOST", "bw-grid.prod.svc.cluster.local", "config/prod.env")
	w13mEnvDoc(cfg, "SAMPLES_GRPC_ADDR", "samples:9090", "config/prod.env")
	w13mEnvDoc(cfg, "LOCAL_HOST", "localhost", "config/prod.env")
	if len(cfg.EnvDocs) < 2 || len(cfg.HostValues) != 0 || len(cfg.Entries) != 0 {
		t.Fatalf("table: env docs %+v, host values %+v, entries %+v", cfg.EnvDocs, cfg.HostValues, cfg.Entries)
	}
	cfg.EnvReads = []EnvRead{{Name: "GRID_HOST", File: "src/env.ts", Line: 1}, {Name: "SAMPLES_GRPC_ADDR", File: "src/env.ts", Line: 2}, {Name: "LOCAL_HOST", File: "src/env.ts", Line: 3}}
	_, s, _ := resolveFiles(t, cfg, fs...)
	got := map[string]w13mRow{}
	for _, r := range w13mAllRows(w13mEdges(t, s)) {
		got[r.Var] = r
	}
	if len(got) != 2 {
		t.Fatalf("rows = %+v, want GRID_HOST and SAMPLES_GRPC_ADDR", got)
	}
	if r := got["GRID_HOST"]; r.Value != "bw-grid.prod.svc.cluster.local" || r.Line != 2 || r.Origin != "config" || r.Environment != "prod" {
		t.Errorf("GRID_HOST row = %+v", r)
	}
	if r := got["SAMPLES_GRPC_ADDR"]; r.Value != "samples:9090" || r.Line != 3 || r.Origin != "config" {
		t.Errorf("SAMPLES_GRPC_ADDR row = %+v", r)
	}
}

// A repository that declares services, with a document none of them owns and that is read from code none of
// them owns: no binding, a ledger row of its own code.
func TestW13m_DocumentOutsideEveryServiceOfARepositoryThatHasServicesIsNoBinding(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"x/config/app.yml":    "ordersUrl: http://orders:8080\n",
		"x/src/load.ts":       "const f = \"x/config/app.yml\";\n",
		"apps/a/package.json": "{}\n",
	})
	cfg.Add("ordersUrl", "http://orders:8080", "x/config/app.yml")
	w13mReader(cfg, "x/config/app.yml", ReaderNamed, "x/src/load.ts", 1)
	g, s, _ := resolveFiles(t, cfg, w13mServices("a")...)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Errorf("edges = %+v", es)
	}
	wantLedger(t, g, CodeBindNoOwner, OutcomeDropped, "x/config/app.yml")
}

// A document no service owns is the document of the service whose code names it.
func TestW13m_DocumentNoServiceOwnsGoesToTheServiceThatNamesIt(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"config/app.yml":      "ordersUrl: http://orders:8080\n",
		"apps/a/package.json": "{}\n",
		"apps/a/src/load.ts":  "const f = \"config/app.yml\";\n",
	})
	cfg.Add("ordersUrl", "http://orders:8080", "config/app.yml")
	w13mReader(cfg, "config/app.yml", ReaderNamed, "apps/a/src/load.ts", 1)
	_, s, _ := resolveFiles(t, cfg, w13mServices("a")...)
	got := w13mOwners(t, s)
	if len(got) != 1 || got["config/app.yml ordersUrl"] != "service:service:demo:a" {
		t.Errorf("rows = %v, want the one row of a", got)
	}
}

// A repository that declares no service: a default the code writes has no owner (the rows of documents
// alone hang on the document's node, TestW13u_ConfigFileOfARepositoryWithNoServiceHangsOnTheFile).
func TestW13m_DefaultOfARepositoryWithNoServiceHasNoOwner(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/consts.ts": "export const PORTAL_URL = \"http://portal-bff:3000\";\n"})
	cfg.Add("PORTAL_URL", "http://portal-bff:3000", "src/consts.ts")
	g, s, _ := resolveFiles(t, cfg)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Errorf("edges = %+v", es)
	}
	wantLedger(t, g, CodeBindNoOwner, OutcomeDropped, "src/consts.ts")
}

// An environment file of a repository with no service: any read of the variable reads it, the row hangs on
// the file's node; a variable nobody reads is no row.
func TestW13m_EnvFileOfARepositoryWithNoServiceHangsOnTheFile(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"config/prod.env": "PATIENTS_BASE_URL=http://patients:8080\nNEVER_READ_URL=http://neverland:81\n",
		"lib/env.pl":      "my $p = $ENV{PATIENTS_BASE_URL};\n",
	})
	w13mEnvDoc(cfg, "PATIENTS_BASE_URL", "http://patients:8080", "config/prod.env")
	w13mEnvDoc(cfg, "NEVER_READ_URL", "http://neverland:81", "config/prod.env")
	cfg.EnvReads = []EnvRead{{Name: "PATIENTS_BASE_URL", File: "lib/env.pl", Line: 1}}
	g, s, _ := resolveFiles(t, cfg)
	es := w13mEdges(t, s)
	if len(es) != 1 || len(es[0].rows) != 1 || es[0].rows[0].Var != "PATIENTS_BASE_URL" || es[0].from != "code:file:demo:config/prod-env" {
		t.Fatalf("edges = %+v", es)
	}
	if n := len(ledgerRowsOf(g, CodeBindNotRead)); n != 1 {
		t.Errorf("not-read rows = %d, want the NEVER_READ_URL entry", n)
	}
}

// The entries of an environment file beside the code answer no lookup of the resolver, give the model no
// prompt section and leave the table empty: they are bindings and nothing else.
func TestW13m_EnvDocsAnswerNoLookup(t *testing.T) {
	c := &ConfigHosts{}
	w13mEnvDoc(c, "ORDERS_URL", "http://orders-prod:8080", "config/prod.env")
	w13mEnvDoc(c, "GRID_HOST", "grid.internal", "config/prod.env")
	if len(c.EnvDocs) != 2 {
		t.Fatalf("env docs = %+v", c.EnvDocs)
	}
	if e, ok := c.Lookup("src/x.ts", "ORDERS_URL"); ok {
		t.Errorf("Lookup answers with %+v", e)
	}
	if e, ok := c.hostValue("src/x.ts", "GRID_HOST"); ok {
		t.Errorf("hostValue answers with %+v", e)
	}
	if !c.Empty() {
		t.Error("a table of environment documents alone is not Empty")
	}
	if p := c.PromptSection("src/x.ts"); p != "" {
		t.Errorf("prompt section = %q", p)
	}
}

// A call that reads its address from a variable keeps the name; the value an environment file gives the
// variable is the binding's, never the call's target.
func TestW13m_EnvDocValueIsNeverTheTargetOfACall(t *testing.T) {
	src := "export async function orders() {\n  return fetch(`${process.env.ORDERS_URL}/api/v1/orders`);\n}\n"
	cfg, fs := w13uOrders(t, map[string]string{"src/orders.ts": src, "config/prod.env": "ORDERS_URL=http://orders-prod:8080\n", "config/staging.env": "ORDERS_URL=http://orders-stg:8080\n"},
		srcFacts{"src/orders.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${process.env.ORDERS_URL}/api/v1/orders", Method: "GET", Line: 2}}})
	w13mEnvDoc(cfg, "ORDERS_URL", "http://orders-prod:8080", "config/prod.env")
	w13mEnvDoc(cfg, "ORDERS_URL", "http://orders-stg:8080", "config/staging.env")
	cfg.EnvReads = []EnvRead{{Name: "ORDERS_URL", File: "src/orders.ts", Line: 2}}
	_, s, _ := resolveFiles(t, cfg, fs...)
	a := w13cAt(t, s, "src/orders.ts", 2)
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["name"] != "ORDERS_URL" {
		t.Fatalf("via = %v (record %v)", via, a)
	}
	for _, k := range []string{"value", "host"} {
		if v, has := via[0][k]; has {
			t.Errorf("via[0] has %q = %v", k, v)
		}
	}
	if h, has := a["host"]; has && h != "" {
		t.Errorf("the call record has a host %v", h)
	}
	edges, err := s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range edges {
		if e.Active && e.EdgeType != "BINDS_ADDRESS" && (strings.Contains(e.ToNodeKey, "orders-prod") || strings.Contains(e.ToNodeKey, "orders-stg")) {
			t.Errorf("%s edge %s -> %s takes its target from an environment file", e.EdgeType, e.FromNodeKey, e.ToNodeKey)
		}
	}
	if rows := w13mAllRows(w13mEdges(t, s)); len(rows) != 2 {
		t.Errorf("binding rows = %+v, want one per environment", rows)
	}
}
