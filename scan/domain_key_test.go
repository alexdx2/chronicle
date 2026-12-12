package scan

import (
	"context"
	"testing"

	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
)

const keyedManifest = "domains:\n  - key: kd\n    name: Keyed Domain (display)\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\n"

// A graph written when the display name stood where the key belongs (nodes under "Keyed Domain (display)")
// heals on the next scan: the nodes under the name are retired, the scan writes under the key, and the
// published header lists only the key.
func TestFullScan_HealsNodesStampedWithTheDisplayName(t *testing.T) {
	e := newScanRepoT(t, map[string]string{"src/orders.controller.ts": "route(\"GET /orders\");\n"}, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", keyedManifest)
	commitAllT(t, e.root, "manifest")

	const alias = "Keyed Domain (display)"
	rev, err := e.s.CreateRevision(alias, "", "", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(key, typ, status string) int64 {
		id, err := e.s.UpsertNode(store.NodeRow{NodeKey: key, Layer: "contract", NodeType: typ, DomainKey: alias, Name: key,
			Status: status, FirstSeenRevisionID: rev, LastSeenRevisionID: rev, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ep := mk("contract:endpoint:Keyed Domain (display):query:/a", "endpoint", "active")
	ref := mk("contract:endpoint:Keyed Domain (display):query:/b", "endpoint", "external")
	if _, err := e.s.UpsertEdge(store.EdgeRow{EdgeKey: "x->y:CALLS_ENDPOINT", FromNodeID: ep, ToNodeID: ref, FromNodeKey: "contract:endpoint:Keyed Domain (display):query:/a",
		ToNodeKey: "contract:endpoint:Keyed Domain (display):query:/b", EdgeType: "CALLS_ENDPOINT", DerivationKind: "hard", Active: true,
		FirstSeenRevisionID: rev, LastSeenRevisionID: rev, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}

	rep, err := FullScan(context.Background(), e.g, fullOpts(e, &perFileBackend{facts: map[string]string{"src/orders.controller.ts": `{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller"}`}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Domains) != 1 || rep.Domains[0].Domain != "kd" {
		t.Fatalf("domains = %+v, want the key kd", rep.Domains)
	}
	for _, st := range []string{"active", "external"} {
		if n, _ := e.s.CountNodesByStatus(alias, st); n != 0 {
			t.Errorf("%d %s nodes remain under the display name", n, st)
		}
	}
	if n, _ := e.s.CountNodesByStatus("kd", "active"); n == 0 {
		t.Errorf("no active node under the key kd")
	}
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, ed := range edges {
		if ed.Active {
			t.Errorf("edge %s under the display name is still active", ed.EdgeKey)
		}
	}
	snap, err := snapshot.FromStore(e.s, snapshot.ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Header.Domains) != 1 || snap.Header.Domains[0] != "kd" {
		t.Errorf("header domains = %v, want [kd]", snap.Header.Domains)
	}
}
