package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 4, Part A (graph side): a value a document gives a name is a binding only when the repository's
// code reads the document. The scan decides named and key readers (scan/w13b_readers_test.go); the graph
// decides the environment reader (a source file of the service that owns the document reads the variable)
// and writes the rows and the ledger.

type w13mRow struct {
	Var, Value, Environment, File, Origin string
	Line                                  int
	As                                    []string
}

type w13mEdge struct {
	from, to string
	rows     []w13mRow
}

// w13mEdges lists the active BINDS_ADDRESS edges with their rows, sorted.
func w13mEdges(t *testing.T, s *store.Store) []w13mEdge {
	t.Helper()
	edges, err := s.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS"})
	if err != nil {
		t.Fatal(err)
	}
	var out []w13mEdge
	for _, e := range edges {
		if !e.Active {
			continue
		}
		var md struct {
			Bindings []w13mRow `json:"bindings"`
		}
		if err := json.Unmarshal([]byte(e.Metadata), &md); err != nil {
			t.Fatalf("metadata %s: %v", e.Metadata, err)
		}
		out = append(out, w13mEdge{from: e.FromNodeKey, to: e.ToNodeKey, rows: md.Bindings})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].from+out[i].to < out[j].from+out[j].to })
	return out
}

func w13mAllRows(es []w13mEdge) []w13mRow {
	var out []w13mRow
	for _, e := range es {
		out = append(out, e.rows...)
	}
	return out
}

// w13mReader marks every entry of a document as read in the way the scan decided.
func w13mReader(cfg *ConfigHosts, file, how, by string, line int) {
	for i := range cfg.Entries {
		if cfg.Entries[i].File == file {
			cfg.Entries[i].Reader = &EntryReader{How: how, File: by, Line: line}
		}
	}
}

const w13mYaml = "wren:\n  insurance:\n    base-url: http://insurance:8080\n  patients:\n    base-url: http://patients:8080\n"

// 1: a key document nobody reads beside a loader that reads only the environment under the same names: no
// row, and a ledger row per entry that says why.
func TestW13m_DocumentNobodyReadsGivesNoRowButALedgerRowPerEntry(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{
		"config/prod.yaml": w13mYaml,
		"src/loader.ts":    "export const a = process.env.WREN_INSURANCE_BASE_URL;\nexport const b = process.env.WREN_PATIENTS_BASE_URL;\n",
	})
	cfg.Add("wren.insurance.base-url", "http://insurance:8080", "config/prod.yaml")
	cfg.Add("wren.patients.base-url", "http://patients:8080", "config/prod.yaml")
	g, s, _ := resolveFiles(t, cfg, fs...)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Fatalf("a document nobody reads gave rows: %+v", es)
	}
	rows := ledgerRowsOf(g, CodeBindNotRead)
	if len(rows) != 2 {
		t.Fatalf("W13-BIND-NOT-READ rows = %d, want 2: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.Outcome != OutcomeDropped || r.File != "config/prod.yaml" || r.Line <= 0 || !strings.Contains(r.Detail, "reads") {
			t.Errorf("ledger row = %+v", r)
		}
	}
}

// 2 (graph side): a document the code names is read whole; its rows say how it is read, in the ledger.
func TestW13m_NamedDocumentIsReadWholeAndTheLedgerNamesTheReader(t *testing.T) {
	json1 := "{\n  \"Services\": {\n    \"PatientsBaseUrl\": \"http://patients:8080\",\n    \"InsuranceBaseUrl\": \"http://insurance:8080\"\n  }\n}\n"
	cfg, fs := w13uOrders(t, map[string]string{"config/prod.json": json1, "config/dev.json": json1, "src/load.ts": "const f = \"config/prod.json\";\n"})
	for _, f := range []string{"config/prod.json", "config/dev.json"} {
		cfg.Add("Services:PatientsBaseUrl", "http://patients:8080", f)
		cfg.Add("Services:InsuranceBaseUrl", "http://insurance:8080", f)
	}
	w13mReader(cfg, "config/prod.json", ReaderNamed, "src/load.ts", 1)
	g, s, _ := resolveFiles(t, cfg, fs...)
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if r.File != "config/prod.json" || r.Origin != "config" || r.Environment != "prod" {
			t.Errorf("row = %+v", r)
		}
	}
	if n := len(ledgerRowsOf(g, CodeBindNotRead)); n != 2 {
		t.Errorf("not-read rows = %d, want the 2 entries of config/dev.json", n)
	}
	for _, r := range ledgerRowsOf(g, CodeBindOwnAdd) {
		if r.Detail != "read: named at src/load.ts:1" {
			t.Errorf("own-add detail = %q", r.Detail)
		}
	}
}

