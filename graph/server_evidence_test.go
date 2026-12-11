package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec W5: an endpoint is kept only when its file shows server-route evidence.
// The fixtures are written for these tests; none is copied from a real repository.
func TestServerEvidence_Classifier(t *testing.T) {
	cases := []struct {
		name, file, src string
		want            ServerVerdict
	}{
		{"qa script calling the service", "scripts/qa/live-run.ts",
			"const VOICE_BASE = process.env.VOICE_BASE ?? DEFAULT_VOICE_BASE\nconst res = await fetch(`${VOICE_BASE}/v1/lines/${id}/calls/sim-open`, { method: 'POST' })\n", ServerNo},
		{"axios client module", "src/api/owners.ts", "import axios from 'axios'\nexport const list = () => api.get('/api/customer/owners')\nexport const add = (o) => axios.post('/api/customer/owners', o)\n", ServerNo},
		{"AngularJS $http client", "static/scripts/pages/owners-page.js", "angular.module('o').controller('C', function ($http) {\n  $http.get('api/customer/owners').then(f)\n  $http.put('api/customer/owners/' + id, o)\n})\n", ServerNo},
		{"AngularJS $stateProvider table", "static/scripts/router.js", "angular.module('o').config(function ($stateProvider) {\n  $stateProvider.state('edit', { url: '/owners/:ownerId/edit', templateUrl: 'e.html' })\n})\n", ServerNo},
		{"AngularJS $routeProvider table", "static/app.js", "app.config(function ($routeProvider) { $routeProvider.when('/owners/:id', { templateUrl: 'o.html' }) })\n", ServerNo},
		{"react-router table", "src/routes.tsx", "import { createBrowserRouter } from 'react-router-dom'\nexport const router = createBrowserRouter([{ path: '/owners/:id', element: <Owner /> }])\n", ServerNo},
		{"vue-router table", "src/router/index.ts", "import { createRouter } from 'vue-router'\nconst router = createRouter({ routes: [{ path: '/owners/:id', component: O }] })\nrouter.push('/home')\nexport default router\n", ServerNo},
		{"next page", "app/owners/[id]/page.tsx", "export default function Page() { return <div/> }\n", ServerNo},
		{"LLM tool class", "src/main/java/x/PetclinicTools.java", "@Service\npublic class PetclinicTools {\n  @Tool(description = \"owners\")\n  public List<Owner> listOwners() { return null; }\n}\n", ServerNo},
		{"feign client interface", "src/main/java/x/OwnersClient.java", "@FeignClient(name = \"customers\")\npublic interface OwnersClient {\n  @GetMapping(\"/owners/{id}\") Owner get(@PathVariable long id);\n}\n", ServerNo},
		{"retrofit interface", "app/Api.kt", "import retrofit2.http.GET\nimport retrofit2.http.Path\ninterface Api {\n  @GET(\"users/{id}\") suspend fun get(@Path(\"id\") id: String): User\n}\n", ServerNo},
		{"go http client", "internal/client/client.go", "package client\n\nimport \"net/http\"\n\nfunc Get() { http.Get(\"http://svc/health\") }\n", ServerNo},
		{"python requests", "tools/probe.py", "import requests\nr = requests.get('http://svc/health')\n", ServerNo},
		{"shell script", "scripts/smoke.sh", "curl -s http://svc/health\n", ServerNo},

		{"custom router route(METHOD, path)", "src/server.ts", "router.route('POST', '/twilio/outbound', twilioOutboundHandler)\n", ServerYes},
		{"bare route call", "src/routes.ts", "route('GET', '/orders/:id', order)\n", ServerYes},
		{"hono app", "apps/mcp/src/index.ts", "import { Hono } from 'hono'\nexport const app = new Hono()\napp.get('/.well-known/oauth-protected-resource/mcp', (c) => c.json({}))\n", ServerYes},
		{"express router", "src/users.ts", "import { Router } from 'express'\nconst r = Router()\nr.get('/me', (req, res) => res.send('x'))\n", ServerYes},
		{"fastify plugin with handler identifier", "src/plugin.ts", "export default async (fastify) => { fastify.get('/me', handler) }\n", ServerYes},
		{"nest controller", "src/cats.controller.ts", "@Controller('cats')\nexport class Cats { @Get('me') me() {} }\n", ServerYes},
		{"next route handler", "app/api/owners/route.ts", "export async function GET() { return Response.json([]) }\n", ServerYes},
		{"next route handler by name", "src/handlers/owners.ts", "export async function POST(req: Request) { return Response.json({}) }\n", ServerYes},
		{"node http server", "src/main.js", "const http = require('http')\nhttp.createServer((req, res) => res.end()).listen(3000)\n", ServerYes},
		{"spring controller", "src/main/java/x/OwnerController.java", "@RestController\n@RequestMapping(\"/owners\")\nclass OwnerController {}\n", ServerYes},
		{"feign interface with a controller beside", "src/main/java/x/Mixed.java", "@RestController\nclass Mixed { @FeignClient(name=\"x\") interface I {} }\n", ServerYes},
		{"jax-rs resource", "src/main/java/x/Res.java", "@Path(\"/trips\")\npublic class Res {\n  @GET @Path(\"/{id}\") public Trip get() { return null; }\n}\n", ServerYes},
		{"micronaut controller", "src/main/java/x/C.java", "@Controller(\"/reservations\")\nclass C { @Get(\"/{id}\") R get() { return null; } }\n", ServerYes},
		{"ktor routing", "src/main/kotlin/App.kt", "import io.ktor.server.routing.*\nfun Application.m() { routing { get(\"/health\") { call.respondText(\"ok\") } } }\n", ServerYes},
		{"go chi", "internal/http/router.go", "package http\n\nimport \"github.com/go-chi/chi/v5\"\n\nfunc R() { r := chi.NewRouter(); r.Get(\"/me\", h) }\n", ServerYes},
		{"go mux", "internal/server/mux.go", "package server\n\nfunc M() { inner.HandleFunc(\"GET /sensors/{id}\", h) }\n", ServerYes},
		{"go grpc registration", "gen/x/x_grpc.pb.go", "func RegisterXServer(s grpc.ServiceRegistrar, srv XServer) {}\n", ServerYes},
		{"flask blueprint", "docs/routes.py", "@docs_bp.get('/<doc_id>')\ndef get_document(doc_id): pass\n", ServerYes},
		{"fastapi", "app/users.py", "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/me')\ndef me(): pass\n", ServerYes},
		{"django urls", "app/urls.py", "urlpatterns = [path('owners/', views.owners)]\n", ServerYes},
		{"asp.net controller", "Api/OwnersController.cs", "[ApiController]\n[Route(\"api/owners\")]\npublic class OwnersController : ControllerBase { [HttpGet] public IActionResult Get() => Ok(); }\n", ServerYes},
		{"asp.net minimal api", "Program.cs", "var app = builder.Build();\napp.MapGet(\"/health\", () => \"ok\");\n", ServerYes},
		{"laravel routes", "routes/api.php", "<?php\nRoute::get('/owners', [OwnerController::class, 'index']);\n", ServerYes},
		{"sinatra", "app.rb", "require 'sinatra'\nget '/healthz' do\n  'ok'\nend\n", ServerYes},
		{"phoenix router", "lib/x_web/router.ex", "defmodule XWeb.Router do\n  use XWeb, :router\n  get \"/owners\", OwnerController, :index\nend\n", ServerYes},
		{"actix", "src/main.rs", "#[get(\"/health\")]\nasync fn health() -> impl Responder { \"ok\" }\n", ServerYes},
		{"openapi document", "api/openapi.yaml", "openapi: 3.0.3\npaths:\n  /owners: {}\n", ServerYes},
		{"nginx gateway", "nginx/gateway.conf", "server {\n  location /api/ { proxy_pass http://svc; }\n}\n", ServerYes},
		{"spring cloud gateway", "src/main/resources/application.yml", "spring:\n  cloud:\n    gateway:\n      routes:\n        - id: a\n          predicates:\n            - Path=/api/a/**\n", ServerYes},

		{"a readme is not judged", "README.md", "GET /owners\n", ServerUnknown},
		{"a plain yaml is not judged", "config/app.yml", "port: 8080\n", ServerUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := FileServerEvidence(c.file, c.src)
			if got != c.want {
				t.Fatalf("%s: got %s (%s), want %s", c.file, got, why, c.want)
			}
			if got != ServerUnknown && why == "" {
				t.Fatalf("a verdict without a reason")
			}
		})
	}
}

