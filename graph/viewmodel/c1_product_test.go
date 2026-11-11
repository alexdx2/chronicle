package viewmodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
)

func c1Group(v *View, key string) *VGroup {
	for i := range v.Groups {
		if v.Groups[i].Key == key {
			return &v.Groups[i]
		}
	}
	return nil
}

func c1Edge(v *View, from, to, kind string) *VEdge {
	for i := range v.Edges {
		e := &v.Edges[i]
		if e.From == from && e.To == to && e.Kind == kind {
			return e
		}
	}
	return nil
}

func TestC1_ProductBoxAndActors(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	f.nodeMeta("ui:actor:d:buyer", "ui", "actor", "Buyer", "", `{"declared_by":"manifest","product":"shop"}`)
	f.nodeMeta("ui:screen:d:x", "ui", "screen", "X", "", `{"actor":"ui:actor:d:buyer"}`)
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	g := c1Group(v, "d")
	if g == nil || g.Kind != GroupKindProduct || g.Name != "Shop" {
		t.Fatalf("system box: %+v", g)
	}
	a := c1Group(v, "ui:actor:d:buyer")
	if a == nil || a.Kind != GroupKindActor || a.Name != "Buyer" || a.Stats["screens"] != 1 {
		t.Fatalf("actor group: %+v", a)
	}
	e := c1Edge(v, "ui:actor:d:buyer", "d", "uses")
	if e == nil || e.Label != "uses" || e.Weight != 1 || e.Derivation != "synthesized" {
		t.Fatalf("actor edge: %+v", e)
	}
	for _, n := range drawn(v) {
		if n.Layer == "ui" && (n.Type == "product" || n.Type == "actor") {
			t.Errorf("drawn %s", n.Key)
		}
	}
	if hiddenCount(v, "declared") != 0 {
		t.Errorf("drawn product/actor must not be listed as hidden: %+v", v.Hidden)
	}
	for _, n := range v.Nodes {
		if n.Layer == "ui" && (n.Type == "product" || n.Type == "actor") {
			t.Errorf("%s stays in View.Nodes", n.Key)
		}
	}
}

func TestC1_ExternalClasses(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.node("external:external_system:d:api.stripe.com", "external", "external_system", "api.stripe.com", "")
	f.node("external:external_system:d:erp-legacy", "external", "external_system", "erp-legacy", "")
	f.node("external:external_system:d:NotifyClient", "external", "external_system", "NotifyClient", "")
	for _, x := range []string{"api.stripe.com", "NotifyClient"} {
		f.edge("service:service:d:a", "external:external_system:d:"+x, "CALLS_SERVICE")
	}
	f.edge("service:service:d:a", "external:external_system:d:erp-legacy", "CALLS_ENDPOINT")
	// A vendor nobody calls over a conversation edge: counted, no arrow.
	f.node("external:external_system:d:api.twilio.com", "external", "external_system", "api.twilio.com", "")
	f.edge("service:service:d:a", "external:external_system:d:api.twilio.com", "DEPENDS_ON")
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	vg := c1Group(v, "external:vendor")
	if vg == nil || vg.Stats["systems"] != 2 || vg.Note != "api.stripe.com, api.twilio.com" {
		t.Fatalf("vendor: %+v", vg)
	}
	og := c1Group(v, "external:outside-the-fleet")
	if og == nil || og.Stats["systems"] != 1 {
		t.Fatalf("outside: %+v", og)
	}
	if e := c1Edge(v, "d", "external:vendor", "CALLS_SERVICE"); e == nil || e.Label != "HTTP" || e.Weight != 1 || e.Transport != "http" {
		t.Fatalf("vendor edge: %+v", e)
	}
	if e := c1Edge(v, "d", "external:outside-the-fleet", "CALLS_SERVICE"); e == nil || e.Label != "HTTP" || e.Weight != 1 {
		t.Fatalf("outside edge: %+v", e)
	}
	for _, e := range v.Edges {
		for _, k := range []string{"NotifyClient", "api.twilio.com"} {
			if e.From == "external:external_system:d:"+k || e.To == "external:external_system:d:"+k {
				t.Errorf("edge touches %s: %+v", k, e)
			}
		}
	}
	if hiddenCount(v, "noise:identifier") != 1 || hiddenCount(v, "classified") != 3 {
		t.Errorf("hidden: %+v", v.Hidden)
	}
	for _, n := range drawn(v) {
		if n.Type == "external_system" {
			t.Errorf("drawn external %s", n.Key)
		}
	}
}

func TestC1_NoProductKeepsDomainKind(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c1Group(v, "d"); g == nil || g.Kind != "domain" {
		t.Fatalf("box: %+v", g)
	}
	for _, g := range v.Groups {
		if g.Kind == GroupKindActor {
			t.Errorf("actor group %+v", g)
		}
	}
}

