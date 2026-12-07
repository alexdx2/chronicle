package scan

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// routeFixture writes files under a temp dir and reads the config table the way
// a scan does.
func routeFixture(t *testing.T, files map[string]string) *graph.ConfigHosts {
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
	tbl, _ := ReadConfigHosts(root, names)
	return tbl
}

type routeCase struct {
	file, in, want string
}

func checkRoutes(t *testing.T, tbl *graph.ConfigHosts, cases []routeCase) {
	t.Helper()
	for _, c := range cases {
		got := tbl.ApplyRoutePrefix(c.file, c.in)
		if got.Path != c.want {
			t.Errorf("%s %s: got %q, want %q (note %q)", c.file, c.in, got.Path, c.want, got.Note)
		}
		if got.Path != c.in && len(got.Sites) == 0 {
			t.Errorf("%s %s: prefix applied without evidence", c.file, c.in)
		}
		for _, s := range got.Sites {
			if s.File == "" || s.Line == 0 || s.Text == "" {
				t.Errorf("%s %s: incomplete site %+v", c.file, c.in, s)
			}
		}
	}
}

func notes(tbl *graph.ConfigHosts) string {
	var b strings.Builder
	for _, n := range tbl.RouteNotes {
		b.WriteString(n.Framework + ": " + n.File + ": " + n.Reason + "\n")
	}
	return b.String()
}

func TestRoutePrefixSpring(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"orders/pom.xml": "<project/>",
		"orders/src/main/resources/application.yml":      "server:\n  servlet:\n    context-path: /shop\nspring:\n  mvc:\n    servlet:\n      path: /rest\n",
		"orders/src/main/java/OrderController.java":      `@RestController @RequestMapping("${api.base}/orders") class OrderController {}`,
		"orders/src/main/resources/application-prod.yml": "api:\n  base: /v2\n",
		"billing/pom.xml": "<project/>",
		"billing/src/main/resources/application.properties": "server.port=8080\n",
		"billing/src/main/java/BillController.java":         "class BillController {}",
		"pay/pom.xml": "<project/>",
		"pay/src/main/resources/application-dev.yml":              "server:\n  servlet:\n    context-path: /dev\n",
		"pay/src/main/resources/application-prod.yml":             "server:\n  servlet:\n    context-path: /prod\n",
		"pay/src/main/java/PayController.java":                    "class PayController {}",
		"fallback/pom.xml":                                        "<project/>",
		"fallback/src/main/resources/application-prod.properties": "server.servlet.context-path=/only-profile\n",
		"fallback/src/main/java/F.java":                           "class F {}",
		"web/pom.xml":                                             "<project/>",
		"web/src/main/resources/application.yml":                  "spring:\n  webflux:\n    base-path: /flux\n",
		"web/src/main/java/W.java":                                "class W {}",
	})
	checkRoutes(t, tbl, []routeCase{
		{"orders/src/main/java/OrderController.java", "/orders", "/shop/rest/orders"},
		{"orders/src/main/java/OrderController.java", "/shop/rest/orders", "/shop/rest/orders"}, // idempotent
		{"orders/src/main/java/OrderController.java", "/${api.base}/orders", "/shop/rest/v2/orders"},
		{"billing/src/main/java/BillController.java", "/bills", "/bills"},
		{"pay/src/main/java/PayController.java", "/pay", "/pay"}, // two profiles disagree: no guess
		{"fallback/src/main/java/F.java", "/f", "/only-profile/f"},
		{"web/src/main/java/W.java", "/w", "/flux/w"},
	})
	if !strings.Contains(notes(tbl), "two different values") {
		t.Errorf("the ambiguity of pay must be noted:\n%s", notes(tbl))
	}
}

