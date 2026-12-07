package deps

import (
	"path"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Cargo workspace: the root Cargo.toml's [workspace] members (globs allowed)
// are the units. A crate is an application when it has src/main.rs, src/bin
// or a [[bin]] target, a library otherwise. A path dependency
// (pricing-engine = { path = "../pricing-engine" }) or a workspace one
// (foo = { workspace = true } resolved through [workspace.dependencies])
// that points at another unit is an internal dependency.

type cargoDoc struct {
	Workspace struct {
		Members      []string       `toml:"members"`
		Exclude      []string       `toml:"exclude"`
		Dependencies map[string]any `toml:"dependencies"`
	} `toml:"workspace"`
	Dependencies      map[string]any `toml:"dependencies"`
	BuildDependencies map[string]any `toml:"build-dependencies"`
	Bin               []any          `toml:"bin"`
}

func cargoWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		rel := path.Join(dir, "Cargo.toml")
		if !c.manifests[rel] {
			continue
		}
		body, ok := c.read(rel)
		if !ok {
			continue
		}
		var root cargoDoc
		if _, err := toml.Decode(string(body), &root); err != nil {
			continue // the per-manifest parser already warned
		}
		if len(root.Workspace.Members) == 0 {
			continue
		}
		patterns := append([]string{}, root.Workspace.Members...)
		for _, e := range root.Workspace.Exclude {
			patterns = append(patterns, "!"+e)
		}
		var unitDirs []string
		for _, md := range c.memberDirs(dir, patterns, "Cargo.toml") {
			file := path.Join(md, "Cargo.toml")
			i := c.markUnit("cargo", file, nil)
			if i < 0 {
				continue
			}
			c.cargoKind(&c.out.Publishes[i], md, file)
			unitDirs = append(unitDirs, md)
		}
		if i := c.pubIndex(rel); i >= 0 { // a root crate is a member of its own workspace
			if c.markUnit("cargo", rel, nil) >= 0 {
				c.cargoKind(&c.out.Publishes[i], dir, rel)
				unitDirs = append(unitDirs, dir)
			}
		}
		wsPaths := cargoPathTable(root.Workspace.Dependencies)
		for _, ud := range unitDirs {
			c.cargoInternalDeps(ud, dir, wsPaths, unitDirs)
		}
	}
}

// cargoKind sets app/library on a crate from its layout.
func (c *wsContext) cargoKind(p *Package, dir, file string) {
	var doc cargoDoc
	if body, ok := c.read(file); ok {
		_, _ = toml.Decode(string(body), &doc)
	}
	if len(doc.Bin) > 0 || c.exists(path.Join(dir, "src", "main.rs")) || c.exists(path.Join(dir, "src", "bin")) {
		p.App, p.Kind = true, "app"
		return
	}
	// A lib crate is a library, whatever web framework it depends on: only a
	// binary target runs.
	p.App, p.Kind = false, "library"
}

// cargoPathTable maps the name of a [workspace.dependencies] entry that has a
// path to that path.
func cargoPathTable(m map[string]any) map[string]string {
	out := map[string]string{}
	for n, v := range m {
		if t, ok := v.(map[string]any); ok {
			if p, ok := t["path"].(string); ok {
				out[n] = p
			}
		}
	}
	return out
}

func (c *wsContext) cargoInternalDeps(unitDir, wsDir string, wsPaths map[string]string, unitDirs []string) {
	file := path.Join(unitDir, "Cargo.toml")
	body, ok := c.read(file)
	if !ok {
		return
	}
	var doc cargoDoc
	if _, err := toml.Decode(string(body), &doc); err != nil {
		return
	}
	lines := strings.Split(string(body), "\n")
	isUnit := map[string]bool{}
	for _, d := range unitDirs {
		isUnit[d] = true
	}
	for _, sec := range []struct {
		name string
		m    map[string]any
	}{{"dependencies", doc.Dependencies}, {"build", doc.BuildDependencies}} {
		names := make([]string, 0, len(sec.m))
		for n := range sec.m {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			t, ok := sec.m[n].(map[string]any)
			if !ok {
				continue
			}
			target := ""
			if p, ok := t["path"].(string); ok {
				target = path.Clean(path.Join(unitDir, p))
			} else if w, _ := t["workspace"].(bool); w {
				if p, ok := wsPaths[n]; ok {
					target = path.Clean(path.Join(wsDir, p))
				}
			}
			if target == "" || target == unitDir || !isUnit[target] {
				continue
			}
			ti := c.pubIndex(path.Join(target, "Cargo.toml"))
			if ti < 0 {
				continue
			}
			name := c.out.Publishes[ti].Name
			ln, text := cargoLine(lines, n)
			c.internalDep(Dependency{
				Name: name, Section: sec.name, Ecosystem: "cargo", File: file, Line: ln, Text: text,
			}, func(e Dependency) bool { return e.Line == ln })
		}
	}
}

// cargoLine finds the manifest line of a dependency entry: `name = ...` or a
// `[dependencies.name]` table header.
func cargoLine(lines []string, name string) (int, string) {
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if k, _, ok := strings.Cut(t, "="); ok && strings.Trim(strings.TrimSpace(k), `"`) == name {
			return i + 1, t
		}
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			head := strings.Trim(t, "[]")
			if j := strings.Index(head, "dependencies."); j >= 0 && strings.Trim(head[j+len("dependencies."):], `"`) == name && !strings.ContainsAny(head[:j], " \t") {
				return i + 1, t
			}
		}
	}
	return 1, ""
}
