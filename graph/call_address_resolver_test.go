package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// callProbe resolves one http_call of one file and reports what it made.
type callProbeResult struct {
	externals []string // names of active external systems
	calls     []string // to-keys of active CALLS_SERVICE edges
	endpoints []string // keys of active endpoint nodes
}

func probeCall(t *testing.T, target, source string, withConfig bool, setup func(e *blobEnv, c *ConfigHosts)) callProbeResult {
	t.Helper()
	e := newBlobEnv(t)
	c := &ConfigHosts{Root: e.root}
	if withConfig {
		e.checkout(t, ".env", "BILLING_HOST=http://ledger:4000\nORDERS_URL=http://order-engine:8080\nTOM_API_URL=http://tom-api:3001\n")
		c.Add("BILLING_HOST", "http://ledger:4000", ".env")
		c.Add("ORDERS_URL", "http://order-engine:8080", ".env")
		c.Add("TOM_API_URL", "http://tom-api:3001", ".env")
	}
	if setup != nil {
		setup(e, c)
	}
	e.g.SetConfigHosts("testapp", c)
	blob := e.checkout(t, "src/client.ts", source)
	r := e.rev(t)
	fact, _ := json.Marshal([]map[string]string{{"kind": "http_call", "method": "GET", "target": target}})
	e.read(t, r, "src/client.ts", blob, string(fact))
	e.resolve(t, r)
	var res callProbeResult
	res.externals, res.calls = e.externalsAndCalls(t)
	nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "testapp", NodeType: "endpoint"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Status == "active" || n.Status == "external" {
			res.endpoints = append(res.endpoints, n.NodeKey)
		}
	}
	sort.Strings(res.endpoints)
	return res
}

// One reading of a call address, whoever asks: the config classifier, the
// network-peer gate, the node name, the path and the external-host test.
func TestResolve_OneReadingOfACallAddress(t *testing.T) {
	const src = "const BILLING_HOST = process.env.BILLING_HOST, ORDERS_URL = process.env.ORDERS_URL\n" +
		"await fetch(`${BILLING_HOST}/invoices`)\nawait fetch(ORDERS_URL + '/items')\nawait fetch(base + '/x')\n"
	cases := []struct {
		name, target   string
		known, unknown string // the one external system; "" = no node and no arrow
	}{
		// 1. a variable with something glued to it is a template, value or no value
		{"variable then a domain", "process.env.ORDERS_URL.acme.com/x", "", ""},
		{"variable then a suffix", "process.env.ORDERS_URL-v2/x", "", ""},
		{"two variables", "${process.env.ORDERS_URL}${process.env.PATH_X}", "", ""},
		{"two variables, plain", "${ORDERS_URL}${PATH_X}", "", ""},
		// 2. one variable is the whole host: the value wins when there is one
		{"whole base", "${BILLING_HOST}/invoices", "ledger", "billing"},
		{"scheme and port around it", "http://${BILLING_HOST}:8080/invoices", "ledger", "billing"},
		{"port after it", "${ORDERS_URL}:8080/items", "order-engine", "orders"},
		{"scheme before it", "http://${ORDERS_URL}/items", "order-engine", "orders"},
		{"concatenation", `"http://" + process.env.BILLING_HOST + ":8080/invoices"`, "ledger", "billing"},
		{"indexer with a port", `os.environ["ORDERS_URL"]:8080/items`, "order-engine", "orders"},
		{"getter", `os.getenv("ORDERS_URL")/items`, "order-engine", "orders"},
		{"bare", "BILLING_HOST/invoices", "ledger", "billing"},
		{"port variable", "http://${BILLING_HOST}:${BILLING_PORT}/invoices", "ledger", "billing"},
		{"websocket scheme", "ws://${ORDERS_URL}/items", "order-engine", "orders"},
		// 4. IPv6 without a scheme
		{"ipv6 with a port", "[::1]:8080", "::1", "::1"},
		{"ipv6 with a port and a path", "[::1]:8080/x", "::1", "::1"},
	}
	for _, c := range cases {
		for _, withConfig := range []bool{true, false} {
			want, label := c.unknown, "config unknown"
			if withConfig {
				want, label = c.known, "config known"
			}
			t.Run(c.name+"/"+label, func(t *testing.T) {
				got := probeCall(t, c.target, src+"await fetch(`"+c.target+"`)\n", withConfig, nil)
				if want == "" {
					if len(got.externals) != 0 || len(got.calls) != 0 {
						t.Errorf("%q: externals %v, calls %v; want none", c.target, got.externals, got.calls)
					}
					return
				}
				if strings.Join(got.externals, ",") != want || len(got.calls) != 1 {
					t.Errorf("%q: externals %v, calls %v; want one node %q with one arrow", c.target, got.externals, got.calls, want)
				}
			})
		}
	}
}

