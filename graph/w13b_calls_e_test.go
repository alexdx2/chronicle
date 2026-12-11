package graph

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// W13b part 1e: a call names the name its own address reads, and keeps its whole path.

const w13ePySettings = `from dataclasses import dataclass
import os


@dataclass(frozen=True)
class DeploySettings:
    api_prefix: str
    edge_gateway_url: str
    portal_api_url: str
    scada_api_url: str
    meter_ingest_url: str

    @classmethod
    def from_env(cls) -> "DeploySettings":
        return cls(
            api_prefix=os.getenv("OPS_API_PREFIX", "/api/v1/ops"),
            edge_gateway_url=os.getenv("EDGE_GATEWAY_URL", "%s"),
            portal_api_url=os.getenv("PORTAL_API_URL", "%s"),
            scada_api_url=os.getenv("SCADA_API_URL", "%s"),
            meter_ingest_url=os.getenv("METER_INGEST_URL", "%s"),
        )
`

const w13ePyClients = `import httpx
from app.settings import DeploySettings


class FleetControlClients:
    def __init__(self, settings: DeploySettings):
        self.settings = settings

    async def drain_gateway(self) -> dict:
        async with httpx.AsyncClient() as client:
            resp = await client.post(f"{self.settings.edge_gateway_url}/api/v1/gateway/status/drain")
            return resp.json()

    async def query_portal_graphql(self) -> dict:
        async with httpx.AsyncClient() as client:
            resp = await client.post(f"{self.settings.portal_api_url}/api/v1/portal/graphql", json={})
            return resp.json()

    async def scada_status(self) -> dict:
        async with httpx.AsyncClient() as client:
            resp = await client.get(f"{self.settings.scada_api_url}/api/v1/scada/status")
            return resp.json()

    async def meter_health(self) -> dict:
        async with httpx.AsyncClient() as client:
            resp = await client.get(f"{self.settings.meter_ingest_url}/healthz")
            return resp.json()
`

// w13eFleet is the file pair of the shape seen on a dev fleet: four settings members
// that read an environment variable with a default, one client method per member. The
// config table holds the entry of each variable and, as the scan makes it, one under
// the member's own spelling.
func w13eFleet(t *testing.T, defaults [4]string) (*ConfigHosts, srcFacts) {
	t.Helper()
	settings := fmt.Sprintf(w13ePySettings, defaults[0], defaults[1], defaults[2], defaults[3])
	cfg := w13Cfg(t, map[string]string{"app/settings.py": settings, "app/clients.py": w13ePyClients})
	for i, k := range []string{"EDGE_GATEWAY_URL", "PORTAL_API_URL", "SCADA_API_URL", "METER_INGEST_URL"} {
		cfg.Add(k, defaults[i], "app/settings.py")
		cfg.Add(strings.ToLower(k), defaults[i], "app/settings.py")
	}
	facts := srcFacts{"app/clients.py", []Fact{
		{Kind: "http_call", From: "FleetControlClients", FromType: "provider", Target: "${edge_gateway_url}/api/v1/gateway/status/drain", Method: "POST", Line: 11},
		{Kind: "http_call", From: "FleetControlClients", FromType: "provider", Target: "${portal_api_url}/api/v1/portal/graphql", Method: "POST", Line: 16},
		{Kind: "http_call", From: "FleetControlClients", FromType: "provider", Target: "${scada_api_url}/api/v1/scada/status", Method: "GET", Line: 21},
		{Kind: "http_call", From: "FleetControlClients", FromType: "provider", Target: "${meter_ingest_url}/healthz", Method: "GET", Line: 26},
	}}
	return cfg, facts
}

type w13eWant struct {
	line         int
	name, symbol string
	callee       string
	method, path string
	addressee    string
}

var w13eFleetWants = []w13eWant{
	{11, "EDGE_GATEWAY_URL", "edge_gateway_url", "edge-gateway", "POST", "/api/v1/gateway/status/drain", "EDGE_GATEWAY_URL"},
	{16, "PORTAL_API_URL", "portal_api_url", "portal-api", "POST", "/api/v1/portal/graphql", "PORTAL_API_URL"},
	{21, "SCADA_API_URL", "scada_api_url", "scada-api", "GET", "/api/v1/scada/status", "SCADA_API_URL"},
	{26, "METER_INGEST_URL", "meter_ingest_url", "meter-ingest", "GET", "/healthz", "METER_INGEST_URL"},
}

