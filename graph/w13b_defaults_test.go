package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// W13b part 5, Part E: a default is a binding without a call. A default of a read the code writes in a statement no
// call goes through (a settings initialiser) is a row of origin default, found from the statement itself: the value
// resolver reads the right side (E1), or, where it cannot, the one read and the one address literal of one
// statement are told apart by what the reader pass collected (E1b). Nothing else changes: loopback values and plain
// words are no bindings, a row is written once whoever notes it first, and nothing is written for a repository with
// no service.

func w13eRows(t *testing.T, g *Graph) []w13uRow {
	t.Helper()
	s := g.Store()
	var out []w13uRow
	for _, e := range w13uBindEdges(t, s) {
		out = append(out, e.rows...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Var < out[j].Var
	})
	return out
}

func w13eJSON(rows []w13uRow) string {
	var parts []string
	for _, r := range rows {
		b, _ := json.Marshal(r)
		parts = append(parts, string(b))
	}
	return strings.Join(parts, "\n")
}

const w13eSettings = "export const settings = {\n  stockUrl: process.env.STOCK_URL ?? \"http://stock:9000\",\n  mode: process.env.MODE ?? \"fast\",\n};\n"

// 5: a settings initialiser that reads the environment with an address default and no call anywhere: one row, at the
// line of the literal, under the name that is read.
func TestW13e_InitialiserWithAnAddressDefaultIsADefaultRow(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.ts": w13eSettings})
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	want := []w13uRow{{Var: "STOCK_URL", Value: "http://stock:9000", Environment: "base", File: "src/settings.ts", Line: 2, Origin: "default"}}
	if w13eJSON(rows) != w13eJSON(want) {
		t.Errorf("rows =\n%s\nwant\n%s", w13eJSON(rows), w13eJSON(want))
	}
	if n := len(ledgerRowsOf(g, CodeBindOwnAdd)); n != 1 {
		t.Errorf("%s rows = %d, want 1", CodeBindOwnAdd, n)
	}
	if n := len(ledgerRowsOf(g, CodeBindDefaultBeside)); n != 0 {
		t.Errorf("a row of the resolver is no row of the other shape: %d", n)
	}
}

// 6: the same through a helper the resolver follows: the name is the one passed to the helper.
func TestW13e_DefaultThroughAHelperIsKeptUnderTheNamePassedToIt(t *testing.T) {
	src := "function envOr(name: string, fallback: string): string {\n  return process.env[name] ?? fallback;\n}\n" +
		"export const settings = {\n  ordersUrl: envOr(\"ORDERS_URL\", \"http://orders:8081\"),\n  plain: envOr(\"PLAIN\", \"nothing\"),\n};\n"
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.ts": src})
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	want := []w13uRow{{Var: "ORDERS_URL", Value: "http://orders:8081", Environment: "base", File: "src/settings.ts", Line: 5, Origin: "default"}}
	if w13eJSON(rows) != w13eJSON(want) {
		t.Errorf("rows =\n%s\nwant\n%s", w13eJSON(rows), w13eJSON(want))
	}
}

// 7: a call through the same read, and a loopback default.
func TestW13e_ACallThroughTheSameReadStillGivesOneRow(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/stock.ts": w13uDefaultSrc},
		srcFacts{"src/stock.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK}/api/v1/stock", Method: "GET", Line: 3}}})
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	if len(rows) != 1 || rows[0].Var != "STOCK_URL" || rows[0].Line != 1 || rows[0].Origin != "default" {
		t.Errorf("rows = %s", w13eJSON(rows))
	}
}

func TestW13e_ALoopbackDefaultIsNoRow(t *testing.T) {
	src := strings.ReplaceAll(w13eSettings, "http://stock:9000", "http://localhost:9000")
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.ts": src})
	g, _, _ := resolveFiles(t, cfg, fs...)
	if rows := w13eRows(t, g); len(rows) != 0 {
		t.Errorf("rows = %s", w13eJSON(rows))
	}
}

