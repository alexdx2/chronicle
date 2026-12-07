package scan

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// engineRoutes reads the fixture the way a scan does and lists the composed
// routes of the route engine as "VERB /path file:line".
// writeFixture writes the files under a temporary root and lists their names, sorted.
func writeFixture(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var names []string
	for p, body := range files {
		fp := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, p)
	}
	sort.Strings(names)
	return root, names
}

func engineRoutes(t *testing.T, files map[string]string) ([]string, *graph.ConfigHosts) {
	t.Helper()
	root, names := writeFixture(t, files)
	tbl, _ := ReadConfigHosts(root, names)
	load := func(p string) *lexis.File {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			return nil
		}
		return lexis.Scan(p, raw, nil)
	}
	var out []string
	for _, r := range tbl.ComposedRoutes(load) {
		out = append(out, strings.TrimSpace(r.Method+" "+r.Path+" "+r.File+":"+itoaLine(r.Line)))
	}
	sort.Strings(out)
	return out, tbl
}

// engineHas checks that every wanted "VERB /path" is among the composed routes of a file (any line).
func engineHas(t *testing.T, files map[string]string, file string, want ...string) {
	t.Helper()
	got, tbl := engineRoutes(t, files)
	var mine []string
	for _, g := range got {
		if strings.Contains(g, " "+file+":") {
			mine = append(mine, strings.Join(strings.Fields(g)[:2], " "))
		}
	}
	sort.Strings(mine)
	sort.Strings(want)
	if strings.Join(mine, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got %q\nwant %q\nnotes: %s", file, mine, want, notes(tbl))
	}
}

func wantRoutes(t *testing.T, files map[string]string, want ...string) {
	t.Helper()
	got, tbl := engineRoutes(t, files)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("routes:\n got %q\nwant %q\nnotes: %s", got, want, notes(tbl))
	}
}

// TestRoutesDir prints what the engine composes for a directory (ROUTES_DIR); a debugging aid.
func TestRoutesDir(t *testing.T) {
	dir := os.Getenv("ROUTES_DIR")
	if dir == "" {
		t.Skip("ROUTES_DIR not set")
	}
	var names []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			if info != nil && info.IsDir() && (info.Name() == ".git" || info.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(names)
	tbl, _ := ReadConfigHosts(dir, names)
	load := func(p string) *lexis.File {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			return nil
		}
		return lexis.Scan(p, raw, nil)
	}
	for _, r := range tbl.ComposedRoutes(load) {
		t.Logf("%s %s %s:%d  in=%s", r.Method, r.Path, r.File, r.Line, r.InFile)
	}
	t.Logf("notes:\n%s", notes(tbl))
	if m := tbl.RouteModel; m != nil {
		for i, n := range m.Nodes {
			t.Logf("node %d %s %s %s own=%v", i, n.Kind, n.File, n.Name, n.Own)
		}
		for _, mt := range m.Mounts {
			t.Logf("mount %d->%d prefix=%v %s:%d", mt.From, mt.To, mt.Prefix, mt.Site.File, mt.Site.Line)
		}
	}
}

// The expectations below are the gold of the per-framework collector tests the engine replaced
// (route_prefixes_test.go, route_prefixes_review_test.go, route_endpoints_test.go); where the old
// pass was wrong or answered differently the line says so.

