package viewmodel

import (
	"strings"
	"testing"
)

// W13b part 5, Part B: an address is not a card. An external system that exists only as the target of a binding is
// an address, hidden on every preset (reason "address only"); a binding arrow is not drawn where a call arrow
// joins the same two cards the same way; a binding between two cards with no call stays a dashed arrow.

const (
	adSvcA = "service:service:d:a"
	adSvcB = "service:service:d:b"
	adExt  = "service:external_system:d:billing-core"
)

func adFixture(t *testing.T) *prFixture {
	t.Helper()
	f := newPRFixture(t)
	f.node(adSvcA, "service", "service", "a", "a/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.node(adSvcB, "service", "service", "b", "b/package.json")
	f.node("code:controller:d:b/src/c", "code", "controller", "c", "b/src/c.ts")
	return f
}

func adEdges(v *View, kind string) (n int) {
	for _, e := range v.Edges {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func adTouching(v *View, key string) (out []VEdge) {
	for _, e := range v.Edges {
		if e.From == key || e.To == key {
			out = append(out, e)
		}
	}
	return out
}

func adDrawn(v *View, key string) bool {
	for _, n := range drawn(v) {
		if n.Key == key {
			return true
		}
	}
	return false
}

// 9: an external with only a binding edge.
func TestW13b_AddressOnlyExternalIsHiddenOnEveryPreset(t *testing.T) {
	f := adFixture(t)
	f.node(adExt, "service", "external_system", "billing-core", "")
	f.edge(adSvcA, adExt, "BINDS_ADDRESS")
	for _, preset := range []string{"c2", "services", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if adDrawn(v, adExt) {
			t.Errorf("%s: the address is drawn as a card", preset)
		}
		if n := hiddenCount(v, reasonAddressOnly); n != 1 {
			t.Errorf("%s: hidden with reason %q = %d, want 1: %+v", preset, reasonAddressOnly, n, v.Hidden)
		}
		if len(adTouching(v, adExt)) != 0 {
			t.Errorf("%s: an arrow touches the hidden address: %+v", preset, adTouching(v, adExt))
		}
		if !strings.Contains(RenderText(v), reasonAddressOnly) {
			t.Errorf("%s: the Hidden summary does not list %q:\n%s", preset, reasonAddressOnly, RenderText(v))
		}
	}
	// c1: no class card, and no count in one
	v, err := BuildPreset(f.st, "c1", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range v.Groups {
		if strings.HasPrefix(g.Key, "external:") {
			t.Errorf("c1: a class card %q for an address", g.Key)
		}
	}
	for _, e := range v.Edges {
		if strings.HasPrefix(e.To, "external:") {
			t.Errorf("c1: an arrow to a class: %+v", e)
		}
	}
	if n := hiddenCount(v, reasonAddressOnly); n != 1 {
		t.Errorf("c1: hidden with reason %q = %d, want 1: %+v", reasonAddressOnly, n, v.Hidden)
	}
}

// 10: the same external also called: drawn, one arrow, the call.
func TestW13b_ExternalAlsoCalledStaysWithOneArrow(t *testing.T) {
	f := adFixture(t)
	f.node(adExt, "service", "external_system", "billing-core", "")
	f.edge(adSvcA, adExt, "BINDS_ADDRESS")
	f.edge(adSvcA, adExt, "CALLS_SERVICE")
	for _, preset := range []string{"c2", "services", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if !adDrawn(v, adExt) {
			t.Errorf("%s: a called external is not drawn", preset)
		}
		if n := hiddenCount(v, reasonAddressOnly); n != 0 {
			t.Errorf("%s: address-only hidden = %d, want 0", preset, n)
		}
		to := adTouching(v, adExt)
		if len(to) != 1 || to[0].Kind != "CALLS_SERVICE" {
			t.Errorf("%s: arrows of the external = %+v, want the call only", preset, to)
		}
	}
}

// 11: two service cards with a binding and no call: one dashed arrow "binds address".
func TestW13b_BindingBetweenServicesWithNoCallStaysADashedArrow(t *testing.T) {
	f := adFixture(t)
	f.edge(adSvcA, adSvcB, "BINDS_ADDRESS")
	for _, preset := range []string{"services", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if n := adEdges(v, "BINDS_ADDRESS"); n != 1 {
			t.Errorf("%s: binding arrows = %d, want 1: %+v", preset, n, v.Edges)
			continue
		}
		if !strings.Contains(RenderText(v), "binds address") {
			t.Errorf("%s: the arrow does not read \"binds address\":\n%s", preset, RenderText(v))
		}
		if !strings.Contains(RenderMermaid(v), "-.->") {
			t.Errorf("%s: the binding is not dashed:\n%s", preset, RenderMermaid(v))
		}
	}
}

// 12: two service cards with a binding and a call: one arrow, the call.
func TestW13b_BindingBesideACallIsNotDrawn(t *testing.T) {
	f := adFixture(t)
	f.edge(adSvcA, adSvcB, "BINDS_ADDRESS")
	f.edge(adSvcA, adSvcB, "CALLS_SERVICE")
	for _, preset := range []string{"c2", "services", "c3"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if n := adEdges(v, "BINDS_ADDRESS"); n != 0 {
			t.Errorf("%s: binding arrows = %d, want 0: %+v", preset, n, v.Edges)
		}
		if n := adEdges(v, "CALLS_SERVICE"); n != 1 {
			t.Errorf("%s: call arrows = %d, want 1: %+v", preset, n, v.Edges)
		}
	}
	// the other direction is another statement: it stays
	f2 := adFixture(t)
	f2.edge(adSvcB, adSvcA, "BINDS_ADDRESS")
	f2.edge(adSvcA, adSvcB, "CALLS_SERVICE")
	v, err := BuildPreset(f2.st, "services", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if n := adEdges(v, "BINDS_ADDRESS"); n != 1 {
		t.Errorf("a binding against the direction of the call: arrows = %d, want 1: %+v", n, v.Edges)
	}
}

// 13: a pinned address-only external stays.
func TestW13b_PinnedAddressOnlyExternalStays(t *testing.T) {
	f := adFixture(t)
	f.node(adExt, "service", "external_system", "billing-core", "")
	f.edge(adSvcA, adExt, "BINDS_ADDRESS")
	spec := PresetSpec("c2", "d", "")
	spec.Pin = []string{adExt}
	v, err := BuildView(f.st, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !adDrawn(v, adExt) {
		t.Errorf("a pinned address is hidden: %+v", v.Hidden)
	}
	if n := hiddenCount(v, reasonAddressOnly); n != 0 {
		t.Errorf("address-only hidden = %d, want 0", n)
	}
}