func TestRoutePrefixJaxrsQuarkusMicronaut(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"shop/pom.xml":                "<project><packaging>war</packaging><build><finalName>shopapp</finalName></build></project>",
		"shop/src/main/java/App.java": "@ApplicationPath(\"/api\")\npublic class App extends Application {}",
		"shop/src/main/java/Res.java": "@Path(\"/items\") class Res {}",
		"legacy/pom.xml":              "<project/>",
		"legacy/src/main/webapp/WEB-INF/web.xml": `<web-app>
<servlet><servlet-name>jersey</servlet-name><servlet-class>org.glassfish.jersey.servlet.ServletContainer</servlet-class></servlet>
<servlet-mapping><servlet-name>jersey</servlet-name><url-pattern>/services/*</url-pattern></servlet-mapping>
</web-app>`,
		"legacy/src/main/webapp/WEB-INF/jboss-web.xml": "<jboss-web><context-root>/legacy</context-root></jboss-web>",
		"legacy/src/main/java/Res.java":                "@Path(\"/things\") class Res {}",
		"qk/pom.xml":                                   "<project/>",
		"qk/src/main/resources/application.properties": "quarkus.http.root-path=/q\nquarkus.rest.path=/rest\n",
		"qk/src/main/java/R.java":                      "@Path(\"/x\") class R {}",
		"mn/build.gradle":                              "",
		"mn/src/main/resources/application.yml":        "micronaut:\n  server:\n    context-path: /mn\n",
		"mn/src/main/kotlin/C.kt":                      "@Controller(\"/c\") class C",
	})
	checkRoutes(t, tbl, []routeCase{
		{"shop/src/main/java/Res.java", "/items", "/shopapp/api/items"},
		{"legacy/src/main/java/Res.java", "/things", "/legacy/services/things"},
		{"qk/src/main/java/R.java", "/x", "/q/rest/x"},
		{"mn/src/main/kotlin/C.kt", "/c", "/mn/c"},
	})
}

func TestRoutePrefixNest(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"package.json":                "{}",
		"src/main.ts":                 "const app = await NestFactory.create(AppModule);\napp.setGlobalPrefix('api', { exclude: ['health', { path: 'status', method: RequestMethod.GET }] });\napp.enableVersioning({ type: VersioningType.URI });\n",
		"src/cats/cats.controller.ts": "@Controller({ path: 'cats', version: '1' })\nexport class CatsController {}",
		"src/dogs/dogs.controller.ts": "@Controller('dogs')\nexport class DogsController {}",
		"src/mixed/m.controller.ts":   "@Controller({ path: 'm', version: '2' })\nexport class M { @Version('3') @Get() a() {} }",
		"src/health.controller.ts":    "@Controller('health')\nexport class H {}",
		"other/main.ts":               "app.setGlobalPrefix('v9');",
		"other/x.controller.ts":       "@Controller('x') export class X {}",
	})
	checkRoutes(t, tbl, []routeCase{
		{"src/dogs/dogs.controller.ts", "/dogs/list", "/api/dogs/list"},
		{"src/dogs/dogs.controller.ts", "/api/dogs/list", "/api/dogs/list"},
		{"src/cats/cats.controller.ts", "/cats", "/api/v1/cats"},
		{"src/health.controller.ts", "/health", "/health"},
		{"src/mixed/m.controller.ts", "/m", "/api/m"}, // method @Version: no version guess
		{"other/x.controller.ts", "/x", "/v9/x"},
	})
}

func TestRoutePrefixExpressChains(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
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
		"src/routes/users.js":  "const r = require('express').Router();\nr.get('/', h);\nmodule.exports = r;\n",
		"src/routes/health.js": "const r = require('express').Router();\nr.get('/', h);\nmodule.exports = r;\n",
		"src/orphan.js":        "const router = require('express').Router();\nconst sub = require('./sub');\nrouter.use('/o', sub);\n",
		"src/sub.js":           "const r = require('express').Router();\n",
		"src/twice.js":         "const r = require('express').Router();\n",
		"src/main2.js":         "const app = express();\nconst t = require('./twice');\napp.use('/a', t);\napp.use('/b', t);\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"src/routes/users.js", "/", "/api/v1/users"},
		{"src/routes/users.js", "/42", "/api/v1/users/42"},
		{"src/routes/health.js", "/", "/health"},
		{"src/sub.js", "/x", "/x"},
		{"src/twice.js", "/x", "/x"},
	})
	if !strings.Contains(notes(tbl), "two different prefixes") {
		t.Errorf("a router mounted twice must be noted:\n%s", notes(tbl))
	}
}

