package graph

import (
	"encoding/json"
	"strings"
	"testing"
)

// W13b part 4, Part C (graph side): a value the code writes is a default under the name the code reads; the
// name it is assigned to is another name of the same row (`as`), never a second row.

const w13mGatewaySrc = "export const config = {\n  gatewayUrl: (process.env.BW_GATEWAY_URL ?? \"http://bw-edge-gateway:8080\"),\n};\n"

func w13mGatewayTable(t *testing.T) (*ConfigHosts, []srcFacts) {
	t.Helper()
	cfg, fs := w13uOrders(t, map[string]string{"src/config.ts": w13mGatewaySrc})
	cfg.Add("BW_GATEWAY_URL", "http://bw-edge-gateway:8080", "src/config.ts")
	cfg.AddAlias("gatewayUrl", "BW_GATEWAY_URL", "http://bw-edge-gateway:8080", "src/config.ts")
	return cfg, fs
}

// 12: one read with a default is one row (default, base, the read's name) that lists the assigned name in `as`;
// there is no row under the assigned name.
func TestW13m_ReadWithADefaultIsOneRowThatListsTheAssignedName(t *testing.T) {
	cfg, fs := w13mGatewayTable(t)
	_, s, _ := resolveFiles(t, cfg, fs...)
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	r := rows[0]
	if r.Var != "BW_GATEWAY_URL" || r.Origin != "default" || r.Environment != "base" || r.File != "src/config.ts" || r.Line != 2 ||
		r.Value != "http://bw-edge-gateway:8080" || strings.Join(r.As, ",") != "gatewayUrl" {
		t.Errorf("row = %+v", r)
	}
}

// 12: the call that reads the assigned name finds the address through it, the row stays one, and the name
// the call holds is in the row's `as`.
func TestW13m_CallThroughTheAssignedNameFindsTheRowAndDoesNotDoubleIt(t *testing.T) {
	cfg, fs := w13mGatewayTable(t)
	call := "export async function g() {\n  return fetch(`${config.gatewayUrl}/api/v1/ping`);\n}\n"
	cfg2, fs2 := w13uOrders(t, map[string]string{"src/config.ts": w13mGatewaySrc, "src/use.ts": call})
	cfg2.Entries = cfg.Entries
	_ = fs
	fs2 = append(fs2, srcFacts{"src/use.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${config.gatewayUrl}/api/v1/ping", Method: "GET", Line: 2}}})
	_, s, _ := resolveFiles(t, cfg2, fs2...)
	via := w13Via(t, w13cAt(t, s, "src/use.ts", 2))
	if len(via) != 1 || via[0]["name"] != "gatewayUrl" {
		t.Fatalf("via = %v", via)
	}
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 1 || rows[0].Var != "BW_GATEWAY_URL" || strings.Join(rows[0].As, ",") != "gatewayUrl" {
		t.Fatalf("rows = %+v", rows)
	}
}

// 12: a call that reads the name itself (a default the resolver notes) and the table entry of the same line are
// one row.
func TestW13m_CallThroughTheReadNameDoesNotDoubleTheRow(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/stock.ts": w13uDefaultSrc})
	cfg.Add("STOCK_URL", "http://stock:9000", "src/stock.ts")
	fs = append(fs, srcFacts{"src/stock.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${STOCK}/api/v1/stock", Method: "GET", Line: 3}}})
	_, s, _ := resolveFiles(t, cfg, fs...)
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 1 || rows[0].Var != "STOCK_URL" || rows[0].Origin != "default" || rows[0].Line != 1 {
		t.Fatalf("rows = %+v", rows)
	}
}

// 12: a name whose read the pass cannot tell stays a row of its own.
func TestW13m_AssignedNameWithNoReadRowStaysARowOfItsOwn(t *testing.T) {
	// W13b part 5: the statement of w13mGatewaySrc now tells its read (E1), so a read the pass cannot tell is written
	// as a call of a function nobody defines
	cfg, fs := w13uOrders(t, map[string]string{"src/config.ts": strings.Replace(w13mGatewaySrc, "process.env.BW_GATEWAY_URL", "lookupSetting()", 1)})
	cfg.AddAlias("gatewayUrl", "BW_GATEWAY_URL", "http://bw-edge-gateway:8080", "src/config.ts")
	_, s, _ := resolveFiles(t, cfg, fs...)
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 1 || rows[0].Var != "gatewayUrl" || rows[0].Origin != "default" || len(rows[0].As) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}

