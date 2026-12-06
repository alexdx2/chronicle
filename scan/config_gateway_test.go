package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

func gatewayTable(t *testing.T, file, body string, tracked ...string) *graph.ConfigHosts {
	t.Helper()
	tbl := &graph.ConfigHosts{}
	parseGatewayConfig(tbl, file, []byte(body), nearestManifestFn(append(tracked, file)))
	return tbl
}

const gatewayYAML = `spring:
  application:
    name: api-gateway
  cloud:
    gateway:
      server:
        webflux:
          routes:
            - id: vets-service
              uri: lb://vets-service
              predicates:
                - Path=/api/vet/**
              filters:
                - StripPrefix=2
            - id: two
              uri: http://legacy:8080
              predicates:
                - Method=GET
                - Path=/a/**, /b/**
            - id: long
              uri: lb://long-service
              predicates:
                - name: Path
                  args:
                    pattern: /long/**
---
other:
  routes:
    - id: not-gateway
      uri: lb://nope
      predicates:
        - Path=/nope/**
`

func TestGatewayRoutes_YAMLShapes(t *testing.T) {
	tbl := gatewayTable(t, "gw/src/main/resources/application.yml", gatewayYAML, "gw/pom.xml")
	if len(tbl.Routes) != 3 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	r := tbl.Routes[0]
	if r.ID != "vets-service" || r.URI != "lb://vets-service" || r.URILine != 10 || len(r.Paths) != 1 || r.Paths[0].Pattern != "/api/vet/**" || r.Paths[0].Line != 12 {
		t.Errorf("route 0 = %+v", r)
	}
	r = tbl.Routes[1]
	if r.URI != "http://legacy:8080" || len(r.Paths) != 2 || r.Paths[0].Pattern != "/a/**" || r.Paths[1].Pattern != "/b/**" || r.Paths[0].Line != 19 {
		t.Errorf("route 1 (Method predicate ignored, two patterns) = %+v", r)
	}
	r = tbl.Routes[2]
	if r.URI != "lb://long-service" || len(r.Paths) != 1 || r.Paths[0].Pattern != "/long/**" || r.Paths[0].Line != 25 {
		t.Errorf("route 2 (expanded predicate) = %+v", r)
	}
	// absence: a routes list outside spring.cloud.gateway is not a gateway
	for _, r := range tbl.Routes {
		if r.ID == "not-gateway" {
			t.Errorf("a routes list outside the gateway key was read: %+v", r)
		}
	}
	if len(tbl.AppNames) != 1 || tbl.AppNames[0].Name != "api-gateway" || tbl.AppNames[0].Manifest != "gw/pom.xml" {
		t.Errorf("application names = %+v", tbl.AppNames)
	}
}

func TestGatewayRoutes_Properties(t *testing.T) {
	body := "spring.application.name=gw\n" +
		"spring.cloud.gateway.routes[0].id=a\n" +
		"spring.cloud.gateway.routes[0].uri=lb://a-service\n" +
		"spring.cloud.gateway.routes[0].predicates[0]=Path=/a/**\n" +
		"spring.cloud.gateway.routes[1].uri=http://b:9000\n" +
		"spring.cloud.gateway.routes[1].predicates[0]=Path=/b/**\n" +
		"server.port=8080\n"
	tbl := gatewayTable(t, "gw/application.properties", body, "pom.xml")
	if len(tbl.Routes) != 2 {
		t.Fatalf("routes = %+v", tbl.Routes)
	}
	if r := tbl.Routes[0]; r.URI != "lb://a-service" || r.URILine != 3 || len(r.Paths) != 1 || r.Paths[0].Pattern != "/a/**" || r.Paths[0].Line != 4 {
		t.Errorf("route 0 = %+v", r)
	}
	if r := tbl.Routes[1]; r.URI != "http://b:9000" || r.URILine != 5 || r.Paths[0].Pattern != "/b/**" {
		t.Errorf("route 1 = %+v", r)
	}
	if len(tbl.AppNames) != 1 || tbl.AppNames[0].Name != "gw" || tbl.AppNames[0].Manifest != "pom.xml" {
		t.Errorf("application names = %+v", tbl.AppNames)
	}
}

func TestGatewayRoutes_NoGatewayNoRoutes(t *testing.T) {
	tbl := gatewayTable(t, "svc/application.yml", "spring:\n  application:\n    name: svc\nserver:\n  port: 1\n", "svc/pom.xml")
	if len(tbl.Routes) != 0 {
		t.Errorf("routes = %+v", tbl.Routes)
	}
	if len(tbl.AppNames) != 1 {
		t.Errorf("a plain service config still names the application: %+v", tbl.AppNames)
	}
}