func w13eCheckFleet(t *testing.T, defaults [4]string, wantArrows []string) {
	t.Helper()
	cfg, facts := w13eFleet(t, defaults)
	_, s, _ := resolveFiles(t, cfg, facts)
	for _, w := range w13eFleetWants {
		a := w13cAt(t, s, "app/clients.py", w.line)
		via := w13Via(t, a)
		if len(via) != 1 {
			t.Errorf("line %d: via = %v, want one item", w.line, via)
			continue
		}
		v := via[0]
		if v["name"] != w.name || v["callee"] != w.callee || v["part"] != "base" {
			t.Errorf("line %d: via = %v, want name %s callee %s", w.line, v, w.name, w.callee)
		}
		if a["code_path"] != w.path || a["method"] != w.method {
			t.Errorf("line %d: record = %v", w.line, a)
		}
		key, _ := referenceKey("demo", w.method, w.path, w.addressee)
		if n, err := s.GetNodeByKey(key); err != nil || n == nil || n.Status != "external" {
			t.Errorf("line %d: no reference node %s (%v)", w.line, key, err)
		}
	}
	var arrows []string
	seen := map[string]bool{}
	for _, r := range w13Rows(t, s) {
		if r.edgeType == "CALLS_SERVICE" && !seen[r.to] {
			seen[r.to] = true
			arrows = append(arrows, strings.TrimPrefix(r.to, "service:external_system:demo:"))
		}
	}
	sort.Strings(arrows)
	if strings.Join(arrows, ",") != strings.Join(wantArrows, ",") {
		t.Errorf("CALLS_SERVICE targets = %v, want %v", arrows, wantArrows)
	}
}

// E1 (1): four members, four loopback defaults on four ports, each request through its own
// member: every record names its own variable, every reference its own addressee, every system its arrow.
func TestW13e_FourLoopbackDefaultsOnFourPortsGiveFourRecords(t *testing.T) {
	w13eCheckFleet(t, [4]string{"http://localhost:5050", "http://localhost:8090", "http://localhost:8083", "http://localhost:8081"},
		[]string{"edge-gateway", "meter-ingest", "portal-api", "scada-api"})
}

// E1 (2): the same four defaults on ONE host and port: the trace decides, not the host.
func TestW13e_FourDefaultsOnOneHostAndPortGiveTheSameFourRecords(t *testing.T) {
	w13eCheckFleet(t, [4]string{"http://gateway:8080", "http://gateway:8080", "http://gateway:8080", "http://gateway:8080"},
		[]string{"gateway"})
}

// two configuration keys of one host, two ports, each named at the top of the file; the call
// sends a literal address of the second port, far from both names
const w13eTwoKeysSrc = `const ORDERS = process.env.ORDERS_SVC_URL;
const BILLING = process.env.BILLING_SVC_URL;
// ----
// ----
export async function charge() {
  return fetch("http://localhost:8090/api/v1/charges");
}
`

