package graph

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// sitesOf reads the request sinks of the files the way a resolve does: the code
// index of all of them, the lexicon, no model.
func sitesOf(t *testing.T, files map[string]string, file string) (*Graph, []*CallSite) {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx := &CodeIndex{}
	types := NewIndexTypes()
	for p, body := range files {
		idx.AddFile(lexis.Scan(p, []byte(body), nil), types)
	}
	idx.Finish(types)
	g := &Graph{}
	g.domainConfig = &ConfigHosts{Root: dir, Code: idx}
	g.coveredSet = map[string]bool{}
	for p := range files {
		g.coveredSet[p] = true
	}
	return g, g.allSites(file)
}

func siteLines(sites []*CallSite) string {
	var out []string
	for _, s := range sites {
		out = append(out, fmt.Sprintf("%d %s %s", s.Line, s.Method, s.Target()))
	}
	sort.Strings(out)
	return strings.Join(out, " | ")
}

// One fixture per sink style per language family: the line of the code that
// sends, its verb, the address as the code spells it.
func TestCallSites_SinkStyles(t *testing.T) {
	cases := []struct {
		name  string
		file  string
		src   string
		files map[string]string
		want  []string // "line METHOD target"
	}{
		{name: "fetch template (TS)", file: "a.ts", src: "export async function q(id: string) {\n  return fetch(`https://pricing.acme.io/v1/quotes/${encodeURIComponent(id)}`);\n}\n",
			want: []string{"2 GET https://pricing.acme.io/v1/quotes/{id}"}},
		{name: "fetch with options method (TS)", file: "a.ts", src: "export const make = () =>\n  fetch('https://x.acme.io/v1/items', { method: 'POST', body: '{}' });\n",
			want: []string{"2 POST https://x.acme.io/v1/items"}},
		{name: "axios instance with a base (TS)", file: "a.ts", src: "import axios from 'axios';\nconst api = axios.create({ baseURL: process.env.ORDERS_URL });\nexport const list = () => api.get('/v1/orders');\n",
			want: []string{"3 GET ORDERS_URL/v1/orders"}},
		{name: "ky and got style verb calls (TS)", file: "a.ts", src: "import ky from 'ky';\nexport const a = () => ky.post('https://crm.acme.io/api/leads', { json: {} });\n",
			want: []string{"2 POST https://crm.acme.io/api/leads"}},
		{name: "requests with urljoin (Python)", file: "a.py", src: "import requests\nfrom urllib.parse import urljoin\n\ndef q(i):\n    return requests.get(urljoin('https://quotes.acme.io', f'/v1/quotes/{i}'))\n",
			want: []string{"5 GET https://quotes.acme.io/v1/quotes/{i}"}},
		{name: "httpx client with base (Python)", file: "a.py", src: "import os\nimport httpx\n\n_c = httpx.Client(base_url=os.environ['CRM_URL'])\n\ndef block(cid):\n    return _c.post(f'/api/customers/{cid}/block/')\n",
			want: []string{"7 POST CRM_URL/api/customers/{cid}/block/"}},
		{name: "two calls of one file (Python)", file: "a.py", src: "import requests\n\ndef a():\n    return requests.get('https://x.acme.io/v1/a')\n\ndef b():\n    return requests.post('https://x.acme.io/v1/b', json={})\n",
			want: []string{"4 GET https://x.acme.io/v1/a", "7 POST https://x.acme.io/v1/b"}},
		{name: "Faraday connection (Ruby)", file: "a.rb", src: "class G\n  def conn\n    @conn ||= Faraday.new(url: ENV.fetch('GARAGE_URL'))\n  end\n\n  def find(id)\n    conn.get(\"/api/v1/repairs/#{id}\")\n  end\nend\n",
			want: []string{"7 GET GARAGE_URL/api/v1/repairs/{id}"}},
		{name: "resty chain (Go)", file: "a.go", src: "package c\n\nfunc New() *resty.Client {\n\treturn resty.New().SetBaseURL(os.Getenv(\"GEO_URL\"))\n}\n\nfunc (c *G) Zone(id string) error {\n\t_, err := c.rc.R().\n\t\tSetContext(ctx).\n\t\tGet(\"/api/geo/zones/\" + id)\n\treturn err\n}\n",
			want: []string{"10 GET GEO_URL/api/geo/zones/{id}"}},
		{name: "NewRequest with JoinPath (Go)", file: "a.go", src: "package c\n\nfunc (c *D) Assign(id string) error {\n\tu, _ := url.JoinPath(\"https://dispatch.acme.io\", \"api/v1/jobs\", id)\n\treq, _ := http.NewRequest(http.MethodPost, \"https://dispatch.acme.io/api/v1/jobs/\"+id, nil)\n\t_, err := c.h.Do(req)\n\t_ = u\n\treturn err\n}\n",
			want: []string{"5 POST https://dispatch.acme.io/api/v1/jobs/{id}"}},
		{name: "WebClient builder chain (Kotlin)", file: "A.kt", src: "class C(private val wc: WebClient) {\n  suspend fun g(id: String): String =\n    wc.get()\n      .uri { it.path(TRIPS).pathSegment(id).build() }\n      .retrieve()\n      .awaitBody()\n}\n",
			files: map[string]string{"Paths.kt": "const val TRIPS = \"/telemetry/api/trips\"\n"},
			want:  []string{"3 GET /telemetry/api/trips/{id}"}},
		{name: "RestClient (Java)", file: "A.java", src: "class A {\n  String f() {\n    return restClient.get()\n        .uri(\"/fleet/v1/vehicles/{id}\", 7)\n        .retrieve().body(String.class);\n  }\n}\n",
			want: []string{"4 GET /fleet/v1/vehicles/{id}"}},
		{name: "RestTemplate (Java)", file: "A.java", src: "class A {\n  Object f() {\n    return restTemplate.exchange(\"http://fleet-svc/fleet/v1/vehicles\", HttpMethod.GET, null, Object.class);\n  }\n}\n",
			want: []string{"3 GET http://fleet-svc/fleet/v1/vehicles"}},
		{name: "typed HttpClient (C#)", file: "a.cs", src: "class P {\n  async Task<X> Get(int id) {\n    return await _http.GetFromJsonAsync<X>($\"/billing/api/v1/invoices/{id}\");\n  }\n}\n",
			want: []string{"3 GET /billing/api/v1/invoices/{id}"}},
		{name: "Guzzle (PHP)", file: "a.php", src: "<?php\nclass R {\n  function __construct() {\n    $this->http = new Client(['base_uri' => env('GARAGE_URL')]);\n  }\n  function go() {\n    return $this->http->post('/api/v1/repairs', ['json' => []]);\n  }\n}\n",
			want: []string{"7 POST GARAGE_URL/api/v1/repairs"}},
		{name: "reqwest (Rust)", file: "a.rs", src: "async fn f() -> Result<()> {\n    let r = client.get(\"https://geo.acme.io/v2/zones\").send().await?;\n    Ok(())\n}\n",
			want: []string{"2 GET https://geo.acme.io/v2/zones"}},
		{name: "GraphQL client (TS)", file: "a.ts", src: "const endpoint = process.env.CATALOG_URL;\nconst client = new GraphQLClient(endpoint, {});\nexport async function f() {\n  return client.request<A, B>(Q, { code });\n}\n",
			want: []string{"4 POST CATALOG_URL/graphql"}},
		// not calls
		{name: "a map read is no request (TS)", file: "a.ts", src: "const cache = new Map<string, string>();\nexport const f = (k: string) => cache.get(k);\nexport const g = (o: Record<string,string>) => o.get('/x');\n",
			want: nil},
		{name: "an authorize URL built and returned is a link (TS)", file: "a.ts", src: "export function authorizeUrl(): string {\n  const u = new URL(`${issuer()}api/authorize`);\n  u.searchParams.set('client_id', id);\n  return u.toString();\n}\n",
			want: nil},
		{name: "location redirect is a link (TS)", file: "a.ts", src: "export function logout() {\n  window.location.href = `${issuer}/api/logout`;\n}\n",
			want: nil},
		{name: "a client setup line is no call (TS)", file: "a.ts", src: "import axios from 'axios';\nexport const http = axios.create({\n  baseURL: 'https://api.acme.io',\n});\n",
			want: nil},
		{name: "a call in a comment is no call (TS)", file: "a.ts", src: "// fetch('https://x.acme.io/v1/a')\n/* axios.get('/v1/b') */\nexport const x = 1;\n",
			want: nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{c.file: c.src}
			for p, b := range c.files {
				files[p] = b
			}
			_, sites := sitesOf(t, files, c.file)
			var got []string
			for _, s := range sites {
				got = append(got, fmt.Sprintf("%d %s %s", s.Line, s.Method, s.Target()))
			}
			sort.Strings(got)
			want := append([]string(nil), c.want...)
			sort.Strings(want)
			if strings.Join(got, " | ") != strings.Join(want, " | ") {
				t.Errorf("sites = %v\nwant    %v", got, want)
			}
		})
	}
}

