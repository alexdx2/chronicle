package deps

import (
	"encoding/json"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// npm-family workspaces: the "workspaces" field of a package.json (array or
// {packages}), pnpm-workspace.yaml packages, lerna.json packages. An Nx
// repository (nx.json) keeps its projects in one of those. Every member with
// a name is a unit (an application when it runs, a library otherwise). The
// root manifest only lists members: it is a unit only when it runs something
// itself (a start script, a server dependency). A dependency whose name is
// another member's is internal, whatever its version range says.

func npmWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		rootFile := path.Join(dir, "package.json")
		patterns, declared := c.npmWorkspacePatterns(dir, rootFile)
		if !declared {
			continue
		}
		c.npmDemoteRoot(rootFile)
		var files []string
		for _, md := range c.memberDirs(dir, patterns, "package.json") {
			file := path.Join(md, "package.json")
			if file == rootFile {
				continue
			}
			i := c.markUnit("npm", file, nil)
			if i < 0 {
				continue
			}
			p := &c.out.Publishes[i]
			if p.App {
				p.Kind = "app"
			}
			files = append(files, file)
		}
		c.npmInternalDeps(files)
	}
}

// npmWorkspacePatterns returns the member patterns declared in dir and whether
// dir is a workspace root at all (an empty list still makes it one).
func (c *wsContext) npmWorkspacePatterns(dir, rootFile string) ([]string, bool) {
	var patterns []string
	declared := false
	if c.manifests[rootFile] {
		if body, ok := c.read(rootFile); ok {
			var doc struct {
				Workspaces json.RawMessage `json:"workspaces"`
			}
			if json.Unmarshal(body, &doc) == nil && len(doc.Workspaces) > 0 {
				var list []string
				var obj struct {
					Packages []string `json:"packages"`
				}
				if json.Unmarshal(doc.Workspaces, &list) == nil {
					patterns, declared = append(patterns, list...), true
				} else if json.Unmarshal(doc.Workspaces, &obj) == nil {
					patterns, declared = append(patterns, obj.Packages...), true
				}
			}
		}
	}
	if body, ok := c.read(path.Join(dir, "pnpm-workspace.yaml")); ok {
		var doc struct {
			Packages []string `yaml:"packages"`
		}
		if err := yaml.Unmarshal(body, &doc); err != nil {
			c.warn(path.Join(dir, "pnpm-workspace.yaml"), CodeWorkspaceParse, err)
		} else {
			patterns, declared = append(patterns, doc.Packages...), true
		}
	}
	if body, ok := c.read(path.Join(dir, "lerna.json")); ok {
		var doc struct {
			Packages []string `json:"packages"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			c.warn(path.Join(dir, "lerna.json"), CodeWorkspaceParse, err)
		} else {
			patterns, declared = append(patterns, doc.Packages...), true
		}
	}
	return patterns, declared
}

// npmDemoteRoot: the root manifest of a workspace lists members; it runs
// something only when its own scripts or dependencies say so.
func (c *wsContext) npmDemoteRoot(rootFile string) {
	i := c.pubIndex(rootFile)
	if i < 0 || !c.out.Publishes[i].App {
		return
	}
	body, ok := c.read(rootFile)
	if !ok {
		return
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return
	}
	if !npmExplicitApp(doc) {
		c.out.Publishes[i].App = false
	}
}

func (c *wsContext) npmInternalDeps(files []string) {
	names := map[string]string{} // member name -> file
	for _, f := range files {
		if i := c.pubIndex(f); i >= 0 {
			names[c.out.Publishes[i].Name] = f
		}
	}
	for i := range c.out.Depends {
		d := &c.out.Depends[i]
		if d.Ecosystem != "npm" || d.Internal || strings.HasPrefix(d.Version, "npm:") {
			continue
		}
		if f, ok := names[d.Name]; ok && f != d.File && c.members["npm|"+d.File] {
			d.Internal = true
		}
	}
}
