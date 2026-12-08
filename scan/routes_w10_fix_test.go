package scan

// W10 fix wave: the review's defects as permanent cases. Every case runs under the shipped lexicon, lexicon.Stripped and
// lexicon.Poisoned(<its invented callee names>): the structure of the code decides, not a framework word.

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

const w10Server = "import { routes } from './router'\nconst app = new Crate()\napp.get(\"/health\", h)\napp.boot(80)\n"

// wantAnchored runs a claim case under the three lexicons and lists the endpoints the claims leave.
func wantAnchored(t *testing.T, words []string, files map[string]string, claims map[string][]graph.Fact, want ...string) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := claimed(t, files, claims)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			var rows []string
			for _, r := range lastLedger {
				if strings.Contains(r, "W10") || strings.Contains(r, "EP-") || strings.Contains(r, "UNREACH") {
					rows = append(rows, r)
				}
			}
			t.Errorf("got %q want %q\n  %s", got, want, strings.Join(rows, "\n  "))
		}
	})
}

// ---- D1: an anchor needs registration evidence in its holder; the file-class veto is a hard stop ----

// a client-side page router (an object table) imported by the app entry
func TestW10D1PageRouterTableServesNothing(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"src/main.ts":   "import { routes } from './router'\ncreateApp(routes).mount('#app')\n",
		"src/router.ts": "import Users from './Users'\nexport const routes = [\n  { path: '/users', component: Users },\n  { path: '/users/:id', component: UserDetail },\n]\n",
	}, map[string][]graph.Fact{"src/router.ts": {claim("GET", "/users/{id}", 4), claim("GET", "/users", 3)}})
}

// a JSX page router
func TestW10D1JSXRouteElementServesNothing(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"src/main.tsx": "import { App } from './App'\nrender(<App />, root)\n",
		"src/App.tsx":  "export function App() {\n  return (\n    <Routes>\n      <Route path=\"/orders\" element={<Orders />} />\n    </Routes>\n  )\n}\n",
	}, map[string][]graph.Fact{"src/App.tsx": {claim("GET", "/orders", 4)}})
}

// route constants that only a client reads
func TestW10D1RouteConstantsOfAClientServeNothing(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"src/main.ts":  "import { load } from './api'\nload(1)\n",
		"src/api.ts":   "import { PATHS } from './paths'\nexport function load(id) {\n  return fetch(BASE + PATHS.order.replace(':id', id))\n}\n",
		"src/paths.ts": "export const PATHS = {\n  orders: '/orders',\n  order: '/orders/:id',\n}\n",
	}, map[string][]graph.Fact{"src/paths.ts": {claim("GET", "/orders/{id}", 3)}})
}

// an API description of another service, written as an object in code
func TestW10D1EmbeddedDescriptionOfAnotherService(t *testing.T) {
	wantAnchored(t, []string{"hang"}, map[string]string{
		"src/main.ts":    "import { partner } from './partner'\nconst app = new Crate()\napp.get(\"/health\", h)\napp.boot(80)\npartner.check()\n",
		"src/partner.ts": "import { spec } from './spec'\nexport const partner = { check() { return validate(spec) } }\n",
		"src/spec.ts":    "export const spec = {\n  paths: {\n    \"/partners/{id}\": { get: { operationId: \"getPartner\" } },\n  },\n}\n",
	}, map[string][]graph.Fact{"src/spec.ts": {claim("GET", "/partners/{id}", 3)}}, "GET /health")
}

// a mount line claimed as a GET route names a prefix, whatever verb the claim gives it
func TestW10D1MountLineClaimedAsGetIsNoRoute(t *testing.T) {
	wantAnchored(t, []string{"hang"}, map[string]string{
		"src/main.ts":  "import { users } from './users'\nconst app = new Crate()\napp.hang(\"/api\", users)\napp.boot(80)\n",
		"src/users.ts": "export const users = Make()\nusers.get(\"/users\", h)\n",
	}, map[string][]graph.Fact{"src/main.ts": {claim("GET", "/api", 3)}}, "GET /api/users")
}

