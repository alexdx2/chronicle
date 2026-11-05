package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func TestIsDeployManifest(t *testing.T) {
	yes := []string{"fly.toml", "api/fly.e2e.toml", "docker-compose.yml", "compose.yaml", "Dockerfile", "api/Dockerfile.prod", "k8s/api.yaml", "deploy/helm/values.yaml", "Procfile"}
	no := []string{"package.json", "api/package.json", "go.mod", "ScoreboardApi.csproj", "src/app.module.ts", "config/app.yaml"}
	for _, p := range yes {
		if !IsDeployManifest(p) {
			t.Errorf("IsDeployManifest(%q) = false", p)
		}
		if IsPackageManifest(p) {
			t.Errorf("IsPackageManifest(%q) = true", p)
		}
	}
	for _, p := range no {
		if IsDeployManifest(p) {
			t.Errorf("IsDeployManifest(%q) = true", p)
		}
	}
	for _, p := range []string{"package.json", "api/package.json", "go.mod", "ScoreboardApi.csproj", "pyproject.toml", "pom.xml"} {
		if !IsPackageManifest(p) {
			t.Errorf("IsPackageManifest(%q) = false", p)
		}
	}
}

func TestInfraTypeForDeployName(t *testing.T) {
	cases := map[string]string{"postgres": "database", "bitnami/kafka:3.7": "broker", "redis": "cache", "orders-db": "database", "api": "", "customer-web": "", "tunnel-api": ""}
	for in, want := range cases {
		if got := InfraTypeForDeployName(in); got != want {
			t.Errorf("InfraTypeForDeployName(%q) = %q, want %q", in, got, want)
		}
	}
}

func declare(t *testing.T, g *Graph, revID int64, file string, names ...string) {
	t.Helper()
	var fs []Fact
	for _, name := range names {
		fs = append(fs, Fact{Kind: "declares_service", To: name, FromType: "file"})
	}
	facts, _ := json.Marshal(fs)
	if _, err := g.SaveFileExtraction(revID, "d", file, "extracted", "file", string(facts), ""); err != nil {
		t.Fatal(err)
	}
}

func activeServices(t *testing.T, s *store.Store) []store.NodeRow {
	t.Helper()
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "d", Layer: "service", NodeType: "service"})
	var out []store.NodeRow
	for _, n := range nodes {
		if n.Status == "active" {
			out = append(out, n)
		}
	}
	return out
}

// api/package.json declares "api"; api/fly.toml, api/fly.e2e.toml and
// api/fly.test.toml declare three fly apps. One service, three deployment
// names as aliases — never four services sharing one directory.
func TestDeclaresService_DeployManifestAliasesOwningService(t *testing.T) {
	g, s, revID := newNameTwinGraph(t)
	declare(t, g, revID, "api/package.json", "api")
	declare(t, g, revID, "api/fly.toml", "api-bitter-snow-5471")
	declare(t, g, revID, "api/fly.e2e.toml", "e2e-api-okeep")
	declare(t, g, revID, "api/fly.test.toml", "otopoint-api-test")
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatal(err)
	}
	svcs := activeServices(t, s)
	if len(svcs) != 1 || svcs[0].Name != "api" || svcs[0].FilePath != "api/package.json" {
		t.Fatalf("want one service api@api/package.json, got %+v", svcs)
	}
	aliases, _ := s.ListAliasesByNode(svcs[0].NodeID)
	got := map[string]bool{}
	for _, a := range aliases {
		got[a.Alias] = true
	}
	for _, want := range []string{"api-bitter-snow-5471", "e2e-api-okeep", "otopoint-api-test"} {
		if !got[want] {
			t.Errorf("alias %q missing on service api (have %v)", want, got)
		}
	}
}

// A repository whose only declaration is a Dockerfile still has a service —
// the deploy file is the only evidence there is, and the node says so.
func TestDeclaresService_DeployOnlyRepoStillMintsService(t *testing.T) {
	g, s, revID := newNameTwinGraph(t)
	declare(t, g, revID, "Dockerfile", "ingest")
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatal(err)
	}
	svcs := activeServices(t, s)
	if len(svcs) != 1 || svcs[0].Name != "ingest" {
		t.Fatalf("want service ingest, got %+v", svcs)
	}
	if !strings.Contains(svcs[0].Metadata, `"declared_by":"deploy"`) {
		t.Errorf("metadata = %s, want declared_by deploy", svcs[0].Metadata)
	}
}

// docker-compose services that are off-the-shelf images are the
// infrastructure the application uses, not applications.
func TestDeclaresService_ComposeInfraImageBecomesInfra(t *testing.T) {
	g, s, revID := newNameTwinGraph(t)
	declare(t, g, revID, "api/package.json", "api")
	declare(t, g, revID, "docker-compose.yml", "postgres", "redis", "api")
	if _, err := g.ResolveExtractions("d", revID); err != nil {
		t.Fatal(err)
	}
	svcs := activeServices(t, s)
	if len(svcs) != 1 || svcs[0].Name != "api" {
		t.Fatalf("want one service api, got %+v", svcs)
	}
	infra, _ := s.ListNodes(store.NodeFilter{Domain: "d", Layer: "infra"})
	types := map[string]string{}
	for _, n := range infra {
		types[n.Name] = n.NodeType
	}
	if types["postgres"] != "database" || types["redis"] != "cache" {
		t.Errorf("infra nodes = %v, want postgres/database and redis/cache", types)
	}
}
