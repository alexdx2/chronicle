package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// activeNamed returns the active nodes of the test domain with the given name.
func (e *blobEnv) activeNamed(t *testing.T, name string) []store.NodeRow {
	t.Helper()
	nodes, err := e.s.ListNodes(store.NodeFilter{Domain: "testapp"})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.NodeRow
	for _, n := range nodes {
		if n.Name == name && n.Status == "active" {
			out = append(out, n)
		}
	}
	return out
}

func (e *blobEnv) activeOfType(t *testing.T, typ string) []store.NodeRow {
	t.Helper()
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp"})
	var out []store.NodeRow
	for _, n := range nodes {
		if n.NodeType == typ && n.Status == "active" {
			out = append(out, n)
		}
	}
	return out
}

func TestResolve_RejectedTopicLeavesNoNode(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/battle.producer.ts", "emit('battle-results', payload)\n")
	r := e.rev(t)
	e.read(t, r, "src/battle.producer.ts", blob,
		`[{"kind":"produces","to":"battle-results","transport":"kafka"},{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r)

	if got := e.activeNamed(t, "battle-results"); len(got) != 1 {
		t.Errorf("want topic battle-results active, got %v", got)
	}
	if got := e.activeNamed(t, "battle.result"); len(got) != 0 {
		t.Errorf("invented topic battle.result is still active: %v", got)
	}
}

func TestResolve_RejectedHTTPCallLeavesNoExternal(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/pay.ts", "export const x = 1\n")
	r := e.rev(t)
	e.read(t, r, "src/pay.ts", blob,
		`[{"kind":"http_call","target":"http://billing-ledger/charge","method":"POST"}]`)
	e.resolve(t, r)

	if got := e.activeOfType(t, "external_system"); len(got) != 0 {
		t.Errorf("rejected http_call left external_system nodes: %v", got)
	}
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, ed := range edges {
		if ed.Active {
			t.Errorf("active CALLS_ENDPOINT %s", ed.EdgeKey)
		}
	}
}

func TestResolve_CallsServiceToLocalFunction(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/repo.ts", "import { getDb } from './db'\nexport function f() { return getDb() }\n")
	r := e.rev(t)
	e.read(t, r, "src/repo.ts", blob,
		`[{"kind":"import","to":"./db","symbols":["getDb"]},{"kind":"calls_service","to":"getDb"}]`)
	e.resolve(t, r)

	if got := e.activeOfType(t, "external_system"); len(got) != 0 {
		t.Errorf("a bare function name became an external_system: %v", got)
	}
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	for _, ed := range edges {
		if ed.Active {
			t.Errorf("active CALLS_SERVICE %s", ed.EdgeKey)
		}
	}
}

func TestResolve_CallsServiceToKnownService(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "service:service:testapp:tom-api", Layer: "service", NodeType: "service",
		DomainKey: "testapp", Name: "tom-api", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	blob := e.checkout(t, "src/client.ts", "call('tom-api')\n")
	r := e.rev(t)
	e.read(t, r, "src/client.ts", blob, `[{"kind":"calls_service","to":"tom-api"}]`)
	e.resolve(t, r)

	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	n := 0
	for _, ed := range edges {
		if ed.Active && ed.ToNodeKey == "service:service:testapp:tom-api" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want 1 active CALLS_SERVICE to tom-api, got %d (%v)", n, edges)
	}
}

func TestResolve_RejectedTopicStaysRetiredAfterTrustRecalc(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/battle.producer.ts", "emit('battle-results', payload)\n")
	r := e.rev(t)
	e.read(t, r, "src/battle.producer.ts", blob,
		`[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r)
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp", NodeType: "topic"})
	for _, n := range nodes {
		if err := e.g.RecalculateNodeTrust(n.NodeID); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.activeNamed(t, "battle.result"); len(got) != 0 {
		t.Errorf("trust recalculation revived the invented topic: %v", got)
	}
}

// A symbol the file imports from a package is a code reference: calling it is
// calling a library, and whatever host the library talks to shows up as the
// http_call or the configured host that names it. (Until the network-peer rule
// this minted an external system named after the symbol.)
func TestResolve_CallsServiceToImportedPackageSymbolIsACodeReference(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/pay.ts", "import { ledger } from '@acme/ledger'\nledger.post()\n")
	r := e.rev(t)
	e.read(t, r, "src/pay.ts", blob,
		`[{"kind":"import","to":"@acme/ledger","symbols":["ledger"]},{"kind":"calls_service","to":"ledger"}]`)
	e.resolve(t, r)
	if got := e.activeOfType(t, "external_system"); len(got) != 0 {
		t.Errorf("a symbol imported from a package became an external system: %v", got)
	}
}

func nodeStatusByName(t *testing.T, e *blobEnv, name string) string {
	t.Helper()
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp"})
	for _, n := range nodes {
		if n.Name == name {
			return n.Status
		}
	}
	return "absent"
}

const bProducerFacts = `[{"kind":"produces","to":"battle-results","transport":"kafka"}]`
const aCallsBFacts = `[{"kind":"import","to":"./b.service","symbols":["BService"]},{"kind":"calls_service","to":"BService","from_type":"provider"}]`

func TestResolve_RejectedFactDoesNotRetireAnotherFilesNode(t *testing.T) {
	for _, separate := range []bool{false, true} {
		e := newBlobEnv(t)
		bb := e.checkout(t, "src/b.service.ts", "emit('battle-results', 1)\n")
		ab := e.checkout(t, "src/a.service.ts", "export const x = 1\n")
		r1 := e.rev(t)
		e.read(t, r1, "src/b.service.ts", bb, bProducerFacts)
		if separate {
			e.resolve(t, r1)
			r1 = e.rev(t)
		}
		e.read(t, r1, "src/a.service.ts", ab, aCallsBFacts)
		e.resolve(t, r1)
		nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp"})
		found := false
		for _, n := range nodes {
			if n.FilePath == "src/b.service.ts" {
				found = true
				if n.Status != "active" {
					t.Errorf("separate=%v: b.service node %s is %s", separate, n.NodeKey, n.Status)
				}
			}
		}
		if !found {
			t.Errorf("separate=%v: b.service node missing", separate)
		}
	}
}

func TestResolve_RetiredNodeComesBackWhenStatedBySameFile(t *testing.T) {
	e := newBlobEnv(t)
	b1 := e.checkout(t, "src/p.ts", "emit('battle-results')\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/p.ts", b1, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r1)
	if s := nodeStatusByName(t, e, "battle.result"); s != "stale" {
		t.Fatalf("run 1: topic status %s, want stale", s)
	}
	b2 := e.checkout(t, "src/p.ts", "emit('battle.result')\n")
	r2 := e.rev(t)
	e.read(t, r2, "src/p.ts", b2, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r2)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("run 2: topic status %s, want active", s)
	}
	nodes, _ := e.s.ListNodes(store.NodeFilter{Domain: "testapp", NodeType: "topic"})
	for _, n := range nodes {
		_ = e.g.RecalculateNodeTrust(n.NodeID)
	}
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("after trust recalc: %s", s)
	}
}

