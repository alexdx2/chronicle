package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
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

func TestResolve_ModelChannelEvidenceKeepsBothGradesActive(t *testing.T) {
	e := newBlobEnv(t)
	file := "src/battle.producer.ts"
	blob := e.checkout(t, file, "broker.publish('battle-results', payload)\nemitter.emit('local-result', payload)\nimport { broker, emitter } from 'brokerlib';\n")
	r := e.rev(t)
	e.read(t, r, file, blob, `[
		{"kind":"produces","to":"battle-results","transport":"kafka","line":1},
		{"kind":"produces","to":"local-result","line":2},
		{"kind":"produces","to":"invented-channel","line":2}
	]`)
	e.resolve(t, r)

	edges, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if err != nil {
		t.Fatal(err)
	}
	byTopic := make(map[string]store.EdgeRow)
	for _, edge := range edges {
		byTopic[edge.ToNodeKey] = edge
	}
	for _, tt := range []struct {
		name, grade string
		line        int
	}{
		{"battle-results", "verified", 1},
		{"local-result", "unverified", 2},
		{"invented-channel", "unverified", 2},
	} {
		node, err := e.s.GetNodeByKey("contract:topic:testapp:" + tt.name)
		if err != nil || node.Status != "active" {
			t.Fatalf("want %s active, got %+v (%v)", tt.name, node, err)
		}
		edge := byTopic[node.NodeKey]
		if !edge.Active {
			t.Fatalf("want active producer for %s, got %+v", tt.name, edge)
		}
		rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
		if err != nil || len(rows) != 1 || rows[0].EvidenceStatus != "valid" ||
			rows[0].VerificationStatus != tt.grade || rows[0].LineStart != tt.line ||
			!verify.IsChannelNameAssertion(rows[0].AssertionKind, []byte(rows[0].Assertion)) {
			t.Errorf("want %s grade %s at line %d, got %+v (%v)", tt.name, tt.grade, tt.line, rows, err)
		}
	}
}