func TestEngineSpringContextPaths(t *testing.T) {
	ctl := func(name, mapping string) string {
		return "@RestController " + mapping + " class " + name + " {\n @GetMapping(\"/{id}\") String get() { return \"\"; }\n}\n"
	}
	files := map[string]string{
		"orders/pom.xml": "<project/>",
		"orders/src/main/resources/application.yml":      "server:\n  servlet:\n    context-path: /shop\nspring:\n  mvc:\n    servlet:\n      path: /rest\n",
		"orders/src/main/java/OrderController.java":      ctl("OrderController", `@RequestMapping("${api.base}/orders")`),
		"orders/src/main/resources/application-prod.yml": "api:\n  base: /v2\n",
		"billing/pom.xml": "<project/>",
		"billing/src/main/resources/application.properties": "server.port=8080\n",
		"billing/src/main/java/BillController.java":         ctl("BillController", `@RequestMapping("/bills")`),
		"pay/pom.xml": "<project/>",
		"pay/src/main/resources/application-dev.yml":              "server:\n  servlet:\n    context-path: /dev\n",
		"pay/src/main/resources/application-prod.yml":             "server:\n  servlet:\n    context-path: /prod\n",
		"pay/src/main/java/PayController.java":                    ctl("PayController", `@RequestMapping("/pay")`),
		"fallback/pom.xml":                                        "<project/>",
		"fallback/src/main/resources/application-prod.properties": "server.servlet.context-path=/only-profile\n",
		"fallback/src/main/java/F.java":                           ctl("F", `@RequestMapping("/f")`),
		"web/pom.xml":                                             "<project/>",
		"web/src/main/resources/application.yml":                  "spring:\n  webflux:\n    base-path: /flux\n",
		"web/src/main/java/W.java":                                ctl("W", `@RequestMapping("/w")`),
	}
	got, tbl := engineRoutes(t, files)
	for _, w := range []string{
		"GET /shop/rest/v2/orders/{id} orders/src/main/java/OrderController.java:02",
		"GET /bills/{id} billing/src/main/java/BillController.java:02",
		"GET /pay/{id} pay/src/main/java/PayController.java:02", // two profiles disagree: no guess
		"GET /only-profile/f/{id} fallback/src/main/java/F.java:02",
		"GET /flux/w/{id} web/src/main/java/W.java:02",
	} {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %q in %q", w, got)
		}
	}
	if !strings.Contains(notes(tbl), "two different values") {
		t.Errorf("the ambiguity of pay must be noted:\n%s", notes(tbl))
	}
}

func TestEngineJaxrsQuarkusMicronaut(t *testing.T) {
	res := func(p string) string {
		return "import jakarta.ws.rs.*;\n@Path(\"" + p + "\") class Res {\n @GET public String get() { return \"\"; }\n}\n"
	}
	files := map[string]string{
		"shop/pom.xml":                "<project><packaging>war</packaging><build><finalName>shopapp</finalName></build></project>",
		"shop/src/main/java/App.java": "import jakarta.ws.rs.ApplicationPath;\n@ApplicationPath(\"/api\")\npublic class App extends Application {}",
		"shop/src/main/java/Res.java": res("/items"),
		"legacy/pom.xml":              "<project/>",
		"legacy/src/main/webapp/WEB-INF/web.xml": `<web-app>
<servlet><servlet-name>jersey</servlet-name><servlet-class>org.glassfish.jersey.servlet.ServletContainer</servlet-class></servlet>
<servlet-mapping><servlet-name>jersey</servlet-name><url-pattern>/services/*</url-pattern></servlet-mapping>
</web-app>`,
		"legacy/src/main/webapp/WEB-INF/jboss-web.xml": "<jboss-web><context-root>/legacy</context-root></jboss-web>",
		"legacy/src/main/java/Res.java":                res("/things"),
		"qk/pom.xml":                                   "<project/>",
		"qk/src/main/resources/application.properties": "quarkus.http.root-path=/q\nquarkus.rest.path=/rest\n",
		"qk/src/main/java/R.java":                      res("/x"),
		"mn/build.gradle":                              "",
		"mn/src/main/resources/application.yml":        "micronaut:\n  server:\n    context-path: /mn\n",
		"mn/src/main/kotlin/C.kt":                      "@Controller(\"/c\") class C {\n @Get(\"/z\") fun z() = 1\n}\n",
	}
	engineHas(t, files, "shop/src/main/java/Res.java", "GET /shopapp/api/items")
	engineHas(t, files, "legacy/src/main/java/Res.java", "GET /legacy/services/things")
	engineHas(t, files, "qk/src/main/java/R.java", "GET /q/rest/x")
	engineHas(t, files, "mn/src/main/kotlin/C.kt", "GET /mn/c/z")
}