// 7b: E1b. A file of a language the lexicon has no read vocabulary for: the reader pass saw a spelled name; the
// statement holds that one name and one address.
func TestW13e_ReadAndAddressOfOneStatementIsTheDefaultOfTheRead(t *testing.T) {
	src := "settings = {\n" +
		"  billing = pick \"BW_BILLING_URL\" \"http://bw-billing:5001\"\n" +
		"  scada = pick \"SCADA_HOST\" \"bw-scada-bridge\"\n" +
		"  grpc = pick \"METER_GRPC_ADDR\" \"bw-meter:50051\"\n" +
		"}\n"
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.zzz": src})
	cfg.EnvReads = []EnvRead{
		{Name: "BW_BILLING_URL", File: "src/settings.zzz", Line: 2, Spelled: true},
		{Name: "SCADA_HOST", File: "src/settings.zzz", Line: 3, Spelled: true},
		{Name: "METER_GRPC_ADDR", File: "src/settings.zzz", Line: 4, Spelled: true},
	}
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	want := []w13uRow{
		{Var: "BW_BILLING_URL", Value: "http://bw-billing:5001", Environment: "base", File: "src/settings.zzz", Line: 2, Origin: "default"},
		{Var: "SCADA_HOST", Value: "bw-scada-bridge", Environment: "base", File: "src/settings.zzz", Line: 3, Origin: "default"},
		{Var: "METER_GRPC_ADDR", Value: "bw-meter:50051", Environment: "base", File: "src/settings.zzz", Line: 4, Origin: "default"},
	}
	sort.Slice(want, func(i, j int) bool { return want[i].Line < want[j].Line })
	if w13eJSON(rows) != w13eJSON(want) {
		t.Errorf("rows =\n%s\nwant\n%s", w13eJSON(rows), w13eJSON(want))
	}
	if n := len(ledgerRowsOf(g, CodeBindDefaultBeside)); n != 3 {
		t.Errorf("%s rows = %d, want 3", CodeBindDefaultBeside, n)
	}
}

func TestW13e_ABareHostNeedsAnAddressName(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.zzz": "x = pick \"LOG_LEVEL_NAME\" \"bw-scada-bridge\"\n"})
	cfg.EnvReads = []EnvRead{{Name: "LOG_LEVEL_NAME", File: "src/settings.zzz", Line: 1, Spelled: true}}
	g, _, _ := resolveFiles(t, cfg, fs...)
	if rows := w13eRows(t, g); len(rows) != 0 {
		t.Errorf("a host under a name that is no address name: %s", w13eJSON(rows))
	}
}

// 7b (the shapes that give nothing, counted): two reads on the line, two addresses on the line, a read on another
// line than the address, a loopback address.
func TestW13e_AmbiguousStatementsGiveNoRowAndAreCounted(t *testing.T) {
	src := "a = pick \"ONE_URL\" \"TWO_URL\" \"http://one:1\"\n" +
		"b = pick \"THREE_URL\" \"http://three:1\" \"http://four:1\"\n" +
		"c = pick \"FIVE_URL\"\n" +
		"d = \"http://five:1\"\n" +
		"e = pick \"SIX_URL\" \"http://localhost:6\"\n"
	cfg, fs := w13uOrders(t, map[string]string{"src/settings.zzz": src})
	cfg.EnvReads = []EnvRead{
		{Name: "ONE_URL", File: "src/settings.zzz", Line: 1, Spelled: true}, {Name: "TWO_URL", File: "src/settings.zzz", Line: 1, Spelled: true},
		{Name: "THREE_URL", File: "src/settings.zzz", Line: 2, Spelled: true},
		{Name: "FIVE_URL", File: "src/settings.zzz", Line: 3, Spelled: true},
		{Name: "SIX_URL", File: "src/settings.zzz", Line: 5, Spelled: true},
	}
	g, _, _ := resolveFiles(t, cfg, fs...)
	if rows := w13eRows(t, g); len(rows) != 0 {
		t.Errorf("rows = %s", w13eJSON(rows))
	}
	got := map[int]bool{}
	for _, r := range ledgerRowsOf(g, CodeBindDefaultAmbiguous) {
		got[r.Line] = true
		if r.Outcome != OutcomeDropped {
			t.Errorf("ledger row = %+v", r)
		}
	}
	if !got[1] || !got[2] || len(got) != 2 {
		t.Errorf("ambiguous statements counted at lines %v, want 1 and 2", got)
	}
}

