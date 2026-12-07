package deps

import (
	"path"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// uv workspace: [tool.uv.workspace] members in the root pyproject.toml (globs
// allowed) are the units. A dependency is internal when the member's
// [tool.uv.sources] says `name = { workspace = true }`: without that line uv
// takes the name from the index, not from the workspace.

type uvDoc struct {
	Tool struct {
		Uv struct {
			Workspace struct {
				Members []string `toml:"members"`
				Exclude []string `toml:"exclude"`
			} `toml:"workspace"`
			Sources map[string]any `toml:"sources"`
		} `toml:"uv"`
	} `toml:"tool"`
}

var pyCanonRe = regexp.MustCompile(`[-_.]+`)

// pyCanon is the PEP 503 form of a distribution name.
func pyCanon(n string) string { return pyCanonRe.ReplaceAllString(strings.ToLower(n), "-") }

func uvWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		rel := path.Join(dir, "pyproject.toml")
		if !c.manifests[rel] {
			continue
		}
		body, ok := c.read(rel)
		if !ok {
			continue
		}
		var root uvDoc
		if _, err := toml.Decode(string(body), &root); err != nil || len(root.Tool.Uv.Workspace.Members) == 0 {
			continue
		}
		patterns := append([]string{}, root.Tool.Uv.Workspace.Members...)
		for _, e := range root.Tool.Uv.Workspace.Exclude {
			patterns = append(patterns, "!"+e)
		}
		memberDirs := c.memberDirs(dir, patterns, "pyproject.toml")
		if c.pubIndex(rel) >= 0 { // a root project is a member of its own workspace
			memberDirs = append(memberDirs, dir)
		}
		var files []string
		for _, md := range memberDirs {
			file := path.Join(md, "pyproject.toml")
			i := c.markUnit("python", file, nil)
			if i < 0 {
				continue
			}
			p := &c.out.Publishes[i]
			markAppByFramework(p, c.out.Depends)
			if p.App {
				p.Kind = "app"
			}
			files = append(files, file)
		}
		c.uvInternalDeps(files)
	}
}

// uvInternalDeps marks, in every member, the dependency entries whose name is
// a workspace source and the name of another member.
func (c *wsContext) uvInternalDeps(files []string) {
	byName := map[string]string{} // canonical name -> member's published name
	for _, f := range files {
		if i := c.pubIndex(f); i >= 0 {
			byName[pyCanon(c.out.Publishes[i].Name)] = c.out.Publishes[i].Name
		}
	}
	for _, f := range files {
		body, ok := c.read(f)
		if !ok {
			continue
		}
		var doc uvDoc
		if _, err := toml.Decode(string(body), &doc); err != nil {
			continue
		}
		self := ""
		if i := c.pubIndex(f); i >= 0 {
			self = pyCanon(c.out.Publishes[i].Name)
		}
		sources := map[string]bool{}
		for n, v := range doc.Tool.Uv.Sources {
			if t, ok := v.(map[string]any); ok {
				if w, _ := t["workspace"].(bool); w {
					sources[pyCanon(n)] = true
				}
			}
		}
		for i := range c.out.Depends {
			d := &c.out.Depends[i]
			if d.File != f || d.Ecosystem != "python" {
				continue
			}
			canon := pyCanon(d.Name)
			if name, ok := byName[canon]; ok && canon != self && sources[canon] {
				d.Internal = true
				d.Name = name
			}
		}
	}
}