// the claim's line sits in live code while its only anchor sits in a function nobody calls
func TestW10D1AnchorInDeadFunctionWhileClaimLineIsLive(t *testing.T) {
	wantAnchored(t, []string{"enrol"}, map[string]string{
		"src/main.ts":  "import { live } from './table'\nlive()\nboot()\n",
		"src/table.ts": "export function live() {\n  hub.enrol(rows, h)\n}\nfunction legacy() {\n  const old = [{ at: '/retired', verbs: ['GET'] }]\n  hub.enrol(old, h)\n}\n",
	}, map[string][]graph.Fact{"src/table.ts": {claim("GET", "/retired", 2)}})
}

// a common word as the argument of a lookup call anchors nothing
func TestW10D1WordArgumentOfALookupAnchorsNothing(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"src/main.ts": "import { repo } from './repo'\nrepo.find(1)\nboot()\n",
		"src/repo.ts": "export const repo = {\n  find(id) {\n    return db.collection(\"users\").findOne({ id })\n  },\n}\n",
	}, map[string][]graph.Fact{"src/repo.ts": {claim("GET", "/users/{id}", 3)}})
}

// a client wrapper under an invented name, with a relative path
func TestW10D1ClientWrapperWithRelativePath(t *testing.T) {
	wantAnchored(t, []string{"relay"}, map[string]string{
		"src/main.ts":   "import { getUser } from './client'\ngetUser(1)\nboot()\n",
		"src/client.ts": "export function getUser(id) {\n  return relay(\"GET\", \"/users/\" + id)\n}\n",
	}, map[string][]graph.Fact{"src/client.ts": {claim("GET", "/users/{id}", 2)}})
}

// a key that maps to text (a label table) anchors nothing
func TestW10D1LabelKeyAnchorsNothing(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"src/main.ts":   "import { labels } from './labels'\nshow(labels)\nboot()\n",
		"src/labels.ts": "export const labels = {\n  users: 'Users',\n  orders: 'Orders',\n}\n",
	}, map[string][]graph.Fact{"src/labels.ts": {claim("GET", "/api/users", 2)}})
}

// a file of a family the engine does not read: the page-router veto stands, an anchor does not override it
func TestW10D1FileClassVetoIsAHardStop(t *testing.T) {
	wantAnchored(t, nil, map[string]string{
		"lib/main.dart":   "import 'router.dart';\nvoid main() { runApp(MyApp(router)); }\n",
		"lib/router.dart": "final router = GoRouter(routes: [\n  GoRoute(path: '/profile', builder: (c, s) => Profile()),\n]);\n",
	}, map[string][]graph.Fact{"lib/router.dart": {claim("GET", "/profile", 2)}})
}

// positive: a route base that flows into a call taking a handler is registration evidence
func TestW10D1BaseFlowingIntoAHandlerCallIsKept(t *testing.T) {
	wantAnchored(t, []string{"attach"}, map[string]string{
		"src/main.ts":   "import { mount } from './orders'\nmount()\nboot()\n",
		"src/orders.ts": "const base = \"/api/v1/orders\"\nexport function mount() {\n  hub.attach(base, (req) => { handle(req) })\n}\n",
	}, map[string][]graph.Fact{"src/orders.ts": {claim("GET", "/api/v1/orders", 1)}}, "GET /api/v1/orders")
}

// positive: a verb written as a bare word beside a path and a function (an infix registration)
func TestW10D1BareVerbBesideAFunctionIsKept(t *testing.T) {
	wantAnchored(t, []string{"routes", "bind"}, map[string]string{
		"src/App.kt": "fun main() {\n    serve(routes(\n        \"/healthz\" bind GET to { ok() },\n    ))\n}\n",
	}, map[string][]graph.Fact{"src/App.kt": {claim("GET", "/healthz", 3)}}, "GET /healthz")
}

// ---- D3: parameters follow the calls that reach the function; env files are the unit's own ----

func TestW10D3ParameterIgnoresCallOfUnrelatedReceiver(t *testing.T) {
	wantW9(t, []string{"plug", "boot"}, map[string]string{
		"src/a.ts": "function plug(ctx) {\n  hub.get(ctx + \"/s\", h)\n}\nplug(\"/g\")\nboot()\n",
		"src/b.ts": "export function wire(store) {\n  store.plug(\"/cache\")\n}\n",
	}, "GET /g/s")
}

