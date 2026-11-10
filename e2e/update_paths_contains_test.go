package e2e

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/snapshot"
)

// containsRepo is a small repository of one language: the manifest that
// declares the service, the source files the model reads, the file a commit
// touches, and the structure the graph must keep.
type containsRepo struct {
	name    string
	files   map[string]string
	answers map[string]map[string]any
	touch   string
	comment string
	// keep are suffixes of edge keys ("<from name>-><to name>:CONTAINS", names
	// as the keys spell them) that must be active before and after.
	keep []string
}

func containsRepos() []containsRepo {
	return []containsRepo{
		{
			name: "dotnet",
			files: map[string]string{
				"SalesApi.csproj":                 "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <PropertyGroup>\n    <AssemblyName>SalesApi</AssemblyName>\n  </PropertyGroup>\n</Project>\n",
				"Controllers/OrdersController.cs": "namespace SalesApi.Controllers;\n\n[ApiController]\n[Route(\"orders\")]\npublic class OrdersController : ControllerBase\n{\n    private readonly PricingClient _pricing;\n    public OrdersController(PricingClient pricing) => _pricing = pricing;\n\n    [HttpGet]\n    public IActionResult List() => Ok();\n}\n",
				"Services/PricingClient.cs":       "namespace SalesApi.Services;\n\npublic class PricingClient\n{\n    private readonly HttpClient _http;\n    public PricingClient(HttpClient http) => _http = http;\n}\n",
			},
			answers: map[string]map[string]any{
				"Controllers/OrdersController.cs": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
					map[string]any{"kind": "injects", "to": "PricingClient"},
				}},
				"Services/PricingClient.cs": {"status": "extracted", "from_type": "provider", "facts": []any{
					map[string]any{"kind": "injects", "to": "HttpClient"},
				}},
			},
			touch: "Controllers/OrdersController.cs", comment: "// touched\n",
			keep: []string{":sales-api->code:controller:tom-and-jerry:controllers/orders-controller:CONTAINS"},
		},
		{
			// A class the model states nothing about but its type: the node is
			// there because another file names it.
			name: "dotnet, a class with no facts of its own",
			files: map[string]string{
				"SalesApi.csproj":                 "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <PropertyGroup>\n    <AssemblyName>SalesApi</AssemblyName>\n  </PropertyGroup>\n</Project>\n",
				"Controllers/OrdersController.cs": "namespace SalesApi.Controllers;\n\n[ApiController]\n[Route(\"orders\")]\npublic class OrdersController : ControllerBase\n{\n    private readonly SystemClock _clock;\n    public OrdersController(SystemClock clock) => _clock = clock;\n\n    [HttpGet]\n    public IActionResult List() => Ok();\n}\n",
				"Services/SystemClock.cs":         "namespace SalesApi.Services;\n\npublic class SystemClock\n{\n    public DateTime Now() => DateTime.UtcNow;\n}\n",
			},
			answers: map[string]map[string]any{
				"Controllers/OrdersController.cs": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
					map[string]any{"kind": "injects", "to": "SystemClock"},
				}},
				"Services/SystemClock.cs": {"status": "extracted", "from_type": "provider", "facts": []any{}},
			},
			touch: "Services/SystemClock.cs", comment: "// touched\n",
			keep: []string{":sales-api->code:provider:tom-and-jerry:services/system-clock:CONTAINS"},
		},
		{
			name: "nestjs",
			files: map[string]string{
				"package.json":                    "{\n  \"name\": \"orders-api\",\n  \"version\": \"1.0.0\",\n  \"dependencies\": { \"@nestjs/common\": \"^10.0.0\", \"@nestjs/core\": \"^10.0.0\" }\n}\n",
				"src/main.ts":                     "import { NestFactory } from '@nestjs/core';\nimport { OrdersModule } from './orders/orders.module';\n\nasync function bootstrap() {\n  const app = await NestFactory.create(OrdersModule);\n  await app.listen(3000);\n}\nbootstrap();\n",
				"src/orders/orders.module.ts":     "import { Module } from '@nestjs/common';\nimport { OrdersController } from './orders.controller';\nimport { OrdersService } from './orders.service';\n\n@Module({ controllers: [OrdersController], providers: [OrdersService] })\nexport class OrdersModule {}\n",
				"src/orders/orders.controller.ts": "import { Controller, Get } from '@nestjs/common';\nimport { OrdersService } from './orders.service';\n\n@Controller('orders')\nexport class OrdersController {\n  constructor(private readonly orders: OrdersService) {}\n\n  @Get()\n  list() {\n    return this.orders.list();\n  }\n}\n",
				"src/orders/orders.service.ts":    "import { Injectable } from '@nestjs/common';\n\n@Injectable()\nexport class OrdersService {\n  list() {\n    return [];\n  }\n}\n",
			},
			answers: map[string]map[string]any{
				"src/orders/orders.module.ts": {"status": "extracted", "from_type": "module", "facts": []any{
					map[string]any{"kind": "provides", "to": "OrdersController", "to_type": "controller"},
					map[string]any{"kind": "provides", "to": "OrdersService", "to_type": "provider"},
					map[string]any{"kind": "import", "to": "./orders.controller"},
					map[string]any{"kind": "import", "to": "./orders.service"},
				}},
				"src/orders/orders.controller.ts": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "parent", "to": "OrdersModule"},
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
					map[string]any{"kind": "injects", "to": "OrdersService"},
				}},
				"src/orders/orders.service.ts": {"status": "extracted", "from_type": "provider", "facts": []any{
					map[string]any{"kind": "parent", "to": "OrdersModule"},
				}},
			},
			touch: "src/orders/orders.controller.ts", comment: "// touched\n",
			keep: []string{
				"src/orders/orders-module->code:controller:tom-and-jerry:src/orders/orders-controller:CONTAINS",
				"src/orders/orders-module->code:provider:tom-and-jerry:src/orders/orders-service:CONTAINS",
			},
		},
		{
			name: "nestjs, the module touched",
			files: map[string]string{
				"package.json":                    "{\n  \"name\": \"orders-api\",\n  \"version\": \"1.0.0\",\n  \"dependencies\": { \"@nestjs/common\": \"^10.0.0\", \"@nestjs/core\": \"^10.0.0\" }\n}\n",
				"src/orders/orders.module.ts":     "import { Module } from '@nestjs/common';\nimport { OrdersController } from './orders.controller';\n\n@Module({ controllers: [OrdersController] })\nexport class OrdersModule {}\n",
				"src/orders/orders.controller.ts": "import { Controller, Get } from '@nestjs/common';\n\n@Controller('orders')\nexport class OrdersController {\n  @Get()\n  list() {\n    return [];\n  }\n}\n",
			},
			answers: map[string]map[string]any{
				// The model says nothing of the module: its edges are the
				// deterministic passes' alone.
				"src/orders/orders.controller.ts": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/orders", "from_type": "controller"},
				}},
			},
			touch: "src/orders/orders.module.ts", comment: "// touched\n",
			keep: []string{
				"src/orders/orders-module->code:controller:tom-and-jerry:src/orders/orders-controller:CONTAINS",
			},
		},
		{
			name: "go",
			files: map[string]string{
				"go.mod":                  "module example.com/acme/ledger\n\ngo 1.22\n",
				"cmd/ledger/main.go":      "package main\n\nimport (\n\t\"net/http\"\n\n\t\"example.com/acme/ledger/internal/api\"\n)\n\nfunc main() {\n\thttp.HandleFunc(\"/entries\", api.ListEntries)\n\t_ = http.ListenAndServe(\":8080\", nil)\n}\n",
				"internal/api/entries.go": "package api\n\nimport \"net/http\"\n\n// Register mounts the ledger routes.\nfunc Register(mux *http.ServeMux) {\n\tmux.HandleFunc(\"GET /entries\", ListEntries)\n}\n\n// ListEntries lists the ledger entries.\nfunc ListEntries(w http.ResponseWriter, r *http.Request) {\n\tw.WriteHeader(http.StatusOK)\n}\n",
			},
			answers: map[string]map[string]any{
				"internal/api/entries.go": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/entries", "from_type": "controller"},
				}},
			},
			touch: "internal/api/entries.go", comment: "// touched\n",
			keep: []string{"internal/api/entries->contract:endpoint:tom-and-jerry:get:/entries:EXPOSES_ENDPOINT"},
		},
		{
			name: "java",
			files: map[string]string{
				"pom.xml": "<project xmlns=\"http://maven.apache.org/POM/4.0.0\">\n  <modelVersion>4.0.0</modelVersion>\n  <groupId>com.acme</groupId>\n  <artifactId>billing-api</artifactId>\n  <version>1.0.0</version>\n</project>\n",
				"src/main/java/com/acme/billing/InvoiceController.java": "package com.acme.billing;\n\nimport org.springframework.web.bind.annotation.GetMapping;\nimport org.springframework.web.bind.annotation.RestController;\n\n@RestController\npublic class InvoiceController {\n    @GetMapping(\"/invoices\")\n    public String list() {\n        return \"[]\";\n    }\n}\n",
			},
			answers: map[string]map[string]any{
				"src/main/java/com/acme/billing/InvoiceController.java": {"status": "extracted", "from_type": "controller", "facts": []any{
					map[string]any{"kind": "endpoint", "method": "GET", "target": "/invoices", "from_type": "controller"},
				}},
			},
			touch: "src/main/java/com/acme/billing/InvoiceController.java", comment: "// touched\n",
			keep: []string{"invoice-controller->contract:endpoint:tom-and-jerry:get:/invoices:EXPOSES_ENDPOINT"},
		},
	}
}

