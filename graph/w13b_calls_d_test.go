package graph

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 1d: a base the call site does not write (a table the wrapper
// indexes by a word the caller passes, a local name a keyed read fills), and a
// reference node for every call that leaves the repository with a path.

const w13dTSClient = `export type ServiceName = "fares" | "ticketing" | "alerts";

const SERVICE_ENV_MAP: Record<ServiceName, string> = {
  fares: process.env.FARES_SERVICE_URL ?? "http://tw-fares:8083",
  alerts: process.env.ALERTS_SERVICE_URL ?? "http://tw-alerts:8090",
};

export async function callUpstream<T>(
  service: ServiceName,
  method: "GET" | "POST" | "PUT",
  path: string,
  payload?: unknown
): Promise<T> {
  const base = SERVICE_ENV_MAP[service];
  const res = await fetch(` + "`${base}${path}`" + `, { method });
  return (await res.json()) as T;
}
`

// w13dTSCaller calls the wrapper with a word at line 4 and another at line 8.
const w13dTSCaller = `import { callUpstream } from "../lib/serviceClient.js";

export async function board() {
  const a = await callUpstream<unknown[]>("alerts", "GET", "/api/v1/alerts/active");
  return a;
}

export async function quote() {
  return callUpstream("fares", "POST", "/api/v1/tariffs/quote");
}
`

func w13dCallerFacts(file string, calls ...Fact) srcFacts {
	for i := range calls {
		calls[i].Kind, calls[i].FromType = "http_call", "provider"
		if calls[i].From == "" {
			calls[i].From = "Client"
		}
	}
	return srcFacts{file, calls}
}

// w13dVia is the via list of a record as "name|kind|part|callee" strings.
func w13dVia(a map[string]any) []string {
	raw, _ := a["via"].([]any)
	var out []string
	for _, v := range raw {
		m := v.(map[string]any)
		out = append(out, fmt.Sprintf("%v|%v|%v|%v", m["name"], m["kind"], m["part"], m["callee"]))
	}
	return out
}

func w13dWantVia(t *testing.T, a map[string]any, want ...string) {
	t.Helper()
	if got := w13dVia(a); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("via = %v, want %v (record %v)", got, want, a)
	}
	for _, k := range []string{"host", "port", "base_path", "host_pattern"} {
		if _, has := a[k]; has {
			t.Errorf("record has %q = %v, want it absent (the default of a table is a binding's business)", k, a[k])
		}
	}
}

// K1 (1): a table of `env ?? default` values indexed by a parameter, the caller
// in another file passes a literal word: the record at the caller's line names
// the environment variable and the word, and says no host.
func TestW13d_TableIndexedByAParameterGivesTheNameOfTheCallersWord(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/lib/serviceClient.ts": w13dTSClient, "src/svc/board.ts": w13dTSCaller})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("src/svc/board.ts",
		Fact{Target: "alerts/api/v1/alerts/active", Method: "GET", Line: 4},
		Fact{Target: "fares/api/v1/tariffs/quote", Method: "POST", Line: 9}))
	a := w13cAt(t, s, "src/svc/board.ts", 4)
	w13dWantVia(t, a, "ALERTS_SERVICE_URL|env|base|alerts")
	if a["code_path"] != "/api/v1/alerts/active" {
		t.Errorf("code_path = %v", a["code_path"])
	}
	// K1 (6): the second caller reads its own word, never the first entry of the table
	w13dWantVia(t, w13cAt(t, s, "src/svc/board.ts", 9), "FARES_SERVICE_URL|env|base|fares")
}

const w13dPyClient = `import httpx
from bw_outage.config import OutageSettings


class InternalHttpClient:
    def __init__(self, settings: OutageSettings) -> None:
        self._targets = {
            "dispatch": settings.dispatch_base_url.rstrip("/"),
            "ops": settings.ops_alert_url.rstrip("/"),
        }

    async def request(self, service: str, method: str, path: str, payload: dict | None = None) -> dict:
        base = self._targets[service]
        async with httpx.AsyncClient(base_url=base, timeout=5.0) as client:
            resp = await client.request(method, path, json=payload)
            resp.raise_for_status()
            return resp.json()
`

const w13dPyCaller = `from bw_outage.clients.internal_http import InternalHttpClient


async def create_incident(http: InternalHttpClient, payload):
    await http.request("dispatch", "POST", "/api/v1/workorders", payload={"incidentId": 1})
    await http.request("ops", "POST", "/ops/v1/alerts/dispatch", payload={"incidentId": 1})
`