func TestW10D3ParameterWithOnlyAnUnrelatedCallerGivesNoRoute(t *testing.T) {
	wantW9(t, []string{"plug", "boot"}, map[string]string{
		"src/a.ts": "export function plug(ctx) {\n  hub.get(ctx + \"/s\", h)\n}\nboot()\n",
		"src/b.ts": "export function wire(store) {\n  store.plug(\"/cache\")\n}\n",
	})
}

func TestW10D3EnvFilesOfEachServiceAreItsOwn(t *testing.T) {
	wantW9(t, []string{"boot"}, map[string]string{
		"svc-a/package.json": "{\"name\":\"a\"}\n",
		"svc-a/src/a.ts":     "const base = process.env.BASE || \"/a\"\nhub.get(base + \"/x\", h)\nboot()\n",
		"svc-a/.env":         "BASE=/a\n",
		"svc-b/package.json": "{\"name\":\"b\"}\n",
		"svc-b/src/b.ts":     "const base = process.env.BASE || \"/b\"\nhub.get(base + \"/y\", h)\nboot()\n",
		"svc-b/.env":         "BASE=/b\n",
	}, "GET /a/x", "GET /b/y")
}

func TestW10D3EnvFilesAgreeingAcrossServices(t *testing.T) {
	wantW9(t, []string{"boot"}, map[string]string{
		"svc-a/package.json": "{\"name\":\"a\"}\n",
		"svc-a/src/a.ts":     "const base = process.env.BASE || \"/a\"\nhub.get(base + \"/x\", h)\nboot()\n",
		"svc-a/.env":         "BASE=/a\n",
		"svc-b/package.json": "{\"name\":\"b\"}\n",
		"svc-b/src/b.ts":     "const base = process.env.BASE || \"/a\"\nhub.get(base + \"/y\", h)\nboot()\n",
		"svc-b/.env":         "BASE=/a\n",
	}, "GET /a/x", "GET /a/y")
}

// ---- D5: reachability is transitive and follows default exports and dotted names ----

func wantReach(t *testing.T, words []string, files map[string]string, want ...string) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := routesOnly(t, files)
		sort.Strings(want)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			_, tbl := engineRoutes(t, files)
			t.Errorf("got %q want %q\nnotes: %s", got, want, notes(tbl))
		}
	})
}

func TestW10D5DefaultExportImportedUnderAnotherName(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main.ts":  "import addUsers from './users'\nconst app = express()\naddUsers(app)\napp.listen(80)\n",
		"src/users.ts": "export default function register(app) {\n  app.get(\"/users\", h)\n}\n",
	}, "GET /users")
}

func TestW10D5CommonJSExportRenamed(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main.js":  "const addUsers = require('./users')\nconst app = express()\naddUsers(app)\napp.listen(80)\n",
		"src/users.js": "module.exports = function register(app) {\n  app.get(\"/users\", h)\n}\n",
	}, "GET /users")
}

func TestW10D5ExtensionClassNeverNamedByItsUsers(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"Program.cs":        "var builder = WebApplication.CreateBuilder(args);\nvar app = builder.Build();\napp.MapUsers();\napp.Run();\n",
		"UsersEndpoints.cs": "public static class UsersEndpoints\n{\n    public static void MapUsers(this IEndpointRouteBuilder app)\n    {\n        app.MapGet(\"/users\", () => 1);\n    }\n}\n",
	}, "GET /users")
}

func TestW10D5ExtensionFunctionOnTheRoutingReceiver(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main/kotlin/App.kt":   "fun main() {\n    embeddedServer(Netty, 8080) {\n        routing {\n            userRoutes()\n        }\n    }.start()\n}\n",
		"src/main/kotlin/Users.kt": "fun Route.userRoutes() {\n    get(\"/users\") { call.respond(1) }\n}\n",
	}, "GET /users")
}

func TestW10D5ModuleReferencedByItsDottedName(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"lib/shop_web/endpoint.ex": "defmodule ShopWeb.Endpoint do\n  use Phoenix.Endpoint, otp_app: :shop\n  plug ShopWeb.Router\nend\n",
		"lib/shop_web/router.ex":   "defmodule ShopWeb.Router do\n  use ShopWeb, :router\n  scope \"/api\" do\n    get \"/users\", UserController, :index\n  end\nend\n",
		"lib/shop/application.ex":  "defmodule Shop.Application do\n  use Application\n  def start(_t, _a) do\n    Supervisor.start_link([ShopWeb.Endpoint], strategy: :one_for_one)\n  end\nend\n",
	}, "GET /api/users")
}

