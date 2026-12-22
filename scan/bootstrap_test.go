package scan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/manifest"
)

// bootRepo is a committed repo made of the given files.
func bootRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	gitT(t, root, "init", "-q", "-b", "main")
	gitT(t, root, "config", "user.email", "t@example.com")
	gitT(t, root, "config", "user.name", "t")
	gitT(t, root, "config", "commit.gpgsign", "false")
	for rel, content := range files {
		writeT(t, root, rel, content)
	}
	commitAllT(t, root, "base")
	return root
}

func manifestPathOf(root string) string {
	return filepath.Join(root, ".depbot", "chronicle.domain.yaml")
}

func TestDomainKey(t *testing.T) {
	for in, want := range map[string]string{
		"platform/billing": "platform-billing",
		"Platform/Billing": "platform-billing",
		"a b_c":            "a-b-c",
		"--x--":            "x",
		"":                 "repo",
		"///":              "repo",
	} {
		if got := DomainKey(in); got != want {
			t.Errorf("DomainKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBootstrapManifest_NestPrismaRepo(t *testing.T) {
	root := bootRepo(t, map[string]string{
		"package.json":            `{"dependencies":{"@nestjs/core":"1","@prisma/client":"5"}}`,
		"src/a.ts":                "export const a = 1;\n",
		"prisma/schema.prisma":    "model A { id Int @id }\n",
		"node_modules/x/index.js": "module.exports = 1;\n",
		"dist/b.js":               "exports.b = 1;\n",
	})
	res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "platform/billing"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Domain != "platform-billing" || res.DomainName != "platform-billing" || res.Path != manifestPathOf(root) {
		t.Fatalf("result = %+v", res)
	}
	want := []string{"typescript", "nestjs", "prisma"}
	if !reflect.DeepEqual(res.Tech, want) {
		t.Fatalf("Tech = %v, want %v", res.Tech, want)
	}
	m, err := manifest.LoadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Tech, want) {
		t.Fatalf("manifest tech = %v", m.Tech)
	}
	// P11: ScanConfigFor matches on the name, which must be the normalized key.
	if m.Domains[0].Name != "platform-billing" {
		t.Fatalf("name = %q", m.Domains[0].Name)
	}
	cfg, ok := m.ScanConfigFor("platform-billing")
	if !ok {
		t.Fatal("ScanConfigFor(platform-billing) not found")
	}
	if !graph.InScope("src/a.ts", cfg) {
		t.Error("src/a.ts must be in scope")
	}
	for _, p := range []string{"node_modules/x/index.js", "dist/b.js"} {
		if graph.InScope(p, cfg) {
			t.Errorf("%s must be out of scope", p)
		}
	}
	wantEx := []string{"**/node_modules/**", "**/vendor/**", "**/dist/**", "**/generated/**"}
	if !reflect.DeepEqual(cfg.Exclude, wantEx) {
		t.Errorf("exclude = %v", cfg.Exclude)
	}
}

func TestBootstrapManifest_GoRepoHasNoTech(t *testing.T) {
	root := bootRepo(t, map[string]string{"go.mod": "module x\n", "main.go": "package main\n"})
	res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "g/x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tech) != 0 {
		t.Fatalf("Tech = %v", res.Tech)
	}
	m, err := manifest.LoadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	inc := m.Domains[0].Scan.Include
	for _, w := range []string{"**/*.go", "**/go.mod"} {
		found := false
		for _, i := range inc {
			found = found || i == w
		}
		if !found {
			t.Errorf("include %v lacks %s", inc, w)
		}
	}
}

func TestBootstrapManifest_Deterministic(t *testing.T) {
	files := map[string]string{
		"package.json": `{"dependencies":{"graphql":"1","kafkajs":"2"}}`,
		"src/a.ts":     "x\n", "svc/Svc.csproj": "<Project/>\n", "Dockerfile": "FROM x\n",
	}
	a := bootRepo(t, files)
	b := bootRepo(t, files)
	if _, err := BootstrapManifest(BootstrapInput{RepoRoot: a, ProjectPath: "p/q"}); err != nil {
		t.Fatal(err)
	}
	if _, err := BootstrapManifest(BootstrapInput{RepoRoot: b, ProjectPath: "p/q"}); err != nil {
		t.Fatal(err)
	}
	ba, _ := os.ReadFile(manifestPathOf(a))
	bb, _ := os.ReadFile(manifestPathOf(b))
	if string(ba) != string(bb) {
		t.Fatalf("manifests differ:\n%s\n---\n%s", ba, bb)
	}
	if !strings.Contains(string(ba), "tech: [typescript, graphql, dotnet, kafka]") {
		t.Fatalf("tech order wrong:\n%s", ba)
	}
}

func TestBootstrapManifest_NeverOverwrites(t *testing.T) {
	existing := "domains:\n  mine:\n    name: mine\ntech: [go]\npublishers:\n  allowed_signers: |\n    k ssh-ed25519 AAAA\n"
	root := bootRepo(t, map[string]string{"main.go": "package main\n", ".depbot/chronicle.domain.yaml": existing})
	res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "p/q"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created || res.Domain != "mine" || !reflect.DeepEqual(res.Tech, []string{"go"}) {
		t.Fatalf("result = %+v", res)
	}
	got, _ := os.ReadFile(manifestPathOf(root))
	if string(got) != existing {
		t.Fatalf("existing manifest touched:\n%s", got)
	}

	bad := bootRepo(t, map[string]string{"main.go": "package main\n", ".depbot/chronicle.domain.yaml": "domains: [\n"})
	_, err = BootstrapManifest(BootstrapInput{RepoRoot: bad, ProjectPath: "p/q"})
	if err == nil || !strings.Contains(err.Error(), manifestPathOf(bad)) {
		t.Fatalf("want an error naming the path, got %v", err)
	}
	got, _ = os.ReadFile(manifestPathOf(bad))
	if string(got) != "domains: [\n" {
		t.Fatalf("invalid manifest touched: %q", got)
	}
}

func TestBootstrapManifest_ExistingMultiDomainIsStable(t *testing.T) {
	existing := "domains:\n  zeta:\n    name: Zeta Service\n  mine:\n    name: Mine Service\n  alpha:\n    name: Alpha\ntech: [go]\n"
	root := bootRepo(t, map[string]string{"main.go": "package main\n", ".depbot/chronicle.domain.yaml": existing})

	// No domain matches the project key: the smallest key wins.
	for i := 0; i < 20; i++ {
		res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "p/q"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Created || res.Domain != "alpha" || res.DomainName != "Alpha" {
			t.Fatalf("run %d: %+v", i, res)
		}
	}
	// A domain keyed like the project wins; its key and its DomainName both resolve in ScanConfigFor.
	m, err := manifest.LoadFile(manifestPathOf(root))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "Mine"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Domain != "mine" || res.DomainName != "Mine Service" {
			t.Fatalf("run %d: %+v", i, res)
		}
		if _, ok := m.ScanConfigFor(res.DomainName); !ok {
			t.Fatalf("ScanConfigFor(%q) not found", res.DomainName)
		}
		if _, ok := m.ScanConfigFor(res.Domain); !ok {
			t.Fatal("the key must resolve in ScanConfigFor: the graph domain is the key")
		}
	}
}

