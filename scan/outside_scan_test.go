package scan

import (
	"path"
	"sort"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/store"
)

// "Outside the scan" is one predicate: discovery (InScope, the sweep list), the
// diff splitter and the retirement of standing rows must agree on every path,
// or a file goes to the model on every full scan and is retired again after it.
func TestOutsideTheScanIsOneRuleEverywhere(t *testing.T) {
	outside := []string{
		"module/target/classes/Order.java", "module/target/generated/Gen.rs", "target/release/x.rs",
		"svc/bin/order.cs", "svc/obj/gen.cs",
		"web/node_modules/x/index.js", "web/.next/server/a.js", "docs/.history/a_1.ts",
		"py/venv/x.py", "py/lib/site-packages/y.py", "svc/vendor/v.go", "svc/dist/a.js", "svc/build/b.ts",
	}
	inside := []string{
		"module/src/main/java/com/acme/target/Parcel.java", "svc/bin/launch.py",
		"svc/src/Build/assembly.ts", "svc/src/Vendor/v.ts", "svc/src/Dist/d.ts", "svc/src/target/goal.ts",
		"pkg/target/target.go", "internal/target/x.go", "mypkg/target/__init__.py", "lib/target/index.js",
	}
	files := map[string]string{"README.md": "x\n"}
	for _, p := range append(append([]string{}, outside...), inside...) {
		files[p] = "x\n"
	}
	root, head := newCodeRepoT(t, files)
	env := Env{RepoDir: root}
	s, err := store.Open(t.TempDir() + "/chronicle.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, p := range append(append([]string{}, outside...), inside...) {
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "d", FilePath: p, ExtractorID: structural.ExtractorID,
			ExtractorVersion: "1", Status: "extracted"}); err != nil {
			t.Fatal(err)
		}
	}

	touched, gone, err := env.sweepFiles(s, "d", head)
	if err != nil {
		t.Fatal(err)
	}
	inTouched, inGone := map[string]bool{}, map[string]bool{}
	for _, p := range touched {
		inTouched[p] = true
	}
	for _, p := range gone {
		inGone[p] = true
	}
	_, _, skipped, err := env.splitSkippedDirs(s, "d", append(append([]string{}, outside...), inside...), nil)
	if err != nil {
		t.Fatal(err)
	}
	inSkipped := map[string]bool{}
	for _, p := range skipped {
		inSkipped[p] = true
	}
	standing, err := skippedDirPaths(s, "d")
	if err != nil {
		t.Fatal(err)
	}
	inStanding := map[string]bool{}
	for _, p := range standing {
		inStanding[p] = true
	}
	inv, err := BuildInventory(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	inInventory := map[string]bool{}
	for _, p := range inv.Paths() {
		inInventory[p] = true
	}
	for _, tc := range []struct {
		files   []string
		outside bool
	}{{outside, true}, {inside, false}} {
		for _, p := range tc.files {
			got := map[string]bool{
				"lexicon":          lexicon.Default().InSkippedDir(p),
				"not in scope":     !graph.InScope(p, nil),
				"not swept":        !inTouched[p],
				"sweep retires":    inGone[p],
				"diff splits":      inSkipped[p],
				"standing retires": inStanding[p],
				"not in inventory": !inInventory[p],
			}
			var names []string
			for name := range got {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if got[name] != tc.outside {
					t.Errorf("%s: %s = %t, want %t", p, name, got[name], tc.outside)
				}
			}
		}
	}
}

// The deploy and configuration readers decide with the same rule: a deploy document at a path the lexicon
// skips states no binding (the refresh retires it, so a full scan that stated it would flip with it).
func TestOutsideTheScanIsOneRuleForDeployDocuments(t *testing.T) {
	lx := lexicon.Default()
	for _, dir := range []string{
		"module/target/classes", "svc/target", "svc/build", "docs/.history", "svc/dist", "web/node_modules/x", "py/venv",
		"svc/src/target", "svc/src/Build", "svc/bin", "svc/deploy", "",
	} {
		compose := path.Join(dir, "docker-compose.yml")
		got := bindingsOf(t, map[string]string{compose: outsideCompose})
		if stated, outside := len(got) > 0, lx.InSkippedDir(compose); stated == outside {
			t.Errorf("%s: states a binding = %t, outside the scan = %t", compose, stated, outside)
		}
	}
}

// A forced sweep of a repository with no structural-supported file (Go, Python,
// Java) still repairs the file identities the model scans left, but returns no
// structural result: a result makes the full scan state the manifest's
// infrastructure and product nodes, which such a repository never had.
func TestForcedSweepWithNoStructuralFilesRepairsIdentitiesWithoutAResult(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{"src/main.go": "package main\n", "README.md": "x\n"})
	s, err := store.Open(t.TempDir() + "/chronicle.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	g := newGraphT(t, s)
	rev, err := s.CreateRevision("d", "", head, "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	add := func(typ string) string {
		n := store.NodeRow{NodeKey: "code:" + typ + ":d:src/main", Layer: "code", NodeType: typ, DomainKey: "d",
			Name: "main", FilePath: "src/main.go", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
		if _, err := s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
		return n.NodeKey
	}
	keys := []string{add("module"), add("provider")}
	env := Env{RepoDir: root}

	sr, err := env.StructuralPhase(g, "d", head, -1, true)
	if err != nil {
		t.Fatal(err)
	}
	if sr != nil {
		t.Fatalf("a repository with no structural file returned a structural result: %+v", sr)
	}
	if _, err := s.LatestStructuralRevision("d"); err == nil {
		t.Errorf("the sweep opened a structural revision")
	}
	deleted := 0
	for _, k := range keys {
		if n, err := s.GetNodeByKey(k); err == nil && n.Status == "deleted" {
			deleted++
		}
	}
	if deleted != 1 {
		t.Errorf("%d of the two twins were folded, want 1", deleted)
	}
	// Without the force the phase leaves the graph alone.
	keys = append(keys[:0], add("controller"), add("service"))
	if sr, err := env.StructuralPhase(g, "d", head, -1, false); err != nil || sr != nil {
		t.Fatalf("plain phase: %+v, %v", sr, err)
	}
	for _, k := range keys {
		if n, err := s.GetNodeByKey(k); err != nil || n.Status != "active" {
			t.Errorf("%s: %+v, %v", k, n, err)
		}
	}
}