func TestW10D5IncludeByDottedString(t *testing.T) {
	// the include call is vocabulary (routes.include_calls), so only the shipped lexicon reads it
	defer lexicon.UseForTest(lexicon.Default())()
	got := routesOnly(t, map[string]string{
		"manage.py":    "import sys\n\ndef main():\n    run(sys.argv)\n\nif __name__ == \"__main__\":\n    main()\n",
		"proj/urls.py": "from django.urls import path, include\nurlpatterns = [\n    path(\"api/\", include(\"shop.urls\")),\n]\n",
		"shop/urls.py": "from django.urls import path\nfrom . import views\nurlpatterns = [\n    path(\"items/\", views.items),\n]\n",
	})
	if strings.Join(got, "|") != "/api/items shop/urls.py:04" {
		t.Errorf("got %q", got)
	}
}

// a function called only from a dead function is dead too
func TestW10D5CalleeOfADeadFunctionServesNothing(t *testing.T) {
	wantReach(t, []string{"adopt"}, map[string]string{
		"src/main.ts": "import { attachOld } from './old'\nconst app = express()\napp.get(\"/live\", h)\napp.listen(80)\nfunction legacy() {\n  attachOld(app)\n}\n",
		"src/old.ts":  "export function attachOld(p) {\n  p.get(\"/old\", h)\n}\n",
	}, "GET /live")
}

// a chain of dead callers: nothing at the end of it is served either
func TestW10D5DeadCallChainServesNothing(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main.ts":  "import { first } from './old'\nconst app = express()\napp.get(\"/live\", h)\napp.listen(80)\nfunction legacy() {\n  first(app)\n}\n",
		"src/old.ts":   "import { second } from './older'\nexport function first(p) {\n  second(p)\n}\n",
		"src/older.ts": "export function second(p) {\n  p.get(\"/old\", h)\n}\n",
	}, "GET /live")
}

// a live caller keeps its callee served
func TestW10D5CalleeOfALiveFunctionIsServed(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main.ts": "import { attach } from './mod'\nconst app = express()\nfunction setup() {\n  attach(app)\n}\nsetup()\napp.listen(80)\n",
		"src/mod.ts":  "export function attach(p) {\n  p.get(\"/x\", h)\n}\n",
	}, "GET /x")
}

// ---- D5 on call and channel sites: the holders no entry point reaches, from reachGraph itself ----

func reachSpans(t *testing.T, files map[string]string, file string) string {
	t.Helper()
	root, names := writeFixture(t, files)
	cfg, _ := ReadConfigHosts(root, names)
	if cfg.RouteReach == nil {
		return "no reach"
	}
	return fmt.Sprintf("files=%v spans=%v", cfg.RouteReach.Files[file], cfg.RouteReach.Spans[file])
}

func wantLive(t *testing.T, files map[string]string, file string) {
	t.Helper()
	threeLexicons(t, nil, func(t *testing.T) {
		if got := reachSpans(t, files, file); got != "files=true spans=[]" {
			t.Errorf("live code marked unreferenced: %s", got)
		}
	})
}

func TestW10D5ClientClassExportedAsDefaultIsReferenced(t *testing.T) {
	wantLive(t, map[string]string{
		"src/main.ts": "import Pay from './pay'\nnew Pay().charge()\nconst app = express()\napp.get('/x', h)\napp.listen(80)\n",
		"src/pay.ts":  "export default class PaymentsClient {\n  charge() {\n    return axios.post(\"https://pay.acme.io/charge\")\n  }\n}\n",
	}, "src/pay.ts")
}

func TestW10D5FunctionNamedByADottedStringInSettingsIsReferenced(t *testing.T) {
	wantLive(t, map[string]string{
		"main.py":         "from app import jobs\njobs.start()\n",
		"app/jobs.py":     "def start():\n    pass\n\ndef push_orders():\n    producer.send(\"orders.created\", b\"x\")\n",
		"app/settings.py": "CRONJOBS = [(\"*/5 * * * *\", \"app.jobs.push_orders\")]\n",
	}, "app/jobs.py")
}

