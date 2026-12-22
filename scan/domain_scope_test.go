package scan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/store"
)

// `sales` is displayed as "billing" and listed before the domain whose key is billing: a lookup by "billing"
// is the billing domain's, never the first entry whose display name matches.
func TestDomainScope_KeyBeatsAnEarlierDisplayName(t *testing.T) {
	dir := t.TempDir()
	mp := filepath.Join(dir, "chronicle.domain.yaml")
	body := "domains:\n  - key: sales\n    name: billing\n    scan:\n      include: [\"sales/**\"]\n  - key: billing\n    name: Billing Core\n    scan:\n      include: [\"billing/**\"]\n"
	if err := os.WriteFile(mp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	e := Env{ManifestPath: mp}
	if cfg := e.domainScanConfig("billing"); cfg == nil || len(cfg.Include) != 1 || cfg.Include[0] != "billing/**" {
		t.Errorf("domainScanConfig(billing) = %+v", cfg)
	}
	in := e.domainScopeFilter("billing")
	if !in("billing/a.go") || in("sales/a.go") {
		t.Errorf("scope filter of billing takes the sales domain's files")
	}
	m, _ := manifest.LoadFile(mp)
	got, err := selectDomains(m, BootstrapResult{}, "billing")
	if err != nil || len(got) != 1 || got[0].DomainKey() != "billing" {
		t.Errorf("selectDomains(billing) = %+v %v", got, err)
	}
	if cfg, ok := m.ScanConfigFor("billing"); !ok || cfg.Include[0] != "billing/**" {
		t.Errorf("ScanConfigFor(billing) = %+v", cfg)
	}
}

// The structural file list, the sweep's touched list and discovery decide with one predicate: the skipped
// directories, the always-excluded paths (generated code, migrations), the manifest exclude even with no
// include (item 23).
func TestDomainScopeFilterIsDiscoveryScope(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/a.ts": "export const a = 1;\n", "src/b.test.ts": "export const b = 1;\n",
		"src/generated/g.ts": "export const g = 1;\n", "db/migrations/m.ts": "export const m = 1;\n",
		"src/.history/a_1.ts": "export const h = 1;\n", "marketing/page.ts": "export const p = 1;\n",
		".depbot/chronicle.domain.yaml": "domains:\n  d:\n    scan:\n      exclude: [\"**/*.test.ts\", \"marketing/**\"]\ntech: [typescript]\n",
	})
	env := Env{RepoDir: root, ManifestPath: root + "/.depbot/chronicle.domain.yaml"}
	got, err := env.supportedFilesAtCommit("d", head)
	if err != nil {
		t.Fatal(err)
	}
	if want := "src/a.ts"; len(got) != 1 || got[0] != want {
		t.Errorf("structural files = %v, want [%s]", got, want)
	}
	s, err := store.Open(t.TempDir() + "/chronicle.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	touched, _, err := env.sweepFiles(s, "d", head)
	if err != nil {
		t.Fatal(err)
	}
	inTouched := map[string]bool{}
	for _, p := range touched {
		inTouched[p] = true
	}
	filter := env.domainScopeFilter("d")
	for _, p := range []string{"src/a.ts", "src/b.test.ts", "src/generated/g.ts", "db/migrations/m.ts", "src/.history/a_1.ts", "marketing/page.ts"} {
		if filter(p) != inTouched[p] {
			t.Errorf("%s: the structural filter says %t, the sweep list %t", p, filter(p), inTouched[p])
		}
	}
}

// The sweep's deleted list holds what the commit no longer carries (and skipped directories), never a file the
// domain's scan scope merely leaves out: that is a domain-scoped retirement (outOfScopePaths, item 37), decided
// only by a code reader's coverage row. A node's file_path, a resolver creation row and a configuration reader's
// document never make a path out of scope.
func TestSweepFilesListsOnlyWhatTheCommitDoesNotCarryAndOutOfScopePathsOnlyCodeReads(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/a.ts": "export const a = 1;\n", "src/__tests__/a.spec.ts": "export const t = 1;\n",
		"marketing/p.ts": "export const p = 1;\n", "docs/deploy.yml": "services: {}\n", "package.json": "{}\n",
		".depbot/chronicle.domain.yaml": "domains:\n  d:\n    scan:\n      include: [\"src/**\"]\n      exclude: [\"**/__tests__/**\"]\ntech: [typescript]\n",
	})
	env := Env{RepoDir: root, ManifestPath: root + "/.depbot/chronicle.domain.yaml"}
	s, err := store.Open(t.TempDir() + "/chronicle.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cover := func(file, extractor string) {
		t.Helper()
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "d", FilePath: file, ExtractorID: extractor, ExtractorVersion: "1", Status: "extracted"}); err != nil {
			t.Fatal(err)
		}
	}
	cover("src/a.ts", "chronicle-structural")
	cover("src/__tests__/a.spec.ts", "chronicle-structural")
	cover("marketing/p.ts", "chronicle-scan")
	cover("docs/deploy.yml", configExtractorID)
	cover("package.json", "chronicle-deps")
	cover("removed/old.ts", "chronicle-scan")
	rev, err := s.CreateRevision("d", "", head, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertNode(store.NodeRow{NodeKey: "code:provider:d:legacy/old", Layer: "code", NodeType: "provider", DomainKey: "d",
		Name: "Old", FilePath: "legacy/old.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	_, gone, err := env.sweepFiles(s, "d", head)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0] != "removed/old.ts" {
		t.Errorf("deleted = %v, want only the path the commit does not carry", gone)
	}
	out, err := env.outOfScopePaths(s, "d", head)
	if err != nil {
		t.Fatal(err)
	}
	if want := "marketing/p.ts,src/__tests__/a.spec.ts"; strings.Join(out, ",") != want {
		t.Errorf("out of scope = %v, want %s", out, want)
	}
}