// A variable whose value is a bare host name wins too when that host is a
// declared service: the call lands on the service.
func TestResolve_HostOnlyConfigValueNamesAService(t *testing.T) {
	for _, target := range []string{"${BILLING_HOST}/invoices", "http://${BILLING_HOST}:8080/invoices", "process.env.BILLING_HOST/invoices"} {
		t.Run(target, func(t *testing.T) {
			got := probeCall(t, target, "await fetch(`http://${process.env.BILLING_HOST}:8080/invoices`)\n", false, func(e *blobEnv, c *ConfigHosts) {
				if _, err := e.s.UpsertNode(store.NodeRow{
					NodeKey: "service:service:testapp:ledger", Layer: "service", NodeType: "service",
					DomainKey: "testapp", Name: "ledger", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
				}); err != nil {
					t.Fatal(err)
				}
				e.checkout(t, ".env", "BILLING_HOST=ledger\nLOG_LEVEL=debug\n")
				c.Add("BILLING_HOST", "ledger", ".env")
				c.Add("LOG_LEVEL", "debug", ".env")
			})
			if len(got.externals) != 0 || len(got.calls) != 1 || got.calls[0] != "service:service:testapp:ledger" {
				t.Errorf("externals %v, calls %v; want one arrow to the service ledger", got.externals, got.calls)
			}
		})
	}
	// The value is a host nobody declared: the variable is named from its stem, as without a value.
	got := probeCall(t, "${BILLING_HOST}/invoices", "await fetch(`${process.env.BILLING_HOST}/invoices`)\n", false, func(e *blobEnv, c *ConfigHosts) {
		c.Add("BILLING_HOST", "ledger", ".env")
	})
	if strings.Join(got.externals, ",") != "billing" {
		t.Errorf("undeclared host value: externals %v, want billing", got.externals)
	}
}

// 3 and 5: the scheme is read once, in any case, with or without userinfo.
func TestResolve_SchemeAndUserinfoDoNotChangeTheAnswer(t *testing.T) {
	const src = "await call('/pkg.Svc/Do')\nawait fetch('https://api.acme.com:8443/x')\nconst s = new WebSocket('wss://stream.acme.io/feed')\nawait fetch('http://billing:9090/x')\n"
	lower := probeCall(t, "grpc://billing:9090/pkg.Svc/Do", src, false, nil)
	upper := probeCall(t, "GRPC://billing:9090/pkg.Svc/Do", src, false, nil)
	if strings.Join(lower.endpoints, ",") != strings.Join(upper.endpoints, ",") || len(lower.endpoints) != 1 || !strings.Contains(lower.endpoints[0], ":grpc-billing:") {
		t.Errorf("grpc endpoints: lower %v, upper %v; want the same one grpc-keyed endpoint", lower.endpoints, upper.endpoints)
	}
	if strings.Join(upper.externals, ",") != "billing" {
		t.Errorf("GRPC:// externals = %v, want billing", upper.externals)
	}

	plain := probeCall(t, "https://api.acme.com:8443/x", src, false, nil)
	withUser := probeCall(t, "https://user:pass@api.acme.com:8443/x", src, false, nil)
	for label, got := range map[string]callProbeResult{"plain": plain, "userinfo": withUser} {
		if strings.Join(got.externals, ",") != "api.acme.com" || len(got.endpoints) != 0 {
			t.Errorf("%s: externals %v, endpoints %v; want api.acme.com and no endpoint of a third party", label, got.externals, got.endpoints)
		}
	}
	ws := probeCall(t, "wss://stream.acme.io/feed", src, false, nil)
	if strings.Join(ws.externals, ",") != "stream.acme.io" || len(ws.endpoints) != 0 {
		t.Errorf("wss: externals %v, endpoints %v; want stream.acme.io and no endpoint", ws.externals, ws.endpoints)
	}
	// An internal-shaped host keeps its boundary endpoint whatever the scheme's case.
	in := probeCall(t, "HTTP://billing:9090/x", src, false, nil)
	if len(in.endpoints) != 1 {
		t.Errorf("HTTP://billing:9090/x: endpoints %v, want the boundary endpoint", in.endpoints)
	}
}

