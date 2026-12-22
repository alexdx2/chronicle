package graph

import (
	"strings"
	"testing"
)

const configuredClient = "export function send(method: string, route: string) {\n const base = process.env.STOCK_URL\n return fetch(`${base}${route}`, {method})\n}\n"

func TestConfiguredWrapperKeepsExternalAndLocalRoutesSeparate(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"src/client.ts": configuredClient + "export function forward(verb: string, path: string) {\n return send(verb, path)\n}\n",
		"src/use.ts":    "import {forward} from './client'\nexport function run() {\n return forward('POST', '/v1/items')\n}\n",
	})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/client.ts", []Fact{}}, srcFacts{"src/use.ts", []Fact{{Kind: "calls_endpoint", FromType: "provider", Target: "/v1/items", Method: "POST", Line: 3}}},
		srcFacts{"src/items.controller.ts", []Fact{{Kind: "endpoint", Method: "POST", Target: "/v1/items", FromType: "controller"}}})
	own, _ := normalizeEndpointKey("demo", "POST", "/v1/items")
	if n, err := s.GetNodeByKey(own); err != nil || n.Status != "active" {
		t.Fatalf("local endpoint: %v %v", n, err)
	}
	ref := w13RefNode(t, s, "POST", "/v1/items", "STOCK_URL")
	rows := w13Rows(t, s)
	if len(w13RowsTo(rows, "CALLS_ENDPOINT", ref)) != 1 || len(w13RowsTo(rows, "CALLS_ENDPOINT", own)) != 0 {
		t.Fatalf("wrong destination: %+v", rows)
	}
}

func TestConfiguredWrapperOnlyFollowsBoundCalls(t *testing.T) {
	src := configuredClient + `function run() {
 send("GET", "/first"); send("POST", "/second")
 other.send("POST", "/unrelated")
 send(get, "/unknown")
}
function hidden(send: Function) {
 send("GET", "/shadow")
}
`
	_, sites := sitesOf(t, map[string]string{"client.ts": src}, "client.ts")
	got := siteLines(sites)
	for _, want := range []string{"GET STOCK_URL/first", "POST STOCK_URL/second"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, bad := range []string{"/unrelated", "/unknown", "/shadow"} {
		if strings.Contains(got, bad) {
			t.Errorf("spurious %s in %s", bad, got)
		}
	}
}

func TestConfiguredWrapperExplicitMethodWins(t *testing.T) {
	src := strings.Replace(configuredClient, "{method}", "{method, method: 'DELETE'}", 1) + "send('GET', '/items')\n"
	_, sites := sitesOf(t, map[string]string{"client.ts": src}, "client.ts")
	if got := siteLines(sites); !strings.Contains(got, "DELETE STOCK_URL/items") {
		t.Fatal(got)
	}
}

func TestConfiguredWrapperHostIsNotAPrefixOfTheLocalOwner(t *testing.T) {
	for _, tc := range []struct {
		host  string
		local bool
	}{{"stock", false}, {"stock-api", true}} {
		t.Run(tc.host, func(t *testing.T) {
			cfg := w13Cfg(t, map[string]string{"src/c.ts": configuredClient + "send('POST','/v1/items')\n"})
			cfg.Add("STOCK_URL", "http://"+tc.host, ".env")
			_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{}}, srcFacts{"stock-api/src/items.controller.ts", []Fact{{Kind: "endpoint", Method: "POST", Target: "/v1/items", FromType: "controller"}}})
			own, _ := normalizeEndpointKey("demo", "POST", "/v1/items")
			external, _ := referenceKey("demo", "POST", "/v1/items", "STOCK_URL")
			rows := w13Rows(t, s)
			if (len(w13RowsTo(rows, "CALLS_ENDPOINT", own)) > 0) != tc.local || (len(w13RowsTo(rows, "CALLS_ENDPOINT", external)) > 0) == tc.local {
				t.Fatalf("host %s: %+v", tc.host, rows)
			}
		})
	}
}

func TestConfiguredWrapperReceiver(t *testing.T) {
	src := "class Client {\n" + strings.TrimPrefix(configuredClient, "export function ") + `
 run() {
   this.send("GET", "/mine")
 }
}
class Other {
 run() {
   this.send("GET", "/theirs")
 }
}
`
	_, sites := sitesOf(t, map[string]string{"client.ts": src}, "client.ts")
	if got := siteLines(sites); !strings.Contains(got, "GET STOCK_URL/mine") || strings.Contains(got, "/theirs") {
		t.Fatal(got)
	}
}
