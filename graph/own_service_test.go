package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func addServiceNode(t *testing.T, g *Graph, domain, name, status string) {
	t.Helper()
	if _, err := g.Store().UpsertNode(store.NodeRow{
		NodeKey: "service:service:" + domain + ":" + name, Layer: "service", NodeType: "service",
		DomainKey: domain, Name: name, Status: status, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
}

// A host names the domain's own service when exactly one active service folds
// to it; two that fold to the same name are no answer.
func TestOwnServiceByName(t *testing.T) {
	g := setupGraphDefaults(t)
	addServiceNode(t, g, "dom", "tom-api", "active")
	addServiceNode(t, g, "dom", "jerry-api", "active")
	addServiceNode(t, g, "dom", "jerry_api", "active")
	addServiceNode(t, g, "dom", "old-api", "stale")
	addServiceNode(t, g, "other", "far-api", "active")

	if n := g.ownServiceByName("dom", "tom_api"); n == nil || n.NodeKey != "service:service:dom:tom-api" {
		t.Errorf("tom_api -> %v, want the tom-api service", n)
	}
	if n := g.ownServiceByName("dom", "jerry-api"); n != nil {
		t.Errorf("jerry-api is two services, got %s", n.NodeKey)
	}
	if n := g.ownServiceByName("dom", "old-api"); n != nil {
		t.Errorf("a retired service answered: %s", n.NodeKey)
	}
	if n := g.ownServiceByName("dom", "far-api"); n != nil {
		t.Errorf("another domain's service answered: %s", n.NodeKey)
	}
	if n := g.ownServiceByName("dom", ""); n != nil {
		t.Errorf("an empty name answered: %s", n.NodeKey)
	}

	// The table is read once; a service declared later is seen after the
	// resolver drops it (ensureNodeID does, for a service key).
	addServiceNode(t, g, "dom", "new-api", "active")
	if n := g.ownServiceByName("dom", "new-api"); n != nil {
		t.Fatalf("the table was re-read without being dropped")
	}
	g.ownServices = nil
	if n := g.ownServiceByName("dom", "new-api"); n == nil {
		t.Error("new-api is not found after the table was dropped")
	}
}
