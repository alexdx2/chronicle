package scan

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// endpointList renders the composed endpoints of a table as "METHOD /path file:line".
func endpointList(tbl *graph.ConfigHosts) []string {
	var out []string
	for _, e := range tbl.RouteEndpoints {
		out = append(out, strings.ToUpper(e.Method)+" "+e.Path+" "+e.File+":"+itoaLine(e.Line))
	}
	sort.Strings(out)
	return out
}

func itoaLine(n int) string { return fmt.Sprintf("%02d", n) }

func wantList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

const claimsApp = "package a;\nimport jakarta.ws.rs.ApplicationPath;\nimport jakarta.ws.rs.core.Application;\n\n@ApplicationPath(\"/api\")\npublic class ClaimsApplication extends Application {}\n"

const claimsResource = `package a;
import jakarta.ws.rs.*;

@Path("claims")
public class ClaimsResource {
    @GET
    public List<Claim> listClaims() { return null; }

    @POST
    public Response createClaim(@Valid CreateClaimRequest request, @Context UriInfo uriInfo) { return null; }

    @Path("{claimId}/documents")
    public DocumentsResource documents(@PathParam("claimId") String claimId) {
        return new DocumentsResource(claimId);
    }
}
`

const documentsResource = `package a;
import jakarta.ws.rs.*;

public class DocumentsResource {
    @GET
    public List<ClaimDocument> listDocuments() { return null; }

    @POST
    public Response attachDocument(@Valid AttachDocumentRequest request) { return null; }
}
`

// lk-claims-jaxrs: the class @Path is a prefix of the resource's routes, the
// locator is no endpoint, and the sub-resource's verbs get the locator's path.
func TestRouteEndpointsJaxrsSubResource(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"pom.xml":                                "<project/>",
		"src/main/webapp/WEB-INF/jboss-web.xml":  "<jboss-web><context-root>/claims</context-root></jboss-web>",
		"src/main/java/a/ClaimsApplication.java": claimsApp,
		"src/main/java/a/ClaimsResource.java":    claimsResource,
		"src/main/java/a/DocumentsResource.java": documentsResource,
	})
	res := "src/main/java/a/ClaimsResource.java"
	doc := "src/main/java/a/DocumentsResource.java"
	checkRoutes(t, tbl, []routeCase{
		{res, "/", "/claims/api/claims"},       // the model lost the class path
		{res, "/claims", "/claims/api/claims"}, // the model kept it
		{res, "/{id}", "/claims/api/claims/{id}"},
	})
	wantList(t, "endpoints", endpointList(tbl), "GET /claims/{claimId}/documents "+doc+":05", "POST /claims/{claimId}/documents "+doc+":08")
	got := tbl.ApplyRoutePrefixExact(doc, tbl.RouteEndpoints[0].Path)
	if got.Path != "/claims/api/claims/{claimId}/documents" {
		t.Errorf("sub-resource path = %q", got.Path)
	}
	if len(got.Sites) < 2 {
		t.Errorf("sub-resource evidence sites = %+v", got.Sites)
	}
	var locator bool
	for _, d := range tbl.RouteDrops {
		if d.File == res && d.LineFrom == 12 && d.LineTo >= 13 {
			locator = true
		}
	}
	if !locator {
		t.Errorf("the locator is not dropped: %+v", tbl.RouteDrops)
	}
}

// A locator that returns a class declared twice, or that is itself a root
// resource, composes nothing and says so.
func TestRouteEndpointsJaxrsAmbiguousLocator(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"pom.xml":                                "<project/>",
		"src/main/java/a/ClaimsResource.java":    claimsResource,
		"src/main/java/a/DocumentsResource.java": documentsResource,
		"src/main/java/b/DocumentsResource.java": documentsResource,
	})
	if len(tbl.RouteEndpoints) != 0 {
		t.Errorf("composed from an ambiguous locator: %v", endpointList(tbl))
	}
}