func TestEngineSpringStackAndQuarkusRoutes(t *testing.T) {
	ctx := "server:\n  servlet:\n    context-path: /ctx\n"
	a := "@RestController class A {\n @GetMapping(\"/x\") String x() { return \"\"; }\n}\n"
	files := map[string]string{
		"flux/pom.xml": "<project><dependencies><dependency><artifactId>spring-boot-starter-webflux</artifactId></dependency></dependencies></project>",
		"flux/src/main/resources/application.yml":      ctx,
		"flux/src/main/java/A.java":                    a,
		"fluxg/build.gradle.kts":                       "dependencies { implementation(\"org.springframework.boot:spring-boot-starter-webflux\") }\n",
		"fluxg/src/main/resources/application.yml":     ctx,
		"fluxg/src/main/java/A.java":                   a,
		"mvc/pom.xml":                                  "<project><dependencies><dependency><artifactId>spring-boot-starter-web</artifactId></dependency></dependencies></project>",
		"mvc/src/main/resources/application.yml":       ctx + "spring:\n  webflux:\n    base-path: /flux\n",
		"mvc/src/main/java/A.java":                     a,
		"both/pom.xml":                                 "<project><artifactId>spring-boot-starter-web</artifactId><artifactId>spring-boot-starter-webflux</artifactId></project>",
		"both/src/main/resources/application.yml":      ctx,
		"both/src/main/java/A.java":                    a,
		"plain/pom.xml":                                "<project/>",
		"plain/src/main/resources/application.yml":     ctx,
		"plain/src/main/java/A.java":                   a,
		"qk/pom.xml":                                   "<project/>",
		"qk/src/main/resources/application.properties": "quarkus.http.root-path=/q\nquarkus.rest.path=/rest\n",
		"qk/src/main/java/R.java":                      "import jakarta.ws.rs.*;\n@Path(\"/x\") class R {\n @GET public String g() { return \"\"; }\n}\n",
		"qk/src/main/java/Routes.java":                 "class Routes {\n @Route(path = \"/y\", methods = Route.HttpMethod.GET) void y() {}\n}\n",
	}
	engineHas(t, files, "flux/src/main/java/A.java", "GET /x")
	engineHas(t, files, "fluxg/src/main/java/A.java", "GET /x")
	engineHas(t, files, "mvc/src/main/java/A.java", "GET /ctx/x")
	engineHas(t, files, "both/src/main/java/A.java", "GET /ctx/x")
	engineHas(t, files, "plain/src/main/java/A.java", "GET /ctx/x")
	engineHas(t, files, "qk/src/main/java/R.java", "GET /q/rest/x")
	engineHas(t, files, "qk/src/main/java/Routes.java", "GET /q/y")
}

func TestEngineNest(t *testing.T) {
	files := map[string]string{
		"package.json":                "{}",
		"src/main.ts":                 "const app = await NestFactory.create(AppModule);\napp.setGlobalPrefix('api', { exclude: ['health', { path: 'status', method: RequestMethod.GET }] });\napp.enableVersioning({ type: VersioningType.URI });\n",
		"src/cats/cats.controller.ts": "@Controller({ path: 'cats', version: '1' })\nexport class CatsController {\n  @Get() list() {}\n}",
		"src/dogs/dogs.controller.ts": "@Controller('dogs')\nexport class DogsController {\n  @Get('list') list() {}\n}",
		"src/mixed/m.controller.ts":   "@Controller({ path: 'm', version: '2' })\nexport class M {\n @Version('3') @Get() a() {}\n}",
		"src/health.controller.ts":    "@Controller('health')\nexport class H {\n @Get() h() {}\n}",
		"other/main.ts":               "app.setGlobalPrefix('v9');",
		"other/x.controller.ts":       "@Controller('x') export class X {\n @Get() g() {}\n}",
	}
	engineHas(t, files, "src/dogs/dogs.controller.ts", "GET /api/dogs/list")
	engineHas(t, files, "src/cats/cats.controller.ts", "GET /api/v1/cats")
	engineHas(t, files, "src/health.controller.ts", "GET /health")
	engineHas(t, files, "src/mixed/m.controller.ts", "GET /api/m") // method @Version: no version guess
	engineHas(t, files, "other/x.controller.ts", "GET /v9/x")
}