func TestW10D5TypeNamedInABeanFileIsReferenced(t *testing.T) {
	wantLive(t, map[string]string{
		"src/main/java/a/App.java":     "package a;\npublic class App {\n  public static void main(String[] a) { Boot.run(App.class); }\n}\n",
		"src/main/java/a/Sender.java":  "package a;\npublic class Sender {\n  public void send() { rest.postForObject(\"http://billing/charge\", x, Y.class); }\n}\n",
		"src/main/resources/beans.xml": "<beans><bean id=\"sender\" class=\"a.Sender\"/></beans>\n",
	}, "src/main/java/a/Sender.java")
}

// a client class nothing constructs or names is marked, through the whole reach pass
func TestW10D5UnreferencedClientClassIsMarked(t *testing.T) {
	threeLexicons(t, nil, func(t *testing.T) {
		got := reachSpans(t, map[string]string{
			"src/main.ts": "import { ping } from './pay'\nconst app = express()\napp.get('/x', h)\nping()\napp.listen(80)\n",
			"src/pay.ts":  "export function ping() {}\nexport class PaymentsClient {\n  charge() {\n    return axios.post(\"https://pay.acme.io/charge\")\n  }\n}\n",
		}, "src/pay.ts")
		if !strings.Contains(got, "PaymentsClient") {
			t.Errorf("a class nothing names must be marked: %s", got)
		}
	})
}

// ---- D6 ----

func TestW10D6MiddlewareAfterPrefixIsNoRoute(t *testing.T) {
	// "base" is left unpoisoned: made a route head, it opens a region of its own, which is a limit of a poisoned head word
	wantW9(t, []string{"guard"}, map[string]string{
		"a.ts": "const app = new Crate().base(\"/api\").use(guard)\napp.get(\"/x\", h)\napp.boot(80)\n",
	}, "GET /api/x")
}

func TestW10D6MiddlewareLambdaAfterPrefixIsNoRoute(t *testing.T) {
	wantW9(t, []string{"base"}, map[string]string{
		"a.ts": "const app = new Crate()\napp.boot(80)\napp.route(\"/api\").use((req, res, next) => next())\napp.get(\"/api/x\", h)\n",
	}, "GET /api/x")
}

// ---- cost: a dense table with many claims ----

func denseTable(verbs bool) map[string]string {
	var b strings.Builder
	b.WriteString("export const table = {\n  lead: \"/v1\",\n  rows: [\n")
	for i := 0; i < 3000; i++ {
		if verbs {
			fmt.Fprintf(&b, "    { at: \"/things/t%d\", verbs: [\"GET\"], run: h%d, tag: \"things\" },\n", i, i)
		} else {
			fmt.Fprintf(&b, "    { at: \"/things/t%d\", run: h%d, tag: \"things\" },\n", i, i)
		}
	}
	b.WriteString("  ],\n}\n")
	return map[string]string{"src/loader.ts": "import { table } from './table'\nfor (const row of table.rows) {\n  hub.enrol(table.lead + row.at, row.run, row.verbs)\n}\n", "src/table.ts": b.String()}
}

func denseClaims() map[string][]graph.Fact {
	var cs []graph.Fact
	for i := 0; i < 600; i++ {
		cs = append(cs, claim("GET", fmt.Sprintf("/v1/things/t%d", i*5), 4+i*5))
	}
	return map[string][]graph.Fact{"src/table.ts": cs}
}

// 600 claims the file does not back (no verb, no handler call): each is judged on the anchor and the evidence of its
// line, never on a pass over the whole file. The W9 tree answers this file in under a second.
func TestW10PerfClaimsOnADenseTableAreJudgedByTheirLine(t *testing.T) {
	st := time.Now()
	got := claimed(t, denseTable(false), denseClaims())
	took := time.Since(st)
	if len(got) != 0 {
		t.Errorf("kept %d claims of a table with no registration", len(got))
	}
	if took > 3*time.Second {
		t.Errorf("600 unbacked claims on a 3000-row table took %v", took)
	}
}

// the same table with its verbs: every claim is kept, the cost of a kept claim is its own
func TestW10PerfClaimsOnADenseTableAreKept(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 600 endpoints")
	}
	got := claimed(t, denseTable(true), denseClaims())
	if len(got) != 600 {
		t.Errorf("kept %d of 600 claims", len(got))
	}
}

// ---- ledger rows and entry points, through the whole pipeline ----

