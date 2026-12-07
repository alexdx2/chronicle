package scan

import (
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
)

// Review W1 finding 2: nested gin groups join outermost first.
func TestRoutePrefixGoNestedGroupsOutermostFirst(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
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
	})
	checkRoutes(t, tbl, []routeCase{{"orders/r.go", "/list", "/api/v1/orders/list"}})
}

// Review W1 finding 4: a group variable name belongs to its function.
func TestRoutePrefixGoGroupNamesAreScopedToTheFunction(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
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
	})
	checkRoutes(t, tbl, []routeCase{
		{"v1/r.go", "/x", "/v1/x"},
		{"v2/r.go", "/x", "/v2/x"},
	})
}

// Review W1 finding 3: the mounting router's own prefix is not lost when the
// mounting file is the application root.
func TestRoutePrefixRootFileKeepsItsRouterOwnPrefix(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		file  string
		in    string
		want  string
	}{
		{"fastapi", map[string]string{
			"main.py":         "from fastapi import FastAPI, APIRouter\nfrom app import users as u\napp = FastAPI()\napi = APIRouter(prefix=\"/api\")\napi.include_router(u.router, prefix=\"/users\")\napp.include_router(api)\n",
			"app/users.py":    "from fastapi import APIRouter\nrouter = APIRouter()\n",
			"app/__init__.py": "",
		}, "app/users.py", "/me", "/api/users/me"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tbl := routeFixture(t, c.files)
			checkRoutes(t, tbl, []routeCase{{c.file, c.in, c.want}})
		})
	}
}

// Review W1 finding 14: every extension scanGatewayFile reads must pass
// isRouteScanned, else the branch is dead.
func TestGatewayExtensionsAreReachable(t *testing.T) {
	nginx := "server { location /api/ { proxy_pass http://orders:8080; } }\n"
	for _, name := range []string{"nginx/nginx.conf", "nginx/default.conf.template", "gw/kong.yml", "gw/kong.yaml", "gw/nginx.conf.tpl"} {
		f := routeScanFile{path: name, raw: nginx, src: nginx}
		c := &routeCtx{t: &graph.ConfigHosts{}}
		reads := c.scanGatewayFile(f)
		if reads && !isRouteScanned(name) {
			t.Errorf("%s: a gateway file that isRouteScanned never passes", name)
		}
	}
}

// Review W1 finding 13: an absolute import is one index lookup, not a walk over
// every file of the repository, and resolves exactly as before.
func TestResolvePyModuleUsesAnIndex(t *testing.T) {
	files := []string{"app/main.py", "app/routers/users.py", "app/routers/__init__.py", "a/util.py", "b/util.py", "pkg/sub/__init__.py"}
	for i := 0; i < 20000; i++ {
		files = append(files, "gen/m"+strings.Repeat("x", i%7)+"/f"+itoaPy(i)+".py")
	}
	c := &routeCtx{files: files, fileSet: map[string]bool{}}
	for _, f := range files {
		c.fileSet[f] = true
	}
	cases := []struct{ mod, want string }{
		{"app.routers.users", "app/routers/users.py"},
		{"routers.users", "app/routers/users.py"},
		{"app.routers", "app/routers/__init__.py"},
		{"util", ""}, // two files end with it: no guess
		{"pkg.sub", "pkg/sub/__init__.py"},
		{"json", ""}, // stdlib: nothing tracked
		{"os.path", ""},
	}
	start := time.Now()
	for i := 0; i < 20000; i++ {
		for _, tc := range cases {
			if got := c.resolvePyModule("app/main.py", 0, tc.mod); got != tc.want {
				t.Fatalf("%s -> %q, want %q", tc.mod, got, tc.want)
			}
		}
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("140000 lookups over %d files took %v: the import resolution walks the file list", len(files), d)
	}
}

func itoaPy(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}
