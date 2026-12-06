package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/store"
)

// gatewayFixture resolves two Maven modules (gateway, customers) and a gateway
// config with one route to the customers module and one to a name no module has.
func gatewayFixture(t *testing.T) (*Graph, *store.Store, *ResolveExtractionsResult) {
	t.Helper()
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	rep := deps.Report{Publishes: []deps.Package{
		{Name: "org.acme:shop-gateway", Ecosystem: "maven", File: "shop-gateway/pom.xml", Line: 3, Text: "artifactId", App: true},
		{Name: "org.acme:shop-customers", Ecosystem: "maven", File: "shop-customers/pom.xml", Line: 3, Text: "artifactId", App: true},
	}}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	cfg := &ConfigHosts{
		Routes: []GatewayRoute{
			{File: "shop-gateway/src/main/resources/application.yml", ID: "customers", URI: "lb://customers-service", URILine: 24,
				Paths: []GatewayPath{{Pattern: "/api/customer/**", Line: 26}}},
			{File: "shop-gateway/src/main/resources/application.yml", ID: "ghost", URI: "lb://ghost-service", URILine: 30,
				Paths: []GatewayPath{{Pattern: "/api/ghost/**", Line: 32}}},
		},
		AppNames: []AppName{
			{Name: "customers-service", File: "shop-customers/src/main/resources/application.yml", Manifest: "shop-customers/pom.xml"},
			{Name: "api-gateway", File: "shop-gateway/src/main/resources/application.yml", Manifest: "shop-gateway/pom.xml"},
		},
	}
	g.SetConfigHosts("demo", cfg)
	// the gateway's own source is read too; the routes arrive from the table
	facts := `[{"kind":"import","to":"x"}]`
	if _, err := g.SaveFileExtraction(rev, "demo", "shop-gateway/src/main/java/App.java", "extracted", "", facts, ""); err != nil {
		t.Fatal(err)
	}
	res, err := g.ResolveExtractions("demo", rev)
	if err != nil {
		t.Fatal(err)
	}
	return g, s, res
}

func TestGatewayRoutes_PathPredicateIsAnEndpointOfTheGatewayService(t *testing.T) {
	_, s, _ := gatewayFixture(t)
	got := activeEdgesOf(t, s, "EXPOSES_ENDPOINT")
	// the edge starts at the node of the file that declares the route (the
	// view attributes it to the module that owns the file, as for any endpoint)
	found := false
	for _, e := range got {
		if strings.Contains(e, "shop-gateway/src/main/resources/application -> contract:endpoint:demo:any:/api/customer/**") {
			found = true
		}
		// presence needs absence: no other file declares a gateway route
		if strings.Contains(e, "shop-customers") {
			t.Errorf("customers module exposes a gateway route: %s", e)
		}
	}
	if !found {
		t.Fatalf("EXPOSES_ENDPOINT = %v, want the gateway's application.yml -> ANY /api/customer/**", got)
	}
}

func TestGatewayRoutes_LoadBalancedUriIsACallToTheModuleWithThatApplicationName(t *testing.T) {
	_, s, _ := gatewayFixture(t)
	got := activeEdgesOf(t, s, "CALLS_SERVICE")
	found := false
	for _, e := range got {
		if strings.Contains(e, "shop-gateway/src/main/resources/application -> service:service:demo:shop-customers") {
			found = true
		}
		if strings.Contains(e, "customers-service") {
			t.Errorf("call minted a node named after the discovery name: %s", e)
		}
	}
	if !found {
		t.Fatalf("CALLS_SERVICE = %v, want the gateway's application.yml -> the customers service", got)
	}
}

// A name no module of the repository carries is another system: it is the
// external system of that name, as for any other host of a service outside the
// repository (the federation resolves it across repositories), never a link to
// one of this repository's modules.
func TestGatewayRoutes_UnknownApplicationNameIsAnExternalSystem(t *testing.T) {
	_, s, _ := gatewayFixture(t)
	wantOnly(t, "external systems", externalNames(t, s), "service:external_system:demo:ghost-service")
	for _, e := range activeEdgesOf(t, s, "CALLS_SERVICE") {
		if strings.Contains(e, "ghost") && !strings.HasSuffix(e, "service:external_system:demo:ghost-service") {
			t.Errorf("call to an unknown name was linked to %s", e)
		}
	}
}