func TestRoutePrefixFastifyHonoNext(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"srv/app.ts":                "const fastify = Fastify();\nimport orders from './orders';\nfastify.register(orders, { prefix: '/orders-api' });\nfastify.listen({port:1});\n",
		"srv/orders.ts":             "export default async function (f) { f.get('/', h); }\nconst x = fastifyPlugin;\n",
		"hono/index.ts":             "import users from './users';\nconst app = new Hono();\napp.route('/users', users);\nexport default app;\n",
		"hono/users.ts":             "const users = new Hono();\nusers.get('/', c => c.json([]));\nexport default users;\n",
		"web/next.config.mjs":       "export default { basePath: '/docs' };\n",
		"web/app/api/ping/route.ts": "export async function GET() {}\n",
		"web/pages/api/hello.ts":    "export default function h() {}\n",
		"web/lib/util.ts":           "export const x = 1;\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"srv/orders.ts", "/", "/orders-api"},
		{"hono/users.ts", "/", "/users"},
		{"web/app/api/ping/route.ts", "/api/ping", "/docs/api/ping"},
		{"web/pages/api/hello.ts", "/api/hello", "/docs/api/hello"},
		{"web/lib/util.ts", "/x", "/x"},
	})
}

func TestRoutePrefixPython(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"app/main.py": `from fastapi import FastAPI
from app.routers import users
from app.routers.items import router as items_router
from app.core.config import settings
app = FastAPI()
app.include_router(users.router, prefix="/api")
app.include_router(items_router, prefix=settings.API_V1_STR)
`,
		"app/routers/users.py": "from fastapi import APIRouter\nrouter = APIRouter(prefix='/users')\n",
		"app/routers/items.py": "from fastapi import APIRouter\nrouter = APIRouter()\n",
		"app/core/config.py":   "class Settings:\n    API_V1_STR: str = \"/api/v1\"\nsettings = Settings()\n",
		"flask/app.py": `from flask import Flask
from .views import bp
app = Flask(__name__)
app.register_blueprint(bp, url_prefix='/v2')
`,
		"flask/views.py": "from flask import Blueprint\nbp = Blueprint('x', __name__, url_prefix='/own')\n",
		"dj/urls.py": `from django.urls import path, include
urlpatterns = [path('api/', include('shop.urls')), re_path(r'^legacy/(?P<x>\d+)/', include('old.urls'))]
`,
		"dj/shop/urls.py": "from django.urls import path\nurlpatterns = [path('orders/', v)]\n",
		"dj/old/urls.py":  "urlpatterns = []\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"app/routers/users.py", "/users/{id}", "/api/users/{id}"},
		{"app/routers/items.py", "/items", "/api/v1/items"},
		{"flask/views.py", "/own/list", "/v2/list"},
		{"dj/shop/urls.py", "/orders/", "/api/orders"},
	})
}

func TestRoutePrefixGo(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"go.mod": "module example.com/svc\n",
		"main.go": `package main
import (
	"net/http"
	"example.com/svc/internal/orders"
	"example.com/svc/internal/users"
	"example.com/svc/internal/pay"
	"github.com/go-chi/chi/v5"
	"github.com/gin-gonic/gin"
)
func main() {
	r := chi.NewRouter()
	r.Mount("/orders", orders.Routes())
	r.Route("/v1", func(r chi.Router) {
		pay.Register(r)
	})
	g := gin.Default()
	api := g.Group("/api")
	v1 := api.Group("/v1")
	users.Register(v1)
	http.ListenAndServe(":80", r)
}
`,
		"internal/orders/routes.go": "package orders\nfunc Routes() chi.Router { r := chi.NewRouter(); r.Get(\"/\", h); return r }\n",
		"internal/users/routes.go":  "package users\nfunc Register(g *gin.RouterGroup) { g.GET(\"/users\", h) }\n",
		"internal/pay/routes.go":    "package pay\nfunc Register(r chi.Router) { r.Get(\"/pay\", h) }\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"internal/orders/routes.go", "/", "/orders"},
		{"internal/users/routes.go", "/users", "/api/v1/users"},
		{"internal/pay/routes.go", "/pay", "/v1/pay"},
	})
}

