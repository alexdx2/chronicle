package deps

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// repo writes the files into a temp dir and scans the manifests among them.
func scanRepo(t *testing.T, files map[string]string) Report {
	t.Helper()
	root := t.TempDir()
	var rels []string
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if IsManifest(rel) {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	r, err := Scan(root, rels)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type wantUnit struct {
	file, service, kind string
	line                int // 0: not checked
}

type wantDep struct {
	file string
	line int
	to   string
}

func checkUnits(t *testing.T, r Report, want []wantUnit, notServices []string) {
	t.Helper()
	got := map[string]Package{}
	for _, p := range r.Publishes {
		got[p.File] = p
	}
	for _, w := range want {
		p, ok := got[w.file]
		if !ok {
			t.Errorf("%s: no package; publishes %+v", w.file, r.Publishes)
			continue
		}
		if !p.DeclaresService() {
			t.Errorf("%s: not a service (app=%v unit=%v)", w.file, p.App, p.Unit)
		}
		if p.ServiceName() != w.service {
			t.Errorf("%s: service name %q, want %q", w.file, p.ServiceName(), w.service)
		}
		kind := p.Kind
		if kind == "" && p.App {
			kind = "app"
		}
		if kind == "" {
			kind = "library"
		}
		if kind != w.kind {
			t.Errorf("%s: kind %q, want %q", w.file, kind, w.kind)
		}
		if w.line != 0 && p.Line != w.line {
			t.Errorf("%s: line %d, want %d", w.file, p.Line, w.line)
		}
		if p.Text == "" {
			t.Errorf("%s: unit has no manifest text to check its evidence against", w.file)
		}
	}
	for _, f := range notServices {
		if p, ok := got[f]; ok && p.DeclaresService() {
			t.Errorf("%s must not be a service: %+v", f, p)
		}
	}
}

func checkInternal(t *testing.T, r Report, want []wantDep) {
	t.Helper()
	var got []string
	for _, d := range r.Depends {
		if d.Internal {
			got = append(got, d.File+":"+itoa(d.Line)+"->"+d.Name)
			if d.Text == "" {
				t.Errorf("internal dependency %s:%d has no manifest text", d.File, d.Line)
			}
		}
	}
	var wantS []string
	for _, w := range want {
		wantS = append(wantS, w.file+":"+itoa(w.line)+"->"+w.to)
	}
	sort.Strings(got)
	sort.Strings(wantS)
	if strings.Join(got, "\n") != strings.Join(wantS, "\n") {
		t.Errorf("internal dependencies\n got  %v\n want %v", got, wantS)
	}
}

func itoa(n int) string {
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if s == "" {
		return "0"
	}
	return s
}

func TestWorkspaces(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		units    []wantUnit
		notUnits []string
		internal []wantDep
	}{
		{
			name: "gradle multi-project",
			files: map[string]string{
				"settings.gradle.kts":                      "rootProject.name = \"fleet\"\n\ninclude(\":libs:fleet-model\")\ninclude(\":services:fleet-sync\", \":services:empty\")\n",
				"build.gradle.kts":                         "plugins { id(\"org.springframework.boot\") version \"3\" apply false }\n",
				"libs/fleet-model/build.gradle.kts":        "plugins {\n    `java-library`\n}\n",
				"services/fleet-sync/build.gradle.kts":     "plugins {\n    id(\"org.springframework.boot\")\n}\ndependencies {\n    implementation(project(\":libs:fleet-model\"))\n    testImplementation(project(\":libs:fleet-model\"))\n}\n",
				"services/empty/readme.md":                 "no build script: a grouping directory",
				"libs/fleet-model/src/main/java/A.java":    "class A {}",
				"services/fleet-sync/src/main/java/B.java": "class B {}",
			},
			units: []wantUnit{
				{"libs/fleet-model/build.gradle.kts", "fleet-model", "library", 1},
				{"services/fleet-sync/build.gradle.kts", "fleet-sync", "app", 1},
			},
			notUnits: []string{"build.gradle.kts", "services/empty/build.gradle.kts"},
			internal: []wantDep{{"services/fleet-sync/build.gradle.kts", 5, "fleet-model"}},
		},
		{
			name: "gradle groovy include with several arguments over lines",
			files: map[string]string{
				"settings.gradle":  "include 'a',\n        'b:c'\n",
				"a/build.gradle":   "apply plugin: 'java'\n",
				"b/c/build.gradle": "apply plugin: 'java'\ndependencies {\n  implementation project(':a')\n}\n",
			},
			units: []wantUnit{
				{"a/build.gradle", "a", "library", 1},
				{"b/c/build.gradle", "c", "library", 1},
			},
			internal: []wantDep{{"b/c/build.gradle", 3, "a"}},
		},
		{
			name: "go.work with require and replace",
			files: map[string]string{
				"go.work":                   "go 1.22\n\nuse (\n\t./pkg/geo\n\t./services/api\n)\n",
				"pkg/geo/go.mod":            "module corp.example/m/pkg/geo\n\ngo 1.22\n",
				"pkg/geo/geo.go":            "package geo\n",
				"services/api/go.mod":       "module corp.example/m/services/api\n\ngo 1.22\n\nrequire corp.example/m/pkg/geo v0.0.0\n\nreplace corp.example/m/pkg/geo => ../../pkg/geo\n",
				"services/api/main.go":      "package main\n\nfunc main() {}\n",
				"services/api/main_test.go": "package main\n",
			},
			units: []wantUnit{
				{"pkg/geo/go.mod", "geo", "library", 1},
				{"services/api/go.mod", "api", "app", 1},
			},
			internal: []wantDep{{"services/api/go.mod", 5, "corp.example/m/pkg/geo"}},
		},
		{
			name: "cargo workspace with path and workspace dependencies",
			files: map[string]string{
				"Cargo.toml":                "[workspace]\nmembers = [\"crates/*\"]\nexclude = [\"crates/scratch\"]\n\n[workspace.dependencies]\nengine = { path = \"crates/engine\" }\n",
				"crates/engine/Cargo.toml":  "[package]\nname = \"engine\"\n\n[dependencies]\nserde = \"1\"\n",
				"crates/engine/src/lib.rs":  "",
				"crates/api/Cargo.toml":     "[package]\nname = \"api\"\n\n[dependencies]\nengine = { workspace = true }\nclap = \"4\"\n",
				"crates/api/src/main.rs":    "fn main() {}\n",
				"crates/cli/Cargo.toml":     "[package]\nname = \"cli\"\n\n[dependencies]\nengine = { path = \"../engine\", version = \"0.1\" }\n",
				"crates/cli/src/main.rs":    "fn main() {}\n",
				"crates/scratch/Cargo.toml": "[package]\nname = \"scratch\"\n",
			},
			units: []wantUnit{
				{"crates/engine/Cargo.toml", "engine", "library", 2},
				{"crates/api/Cargo.toml", "api", "app", 2},
				{"crates/cli/Cargo.toml", "cli", "app", 2},
			},
			notUnits: []string{"Cargo.toml", "crates/scratch/Cargo.toml"},
			internal: []wantDep{{"crates/api/Cargo.toml", 5, "engine"}, {"crates/cli/Cargo.toml", 5, "engine"}},
		},
		{
			name: "uv workspace: only workspace sources are internal",
			files: map[string]string{
				"pyproject.toml":               "[tool.uv.workspace]\nmembers = [\"packages/*\", \"services/api\"]\n",
				"packages/core/pyproject.toml": "[project]\nname = \"claims-core\"\nversion = \"0.1\"\ndependencies = [\"pydantic>=2\"]\n",
				"services/api/pyproject.toml":  "[project]\nname = \"claims-api\"\ndependencies = [\n    \"claims-core\",\n    \"claims_util\",\n    \"fastapi\",\n]\n\n[tool.uv.sources]\nclaims-core = { workspace = true }\n",
				"packages/util/pyproject.toml": "[project]\nname = \"claims-util\"\n",
			},
			units: []wantUnit{
				{"packages/core/pyproject.toml", "claims-core", "library", 2},
				{"services/api/pyproject.toml", "claims-api", "app", 2},
				{"packages/util/pyproject.toml", "claims-util", "library", 2},
			},
			notUnits: []string{"pyproject.toml"},
			internal: []wantDep{{"services/api/pyproject.toml", 4, "claims-core"}},
		},
		{
			name: ".net solution: libraries are units, test projects are not",
			files: map[string]string{
				"S.sln":                                  "Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Api\", \"src\\Api\\Api.csproj\", \"{1}\"\nEndProject\nProject(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Domain\", \"src\\Domain\\Domain.csproj\", \"{2}\"\nEndProject\nProject(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Domain.Tests\", \"tests\\Domain.Tests\\Domain.Tests.csproj\", \"{3}\"\nEndProject\n",
				"src/Api/Api.csproj":                     "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <ItemGroup>\n    <ProjectReference Include=\"..\\Domain\\Domain.csproj\" />\n  </ItemGroup>\n</Project>\n",
				"src/Domain/Domain.csproj":               "<Project Sdk=\"Microsoft.NET.Sdk\">\n</Project>\n",
				"tests/Domain.Tests/Domain.Tests.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <ItemGroup>\n    <PackageReference Include=\"xunit\" Version=\"2\" />\n  </ItemGroup>\n</Project>\n",
			},
			units: []wantUnit{
				{"src/Api/Api.csproj", "api", "app", 1},
				{"src/Domain/Domain.csproj", "domain", "library", 1},
			},
			notUnits: []string{"tests/Domain.Tests/Domain.Tests.csproj"},
			internal: []wantDep{{"src/Api/Api.csproj", 3, "domain"}},
		},
		{
			name: ".net project reference names the unit, not the path (dotted project names)",
			files: map[string]string{
				"Billing.sln":                              "Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Billing.Api\", \"src\\Billing.Api\\Billing.Api.csproj\", \"{1}\"\nEndProject\nProject(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Billing.Domain\", \"src\\Billing.Domain\\Billing.Domain.csproj\", \"{2}\"\nEndProject\n",
				"src/Billing.Api/Billing.Api.csproj":       "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <ItemGroup>\n    <ProjectReference Include=\"..\\Billing.Domain\\Billing.Domain.csproj\" />\n  </ItemGroup>\n</Project>\n",
				"src/Billing.Domain/Billing.Domain.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\">\n</Project>\n",
			},
			units: []wantUnit{
				{"src/Billing.Api/Billing.Api.csproj", "billing.api", "app", 1},
				{"src/Billing.Domain/Billing.Domain.csproj", "billing.domain", "library", 1},
			},
			internal: []wantDep{{"src/Billing.Api/Billing.Api.csproj", 3, "billing.domain"}},
		},
		{
			name: ".net projects that reference each other are units without a solution",
			files: map[string]string{
				"a/A.csproj": "<Project Sdk=\"Microsoft.NET.Sdk.Worker\">\n<ItemGroup><ProjectReference Include=\"..\\b\\B.csproj\" /></ItemGroup>\n</Project>\n",
				"b/B.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\">\n</Project>\n",
				"c/C.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\">\n</Project>\n",
			},
			units: []wantUnit{
				{"a/A.csproj", "a", "worker", 1},
				{"b/B.csproj", "b", "library", 1},
			},
			notUnits: []string{"c/C.csproj"},
			internal: []wantDep{{"a/A.csproj", 2, "b"}},
		},
		{
			name: "pnpm workspace: libraries are units, the root and a stray tool are not",
			files: map[string]string{
				"pnpm-workspace.yaml":    "packages:\n  - \"apps/*\"\n  - \"libs/*\"\n  - \"!libs/old\"\n",
				"nx.json":                "{}\n",
				"package.json":           "{\n  \"name\": \"root\",\n  \"private\": true,\n  \"scripts\": {\"test\": \"nx test\"}\n}\n",
				"apps/web/package.json":  "{\n  \"name\": \"@x/web\",\n  \"scripts\": {\"start\": \"node a.js\"},\n  \"dependencies\": {\"@x/kit\": \"^1.0.0\", \"left-pad\": \"1\"}\n}\n",
				"apps/web/a.js":          "",
				"libs/kit/package.json":  "{\n  \"name\": \"@x/kit\",\n  \"private\": true,\n  \"main\": \"i.js\"\n}\n",
				"libs/old/package.json":  "{\n  \"name\": \"@x/old\",\n  \"main\": \"i.js\"\n}\n",
				"tools/gen/package.json": "{\n  \"name\": \"gen\",\n  \"private\": true\n}\n",
			},
			units: []wantUnit{
				{"apps/web/package.json", "@x/web", "app", 2},
				{"libs/kit/package.json", "@x/kit", "library", 2},
			},
			notUnits: []string{"package.json", "libs/old/package.json", "tools/gen/package.json"},
			internal: []wantDep{{"apps/web/package.json", 4, "@x/kit"}},
		},
		{
			name: "npm workspaces field of the root package.json",
			files: map[string]string{
				"package.json":            "{\n  \"name\": \"mono\",\n  \"private\": true,\n  \"workspaces\": {\"packages\": [\"packages/*\"]}\n}\n",
				"packages/a/package.json": "{\n  \"name\": \"a\",\n  \"main\": \"i.js\",\n  \"dependencies\": {\"b\": \"*\"}\n}\n",
				"packages/b/package.json": "{\n  \"name\": \"b\",\n  \"main\": \"i.js\"\n}\n",
			},
			units: []wantUnit{
				{"packages/a/package.json", "a", "library", 2},
				{"packages/b/package.json", "b", "library", 2},
			},
			notUnits: []string{"package.json"},
			internal: []wantDep{{"packages/a/package.json", 4, "b"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := scanRepo(t, tt.files)
			if len(r.Warnings) != 0 {
				t.Fatalf("warnings: %v", r.Warnings)
			}
			checkUnits(t, r, tt.units, tt.notUnits)
			checkInternal(t, r, tt.internal)
		})
	}
}

func TestWorkspaceMemberWithoutManifestWarnsWithCode(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"go.work":   "go 1.22\n\nuse ./missing\nuse ./ok\n",
		"ok/go.mod": "module corp/ok\n",
	})
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "[DEPS_WORKSPACE_MEMBER]") || !strings.HasPrefix(r.Warnings[0], "go.work:") {
		t.Fatalf("warnings %v", r.Warnings)
	}
	checkUnits(t, r, []wantUnit{{"ok/go.mod", "ok", "library", 1}}, nil)
}