// 13: a constant that holds an address, no read: one default row under the constant's name.
func TestW13m_ConstantHoldingAnAddressIsOneDefaultRow(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/consts.ts": "export const A = 1;\nexport const PORTAL_URL = \"http://portal-bff:3000\";\n"})
	cfg.Add("PORTAL_URL", "http://portal-bff:3000", "src/consts.ts")
	_, s, _ := resolveFiles(t, cfg, fs...)
	rows := w13mAllRows(w13mEdges(t, s))
	if len(rows) != 1 || rows[0].Var != "PORTAL_URL" || rows[0].Origin != "default" || rows[0].Environment != "base" || rows[0].Line != 2 {
		t.Fatalf("rows = %+v", rows)
	}
}

// A loopback value is no binding, wherever it is written.
func TestW13m_LoopbackDefaultInATableEntryIsNoRow(t *testing.T) {
	cfg, fs := w13uOrders(t, map[string]string{"src/c.ts": "export const L_URL = \"http://localhost:3000\";\n"})
	cfg.Add("L_URL", "http://localhost:3000", "src/c.ts")
	_, s, _ := resolveFiles(t, cfg, fs...)
	if es := w13mEdges(t, s); len(es) != 0 {
		t.Fatalf("edges = %+v", es)
	}
}

// 14 (C4): the default's literal changes and only that file is resolved again: the row carries the new value,
// the old target is let go, and the journal replays.
func TestW13m_ChangingTheDefaultLiteralMovesTheRowAndTheJournalVerifies(t *testing.T) {
	src := func(host string) string { return "export const PORTAL_URL = \"http://" + host + ":3000\";\n" }
	g, s := newTwinGraph(t)
	step := func(name, host string, first bool) {
		t.Helper()
		cfg, fs := w13uOrders(t, map[string]string{"src/consts.ts": src(host)})
		cfg.Add("PORTAL_URL", "http://"+host+":3000", "src/consts.ts")
		rev, _ := s.CreateRevision("demo", name, "", "manual", "full", "{}")
		list := []srcFacts{{"src/consts.ts", nil}}
		if first {
			list = fs
		} else if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{"src/consts.ts"}); err != nil {
			t.Fatal(err) // what a re-read of the file does first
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
		if _, _, err := s.RetireUnbackedByFiles("demo", []string{"src/consts.ts"}, rev); err != nil {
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
	step("s1", "portal-old", true)
	step("s2", "portal-new", false)
	es := w13mEdges(t, s)
	if len(es) != 1 || len(es[0].rows) != 1 || es[0].rows[0].Value != "http://portal-new:3000" || !strings.HasSuffix(es[0].to, ":portal-new") {
		t.Fatalf("edges after the change = %+v", es)
	}
}

// 12: a default a call noted under the key the code assigns the read to, and the table row of the read that
// lists that key in its `as`, are one row.
func TestW13m_KeyDefaultOfTheSameLineIsFoldedIntoTheAsOfTheRead(t *testing.T) {
	site := PrefixSite{File: "src/config.ts", Line: 14, Text: "gatewayUrl: (process.env.BW_GATEWAY_URL ?? \"http://bw-edge-gateway:8080\")"}
	read := EnvBinding{Var: "BW_GATEWAY_URL", Value: "http://bw-edge-gateway:8080", Site: site, Env: "base", Origin: BindOriginDefault, As: []string{"gatewayUrl"}}
	key := EnvBinding{Var: "gatewayUrl", Value: "http://bw-edge-gateway:8080", Site: site, Env: "base", Origin: BindOriginDefault}
	other := EnvBinding{Var: "gatewayUrl", Value: "http://other:80", Site: PrefixSite{File: "src/config.ts", Line: 30}, Env: "base", Origin: BindOriginDefault}
	g := &Graph{}
	got := foldAssignedNames(g, []EnvBinding{key, read, other})
	if len(got) != 2 || got[0].Var != "BW_GATEWAY_URL" || got[1].Var != "gatewayUrl" || got[1].Site.Line != 30 {
		t.Errorf("rows = %+v", got)
	}
}
