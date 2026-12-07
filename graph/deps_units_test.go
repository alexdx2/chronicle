package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/store"
)

func writeRepo(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var manifests []string
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if deps.IsManifest(rel) {
			manifests = append(manifests, rel)
		}
	}
	return root, manifests
}

// A workspace's members are service nodes (a library too, with its kind on the
// node), and a dependency between members is a service-to-service DEPENDS_ON
// whose evidence is the manifest line.
func TestWriteDepsExtractions_WorkspaceUnitsAndInternalDependencies(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		units map[string]string // manifest -> kind
		edges []struct {
			from, to string // manifest of the dependent, manifest of the target
			line     int
		}
	}{
		{
			name: "go.work: a require by module path reaches the unit named by its short name",
			files: map[string]string{
				"go.work":             "go 1.22\n\nuse (\n\t./pkg/geo\n\t./services/api\n\t./services/web\n)\n",
				"pkg/geo/go.mod":      "module corp.example/m/pkg/geo\n",
				"services/api/go.mod": "module corp.example/m/services/api\n\nrequire corp.example/m/pkg/geo v0.0.0\n",
				"services/api/m.go":   "package main\n",
				"services/web/go.mod": "module corp.example/m/services/web\n\nrequire corp.example/m/pkg/geo v0.0.0\n",
				"services/web/m.go":   "package main\n",
			},
			units: map[string]string{"pkg/geo/go.mod": "library", "services/api/go.mod": "app", "services/web/go.mod": "app"},
			edges: []struct {
				from, to string
				line     int
			}{{"services/api/go.mod", "pkg/geo/go.mod", 3}, {"services/web/go.mod", "pkg/geo/go.mod", 3}},
		},
		{
			name: "gradle multi-project",
			files: map[string]string{
				"settings.gradle.kts":            "include(\":libs:model\")\ninclude(\":services:sync\")\n",
				"libs/model/build.gradle.kts":    "plugins {\n    `java-library`\n}\n",
				"services/sync/build.gradle.kts": "plugins {\n    id(\"org.springframework.boot\")\n}\ndependencies {\n    implementation(project(\":libs:model\"))\n}\n",
			},
			units: map[string]string{"libs/model/build.gradle.kts": "library", "services/sync/build.gradle.kts": "app"},
			edges: []struct {
				from, to string
				line     int
			}{{"services/sync/build.gradle.kts", "libs/model/build.gradle.kts", 5}},
		},
		{
			name: "cargo workspace",
			files: map[string]string{
				"Cargo.toml":               "[workspace]\nmembers = [\"crates/engine\", \"crates/api\"]\n",
				"crates/engine/Cargo.toml": "[package]\nname = \"engine\"\n",
				"crates/engine/src/lib.rs": "",
				"crates/api/Cargo.toml":    "[package]\nname = \"api\"\n\n[dependencies]\nengine = { path = \"../engine\" }\n",
				"crates/api/src/main.rs":   "fn main() {}\n",
			},
			units: map[string]string{"crates/engine/Cargo.toml": "library", "crates/api/Cargo.toml": "app"},
			edges: []struct {
				from, to string
				line     int
			}{{"crates/api/Cargo.toml", "crates/engine/Cargo.toml", 5}},
		},
		{
			name: "dotnet solution",
			files: map[string]string{
				"S.sln":                    "Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Api\", \"src\\Api\\Api.csproj\", \"{1}\"\nEndProject\nProject(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Domain\", \"src\\Domain\\Domain.csproj\", \"{2}\"\nEndProject\n",
				"src/Api/Api.csproj":       "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <ItemGroup>\n    <ProjectReference Include=\"..\\Domain\\Domain.csproj\" />\n  </ItemGroup>\n</Project>\n",
				"src/Domain/Domain.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\">\n</Project>\n",
			},
			units: map[string]string{"src/Api/Api.csproj": "app", "src/Domain/Domain.csproj": "library"},
			edges: []struct {
				from, to string
				line     int
			}{{"src/Api/Api.csproj", "src/Domain/Domain.csproj", 3}},
		},
		{
			name: "gradle: two projects with one last segment are two units",
			files: map[string]string{
				"settings.gradle.kts":           "include(\":services:api\", \":admin:api\")\n",
				"services/api/build.gradle.kts": "plugins {\n    id(\"org.springframework.boot\")\n}\ndependencies {\n    implementation(project(\":admin:api\"))\n}\n",
				"admin/api/build.gradle.kts":    "plugins {\n    `java-library`\n}\n",
			},
			units: map[string]string{"services/api/build.gradle.kts": "app", "admin/api/build.gradle.kts": "library"},
			edges: []struct {
				from, to string
				line     int
			}{{"services/api/build.gradle.kts", "admin/api/build.gradle.kts", 5}},
		},
		{
			name: "uv workspace",
			files: map[string]string{
				"pyproject.toml":           "[tool.uv.workspace]\nmembers = [\"pkgs/core\", \"svc/api\"]\n",
				"pkgs/core/pyproject.toml": "[project]\nname = \"core\"\n",
				"svc/api/pyproject.toml":   "[project]\nname = \"api\"\ndependencies = [\n    \"core\",\n    \"fastapi\",\n]\n\n[tool.uv.sources]\ncore = { workspace = true }\n",
			},
			units: map[string]string{"pkgs/core/pyproject.toml": "library", "svc/api/pyproject.toml": "app"},
			edges: []struct {
				from, to string
				line     int
			}{{"svc/api/pyproject.toml", "pkgs/core/pyproject.toml", 4}},
		},
		{
			name: "pnpm workspace",
			files: map[string]string{
				"pnpm-workspace.yaml":   "packages:\n  - apps/*\n  - libs/*\n",
				"package.json":          "{\"name\": \"root\", \"private\": true}\n",
				"apps/web/package.json": "{\n  \"name\": \"@x/web\",\n  \"scripts\": {\"start\": \"node a.js\"},\n  \"dependencies\": {\"@x/kit\": \"workspace:*\"}\n}\n",
				"libs/kit/package.json": "{\n  \"name\": \"@x/kit\",\n  \"private\": true,\n  \"main\": \"i.js\"\n}\n",
			},
			units: map[string]string{"apps/web/package.json": "app", "libs/kit/package.json": "library"},
			edges: []struct {
				from, to string
				line     int
			}{{"apps/web/package.json", "libs/kit/package.json", 4}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, manifests := writeRepo(t, tt.files)
			rep, err := deps.Scan(root, manifests)
			if err != nil || len(rep.Warnings) != 0 {
				t.Fatalf("scan: %v %v", err, rep.Warnings)
			}
			g, st, rev := setupTestGraph(t)
			if _, err := g.WriteDepsExtractions("d", rev, rep); err != nil {
				t.Fatal(err)
			}
			nodeOf := map[string]*store.NodeRow{}
			for file, kind := range tt.units {
				svc, err := st.GetServiceNodeByFilePath("d", file)
				if err != nil || svc == nil || svc.NodeType != "service" || svc.Status != "active" {
					t.Fatalf("%s: no active service node (%+v, %v)", file, svc, err)
				}
				nodeOf[file] = svc
				var meta map[string]any
				_ = json.Unmarshal([]byte(svc.Metadata), &meta)
				if meta["unit_kind"] != kind || meta["workspace_unit"] != true {
					t.Errorf("%s: metadata %s, want kind %s", file, svc.Metadata, kind)
				}
			}
			if rootSvc, _ := st.GetServiceNodeByFilePath("d", "package.json"); rootSvc != nil {
				t.Errorf("a workspace root is not a unit: %s", rootSvc.NodeKey)
			}
			edges, _ := st.ListEdges(store.EdgeFilter{EdgeType: "DEPENDS_ON"})
			for _, want := range tt.edges {
				from, to := nodeOf[want.from], nodeOf[want.to]
				var found *store.EdgeRow
				for i := range edges {
					if edges[i].FromNodeKey == from.NodeKey && edges[i].ToNodeKey == to.NodeKey {
						found = &edges[i]
					}
				}
				if found == nil {
					t.Fatalf("no DEPENDS_ON %s -> %s; edges %+v", from.NodeKey, to.NodeKey, edges)
				}
				if found.DependencySource != "manifest" || !found.Active {
					t.Errorf("edge %+v", found)
				}
				ev, _ := st.ListEvidenceByEdge(found.EdgeID)
				var cited bool
				for _, e := range ev {
					if e.FilePath == want.from && e.AssertionKind == "manifest_line" && strings.Contains(e.Assertion, `"line":`+itoaTest(want.line)+`,`) {
						cited = true
					}
				}
				if !cited {
					t.Errorf("edge %s: no manifest_line evidence at %s:%d: %+v", found.EdgeKey, want.from, want.line, ev)
				}
			}
			for _, e := range edges {
				if strings.Contains(e.ToNodeKey, ":provider:") {
					t.Errorf("stub target %s", e.ToNodeKey)
				}
			}
		})
	}
}

func itoaTest(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