// A pass-through wrapper: its callers are the calls when they are code outside
// the wrapper's file; a wrapper that adds something of its own is the call.
func TestCallSites_Wrappers(t *testing.T) {
	t.Run("pure pass-through: the calls are the callers", func(t *testing.T) {
		files := map[string]string{
			"src/http.ts":    "export async function apiFetch(base: string, path: string) {\n  return fetch(`${base}${path}`);\n}\n",
			"src/pricing.ts": "import { apiFetch } from './http';\nexport const q = (id: string) =>\n  apiFetch('https://pricing.acme.io', `/v1/quotes/${id}`);\n",
			"src/damage.ts":  "import { apiFetch } from './http';\nexport const d = () => apiFetch('https://damage.acme.io', '/v2/damages');\n",
		}
		_, sites := sitesOf(t, files, "src/pricing.ts")
		if got := siteLines(sites); got != "3 GET https://pricing.acme.io/v1/quotes/{id}" {
			t.Errorf("pricing sites = %q", got)
		}
		_, sites = sitesOf(t, files, "src/damage.ts")
		if got := siteLines(sites); got != "2 GET https://damage.acme.io/v2/damages" {
			t.Errorf("damage sites = %q", got)
		}
		_, sites = sitesOf(t, files, "src/http.ts")
		if len(sites) != 0 {
			t.Errorf("the wrapper's own sink is no call when its callers are: %s", siteLines(sites))
		}
	})
	t.Run("a wrapper that adds a literal piece is the call", func(t *testing.T) {
		files := map[string]string{
			"src/org.ts": "export async function call(path: string) {\n  return fetch(`https://api.acme.io/api/internal/organizations${path}`);\n}\nexport const a = () => call('/1');\nexport const b = () => call('/2');\n",
		}
		_, sites := sitesOf(t, files, "src/org.ts")
		if len(sites) != 1 || sites[0].Line != 2 {
			t.Errorf("sites = %s, want one at line 2", siteLines(sites))
		}
	})
	t.Run("callers inside the wrapper's file: the sink is the call", func(t *testing.T) {
		files := map[string]string{
			"src/c.ts": "async function request(base: string, path: string) {\n  return fetch(`${base}${path}`);\n}\nexport const a = () => request('https://x.acme.io', '/v1/a');\nexport const b = () => request('https://x.acme.io', '/v1/b');\n",
		}
		_, sites := sitesOf(t, files, "src/c.ts")
		if len(sites) != 1 || sites[0].Line != 2 || !sites[0].collapsed {
			t.Errorf("sites = %s, want the one sink at line 2", siteLines(sites))
		}
	})
}