func TestServerEvidence_NextPageIsNoEvidenceButRouteFileIs(t *testing.T) {
	if v, _ := FileServerEvidence("app/owners/page.tsx", "export default function P() { return null }\n"); v != ServerNo {
		t.Fatalf("page.tsx: %s", v)
	}
	if v, _ := FileServerEvidence("app/owners/route.ts", "export const dynamic = 'force-dynamic'\n"); v != ServerYes {
		t.Fatalf("route.ts: %s", v)
	}
	if v, _ := FileServerEvidence("src/routes/api/+server.ts", "export const GET = () => new Response()\n"); v != ServerYes {
		t.Fatalf("+server.ts: %s", v)
	}
}

func TestServerEvidence_GRPC(t *testing.T) {
	yes := map[string]string{
		"gen/telematics_grpc.pb.go": "func RegisterTelematicsServer(s grpc.ServiceRegistrar, srv TelematicsServer) {}\n",
		"srv/Telematics.java":       "@GrpcService\npublic class T extends TelematicsGrpc.TelematicsImplBase {}\n",
		"Program.cs":                "app.MapGrpcService<TelematicsService>();\n",
		"app/server.py":             "add_TelematicsServicer_to_server(Svc(), server)\n",
		"src/orders.grpc.ts":        "@GrpcMethod('OrdersService', 'Find')\nfind() {}\n",
		"src/main.rs":               "Server::builder().add_service(TelematicsServer::new(s))\n",
	}
	for f, src := range yes {
		if !GRPCServerEvidence(f, src) {
			t.Errorf("%s: a gRPC server registration not recognised", f)
		}
	}
	no := map[string]string{
		"client/client.go":            "c := pb.NewTelematicsClient(conn)\nc.GetPosition(ctx, req)\n",
		"proto/telematics.proto":      "service Telematics { rpc GetPosition (Req) returns (Res); }\n",
		"src/main/java/PetTools.java": "@Tool public Owners listOwners() { return null; }\n",
		"client/stub.py":              "stub = telematics_pb2_grpc.TelematicsStub(channel)\n",
	}
	for f, src := range no {
		if GRPCServerEvidence(f, src) {
			t.Errorf("%s: taken for a gRPC server", f)
		}
	}
}