// lk-damage-ktor: `route("/api") { damageRoutes() }` in another file.
func TestRoutePrefixKtorExtensionMount(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"build.gradle.kts": "",
		"src/main/kotlin/plugins/Routing.kt": `package p
fun Application.configureRouting() {
    routing {
        route("/api") {
            damageRoutes()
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
		"src/main/kotlin/other/Other.kt": "package o\nfun Route.otherRoutes() { get(\"/o\") { } }\nfun Route.moreRoutes() { get(\"/m\") { } }\n",
		"src/main/kotlin/other/Boot.kt":  "package o\nfun Application.m() { routing { otherRoutes() } }\n",
	})
	checkRoutes(t, tbl, []routeCase{
		{"src/main/kotlin/damage/DamageRoutes.kt", "/v2/damages", "/api/v2/damages"},
		{"src/main/kotlin/damage/DamageRoutes.kt", "/api/v2/damages", "/api/v2/damages"},
		{"src/main/kotlin/damage/DamageRoutes.kt", "/v2/damages/{damageId}", "/api/v2/damages/{damageId}"},
		{"src/main/kotlin/other/Other.kt", "/o", "/o"}, // the file declares two route functions: no guess
	})
	if !strings.Contains(notes(tbl), "several routers") {
		t.Errorf("the several-functions file must be noted:\n%s", notes(tbl))
	}
}

func TestRoutePrefixKtorRootPathAndNestedRoutes(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"build.gradle.kts":                    "",
		"src/main/resources/application.conf": "ktor {\n  deployment {\n    port = 8080\n    rootPath = \"/svc\"\n  }\n}\n",
		"src/main/kotlin/App.kt":              "fun Application.m() {\n  routing {\n    route(\"/api\") {\n      route(\"/v1\") {\n        itemRoutes()\n      }\n    }\n  }\n}\n",
		"src/main/kotlin/Items.kt":            "fun Route.itemRoutes() {\n  get(\"/items\") { }\n}\n",
	})
	checkRoutes(t, tbl, []routeCase{{"src/main/kotlin/Items.kt", "/items", "/svc/api/v1/items"}})
}

// lk-pricing-fastify: register(v1Routes, {prefix:'/v1'}) in app.ts, register(quoteRoutes, {prefix:'/quotes'}) in v1.ts.
func TestRoutePrefixFastifyNestedRegisterAcrossFiles(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"package.json": "{}",
		"src/app.ts": `import Fastify, { FastifyInstance } from 'fastify';
import { v1Routes } from './routes/v1.js';

export function buildApp(): FastifyInstance {
  const app = Fastify({ logger: true });
  app.get('/health', async () => ({ status: 'ok' }));
  app.register(v1Routes, { prefix: '/v1' });
  return app;
}
`,
		"src/routes/v1.ts": `import { FastifyPluginAsync } from 'fastify';
import { quoteRoutes } from './quotes.js';

export const v1Routes: FastifyPluginAsync = async (instance) => {
  instance.register(quoteRoutes, { prefix: '/quotes' });
};
`,
		"src/routes/quotes.ts": `import { FastifyPluginAsync } from 'fastify';

export const quoteRoutes: FastifyPluginAsync = async (fastify) => {
  fastify.get<{ Params: { quoteId: string } }>('/:quoteId', async () => 1);
  fastify.post<{ Body: Dto }>('/', async () => 2);
};
`,
	})
	checkRoutes(t, tbl, []routeCase{
		{"src/routes/quotes.ts", "/:quoteId", "/v1/quotes/:quoteId"},
		{"src/routes/quotes.ts", "/", "/v1/quotes"},
		{"src/routes/v1.ts", "/x", "/v1/x"},
		{"src/app.ts", "/health", "/health"},
	})
	if strings.Contains(notes(tbl), "several routers") {
		t.Errorf("an imported plugin type is not a second router:\n%s", notes(tbl))
	}
}

// lk-edge-hono: new Hono().basePath('/edge') in the app file, app.route('/stations', stations) with stations imported.
func TestRoutePrefixHonoBasePathAndImportedRoute(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"package.json": "{}",
		"src/app.ts": `import { Hono } from 'hono';
import { stations } from './routes/stations.js';

const app = new Hono().basePath('/edge');

app.get('/health', (c) => c.json({ status: 'ok' }));

app.route('/stations', stations);

export default app;
`,
		"src/routes/stations.ts": `import { Hono } from 'hono';
export const stations = new Hono();
stations.get('/', (c) => c.json({}));
stations.get('/:stationId/availability', (c) => c.json({}));
`,
	})
	checkRoutes(t, tbl, []routeCase{
		{"src/routes/stations.ts", "/", "/edge/stations"},
		{"src/routes/stations.ts", "/:stationId/availability", "/edge/stations/:stationId/availability"},
	})
}

// lk-geo-chi: r.Route("/api", func(r){ r.Mount("/geo", geo.Routes()) }) with Routes in another package.
func TestRoutePrefixChiMountOfAnotherPackage(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"go.mod":      "module github.com/larkspur/lk-geo-chi\n\ngo 1.22\n",
		"cmd/main.go": "package main\nfunc main() { http.ListenAndServe(\":8080\", server.NewRouter()) }\n",
		"internal/server/router.go": `package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/larkspur/lk-geo-chi/internal/geo"
)