// Generated code never holds a fact; the call of its method in application
// code is the call, with the base of the receiver it was built with.
func TestCallSites_GeneratedClientSummary(t *testing.T) {
	files := map[string]string{
		"src/generated/apis/TripsApi.ts": "/* tslint:disable */\n// @generated by openapi-generator\nexport class TripsApi extends BaseAPI {\n  async getTripRaw(p: GetTripRequest) {\n    return this.request({\n      path: `/portal/api/trips/{tripId}`.replace(`{${\"tripId\"}}`, encodeURIComponent(String(p['tripId']))),\n      method: 'GET',\n    });\n  }\n  async getTrip(p: GetTripRequest) {\n    const r = await this.getTripRaw(p);\n    return r.value();\n  }\n}\n",
		"src/generated/runtime.ts":       "/* @generated */\nexport class BaseAPI {\n  protected async request(ctx: RequestOpts) { return fetch(ctx.path); }\n}\n",
		"src/portal.ts":                  "import { TripsApi, Configuration } from './generated';\nconst trips = new TripsApi(new Configuration({ basePath: process.env.PORTAL_URL }));\nexport const load = (tripId: string) => trips.getTrip({ tripId });\n",
	}
	_, gen := sitesOf(t, files, "src/generated/apis/TripsApi.ts")
	if len(gen) != 0 {
		t.Errorf("generated code holds sites: %s", siteLines(gen))
	}
	_, sites := sitesOf(t, files, "src/portal.ts")
	if len(sites) != 1 || sites[0].Line != 3 || sites[0].Method != "GET" || !strings.HasPrefix(sites[0].Target(), "PORTAL_URL/portal/api/trips/") {
		t.Errorf("portal sites = %s", siteLines(sites))
	}
}