func TestResolve_ModelChannelReverificationRelocatesCitation(t *testing.T) {
	e := newBlobEnv(t)
	const file, call = "src/broker.ts", "broker.publish('orders', data)\nimport { broker, emitter } from 'brokerlib';\n"
	blob := e.checkout(t, file, call)
	rev := e.rev(t)
	e.read(t, rev, file, blob, `[{"kind":"produces","to":"orders","line":1}]`)
	e.resolve(t, rev)
	const edgeKey = "code:provider:testapp:src/broker->contract:topic:testapp:orders:PUBLISHES_TOPIC"
	check := func(line int) {
		t.Helper()
		edge, err := e.s.GetEdgeByKey(edgeKey)
		if err != nil || !edge.Active {
			t.Fatalf("expected active producer edge, got %+v (%v)", edge, err)
		}
		rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
		if err != nil || len(rows) != 1 || rows[0].VerificationStatus != "verified" || rows[0].LineStart != line {
			t.Fatalf("expected verified producer evidence at line %d, got %+v (%v)", line, rows, err)
		}
	}
	check(1)
	e.checkout(t, file, "const unrelated = 1\n"+call)
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles([]string{file}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.VerifyFileEvidence(file, e.rev(t), "testapp"); err != nil {
		t.Fatal(err)
	}
	check(2)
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

func TestResolve_UnsupportedTopicStaysAssertedAfterTrustRecalc(t *testing.T) {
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
	if got := e.activeNamed(t, "battle.result"); len(got) != 1 {
		t.Errorf("trust recalculation should keep the asserted topic active: %v", got)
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
	b1 := e.checkout(t, "src/p.ts", "broker.publish('battle.result', payload)\nimport { broker, emitter } from 'brokerlib';\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/p.ts", b1, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r1)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Fatalf("run 1: topic status %s, want active", s)
	}
	gone := e.checkout(t, "src/p.ts", "export {}\n")
	r2 := e.rev(t)
	e.read(t, r2, "src/p.ts", gone, `[]`)
	retireTopicsReadAsEmpty(t, e, r2)
	if s := nodeStatusByName(t, e, "battle.result"); s != "stale" {
		t.Fatalf("run 2: topic status %s, want stale", s)
	}
	b3 := e.checkout(t, "src/p.ts", "broker.publish('battle.result', newPayload)\nimport { broker, emitter } from 'brokerlib';\n")
	r3 := e.rev(t)
	e.read(t, r3, "src/p.ts", b3, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r3)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("run 3: topic status %s, want active", s)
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
	b1 := e.checkout(t, "src/p.ts", "broker.publish('battle.result', payload)\nimport { broker, emitter } from 'brokerlib';\n")
	r1 := e.rev(t)
	e.read(t, r1, "src/p.ts", b1, `[{"kind":"produces","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r1)
	gone := e.checkout(t, "src/p.ts", "export {}\n")
	r2 := e.rev(t)
	e.read(t, r2, "src/p.ts", gone, `[]`)
	retireTopicsReadAsEmpty(t, e, r2)
	if s := nodeStatusByName(t, e, "battle.result"); s != "stale" {
		t.Fatalf("topic status %s, want stale after removal", s)
	}
	b3 := e.checkout(t, "src/c.ts", "broker.subscribe('battle.result')\nimport { broker } from 'brokerlib';\n")
	r3 := e.rev(t)
	e.read(t, r3, "src/c.ts", b3, `[{"kind":"consumes","to":"battle.result","transport":"kafka"}]`)
	e.resolve(t, r3)
	if s := nodeStatusByName(t, e, "battle.result"); s != "active" {
		t.Errorf("topic status %s, want active", s)
	}
}

func retireTopicsReadAsEmpty(t *testing.T, e *blobEnv, revision int64) {
	t.Helper()
	files := []string{"src/p.ts"}
	if _, _, _, err := e.s.MarkEvidenceStaleByFiles(files); err != nil {
		t.Fatal(err)
	}
	e.resolve(t, revision)
	if _, _, err := e.s.RetireUnbackedByFiles("testapp", files, revision); err != nil {
		t.Fatal(err)
	}
}

func TestResolve_NodeAlsoStatedByVerifiedFileStays(t *testing.T) {
	e := newBlobEnv(t)
	b1 := e.checkout(t, "src/p.ts", "emit('battle-results')\nimport { emit } from 'brokerlib';\n")
	b2 := e.checkout(t, "src/c.ts", "broker.subscribe('battle.result')\nimport { broker } from 'brokerlib';\n")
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

func TestResolve_ModelEndpointPathGradesAndRepointsEvidence(t *testing.T) {
	e := newBlobEnv(t)
	file := "src/routes.ts"
	blob := e.checkout(t, file, "import { ApplyRequestSchema, OrderSchema } from './schema'\n"+
		"route('GET', '/orders/:id', order)\n"+
		"route('GET', '/', index)\n"+
		"const item = '/listings' // route('GET', '/list')\n")
	r := e.rev(t)
	e.read(t, r, file, blob, `[
		{"kind":"endpoint","target":"/orders/{id}","method":"GET","line":1},
		{"kind":"endpoint","target":"/","method":"GET","line":1},
		{"kind":"endpoint","target":"/apply","method":"POST","line":1},
		{"kind":"endpoint","target":"/list","method":"GET","line":4}
	]`)
	result, err := e.g.ResolveExtractions("testapp", r)
	if err != nil {
		t.Fatal(err)
	}
	if result.UnsupportedEndpoints != 2 {
		t.Errorf("unsupported endpoints = %d, want 2", result.UnsupportedEndpoints)
	}

	for _, tc := range []struct {
		key, verification string
		line              int
	}{
		{"get:/orders/:id", "verified", 2},
		{"get:/", "verified", 3},
		{"post:/apply", "unverified", 1},
		{"get:/list", "unverified", 4},
	} {
		key := "contract:endpoint:testapp:" + tc.key
		node, err := e.s.GetNodeByKey(key)
		if err != nil || node.Status != "active" {
			t.Fatalf("expected active endpoint %s: %+v, %v", key, node, err)
		}
		edge, err := e.s.GetEdgeByKey("code:provider:testapp:src/routes->" + key + ":EXPOSES_ENDPOINT")
		if err != nil || !edge.Active {
			t.Fatalf("expected active exposure for %s: %v", key, err)
		}
		rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
		if err != nil || len(rows) != 1 || rows[0].EvidenceStatus != "valid" ||
			rows[0].VerificationStatus != tc.verification || rows[0].LineStart != tc.line {
			t.Fatalf("endpoint %s evidence, want %s at line %d: %+v, %v", key, tc.verification, tc.line, rows, err)
		}
		if tc.verification == "unverified" && rows[0].VerificationReason == "" {
			t.Errorf("endpoint %s has no stored reason for its proof grade", key)
		}
	}
}

func TestResolve_ModelEndpointReverificationKeepsAssertion(t *testing.T) {
	e := newBlobEnv(t)
	file := "src/routes.ts"
	blob := e.checkout(t, file, "app.get('/api/orders', handler)\n")
	r := e.rev(t)
	e.read(t, r, file, blob, `[{"kind":"endpoint","target":"/api/orders","method":"GET","line":1}]`)
	e.resolve(t, r)
	const key = "code:provider:testapp:src/routes->contract:endpoint:testapp:get:/api/orders:EXPOSES_ENDPOINT"
	edge, err := e.s.GetEdgeByKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		source, want string
		line         int
	}{
		{"app.get('/api/orders', handler)\n", "verified", 1},
		{"fetch('/api/orders')\n", "unverified", 1},
		{"app.use('/api', router)\n", "unsupported", 1},
		{"app.get('/unrelated', handler)\napp.get('/api/orders', handler)\n", "verified", 2},
	} {
		if i > 0 {
			e.checkout(t, file, tc.source)
			if _, _, _, err := e.s.MarkEvidenceStaleByFiles([]string{file}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.g.VerifyFileEvidence(file, e.rev(t), "testapp"); err != nil {
				t.Fatal(err)
			}
		}
		current, err := e.s.GetEdgeByKey(key)
		if err != nil || !current.Active {
			t.Fatalf("case %d: exposure is no longer active: %+v, %v", i, current, err)
		}
		rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
		if err != nil || len(rows) != 1 || rows[0].EvidenceStatus != "valid" ||
			rows[0].VerificationStatus != tc.want || rows[0].LineStart != tc.line {
			t.Fatalf("case %d: want %s evidence at line %d, got %+v, %v", i, tc.want, tc.line, rows, err)
		}
	}
}

func TestResolve_ModelEndpointRepointsToClaimedMethod(t *testing.T) {
	e := newBlobEnv(t)
	file := "src/routes.ts"
	blob := e.checkout(t, file, "import handler from './handler'\n"+
		"router.get('/:id', handler)\n"+
		"router.put('/:id', handler)\n"+
		"router.delete('/:id', handler)\n")
	r := e.rev(t)
	e.read(t, r, file, blob, `[{"kind":"endpoint","target":"/users/:id","method":"PUT","line":1}]`)
	e.resolve(t, r)
	const key = "code:provider:testapp:src/routes->contract:endpoint:testapp:put:/users/:id:EXPOSES_ENDPOINT"
	edge, err := e.s.GetEdgeByKey(key)
	if err != nil || !edge.Active {
		t.Fatalf("PUT endpoint exposure: %+v, %v", edge, err)
	}
	rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
	if err != nil || len(rows) != 1 || rows[0].VerificationStatus != "verified" || rows[0].LineStart != 3 {
		t.Fatalf("want verified PUT evidence at line 3, got %+v, %v", rows, err)
	}
}

func TestResolve_ModelEndpointFallbackKeepsClaims(t *testing.T) {
	e := newBlobEnv(t)
	r := e.rev(t)
	padding := strings.Repeat("// padding\n", 25000)
	files := []struct {
		file, source, facts, key, want string
	}{
		{
			"server/api/orders.get.ts", "export default defineEventHandler(h)\n",
			`[{"kind":"endpoint","target":"/api/orders","method":"GET","line":1}]`,
			"get:/api/orders", "unsupported",
		},
		{
			"src/large.ts", padding + "app.get('/late', h)\n",
			`[{"kind":"endpoint","target":"/late","method":"GET","line":25001}]`,
			"get:/late", "verified",
		},
	}
	for _, tc := range files {
		e.read(t, r, tc.file, e.checkout(t, tc.file, tc.source), tc.facts)
	}
	res, err := e.g.ResolveExtractions("testapp", r)
	if err != nil || res.UnsupportedEndpoints != 0 {
		t.Fatalf("fallback claimed unsupported endpoints: %+v, %v", res, err)
	}
	edges, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	if err != nil || len(edges) != len(files) {
		t.Fatalf("fallback exposures: %+v, %v", edges, err)
	}
	for _, tc := range files {
		found := false
		for _, edge := range edges {
			if edge.ToNodeKey != "contract:endpoint:testapp:"+tc.key || !edge.Active {
				continue
			}
			rows, err := e.s.ListEvidenceByEdge(edge.EdgeID)
			if err != nil || len(rows) != 1 || rows[0].EvidenceStatus != "valid" || rows[0].VerificationStatus != tc.want {
				t.Fatalf("fallback evidence for %s: %+v, %v", tc.key, rows, err)
			}
			found = true
		}
		if !found {
			t.Errorf("missing active fallback exposure for %s", tc.key)
		}
	}
}