// After ONE env read, an expression tail that does not extend the host — a
// non-null assertion, a type assertion, a default, a method call or property
// access, a wrapping call, a concatenated path — leaves the read the whole
// host. Only text that extends the host makes a template.
func TestResolve_ExpressionTailAfterOneEnvReadKeepsTheHost(t *testing.T) {
	const src = "const u = process.env.ORDERS_URL\nawait fetch(u + '/items')\n"
	cases := []struct {
		name, target   string
		known, unknown string
	}{
		{"non-null assertion", "process.env.ORDERS_URL!/items", "order-engine", "orders"},
		{"non-null assertion, concatenated", "process.env.ORDERS_URL! + '/items'", "order-engine", "orders"},
		{"default with ||", "process.env.ORDERS_URL || 'http://localhost:3000'", "order-engine", "orders"},
		{"default with ??", "process.env.ORDERS_URL ?? 'http://localhost:3000'", "order-engine", "orders"},
		{"default in a template", "${process.env.ORDERS_URL || 'http://localhost:3000'}/items", "order-engine", "orders"},
		{"default in parentheses", "(process.env.ORDERS_URL || 'http://localhost:3000') + '/items'", "order-engine", "orders"},
		{"python default", `os.environ["ORDERS_URL"] or "http://localhost"`, "order-engine", "orders"},
		{"python conditional", `os.environ["ORDERS_URL"] if USE_REMOTE else "http://localhost"`, "order-engine", "orders"},
		{"method call then a path", `process.env.ORDERS_URL.replace(/\/$/, '') + '/items'`, "order-engine", "orders"},
		{"trim then a path", "process.env.ORDERS_URL.trim()/items", "order-engine", "orders"},
		{"toString", "process.env.ORDERS_URL.toString() + '/items'", "order-engine", "orders"},
		{"type assertion", "process.env.ORDERS_URL as string", "order-engine", "orders"},
		{"type assertion twice then a path", "(process.env.ORDERS_URL as unknown as string) + '/items'", "order-engine", "orders"},
		{"satisfies", "process.env.ORDERS_URL satisfies string", "order-engine", "orders"},
		{"String()", "String(process.env.ORDERS_URL) + '/items'", "order-engine", "orders"},
		{"new URL().origin", "new URL(process.env.ORDERS_URL).origin + '/items'", "order-engine", "orders"},
		{"property access", "process.env.ORDERS_URL.length", "order-engine", "orders"},
		{"template with a path", "`${process.env.ORDERS_URL}/items`", "order-engine", "orders"},
		{"template, assertion inside", "`${process.env.ORDERS_URL!}/items`", "order-engine", "orders"},
		// what extends the host is still a template, value or no value
		{"variable then a domain", "process.env.ORDERS_URL.acme.com/x", "", ""},
		{"asserted variable then a domain", "process.env.ORDERS_URL!.acme.com/x", "", ""},
		{"variable then a suffix", "process.env.ORDERS_URL-v2/x", "", ""},
		{"braced variable then a suffix", "${ORDERS_URL}-v2/x", "", ""},
		{"two variables", "${process.env.ORDERS_URL}${process.env.PATH_X}", "", ""},
		{"two variables, plain", "${ORDERS_URL}${PATH_X}", "", ""},
		{"tenant subdomain", "https://${ORDERS_URL}.acme.com/x", "", ""},
		{"internal suffix", "http://${ORDERS_URL}.internal/x", "", ""},
	}
	for _, c := range cases {
		for _, withConfig := range []bool{true, false} {
			want, label := c.unknown, "config unknown"
			if withConfig {
				want, label = c.known, "config known"
			}
			t.Run(c.name+"/"+label, func(t *testing.T) {
				got := probeCall(t, c.target, src+"await fetch("+c.target+")\n", withConfig, nil)
				if want == "" {
					if len(got.externals) != 0 || len(got.calls) != 0 {
						t.Errorf("%q: externals %v, calls %v; want none", c.target, got.externals, got.calls)
					}
					return
				}
				if strings.Join(got.externals, ",") != want || len(got.calls) != 1 {
					t.Errorf("%q: externals %v, calls %v; want one node %q with one arrow", c.target, got.externals, got.calls, want)
				}
			})
		}
	}
}