func TestPathHygiene(t *testing.T) {
	cases := []struct {
		file, in, want, drop string
	}{
		{"src/webhooks/x.ts", "/twilio/relay-action?cid=demo", "/twilio/relay-action", ""},
		{"src/webhooks/x.ts", "/search?q=a&page=2", "/search", ""},
		{"src/webhooks/x.ts", "/docs#section", "/docs", ""},
		{"src/x.ts", "/users/:id?", "/users/:id?", ""},
		{"src/x.ts", "/user(s)?/list", "/user(s)?/list", ""},
		{"src/x.ts", "/:/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource/mcp", ""},
		{"src/x.ts", "${VOICE_BASE}/v1/lines/:shopId/calls", "/v1/lines/:shopId/calls", ""},
		{"src/x.ts", "/${VOICE_BASE}/api/admin-api/v1/health", "/api/admin-api/v1/health", ""},
		{"src/x.ts", "/{selfUrl()}/.well-known/x", "/.well-known/x", ""},
		{"src/x.ts", "/api/${ver}/x", "", "template expression"},
		{"src/x.ts", "/api/:/x", "", "empty parameter"},
		{"src/x.ts", "/${BASE}", "", "only a variable"},
		{"src/x.py", "/api/{item_id}/x", "/api/{item_id}/x", ""},
		{"src/X.java", "${api.base}/orders", "${api.base}/orders", ""}, // a Spring placeholder: the prefix pass fills it in
	}
	for _, c := range cases {
		got, _, drop := endpointPathHygiene(c.file, c.in)
		if c.drop != "" {
			if !strings.Contains(drop, c.drop) {
				t.Errorf("%q: drop = %q, want it to mention %q", c.in, drop, c.drop)
			}
			continue
		}
		if drop != "" || got != c.want {
			t.Errorf("%q: got %q (drop %q), want %q", c.in, got, drop, c.want)
		}
	}
}