// 6: environment files beside the code: a row per file and environment for a variable the service's code
// reads; nothing for a variable it never reads, for an example file, or for a read of another service.
func TestW13m_EnvFileRowsNeedAReadOfTheVariableInTheOwningService(t *testing.T) {
	files := map[string]string{
		"config/prod.env":       "PATIENTS_BASE_URL=http://patients:8080\nNEVER_READ_URL=http://neverland:81\n",
		"config/staging.env":    "PATIENTS_BASE_URL=http://patients-stg:8080\nNEVER_READ_URL=http://neverland-stg:81\n",
		".env.example":          "PATIENTS_BASE_URL=http://patients-ex:8080\n",
		"src/env.ts":            "export const p = process.env.PATIENTS_BASE_URL;\n",
		"other/package.json":    "{}\n",
		"other/config/prod.env": "OTHER_URL=http://other-peer:80\n",
		"other/src/x.ts":        "const q = process.env.OTHER_URL;\n",
		"src/y.ts":              "const q = process.env.OTHER_URL;\n", // read by the other service's neighbour: not the owner of other/config
	}
	cfg, fs := w13uOrders(t, files)
	fs = append(fs, srcFacts{"other/package.json", []Fact{{Kind: "declares_service", To: "other", FromType: "file"}}})
	cfg.Add("PATIENTS_BASE_URL", "http://patients:8080", "config/prod.env")
	cfg.Add("NEVER_READ_URL", "http://neverland:81", "config/prod.env")
	cfg.Add("PATIENTS_BASE_URL", "http://patients-stg:8080", "config/staging.env")
	cfg.Add("NEVER_READ_URL", "http://neverland-stg:81", "config/staging.env")
	cfg.Add("PATIENTS_BASE_URL", "http://patients-ex:8080", ".env.example")
	cfg.Add("OTHER_URL", "http://other-peer:80", "other/config/prod.env")
	cfg.EnvReads = []EnvRead{{Name: "OTHER_URL", File: "other/src/x.ts", Line: 1}, {Name: "OTHER_URL", File: "src/y.ts", Line: 1}, {Name: "PATIENTS_BASE_URL", File: "src/env.ts", Line: 1}}
	g, s, _ := resolveFiles(t, cfg, fs...)
	es := w13mEdges(t, s)
	got := map[string]string{}
	for _, e := range es {
		for _, r := range e.rows {
			got[r.File+" "+r.Var+" "+r.Environment+" "+r.Origin] = e.from
		}
	}
	want := map[string]string{
		"config/prod.env PATIENTS_BASE_URL prod config":       "service:service:demo:shop",
		"config/staging.env PATIENTS_BASE_URL staging config": "service:service:demo:shop",
		"other/config/prod.env OTHER_URL prod config":         "service:service:demo:other",
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("row %q from %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if n := len(ledgerRowsOf(g, CodeBindExample)); n != 1 {
		t.Errorf("example rows = %d, want 1", n)
	}
	if n := len(ledgerRowsOf(g, CodeBindNotRead)); n != 2 {
		t.Errorf("not-read rows = %d, want the 2 NEVER_READ_URL entries", n)
	}
}

// the read of a variable by a file owned by a sibling service does not read this one's file
func TestW13m_EnvReadOfAnotherServiceIsNoReader(t *testing.T) {
	files := map[string]string{
		"alpha/package.json":    "{}\n",
		"alpha/config/prod.env": "OTHER_URL=http://other-peer:80\n",
		"other/package.json":    "{}\n",
		"other/src/x.ts":        "const q = process.env.OTHER_URL;\n",
	}
	cfg, fs := w13uOrders(t, files)
	fs = append(fs, srcFacts{"alpha/package.json", []Fact{{Kind: "declares_service", To: "alpha", FromType: "file"}}},
		srcFacts{"other/package.json", []Fact{{Kind: "declares_service", To: "other", FromType: "file"}}})
	cfg.Add("OTHER_URL", "http://other-peer:80", "alpha/config/prod.env")
	cfg.EnvReads = []EnvRead{{Name: "OTHER_URL", File: "other/src/x.ts", Line: 1}}
	_, s, _ := resolveFiles(t, cfg, fs...)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Errorf("rows = %+v", es)
	}
}