func TestRoutePrefixGoStripPrefix(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"go.mod": "module example.com/svc\n",
		"main.go": `package main
import (
	"net/http"
	"example.com/svc/api"
)
func main() {
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", api.Handler()))
	http.ListenAndServe(":80", mux)
}
`,
		"api/h.go": "package api\nimport \"net/http\"\nfunc Handler() http.Handler { m := http.NewServeMux(); m.HandleFunc(\"/ping\", p); return m }\n",
	})
	checkRoutes(t, tbl, []routeCase{{"api/h.go", "/ping", "/api/ping"}})
}

func TestRoutePrefixNet(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"Api/Api.csproj": "<Project/>",
		"Api/Program.cs": `var builder = WebApplication.CreateBuilder(args);
var app = builder.Build();
app.UsePathBase("/svc");
var api = app.MapGroup("/api");
api.MapOrders();
app.Run();
`,
		"Api/OrdersEndpoints.cs":             "public static class OrdersEndpoints { public static RouteGroupBuilder MapOrders(this RouteGroupBuilder g) { g.MapGet(\"/orders\", H); return g; } }\n",
		"Api/Controllers/ItemsController.cs": "[ApiController]\n[ApiVersion(\"1.0\")]\n[Route(\"api/v{version:apiVersion}/[controller]\")]\npublic class ItemsController {}\n",
		"Api/Controllers/Plain.cs":           "public class Plain {}\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"Api/OrdersEndpoints.cs", "/orders", "/svc/api/orders"},
		{"Api/Controllers/ItemsController.cs", "/api/v{version:apiVersion}/items", "/svc/api/v1/items"},
		{"Api/Controllers/Plain.cs", "/p", "/svc/p"},
	})
}

func TestRoutePrefixLaravel(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"bootstrap/app.php": "return Application::configure()\n    ->withRouting(\n        web: __DIR__.'/../routes/web.php',\n        api: __DIR__.'/../routes/api.php',\n    )\n",
		"routes/api.php":    "<?php Route::get('/users', fn() => 1);\n",
		"routes/web.php":    "<?php Route::get('/', fn() => 1);\n",
		"old/app/Providers/RouteServiceProvider.php": "Route::prefix('rest')\n    ->middleware('api')\n    ->group(base_path('routes/api.php'));\n",
		"old/routes/api.php":                         "<?php\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"routes/api.php", "/users", "/api/users"},
		{"routes/web.php", "/", "/"},
		{"old/routes/api.php", "/u", "/rest/u"},
	})
}

func TestRoutePrefixLaravelCustomPrefix(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"bootstrap/app.php": "->withRouting(\n api: __DIR__.'/../routes/api.php',\n apiPrefix: 'v1',\n)\n",
		"routes/api.php":    "<?php\n",
	})
	checkRoutes(t, tbl, []routeCase{{"routes/api.php", "/u", "/v1/u"}})
}

func TestGatewayKong(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"gw/kong.yml": `_format_version: "3.0"
services:
  - name: orders
    url: http://orders:8080
    routes:
      - name: orders-route
        paths:
          - /api/orders
          - ~/regex/.*
  - name: billing
    host: billing
    port: 9000
    routes:
      - name: bill
        paths: [/api/bill]
routes:
  - name: top
    service: orders
    paths:
      - /top
`,
	})
	got := map[string]string{}
	for _, r := range tbl.Routes {
		for _, p := range r.Paths {
			got[p.Pattern] = r.URI
		}
	}
	want := map[string]string{"/api/orders": "http://orders:8080", "/api/bill": "http://billing:9000", "/top": "http://orders:8080"}
	if len(got) != len(want) {
		t.Fatalf("routes = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s -> %q, want %q", k, got[k], v)
		}
	}
	for _, r := range tbl.Routes {
		if r.URILine == 0 || r.Paths[0].Line == 0 {
			t.Errorf("route without lines: %+v", r)
		}
	}
}