// 7b: a repository with no service node: no row, whichever resolve of a scan it is.
func TestW13e_NoServiceNoRow(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/settings.ts": w13eSettings, "src/settings.zzz": "x = pick \"BW_BILLING_URL\" \"http://bw-billing:5001\"\n"})
	cfg.EnvReads = []EnvRead{{Name: "BW_BILLING_URL", File: "src/settings.zzz", Line: 1, Spelled: true}}
	g, s := newTwinGraph(t)
	for i := 0; i < 2; i++ {
		g.SetConfigHosts("demo", cfg)
		rev, _ := s.CreateRevision("demo", "s", "", "manual", "full", "{}")
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		if rows := w13eRows(t, g); len(rows) != 0 {
			t.Fatalf("resolve %d: rows = %s", i+1, w13eJSON(rows))
		}
	}
	if n := len(ledgerRowsOf(g, CodeBindNoOwner)); n == 0 {
		t.Errorf("no %s row says what happened to the values", CodeBindNoOwner)
	}
}

// 8 (both ways, with journal verify): the default goes from the file: the row is gone in that run; it comes back
// with the line.
func TestW13e_RemovingTheDefaultRetiresTheRowAndAddingItBackRestoresIt(t *testing.T) {
	with, without := w13eSettings, strings.ReplaceAll(w13eSettings, " ?? \"http://stock:9000\"", "")
	g, s := newTwinGraph(t)
	n := 0
	step := func(src string) {
		t.Helper()
		n++
		cfg, fs := w13uOrders(t, map[string]string{"src/settings.ts": src})
		if n > 1 {
			if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{"src/settings.ts"}); err != nil {
				t.Fatal(err)
			}
		}
		rev, _ := s.CreateRevision("demo", "s", "", "manual", "full", "{}")
		list := []srcFacts{{"src/settings.ts", nil}}
		if n == 1 {
			list = fs
		}
		for _, f := range list {
			b, _ := json.Marshal(f.facts)
			if _, err := g.SaveFileExtraction(rev, "demo", f.path, "extracted", "", string(b), ""); err != nil {
				t.Fatal(err)
			}
		}
		g.SetConfigHosts("demo", cfg)
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			if _, _, err := s.RetireUnbackedByFiles("demo", []string{"src/settings.ts"}, rev); err != nil {
				t.Fatal(err)
			}
		}
		res, err := g.VerifyJournal()
		if err != nil {
			t.Fatal(err)
		}
		if res.NoJournal {
			t.Fatalf("step %d: no journal was written", n)
		}
		if !res.Diff.Clean() {
			t.Errorf("step %d: journal replay diverges:\n%s", n, res.Diff.String())
		}
	}
	step(with)
	if rows := w13eRows(t, g); len(rows) != 1 || rows[0].Var != "STOCK_URL" {
		t.Fatalf("rows after the first resolve = %s", w13eJSON(rows))
	}
	step(without)
	if rows := w13eRows(t, g); len(rows) != 0 {
		t.Fatalf("the row of a default that is gone is still there: %s", w13eJSON(rows))
	}
	step(with)
	if rows := w13eRows(t, g); len(rows) != 1 || rows[0].Var != "STOCK_URL" {
		t.Fatalf("rows after the default is back = %s", w13eJSON(rows))
	}
}

// A name the code only spells is a read beside an address when it is written the way environment variables are.
// The key of an option (`base_uri`) beside a word or an address is no read; a read the lexicon tells is one
// whatever its case.
func TestW13e_ALowerCaseSpelledNameIsNoReadBesideAnAddress(t *testing.T) {
	src := "a = make \"base_uri\" base \"timeout\"\n" +
		"b = make \"base_uri\" \"http://patients:8080\"\n" +
		"c = pick \"grid_host\" \"bw-grid\"\n"
	cfg, fs := w13uOrders(t, map[string]string{"src/client.zzz": src})
	cfg.EnvReads = []EnvRead{
		{Name: "base_uri", File: "src/client.zzz", Line: 1, Spelled: true},
		{Name: "base_uri", File: "src/client.zzz", Line: 2, Spelled: true},
		{Name: "grid_host", File: "src/client.zzz", Line: 3}, // told by the lexicon
	}
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	want := []w13uRow{{Var: "grid_host", Value: "bw-grid", Environment: "base", File: "src/client.zzz", Line: 3, Origin: "default"}}
	if w13eJSON(rows) != w13eJSON(want) {
		t.Errorf("rows =\n%s\nwant\n%s", w13eJSON(rows), w13eJSON(want))
	}
	if n := len(ledgerRowsOf(g, CodeBindDefaultAmbiguous)); n != 0 {
		t.Errorf("%s rows = %d: a name that is no read makes no statement ambiguous", CodeBindDefaultAmbiguous, n)
	}
}