func TestC1_ActorBudget(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	for i := 0; i < 14; i++ {
		f.nodeMeta(fmt.Sprintf("ui:actor:d:a%02d", i), "ui", "actor", fmt.Sprintf("A%02d", i), "", `{"declared_by":"manifest"}`)
	}
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, g := range v.Groups {
		if g.Kind == GroupKindActor {
			n++
		}
	}
	if n != 12 {
		t.Errorf("actor groups = %d", n)
	}
	found := false
	for _, note := range v.Notes {
		if note == "+2 actors" {
			found = true
		}
	}
	if !found {
		t.Errorf("notes: %v", v.Notes)
	}
	if hiddenCount(v, "budget") != 2 {
		t.Errorf("hidden: %+v", v.Hidden)
	}
}

// The manifest's externals: block reaches the view through the product
// node's metadata, marshalled exactly as graph/manifest_product.go does.
func TestC1_ManifestExternalsRoundTrip(t *testing.T) {
	raw, err := json.Marshal(&manifest.ExternalsEntry{InternalSuffixes: []string{".internal"}, Vendors: []string{"vendor-x"}})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]any{"declared_by": "manifest", "externals_json": string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", string(meta))
	for _, x := range []string{"erp.acme.internal", "legacy.vendor-x.com"} {
		f.node("external:external_system:d:"+x, "external", "external_system", x, "")
		f.edge("service:service:d:a", "external:external_system:d:"+x, "CALLS_SERVICE")
	}
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c1Group(v, "external:outside-the-fleet"); g == nil || g.Note != "erp.acme.internal" {
		t.Errorf("outside: %+v", g)
	}
	if g := c1Group(v, "external:vendor"); g == nil || g.Note != "legacy.vendor-x.com" {
		t.Errorf("vendor: %+v", g)
	}
}

// The renderers append " ×N" themselves: a class arrow's Label is the base
// word only and Weight carries the number of distinct systems.
func TestC1_ClassArrowLabelHasNoWeightSuffix(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	for _, x := range []string{"api.stripe.com", "api.twilio.com"} {
		f.node("external:external_system:d:"+x, "external", "external_system", x, "")
		f.edge("service:service:d:a", "external:external_system:d:"+x, "CALLS_SERVICE")
	}
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	e := c1Edge(v, "d", "external:vendor", "CALLS_SERVICE")
	if e == nil || e.Label != "HTTP" || e.Weight != 2 {
		t.Fatalf("vendor edge: %+v", e)
	}
	txt := RenderText(v)
	if strings.Count(txt, "HTTP ×2") != 1 || strings.Contains(txt, "×2 ×2") {
		t.Errorf("text suffix:\n%s", txt)
	}
	if mm := RenderMermaid(v); strings.Contains(mm, "×2 ×2") {
		t.Errorf("mermaid suffix:\n%s", mm)
	}
}

func TestC1_ServiceCountMatchesC2(t *testing.T) {
	f := newPRFixture(t)
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	for i := 0; i < 6; i++ {
		f.node(fmt.Sprintf("service:service:d:s%d", i), "service", "service", fmt.Sprintf("s%d", i), fmt.Sprintf("s%d/package.json", i))
	}
	// s0..s4 own a component; s5 owns nothing and talks to nobody.
	for i := 0; i < 5; i++ {
		f.node(fmt.Sprintf("code:controller:d:s%d/src/c", i), "code", "controller", fmt.Sprintf("c%d", i), fmt.Sprintf("s%d/src/c.ts", i))
	}
	c2, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	cards := 0
	for _, g := range c2.Groups {
		if g.Kind == "service" {
			cards++
		}
	}
	if cards != 5 {
		t.Fatalf("c2 draws %d service cards, want 5", cards)
	}
	c1, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c1Group(c1, "d"); g == nil || g.Stats["services"] != cards {
		t.Fatalf("c1 box services: %+v want %d", g, cards)
	}
}

// A C1 spec that filters a service out of the box: that service was never in
// the box count, so being empty on C2 must not take another off.
func TestC1_FilteredEmptyServiceDoesNotShrinkCount(t *testing.T) {
	f := newPRFixture(t)
	f.nodeMeta("ui:product:d:shop", "ui", "product", "Shop", "", `{"declared_by":"manifest"}`)
	for _, n := range []string{"a", "b", "c", "d", "e", "x"} {
		f.node("service:service:d:"+n, "service", "service", n, n+"/package.json")
	}
	for _, n := range []string{"a", "b", "c", "d", "e"} { // x owns nothing: empty on C2
		f.node("code:controller:d:"+n+"/src/c", "code", "controller", "k"+n, n+"/src/c.ts")
	}
	spec := PresetSpec("c1", "d", "")
	spec.Filter = &FilterSpec{Name: "[^x]*"}
	v, err := BuildView(f.st, spec)
	if err != nil {
		t.Fatal(err)
	}
	if g := c1Group(v, "d"); g == nil || g.Stats["services"] != 5 {
		t.Fatalf("box services: %+v want 5", g)
	}
}
