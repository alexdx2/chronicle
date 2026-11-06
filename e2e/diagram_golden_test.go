package e2e

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
)

var updateGolden = flag.Bool("update", false, "rewrite the diagram golden files")

// goldenPresets are the views every graph is rendered as: the domain-level
// presets plus one component view, one impact and one path, so a change in
// the engine shows up as a diff a reviewer can read.
func goldenPresets(domain string) []struct{ name, level, target string } {
	return []struct{ name, level, target string }{
		{"c1", "c1", ""}, {"c2", "c2", ""}, {"c3", "c3", ""}, {"api", "api", ""}, {"data", "data", ""},
		{"services", "services", ""}, {"flows", "flows", ""},
		{"c3-arena-api", "c3", "arena-api"},
		{"impact-battle-results", "impact", "contract:topic:" + domain + ":battle-results"},
		{"path-attack-to-scoreboard", "path", "contract:endpoint:" + domain + ":post:/arena/attack,service:service:" + domain + ":scoreboardapi"},
	}
}

func checkGolden(t *testing.T, st *store.Store, domain, set string) {
	t.Helper()
	dir := filepath.Join("testdata", "diagram-golden", set)
	if *updateGolden {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range goldenPresets(domain) {
		v, err := viewmodel.BuildPreset(st, p.level, domain, p.target)
		if err != nil {
			t.Errorf("%s/%s: %v", set, p.name, err)
			continue
		}
		got := viewmodel.RenderText(v)
		if m := viewmodel.RenderMermaid(v); m != "" {
			got += "\n---- mermaid ----\n" + m
		}
		path := filepath.Join(dir, p.name+".txt")
		if *updateGolden {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: golden missing (%v); run: go test ./e2e/ -run Golden -update", path, err)
		}
		if string(want) != got {
			t.Errorf("%s/%s differs from %s:\n%s", set, p.name, path, unifiedDiff(string(want), got))
		}
	}
}

// unifiedDiff is a small line diff: enough to read what changed.
func unifiedDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	max := len(w)
	if len(g) > max {
		max = len(g)
	}
	for i := 0; i < max; i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			fmt.Fprintf(&b, "-%s\n+%s\n", wl, gl)
		}
	}
	return b.String()
}

// Golden renders of every preset on the imported fixture payload
// (expected-graph.json, deterministic): the text and mermaid a reader gets
// must change only when someone meant it.
func TestDiagramGolden_ImportedFixture(t *testing.T) {
	g, _ := setupTomAndJerry(t)
	checkGolden(t, g.Store(), "tomandjerry", "import")
}

// Golden renders on a graph the CURRENT scanner produces: a structural-only
// scan of the fixture (no model, deterministic). The review of 2026-11-05
// found the views had never been looked at on a scan newer than June.
func TestDiagramGolden_StructuralScan(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	src := filepath.Join("..", "fixtures", "tom-and-jerry")
	root := t.TempDir()
	if out, err := exec.Command("cp", "-r", src+"/.", root).CombinedOutput(); err != nil {
		t.Fatalf("copy fixture: %v %s", err, out)
	}
	os.RemoveAll(filepath.Join(root, ".depbot"))
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".depbot"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The scan bootstraps its manifest from the tracked files (the checked-in
	// database is left out); the product and its actors are declared on top
	// of it, as an owner would, so the C1 of the current scanner has them to
	// show.
	boot, err := scan.BootstrapManifest(scan.BootstrapInput{RepoRoot: root, ProjectPath: "tom-and-jerry"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(boot.Path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nproduct: tom-and-jerry-arena\nactors:\n  - key: player\n    name: Player\n  - key: spectator\n    name: Spectator\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg, _ := registry.LoadDefaults()
	g := graph.New(st, reg)
	rep, err := scan.FullScan(context.Background(), g, scan.FullOptions{RepoRoot: root, ProjectPath: "tom-and-jerry", NoExtract: true})
	if err != nil {
		t.Fatalf("structural scan: %v", err)
	}
	if rep == nil || len(rep.Domains) != 1 {
		t.Fatalf("scan report: %+v", rep)
	}
	checkGolden(t, st, rep.Domains[0].Domain, "structural")
}
