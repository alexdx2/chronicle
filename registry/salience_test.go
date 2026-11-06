package registry

import (
	"strings"
	"testing"
)

func TestSaliencePolicy_RenderRuleLookup(t *testing.T) {
	p := &SaliencePolicy{
		RenderPolicy: map[string]map[string]RenderRule{
			"type:data.dto": {
				"default": {RenderMode: "hidden"},
				"focus":   {RenderMode: "expandable_detail"},
			},
		},
		Roles: map[string]RoleRule{
			"request_dto": {Promotable: true, MaxTier: "secondary"},
		},
	}

	rule, ok := p.Rule("type:data.dto", "default")
	if !ok || rule.RenderMode != "hidden" {
		t.Fatalf("default rule: got %+v ok=%v", rule, ok)
	}
	rule, ok = p.Rule("type:data.dto", "focus")
	if !ok || rule.RenderMode != "expandable_detail" {
		t.Fatalf("focus rule: got %+v ok=%v", rule, ok)
	}
	if _, ok := p.Rule("type:data.dto", "c3"); ok {
		t.Fatalf("c3 rule should not exist")
	}

	role, ok := p.Role("request_dto")
	if !ok || !role.Promotable || role.MaxTier != "secondary" {
		t.Fatalf("role: got %+v ok=%v", role, ok)
	}
}

func TestLoad_ParsesSalienceSection(t *testing.T) {
	yaml := []byte(`
version: "1"
layers: [data]
node_types:
  data: [dto, entity]
salience:
  render_policy:
    "type:data.dto":
      default: { render_mode: hidden }
    "role:entity":
      default: { tier: primary, render_mode: box }
  roles:
    entity: { promotable: true }
  noise_roles: [generated]
`)
	r, err := Load(yaml)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := r.SaliencePolicy()
	if p == nil {
		t.Fatal("SaliencePolicy() == nil")
	}
	if rule, ok := p.Rule("role:entity", "default"); !ok || rule.Tier != "primary" || rule.RenderMode != "box" {
		t.Fatalf("role:entity rule: %+v ok=%v", rule, ok)
	}
	if !p.IsNoiseRole("generated") {
		t.Fatal("generated should be a noise role")
	}
}

func TestLoad_NoSalienceSection_FallsBackToDefaultSalience(t *testing.T) {
	// A project chronicle.types.yaml that customizes types but has no
	// salience: section must inherit the built-in salience defaults —
	// otherwise every diagram collapses to hidden (real regression).
	yaml := []byte(`
version: "1"
layers: [data]
node_types:
  data: [dto]
`)
	r, err := Load(yaml)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := r.SaliencePolicy()
	if p == nil {
		t.Fatal("SaliencePolicy() must be non-nil even when absent")
	}
	if rule, ok := p.Rule("type:contract.endpoint", "default"); !ok || rule.Tier != "primary" {
		t.Fatalf("endpoint must inherit default salience: %+v ok=%v", rule, ok)
	}
	if !p.IsNoiseRole("generated") {
		t.Fatal("default noise_roles must be inherited")
	}
}

func TestLoad_PartialSalience_MergesOverDefaults(t *testing.T) {
	yaml := []byte(`
version: "1"
layers: [data]
node_types:
  data: [dto]
salience:
  render_policy:
    "type:data.dto": { default: { tier: secondary, render_mode: badge } }
  roles:
    helper: { promotable: true }
`)
	r, err := Load(yaml)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := r.SaliencePolicy()
	// User entry wins for its key.
	if rule, ok := p.Rule("type:data.dto", "default"); !ok || rule.RenderMode != "badge" || rule.Tier != "secondary" {
		t.Fatalf("user dto rule must win: %+v ok=%v", rule, ok)
	}
	// User key replaces the WHOLE level-map for that key: the default
	// focus-level dto rule is gone (predictable per-key granularity).
	if _, ok := p.Rule("type:data.dto", "focus"); ok {
		t.Fatal("user key must replace the whole level-map for that key")
	}
	// Untouched default keys survive.
	if rule, ok := p.Rule("type:contract.endpoint", "default"); !ok || rule.Tier != "primary" {
		t.Fatalf("default endpoint rule must survive merge: %+v ok=%v", rule, ok)
	}
	// User role overrides that role; default roles survive.
	if rr, ok := p.Role("helper"); !ok || !rr.Promotable {
		t.Fatalf("user helper role must win: %+v ok=%v", rr, ok)
	}
	if rr, ok := p.Role("entity"); !ok || !rr.Promotable {
		t.Fatalf("default entity role must survive: %+v ok=%v", rr, ok)
	}
	// noise_roles not set by user -> defaults inherited.
	if !p.IsNoiseRole("test_fixture") {
		t.Fatal("default noise_roles must be inherited when user omits them")
	}
}