func TestEngineExpressChains(t *testing.T) {
	files := map[string]string{
		"src/app.js": `const express = require('express');
const app = express();
const api = require('./routes/api');
const health = require('./routes/health');
app.use('/api', api);
app.use('/health', health);
app.listen(3000);
`,
		"src/routes/api.js": `const router = require('express').Router();
const users = require('./users');
router.use('/v1/users', users);
module.exports = router;
`,
		"src/routes/users.js":  "const r = require('express').Router();\nr.get('/', h);\nr.get('/42', h);\nmodule.exports = r;\n",
		"src/routes/health.js": "const r = require('express').Router();\nr.get('/', h);\nmodule.exports = r;\n",
		"src/sub.js":           "const r = require('express').Router();\nr.get('/x', h);\n",
		"src/twice.js":         "const r = require('express').Router();\nr.get('/y', h);\nmodule.exports = r;\n",
		"src/main2.js":         "const app = express();\nconst t = require('./twice');\napp.use('/a', t);\napp.use('/b', t);\n",
	}
	engineHas(t, files, "src/routes/users.js", "GET /api/v1/users", "GET /api/v1/users/42")
	engineHas(t, files, "src/routes/health.js", "GET /health")
	// a router nothing mounts serves nothing (the old pass kept GET /x: the legacy router of lk-users-express)
	engineHas(t, files, "src/sub.js")
	// a router mounted twice is served twice (the old pass refused to guess and noted it)
	engineHas(t, files, "src/twice.js", "GET /a/y", "GET /b/y")
}

func TestEngineFastifyHonoNext(t *testing.T) {
	files := map[string]string{
		"srv/app.ts":                      "const fastify = Fastify();\nimport orders from './orders';\nfastify.register(orders, { prefix: '/orders-api' });\nfastify.listen({port:1});\n",
		"srv/orders.ts":                   "export default async function (f) { f.get('/', h); }\n",
		"hono/index.ts":                   "import users from './users';\nconst app = new Hono();\napp.route('/users', users);\nexport default app;\n",
		"hono/users.ts":                   "const users = new Hono();\nusers.get('/', c => c.json([]));\nexport default users;\n",
		"web/next.config.mjs":             "export default { basePath: '/docs' };\n",
		"web/app/api/ping/route.ts":       "export async function GET() {}\n",
		"web/app/api/items/[id]/route.ts": "export async function DELETE() {}\nexport const POST = async () => {};\n",
		"web/lib/util.ts":                 "export const x = 1;\n",
	}
	engineHas(t, files, "srv/orders.ts", "GET /orders-api")
	engineHas(t, files, "hono/users.ts", "GET /users")
	engineHas(t, files, "web/app/api/ping/route.ts", "GET /docs/api/ping")
	engineHas(t, files, "web/app/api/items/[id]/route.ts", "DELETE /docs/api/items/{id}", "POST /docs/api/items/{id}")
}