func NewRouter() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", handleHealth)
	r.Route("/api", func(r chi.Router) {
		r.Mount("/geo", geo.Routes())
	})
	return r
}
`,
		"internal/geo/routes.go": `package geo

import "github.com/go-chi/chi/v5"

func Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/zones/{zoneID}", h.GetZone)
	r.Post("/zones", h.CreateZone)
	return r
}
`,
	})
	checkRoutes(t, tbl, []routeCase{
		{"internal/geo/routes.go", "/zones/{zoneID}", "/api/geo/zones/{zoneID}"},
		{"internal/geo/routes.go", "/zones", "/api/geo/zones"},
		{"internal/server/router.go", "/healthz", "/healthz"},
	})
	var anyDrop, lineDrop bool
	for _, d := range tbl.RouteDrops {
		if d.File != "internal/server/router.go" {
			continue
		}
		anyDrop = anyDrop || (d.Method == "ANY" && strings.Join(d.Paths, ",") == "/geo,/api/geo")
		lineDrop = lineDrop || (d.LineFrom == 14 && d.LineTo == 14)
	}
	if !anyDrop || !lineDrop {
		t.Errorf("the Mount call must be dropped as an endpoint: %+v", tbl.RouteDrops)
	}
}

// A file that mounts a router whose own functions run elsewhere is still the top of the
// routing as long as it builds the router itself and nothing mounts it.
func TestRoutePrefixGoRouterBuilderIsRoot(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"go.mod": "module x/y\n",
		"internal/httpapi/router.go": `package httpapi

func NewEngine() *gin.Engine {
	r := gin.New()
	r.GET("/healthz", handleHealth)
	v1 := r.Group("/api/v1")
	jobs := v1.Group("/jobs")
	registerJobRoutes(jobs)
	return r
}
`,
		"internal/httpapi/job_routes.go": `package httpapi

func registerJobRoutes(jobs *gin.RouterGroup) {
	jobs.GET("/:jobId", h.GetJob)
	jobs.POST("", h.CreateJob)
}
`,
	})
	checkRoutes(t, tbl, []routeCase{
		{"internal/httpapi/job_routes.go", "/:jobId", "/api/v1/jobs/:jobId"},
		{"internal/httpapi/job_routes.go", "/", "/api/v1/jobs"},
		{"internal/httpapi/router.go", "/healthz", "/healthz"},
	})
}

const crmUrls = `from rest_framework.routers import DefaultRouter

from .views import CustomerViewSet

router = DefaultRouter()
router.register("customers", CustomerViewSet)

urlpatterns = router.urls
`

const crmViews = `from rest_framework import viewsets
from rest_framework.decorators import action


class CustomerViewSet(viewsets.ModelViewSet):
    queryset = Customer.objects.all()

    @action(detail=True, methods=["post"], url_path="block")
    def block(self, request, pk=None):
        return Response()
`

// lk-crm-django: DefaultRouter.register routes are derived from the viewset.
func TestRouteEndpointsDRFDefaultRouter(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"crmsite/urls.py": "from django.urls import include, path\nurlpatterns = [\n    path(\"api/\", include(\"crm.urls\")),\n]\n",
		"crm/__init__.py": "",
		"crm/urls.py":     crmUrls,
		"crm/views.py":    crmViews,
	})
	wantList(t, "endpoints", endpointList(tbl),
		"GET / crm/urls.py:05",
		"GET /customers crm/urls.py:06", "POST /customers crm/urls.py:06",
		"GET /customers/{pk} crm/urls.py:06", "PUT /customers/{pk} crm/urls.py:06",
		"PATCH /customers/{pk} crm/urls.py:06", "DELETE /customers/{pk} crm/urls.py:06",
		"POST /customers/{pk}/block crm/urls.py:06")
	var full []string
	for _, e := range tbl.RouteEndpoints {
		full = append(full, strings.ToUpper(e.Method)+" "+tbl.ApplyRoutePrefixExact(e.File, e.Path).Path)
	}
	sort.Strings(full)
	wantList(t, "with the include prefix", full,
		"GET /api", "GET /api/customers", "POST /api/customers",
		"GET /api/customers/{pk}", "PUT /api/customers/{pk}", "PATCH /api/customers/{pk}", "DELETE /api/customers/{pk}",
		"POST /api/customers/{pk}/block")
	var action bool
	for _, d := range tbl.RouteDrops {
		action = action || (d.File == "crm/views.py" && d.LineFrom == 8 && d.LineTo == 9)
	}
	if !action {
		t.Errorf("the model's guess at the @action must be dropped: %+v", tbl.RouteDrops)
	}
}

func TestRouteEndpointsDRFModesFollowTheViewset(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"app/urls.py": `from rest_framework import routers
from .views import ReadOnly, Partial, Plain