func TestBootstrapManifest_YAMLSpecialKeysStayStrings(t *testing.T) {
	for _, pp := range []string{"null", "NULL", "true", "123", "off"} {
		root := bootRepo(t, map[string]string{"main.go": "package main\n"})
		res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: pp})
		if err != nil {
			t.Fatalf("%s: %v", pp, err)
		}
		m, err := manifest.LoadFile(res.Path)
		if err != nil {
			t.Fatalf("%s: generated manifest does not load: %v", pp, err)
		}
		want := strings.ToLower(pp)
		if res.Domain != want || res.DomainName != want || m.Domains[0].Key != want || m.Domains[0].Name != want {
			t.Fatalf("%s: result %+v domain %+v", pp, res, m.Domains[0])
		}
		if _, ok := m.ScanConfigFor(res.DomainName); !ok {
			t.Fatalf("%s: ScanConfigFor fails", pp)
		}
	}
}

func TestBootstrapManifest_EmptyRepoStillScoped(t *testing.T) {
	root := bootRepo(t, map[string]string{"README.md": "hi\n"})
	res, err := BootstrapManifest(BootstrapInput{RepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Domain != DomainKey(filepath.Base(root)) {
		t.Fatalf("result = %+v", res)
	}
	m, err := manifest.LoadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Domains[0].Scan.Exclude) == 0 {
		t.Fatal("exclude must not be empty")
	}
	if len(m.Domains[0].Scan.Include) != 0 {
		t.Fatalf("include = %v", m.Domains[0].Scan.Include)
	}
}

func TestBootstrapManifest_NotARepo(t *testing.T) {
	if _, err := BootstrapManifest(BootstrapInput{RepoRoot: t.TempDir()}); err == nil {
		t.Fatal("expected an error outside a git repository")
	}
}

// The dependencies already say which brokers, caches and databases the
// repository talks to; the generated manifest declares them, so the first
// C1 is not empty.
func TestBootstrapManifest_InfrastructureFromDeps(t *testing.T) {
	root := bootRepo(t, map[string]string{
		"api/package.json":      `{"dependencies":{"@nestjs/core":"1","kafkajs":"2","ioredis":"5","pg":"8"}}`,
		"worker/go.mod":         "module example.com/worker\n\nrequire github.com/segmentio/kafka-go v0.4.0\n",
		"api/src/a.ts":          "export const a = 1;\n",
		"worker/main.go":        "package main\n",
		"ingest/pyproject.toml": "[project]\ndependencies = [\"aiokafka\", \"psycopg[binary]\"]\n",
	})
	res, err := BootstrapManifest(BootstrapInput{RepoRoot: root, ProjectPath: "acme/shop"})
	if err != nil {
		t.Fatal(err)
	}
	want := []manifest.InfraEntry{{Name: "kafka", Type: "broker"}, {Name: "redis", Type: "cache"}, {Name: "postgres", Type: "database"}}
	if !reflect.DeepEqual(res.Infra, want) {
		t.Fatalf("Infra = %+v, want %+v", res.Infra, want)
	}
	m, err := manifest.LoadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Infrastructure, want) {
		t.Fatalf("manifest infrastructure = %+v", m.Infrastructure)
	}
	found := false
	for _, x := range res.Tech {
		found = found || x == "kafka"
	}
	if !found {
		t.Errorf("tech = %v, want kafka from go.mod/pyproject", res.Tech)
	}
}

