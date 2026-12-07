package scan

import "testing"

// Go families on the route engine. The expectations are the gold of the per-framework Go
// collector tests the engine replaced (route_prefixes_test.go, route_prefixes_review_test.go,
// route_endpoints_test.go).

func TestEngineGoChiMountsAndRoute(t *testing.T) {
	wantRoutes(t, map[string]string{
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
	},
		"GET /api/v1/users internal/users/routes.go:02",
		"GET /orders internal/orders/routes.go:02",
		"GET /v1/pay internal/pay/routes.go:02",
	)
}

func TestEngineGoStripPrefix(t *testing.T) {
	wantRoutes(t, map[string]string{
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
		"api/h.go": "package api\nimport \"net/http\"\nfunc Handler() http.Handler { m := http.NewServeMux(); m.HandleFunc(\"GET /ping\", p); return m }\n",
	}, "GET /api/ping api/h.go:03")
}

func TestEngineGoNestedGroupsOutermostFirst(t *testing.T) {
	wantRoutes(t, map[string]string{
		"go.mod": "module example.com/svc\n",
		"main.go": `package main
import (
	"example.com/svc/orders"
	"github.com/gin-gonic/gin"
)
func main() {
	r := gin.Default()
	api := r.Group("/api")
	v1 := api.Group("/v1")
	o := v1.Group("/orders")
	orders.Register(o)
	r.Run()
}
`,
		"orders/r.go": "package orders\nfunc Register(g *gin.RouterGroup) { g.GET(\"/list\", h) }\n",
	}, "GET /api/v1/orders/list orders/r.go:02")
}

func TestEngineGoGroupNamesAreScopedToTheFunction(t *testing.T) {
	wantRoutes(t, map[string]string{
		"go.mod": "module example.com/svc\n",
		"main.go": `package main
import (
	"example.com/svc/v1"
	"example.com/svc/v2"
	"github.com/gin-gonic/gin"
)
func a(r *gin.Engine) {
	g := r.Group("/v1")
	v1.Register(g)
}
func b(r *gin.Engine) {
	g := r.Group("/v2")
	v2.Register(g)
}
func main() {
	r := gin.Default()
	a(r)
	b(r)
	r.Run()
}
`,
		"v1/r.go": "package v1\nfunc Register(g *gin.RouterGroup) { g.GET(\"/x\", h) }\n",
		"v2/r.go": "package v2\nfunc Register(g *gin.RouterGroup) { g.GET(\"/x\", h) }\n",
	}, "GET /v1/x v1/r.go:02", "GET /v2/x v2/r.go:02")
}

// lk-geo-chi: Routes in another package, mounted inside a Route closure; the Mount call is no route.
func TestEngineGoChiMountOfAnotherPackage(t *testing.T) {
	wantRoutes(t, map[string]string{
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
	},
		"GET /api/geo/zones/{zoneID} internal/geo/routes.go:07",
		"POST /api/geo/zones internal/geo/routes.go:08",
		"GET /healthz internal/server/router.go:12",
	)
}

// A router the file builds itself is the top of the routing; a group handed to a function carries its prefix.
func TestEngineGoRouterBuilderIsRoot(t *testing.T) {
	wantRoutes(t, map[string]string{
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
	},
		"GET /api/v1/jobs/:jobId internal/httpapi/job_routes.go:04",
		"POST /api/v1/jobs internal/httpapi/job_routes.go:05",
		"GET /healthz internal/httpapi/router.go:05",
	)
}

// A handler file with no registration serves nothing.
func TestEngineGoHandlerFileHasNoSites(t *testing.T) {
	wantRoutes(t, map[string]string{
		"go.mod":   "module x/y\n",
		"geo/h.go": "package geo\nfunc (h *Handler) GetZone(w http.ResponseWriter, r *http.Request) { id := chi.URLParam(r, \"zoneID\"); _ = id }\n",
	})
}
