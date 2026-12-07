package graph

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W7 S0: every drop, rewrite and addition of a fact leaves a row with a reason
// code, and writing the rows changes nothing in the graph.

func ledgerRowsOf(g *Graph, code string) []Disposition {
	var out []Disposition
	for _, r := range g.Ledger().Rows() {
		if r.Code == code {
			out = append(out, r)
		}
	}
	return out
}

func wantLedger(t *testing.T, g *Graph, code, outcome, file string) Disposition {
	t.Helper()
	for _, r := range ledgerRowsOf(g, code) {
		if r.Outcome == outcome && (file == "" || r.File == file) {
			return r
		}
	}
	var seen []string
	for _, r := range g.Ledger().Rows() {
		seen = append(seen, r.Stage+" "+r.Outcome+" "+r.Code+" "+r.File+":"+r.Kind)
	}
	t.Fatalf("no ledger row %s/%s for %q; rows:\n  %s", outcome, code, file, strings.Join(seen, "\n  "))
	return Disposition{}
}

func TestLedger_ResolveDispositions(t *testing.T) {
	const client = "est/src/main/java/Client.java"
	cases := []struct {
		name, code, outcome, file string
		cfg                       *ConfigHosts
		files                     []srcFacts
	}{
		{name: "a kept fact", code: CodeKept, outcome: OutcomeKept, file: "est/src/main/java/Ctl.java",
			files: []srcFacts{{"est/src/main/java/Ctl.java", []Fact{{Kind: "endpoint", From: "Ctl", FromType: "controller", Method: "GET", Target: "/orders", Line: 3}}}}},
		{name: "a call in a test file", code: CodeCallNotCallSite, outcome: OutcomeDropped, file: "est/src/test/java/ClientTest.java",
			files: []srcFacts{{"est/src/test/java/ClientTest.java", []Fact{{Kind: "http_call", Method: "GET", Target: "http://billing/api/x", Line: 4}}}}},
		{name: "a path with an instance value", code: CodeCallNotQueueable, outcome: OutcomeDropped, file: client,
			files: []srcFacts{{client, []Fact{{Kind: "http_call", Method: "GET", Target: "/owners/4711/pets", Line: 8}}}}},
		{name: "a call to nobody's route", code: CodeLinkOutbound, outcome: OutcomeKept, file: client,
			files: []srcFacts{{client, []Fact{{Kind: "calls_endpoint", Method: "POST", Target: "/tariff/api/rates", Line: 15}}}}},
		{name: "a call to an endpoint of the repository", code: CodeLinkOwnEndpoint, outcome: OutcomeKept, file: client,
			files: []srcFacts{
				{client, []Fact{{Kind: "http_call", Method: "GET", Target: "/estimates/{id}", Line: 4}}},
				{"est/z/Controller.java", []Fact{{Kind: "endpoint", Method: "GET", Target: "/estimates/:zone", FromType: "controller"}}},
			}},
		{name: "a target that is no network peer", code: CodeCallNotPeer, outcome: OutcomeDropped, file: client,
			files: []srcFacts{{client, []Fact{{Kind: "http_call", Method: "GET", Target: "http://get_orders()/x", Line: 9}}}}},
		{name: "an import of a tracked-nothing dependency", code: CodeImportUntracked, outcome: OutcomeDropped, file: client,
			files: []srcFacts{{client, []Fact{{Kind: "import", To: "react", Line: 1}}}}},
		{name: "a kind the resolver has no case for", code: CodeKindUnknown, outcome: OutcomeDropped, file: client,
			files: []srcFacts{{client, []Fact{{Kind: "mystery", To: "x", Line: 1}}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, _, _ := w6Resolve(t, []string{"est"}, c.cfg, c.files...)
			r := wantLedger(t, g, c.code, c.outcome, c.file)
			if r.Stage == "" || r.Kind == "" || r.Origin != OriginModel {
				t.Errorf("row incomplete: %+v", r)
			}
			if len(r.Raw) > 0 && !json.Valid(r.Raw) {
				t.Errorf("raw is not JSON: %s", r.Raw)
			}
		})
	}
}

func TestLedger_PrecisionDispositions(t *testing.T) {
	t.Run("a test file serves no endpoint", func(t *testing.T) {
		const f = "tests/test_quotes_api.py"
		writeTree(t, map[string]string{f: "x\n", "src/Real.ts": "app.get('/real', h)\n"})
		g, _, _ := resolveFiles(t, nil, srcFacts{f, []Fact{ep("GET", "/api/v1/quotes/q_missing")}}, srcFacts{"src/Real.ts", []Fact{ep("GET", "/real")}})
		r := wantLedger(t, g, CodeEpFileNotServer, OutcomeDropped, f)
		if r.Stage != StagePrecision || r.Kind != "endpoint" || !strings.Contains(string(r.Raw), "/api/v1/quotes/q_missing") {
			t.Errorf("row: %+v", r)
		}
		wantLedger(t, g, CodeKept, OutcomeKept, "src/Real.ts")
	})
	t.Run("a claim no site backs", func(t *testing.T) {
		const f = "src/Router.ts"
		writeTree(t, map[string]string{f: "app.get('/real', h)\n"})
		cfg := &ConfigHosts{RouteModel: &RouteModel{
			Nodes: []RouteNode{{File: f, Kind: "var", Name: "app"}},
			Sites: []RouteSite{{File: f, Line: 1, Text: "app.get('/real', h)", Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/real"}}},
		}}
		g, _, _ := resolveFiles(t, cfg, srcFacts{f, []Fact{ep("GET", "/ghost"), ep("GET", "/real")}})
		wantLedger(t, g, CodeRouteNoSite, OutcomeDropped, f)
		wantLedger(t, g, CodeKept, OutcomeKept, f)
	})
	t.Run("a prefix joined to the path", func(t *testing.T) {
		const f = "src/main/java/Ctl.java"
		writeTree(t, map[string]string{f: "@RestController\npublic class Ctl {\n  @GetMapping(\"/orders\")\n  public void list() {}\n}\n"})
		cfg := &ConfigHosts{RouteModel: &RouteModel{
			Nodes: []RouteNode{{File: f, Kind: "type", Name: "Ctl"}},
			Sites: []RouteSite{{File: f, Line: 3, Text: "@GetMapping(\"/orders\")", Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/orders"}}},
		}}
		cfg.AddRoutePrefix(RoutePrefix{Layer: RouteLayerContext, Dir: "src", Prefix: "/api",
			Sites: []PrefixSite{{File: "src/main/resources/application.properties", Line: 1, Text: "server.servlet.context-path=/api"}}})
		g, _, _ := resolveFiles(t, cfg, srcFacts{f, []Fact{ep("GET", "/orders")}})
		r := wantLedger(t, g, CodeRouteComposed, OutcomeRewritten, f)
		if !strings.Contains(r.Detail, "/api") {
			t.Errorf("detail: %q", r.Detail)
		}
	})
	t.Run("a declared client in a file the model has no reading of", func(t *testing.T) {
		cfg := &ConfigHosts{DeclaredCalls: []DeclaredCall{{File: "src/Unread.java", Line: 5, Method: "GET", Path: "/x", Class: "C", Style: "feign", Text: "@GetMapping(\"/x\")"}}}
		g, _, _ := resolveFiles(t, cfg, srcFacts{"src/Other.java", []Fact{{Kind: "import", To: "x", Line: 1}}})
		wantLedger(t, g, CodeAddFileNotScanned, OutcomeDropped, "src/Unread.java")
	})
	t.Run("a declared client the scan adds", func(t *testing.T) {
		cfg := &ConfigHosts{DeclaredCalls: []DeclaredCall{{File: "src/main/java/Api.java", Line: 5, Method: "GET", Path: "/x", Class: "Api", Style: "feign", Text: "@GetMapping(\"/x\")"}}}
		g, _, _ := resolveFiles(t, cfg, srcFacts{"src/main/java/Api.java", []Fact{{Kind: "import", To: "x", Line: 1}}})
		r := wantLedger(t, g, CodeAddCall, OutcomeAdded, "src/main/java/Api.java")
		if r.Origin != OriginConfig || r.Stage != StageInject {
			t.Errorf("row: %+v", r)
		}
	})
	t.Run("a declared client in a test file", func(t *testing.T) {
		cfg := &ConfigHosts{DeclaredCalls: []DeclaredCall{{File: "src/test/java/ApiTest.java", Line: 5, Method: "GET", Path: "/x", Class: "Api", Style: "feign", Text: "t"}}}
		g, _, _ := resolveFiles(t, cfg, srcFacts{"src/test/java/ApiTest.java", []Fact{{Kind: "import", To: "x", Line: 1}}})
		wantLedger(t, g, CodeCallNotCallSite, OutcomeDropped, "src/test/java/ApiTest.java")
	})
}

func TestLedger_CleanDispositions(t *testing.T) {
	in := `[
	 {"kind":"endpoint","method":"GET","target":"/ok","line":1},
	 {"kind":"banana","to":"x"},
	 "not an object",
	 {"kind":"endpoint","method":"GET","target":"/logo.png"},
	 {"kind":"model","name":"A","to":"B"},
	 {"candidate_id":"c1","decision":"reject","fact":{"kind":"endpoint","target":"/z"}},
	 {"kind":"endpoint","method":123,"target":"/typed"}
	]`
	got := map[string]string{}
	clean, dropped, err := CleanModelFactsNoted(in, false, func(raw json.RawMessage, code, detail string) { got[code] = string(raw) })
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{CodeCleanKind, CodeCleanNotObject, CodeCleanStaticAsset, CodeCleanTwoTargets, CodeCleanRejected, CodeCleanFieldType} {
		if got[code] == "" {
			t.Errorf("no row for %s: %v", code, got)
		}
	}
	if dropped != len(got) {
		t.Errorf("dropped %d, noted %d", dropped, len(got))
	}
	// the cleaner returns the same facts with or without a ledger
	plain, plainDropped, _ := CleanModelFacts(in, false)
	if plain != clean || plainDropped != dropped {
		t.Errorf("noting changed the result:\n%s\n%s", plain, clean)
	}
}

func TestLedger_MergeDispositions(t *testing.T) {
	ast := []map[string]any{
		{"kind": "provides", "to": "A", "line": float64(3)},
		{"kind": "provides", "to": "B", "line": float64(4)},
	}
	llm := []map[string]any{{"kind": "provides", "to": "A"}}
	type row struct{ outcome, code, to string }
	var rows []row
	out := unionFactsNoted(ast, llm, func(f map[string]any, outcome, code, _ string) {
		rows = append(rows, row{outcome, code, f["to"].(string)})
	})
	want := []row{{OutcomeMerged, CodeMergeASTDup, "A"}, {OutcomeAdded, CodeMergeASTAdded, "B"}}
	if len(rows) != 2 || rows[0] != want[0] || rows[1] != want[1] {
		// order follows the AST facts
		if !(len(rows) == 2 && rows[0] == want[0] && rows[1] == want[1]) {
			t.Fatalf("rows = %+v, want %+v", rows, want)
		}
	}
	if len(out) != 2 {
		t.Fatalf("merged facts = %+v", out)
	}
}

// Writing the ledger leaves the graph as it was: the same facts resolved with
// and without a ledger give the same nodes and edges.
func TestLedger_ChangesNothing(t *testing.T) {
	files := []srcFacts{
		{"est/src/main/java/Ctl.java", []Fact{{Kind: "endpoint", From: "Ctl", FromType: "controller", Method: "GET", Target: "/orders", Line: 3}}},
		{"est/src/main/java/Client.java", []Fact{
			{Kind: "http_call", Method: "GET", Target: "/orders", Line: 9},
			{Kind: "http_call", Method: "GET", Target: "/owners/4711/pets", Line: 10},
			{Kind: "http_call", Method: "GET", Target: "http://get_orders()/x", Line: 11},
			{Kind: "calls_endpoint", Method: "POST", Target: "/tariff/api/rates", Line: 15},
		}},
		{"est/src/test/java/ClientTest.java", []Fact{{Kind: "http_call", Method: "GET", Target: "http://billing/api/x", Line: 4}}},
	}
	dump := func(withLedger bool) string {
		g, s := newTwinGraph(t)
		if !withLedger {
			g.ledger = nil
		}
		rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
		for _, f := range files {
			b, _ := json.Marshal(f.facts)
			if _, err := g.SaveFileExtraction(rev, "demo", f.path, "extracted", "", string(b), ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo"})
		for _, n := range nodes {
			b.WriteString("N " + n.NodeKey + " " + n.Status + "\n")
		}
		edges, _ := s.ListEdges(store.EdgeFilter{})
		for _, e := range edges {
			b.WriteString("E " + e.EdgeKey + " " + strconv.FormatBool(e.Active) + "\n")
		}
		if withLedger && g.Ledger().Len() == 0 {
			t.Fatal("the ledger is empty")
		}
		return b.String()
	}
	with, without := dump(true), dump(false)
	if with == "" || with != without {
		t.Fatalf("the ledger changed the graph:\n%s\n---\n%s", with, without)
	}
}

func TestLedger_JSONLRoundTrip(t *testing.T) {
	l := NewLedger()
	l.Add(Disposition{File: "b.go", Stage: StageResolve, Outcome: OutcomeKept, Code: CodeKept, Kind: "import"})
	l.Add(Disposition{File: "a.go", Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeSkipUncoded, Kind: "import"})
	l.Add(Disposition{File: "a.go", Stage: StageSanitize, Outcome: OutcomeDropped, Code: CodeSanCommented, Kind: "endpoint"})
	rows := l.Rows()
	if rows[0].File != "a.go" || rows[0].Stage != StageSanitize || rows[1].Stage != StageResolve || rows[2].File != "b.go" {
		t.Fatalf("order: %+v", rows)
	}
	var buf bytes.Buffer
	if err := WriteLedgerJSONL(&buf, rows); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "\n"); n != 3 {
		t.Fatalf("lines = %d", n)
	}
	var back Disposition
	if err := json.Unmarshal([]byte(strings.SplitN(buf.String(), "\n", 2)[0]), &back); err != nil || back.Code != CodeSanCommented {
		t.Fatalf("%v %+v", err, back)
	}
	if c := LedgerCounts(rows); c["dropped "+CodeSkipUncoded] != 1 {
		t.Fatalf("counts = %v", c)
	}
}

// A fact whose assertion is not in its file is written inactive: the ledger
// says so instead of calling it kept.
func TestLedger_RejectedEvidenceIsADrop(t *testing.T) {
	const f = "est/src/main/java/Client.java"
	writeTree(t, map[string]string{f: "class Client { void go() { run(); } }\n"})
	g, _, _ := w6Resolve(t, []string{"est"}, nil, srcFacts{f, []Fact{{Kind: "calls_service", To: "BillingClient", Method: "charge", Line: 1}}})
	r := wantLedger(t, g, CodeEvidenceRejected, OutcomeDropped, f)
	if !strings.Contains(r.Detail, "CALLS_") {
		t.Errorf("detail names no edge: %q", r.Detail)
	}
	if rows := ledgerRowsOf(g, CodeKept); len(rows) > 0 {
		for _, k := range rows {
			if k.File == f && k.Kind == "calls_service" {
				t.Errorf("the rejected call is also kept: %+v", k)
			}
		}
	}
}