func TestNearestManifest(t *testing.T) {
	f := nearestManifestFn([]string{"pom.xml", "a/pom.xml", "a/b/build.gradle", "c/x.txt"})
	for file, want := range map[string]string{
		"a/src/main/resources/application.yml": "a/pom.xml",
		"a/b/src/application.yml":              "a/b/build.gradle",
		"c/application.yml":                    "pom.xml",
		"application.yml":                      "pom.xml",
	} {
		if got := f(file); got != want {
			t.Errorf("%s -> %q, want %q", file, got, want)
		}
	}
	if got := nearestManifestFn(nil)("x/application.yml"); got != "" {
		t.Errorf("no manifest -> %q", got)
	}
}

// Round 4d: forms the first reading missed, and test resources.
func TestGatewayRoutes_MoreShapes(t *testing.T) {
	routeHead := "spring:\n  cloud:\n    gateway:\n      routes:\n"
	cases := []struct {
		name, file, body string
		uri              string
		paths            []string
	}{
		{"args patterns block list", "gw/application.yml", routeHead +
			"        - id: a\n          uri: lb://svc\n          predicates:\n            - name: Path\n              args:\n                patterns:\n                  - /a/**\n                  - /b/**\n",
			"lb://svc", []string{"/a/**", "/b/**"}},
		{"args patterns flow list", "gw/application.yml", routeHead +
			"        - id: a\n          uri: lb://svc\n          predicates:\n            - name: Path\n              args:\n                patterns: [/a/**, /b/**]\n",
			"lb://svc", []string{"/a/**", "/b/**"}},
		{"args as a list", "gw/application.yml", routeHead +
			"        - id: a\n          uri: lb://svc\n          predicates:\n            - name: Path\n              args:\n                - /a/**\n",
			"lb://svc", []string{"/a/**"}},
		{"alias for the uri", "gw/application.yml", "x-target: &svc lb://svc\n" + routeHead +
			"        - id: a\n          uri: *svc\n          predicates:\n            - Path=/x/**\n",
			"lb://svc", []string{"/x/**"}},
		{"alias for a whole route", "gw/application.yml", "x-route: &r\n  id: base\n  uri: lb://svc\n  predicates:\n    - Path=/x/**\n" + routeHead + "        - *r\n",
			"lb://svc", []string{"/x/**"}},
		{"merge key", "gw/application.yml", "x-base: &base\n  uri: lb://svc\n" + routeHead +
			"        - <<: *base\n          id: a\n          predicates:\n            - Path=/x/**\n",
			"lb://svc", []string{"/x/**"}},
		{"properties expanded predicate", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates[0].name=Path\nspring.cloud.gateway.routes[0].predicates[0].args.pattern=/x/**\n",
			"lb://svc", []string{"/x/**"}},
		{"properties expanded predicate with a generated key", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates[0].args[_genkey_0]=/x/**\nspring.cloud.gateway.routes[0].predicates[0].name=Path\n",
			"lb://svc", []string{"/x/**"}},
		{"properties predicates without an index", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates=Path=/x/**\n",
			"lb://svc", []string{"/x/**"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tbl := gatewayTable(t, c.file, c.body, "gw/pom.xml")
			if len(tbl.Routes) != 1 {
				t.Fatalf("routes = %+v", tbl.Routes)
			}
			r := tbl.Routes[0]
			var got []string
			for _, p := range r.Paths {
				got = append(got, p.Pattern)
			}
			if r.URI != c.uri || strings.Join(got, ",") != strings.Join(c.paths, ",") {
				t.Errorf("route = %+v, want uri %s paths %v", r, c.uri, c.paths)
			}
		})
	}
	// Absence: an expanded predicate that is not Path gives no pattern.
	tbl := gatewayTable(t, "gw/application.properties",
		"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates[0].name=Host\nspring.cloud.gateway.routes[0].predicates[0].args.pattern=/x/**\n", "gw/pom.xml")
	if len(tbl.Routes) != 0 {
		t.Errorf("a Host predicate gave routes: %+v", tbl.Routes)
	}
}

func TestGatewayRoutes_TestResourcesAreNotRead(t *testing.T) {
	body := "spring:\n  application:\n    name: gw\n  cloud:\n    gateway:\n      routes:\n        - uri: http://wiremock:9999\n          predicates:\n            - Path=/test-only/**\n"
	tbl := gatewayTable(t, "gw/src/test/resources/application.yml", body, "gw/pom.xml")
	if len(tbl.Routes) != 0 || len(tbl.AppNames) != 0 {
		t.Errorf("a test resource was read: %+v", tbl)
	}
	tbl = gatewayTable(t, "gw/src/main/resources/application.yml", body, "gw/pom.xml")
	if len(tbl.Routes) != 1 || len(tbl.AppNames) != 1 {
		t.Errorf("the same file under src/main was not read: %+v", tbl)
	}
}
