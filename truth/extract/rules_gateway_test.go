package extract

import (
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alexdx2/chronicle-core/truth"
)

func gatewayFacts(t *testing.T, files map[string]string) []truth.Fact {
	t.Helper()
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	rep, err := Extract(m)
	if err != nil {
		t.Fatal(err)
	}
	var out []truth.Fact
	for _, f := range rep.Facts {
		if strings.Contains(strings.Join(f.Sources, ","), "spring.gateway_route") {
			out = append(out, f)
		}
	}
	return out
}

func gatewayLines(fs []truth.Fact) []string {
	var out []string
	for _, f := range fs {
		out = append(out, string(f.Class)+" "+f.Key+" @"+strconv.Itoa(f.Primary.Line))
	}
	return out
}

const refGatewayYAML = `spring:
  cloud:
    gateway:
      server:
        webflux:
          routes:
            - id: vets
              uri: lb://vets-service
              predicates:
                - Path=/api/vet/**
            - id: legacy
              uri: http://legacy.example.com:8080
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
    - uri: lb://nope
      predicates:
        - Path=/nope/**
`

func TestGatewayRoutesReference_YAML(t *testing.T) {
	got := gatewayLines(gatewayFacts(t, map[string]string{"gw/src/main/resources/application.yml": refGatewayYAML}))
	want := []string{
		"endpoints ANY /api/vet/** @10", "http vets-service @8",
		"endpoints ANY /a/** @15", "endpoints ANY /b/** @15", "http legacy.example.com @12",
		"endpoints ANY /long/** @21", "http long-service @17",
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestGatewayRoutesReference_Properties(t *testing.T) {
	props := "spring.cloud.gateway.routes[0].uri=lb://a-service\nspring.cloud.gateway.routes[0].predicates[0]=Path=/a/**\nserver.port=1\n"
	got := gatewayLines(gatewayFacts(t, map[string]string{"gw/application.properties": props}))
	want := []string{"endpoints ANY /a/** @2", "http a-service @1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v want %v", got, want)
	}
}

// Absence: a config file with no gateway key, and a test copy of one, give nothing.
func TestGatewayRoutesReference_NothingWithoutAGateway(t *testing.T) {
	plain := "spring:\n  application:\n    name: svc\nserver:\n  port: 1\n"
	if got := gatewayFacts(t, map[string]string{"svc/application.yml": plain}); len(got) != 0 {
		t.Errorf("plain config: %v", gatewayLines(got))
	}
	if got := gatewayFacts(t, map[string]string{"gw/src/test/resources/application.yml": refGatewayYAML}); len(got) != 0 {
		t.Errorf("test config: %v", gatewayLines(got))
	}
}

// Round 4d: the same extra shapes as the scan reader, read independently.
func TestGatewayRoutesReference_MoreShapes(t *testing.T) {
	head := "spring:\n  cloud:\n    gateway:\n      routes:\n"
	cases := []struct {
		name, file, body string
		want             []string
	}{
		{"args patterns block list", "gw/application.yml", head +
			"        - uri: lb://svc\n          predicates:\n            - name: Path\n              args:\n                patterns:\n                  - /a/**\n                  - /b/**\n",
			[]string{"endpoints ANY /a/** @10", "endpoints ANY /b/** @11", "http svc @5"}},
		{"args patterns flow list", "gw/application.yml", head +
			"        - uri: lb://svc\n          predicates:\n            - name: Path\n              args:\n                patterns: [/a/**, /b/**]\n",
			[]string{"endpoints ANY /a/** @9", "endpoints ANY /b/** @9", "http svc @5"}},
		{"alias for the uri", "gw/application.yml", "x-target: &svc lb://svc\n" + head + "        - uri: *svc\n          predicates:\n            - Path=/x/**\n",
			[]string{"endpoints ANY /x/** @8", "http svc @1"}},
		{"merge key", "gw/application.yml", "x-base: &base\n  uri: lb://svc\n" + head + "        - <<: *base\n          predicates:\n            - Path=/x/**\n",
			[]string{"endpoints ANY /x/** @9", "http svc @2"}},
		{"properties expanded predicate", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates[0].name=Path\nspring.cloud.gateway.routes[0].predicates[0].args.pattern=/x/**\n",
			[]string{"endpoints ANY /x/** @3", "http svc @1"}},
		{"properties predicates without an index", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates=Path=/x/**\n",
			[]string{"endpoints ANY /x/** @2", "http svc @1"}},
		{"properties Host predicate gives nothing", "gw/application.properties",
			"spring.cloud.gateway.routes[0].uri=lb://svc\nspring.cloud.gateway.routes[0].predicates[0].name=Host\nspring.cloud.gateway.routes[0].predicates[0].args.pattern=/x/**\n",
			nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := gatewayLines(gatewayFacts(t, map[string]string{c.file: c.body}))
			sort.Strings(got)
			want := append([]string(nil), c.want...)
			sort.Strings(want)
			if strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("got  %v\nwant %v", got, want)
			}
		})
	}
}