// K1 (2): the table's values are members of a settings object, the table is a
// field and the wrapper reads it through the field: via is the member.
func TestW13d_TableOfSettingsMembersIndexedThroughAField(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"bw_outage/clients/internal_http.py": w13dPyClient, "bw_outage/routes/incidents.py": w13dPyCaller})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("bw_outage/routes/incidents.py",
		Fact{Target: "/api/v1/workorders", Method: "POST", Line: 5},
		Fact{Target: "/ops/v1/alerts/dispatch", Method: "POST", Line: 6}))
	w13dWantVia(t, w13cAt(t, s, "bw_outage/routes/incidents.py", 5), "settings.dispatch_base_url|symbol|base|dispatch")
	w13dWantVia(t, w13cAt(t, s, "bw_outage/routes/incidents.py", 6), "settings.ops_alert_url|symbol|base|ops-alert")
}

const w13dRbClient = `# frozen_string_literal: true

require "faraday"
require "json"

module WrenHttp
  SERVICE_ENV_KEYS = {
    patients: ["PATIENTS_BASE_URL", "http://localhost:8081"],
    notifications: ["NOTIFICATIONS_BASE_URL", "http://localhost:8088"]
  }.freeze

  def self.base_url_for(service)
    env_key, fallback = SERVICE_ENV_KEYS.fetch(service)
    ENV.fetch(env_key, fallback).chomp("/")
  end

  def self.get(service, path)
    conn = Faraday.new(url: base_url_for(service))
    resp = conn.get(path)
    JSON.parse(resp.body)
  end
end
`

const w13dRbCaller = `require_relative "../../lib/wren_http"

class EligibilityApp
  def verify(patient_id)
    WrenHttp.get(:patients, "/clinical/v1/patients/#{patient_id}")
  end
end
`

// K1 (3): the table holds pairs (the name of an environment variable and a
// default); a function of the same file reads the pair and the variable.
func TestW13d_TableOfPairsReadByAFunctionOfTheFile(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"lib/wren_http.rb": w13dRbClient, "app/routes/eligibility_app.rb": w13dRbCaller})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("app/routes/eligibility_app.rb",
		Fact{Target: "/clinical/v1/patients/{patient_id}", Method: "GET", Line: 5}))
	w13dWantVia(t, w13cAt(t, s, "app/routes/eligibility_app.rb", 5), "PATIENTS_BASE_URL|env|base|patients")
}

const w13dTSClientOpaque = `const BASES: Record<string, string> = {
  alerts: lookupBase("alerts"),
  fares: process.env.FARES_SERVICE_URL ?? "http://tw-fares:8083",
};

export async function callUpstream(service: string, path: string) {
  const base = BASES[service];
  return fetch(` + "`${base}${path}`" + `);
}
`

const w13dTSCallerOpaque = `import { callUpstream } from "../lib/serviceClient.js";

export async function board() {
  return callUpstream("alerts", "/api/v1/alerts/active");
}

export async function quote() {
  return callUpstream("fares", "/api/v1/tariffs/quote");
}
`

// K1 (4): the table's value for the word cannot be read as a base, the caller's
// word is a literal: the record carries the word itself as a key.
func TestW13d_UnreadableTableValueGivesTheWordAsAKey(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/lib/serviceClient.ts": w13dTSClientOpaque, "src/svc/board.ts": w13dTSCallerOpaque})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("src/svc/board.ts",
		Fact{Target: "/api/v1/alerts/active", Method: "GET", Line: 4},
		Fact{Target: "/api/v1/tariffs/quote", Method: "POST", Line: 8}))
	w13dWantVia(t, w13cAt(t, s, "src/svc/board.ts", 4), "alerts|key|base|alerts")
	// a readable value of the same table is read as a base all the same
	w13dWantVia(t, w13cAt(t, s, "src/svc/board.ts", 8), "FARES_SERVICE_URL|env|base|fares")
}

const w13dTSCallerVariable = `import { callUpstream } from "../lib/serviceClient.js";

export async function board(which: string) {
  return callUpstream(which, "/api/v1/alerts/active");
}
`

// K1 (5): the caller passes a variable, not a literal word: nothing is recorded
// for the base (no via, no host), never the first entry of the table.
func TestW13d_CallerPassingAVariableRecordsNoBase(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/lib/serviceClient.ts": w13dTSClientOpaque, "src/svc/board.ts": w13dTSCallerVariable})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("src/svc/board.ts",
		Fact{Target: "/api/v1/alerts/active", Method: "GET", Line: 4}))
	// the call itself is kept (a row stands at the caller's line): absent is not zero
	w13WantKeys(t, w13cAt(t, s, "src/svc/board.ts", 4), "via", "host", "port", "base_path", "host_pattern")
}