func w13eTwoKeysCall(file string) srcFacts {
	return srcFacts{file, []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://localhost:8090/api/v1/charges", Method: "GET", Line: 6}}}
}

// E1b (3): two keys with the same host and different ports; the call is the evaluated text of the
// second (port 8090) and only the FIRST key's name stands in the file: the record names the second
// key or nothing, never the first (an entry whose value states another port is not the address's).
func TestW13e_EntryOfAnotherPortIsNotTheEntryOfTheAddress(t *testing.T) {
	src := strings.Replace(w13eTwoKeysSrc, "const BILLING = process.env.BILLING_SVC_URL;\n", "", 1)
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	cfg.Add("ORDERS_SVC_URL", "http://localhost:8080", "src/settings.ts")
	cfg.Add("BILLING_SVC_URL", "http://localhost:8090", "src/settings.ts")
	_, s, _ := resolveFiles(t, cfg, w13eTwoKeysCall("src/c.ts"))
	a := w13cAt(t, s, "src/c.ts", 5)
	if via, ok := a["via"]; ok {
		for _, v := range via.([]any) {
			if n := v.(map[string]any)["name"]; n != "BILLING_SVC_URL" {
				t.Errorf("via names %v, want the second key or nothing (record %v)", n, a)
			}
		}
	}
}

// E1b (4): two keys with the same host AND port, both named in the file, neither on the call's
// lines, no trace: no entry is taken. No via for the base, the call is kept as with no entry, and a
// ledger row of the new code names the entries that tied.
func TestW13e_TwoEntriesThatStillQualifyGiveNoEntry(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/c.ts": w13eTwoKeysSrc})
	cfg.Add("ORDERS_SVC_URL", "http://localhost:8090", "src/settings.ts")
	cfg.Add("BILLING_SVC_URL", "http://localhost:8090", "src/settings.ts")
	g, s, _ := resolveFiles(t, cfg, w13eTwoKeysCall("src/c.ts"))
	a := w13cAt(t, s, "src/c.ts", 6)
	if _, ok := a["via"]; ok {
		t.Errorf("record has a via: %v", a)
	}
	rows := ledgerRowsOf(g, CodeCallEntryTied)
	if len(rows) == 0 {
		t.Fatalf("no %s row", CodeCallEntryTied)
	}
	for _, k := range []string{"ORDERS_SVC_URL", "BILLING_SVC_URL"} {
		if !strings.Contains(rows[0].Detail, k) {
			t.Errorf("ledger detail %q does not name %s", rows[0].Detail, k)
		}
	}
}

// E1b (4b): a key whose name stands on the call's own lines is the call's entry whatever else of
// the host the file names elsewhere.
func TestW13e_SymbolOnTheCallsOwnLinesBeatsASymbolElsewhere(t *testing.T) {
	src := "const ORDERS = process.env.ORDERS_SVC_URL;\n// ----\nexport async function charge() {\n  return fetch(`${process.env.BILLING_SVC_URL}/api/v1/charges`);\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	cfg.Add("ORDERS_SVC_URL", "http://localhost:8090", "src/settings.ts")
	cfg.Add("BILLING_SVC_URL", "http://localhost:8090", "src/settings.ts")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://localhost:8090/api/v1/charges", Method: "GET", Line: 4}}})
	if got := w13cViaNames(t, w13cAt(t, s, "src/c.ts", 4)); !strings.HasPrefix(got, "BILLING_SVC_URL/") {
		t.Errorf("via = %q, want the key the call's line names", got)
	}
}

// E1 (5): one key, one call, the plain case: the record is the one
// TestW13b_LoopbackDefaultGivesNoHostButTheCalleeOfTheName expects (same source, same table).
func TestW13e_PlainCaseKeepsItsRecord(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/clinics.ts": w13Clinics})
	cfg.Add("environment.clinicsServiceUrl", "http://localhost:8082", "src/environments/environment.ts")
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/clinics.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "${environment.clinicsServiceUrl}/api/v1/clinics", Method: "GET", Line: 2}}})
	const want = `{"code_path":"/api/v1/clinics","method":"GET","role":"call","v":1,"via":[{"callee":"clinics","kind":"config","name":"environment.clinicsServiceUrl","part":"base"}]}`
	svc := w13RowsTo(w13Rows(t, s), "CALLS_SERVICE", "service:external_system:demo:clinics")
	if len(svc) != 1 {
		t.Fatalf("rows = %+v", w13Rows(t, s))
	}
	if got := mustJSON(svc[0].addr()); got != want {
		t.Errorf("record = %s\nwant     %s", got, want)
	}
}

// E2 (6): `api = client` where `client` is a client with a base, then `api.get("/x")`: the call takes
// the base of the client the name was set from. A second client in the file makes the file's own
// "one base" fallback silent, so only the alias rule can give it.
func TestW13e_AliasOfAClientTakesItsBase(t *testing.T) {
	src := "import httpx\n\nA_URL = \"http://a.internal:8080\"\nclient = httpx.Client(base_url=A_URL)\nother = httpx.Client(base_url=settings.other_url)\napi = client\n\n\ndef from_api():\n    return api.get(\"/x\")\n"
	cfg := w13Cfg(t, map[string]string{"src/alias.py": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/alias.py", []Fact{{Kind: "http_call", From: "from_api", FromType: "provider", Target: "/x", Method: "GET", Line: 10}}})
	got := w13cAt(t, s, "src/alias.py", 10)
	if got["host"] != "a.internal" || got["port"] != "8080" {
		t.Errorf("record = %v, want the base of the client the alias was set from", got)
	}
}

const w13eCtorClient = `export class OrdersClient {
  private cfg: Settings;

  constructor(settings: Settings) {
    this.cfg = settings;
  }

  async list() {
    return fetch(` + "`${this.cfg.ordersUrl}/api/v1/orders`" + `);
  }
}
`

// E2 (7): a constructor assigns its parameter to a field of another name (this.cfg = settings); the
// request goes through this.cfg.ordersUrl and the type is built with a settings object whose member
// is an environment read: the record names that variable.
func TestW13e_FieldSetFromAParameterOfAnotherNameReadsTheConstructionSite(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"src/orders.ts": w13eCtorClient,
		"src/app.ts":    "import { OrdersClient } from './orders';\nexport const c = new OrdersClient({ ordersUrl: process.env.ORDERS_URL });\n",
	})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/orders.ts", []Fact{{Kind: "http_call", From: "OrdersClient", FromType: "provider", Target: "${this.cfg.ordersUrl}/api/v1/orders", Method: "GET", Line: 9}}})
	a := w13cAt(t, s, "src/orders.ts", 9)
	via := w13Via(t, a)
	if len(via) != 1 || via[0]["name"] != "ORDERS_URL" || via[0]["kind"] != "env" {
		t.Errorf("via = %v, want ORDERS_URL read from the environment (record %v)", via, a)
	}
}

