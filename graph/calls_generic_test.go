package graph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A route registration on a router whose name holds a client word is a registration: a verb call
// with a path and a function value (a lambda, a function literal, a function the repository
// declares) is never a request, and a router the repository builds is not a client.
func TestCallSites_RegistrationsAreNotRequests(t *testing.T) {
	cases := []struct {
		name, file, src string
	}{
		{"express router named api, lambda handler", "a.ts", "import express from 'express'\nconst api = express.Router()\napi.get('/users/:id', (req, res) => res.end())\n"},
		{"express router named api, declared handler", "a.ts", "import express from 'express'\nconst api = express.Router()\nfunction list(req, res) {}\napi.post('/orders', list)\n"},
		{"hono app named apiApp", "a.ts", "import { Hono } from 'hono'\nconst apiApp = new Hono()\napiApp.get('/health', c => c.text('ok'))\n"},
		{"fastapi decorator on api_router", "a.py", "from fastapi import APIRouter\napi_router = APIRouter()\n\n@api_router.get('/items/{id}')\ndef item(id):\n    return id\n"},
		{"gin group named apiGroup, function handler", "a.go", "package s\n\nfunc ping(c *gin.Context) {}\n\nfunc routes(r *gin.Engine) {\n\tapiGroup := r.Group(\"/api\")\n\tapiGroup.GET(\"/ping\", ping)\n}\n"},
		{"function literal handler", "a.go", "package s\n\nfunc routes(httpMux *Mux) {\n\thttpMux.GET(\"/ping\", func(c *Ctx) {})\n}\n"},
	}
	for _, c := range cases {
		_, sites := sitesOf(t, map[string]string{c.file: c.src}, c.file)
		if len(sites) != 0 {
			t.Errorf("%s: read as a request: %s", c.name, siteLines(sites))
		}
	}
	// what is still a request: the same words on a client
	_, sites := sitesOf(t, map[string]string{"a.ts": "import axios from 'axios'\nconst api = axios.create({ baseURL: 'https://x.acme.io' })\nexport const f = () => api.get('/users/1')\n"}, "a.ts")
	if len(sites) != 1 {
		t.Errorf("a request through a client named api: %s", siteLines(sites))
	}
	_, sites = sitesOf(t, map[string]string{"a.ts": "import http from 'http'\nhttp.get('https://x.acme.io/y', (res) => res.resume())\n"}, "a.ts")
	if len(sites) != 1 {
		t.Errorf("a request with a response callback: %s", siteLines(sites))
	}
}

// The words of a receiver's name are whole words: `restaurant` is no `rest`, `capital` is no `api`.
func TestClientReceiverMatchesWholeWords(t *testing.T) {
	g := &Graph{}
	for name, want := range map[string]bool{
		"client": true, "httpClient": true, "api_client": true, "restTemplate": true, "this.client": true, "okHttp": true, "HTTPClient": true,
		"restaurant": false, "capital": false, "therapist": false, "grapheme": false, "apiRouter": true,
	} {
		parts := strings.Split(name, ".")
		c := lexis.Call{Callee: append(parts, "get")}
		if got := g.clientReceiver(c); got != want {
			t.Errorf("clientReceiver(%s) = %v, want %v", name, got, want)
		}
	}
}

// Five hundred files call one request wrapper: every call is a call. (The index kept 24 callers.)
func TestCallSites_WrapperKeepsEveryCaller(t *testing.T) {
	files := map[string]string{
		"src/http.ts": "export async function apiFetch(base: string, path: string) {\n  return fetch(`${base}${path}`);\n}\n",
	}
	n := 500
	for i := 0; i < n; i++ {
		files[fmt.Sprintf("src/c%d.ts", i)] = fmt.Sprintf("import { apiFetch } from './http';\nexport const q = (id: string) => apiFetch(process.env.API_URL, `/v1/things%d/${id}`);\n", i)
	}
	g, _ := sitesOf(t, files, "src/c0.ts")
	found := 0
	for i := 0; i < n; i++ {
		if len(g.allSites(fmt.Sprintf("src/c%d.ts", i))) == 1 {
			found++
		}
	}
	if found != n {
		t.Errorf("%d of %d callers have a call site", found, n)
	}
	if got := g.allSites("src/http.ts"); len(got) != 0 {
		t.Errorf("the wrapper's own sink is no call when its callers are: %s", siteLines(got))
	}
}

// Past the safety bound a caller is not lost silently: each one gets a ledger row and the wrapper's own
// sink stays a call (nothing says the callers cover it).
func TestCallSites_CappedCallersAreInTheLedger(t *testing.T) {
	files := map[string]string{
		"src/http.ts": "export async function apiFetch(base: string, path: string) {\n  return fetch(`${base}${path}`);\n}\n",
		"src/a.ts":    "import { apiFetch } from './http';\nexport const a = () => apiFetch('https://x.acme.io', '/v1/a');\n",
	}
	g, _ := sitesOf(t, files, "src/a.ts")
	g.ledger = NewLedger()
	g.siteDone = false
	g.derived = nil
	g.resolver().Index.CappedCalls = map[string][]CodeCall{"apiFetch": {{File: "src/late1.ts", Line: 2}, {File: "src/late2.ts", Line: 5}}}
	g.buildSummarySites()
	rows := 0
	for _, d := range g.ledger.Rows() {
		if d.Code == CodeSummaryCapped {
			rows++
		}
	}
	if rows != 2 {
		t.Errorf("%d ledger rows for the 2 capped callers", rows)
	}
	if got := g.allSites("src/http.ts"); len(got) != 1 {
		t.Errorf("a truncated caller list must keep the wrapper's own sink: %s", siteLines(got))
	}
}

// A base declared as a field of the type that sends (whatever modifier the language writes before
// it) is the base of the type's own `this.get(...)` calls.
func TestCallSites_FieldBaseOfTheEnclosingType(t *testing.T) {
	src := "export class WarehouseAPI extends Source {\n  override baseURL = process.env.WAREHOUSE_HTTP_URL ?? 'http://localhost:8090';\n\n  getStock(sku: string) {\n    return this.get<Stock>(`v1/stock/${encodeURIComponent(sku)}`);\n  }\n}\n"
	_, sites := sitesOf(t, map[string]string{"a.ts": src}, "a.ts")
	if got := siteLines(sites); got != "5 GET WAREHOUSE_HTTP_URL/v1/stock/{sku}" {
		t.Errorf("sites = %q", got)
	}
}
