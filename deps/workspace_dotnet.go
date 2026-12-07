package deps

import (
	"os"
	"path"
	"regexp"
	"strings"
)

// .NET: the projects a solution file (.sln, .slnx) lists are the units. A
// project that another project references (ProjectReference) belongs to the
// same build, so it is a unit even without a solution. A test project
// (IsTestProject, a test SDK or runner reference) is never one. The
// ProjectReference entries themselves are read by the per-manifest parser;
// they are internal once their target is a unit.

var (
	slnProjectRe  = regexp.MustCompile(`(?m)^Project\([^)]*\)\s*=\s*"[^"]*"\s*,\s*"([^"]+\.(?:cs|fs|vb)proj)"`)
	slnxProjectRe = regexp.MustCompile(`<Project\s+[^>]*Path="([^"]+\.(?:cs|fs|vb)proj)"`)
)

func dotnetWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		entries, err := os.ReadDir(joinRoot(c.root, dir))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			ext := strings.ToLower(path.Ext(name))
			if e.IsDir() || (ext != ".sln" && ext != ".slnx") {
				continue
			}
			rel := path.Join(dir, name)
			body, ok := c.read(rel)
			if !ok {
				continue
			}
			re := slnProjectRe
			if ext == ".slnx" {
				re = slnxProjectRe
			}
			for _, m := range re.FindAllStringSubmatch(string(body), -1) {
				proj := path.Clean(path.Join(dir, strings.ReplaceAll(m[1], `\`, "/")))
				if c.manifests[proj] {
					c.dotnetUnit(proj)
				}
			}
		}
	}
	// Both ends of a ProjectReference are part of one build. Dependency names
	// are lower-cased: compare paths without case.
	byLower := map[string]string{}
	for f := range c.manifests {
		byLower[strings.ToLower(f)] = f
	}
	// A ProjectReference names a project file; the dependency is on the unit
	// that project is, so its name becomes that unit's package name (the
	// referencing line stays the evidence).
	for i := range c.out.Depends {
		d := &c.out.Depends[i]
		if d.Ecosystem != "nuget" || !d.Internal {
			continue
		}
		target, ok := byLower[strings.ToLower(path.Clean(path.Join(path.Dir(d.File), d.Name)))]
		if !ok || c.pubIndex(d.File) < 0 {
			continue
		}
		c.dotnetUnit(target)
		c.dotnetUnit(d.File)
		if ti := c.pubIndex(target); ti >= 0 && !c.out.Publishes[ti].Test {
			d.Name = c.out.Publishes[ti].Name
		}
	}
}

// dotnetUnit marks the project's package a unit; a test project stays out.
func (c *wsContext) dotnetUnit(file string) {
	if i := c.markUnit("nuget", file, nil); i >= 0 {
		p := &c.out.Publishes[i]
		switch {
		case p.Kind != "":
		case p.App:
			p.Kind = "app"
		}
	}
}