// The path written after the tail is the path of the call.
func TestCallAddress_TailKeepsThePath(t *testing.T) {
	for target, wantPath := range map[string]string{
		"process.env.ORDERS_URL!/items":                              "/items",
		`process.env.ORDERS_URL.replace(/\/$/, '') + '/items'`:       "/items",
		"process.env.ORDERS_URL.trim()/items":                        "/items",
		"(process.env.ORDERS_URL as unknown as string) + '/items'":   "/items",
		"new URL(process.env.ORDERS_URL).origin + '/items?x=1'":      "/items?x=1",
		"${process.env.ORDERS_URL ?? 'http://localhost:3000'}/items": "/items",
		"process.env.ORDERS_URL || 'http://localhost:3000'":          "",
		"${ORDERS_URL}:8080/items":                                   "/items",
	} {
		a := callAddressOf(target)
		if a.env != "ORDERS_URL" || a.template || a.bad != "" || a.path != wantPath {
			t.Errorf("%q -> env %q path %q template %v bad %q; want ORDERS_URL, path %q", target, a.env, a.path, a.template, a.bad, wantPath)
		}
	}
}

// The config-use pass hands ClassifyCallBase the source expression. A keyword
// or operator after the read is not glue; text that extends the host is.
func TestClassifyCallBase_TailAfterAnEnvRead(t *testing.T) {
	for _, in := range []string{
		"process.env.API_URL as unknown as string",
		"process.env.API_URL as string",
		"process.env.API_URL satisfies string",
		"process.env.API_URL!",
		"process.env.API_URL || 'http://localhost'",
		"process.env.API_URL ?? ''",
		`os.environ["API_URL"] or "http://localhost"`,
		`os.environ.get("API_URL") or "http://localhost"`,
		`os.environ["API_URL"] if USE_REMOTE else "http://localhost"`,
		`"http://localhost" if DEBUG else os.environ["API_URL"]`,
		`ENV["API_URL"] or "http://localhost"`,
		`Environment.GetEnvironmentVariable("API_URL") ?? "http://localhost"`,
		"process.env.API_URL.length",
		"process.env.API_URL.replace(/\\/$/, '')",
		"process.env.API_URL.trim()",
		"process.env.API_URL.toString()",
		"String(process.env.API_URL)",
		"new URL(process.env.API_URL).origin",
		"new URL(process.env.API_URL!).origin",
		"'API_URL' in process.env ? process.env.API_URL : ''",
		"process.env.API_URL instanceof URL",
		"process.env.API_URL in allowed",
		"process.env.API_URL + '/v1'",
		"`${process.env.API_URL}/v1`",
	} {
		if kind, key := ClassifyCallBase(in); kind != SymEnv || key != "API_URL" {
			t.Errorf("%s -> %v %q, want env API_URL", in, kind, key)
		}
	}
	for _, in := range []string{
		"process.env.API_URL.acme.com",
		"process.env.API_URL-v2",
		"`${process.env.API_URL}${process.env.PATH_X}`",
		"`${process.env.API_URL}-v2`",
		"`https://${process.env.API_URL}.acme.com`",
	} {
		if kind, key := ClassifyCallBase(in); kind == SymEnv || kind == SymConfig {
			t.Errorf("%s -> %v %q, want no symbol: the text extends the host", in, kind, key)
		}
	}
}

// A client built from a config value written with a type assertion calls the
// configured service.
func TestConfigUse_TypeAssertedEnvReadCallsTheConfiguredService(t *testing.T) {
	for _, symbol := range []string{"process.env.API_URL as unknown as string", "process.env.API_URL satisfies string"} {
		t.Run(symbol, func(t *testing.T) {
			cfg := &ConfigHosts{}
			cfg.Add("API_URL", "http://api-gateway:8080", "web/.env")
			cfg.AddUse(ConfigUse{File: "web/src/api.ts", Line: 2, Text: "apiUrl", Callee: "axios.create", Symbol: symbol})
			_, s, _ := resolveFiles(t, cfg, srcFacts{"web/src/api.ts", []Fact{}})
			got := activeEdgesOf(t, s, "CALLS_SERVICE")
			if len(got) != 1 || !strings.HasSuffix(got[0], "-> service:external_system:demo:api-gateway") {
				t.Fatalf("CALLS_SERVICE = %v, want one arrow to api-gateway", got)
			}
		})
	}
}