// E2 (8): the pattern itself matches an identifier and nothing else.
func TestW13e_IdentOnlyPattern(t *testing.T) {
	for _, s := range []string{"options", "_cfg", "$http", "a1", "x", "settings_url"} {
		if !identOnlyRe.MatchString(s) {
			t.Errorf("%q does not match, want a match", s)
		}
	}
	for _, s := range []string{"a.b", "f()", "a b", "", "1a", "a-b"} {
		if identOnlyRe.MatchString(s) {
			t.Errorf("%q matches, want no match", s)
		}
	}
}

// E3 (10): a call through a pass-through wrapper whose path holds #{name}, stated by the model with
// the raw interpolation: `#{asset_id}` is a parameter of the path, never a fragment. The record's
// code_path and the reference keep it as {}; a real fragment (`#section`) goes.
func TestW13e_InterpolationInAPathIsAParameterNotAFragment(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"lib/bw_scada/clients/http_bridge.ex": w13dExBridge, "lib/bw_scada/services/asset_lookup.ex": w13dExLookup})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("lib/bw_scada/services/asset_lookup.ex",
		Fact{Target: "${asset_url}/api/v1/assets/#{asset_id}", Method: "GET", Line: 6}))
	a := w13cAt(t, s, "lib/bw_scada/services/asset_lookup.ex", 6)
	if a["code_path"] != "/api/v1/assets/{}" {
		t.Errorf("code_path = %v, want /api/v1/assets/{}", a["code_path"])
	}
	w13RefNode(t, s, "GET", "/api/v1/assets/{asset_id}", "asset_url") // the key spells the parameter with its name

	frag := strings.Replace(w13dExLookup, `"/api/v1/assets/#{asset_id}"`, `"/docs/page#section"`, 1)
	cfg = w13Cfg(t, map[string]string{"lib/bw_scada/clients/http_bridge.ex": w13dExBridge, "lib/bw_scada/services/asset_lookup.ex": frag})
	_, s, _ = resolveFiles(t, cfg, w13dCallerFacts("lib/bw_scada/services/asset_lookup.ex",
		Fact{Target: "${asset_url}/docs/page#section", Method: "GET", Line: 6}))
	if got := w13cAt(t, s, "lib/bw_scada/services/asset_lookup.ex", 6)["code_path"]; got != "/docs/page" {
		t.Errorf("code_path = %v, want /docs/page (the fragment goes)", got)
	}
	w13RefNode(t, s, "GET", "/docs/page", "asset_url")
}

// E3 (11): the helper itself: where the query or the fragment of an address begins.
func TestW13e_QueryFragmentStart(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"/a/#{b}/c?x=1", 9},
		{"/a#frag", 2},
		{"/a/${b?.c}/d", -1},
		{"/a/#{b}", -1},
		{"/a/{b?}/c#x", 9},
		{"/plain", -1},
		{"?q=1", 0},
		{"/a/${b#c}/d", -1},
	} {
		if got := queryFragmentStart(c.in); got != c.want {
			t.Errorf("queryFragmentStart(%q) = %d, want %d", c.in, got, c.want)
		}
	}
	if got := cutQueryFragment("/a/#{b}/c?x=1"); got != "/a/#{b}/c" {
		t.Errorf("cutQueryFragment = %q", got)
	}
}

