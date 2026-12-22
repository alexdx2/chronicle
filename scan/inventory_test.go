package scan

import (
	"github.com/alexdx2/chronicle-core/manifest"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestBuildInventory_ClassifiesAndSummarises(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{
		"src/Api/Api.csproj": "<Project/>",
		"src/Api/Program.cs": "class P{}",
		"src/Api/Order.cs":   "class O{}",
		"infra/main.tf":      "resource {}",
		"Dockerfile":         "FROM x",
		"assets/logo.png":    "\x89PNG\x00\x00binary",
		"docs/big.md":        strings.Repeat("x", 300),
	})
	inv, err := BuildInventory(root, 200)
	if err != nil {
		t.Fatal(err)
	}
	if inv.ByExt[".cs"] != 2 || inv.ByExt[".csproj"] != 1 || inv.TopDirs["src"] != 3 || inv.TopDirs["."] != 1 {
		t.Fatalf("counts: %+v %+v", inv.ByExt, inv.TopDirs)
	}
	if len(inv.Manifests) != 1 || inv.Manifests[0] != "src/Api/Api.csproj" {
		t.Fatalf("manifests = %v", inv.Manifests)
	}
	if len(inv.Infra) != 2 { // Dockerfile, infra/main.tf
		t.Fatalf("infra = %v", inv.Infra)
	}
	if len(inv.Skipped) != 2 { // png (binary), big.md (over 200 bytes)
		t.Fatalf("skipped = %v", inv.Skipped)
	}
	if len(inv.Paths()) != 5 {
		t.Fatalf("paths = %v", inv.Paths())
	}
	s := inv.Summary(2)
	for _, want := range []string{".cs: 2", "src: 3", "src/Api/Api.csproj", "Dockerfile", "skipped: 2"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	if s != inv.Summary(2) {
		t.Error("summary is not deterministic")
	}
}

func TestBuildInventory_SymlinkSkippedAndInfraNames(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{
		"a.txt":                    "x",
		"svc/Dockerfile.prod":      "FROM x",
		"deploy/helm/values.yaml":  "a: 1",
		"charts/api/Chart.yaml":    "name: api",
		".gitlab-ci.yml":           "stages: []",
		"cdk.json":                 "{}",
		"notes/dockerfile-tips.md": "x",
	})
	if err := os.Symlink("a.txt", root+"/link.txt"); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	gitT(t, root, "add", "link.txt")
	gitT(t, root, "commit", "-q", "-m", "link")
	inv, err := BuildInventory(root, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Skipped) != 1 || inv.Skipped[0] != "link.txt" {
		t.Fatalf("skipped = %v", inv.Skipped)
	}
	if len(inv.Infra) != 5 {
		t.Fatalf("infra = %v", inv.Infra)
	}
	for _, p := range inv.Paths() {
		if p == "link.txt" {
			t.Fatal("symlink in Paths")
		}
	}
}

func TestBuildInventory_NonPositiveMaxBytesIsDefault(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{
		"small.txt": "0123456789",
		"big.txt":   strings.Repeat("x", 300000),
	})
	inv, err := BuildInventory(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p := inv.Paths(); len(p) != 1 || p[0] != "small.txt" {
		t.Fatalf("paths = %v", p)
	}
	if s := inv.Summary(2); !strings.Contains(s, "skipped: 1 (binary or over 262144 bytes)") {
		t.Fatalf("summary:\n%s", s)
	}
}

func TestBuildInventory_UnreadableFileIsSkippedWithReason(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file permissions are not enforced here")
	}
	root, _ := newCodeRepoT(t, map[string]string{"ok.txt": "fine", "secret.txt": "hidden"})
	if err := os.Chmod(root+"/secret.txt", 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root+"/secret.txt", 0o644) })
	inv, err := BuildInventory(root, 1000)
	if err != nil {
		t.Fatalf("one unreadable file must not fail the inventory: %v", err)
	}
	if len(inv.Skipped) != 1 || inv.Skipped[0] != "secret.txt" || !strings.HasPrefix(inv.SkipReasons["secret.txt"], "read: ") {
		t.Fatalf("skipped = %v reasons = %v", inv.Skipped, inv.SkipReasons)
	}
	if p := inv.Paths(); len(p) != 1 || p[0] != "ok.txt" {
		t.Fatalf("paths = %v", p)
	}
}