func TestBadPrefixValue(t *testing.T) {
	for v, bad := range map[string]bool{
		"/api": false, "api": false, "/v1/{tenant}": false, "/api/:tenant": false, "": false,
		"${base}": true, "/${BASE}/v1": true, "`${x}/y`": true, "process.env.PFX": true, "settings.API_PREFIX": true,
		"VOICE_BASE": true, "/:": true, "/a/:/b": true, "/{}": true, "base + '/x'": true, "getenv('X')": true,
	} {
		if (badPrefixValue(v) != "") != bad {
			t.Errorf("badPrefixValue(%q) = %q, want bad=%v", v, badPrefixValue(v), bad)
		}
	}
	c := &ConfigHosts{}
	for _, v := range []string{"${base}", "VOICE_BASE", "/:", "process.env.PFX"} {
		c.AddRoutePrefix(RoutePrefix{Framework: "node", Layer: RouteLayerMount, Files: []string{"src/a.ts"}, Prefix: v})
	}
	// an expression is kept as the expression the composer settles (W13b part 3), never as a prefix value;
	// a malformed literal ("/:") is dropped
	if len(c.RoutePrefixes) != 3 {
		t.Fatalf("expressions are kept as expressions, the malformed literal is not: %+v", c.RoutePrefixes)
	}
	for _, rp := range c.RoutePrefixes {
		if rp.Prefix != "" || rp.Expr == "" {
			t.Fatalf("a non-literal was recorded as a prefix value: %+v", rp)
		}
	}
	if len(c.RouteNotes) != 4 {
		t.Fatalf("each refusal has a note, got %d: %+v", len(c.RouteNotes), c.RouteNotes)
	}
	c.AddRoutePrefix(RoutePrefix{Framework: "node", Layer: RouteLayerMount, Files: []string{"src/a.ts"}, Prefix: "/api"})
	if got, _ := c.choosePrefixes("src/a.ts"); len(got) != 1 || got[0].Prefix != "/api" {
		t.Fatalf("literal prefix: %+v", got)
	}
}

// The three regressions the real-repository check found, end to end through the resolver.
func TestW5_RealRepositoryShapes(t *testing.T) {
	files := map[string]string{
		// okeep-voice: a QA script calls the service; the server registers its routes
		"scripts/qa/live-run.ts": "const VOICE_BASE = process.env.VOICE_BASE ?? DEFAULT_VOICE_BASE\nawait fetch(`${VOICE_BASE}/api/admin-api/v1/health`)\nawait fetch(`${VOICE_BASE}/v1/lines/${shopId}/calls/${callRef}/draft`)\nawait fetch(`${VOICE_BASE}/v1/lines/${shopId}/calls/sim-open`, { method: 'POST' })\n",
		"src/server.ts":          "router.route('POST', '/twilio/outbound', twilioOutboundHandler)\nrouter.route('POST', '/twilio/relay-action', relayHandler)\n",
		// petclinic: the gateway's frontend and its tool class
		"gw/static/scripts/pages/owner-form-page.js":   "angular.module('o').controller('C', function ($http) {\n  $http.post('api/customer/owners', o)\n  $http.put('api/customer/owners/' + id, o)\n})\n",
		"gw/static/scripts/router.js":                  "angular.module('o').config(function ($stateProvider) {\n  $stateProvider.state('edit', { url: '/owners/:ownerId/edit' })\n})\n",
		"ai/src/main/java/x/PetclinicTools.java":       "@Service\npublic class PetclinicTools {\n  @Tool(description = \"list\")\n  public List<Owner> listOwners() { return null; }\n}\n",
		"customers/src/main/java/x/OwnerResource.java": "@RestController\n@RequestMapping(\"/owners\")\nclass OwnerResource {\n  @GetMapping Object all() { return null; }\n}\n",
		// okeep-shared: a Hono server whose model path began with an empty variable
		"apps/mcp/src/index.ts": "import { Hono } from 'hono'\nexport const app = new Hono()\napp.get('/.well-known/oauth-protected-resource/mcp', (c) => c.json({}))\n",
	}
	writeTree(t, files)
	f := func(m, p string) Fact {
		return Fact{Kind: "endpoint", From: "C", FromType: "controller", Method: m, Target: p, Line: 1}
	}
	g, s, _ := resolveFiles(t, nil,
		srcFacts{"scripts/qa/live-run.ts", []Fact{
			f("GET", "${VOICE_BASE}/api/admin-api/v1/health"),
			f("GET", "/:VOICE_BASE/v1/lines/:shopId/calls/:callRef/draft"),
			f("POST", "/${VOICE_BASE}/v1/lines/${shopId}/calls/sim-open")}},
		srcFacts{"src/server.ts", []Fact{f("POST", "/twilio/outbound"), f("ANY", "/twilio/relay-action?cid=demo")}},
		srcFacts{"gw/static/scripts/pages/owner-form-page.js", []Fact{f("GET", "/api/customer/owners"), f("POST", "/api/customer/owners/:OWNER_ID/pets"), f("PUT", "/api/customer/owners/:OWNER_ID")}},
		srcFacts{"gw/static/scripts/router.js", []Fact{f("GET", "/owners/:ownerId/edit")}},
		srcFacts{"ai/src/main/java/x/PetclinicTools.java", []Fact{f("GRPC", "/PetclinicTools/listOwners")}},
		srcFacts{"customers/src/main/java/x/OwnerResource.java", []Fact{f("GET", "/owners")}},
		srcFacts{"apps/mcp/src/index.ts", []Fact{f("GET", "/:/.well-known/oauth-protected-resource/mcp")}},
	)
	got := endpointNames(t, s)
	want := []string{"ANY /twilio/relay-action", "GET /.well-known/oauth-protected-resource/mcp", "GET /owners", "POST /twilio/outbound"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v\nwant %v\n%s", got, want, strings.Join(g.PrecisionDrops(), "\n"))
	}
	log := strings.Join(g.PrecisionDrops(), "\n")
	for _, w := range []string{"scripts/qa/live-run.ts", "static/scripts/router.js", "PetclinicTools.java", "owner-form-page.js", "no server route evidence"} {
		if !strings.Contains(log, w) {
			t.Errorf("the drop log never mentions %q:\n%s", w, log)
		}
	}
}