func TestLoad_MergeDoesNotMutateDefaults(t *testing.T) {
	yaml := []byte(`
version: "1"
layers: [data]
node_types:
  data: [dto]
salience:
  render_policy:
    "type:contract.endpoint": { default: { tier: detail, render_mode: hidden } }
`)
	if _, err := Load(yaml); err != nil {
		t.Fatalf("Load: %v", err)
	}
	// A later independent load of the defaults must be unaffected.
	r2, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	if rule, ok := r2.SaliencePolicy().Rule("type:contract.endpoint", "default"); !ok || rule.Tier != "primary" {
		t.Fatalf("defaults were mutated by a prior merge: %+v ok=%v", rule, ok)
	}
}

func TestLoadDefaults_HasSaliencePolicy(t *testing.T) {
	r, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	p := r.SaliencePolicy()
	if rule, ok := p.Rule("type:contract.endpoint", "default"); !ok || rule.Tier != "primary" {
		t.Fatalf("endpoint should default to primary: %+v ok=%v", rule, ok)
	}
	if rule, ok := p.Rule("type:service.service", "default"); !ok || rule.Tier != "primary" {
		t.Fatalf("service should default to primary: %+v ok=%v", rule, ok)
	}
	if rule, ok := p.Rule("type:data.field", "default"); !ok || rule.RenderMode != "hidden" {
		t.Fatalf("field should default to hidden: %+v ok=%v", rule, ok)
	}
}

func TestSaliencePolicy_KnownRoles(t *testing.T) {
	p := &SaliencePolicy{
		RenderPolicy: map[string]map[string]RenderRule{
			"type:data.dto": {"default": {RenderMode: "hidden"}},
			"role:entity":   {"default": {Tier: "primary"}},
			"role:port":     {"default": {Tier: "primary"}},
		},
		Roles:      map[string]RoleRule{"request_dto": {Promotable: true}, "entity": {Promotable: true}},
		NoiseRoles: []string{"generated"},
	}
	got := p.KnownRoles()
	// union of role: render keys + Roles keys + noise roles + "unknown", sorted, deduped
	want := map[string]bool{"entity": true, "port": true, "request_dto": true, "generated": true, "unknown": true}
	if len(got) != len(want) {
		t.Fatalf("KnownRoles=%v want keys %v", got, want)
	}
	for _, r := range got {
		if !want[r] {
			t.Errorf("unexpected role %q", r)
		}
	}
	// must be sorted
	for i := 1; i < len(got); i++ {
		if got[i-1] > got[i] {
			t.Fatalf("not sorted: %v", got)
		}
	}
}