func TestBuildInventory_RouteRegistrationIsReadFromTheRouteModel(t *testing.T) {
	root := t.TempDir()
	gitT(t, root, "init", "-q")
	writeT(t, root, "client.ts", "const r = api.get(id);\nconst q = cache.get(`/y`);\n")
	writeT(t, root, "srv.ts", "app.get('/x', h);\n")
	writeT(t, root, "r.ts", "router.post(\"/y\", h);\n")
	// a file is read up to the lexicon's source limit (not a smaller window of its own): a registration past 64 KB
	// still counts, one in a file over the limit does not
	writeT(t, root, "mid.ts", strings.Repeat("// pad\n", 20000)+"app.get('/mid', h);\n")
	writeT(t, root, "huge.ts", strings.Repeat("// pad\n", 60000)+"app.get('/huge', h);\n")
	gitT(t, root, "add", "-A")
	gitT(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x")
	inv, err := BuildInventory(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.HasRoutes("mid.ts") {
		t.Error("a registration at 140 KB is inside the source limit")
	}
	if inv.HasRoutes("huge.ts") {
		t.Error("a file over the source limit is not read")
	}
	if inv.HasRoutes("client.ts") {
		t.Error("api.get('/x') in a client file is not a route")
	}
	if !inv.HasRoutes("srv.ts") || !inv.HasRoutes("r.ts") {
		t.Error("app.get('/x') and router.post(\"/y\") are routes")
	}
}

// W9 R4: a file where the route model holds a reached site is re-added when the profile scope drops it, wherever it stands.
func TestDroppedRootFiles_ReAddsAFileTheRouteModelReaches(t *testing.T) {
	root := t.TempDir()
	gitT(t, root, "init", "-q")
	writeT(t, root, "index.ts", "import { h } from './deep/handlers/a'\nconst app = new Crate()\napp.adopt('/pre', h)\napp.boot(80)\n")
	writeT(t, root, "deep/handlers/a.ts", "export const h = new Crate()\nh.get('/a', fn)\n")
	writeT(t, root, "deep/notes.ts", "export const n = 1\n")
	gitT(t, root, "add", "-A")
	gitT(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x")
	inv, err := BuildInventory(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	cfg := manifest.ScanConfig{Include: []string{"index.ts"}, Exclude: []string{"deep/**"}}
	got := droppedRootFiles(inv.Paths(), &cfg, inv)
	if len(got) != 1 || got[0] != "deep/handlers/a.ts" {
		t.Errorf("re-added = %q, want only deep/handlers/a.ts", got)
	}
}

// The dependency pass and the retirement of skipped directories share one rule:
// a manifest under a skipped directory is never stated, so it is never retired
// and recreated by the next full scan.
func TestBuildInventory_ManifestInSkippedDirIsNotStated(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{
		"package.json":                   `{"name":"app","dependencies":{"left-pad":"1.0.0"}}`,
		"node_modules/dep/package.json":  `{"name":"dep","version":"1.0.0"}`,
		"svc/.history/package_2025.json": `{}`,
		"svc/.history/package.json":      `{"name":"old"}`,
		"src/target/package.json":        `{"name":"tgt","version":"1.0.0"}`,
		"svc/vendor/lib/Dockerfile":      "FROM scratch",
	})
	inv, err := BuildInventory(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"package.json": true, "src/target/package.json": true}
	if len(inv.Manifests) != len(want) {
		t.Fatalf("manifests = %v", inv.Manifests)
	}
	for _, m := range inv.Manifests {
		if !want[m] {
			t.Errorf("manifest %s lies in a skipped directory", m)
		}
	}
	for _, p := range inv.DepsFiles() {
		if strings.Contains(p, "node_modules/") || strings.Contains(p, ".history/") || strings.Contains(p, "vendor/") {
			t.Errorf("deps file %s lies in a skipped directory", p)
		}
	}
}
