package scan

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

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
