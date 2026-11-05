package viewmodel

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

type rankFixture struct {
	t     *testing.T
	st    *store.Store
	rev   int64
	nodes []store.NodeRow
}

func newRankFixture(t *testing.T) *rankFixture {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/o.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	rev, _ := st.CreateRevision("d", "", "abc", "manual", "full", "{}")
	return &rankFixture{t: t, st: st, rev: rev}
}

func (f *rankFixture) node(key, layer, ntype, name, file, meta string) store.NodeRow {
	if meta == "" {
		meta = "{}"
	}
	row := store.NodeRow{NodeKey: key, Layer: layer, NodeType: ntype, DomainKey: "d", Name: name,
		FilePath: file, Status: "active", Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: meta, LastSeenRevisionID: f.rev}
	id, err := f.st.UpsertNode(row)
	if err != nil {
		f.t.Fatalf("upsert %s: %v", key, err)
	}
	row.NodeID = id
	f.nodes = append(f.nodes, row)
	return row
}

func (f *rankFixture) ownerOf(n store.NodeRow) string {
	owned := ownershipMap(f.nodes, nil)
	if svc := owned[n.NodeID]; svc != nil {
		return svc.Name
	}
	return ""
}

// resto: api/package.json, api/fly.toml, api/fly.e2e.toml and
// api/fly.test.toml all sat in one directory as four services, and the
// longest-prefix rule could not choose — nothing under api/ had an owner.
func TestOwnership_SameDirPackageManifestWins(t *testing.T) {
	f := newRankFixture(t)
	f.node("service:service:d:api-bitter-snow-5471", "service", "service", "api-bitter-snow-5471", "api/fly.toml", "")
	f.node("service:service:d:e2e-api-okeep", "service", "service", "e2e-api-okeep", "api/fly.e2e.toml", "")
	f.node("service:service:d:api", "service", "service", "api", "api/package.json", "")
	f.node("service:service:d:otopoint-api-test", "service", "service", "otopoint-api-test", "api/fly.test.toml", "")
	p := f.node("code:provider:d:api/src/foo", "code", "provider", "foo", "api/src/foo.ts", "")
	if got := f.ownerOf(p); got != "api" {
		t.Errorf("owner = %q, want api", got)
	}
}

// auto: package.json and fly.toml both at the repository root — two
// root-level services, and src/** belonged to nobody.
func TestOwnership_RootLevelPackageManifestWins(t *testing.T) {
	f := newRankFixture(t)
	f.node("service:service:d:moj-serwis", "service", "service", "moj-serwis", "fly.toml", "")
	f.node("service:service:d:autocar", "service", "service", "autocar", "package.json", "")
	f.node("service:service:d:voice-service", "service", "service", "voice-service", "voice-service/package.json", "")
	p := f.node("code:provider:d:src/lib/x", "code", "provider", "x", "src/lib/x.ts", "")
	v := f.node("code:provider:d:voice-service/src/y", "code", "provider", "y", "voice-service/src/y.ts", "")
	if got := f.ownerOf(p); got != "autocar" {
		t.Errorf("owner of src/lib/x = %q, want autocar", got)
	}
	if got := f.ownerOf(v); got != "voice-service" {
		t.Errorf("owner of voice-service/src/y = %q, want voice-service", got)
	}
}

// A service a deploy file minted (declared_by deploy) ranks below any
// package-declared service of the same directory, whatever its file name.
func TestOwnership_DeployDeclaredLoses(t *testing.T) {
	f := newRankFixture(t)
	f.node("service:service:d:ingest-prod", "service", "service", "ingest-prod", "ingest/k8s/deploy.yaml", `{"declared_by":"deploy"}`)
	f.node("service:service:d:ingest", "service", "service", "ingest", "ingest/pyproject.toml", "")
	p := f.node("code:provider:d:ingest/app/main", "code", "provider", "main", "ingest/app/main.py", "")
	if got := f.ownerOf(p); got != "ingest" {
		t.Errorf("owner = %q, want ingest", got)
	}
}
