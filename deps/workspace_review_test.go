package deps

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func scanRepoOpts(t *testing.T, files map[string]string, opts Options) Report {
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
	r, err := ScanWithOptions(root, rels, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func servicesByFile(r Report) map[string]string {
	out := map[string]string{}
	for _, p := range r.Publishes {
		if p.DeclaresService() {
			out[p.File] = p.ServiceName()
		}
	}
	return out
}

func wantServices(t *testing.T, r Report, want map[string]string) {
	t.Helper()
	got := servicesByFile(r)
	for f, w := range want {
		if got[f] != w {
			t.Errorf("%s: service %q, want %q (all: %v)", f, got[f], w, got)
		}
	}
	names := map[string]string{}
	for f, n := range got {
		if prev, dup := names[n]; dup {
			t.Errorf("services %s and %s share the name %q", prev, f, n)
		}
		names[n] = f
	}
}

// Review W1 finding 6: :services:api and :admin:api are two units, and the
// dependency between them is not a self-loop.
func TestReviewGradleCollidingLastSegments(t *testing.T) {
	r := scanRepoOpts(t, map[string]string{
		"settings.gradle.kts":           "include(\":services:api\", \":admin:api\", \":libs:kit\")\n",
		"services/api/build.gradle.kts": "plugins {\n    id(\"org.springframework.boot\")\n}\ndependencies {\n    implementation(project(\":admin:api\"))\n    implementation(project(\":libs:kit\"))\n}\n",
		"admin/api/build.gradle.kts":    "plugins {\n    `java-library`\n}\n",
		"libs/kit/build.gradle.kts":     "plugins {\n    `java-library`\n}\n",
	}, Options{})
	wantServices(t, r, map[string]string{
		"services/api/build.gradle.kts": "services/api",
		"admin/api/build.gradle.kts":    "admin/api",
		"libs/kit/build.gradle.kts":     "kit",
	})
	pub := map[string]string{}
	for _, p := range r.Publishes {
		pub[p.File] = p.Name
	}
	for _, d := range r.Depends {
		if !d.Internal {
			continue
		}
		if d.Name == pub[d.File] {
			t.Errorf("%s:%d: self-loop on %q", d.File, d.Line, d.Name)
		}
	}
	checkInternal(t, r, []wantDep{
		{"services/api/build.gradle.kts", 5, "admin/api"},
		{"services/api/build.gradle.kts", 6, "kit"},
	})
}

// Review W1 finding 7: a library is not an application because its name says
// worker, scheduler or consumer.
func TestReviewUnitKindIsNotGuessedFromTheName(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"package.json":                     "{\"private\":true,\"workspaces\":[\"libs/*\",\"apps/*\"]}\n",
		"libs/event-consumer/package.json": "{\"name\":\"@acme/event-consumer\",\"main\":\"index.js\"}\n",
		"libs/scheduler/package.json":      "{\"name\":\"scheduler\",\"main\":\"index.js\"}\n",
		"apps/mailer-worker/package.json":  "{\"name\":\"mailer-worker\",\"scripts\":{\"start\":\"node index.js\"}}\n",
	})
	byFile := map[string]Package{}
	for _, p := range r.Publishes {
		byFile[p.File] = p
	}
	for _, f := range []string{"libs/event-consumer/package.json", "libs/scheduler/package.json"} {
		p := byFile[f]
		if p.App || p.UnitKind() != "library" {
			t.Errorf("%s: app=%v kind=%q, want a library", f, p.App, p.UnitKind())
		}
	}
	if p := byFile["apps/mailer-worker/package.json"]; !p.App {
		t.Errorf("a package with a start script stays an application: app=%v kind=%q", p.App, p.UnitKind())
	}
}