// The model states claims; each is matched to the site that sends, a claim
// about a link or a base is dropped with a ledger code, and the same file's
// second call to one service keeps its own evidence row.
func TestCallSites_ClaimsMatchSinks(t *testing.T) {
	files := map[string]string{
		"src/auth.ts": "export function authorizeUrl(): string {\n  const u = new URL(`${issuer()}api/authorize`);\n  return u.toString();\n}\nexport async function token() {\n  return fetch(`${issuer()}api/token`, { method: 'POST' });\n}\n",
	}
	g, _ := sitesOf(t, files, "src/auth.ts")
	fs := g.callSites("src/auth.ts")
	g.ledger = NewLedger()
	facts := []Fact{
		{Kind: "http_call", Method: "GET", Target: "AUTH_ISSUER/api/authorize"},
		{Kind: "http_call", Method: "POST", Target: "AUTH_ISSUER/api/token"},
	}
	out := g.matchClaims("src/auth.ts", fs, g.allSites("src/auth.ts"), facts)
	if len(out) != 1 || out[0].Method != "POST" || out[0].Line != 6 || out[0].site == nil {
		t.Fatalf("kept = %+v", out)
	}
	wantLedger(t, g, CodeCallLink, OutcomeDropped, "src/auth.ts")
}

func TestCallSites_ClaimAtAClientSetupLineIsDropped(t *testing.T) {
	files := map[string]string{
		"src/http.ts": "import axios from 'axios';\nexport const http = axios.create({\n  baseURL: 'https://api.acme.io',\n});\n",
		"src/use.ts":  "import { http } from './http';\nexport const f = () => http.get('/v1/orders');\n",
	}
	g, _ := sitesOf(t, files, "src/http.ts")
	g.ledger = NewLedger()
	fs := g.callSites("src/http.ts")
	out := g.matchClaims("src/http.ts", fs, g.allSites("src/http.ts"), []Fact{{Kind: "http_call", Target: "https://api.acme.io"}})
	if len(out) != 0 {
		t.Fatalf("a base-only claim stands: %+v", out)
	}
	wantLedger(t, g, CodeCallBaseOnly, OutcomeDropped, "src/http.ts")
	// the call itself is in the file that uses the client, with the client's base
	_, sites := sitesOf(t, files, "src/use.ts")
	if got := siteLines(sites); got != "2 GET https://api.acme.io/v1/orders" {
		t.Errorf("use sites = %q", got)
	}
}

// A link is not a call even when the model states one.
func TestCallSites_ClaimWithNoSinkIsDropped(t *testing.T) {
	files := map[string]string{
		"src/twiml.ts": "export function dial(base: string) {\n  return build({\n    actionUrl: `${base}/twilio/dial-result?cid=1`,\n  });\n}\n",
	}
	g, _ := sitesOf(t, files, "src/twiml.ts")
	g.ledger = NewLedger()
	fs := g.callSites("src/twiml.ts")
	out := g.matchClaims("src/twiml.ts", fs, g.allSites("src/twiml.ts"), []Fact{{Kind: "calls_endpoint", Method: "GET", Target: "/twilio/dial-result"}})
	if len(out) != 0 {
		t.Fatalf("a callback URL is kept: %+v", out)
	}
	wantLedger(t, g, CodeCallNoSink, OutcomeDropped, "src/twiml.ts")
}