// 8 (A5, both ways, with journal verify): the only line that reads a key goes: the row is gone in that run, its
// edge is deactivated, the placeholder nothing else holds is retired and the journal replays; the line comes
// back: the row is back.
func TestW13m_RemovingTheOnlyReaderRetiresTheRowAndAddingItBackRestoresIt(t *testing.T) {
	files := map[string]string{
		"config/prod.yaml": w13mYaml,
		"src/load.ts":      "const a = cfg.get(\"wren.insurance.base-url\");\n",
	}
	cfg, fs := w13uOrders(t, files)
	table := func(read bool) *ConfigHosts {
		c := &ConfigHosts{Code: cfg.Code}
		c.Add("wren.insurance.base-url", "http://insurance:8080", "config/prod.yaml")
		if read {
			w13mReader(c, "config/prod.yaml", ReaderKey, "src/load.ts", 1)
		}
		return c
	}
	g, s := newTwinGraph(t)
	step := func(name string, c *ConfigHosts, first bool) {
		t.Helper()
		rev, _ := s.CreateRevision("demo", name, "", "manual", "full", "{}")
		list := []srcFacts{{"src/load.ts", nil}}
		if first {
			list = fs
		}
		for _, f := range list {
			b, _ := json.Marshal(f.facts)
			if _, err := g.SaveFileExtraction(rev, "demo", f.path, "extracted", "", string(b), ""); err != nil {
				t.Fatal(err)
			}
		}
		g.SetConfigHosts("demo", c)
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		res, err := g.VerifyJournal()
		if err != nil {
			t.Fatal(err)
		}
		if res.NoJournal {
			t.Fatalf("%s: no journal was written", name)
		}
		if !res.Diff.Clean() {
			t.Errorf("%s: journal replay diverges:\n%s", name, res.Diff.String())
		}
	}
	placeholder := func() string {
		n, _ := s.GetNodeByKey("service:external_system:demo:insurance")
		if n == nil {
			return "missing"
		}
		return n.Status
	}
	step("s1", table(true), true)
	if rows := w13mAllRows(w13mEdges(t, s)); len(rows) != 1 || rows[0].Origin != "config" || rows[0].Var != "wren.insurance.base-url" {
		t.Fatalf("rows after the first resolve = %+v", rows)
	}
	if st := placeholder(); st == "stale" || st == "missing" {
		t.Fatalf("placeholder = %s", st)
	}
	step("s2", table(false), false)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Fatalf("the row of a key nobody reads any more is still there: %+v", es)
	}
	if st := placeholder(); st != "stale" && st != "deleted" {
		t.Errorf("the placeholder nothing else holds is %q, want retired", st)
	}
	step("s3", table(true), false)
	if rows := w13mAllRows(w13mEdges(t, s)); len(rows) != 1 || rows[0].Var != "wren.insurance.base-url" {
		t.Fatalf("rows after the reader is back = %+v", rows)
	}
	if st := placeholder(); st == "stale" || st == "deleted" || st == "missing" {
		t.Errorf("placeholder after the reader is back = %s", st)
	}
}

// 9: two runs give byte-identical rows and ledger lines.
func TestW13m_RunsAreByteIdentical(t *testing.T) {
	run := func() string {
		cfg, fs := w13uOrders(t, map[string]string{
			"config/prod.yaml": w13mYaml, "config/dev.yaml": w13mYaml, "config/prod.env": "A_URL=http://a-peer:1\nB_URL=http://b-peer:2\n",
			"src/load.ts": "x\n",
		})
		for _, f := range []string{"config/prod.yaml", "config/dev.yaml"} {
			cfg.Add("wren.insurance.base-url", "http://insurance:8080", f)
			cfg.Add("wren.patients.base-url", "http://patients:8080", f)
		}
		cfg.Add("A_URL", "http://a-peer:1", "config/prod.env")
		cfg.Add("B_URL", "http://b-peer:2", "config/prod.env")
		w13mReader(cfg, "config/prod.yaml", ReaderKey, "src/load.ts", 1)
		cfg.EnvReads = []EnvRead{{Name: "B_URL", File: "src/load.ts", Line: 1}}
		g, s, _ := resolveFiles(t, cfg, fs...)
		var b strings.Builder
		for _, e := range w13mEdges(t, s) {
			j, _ := json.Marshal(e.rows)
			b.WriteString(e.from + " " + e.to + " " + string(j) + "\n")
		}
		for _, r := range g.Ledger().Rows() {
			j, _ := json.Marshal(r)
			b.WriteString(string(j) + "\n")
		}
		return b.String()
	}
	a, b := run(), run()
	if a != b {
		t.Errorf("two runs differ:\n%s\n---\n%s", a, b)
	}
	if !strings.Contains(a, "W13-BIND-NOT-READ") || !strings.Contains(a, "B_URL") {
		t.Errorf("the run says nothing:\n%s", a)
	}
}