// Review W1 finding 8: the root Gemfile service is named after the repository
// (the domain key), never after the checkout folder.
func TestReviewRootGemfileNameIsNotTheCheckoutFolder(t *testing.T) {
	files := map[string]string{"Gemfile": "gem \"rails\"\n"}
	a := scanRepoOpts(t, files, Options{RepoName: "lk-garage-rails"})
	b := scanRepoOpts(t, files, Options{RepoName: "lk-garage-rails"})
	wantServices(t, a, map[string]string{"Gemfile": "lk-garage-rails"})
	wantServices(t, b, map[string]string{"Gemfile": "lk-garage-rails"})
	c := scanRepoOpts(t, files, Options{})
	if got := servicesByFile(c); len(got) != 0 {
		t.Errorf("without a repository name a root Gemfile names no service: %v", got)
	}
	d := scanRepoOpts(t, map[string]string{"api/Gemfile": "gem \"rails\"\n"}, Options{RepoName: "x"})
	wantServices(t, d, map[string]string{"api/Gemfile": "api"})
}

// Review W1 finding 9: one naming rule for every Go unit: the last segment of the
// module path, the shortest unique suffix when two collide.
func TestReviewGoUnitNames(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"go.work":              "go 1.22\n\nuse (\n\t./services/api\n\t./admin/api\n\t./pkg/geo\n)\n",
		"services/api/go.mod":  "module corp.example/m/services/api\n\ngo 1.22\n",
		"services/api/main.go": "package main\n\nfunc main() {}\n",
		"admin/api/go.mod":     "module corp.example/m/admin/api\n\ngo 1.22\n",
		"admin/api/main.go":    "package main\n\nfunc main() {}\n",
		"pkg/geo/go.mod":       "module corp.example/m/pkg/geo\n\ngo 1.22\n",
		"tools/lint/go.mod":    "module corp.example/m/tools/lint\n\ngo 1.22\n",
		"tools/lint/main.go":   "package main\n\nfunc main() {}\n",
	})
	wantServices(t, r, map[string]string{
		"services/api/go.mod": "services/api",
		"admin/api/go.mod":    "admin/api",
		"pkg/geo/go.mod":      "geo",
	})
	for _, p := range r.Publishes {
		if p.File == "tools/lint/go.mod" && p.DeclaresService() && p.ServiceName() != "lint" {
			t.Errorf("a module outside the workspace: %q", p.ServiceName())
		}
	}
}

// Review W1 finding 12: a lib crate with a web dependency stays a library; a
// package main under tools/ or examples/ does not make a library module an app.
func TestReviewLibraryKindsAreNotPromoted(t *testing.T) {
	r := scanRepo(t, map[string]string{
		"go.work":                     "go 1.22\n\nuse ./kit\n",
		"kit/go.mod":                  "module corp.example/kit\n\ngo 1.22\n",
		"kit/kit.go":                  "package kit\n",
		"kit/tools/gen/main.go":       "package main\n\nfunc main() {}\n",
		"kit/examples/demo/main.go":   "package main\n\nfunc main() {}\n",
		"Cargo.toml":                  "[workspace]\nmembers = [\"crates/*\"]\n",
		"crates/web-types/Cargo.toml": "[package]\nname = \"web-types\"\n\n[dependencies]\naxum = \"0.7\"\n",
		"crates/web-types/src/lib.rs": "pub struct T;\n",
		"crates/server/Cargo.toml":    "[package]\nname = \"server\"\n\n[dependencies]\naxum = \"0.7\"\n",
		"crates/server/src/main.rs":   "fn main() {}\n",
	})
	byFile := map[string]Package{}
	for _, p := range r.Publishes {
		byFile[p.File] = p
	}
	if p := byFile["kit/go.mod"]; p.App || p.UnitKind() != "library" {
		t.Errorf("kit: app=%v kind=%q, want library", p.App, p.UnitKind())
	}
	if p := byFile["crates/web-types/Cargo.toml"]; p.App || p.UnitKind() != "library" {
		t.Errorf("web-types: app=%v kind=%q, want library", p.App, p.UnitKind())
	}
	if p := byFile["crates/server/Cargo.toml"]; !p.App || p.UnitKind() != "app" {
		t.Errorf("server: app=%v kind=%q, want app", p.App, p.UnitKind())
	}
}