func TestEngineRouterOwnPrefixAndRoot(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		file  string
		want  string
	}{
		{"koa", map[string]string{
			"main.ts":  "import Router from '@koa/router';\nimport users from './users';\nconst app = new Koa();\nconst api = new Router({ prefix: '/api' });\napi.use('/users', users.routes());\napp.use(api.routes());\napp.listen(3000);\n",
			"users.ts": "const users = new Router();\nusers.get('/:id', h);\nexport default users;\n",
		}, "users.ts", "GET /api/users/:id"},
		{"hono", map[string]string{
			"index.ts": "import books from './books';\nconst app = new Hono().basePath('/api');\napp.route('/books', books);\nexport default app;\n",
			"books.ts": "const books = new Hono();\nbooks.get('/', h);\nexport default books;\n",
		}, "books.ts", "GET /api/books"},
		{"express", map[string]string{
			"app.js":   "const express = require('express');\nconst users = require('./users');\nconst app = express();\nconst api = express.Router();\napi.use('/users', users);\napp.use('/api', api);\napp.listen(3000);\n",
			"users.js": "const r = require('express').Router();\nr.get('/', h);\nmodule.exports = r;\n",
		}, "users.js", "GET /api/users"},
		{"constant", map[string]string{
			"src/consts.ts": "export const API_PREFIX = '/api/v2';\n",
			"src/app.ts":    "const app = express();\nconst users = require('./users');\nconst cors = require('cors');\napp.use(API_PREFIX, users);\napp.use(cors, users2);\napp.listen(1);\n",
			"src/users.ts":  "const r = require('express').Router();\nr.get('/u', h);\nmodule.exports = r;\n",
		}, "src/users.ts", "GET /api/v2/u"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { engineHas(t, c.files, c.file, c.want) })
	}
}

func TestEngineFastifyPluginWrapped(t *testing.T) {
	files := map[string]string{
		"srv/app.ts":    "const fastify = Fastify();\nimport orders from './orders';\nimport shared from './shared';\nfastify.register(orders, { prefix: '/orders-api' });\nfastify.register(shared, { prefix: '/shared-api' });\nfastify.listen({port:1});\n",
		"srv/orders.ts": "export default async function (f) { f.get('/', h); }\n",
		"srv/shared.ts": "import fp from 'fastify-plugin';\nexport default fp(async function (f) { f.get('/s', h); });\n",
	}
	engineHas(t, files, "srv/orders.ts", "GET /orders-api")
	engineHas(t, files, "srv/shared.ts", "GET /s")
}

func TestEngineNonLiteralNeverAPrefix(t *testing.T) {
	files := map[string]string{
		"node/package.json": `{"name":"node"}`,
		"node/src/main.ts": "import express from 'express'\nimport usersRouter from './users'\nimport adminRouter from './admin'\nimport opsRouter from './ops'\n" +
			"const app = express()\nconst BASE = process.env.API_BASE\n" +
			"app.use(BASE, usersRouter)\n" +
			"app.use(process.env.ADMIN_BASE, adminRouter)\n" +
			"app.use(`${process.env.ROOT}/v2`, opsRouter)\n",
		"node/src/users.ts": "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",
		"node/src/admin.ts": "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",
		"node/src/ops.ts":   "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",

		"nest/package.json":           `{"name":"nest"}`,
		"nest/src/main.ts":            "import { NestFactory } from '@nestjs/core'\nasync function boot() {\n  const app = await NestFactory.create(AppModule)\n  app.setGlobalPrefix(process.env.GLOBAL_PREFIX)\n  await app.listen(3000)\n}\n",
		"nest/src/cats.controller.ts": "import { Controller, Get } from '@nestjs/common'\n@Controller('cats')\nexport class Cats {\n  @Get('me') me() {}\n}\n",

		"fast/package.json":  `{"name":"fast"}`,
		"fast/src/app.ts":    "import Fastify from 'fastify'\nimport plugin from './plugin'\nconst fastify = Fastify()\nfastify.register(plugin, { prefix: process.env.API_PREFIX })\nfastify.register(plugin, { prefix: PREFIX_FROM_NOWHERE })\n",
		"fast/src/plugin.ts": "import { FastifyPluginAsync } from 'fastify'\nconst p: FastifyPluginAsync = async (f) => { f.get('/me', h) }\nexport default p\n",
	}
	engineHas(t, files, "node/src/users.ts", "GET /me")
	engineHas(t, files, "node/src/admin.ts", "GET /me")
	engineHas(t, files, "node/src/ops.ts", "GET /me")
	engineHas(t, files, "nest/src/cats.controller.ts", "GET /cats/me")
	engineHas(t, files, "fast/src/plugin.ts", "GET /me")
}

