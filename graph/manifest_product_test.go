package graph

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/store"
)

func productManifest() *manifest.Manifest {
	return &manifest.Manifest{
		Domains: []manifest.DomainEntry{{Key: "web", Name: "Web"}},
		Product: "Sales Portal",
		Actors: []manifest.ActorEntry{
			{Key: "dealer", Name: "Dealer", Description: "Buys parts"},
			{Key: "sales-rep", Name: "Sales rep"},
		},
	}
}

func nodeMeta(t *testing.T, n *store.NodeRow) map[string]any {
	t.Helper()
	var md map[string]any
	if err := json.Unmarshal([]byte(n.Metadata), &md); err != nil {
		t.Fatalf("metadata %q: %v", n.Metadata, err)
	}
	return md
}

func TestEnsureManifestProduct_WritesProductAndActors(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	m.Externals = &manifest.ExternalsEntry{Vendors: []string{"stripe.com"}}
	rev := makeRevision(t, g)

	for i := 0; i < 2; i++ { // second call must be a no-op
		n, err := g.EnsureManifestProduct("web", rev, m)
		if err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("call %d: count = %d, want 3", i, n)
		}
	}

	prod, err := g.store.GetNodeByKey(ProductNodeKey("web", "sales-portal"))
	if err != nil || prod == nil {
		t.Fatalf("product node missing: %v", err)
	}
	if prod.Layer != "ui" || prod.NodeType != "product" || prod.Status != "active" || prod.Name != "Sales Portal" {
		t.Errorf("product row = %+v", prod)
	}
	if prod.LastSeenRevisionID != rev || prod.FirstSeenRevisionID != rev {
		t.Errorf("revision stamp = %d/%d, want %d", prod.FirstSeenRevisionID, prod.LastSeenRevisionID, rev)
	}
	md := nodeMeta(t, prod)
	if md["declared_by"] != "manifest" {
		t.Errorf("product metadata = %v", md)
	}
	if _, ok := md["externals_json"]; !ok {
		t.Errorf("externals_json missing: %v", md)
	}

	for _, key := range []string{"dealer", "sales-rep"} {
		a, err := g.store.GetNodeByKey(ActorNodeKey("web", key))
		if err != nil || a == nil {
			t.Fatalf("actor %s missing: %v", key, err)
		}
		if a.Layer != "ui" || a.NodeType != "actor" {
			t.Errorf("actor row = %+v", a)
		}
		am := nodeMeta(t, a)
		if am["product"] != "sales-portal" || am["declared_by"] != "manifest" {
			t.Errorf("actor %s metadata = %v", key, am)
		}
	}
	dealer, _ := g.store.GetNodeByKey(ActorNodeKey("web", "dealer"))
	if nodeMeta(t, dealer)["description"] != "Buys parts" {
		t.Errorf("description lost")
	}

	nodes, err := g.store.ListNodes(store.NodeFilter{Layer: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 {
		t.Errorf("ui nodes = %d, want 3 (idempotent)", len(nodes))
	}
}

func TestEnsureManifestProduct_DomainOverride(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	m.Domains = []manifest.DomainEntry{{Key: "billing", Name: "Billing", Product: "pricing"}}
	n, err := g.EnsureManifestProduct("billing", makeRevision(t, g), m)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if p, _ := g.store.GetNodeByKey(ProductNodeKey("billing", "pricing")); p == nil {
		t.Fatal("pricing product node missing")
	}
	a, _ := g.store.GetNodeByKey(ActorNodeKey("billing", "dealer"))
	if a == nil || nodeMeta(t, a)["product"] != "pricing" {
		t.Errorf("actor product = %+v", a)
	}
}

func TestEnsureManifestProduct_NoProductNoNodes(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	m.Product = ""
	n, err := g.EnsureManifestProduct("web", makeRevision(t, g), m)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	nodes, _ := g.store.ListNodes(store.NodeFilter{Layer: "ui"})
	if len(nodes) != 0 {
		t.Errorf("ui nodes = %d, want 0", len(nodes))
	}
}

func TestProductNodeKey_FoldsLikeActorKey(t *testing.T) {
	if ProductNodeKey("d", "Sales Portal") != ProductNodeKey("d", "sales-portal") {
		t.Errorf("%q != %q", ProductNodeKey("d", "Sales Portal"), ProductNodeKey("d", "sales-portal"))
	}
}

func TestEnsureManifestProduct_NoExternalsNoKey(t *testing.T) {
	g := setupGraphDefaults(t)
	if _, err := g.EnsureManifestProduct("web", makeRevision(t, g), productManifest()); err != nil {
		t.Fatal(err)
	}
	prod, _ := g.store.GetNodeByKey(ProductNodeKey("web", "sales-portal"))
	if _, ok := nodeMeta(t, prod)["externals_json"]; ok {
		t.Error("externals_json present without m.Externals")
	}
}

func TestEnsureManifestProduct_KeepsOtherWritersMetadata(t *testing.T) {
	g := setupGraphDefaults(t)
	rev := makeRevision(t, g)
	m := productManifest()
	if _, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: ProductNodeKey("web", "sales-portal"), Layer: "ui", NodeType: "product", DomainKey: "web",
		Name: "x", Status: "active", Metadata: `{"address":"sales-portal","kind":"product"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.EnsureManifestProduct("web", rev, m); err != nil {
		t.Fatal(err)
	}
	prod, _ := g.store.GetNodeByKey(ProductNodeKey("web", "sales-portal"))
	md := nodeMeta(t, prod)
	if md["declared_by"] != "manifest" || md["address"] != "sales-portal" || md["kind"] != "product" {
		t.Errorf("metadata = %v", md)
	}
}

func TestEnsureManifestProduct_DroppedDeclarationsDoNotLinger(t *testing.T) {
	g := setupGraphDefaults(t)
	rev := makeRevision(t, g)
	pkey := ProductNodeKey("web", "sales-portal")
	if _, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: pkey, Layer: "ui", NodeType: "product", DomainKey: "web",
		Name: "x", Status: "active", Metadata: `{"address":"sales-portal","kind":"product","product":"sales-portal"}`,
	}); err != nil {
		t.Fatal(err)
	}
	m := productManifest()
	m.Externals = &manifest.ExternalsEntry{Vendors: []string{"stripe.com"}}
	if _, err := g.EnsureManifestProduct("web", rev, m); err != nil {
		t.Fatal(err)
	}
	m.Externals = nil
	m.Actors[0].Description = ""
	if _, err := g.EnsureManifestProduct("web", rev, m); err != nil {
		t.Fatal(err)
	}
	prod, _ := g.store.GetNodeByKey(pkey)
	md := nodeMeta(t, prod)
	if _, ok := md["externals_json"]; ok {
		t.Errorf("stale externals_json: %v", md)
	}
	if md["address"] != "sales-portal" || md["kind"] != "product" {
		t.Errorf("surface keys lost: %v", md)
	}
	dealer, _ := g.store.GetNodeByKey(ActorNodeKey("web", "dealer"))
	if _, ok := nodeMeta(t, dealer)["description"]; ok {
		t.Errorf("stale description: %v", dealer.Metadata)
	}
}

func TestEnsureManifestProduct_RedeclaredActorComesBackClean(t *testing.T) {
	g := setupGraphDefaults(t)
	rev := makeRevision(t, g)
	akey := ActorNodeKey("web", "dealer")
	if _, err := g.store.UpsertNode(store.NodeRow{
		NodeKey: akey, Layer: "ui", NodeType: "actor", DomainKey: "web",
		Name: "Dealer", Status: "active", Metadata: `{"declared_by":"manifest","product":"sales-portal"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.store.DeleteNode(akey); err != nil {
		t.Fatal(err)
	}
	old, _ := g.store.GetNodeByKey(akey)
	if err := g.store.UpdateNodeMetadata(old.NodeID, `{"declared_by":"manifest","product":"sales-portal","removed_in_revision":3}`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.EnsureManifestProduct("web", rev, productManifest()); err != nil {
		t.Fatal(err)
	}
	a, _ := g.store.GetNodeByKey(akey)
	if a.Status != "active" {
		t.Errorf("status = %q, want active", a.Status)
	}
	if _, ok := nodeMeta(t, a)["removed_in_revision"]; ok {
		t.Errorf("tombstone lingers: %s", a.Metadata)
	}
}

// nextRevision makes a further revision (makeRevision's sha is fixed).
var revSeq int

func nextRevision(t *testing.T, g *Graph) int64 {
	t.Helper()
	revSeq++
	id, err := g.store.CreateRevision("test-domain", "", fmt.Sprintf("rev%d", revSeq), "full_scan", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestEnsureManifestProduct_RemovedActorIsTombstoned(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	rev := makeRevision(t, g)
	if _, err := g.EnsureManifestProduct("web", rev, m); err != nil {
		t.Fatal(err)
	}
	m.Actors = m.Actors[:1] // dealer stays, sales-rep goes
	rev2 := nextRevision(t, g)
	if _, err := g.EnsureManifestProduct("web", rev2, m); err != nil {
		t.Fatal(err)
	}
	gone, _ := g.store.GetNodeByKey(ActorNodeKey("web", "sales-rep"))
	if gone == nil || gone.Status == "active" {
		t.Fatalf("dropped actor still active: %+v", gone)
	}
	if got := nodeMeta(t, gone)["removed_in_revision"]; got == nil || int64(got.(float64)) != rev2 {
		t.Errorf("removed_in_revision = %v, want %d", got, rev2)
	}
	kept, _ := g.store.GetNodeByKey(ActorNodeKey("web", "dealer"))
	if kept == nil || kept.Status != "active" {
		t.Errorf("declared actor = %+v", kept)
	}
}

func TestEnsureManifestProduct_DroppedProductTombstonesAll(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	if _, err := g.EnsureManifestProduct("web", makeRevision(t, g), m); err != nil {
		t.Fatal(err)
	}
	m.Product, m.Actors = "", nil
	rev2 := nextRevision(t, g)
	n, err := g.EnsureManifestProduct("web", rev2, m)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for _, key := range []string{ProductNodeKey("web", "sales-portal"), ActorNodeKey("web", "dealer"), ActorNodeKey("web", "sales-rep")} {
		row, _ := g.store.GetNodeByKey(key)
		if row == nil || row.Status == "active" || nodeMeta(t, row)["removed_in_revision"] == nil {
			t.Errorf("%s not tombstoned: %+v", key, row)
		}
	}
}

func TestEnsureManifestProduct_SurfaceOwnedProductSurvivesDrop(t *testing.T) {
	g := setupGraphDefaults(t)
	m := productManifest()
	m.Externals = &manifest.ExternalsEntry{Vendors: []string{"stripe.com"}}
	rev := nextRevision(t, g)
	if _, err := g.EnsureManifestProduct("web", rev, m); err != nil {
		t.Fatal(err)
	}
	key := ProductNodeKey("web", "sales-portal")
	row, _ := g.store.GetNodeByKey(key)
	md := nodeMeta(t, row)
	md["kind"], md["address"] = "product", "portal.example"
	raw, _ := json.Marshal(md)
	if err := g.store.UpdateNodeMetadata(row.NodeID, string(raw)); err != nil {
		t.Fatal(err)
	}
	m.Product, m.Actors, m.Externals = "", nil, nil
	if _, err := g.EnsureManifestProduct("web", nextRevision(t, g), m); err != nil {
		t.Fatal(err)
	}
	row, _ = g.store.GetNodeByKey(key)
	md = nodeMeta(t, row)
	if row.Status != "active" || md["address"] != "portal.example" || md["kind"] != "product" {
		t.Errorf("surface-owned product = %s %v", row.Status, md)
	}
	if md["declared_by"] != nil || md["externals_json"] != nil || md["removed_in_revision"] != nil {
		t.Errorf("manifest keys linger: %v", md)
	}
}