func TestResolve_RetiredNodeComesBackWhenStatedByAnotherFile(t *testing.T) {
	e := newBlobEnv(t)
	b1 := e.checkout(t, "src/p.ts", "emit('battle-results')\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/p.ts", b1, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r1)
	b2 := e.checkout(t, "src/c.ts", "on('battle.result')\n")
	r2 := e.rev(t)
	e.read(t, r2, "src/c.ts", b2, `[{"kind":"consumes","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r2)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("topic status %s, want active", s)
	}
}

func TestResolve_NodeAlsoStatedByVerifiedFileStays(t *testing.T) {
	e := newBlobEnv(t)
	b1 := e.checkout(t, "src/p.ts", "emit('battle-results')\n")
	b2 := e.checkout(t, "src/c.ts", "on('battle.result')\n")
	r := e.rev(t)
	e.read(t, r, "src/p.ts", b1, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.read(t, r, "src/c.ts", b2, `[{"kind":"consumes","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("topic status %s, want active", s)
	}
}

func TestResolve_NodeOfUnverifiedEdgeStays(t *testing.T) {
	e := newBlobEnv(t)
	// the file is not on disk: the assertion cannot be checked, not refuted
	r := e.rev(t)
	e.read(t, r, "src/gone.ts", "", `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("topic status %s, want active", s)
	}
}

func TestResolve_CallsServiceKnownBareNames(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "service:service:testapp:notifications", Layer: "service", NodeType: "service",
		DomainKey: "testapp", Name: "notifications", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	e.g.SetConfigHosts("testapp", &ConfigHosts{
		Entries: []ConfigEntry{{Key: "REDIS_URL", URL: "redis://redis:6379", Host: "redis"}},
		Aliases: []HostAlias{{Host: "mailer", Service: "notifications"}},
	})
	blob := e.checkout(t, "src/c.ts", "call(notifications, redis, mailer, getDb)\n")
	r := e.rev(t)
	e.read(t, r, "src/c.ts", blob,
		`[{"kind":"calls_service","to":"notifications"},{"kind":"calls_service","to":"redis"},{"kind":"calls_service","to":"mailer"},{"kind":"calls_service","to":"getDb"}]`)
	e.resolve(t, r)
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	to := map[string]bool{}
	for _, ed := range edges {
		if ed.Active {
			to[ed.ToNodeKey] = true
		}
	}
	if !to["service:service:testapp:notifications"] {
		t.Errorf("notifications unresolved: %v", to)
	}
	n := 0
	for k := range to {
		if k == "service:external_system:testapp:get-db" || k == "service:external_system:testapp:getdb" {
			n++
		}
	}
	if n != 0 || len(e.activeNamed(t, "getDb")) != 0 {
		t.Errorf("getDb got a node: %v", to)
	}
	t.Logf("targets: %v", to)
	for _, k := range []string{"service:external_system:testapp:redis", "service:external_system:testapp:mailer"} {
		if !to[k] {
			t.Errorf("no CALLS_SERVICE to %s: %v", k, to)
		}
	}
}

func TestResolve_CallsServiceToInfraNodeLandsOnIt(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "infra:cache:testapp:redis", Layer: "infra", NodeType: "cache",
		DomainKey: "testapp", Name: "redis", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	blob := e.checkout(t, "src/c.ts", "call(notifications, redis, mailer, getDb)\n")
	r := e.rev(t)
	e.read(t, r, "src/c.ts", blob, `[{"kind":"calls_service","to":"redis"}]`)
	e.resolve(t, r)
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	ok := false
	for _, ed := range edges {
		if ed.Active && ed.ToNodeKey == "infra:cache:testapp:redis" {
			ok = true
		}
	}
	if !ok {
		t.Errorf("call did not land on the infra node: %v", edges)
	}
	if len(e.activeOfType(t, "external_system")) != 0 {
		t.Errorf("external_system minted for an infra node")
	}
}

func TestResolve_RejectedCallDoesNotRetireDeclaredInfraNode(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "infra:cache:testapp:redis", Layer: "infra", NodeType: "cache",
		DomainKey: "testapp", Name: "redis", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: `{"declared_by":"manifest"}`,
	}); err != nil {
		t.Fatal(err)
	}
	blob := e.checkout(t, "src/c.ts", "call()\n")
	r := e.rev(t)
	e.read(t, r, "src/c.ts", blob, `[{"kind":"calls_service","to":"redis"}]`)
	e.resolve(t, r)
	if s := nodeStatusByName(t, e, "redis"); s != "active" {
		t.Errorf("declared infra node is %s", s)
	}
}

func TestResolve_RejectedCallDoesNotRetireExistingServiceNode(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "service:service:testapp:tom-api", Layer: "service", NodeType: "service",
		DomainKey: "testapp", Name: "tom-api", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	blob := e.checkout(t, "src/c.ts", "call()\n")
	r := e.rev(t)
	e.read(t, r, "src/c.ts", blob, `[{"kind":"calls_service","to":"tom-api"}]`)
	e.resolve(t, r)
	if s := nodeStatusByName(t, e, "tom-api"); s != "active" {
		t.Errorf("existing service node is %s", s)
	}
}