func TestGatewayNginx(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"nginx/nginx.conf": `http {
  upstream orders_up {
    server orders:8080;
  }
  server {
    location /api/orders/ {
      proxy_pass http://orders_up;
    }
    location = /health {
      proxy_pass http://billing:9000/health;
    }
    location ~ ^/regex/ {
      proxy_pass http://regex:1;
    }
    location /dyn/ {
      proxy_pass http://$backend;
    }
    # location /old/ { proxy_pass http://old:1; }
    location / {
      proxy_pass http://frontend:80;
    }
  }
}
`,
	})
	got := map[string]graph.GatewayRoute{}
	for _, r := range tbl.Routes {
		got[r.Paths[0].Pattern] = r
	}
	if len(got) != 2 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	if r := got["/api/orders/"]; r.URI != "http://orders:8080" || r.URIText != "orders:8080" || r.URILine != 3 || r.Paths[0].Line != 6 {
		t.Errorf("upstream route = %+v", r)
	}
	if r := got["/health"]; r.URI != "http://billing:9000/health" || r.URILine != 10 {
		t.Errorf("direct route = %+v", r)
	}
}

func TestStringConstantsAcrossLanguages(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"j/Topics.java": "public final class Topics {\n  public static final String ORDER_CREATED = \"orders.created\";\n  static final String NOT = \"has space\";\n}\n",
		"k/Topics.kt":   "object KTopics {\n  const val PAID = \"payments.paid\"\n}\n",
		"c/Topics.cs":   "static class CTopics { public const string Shipped = \"orders.shipped\"; }\n",
		"t/topics.ts":   "export const ORDER_TOPIC = 'orders.ts';\nexport const Topics = { A: 'a.topic', B: \"b.topic\" };\nexport enum E { X = 'x.topic' }\n",
		"p/consts.py":   "ORDER_TOPIC = 'orders.py'\nclass T:\n    PAID = 'paid.py'\n",
		"g/consts.go":   "package g\nconst Orders = \"orders.go\"\nconst (\n\tPaid = \"paid.go\"\n\tCount = 3\n)\n",
	})
	want := map[string]string{
		"Topics.ORDER_CREATED": "orders.created", "KTopics.PAID": "payments.paid", "CTopics.Shipped": "orders.shipped",
		"ORDER_TOPIC": "", "Topics.A": "a.topic", "Topics.B": "b.topic", "E.X": "x.topic", "T.PAID": "paid.py", ".Orders": "orders.go", ".Paid": "paid.go",
	}
	got := map[string]string{}
	for _, k := range tbl.StringConsts {
		got[k.Class+"."+k.Name] = k.Value
		if k.File == "" || k.Line == 0 || k.Text == "" {
			t.Errorf("constant without a site: %+v", k)
		}
	}
	for k, v := range want {
		if v == "" {
			continue
		}
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if _, bad := got["Topics.NOT"]; bad {
		t.Error("a value with a space is not a channel name")
	}
	if _, bad := got[".Count"]; bad {
		t.Error("a number is not a string constant")
	}
}

func TestRoutePrefixFromConstant(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"src/consts.ts": "export const API_PREFIX = '/api/v2';\n",
		"src/app.ts":    "const app = express();\nconst users = require('./users');\nconst cors = require('cors');\napp.use(API_PREFIX, users);\napp.use(cors, users2);\napp.listen(1);\n",
		"src/users.ts":  "const r = require('express').Router();\n",
	})
	checkRoutes(t, tbl, []routeCase{{"src/users.ts", "/u", "/api/v2/u"}})
}

func TestGatewayEnvoy(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"envoy/envoy.yaml": `static_resources:
  listeners:
    - name: main
      filter_chains:
        - filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                route_config:
                  virtual_hosts:
                    - name: all
                      domains: ["*"]
                      routes:
                        - match: { prefix: "/api/orders" }
                          route: { cluster: orders_svc }
                        - match:
                            path: "/health"
                          route:
                            cluster: billing_svc
                        - match: { safe_regex: { regex: "/x/.*" } }
                          route: { cluster: orders_svc }
                        - match: { prefix: "/" }
                          route: { cluster: web }
  clusters:
    - name: orders_svc
      load_assignment:
        cluster_name: orders_svc
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    socket_address: { address: orders, port_value: 8080 }
    - name: billing_svc
      load_assignment:
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    socket_address:
                      address: billing
                      port_value: 9000
`,
	})
	got := map[string]graph.GatewayRoute{}
	for _, r := range tbl.Routes {
		got[r.Paths[0].Pattern] = r
	}
	if len(got) != 2 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	if r := got["/api/orders"]; r.URI != "http://orders:8080" || r.URIText != "orders_svc" || r.URILine != 14 || r.Paths[0].Line != 13 {
		t.Errorf("orders route = %+v", r)
	}
	if r := got["/health"]; r.URI != "http://billing:9000" || r.URILine != 18 || r.Paths[0].Line != 16 {
		t.Errorf("billing route = %+v", r)
	}
}