func ledgerHas(code string) bool {
	for _, r := range lastLedger {
		if strings.Contains(r, code) {
			return true
		}
	}
	return false
}

// an ANY claim that names a mount, beside the routes under it, is dropped with its own row
func TestW10D1AnyClaimNamingAMountHasItsRow(t *testing.T) {
	defer lexicon.UseForTest(lexicon.Default())()
	table := "export const table = {\n  lead: \"/v1/things\",\n  rows: [{ at: \"/a\", verbs: [\"GET\"], run: H }],\n}\n"
	got := claimed(t, map[string]string{"src/loader.ts": w10Loader, "src/table.ts": table, "src/main.ts": w10Server},
		map[string][]graph.Fact{"src/table.ts": {claim("ANY", "/v1/things", 2), claim("GET", "/v1/things/a", 3)}})
	if strings.Join(got, "|") != "GET /health|GET /v1/things/a" {
		t.Errorf("got %q", got)
	}
	if !ledgerHas("W10-EP-PREFIX-AS-ROUTE") {
		t.Errorf("no W10-EP-PREFIX-AS-ROUTE row: %q", lastLedger)
	}
}

// a unit with no entry point the reader knows keeps its routes and says so
func TestW10D5UnitWithNoEntryPointKeepsItsRoutesAndSaysSo(t *testing.T) {
	threeLexicons(t, nil, func(t *testing.T) {
		got, tbl := engineRoutes(t, map[string]string{
			"src/lib.ts": "export function register(app) {\n  app.get(\"/x\", h)\n}\n",
		})
		if len(got) != 1 || !strings.HasPrefix(got[0], "GET /x") {
			t.Errorf("routes = %q", got)
		}
		found := false
		for _, l := range tbl.RouteModel.Ledger {
			found = found || l.Code == graph.CodeReachNoRoot
		}
		if !found {
			t.Errorf("no %s row: %+v", graph.CodeReachNoRoot, tbl.RouteModel.Ledger)
		}
	})
}

// an annotated handler type nothing names is an entry: the framework reads it
func TestW10D5AnnotatedTypeNothingNamesIsServed(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main/java/a/Main.java":  "package a;\npublic class Main {\n  public static void main(String[] args) { Boot.run(args); }\n}\n",
		"src/main/java/a/Users.java": "package a;\n@RestController\npublic class Users {\n  @GetMapping(\"/users\")\n  public String list() { return \"\"; }\n}\n",
	}, "GET /users")
}

// a type that extends a type of another library is an entry: the library calls it
func TestW10D5TypeWithASupertypeNothingNamesIsServed(t *testing.T) {
	wantReach(t, nil, map[string]string{
		"src/main/java/a/Main.java":    "package a;\npublic class Main {\n  public static void main(String[] args) { Boot.run(args); }\n}\n",
		"src/main/java/a/Servlet.java": "package a;\npublic class Servlet extends HttpServlet {\n  @GetMapping(\"/hello\")\n  public String hello() { return \"\"; }\n}\n",
	}, "GET /hello")
}

// a client call inside a type nothing names is no call; the live type's is (reach pass, then the call reader)
func TestW10D5ClientCallInAnUnnamedTypeIsDropped(t *testing.T) {
	threeLexicons(t, nil, func(t *testing.T) {
		files := map[string]string{
			"src/main.ts": "import { Live } from './live'\nnew Live().go()\nconst app = express()\napp.get('/x', h)\napp.listen(80)\n",
			"src/live.ts": "export class Live {\n  go() {\n    return axios.get(\"https://live.acme.io/a\")\n  }\n}\nexport class Old {\n  go() {\n    return axios.get(\"https://old.acme.io/b\")\n  }\n}\n",
		}
		claims := map[string][]graph.Fact{"src/live.ts": {
			{Kind: "http_call", From: "Live", FromType: "provider", Target: "https://live.acme.io/a", Method: "GET", Line: 3},
			{Kind: "http_call", From: "Old", FromType: "provider", Target: "https://old.acme.io/b", Method: "GET", Line: 8},
		}}
		claimed(t, files, claims)
		if !ledgerHas("W9-CALL-UNREACHED") && !ledgerHas("W9-CH-UNREACHED") {
			t.Errorf("no unreached row for the call in the type nothing names: %q", lastLedger)
		}
	})
}
