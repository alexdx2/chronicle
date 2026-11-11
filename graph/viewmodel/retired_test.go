package viewmodel

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A view hides a RETIRED node and nothing else that is stale. Retired: the
// node is stale, no active edge touches it, and none of its own evidence rows
// still stands (store.RetiredNodeIDs). A stale node whose evidence stands —
// live, or stale and awaiting re-verification — is drawn with its provenance
// signal, as before.

const (
	rtService  = "service:service:d:shop-api"
	rtCtl      = "code:controller:d:shop-api/src/shop.controller"
	rtRetired  = "code:provider:d:shop-api/src/retired.service"
	rtLive     = "code:provider:d:shop-api/src/live.service"
	rtManual   = "code:provider:d:shop-api/src/manual.service"
	rtRejected = "code:provider:d:shop-api/src/rejected.service"
)

// retiredStore: one service with a controller and four more components, none
// of them touched by an edge:
//   - retired.service: stated once, then its file was read again and no longer
//     states it (store.RetireNode);
//   - live.service: stale, with a row that is still valid;
//   - manual.service: staled by MarkStaleNodes (not seen in the last scan), its
//     rows stale with it — awaiting re-verification;
//   - rejected.service: stale, its only row refuted by the verifier.
func retiredStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/c.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	rev1, err := st.CreateRevision("d", "", "aaa", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(key, layer, ntype, name, file, status string, rev int64) int64 {
		id, err := st.UpsertNode(store.NodeRow{NodeKey: key, Layer: layer, NodeType: ntype, DomainKey: "d", Name: name,
			FilePath: file, Status: status, Confidence: 0.8, Freshness: 1, TrustScore: 0.8, Metadata: "{}", LastSeenRevisionID: rev})
		if err != nil {
			t.Fatalf("upsert %s: %v", key, err)
		}
		return id
	}
	add := func(nid int64, file, verification string) {
		if _, err := st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: nid, SourceKind: "file", FilePath: file, LineStart: 3,
			ExtractorID: "ts", ExtractorVersion: "1", Confidence: 0.9, EvidenceStatus: "valid", EvidencePolarity: "positive",
			VerificationStatus: verification, Metadata: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	manual := mk(rtManual, "code", "provider", "manual.service", "shop-api/src/manual.service.ts", "active", rev1)
	add(manual, "shop-api/src/manual.service.ts", "")

	rev2, err := st.CreateRevision("d", "aaa", "bbb", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	mk(rtService, "service", "service", "shop-api", "shop-api/package.json", "active", rev2)
	ctl := mk(rtCtl, "code", "controller", "shop.controller", "shop-api/src/shop.controller.ts", "active", rev2)
	add(ctl, "shop-api/src/shop.controller.ts", "")
	retired := mk(rtRetired, "code", "provider", "retired.service", "shop-api/src/retired.service.ts", "active", rev2)
	add(retired, "shop-api/src/retired.service.ts", "")
	// A signal row describes a node; it does not keep one.
	if _, err := st.AddEvidence(store.EvidenceRow{TargetKind: "node", NodeID: retired, SourceKind: "git",
		ExtractorID: "churn-git", ExtractorVersion: "1", Confidence: 1, EvidenceStatus: "valid", EvidencePolarity: "positive", Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	live := mk(rtLive, "code", "provider", "live.service", "shop-api/src/live.service.ts", "stale", rev2)
	add(live, "shop-api/src/live.service.ts", "")
	rejected := mk(rtRejected, "code", "provider", "rejected.service", "shop-api/src/rejected.service.ts", "stale", rev2)
	add(rejected, "shop-api/src/rejected.service.ts", "rejected")

	if n, err := st.MarkStaleNodes("d", rev2); err != nil || n != 1 {
		t.Fatalf("MarkStaleNodes = %d, %v; want the one node of the first scan", n, err)
	}
	if ok, err := st.RetireNode(retired, rev2); err != nil || !ok {
		t.Fatalf("RetireNode = %v, %v", ok, err)
	}
	return st
}

func viewNode(v *View, key string) *VNode {
	for i := range v.Nodes {
		if v.Nodes[i].Key == key {
			return &v.Nodes[i]
		}
	}
	return nil
}

func hiddenReason(v *View, name string) string {
	for _, h := range v.Hidden {
		for _, n := range h.Names {
			if n == name {
				return h.Reason
			}
		}
	}
	return ""
}

func TestRetiredPredicate_OnlyTheRetiredNode(t *testing.T) {
	st := retiredStore(t)
	got, err := st.RetiredNodeIDs("d")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{rtRetired: true, rtLive: false, rtManual: false, rtRejected: false, rtCtl: false, rtService: false} {
		n, err := st.GetNodeByKey(key)
		if err != nil {
			t.Fatal(err)
		}
		if got[n.NodeID] != want {
			t.Errorf("retired(%s) = %v, want %v (status %s)", key, got[n.NodeID], want, n.Status)
		}
	}
}

func TestBuildView_RetiredNodeHidden(t *testing.T) {
	st := retiredStore(t)
	for _, preset := range []string{"c2", "c3", "services", "api"} {
		v, err := BuildPreset(st, preset, "d", "")
		if err != nil {
			t.Fatalf("%s: %v", preset, err)
		}
		if n := viewNode(v, rtRetired); n != nil {
			t.Errorf("%s: the retired node is a card (render mode %q)", preset, n.RenderMode)
		}
		if got := hiddenReason(v, "retired.service"); got != "retired" {
			t.Errorf("%s: retired.service hidden with reason %q, want retired; hidden: %+v", preset, got, v.Hidden)
		}
		out := RenderText(v) + RenderMermaid(v)
		if strings.Contains(strings.SplitN(out, "hidden", 2)[0], "retired.service") {
			t.Errorf("%s draws the retired node:\n%s", preset, out)
		}
	}
}

func TestBuildView_StaleNodeWithLiveEvidenceDrawnWithItsSignal(t *testing.T) {
	st := retiredStore(t)
	v, err := BuildPreset(st, "c3", "d", "shop-api")
	if err != nil {
		t.Fatal(err)
	}
	n := viewNode(v, rtLive)
	if n == nil || n.RenderMode == "hidden" {
		t.Fatalf("the stale node with a valid row is not drawn: %+v\n%s", n, RenderText(v))
	}
	if n.Status != "stale" || n.EvidenceCount != 1 || n.Signal != "stale" {
		t.Errorf("live.service: status %q, evidence %d, signal %q; want stale with its one row and the signal stale", n.Status, n.EvidenceCount, n.Signal)
	}
	// The verifier refuted the row: the card says so instead of vanishing.
	r := viewNode(v, rtRejected)
	if r == nil || r.RenderMode == "hidden" {
		t.Fatalf("the node whose evidence the verifier rejected is not drawn: %+v", r)
	}
	if r.Signal != "stale · evidence rejected" {
		t.Errorf("rejected.service signal = %q, want stale · evidence rejected", r.Signal)
	}
}

func TestBuildView_ManuallyStaledNodeDrawn(t *testing.T) {
	st := retiredStore(t)
	v, err := BuildPreset(st, "c3", "d", "shop-api")
	if err != nil {
		t.Fatal(err)
	}
	n := viewNode(v, rtManual)
	if n == nil || n.RenderMode == "hidden" {
		t.Fatalf("the node MarkStaleNodes staled is not drawn: %+v\n%s", n, RenderText(v))
	}
	if n.Status != "stale" || n.Signal != "stale" {
		t.Errorf("manual.service: status %q, signal %q; want stale, drawn with the signal stale", n.Status, n.Signal)
	}
}

// The whole C2 of the small graph, as text: the frame counts the four
// components that are there, and the retired one is named only as hidden.
func TestBuildView_C2OfRetiredStaleAndManual(t *testing.T) {
	st := retiredStore(t)
	v, err := BuildPreset(st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	got := RenderText(v)
	const want = "# C2 — d\n" +
		"level: c2 · domain: d · 1 groups · 0 nodes · 0 arrows · 1 hidden\n" +
		"\n" +
		"## shop-api (service) — 4 components · no evidence\n" +
		"\n" +
		"## Hidden\n" +
		"- 1 provider — retired: retired.service\n"
	if got != want {
		t.Errorf("c2 text:\n%s\nwant:\n%s", got, want)
	}
}