const w13dExBridge = `defmodule BwScada.HttpBridge do
  def request(base_url, method, path, body \\ nil) do
    url = String.trim_trailing(base_url, "/") <> path
    opts = if body, do: [method: method, url: url, json: body], else: [method: method, url: url]
    Req.request(opts)
  end
end
`

const w13dExLookup = `defmodule BwScada.Services.AssetLookup do
  alias BwScada.HttpBridge

  def fetch_asset(asset_id) do
    base = Application.fetch_env!(:bw_scada_bridge, :asset_url)
    HttpBridge.request(base, :get, "/api/v1/assets/#{asset_id}")
  end
end
`

// K2 (7): a local name filled by a call whose arguments are literal words and
// whose last word ends in an address word, passed as the base of a pass-through
// wrapper: the record's via is the configuration key it reads.
func TestW13d_LocalNameFilledByAKeyedReadIsTheBaseOfTheWrapper(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"lib/bw_scada/clients/http_bridge.ex": w13dExBridge, "lib/bw_scada/services/asset_lookup.ex": w13dExLookup})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("lib/bw_scada/services/asset_lookup.ex",
		Fact{Target: "/api/v1/assets/{asset_id}", Method: "GET", Line: 6}))
	w13dWantVia(t, w13cAt(t, s, "lib/bw_scada/services/asset_lookup.ex", 6), "asset_url|config|base|asset")
}

// K2 (8): the same shape where the last word is not an address word: nothing
// is recorded for the base.
func TestW13d_KeyedReadOfANonAddressWordIsNoBase(t *testing.T) {
	src := strings.Replace(w13dExLookup, ":asset_url", ":timeout_ms", 1)
	cfg := w13Cfg(t, map[string]string{"lib/bw_scada/clients/http_bridge.ex": w13dExBridge, "lib/bw_scada/services/asset_lookup.ex": src})
	_, s, _ := resolveFiles(t, cfg, w13dCallerFacts("lib/bw_scada/services/asset_lookup.ex",
		Fact{Target: "/api/v1/assets/{asset_id}", Method: "GET", Line: 6}))
	w13WantKeys(t, w13cAt(t, s, "lib/bw_scada/services/asset_lookup.ex", 6), "via", "host", "port", "base_path", "host_pattern")
}

// K2 (9): the same call shape where no base is expected (the value is logged,
// assigned and unused): no call appears.
func TestW13d_KeyedReadWhereNoBaseIsExpectedMakesNoCall(t *testing.T) {
	src := `defmodule BwScada.Services.AssetNote do
  require Logger

  def note(asset_id) do
    base = Application.fetch_env!(:bw_scada_bridge, :asset_url)
    Logger.info(base)
    unused = Application.fetch_env!(:bw_scada_bridge, :meter_url)
    {asset_id, unused}
  end
end
`
	cfg := w13Cfg(t, map[string]string{"lib/bw_scada/services/asset_note.ex": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"lib/bw_scada/services/asset_note.ex", nil})
	if rows := w13Rows(t, s); len(rows) != 0 {
		t.Errorf("call rows = %+v, want none", rows)
	}
	if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 0 {
		t.Errorf("reference nodes = %v, want none", refs)
	}
}

// w13dResolveSeeded is resolveFiles with a seed of the store made before the
// facts are resolved (a node a deployment document of the repository declared).
func w13dResolveSeeded(t *testing.T, cfg *ConfigHosts, seed func(*store.Store), files ...srcFacts) (*Graph, *store.Store) {
	t.Helper()
	g, s := newTwinGraph(t)
	if cfg != nil {
		g.SetConfigHosts("demo", cfg)
	}
	seed(s)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	for _, f := range files {
		b, _ := json.Marshal(f.facts)
		if _, err := g.SaveFileExtraction(revID, "demo", f.path, "extracted", "", string(b), ""); err != nil {
			t.Fatalf("SaveFileExtraction: %v", err)
		}
	}
	if _, err := g.ResolveExtractions("demo", revID); err != nil {
		t.Fatalf("ResolveExtractions: %v", err)
	}
	return g, s
}