func hasEdgeSuffix(edges map[string]bool, suffix string) bool {
	for k := range edges {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func sortedEdgeKeys(edges map[string]bool) []string {
	var out []string
	for k := range edges {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Re-reading a file whose answer did not change keeps the structure around
// it: the service -> file CONTAINS edge the manifest's ownership gave it, and
// the module -> class edges the classes' own facts gave. On the update path
// (refresh -> extract) and on a full scan nothing in the graph changes.
func TestUpdatePaths_TouchKeepsServiceContainsEdge(t *testing.T) {
	for _, r := range containsRepos() {
		for _, path := range []string{"U", "F"} {
			t.Run(r.name+"/"+path, func(t *testing.T) {
				s := newRepoStand(t, r.files, r.answers)
				s.fullScan()
				before := s.active()
				for _, k := range r.keep {
					if !hasEdgeSuffix(before.edges, k) {
						t.Fatalf("base scan has no active edge …%s; edges:\n  %s", k, strings.Join(sortedEdgeKeys(before.edges), "\n  "))
					}
				}
				s.edit(r.touch, func(src string) string { return src + r.comment })
				s.commit("touch")
				if path == "U" {
					s.refreshExtract()
				} else {
					s.fullScan()
				}
				after := s.active()
				for _, k := range r.keep {
					if !hasEdgeSuffix(after.edges, k) {
						t.Errorf("the touch retired …%s", k)
					}
				}
				mustChange(t, before, after, nil, nil, nil, nil)
				verifyJournal(t, s.g)
			})
		}
	}
}

// The same through the incremental snapshot build (scan.BuildSnapshot with a
// base): the head snapshot holds every node and edge of the base one.
func TestSnapshotBuild_TouchKeepsServiceContainsEdge(t *testing.T) {
	for _, r := range containsRepos() {
		t.Run(r.name, func(t *testing.T) {
			repo := t.TempDir()
			for rel, body := range r.files {
				p := filepath.Join(repo, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			gitIn(t, repo, "init", "-q", "-b", "main")
			gitIn(t, repo, "add", "-A")
			gitIn(t, repo, "commit", "-qm", "base")
			head := func() string {
				out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out))
			}
			fake := t.TempDir()
			st := &updateStand{t: t, fake: fake}
			st.setAnswer("default", map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
			for rel, a := range r.answers {
				st.setAnswer(rel, a)
			}
			build := func(base *scan.Base) (*scan.BuildResult, map[string]bool, map[string]bool) {
				res, err := scan.BuildSnapshot(context.Background(), scan.BuildInput{
					Repo: "tom-and-jerry", CodeRepo: repo, Sha: head(), WorkDir: t.TempDir(),
					Base: base, Backend: llm.NewFake(fake), Concurrency: 1,
				})
				if err != nil {
					t.Fatalf("BuildSnapshot: %v", err)
				}
				snap, _, err := snapshot.Decode(bytes.NewReader(res.Files.Graph), snapshot.DefaultLimits())
				if err != nil {
					t.Fatal(err)
				}
				nodes, edges := map[string]bool{}, map[string]bool{}
				for _, n := range snap.Nodes {
					nodes[n.ID] = true
				}
				for _, e := range snap.Edges {
					edges[e.ID] = true
				}
				return res, nodes, edges
			}
			c1 := head()
			first, nodes1, edges1 := build(nil)
			for _, k := range r.keep {
				if !hasEdgeSuffix(edges1, k) {
					t.Fatalf("base snapshot has no edge …%s; edges:\n  %s", k, strings.Join(sortedEdgeKeys(edges1), "\n  "))
				}
			}
			p := filepath.Join(repo, filepath.FromSlash(r.touch))
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(b, []byte(r.comment)...), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, repo, "commit", "-qam", "touch")
			_, nodes2, edges2 := build(&scan.Base{CodeSha: c1, Files: first.Files})
			for _, k := range r.keep {
				if !hasEdgeSuffix(edges2, k) {
					t.Errorf("the touch retired …%s", k)
				}
			}
			mustChange(t, activeSets{nodes1, edges1}, activeSets{nodes2, edges2}, nil, nil, nil, nil)
		})
	}
}

// The other side of the same rule: the containment is stated for a file the
// model still reads as code. When the re-read says the file holds no runtime
// architecture, no active edge names the file's node any more, on both paths.
//
// The node itself is not asserted: a signal row with no file (complexity-graph)
// still counts as its live evidence, so the retire step leaves it active with
// no edges. That is a separate gap, the same on both paths.
func TestUpdatePaths_FileThatStatesNothingLosesItsContainsEdge(t *testing.T) {
	r := containsRepos()[0]
	const node = "code:controller:tom-and-jerry:controllers/orders-controller"
	const edge = "service:service:tom-and-jerry:sales-api->" + node + ":CONTAINS"
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, r.files, r.answers)
			s.fullScan()
			before := s.active()
			if !before.nodes[node] || !before.edges[edge] {
				t.Fatalf("base scan lacks %s or %s", node, edge)
			}
			s.edit(r.touch, func(string) string {
				return "namespace SalesApi.Controllers;\n\npublic static class OrdersConstants { public const int Max = 5; }\n"
			})
			s.setAnswer(r.touch, map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
			s.commit("the controller is gone from the file")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			after := s.active()
			if after.edges[edge] {
				t.Errorf("edge %s is still active", edge)
			}
			for k := range after.edges {
				if strings.Contains(k, "orders-controller") {
					t.Errorf("an active edge still names the file: %s", k)
				}
			}
			verifyJournal(t, s.g)
		})
	}
}