func TestEngineKtor(t *testing.T) {
	files := map[string]string{
		"build.gradle.kts":                    "",
		"src/main/resources/application.conf": "ktor {\n  deployment {\n    port = 8080\n    rootPath = \"/svc\"\n  }\n}\n",
		"src/main/kotlin/plugins/Routing.kt": `package p
fun Application.configureRouting() {
    routing {
        route("/api") {
            damageRoutes()
            route("/v1") {
                itemRoutes()
            }
        }
    }
}
`,
		"src/main/kotlin/damage/DamageRoutes.kt": `package d
fun Route.damageRoutes(repository: DamageRepository = InMemoryDamageRepository()) {
    route("/v2/damages") {
        get { call.respond(1) }
        get("/{damageId}") { call.respond(2) }
    }
}
`,
		"src/main/kotlin/Items.kt": "fun Route.itemRoutes() {\n  get(\"/items\") { }\n}\n",
	}
	engineHas(t, files, "src/main/kotlin/damage/DamageRoutes.kt", "GET /svc/api/v2/damages", "GET /svc/api/v2/damages/{damageId}")
	engineHas(t, files, "src/main/kotlin/Items.kt", "GET /svc/api/v1/items")
}

func TestEngineJaxrsSubResource(t *testing.T) {
	files := map[string]string{
		"pom.xml":                                "<project/>",
		"src/main/webapp/WEB-INF/jboss-web.xml":  "<jboss-web><context-root>/claims</context-root></jboss-web>",
		"src/main/java/a/ClaimsApplication.java": claimsApp,
		"src/main/java/a/ClaimsResource.java":    claimsResource,
		"src/main/java/a/DocumentsResource.java": documentsResource,
	}
	engineHas(t, files, "src/main/java/a/ClaimsResource.java", "GET /claims/api/claims", "POST /claims/api/claims")
	engineHas(t, files, "src/main/java/a/DocumentsResource.java", "GET /claims/api/claims/{claimId}/documents", "POST /claims/api/claims/{claimId}/documents")
}

// A locator that returns a class declared twice composes nothing.
func TestEngineJaxrsAmbiguousLocator(t *testing.T) {
	files := map[string]string{
		"pom.xml":                                "<project/>",
		"src/main/java/a/ClaimsResource.java":    claimsResource,
		"src/main/java/a/DocumentsResource.java": documentsResource,
		"src/main/java/b/DocumentsResource.java": documentsResource,
	}
	got, _ := engineRoutes(t, files)
	for _, g := range got {
		if strings.Contains(g, "documents") && !strings.HasPrefix(g, "/") { // the locator itself has no verb
			t.Errorf("composed from an ambiguous locator: %s", g)
		}
	}
}

const policiesApiFx = `package api;
import org.springframework.web.bind.annotation.*;

public interface PoliciesApi {
    @RequestMapping(method = RequestMethod.GET, value = "/policies/{policyId}")
    default ResponseEntity<Policy> getPolicy(String policyId) { return null; }

    @RequestMapping(method = RequestMethod.POST, value = "/policies")
    default ResponseEntity<Policy> createPolicy(NewPolicy p) { return null; }
}
`

const policiesControllerFx = `package c;
@RestController
public class PoliciesController implements PoliciesApi {
    @Override
    public ResponseEntity<Policy> getPolicy(String policyId) {
        return null;
    }

    @Override
    public ResponseEntity<Policy> createPolicy(NewPolicy newPolicy) {
        return null;
    }
}
`