router = routers.SimpleRouter()
router.register(r"reports", ReadOnly)
router.register("parts", Partial)
router.register("plain", Plain)
urlpatterns = router.urls
`,
		"app/views.py": `from rest_framework import mixins, viewsets
from rest_framework.decorators import action

class ReadOnly(viewsets.ReadOnlyModelViewSet):
    lookup_field = "slug"

    @action(detail=False, methods=["get", "post"])
    def recent(self, request):
        pass

class Partial(mixins.ListModelMixin, mixins.UpdateModelMixin, viewsets.GenericViewSet):
    pass

class Plain(viewsets.ViewSet):
    def list(self, request):
        pass

    def destroy(self, request, pk=None):
        pass
`,
	})
	wantList(t, "endpoints", endpointList(tbl),
		"GET /reports app/urls.py:05", "GET /reports/{slug} app/urls.py:05",
		"GET /reports/recent app/urls.py:05", "POST /reports/recent app/urls.py:05",
		"GET /parts app/urls.py:06", "PUT /parts/{pk} app/urls.py:06", "PATCH /parts/{pk} app/urls.py:06",
		"GET /plain app/urls.py:07", "DELETE /plain/{pk} app/urls.py:07")
}

// A router built in another file than the one that registers on it is not guessed.
func TestRouteEndpointsDRFRouterElsewhereIsNoted(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"app/routers.py": "from rest_framework.routers import DefaultRouter\nrouter = DefaultRouter()\n",
		"app/urls.py":    "from .routers import router\nfrom .views import V\nrouter.register(\"v\", V)\n",
		"app/views.py":   "class V(viewsets.ModelViewSet):\n    pass\n",
	})
	if len(tbl.RouteEndpoints) != 0 || !strings.Contains(notes(tbl), "not created in the file") {
		t.Errorf("endpoints %v notes %q", endpointList(tbl), notes(tbl))
	}
}

const policiesApi = `package api;

@Validated
public interface PoliciesApi {
    @RequestMapping(
        method = RequestMethod.POST,
        value = "/policies",
        produces = { "application/json" }
    )
    default ResponseEntity<Policy> createPolicy(@Valid @RequestBody NewPolicy newPolicy) {
        return null;
    }

    @RequestMapping(
        method = RequestMethod.GET,
        value = "/policies/{policyId}"
    )
    default ResponseEntity<Policy> getPolicy(@PathVariable("policyId") String policyId) {
        return null;
    }
}
`

const policiesController = `package insurance;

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
func TestRouteEndpointsInterfaceMappings(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"build.gradle.kts":                      "",
		"src/main/resources/application.yml":    "server:\n  servlet:\n    context-path: /insurance\n",
		"generated/api/PoliciesApi.java":        policiesApi,
		"src/main/java/PoliciesController.java": policiesController,
	})
	ctl := "src/main/java/PoliciesController.java"
	wantList(t, "endpoints", endpointList(tbl), "GET /policies/{policyId} "+ctl+":06", "POST /policies "+ctl+":11")
	for _, e := range tbl.RouteEndpoints {
		if e.Sites[0].File != "generated/api/PoliciesApi.java" || e.Sites[0].Line == 0 {
			t.Errorf("the mapping of the interface is not the evidence: %+v", e.Sites)
		}
	}
	if got := tbl.ApplyRoutePrefixExact(ctl, "/policies/{policyId}").Path; got != "/insurance/policies/{policyId}" {
		t.Errorf("with the context path = %q", got)
	}
	var drop bool
	for _, d := range tbl.RouteDrops {
		drop = drop || (d.File == ctl && d.All)
	}
	if !drop {
		t.Errorf("what the model guessed for the controller must be dropped: %+v", tbl.RouteDrops)
	}
}

// A controller with a mapping of its own is not an implementation of a contract.
func TestRouteEndpointsInterfaceControllerWithOwnMapping(t *testing.T) {
	own := strings.Replace(policiesController, "@Override\n    public ResponseEntity<Policy> getPolicy", "@Override\n    @GetMapping(\"/own\")\n    public ResponseEntity<Policy> getPolicy", 1)
	tbl := routeFixture(t, map[string]string{
		"build.gradle.kts":                      "",
		"generated/api/PoliciesApi.java":        policiesApi,
		"src/main/java/PoliciesController.java": own,
	})
	if len(tbl.RouteEndpoints) != 0 || len(tbl.RouteDrops) != 0 {
		t.Errorf("composed %v, dropped %+v", endpointList(tbl), tbl.RouteDrops)
	}
}