// A table of settings written as one statement, one setting a line: each line with one read and one address is
// that read's default. A line with two reads gives nothing, and the statement is not counted as ambiguous once a
// line of it gave a row.
func TestW13e_AStatementWithSeveralReadsIsReadLineByLine(t *testing.T) {
	src := "<?php\n" +
		"$client = new GridClient([\n" +
		"    'billing' => getenv('BW_BILLING_URL') ?: 'http://bw-billing:5001',\n" +
		"    'grid_host' => getenv('GRID_HOST') ?: 'bw-grid-telemetry',\n" +
		"    'either' => getenv('ONE_URL') ?: getenv('TWO_URL') ?: 'http://either:1',\n" +
		"    'local' => getenv('LOCAL_URL') ?: 'http://localhost:9',\n" +
		"    'timeout' => 5.0,\n" +
		"]);\n"
	cfg, fs := w13uOrders(t, map[string]string{"public/index.php": src})
	cfg.EnvReads = []EnvRead{
		{Name: "BW_BILLING_URL", File: "public/index.php", Line: 3},
		{Name: "GRID_HOST", File: "public/index.php", Line: 4},
		{Name: "ONE_URL", File: "public/index.php", Line: 5}, {Name: "TWO_URL", File: "public/index.php", Line: 5},
		{Name: "LOCAL_URL", File: "public/index.php", Line: 6},
	}
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	want := []w13uRow{
		{Var: "BW_BILLING_URL", Value: "http://bw-billing:5001", Environment: "base", File: "public/index.php", Line: 3, Origin: "default"},
		{Var: "GRID_HOST", Value: "bw-grid-telemetry", Environment: "base", File: "public/index.php", Line: 4, Origin: "default"},
	}
	if w13eJSON(rows) != w13eJSON(want) {
		t.Errorf("rows =\n%s\nwant\n%s", w13eJSON(rows), w13eJSON(want))
	}
	if n := len(ledgerRowsOf(g, CodeBindDefaultAmbiguous)); n != 0 {
		t.Errorf("%s rows = %d, want none: lines of the statement gave rows", CodeBindDefaultAmbiguous, n)
	}
}

// A test spells the addresses of its doubles: a statement of a test file gives no default.
func TestW13e_AStatementOfATestFileGivesNoDefault(t *testing.T) {
	const testFile, srcFile = "tests/settings_test.zzz", "src/settings.zzz"
	if lx := lexicon.Default(); !lx.IsTestPath(testFile) || lx.IsTestPath(srcFile) {
		t.Fatalf("the lexicon's test paths: %q %v, %q %v", testFile, lx.IsTestPath(testFile), srcFile, lx.IsTestPath(srcFile))
	}
	line := "x = pick \"PATIENTS_BASE_URL\" \"http://mock-patients:8081\"\n"
	cfg, fs := w13uOrders(t, map[string]string{testFile: line, srcFile: line})
	cfg.EnvReads = []EnvRead{
		{Name: "PATIENTS_BASE_URL", File: testFile, Line: 1, Spelled: true},
		{Name: "PATIENTS_BASE_URL", File: srcFile, Line: 1, Spelled: true},
	}
	g, _, _ := resolveFiles(t, cfg, fs...)
	rows := w13eRows(t, g)
	if len(rows) != 1 || rows[0].File != srcFile {
		t.Errorf("rows = %s, want the one row of %s", w13eJSON(rows), srcFile)
	}
}