// lk-openapi-first: the controller implements a generated interface that carries the mappings.
func TestEngineInterfaceMappings(t *testing.T) {
	files := map[string]string{
		"build.gradle.kts":                      "",
		"src/main/resources/application.yml":    "server:\n  servlet:\n    context-path: /insurance\n",
		"generated/api/PoliciesApi.java":        policiesApiFx,
		"src/main/java/PoliciesController.java": policiesControllerFx,
	}
	engineHas(t, files, "generated/api/PoliciesApi.java", "GET /insurance/policies/{policyId}", "POST /insurance/policies")
	_, tbl := engineRoutes(t, files)
	for _, s := range tbl.RouteModel.Sites {
		if s.Serve == nil || s.Serve.File != "src/main/java/PoliciesController.java" {
			t.Errorf("the controller's override is the line that serves the route: %+v", s.Serve)
		}
	}
}

// A declaration with no implementation in the repository is a client, not a route.
func TestEngineBodylessInterfaceWithoutImplementationIsAClient(t *testing.T) {
	files := map[string]string{
		"build.gradle.kts":               "",
		"src/main/java/UsersClient.java": "public interface UsersClient {\n @GetMapping(\"/users/{id}\") User get(String id);\n}\n",
	}
	got, _ := engineRoutes(t, files)
	if len(got) != 0 {
		t.Errorf("a client declaration served routes: %q", got)
	}
}

func TestEngineWebFluxFunctionalNesting(t *testing.T) {
	files := map[string]string{
		"pom.xml":                            "<project/>",
		"src/main/resources/application.yml": "spring:\n  webflux:\n    base-path: /tariff\n",
		"src/main/java/R.java": `@Configuration
public class R {
    @Bean
    public RouterFunction<ServerResponse> routes(Handler handler) {
        return RouterFunctions.route()
                .nest(path("/api"), b -> b
                        .nest(path("/rates"), rates -> rates
                                .GET("/{zone}", handler::a)
                                .GET("/{zone}/history", handler::b)
                                .POST("", handler::c)))
                .build();
    }
}
`,
	}
	engineHas(t, files, "src/main/java/R.java", "GET /tariff/api/rates/{zone}", "GET /tariff/api/rates/{zone}/history", "POST /tariff/api/rates")
}

func TestEngineServletTable(t *testing.T) {
	files := map[string]string{
		"pom.xml": "<project/>",
		"src/main/webapp/WEB-INF/web.xml": `<web-app>
<servlet><servlet-name>csv</servlet-name><servlet-class>com.x.CsvServlet</servlet-class></servlet>
<servlet-mapping><servlet-name>csv</servlet-name><url-pattern>/export/csv</url-pattern></servlet-mapping>
</web-app>`,
		"src/main/java/com/x/CsvServlet.java":  "public class CsvServlet extends HttpServlet {\n protected void doGet(Req r, Resp p) {}\n}\n",
		"src/main/java/com/x/PingServlet.java": "@WebServlet(\"/ping\")\npublic class PingServlet extends HttpServlet {\n protected void doGet(Req r, Resp p) {}\n}\n",
		"src/main/java/com/x/Unmapped.java":    "public class Unmapped extends HttpServlet {\n protected void doGet(Req r, Resp p) {}\n}\n",
	}
	engineHas(t, files, "src/main/java/com/x/CsvServlet.java", "GET /export/csv")
	engineHas(t, files, "src/main/java/com/x/PingServlet.java", "GET /ping")
	engineHas(t, files, "src/main/java/com/x/Unmapped.java")
}

func TestEngineVerbFormsAndSiteNoise(t *testing.T) {
	files := map[string]string{
		"src/server.ts": `router.route('POST', '/twilio/incoming', handler)
registerApi(router.route)
app.route('/r').get(h).post(h2)
fastify.route({ method: 'GET', url: '/z', handler })
const v = cache.get('/not-a-route')
`,
	}
	engineHas(t, files, "src/server.ts", "POST /twilio/incoming", "GET /r", "POST /r", "GET /z")
}