// A module that states its name in two config files (application.yml and
// application-docker.yml) is one module: the name is still unique.
func TestGatewayRoutes_NameStatedTwiceByOneModuleIsStillAnAlias(t *testing.T) {
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	rep := deps.Report{Publishes: []deps.Package{
		{Name: "org.acme:shop-gateway", Ecosystem: "maven", File: "shop-gateway/pom.xml", Line: 3, Text: "artifactId", App: true},
		{Name: "org.acme:shop-customers", Ecosystem: "maven", File: "shop-customers/pom.xml", Line: 3, Text: "artifactId", App: true},
	}}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	g.SetConfigHosts("demo", &ConfigHosts{
		AppNames: []AppName{
			{Name: "customers-service", File: "shop-customers/src/main/resources/application.yml", Manifest: "shop-customers/pom.xml"},
			{Name: "customers-service", File: "shop-customers/src/main/resources/application-docker.yml", Manifest: "shop-customers/pom.xml"},
		},
		Routes: []GatewayRoute{{File: "shop-gateway/src/main/resources/application.yml", URI: "lb://customers-service", URILine: 3, Paths: []GatewayPath{{Pattern: "/x/**", Line: 4}}}},
	})
	if _, err := g.SaveFileExtraction(rev, "demo", "shop-gateway/src/main/java/App.java", "extracted", "", `[{"kind":"import","to":"x"}]`, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("demo", rev); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range activeEdgesOf(t, s, "CALLS_SERVICE") {
		if strings.HasSuffix(e, "service:service:demo:shop-customers") {
			found = true
		}
		if strings.Contains(e, "external_system") {
			t.Errorf("the route went to an external system: %s", e)
		}
	}
	if !found {
		t.Errorf("CALLS_SERVICE = %v, want the gateway to call shop-customers", activeEdgesOf(t, s, "CALLS_SERVICE"))
	}
}

func TestGatewayRoutes_AmbiguousApplicationNameIsNotAnAlias(t *testing.T) {
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	rep := deps.Report{Publishes: []deps.Package{
		{Name: "org.acme:a", Ecosystem: "maven", File: "a/pom.xml", Line: 3, Text: "artifactId", App: true},
		{Name: "org.acme:b", Ecosystem: "maven", File: "b/pom.xml", Line: 3, Text: "artifactId", App: true},
	}}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	g.SetConfigHosts("demo", &ConfigHosts{
		AppNames: []AppName{{Name: "dup", File: "a/application.yml", Manifest: "a/pom.xml"}, {Name: "dup", File: "b/application.yml", Manifest: "b/pom.xml"}},
		Routes:   []GatewayRoute{{File: "a/application.yml", URI: "lb://dup", URILine: 3, Paths: []GatewayPath{{Pattern: "/x/**", Line: 4}}}},
	})
	if _, err := g.SaveFileExtraction(rev, "demo", "a/src/App.java", "extracted", "", `[{"kind":"import","to":"x"}]`, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractions("demo", rev); err != nil {
		t.Fatal(err)
	}
	got := activeEdgesOf(t, s, "CALLS_SERVICE")
	if len(got) != 1 || !strings.HasSuffix(got[0], "service:external_system:demo:dup") {
		t.Errorf("an ambiguous name must not land on either module: %v", got)
	}
}

// A browser call to a path the gateway serves with a wildcard route
// (`ANY /api/customer/**`) is matched, not counted as unmatched.
func TestLocalHTTPCallCoverage_BrowserCallMatchesGatewayWildcard(t *testing.T) {
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	rep := deps.Report{Publishes: []deps.Package{
		{Name: "org.acme:shop-gateway", Ecosystem: "maven", File: "shop-gateway/pom.xml", Line: 3, Text: "artifactId", App: true},
		{Name: "org.acme:shop-customers", Ecosystem: "maven", File: "shop-customers/pom.xml", Line: 3, Text: "artifactId", App: true},
	}}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	g.SetConfigHosts("demo", &ConfigHosts{
		Routes: []GatewayRoute{{File: "shop-gateway/src/main/resources/application.yml", ID: "customers", URI: "lb://customers-service", URILine: 24,
			Paths: []GatewayPath{{Pattern: "/api/customer/**", Line: 26}}}},
		AppNames: []AppName{{Name: "customers-service", File: "shop-customers/src/main/resources/application.yml", Manifest: "shop-customers/pom.xml"}},
	})
	save := func(file string, facts string) {
		if _, err := g.SaveFileExtraction(rev, "demo", file, "extracted", "", facts, ""); err != nil {
			t.Fatal(err)
		}
	}
	save("shop-gateway/src/main/java/App.java", `[{"kind":"import","to":"x"}]`)
	save(gwScripts+"pages/OwnersPage.js", `[{"kind":"http_call","target":"/api/customer/owners","method":"GET","line":12}]`)
	save(gwScripts+"pages/StrayPage.js", `[{"kind":"http_call","target":"/api/unknown/things","method":"GET","line":7}]`)
	if _, err := g.ResolveExtractions("demo", rev); err != nil {
		t.Fatal(err)
	}
	local, unmatched, _ := g.LocalHTTPCallCoverage("demo")
	if local != 2 {
		t.Fatalf("local = %d, want both browser calls to the gateway (CALLS_SERVICE = %v)", local, activeEdgesOf(t, s, "CALLS_SERVICE"))
	}
	// presence and absence: the wildcard covers /api/customer/**, not /api/unknown/**
	if unmatched != 1 {
		t.Errorf("unmatched = %d, want 1 (only the call no route serves)", unmatched)
	}
}

func TestGatewayPatternMatches(t *testing.T) {
	cases := []struct {
		pattern, call string
		want          bool
	}{
		{"/api/customer/**", "/api/customer/owners", true},
		{"/api/customer/**", "/api/customer/owners/1/pets", true},
		{"/api/customer/**", "/api/customer", true},
		{"/api/customer/**", "/api/vet/vets", false},
		{"/api/*/owners", "/api/customer/owners", true},
		{"/api/*/owners", "/api/customer/x/owners", false},
		{"/api/{id}/owners", "/api/42/owners", true},
		{"/api/owners", "/api/owners/1", false},
	}
	for _, c := range cases {
		if got := gatewayWildcardMatches([]string{c.pattern}, c.call); got != c.want {
			t.Errorf("%s vs %s = %v, want %v", c.pattern, c.call, got, c.want)
		}
	}
}