// w13dServiceNode makes a service node of the domain with a status and a DNS alias.
func w13dServiceNode(status, name string) func(*store.Store) {
	return func(s *store.Store) {
		id, err := s.UpsertNode(store.NodeRow{NodeKey: "service:service:demo:" + name, Layer: "service", NodeType: "service",
			DomainKey: "demo", Name: name, Status: status, Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}"})
		if err != nil {
			panic(err)
		}
		if _, err := s.AddAlias(store.AliasRow{NodeID: id, Alias: name, AliasKind: "dns", Confidence: 0.9}); err != nil {
			panic(err)
		}
	}
}

const w13dBillingCall = "export async function f() {\n  return fetch('http://billing:8080/api/v1/invoices');\n}\n"

func w13dBillingFacts() srcFacts {
	return srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://billing:8080/api/v1/invoices", Method: "GET", Line: 2}}}
}

// K3a (10): a call to a host that is a placeholder service of the domain (status
// external, a service another repository runs): the reference node, the
// CALLS_ENDPOINT edge whose row is the call's own with the record, and the
// CALLS_SERVICE edge still there.
func TestW13d_CallToAPlaceholderServiceHasItsReference(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/c.ts": w13dBillingCall})
	_, s := w13dResolveSeeded(t, cfg, w13dServiceNode("external", "billing"), w13dBillingFacts())
	rows := w13Rows(t, s)
	svc := w13RowsTo(rows, "CALLS_SERVICE", "service:service:demo:billing")
	if len(svc) != 1 {
		t.Fatalf("the arrow to the placeholder service is gone: %+v", rows)
	}
	key := w13RefNode(t, s, "GET", "/api/v1/invoices", "billing")
	if m := w13RefMeta(t, s, key); m["addressee"] != "billing" {
		t.Errorf("metadata = %v", m)
	}
	ref := w13RowsTo(rows, "CALLS_ENDPOINT", key)
	if len(ref) != 1 {
		t.Fatalf("rows on the reference = %+v", rows)
	}
	if got, want := mustJSON(ref[0].addr()), mustJSON(svc[0].addr()); got != want {
		t.Errorf("the reference's row carries %s, the arrow's %s", got, want)
	}
	if ref[0].file != "src/c.ts" || ref[0].line != 2 {
		t.Errorf("row stands at %s:%d, want the call's own", ref[0].file, ref[0].line)
	}
}

// K3b (11): a host written in full under an internal suffix of the lexicon is
// the fleet's own cluster, whatever its dots say: reference node, addressee the
// host. A vendor's host is no contract of the fleet: no reference.
func TestW13d_HostUnderAnInternalSuffixHasAReferenceAVendorsHostHasNot(t *testing.T) {
	src := "export async function f() {\n  await fetch('http://orders.shop.svc.cluster.local:8080/api/v1/orders');\n  return fetch('https://api.vendor.example/v1/charge');\n}\n"
	cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "http://orders.shop.svc.cluster.local:8080/api/v1/orders", Method: "GET", Line: 2},
		{Kind: "http_call", From: "Client", FromType: "provider", Target: "https://api.vendor.example/v1/charge", Method: "POST", Line: 3},
	}})
	key := w13RefNode(t, s, "GET", "/api/v1/orders", "orders.shop.svc.cluster.local")
	if m := w13RefMeta(t, s, key); m["addressee"] != "orders.shop.svc.cluster.local" {
		t.Errorf("metadata = %v", m)
	}
	rows := w13Rows(t, s)
	if got := w13RowsTo(rows, "CALLS_ENDPOINT", key); len(got) != 1 || got[0].addr()["host"] != "orders.shop.svc.cluster.local" {
		t.Errorf("rows on the reference = %+v", got)
	}
	if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 1 {
		t.Errorf("reference nodes = %v, want the cluster host's only (a vendor's path is no contract of the fleet)", refs)
	}
}

// K3 (12): a call into a service the repository runs itself (status active)
// lands on the own endpoint, no reference.
func TestW13d_CallIntoAnOwnServiceKeepsTheOwnEndpointAndMintsNoReference(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/c.ts": w13dBillingCall})
	// an active service of that name: the one the repository runs
	_, s2 := w13dResolveSeeded(t, cfg, w13dServiceNode("active", "billing"), w13dBillingFacts(),
		srcFacts{"src/billing.controller.ts", []Fact{{Kind: "endpoint", Method: "GET", Target: "/api/v1/invoices", FromType: "controller", From: "BillingController"}}})
	if refs := w13ActiveRefs(t, s2, "demo"); len(refs) != 0 {
		t.Errorf("reference nodes = %v, want none for a service the repository runs", refs)
	}
	own, _ := normalizeEndpointKey("demo", "GET", "/api/v1/invoices")
	if n, err := s2.GetNodeByKey(own); err != nil || n.Status != "active" {
		t.Fatalf("own endpoint = %+v (%v)", n, err)
	}
	if got := w13RowsTo(w13Rows(t, s2), "CALLS_ENDPOINT", own); len(got) != 1 {
		t.Errorf("rows on the own endpoint = %+v", w13Rows(t, s2))
	}
}
