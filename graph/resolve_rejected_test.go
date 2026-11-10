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

func TestResolve_CallsServiceToImportedPackageKeepsBoundary(t *testing.T) {
	e := newBlobEnv(t)
	blob := e.checkout(t, "src/pay.ts", "import { ledger } from '@acme/ledger'\nledger.post()\n")
	r := e.rev(t)
	e.read(t, r, "src/pay.ts", blob,
		`[{"kind":"import","to":"@acme/ledger","symbols":["ledger"]},{"kind":"calls_service","to":"ledger"}]`)
	e.resolve(t, r)
	if got := e.activeOfType(t, "external_system"); len(got) != 1 {
		t.Errorf("call to an imported package lost its boundary: %v", got)
	}
}