// Every endpoint file of the synthetic Larkspur gold has server evidence; the
// negatives are reported. Set CHRONICLE_LARKSPUR to the .runlogs/synthlib directory.
func TestServerEvidence_LarkspurGold(t *testing.T) {
	root := os.Getenv("CHRONICLE_LARKSPUR")
	if root == "" {
		t.Skip("CHRONICLE_LARKSPUR not set")
	}
	golds, _ := filepath.Glob(filepath.Join(root, "gold", "final", "*", "gold.jsonl"))
	if len(golds) == 0 {
		t.Fatal("no gold files")
	}
	missed, total := 0, 0
	for _, gp := range golds {
		repo := filepath.Base(filepath.Dir(gp))
		for _, line := range goldReadLines(t, gp) {
			rec := parseGoldLine(line)
			if rec.Class != "endpoint" || rec.File == "" {
				continue
			}
			total++
			src, err := os.ReadFile(filepath.Join(root, "repos", repo, filepath.FromSlash(rec.File)))
			if err != nil {
				t.Errorf("%s: %s unreadable: %v", repo, rec.File, err)
				continue
			}
			v, why := FileServerEvidence(rec.File, string(src))
			if v == ServerNo {
				missed++
				t.Errorf("GOLD ENDPOINT FILE WITHOUT SERVER EVIDENCE: %s: %s:%d (%s)", repo, rec.File, rec.Line, why)
			}
			if rec.Method == "GRPC" && !GRPCServerEvidence(rec.File, string(src)) {
				t.Errorf("GOLD GRPC ENDPOINT FILE WITHOUT A SERVER REGISTRATION: %s: %s", repo, rec.File)
			}
		}
		if np := filepath.Join(filepath.Dir(gp), "negatives.jsonl"); goldExists(np) {
			for _, line := range goldReadLines(t, np) {
				rec := parseGoldLine(line)
				if rec.Class != "endpoint" || rec.File == "" {
					continue
				}
				src, err := os.ReadFile(filepath.Join(root, "repos", repo, filepath.FromSlash(rec.File)))
				if err != nil {
					continue
				}
				if v, why := FileServerEvidence(rec.File, string(src)); v == ServerYes {
					t.Logf("negative file classified as server: %s: %s:%d (%s) - %s", repo, rec.File, rec.Line, why, rec.Why)
				}
			}
		}
	}
	t.Logf("gold endpoint records checked: %d, without server evidence: %d", total, missed)
}

type goldRec struct {
	Class  string `json:"class"`
	File   string `json:"file"`
	Method string `json:"method"`
	Why    string `json:"why"`
	Line   int    `json:"line"`
}

func parseGoldLine(line string) goldRec {
	var r goldRec
	_ = json.Unmarshal([]byte(line), &r)
	return r
}

func goldReadLines(t *testing.T, p string) []string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func goldExists(p string) bool { _, err := os.Stat(p); return err == nil }
