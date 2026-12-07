package graph

import (
	"encoding/json"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A deploy binding is a BINDS_ADDRESS edge from the unit (external: it runs from another repository)
// to what the address names, one edge per pair with every variable and environment in its metadata.
func TestBindings_Edge(t *testing.T) {
	e := newBlobEnv(t)
	const body = "env:\n  - name: RATES_URL\n    value: http://acme-rates:80\n"
	site := PrefixSite{File: "values.yaml", Line: 3, Text: "value: http://acme-rates:80"}
	c := &ConfigHosts{Root: e.root}
	c.AddBinding(EnvBinding{Unit: "acme-pricer", UnitSite: PrefixSite{File: "values.yaml", Line: 2, Text: "- name: RATES_URL"}, Var: "RATES_URL", Value: "http://acme-rates:80", Site: site, Env: "base", Target: "acme-rates"})
	c.AddBinding(EnvBinding{Unit: "acme-pricer", Var: "RATES_URL", Value: "http://acme-rates:81", Site: site, Env: "prod", Target: "acme-rates"})
	c.AddBinding(EnvBinding{Unit: "acme-pricer", Var: "GEO_URL", Value: "http://{{x}}", Site: site, Env: "base", Target: ""})
	e.g.SetConfigHosts("testapp", c)
	blob := e.checkout(t, "values.yaml", body)
	r := e.rev(t)
	e.read(t, r, "values.yaml", blob, `[]`)
	e.resolve(t, r)

	active := true
	edges, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS", Active: &active})
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 1 {
		t.Fatalf("want one edge for the pair, got %d", len(edges))
	}
	var md struct {
		Var, Environment string
		Bindings         []struct{ Var, Environment string }
	}
	if err := json.Unmarshal([]byte(edges[0].Metadata), &md); err != nil {
		t.Fatal(err)
	}
	if len(md.Bindings) != 2 || md.Var != "RATES_URL" || md.Environment != "base" || md.Bindings[1].Environment != "prod" {
		t.Errorf("metadata = %s", edges[0].Metadata)
	}
	unit, err := e.s.GetNodeByKey(edges[0].FromNodeKey)
	if err != nil || unit == nil || unit.Status != "external" || unit.Name != "acme-pricer" {
		t.Errorf("the unit is an external service node: %+v %v", unit, err)
	}
	if svcs := e.activeOfType(t, "service"); len(svcs) != 0 {
		t.Errorf("a deployed unit of another repository is no service of this one: %v", svcs)
	}
}