// E4 (12): the sink's base is a local name a keyed read fills (the shape of
// TestW13d_LocalNameFilledByAKeyedReadIsTheBaseOfTheWrapper) and the model writes the key as its
// placeholder: the record's name and kind are the sink's (asset_url, config), never a symbol.
func TestW13e_ModelsPlaceholderOfAKeyedReadStaysAConfigKey(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"lib/bw_scada/clients/http_bridge.ex": w13dExBridge, "lib/bw_scada/services/asset_lookup.ex": w13dExLookup})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("lib/bw_scada/services/asset_lookup.ex",
		Fact{Target: "${asset_url}/api/v1/assets/{asset_id}", Method: "GET", Line: 6}))
	w13dWantVia(t, w13cAt(t, s, "lib/bw_scada/services/asset_lookup.ex", 6), "asset_url|config|base|asset")
	// the name says it holds an address: the arrow to the system its words name stays (it was there
	// while the name was read as a symbol)
	if got := w13RowsTo(w13Rows(t, s), "CALLS_SERVICE", "service:external_system:demo:asset"); len(got) != 1 {
		t.Errorf("no arrow to asset: %+v", w13Rows(t, s))
	}
}

// E5 (13): a wrapper that indexes a table of `env ?? default` values by its parameter (the shape of
// part 1d), a caller the model states as calls_endpoint with the bare path: the record has the
// environment variable as via, exactly as the same caller stated as http_call.
func TestW13e_CallsEndpointClaimCoveringASinkTakesTheSinksAddress(t *testing.T) {
	const want = `{"code_path":"/api/v1/alerts/active","method":"GET","role":"call","v":1,"via":[{"callee":"alerts","kind":"env","name":"ALERTS_SERVICE_URL","part":"base"}]}`
	for _, kind := range []string{"http_call", "calls_endpoint"} {
		cfg := w13Cfg(t, map[string]string{"src/lib/serviceClient.ts": w13dTSClient, "src/svc/board.ts": w13dTSCaller})
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/svc/board.ts", []Fact{{Kind: kind, From: "Client", FromType: "provider", Target: "/api/v1/alerts/active", Method: "GET", Line: 4}}})
		if got := mustJSON(w13cAt(t, s, "src/svc/board.ts", 4)); got != want {
			t.Errorf("%s: record = %s\nwant %s", kind, got, want)
		}
		w13RefNode(t, s, "GET", "/api/v1/alerts/active", "ALERTS_SERVICE_URL")
	}
}

// E5 (14): a calls_endpoint claim at a line with no sink, and one whose sink has no base: the record
// and the edge are what they were (a path only, no via, the boundary endpoint without an addressee).
func TestW13e_CallsEndpointClaimWithNoSinkOrNoBaseIsUnchanged(t *testing.T) {
	const want = `{"code_path":"/api/v1/alerts/active","method":"GET","role":"call","v":1}`
	for name, src := range map[string]string{
		"no sink":      "export function board() {\n  const path = '/api/v1/alerts/active';\n  return path;\n}\n",
		"sink no base": "export async function board() {\n  return fetch('/api/v1/alerts/active');\n}\n",
	} {
		cfg := w13Cfg(t, map[string]string{"src/svc/board.ts": src})
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/svc/board.ts", []Fact{{Kind: "calls_endpoint", From: "Client", FromType: "provider", Target: "/api/v1/alerts/active", Method: "GET", Line: 2}}})
		rows := w13Rows(t, s)
		if name == "no sink" {
			// nothing sends the claimed path: the claim leaves no call, as before
			if len(rows) != 0 {
				t.Errorf("%s: rows = %+v, want none", name, rows)
			}
			continue
		}
		if len(rows) != 1 || rows[0].edgeType != "CALLS_ENDPOINT" || rows[0].to != "contract:endpoint:demo:get:/api/v1/alerts/active" || mustJSON(rows[0].addr()) != want {
			t.Errorf("%s: rows = %+v", name, rows)
		}
	}
}

// E3 (10b): the reference of a call whose path the source writes with #{name} has the parameter in
// its key, spelled as every other parameter.
func TestW13e_ReferenceKeySpellsAnInterpolatedParameterAsAParameter(t *testing.T) {
	if got, _ := referenceKey("demo", "GET", "/billing/api/v1/invoices/#{account_id}", "BW_BILLING_URL"); got != "contract:endpoint:demo:get-bw_billing_url:/billing/api/v1/invoices/:account_id" {
		t.Errorf("key = %s", got)
	}
}