func TestLoad_RejectsInvalidSalienceValues(t *testing.T) {
	cases := []struct {
		name     string
		salience string
		wantSub  string
	}{
		{"bad tier", `
  render_policy:
    "type:data.dto": { default: { tier: primry } }`, "tier"},
		{"bad render_mode", `
  render_policy:
    "type:data.dto": { default: { render_mode: boxx } }`, "render_mode"},
		{"unnamespaced key", `
  render_policy:
    "data.dto": { default: { render_mode: hidden } }`, "namespaced"},
		{"bad max_tier", `
  roles:
    helper: { promotable: false, max_tier: primry }`, "max_tier"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			y := []byte("version: \"1\"\nlayers: [data]\nnode_types:\n  data: [dto]\nsalience:" + tc.salience + "\n")
			_, err := Load(y)
			if err == nil {
				t.Fatalf("Load should reject %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q should mention %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestLoad_MinDemoteConfidence(t *testing.T) {
	// User value wins.
	y := []byte("version: \"1\"\nlayers: [data]\nnode_types:\n  data: [dto]\nsalience:\n  min_demote_confidence: 0.9\n")
	r, err := Load(y)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := r.SaliencePolicy().DemoteConfidenceThreshold(); got != 0.9 {
		t.Fatalf("user threshold: got %v want 0.9", got)
	}
	// Defaults carry 0.7.
	rd, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	if got := rd.SaliencePolicy().DemoteConfidenceThreshold(); got != 0.7 {
		t.Fatalf("default threshold: got %v want 0.7", got)
	}
	// Out of range rejected.
	bad := []byte("version: \"1\"\nlayers: [data]\nnode_types:\n  data: [dto]\nsalience:\n  min_demote_confidence: 1.5\n")
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "min_demote_confidence") {
		t.Fatalf("out-of-range threshold must be rejected, got err=%v", err)
	}
}

func TestLoad_NoisePaths(t *testing.T) {
	// Defaults ship path patterns for all three classes.
	rd, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	np := rd.SaliencePolicy().NoisePaths
	for _, class := range []string{"generated", "test", "vendor"} {
		if len(np[class]) == 0 {
			t.Errorf("defaults must ship noise_paths for %q", class)
		}
	}
	// User override replaces per class, keeps others.
	y := []byte("version: \"1\"\nlayers: [data]\nnode_types:\n  data: [dto]\nsalience:\n  noise_paths:\n    generated: [\"codegen/\"]\n")
	r, err := Load(y)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := r.SaliencePolicy().NoisePaths
	if len(got["generated"]) != 1 || got["generated"][0] != "codegen/" {
		t.Fatalf("user generated patterns must win: %v", got["generated"])
	}
	if len(got["test"]) == 0 {
		t.Fatal("default test patterns must survive per-class merge")
	}
	// Unknown class rejected (closed vocab: generated|test|vendor).
	bad := []byte("version: \"1\"\nlayers: [data]\nnode_types:\n  data: [dto]\nsalience:\n  noise_paths:\n    junk: [\"x/\"]\n")
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "noise_paths") {
		t.Fatalf("unknown noise class must be rejected, got err=%v", err)
	}
}

func TestLoadDefaults_KnownRolesNonEmpty(t *testing.T) {
	r, _ := LoadDefaults()
	roles := r.SaliencePolicy().KnownRoles()
	if len(roles) < 5 {
		t.Fatalf("expected several default roles, got %v", roles)
	}
	found := map[string]bool{}
	for _, x := range roles {
		found[x] = true
	}
	for _, must := range []string{"entity", "request_dto", "helper", "unknown"} {
		if !found[must] {
			t.Errorf("default roles missing %q (got %v)", must, roles)
		}
	}
}

func TestLoadDefaults_RoleVocabIsSemantic(t *testing.T) {
	r, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	roles := r.SaliencePolicy().KnownRoles()
	found := map[string]bool{}
	for _, x := range roles {
		found[x] = true
	}
	// The full semantic vocabulary must be classifiable (spec §3.3 minus
	// type duplicates).
	for _, must := range []string{"dto", "value_object", "gateway", "config", "repository", "mapper", "port", "aggregate"} {
		if !found[must] {
			t.Errorf("semantic role %q missing from default vocab (got %v)", must, roles)
		}
	}
	// Roles that merely duplicate node_types dilute LLM classification and
	// must NOT be in the vocabulary.
	for _, dup := range []string{"controller", "resolver", "interface"} {
		if found[dup] {
			t.Errorf("type-duplicating role %q must not be in the vocab", dup)
		}
	}
}

// Infrastructure and product-surface types must carry an explicit policy:
// Resolve hides any type without one, which is exactly how Kafka/Redis
// vanished from every C1/C2 and how ui.screen would vanish next.
func TestLoadDefaults_InfraAndUITypesHavePolicy(t *testing.T) {
	r, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	p := r.SaliencePolicy()
	for _, nt := range []string{"broker", "database", "cache", "queue", "infrastructure"} {
		rule, ok := p.Rule("type:infra."+nt, "default")
		if !ok || rule.Tier != "primary" || rule.RenderMode != "box" {
			t.Errorf("infra.%s should default to primary/box: %+v ok=%v", nt, rule, ok)
		}
	}
	if rule, ok := p.Rule("type:ui.screen", "default"); !ok || rule.RenderMode != "box" {
		t.Errorf("ui.screen should default to box: %+v ok=%v", rule, ok)
	}
	if rule, ok := p.Rule("type:ui.screen", "c2"); !ok || rule.RenderMode != "badge" {
		t.Errorf("ui.screen at c2 should be a badge (like endpoints): %+v ok=%v", rule, ok)
	}
	if rule, ok := p.Rule("type:ui.product", "default"); !ok || rule.RenderMode != "box" {
		t.Errorf("ui.product should default to box: %+v ok=%v", rule, ok)
	}
	if rule, ok := p.Rule("type:ui.actor", "default"); !ok || rule.Tier != "primary" || rule.RenderMode != "box" {
		t.Errorf("ui.actor should default to primary/box: %+v ok=%v", rule, ok)
	}
	for _, alt := range []string{"c2", "c3"} {
		if rule, ok := p.Rule("type:ui.actor", alt); !ok || rule.RenderMode != "hidden" {
			t.Errorf("ui.actor at %s should be hidden: %+v ok=%v", alt, rule, ok)
		}
	}
	for _, nt := range []string{"panel", "control"} {
		rule, ok := p.Rule("type:ui."+nt, "default")
		if !ok || rule.RenderMode != "hidden" {
			t.Errorf("ui.%s should default to hidden: %+v ok=%v", nt, rule, ok)
		}
		if rule, ok := p.Rule("type:ui."+nt, "focus"); !ok || rule.RenderMode != "expandable_detail" {
			t.Errorf("ui.%s at focus should be expandable_detail: %+v ok=%v", nt, rule, ok)
		}
	}
}

// Every registered node type must have a render policy: Resolve hides a
// type without one, and a silently hidden type is how whole layers went
// missing from diagrams. A new type in node_types without a policy line is
// a build failure here, not a blank spot on someone's diagram.
func TestLoadDefaults_EveryNodeTypeHasRenderPolicy(t *testing.T) {
	r, err := LoadDefaults()
	if err != nil {
		t.Fatalf("LoadDefaults: %v", err)
	}
	p := r.SaliencePolicy()
	for _, layer := range r.Layers() {
		for _, nt := range r.ValidNodeTypes(layer) {
			if _, ok := p.Rule("type:"+layer+"."+nt, "default"); !ok {
				t.Errorf("no render policy for type:%s.%s (it would be hidden everywhere)", layer, nt)
			}
		}
	}
}