func TestSeedScopeSkipsEditorHistory(t *testing.T) {
	paths := []string{"svc/repairs.ts", "svc/.history/ledger.py", "svc/.history/package.json"}
	includes, _, _ := classifyPaths(paths, func(p string) string {
		t.Fatalf("unexpected read of %s", p)
		return ""
	})
	if !reflect.DeepEqual(includes, []string{"**/*.ts"}) {
		t.Fatalf("include = %v", includes)
	}
}

// A dependency manifest of an editor-history copy names infrastructure nobody
// uses: the loop that reads other manifests skips skipped directories too.
func TestBootstrapDependencyManifestsSkipEditorHistory(t *testing.T) {
	files := []string{"svc/main.go", "svc/go.mod", "svc/.history/go.mod", "svc/.history/pyproject.toml"}
	read := func(p string) string {
		switch p {
		case "svc/go.mod":
			return "module svc\n"
		default:
			return "require github.com/segmentio/kafka-go v0.4.0\nkafka-python\n"
		}
	}
	_, tech, infra := classifyPaths(files, read)
	for _, x := range tech {
		if x == "kafka" {
			t.Errorf("tech = %v: kafka comes from a skipped directory", tech)
		}
	}
	if len(infra) != 0 {
		t.Errorf("infra = %+v, want none", infra)
	}
	// the same manifest outside the skipped directory is read
	_, tech, infra = classifyPaths([]string{"svc/main.go", "svc/go.mod"}, func(string) string { return "require github.com/segmentio/kafka-go v0.4.0\n" })
	if len(infra) != 1 || infra[0].Name != "kafka" {
		t.Errorf("control: infra = %+v, tech = %v, want kafka", infra, tech)
	}
}
