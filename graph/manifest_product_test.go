package graph

import (
	"encoding/json"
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
