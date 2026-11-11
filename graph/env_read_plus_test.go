package graph

import (
	"strings"
	"testing"
)

// A path concatenated to an env read is not glue, with or without spaces
// around the `+`, and an expression wrapped onto the next line reads as the
// variable it starts with.
var envReadUnspacedAndWrapped = []string{
	"process.env.API_URL+'/v1'",
	"process.env.API_URL +'/v1'",
	"process.env.API_URL+ '/v1'",
	"process.env.API_URL!+'/v1'",
	"process.env.API_URL+\"/v1\"",
	"process.env.API_URL+`/v1`",
	"process.env.API_URL\n  ?? 'http://localhost'",
	"process.env.API_URL\n  || 'http://localhost'",
	"process.env.API_URL\n  .replace(/\\/$/, '')",
	"process.env.API_URL\r\n\t.trim()",
	"process.env.API_URL\n  + '/v1'",
	"process.env.API_URL\n  as string",
}

func TestClassifyCallBase_UnspacedPlusAndWrappedTail(t *testing.T) {
	for _, in := range envReadUnspacedAndWrapped {
		if kind, key := ClassifyCallBase(in); kind != SymEnv || key != "API_URL" {
			t.Errorf("%q -> %v %q, want env API_URL", in, kind, key)
		}
	}
	// a suffix concatenated to the read extends the host, spaces or not
	for _, in := range []string{"process.env.API_URL+'-v2'", "process.env.API_URL+'.acme.com'"} {
		if kind, key := ClassifyCallBase(in); kind == SymEnv || kind == SymConfig {
			t.Errorf("%q -> %v %q, want no symbol: the text extends the host", in, kind, key)
		}
	}
}

func TestCallAddress_UnspacedPlusKeepsThePath(t *testing.T) {
	for target, wantPath := range map[string]string{
		"process.env.ORDERS_URL+'/items'":                 "/items",
		"process.env.ORDERS_URL +'/items'":                "/items",
		"process.env.ORDERS_URL+ '/items?x=1'":            "/items?x=1",
		"process.env.ORDERS_URL!+'/items'":                "/items",
		"String(process.env.ORDERS_URL)+'/items'":         "/items",
		"process.env.ORDERS_URL\n  ?? 'http://localhost'": "",
		"process.env.ORDERS_URL\n  .replace(/\\/$/, '')":  "",
		"process.env.ORDERS_URL\n  .trim() + '/items'":    "/items",
	} {
		a := callAddressOf(target)
		if a.env != "ORDERS_URL" || a.template || a.bad != "" || a.path != wantPath {
			t.Errorf("%q -> env %q path %q template %v bad %q; want ORDERS_URL, path %q", target, a.env, a.path, a.template, a.bad, wantPath)
		}
	}
}

func TestResolve_UnspacedPlusAndWrappedTailKeepTheHost(t *testing.T) {
	for _, target := range []string{
		"process.env.ORDERS_URL+'/items'",
		"process.env.ORDERS_URL +'/items'",
		"process.env.ORDERS_URL+ '/items'",
		"process.env.ORDERS_URL\n  ?? 'http://localhost'",
		"process.env.ORDERS_URL\n  .replace(/\\/$/, '')",
	} {
		for _, withConfig := range []bool{true, false} {
			want, label := "orders", "config unknown"
			if withConfig {
				want, label = "order-engine", "config known"
			}
			t.Run(target+"/"+label, func(t *testing.T) {
				got := probeCall(t, target, "await fetch("+target+")\n", withConfig, nil)
				if strings.Join(got.externals, ",") != want || len(got.calls) != 1 {
					t.Errorf("%q: externals %v, calls %v; want one node %q with one arrow", target, got.externals, got.calls, want)
				}
			})
		}
	}
}

// The arrow of a client built from a concatenated config value.
func TestConfigUse_UnspacedPlusCallsTheConfiguredService(t *testing.T) {
	for _, symbol := range []string{"process.env.API_URL+'/v1'", "process.env.API_URL\n  ?? 'http://localhost'", "process.env.API_URL\n  .replace(/\\/$/, '')"} {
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