func TestNoWorkspaceNoUnits(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"a/package.json": "{\"name\":\"a\",\"main\":\"i.js\"}\n",
		"b/go.mod":       "module corp/b\n",
		"c/Cargo.toml":   "[package]\nname = \"c\"\n",
	})
	for _, p := range r.Publishes {
		if p.Unit || p.DeclaresService() {
			t.Errorf("%s: a library outside any workspace is a package only: %+v", p.File, p)
		}
	}
}

func TestSingleManifestServices(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"rails/Gemfile":    "source 'https://rubygems.org'\n\ngem \"rails\", \"~> 7.1\"\ngem \"puma\"\ngroup :test do\n  gem \"rspec\"\nend\n",
		"sinatra/Gemfile":  "gem \"puma\"\ngem \"sinatra\"\n",
		"jobs/Gemfile":     "gem \"sidekiq\", \"~> 7\"\n",
		"lib/Gemfile":      "gemspec\ngem \"rails\"\n",
		"tools/Gemfile":    "gem \"rake\"\n",
		"phoenix/mix.exs":  "defmodule N.MixProject do\n  def project do\n    [\n      app: :notify,\n      deps: deps()\n    ]\n  end\n\n  defp deps do\n    [\n      {:phoenix, \"~> 1.7\"},\n      {:credo, \"~> 1.7\", only: [:dev, :test]}\n    ]\n  end\nend\n",
		"broadway/mix.exs": "defmodule B.MixProject do\n  def project, do: [app: :ingest, deps: deps()]\n  defp deps, do: [\n    {:broadway, \"~> 1.0\"}\n  ]\nend\n",
		"umbrella/mix.exs": "defmodule U.MixProject do\n  def project, do: [apps_path: \"apps\", deps: []]\nend\n",
		"war/pom.xml":      "<project>\n<groupId>c</groupId><artifactId>claims</artifactId>\n<packaging>war</packaging>\n</project>\n",
		"jar/pom.xml":      "<project>\n<groupId>c</groupId><artifactId>util</artifactId>\n</project>\n",
	})
	byFile := map[string]Package{}
	for _, p := range r.Publishes {
		byFile[p.File] = p
	}
	app := func(f string, line int, kind string) {
		t.Helper()
		p, ok := byFile[f]
		if !ok || !p.App {
			t.Errorf("%s: not an application: %+v", f, p)
			return
		}
		if p.Line != line {
			t.Errorf("%s: cited line %d, want %d", f, p.Line, line)
		}
		if p.Kind != kind {
			t.Errorf("%s: kind %q, want %q", f, p.Kind, kind)
		}
		if p.Text == "" {
			t.Errorf("%s: no manifest text", f)
		}
	}
	app("rails/Gemfile", 3, "")
	app("sinatra/Gemfile", 2, "")
	app("jobs/Gemfile", 1, "worker")
	app("phoenix/mix.exs", 4, "")
	app("broadway/mix.exs", 2, "worker")
	app("war/pom.xml", 2, "")
	if byFile["rails/Gemfile"].ServiceName() != "rails" {
		t.Errorf("a Gemfile service is named after its directory: %q", byFile["rails/Gemfile"].ServiceName())
	}
	if byFile["phoenix/mix.exs"].Name != "notify" {
		t.Errorf("mix app name %q", byFile["phoenix/mix.exs"].Name)
	}
	for _, f := range []string{"lib/Gemfile", "tools/Gemfile", "umbrella/mix.exs", "jar/pom.xml"} {
		if p, ok := byFile[f]; ok && p.App {
			t.Errorf("%s must not be an application: %+v", f, p)
		}
	}
	if EcosystemOfManifest("x/mix.exs") != "hex" {
		t.Errorf("mix.exs ecosystem %q", EcosystemOfManifest("x/mix.exs"))
	}
}

func TestMixDependencies(t *testing.T) {
	r := parseOne(t, mix{}, "mix.exs", "defp deps do\n  [\n    {:phoenix, \"~> 1.7\"},\n    {:credo, \"~> 1.7\", only: [:dev, :test]},\n    {:ecto_sql, \"~> 3.10\", only: :prod}\n  ]\nend\n")
	got := depNames(r)
	if len(got) != 3 || got["phoenix"] != "dependencies" || got["credo"] != "dev" || got["ecto_sql"] != "dependencies" {
		t.Fatalf("%v", got)
	}
	if r.Depends[0].Line != 3 || r.Depends[0].Version != "~> 1.7" {
		t.Fatalf("%+v", r.Depends[0])
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"libs/*", "libs/kit", true},
		{"libs/*", "libs/kit/inner", false},
		{"libs/**", "libs/kit/inner", true},
		{"**/kit", "a/b/kit", true},
		{"a/**/z", "a/z", true},
		{"a/**/z", "a/b/c/z", true},
		{"crates/pricing-?", "crates/pricing-x", true},
		{"crates/*", "crates", false},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.name); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}