func TestGatewayTraefikLabels(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"deploy/docker-compose.yml": `services:
  orders:
    image: orders
    labels:
      - "traefik.enable=true"
      - "traefik.http.routers.orders.rule=Host(` + "`shop.test`" + `) && PathPrefix(` + "`/api/orders`" + `)"
      - "traefik.http.services.orders.loadbalancer.server.port=8080"
  billing:
    image: billing
    labels:
      traefik.http.routers.bill.rule: "PathPrefix(` + "`/api/bill`, `/bill`" + `)"
  db:
    image: postgres
`,
	})
	got := map[string]graph.GatewayRoute{}
	for _, r := range tbl.Routes {
		for _, p := range r.Paths {
			got[p.Pattern] = r
		}
	}
	if len(got) != 3 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	if r := got["/api/orders"]; r.URI != "http://orders:8080" || r.URILine != 7 || r.URIText != "traefik.http.services.orders.loadbalancer.server.port" || r.Paths[0].Line != 6 {
		t.Errorf("orders = %+v", r)
	}
	if r := got["/bill"]; r.URI != "http://billing" || r.Paths[0].Line != 11 {
		t.Errorf("billing = %+v", r)
	}
}

func TestGatewayTraefikFileProvider(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"traefik/dynamic.yml": `http:
  routers:
    orders:
      rule: "PathPrefix(` + "`/api/orders`" + `)"
      service: orders-svc
    web:
      rule: "Host(` + "`a.test`" + `)"
      service: orders-svc
  services:
    orders-svc:
      loadBalancer:
        servers:
          - url: "http://orders:8080"
`,
	})
	if len(tbl.Routes) != 1 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	r := tbl.Routes[0]
	if r.URI != "http://orders:8080" || r.URILine != 13 || r.Paths[0].Pattern != "/api/orders" || r.Paths[0].Line != 4 {
		t.Errorf("route = %+v", r)
	}
}

func TestGatewayNginxUpstreamInAnotherFileAndDirectResponses(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"nginx/conf.d/upstreams.conf": "upstream users_upstream {\n  server users:3000;\n}\n",
		"nginx/conf.d/gateway.conf": `server {
  location = /healthz {
    return 200 "ok";
  }
  location /api/users/ {
    proxy_pass http://users_upstream;
  }
}
`,
	})
	got := map[string]graph.GatewayRoute{}
	for _, r := range tbl.Routes {
		got[r.Paths[0].Pattern] = r
	}
	if r := got["/api/users/"]; r.URI != "http://users:3000" || r.URILine != 6 || r.URIText != "http://users_upstream" || r.File != "nginx/conf.d/gateway.conf" {
		t.Errorf("users route = %+v", r)
	}
	if r := got["/healthz"]; r.URI != "" || r.Paths[0].Line != 2 {
		t.Errorf("healthz route = %+v", r)
	}
}

func TestGatewayEnvoyDirectResponse(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"envoy.yaml": `static_resources:
  listeners:
    - filter_chains:
        - filters:
            - typed_config:
                route_config:
                  virtual_hosts:
                    - routes:
                        - match: { path: "/healthz" }
                          direct_response: { status: 200 }
`,
	})
	if len(tbl.Routes) != 1 || tbl.Routes[0].URI != "" || tbl.Routes[0].Paths[0].Pattern != "/healthz" || tbl.Routes[0].Paths[0].Line != 9 {
		t.Errorf("routes = %+v", tbl.Routes)
	}
}
