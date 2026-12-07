package deps

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// go.work lists the modules of a workspace in use directives. Each module is
// a unit named like every Go service (nameGoServices: the last segment of the
// module path, the shortest unique suffix when two collide); it is an
// application when its directory holds package main.
// A require of another unit's module path is an internal dependency, cited at
// the require line (a local replace beside it only says where the module is).

var goMainRe = regexp.MustCompile(`(?m)^package\s+main\b`)

const goMainWalkLimit = 2000

type goUse struct {
	dir  string
	line int
}

func goWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		rel := path.Join(dir, "go.work")
		body, ok := c.read(rel)
		if !ok {
			continue
		}
		var mods []string // go.mod paths of the units
		for _, u := range goWorkUses(body) {
			memberDir := path.Clean(path.Join(dir, u.dir))
			gomod := path.Join(memberDir, "go.mod")
			i := c.pubIndex(gomod)
			if !c.manifests[gomod] || i < 0 {
				c.warn(rel, CodeWorkspaceMember, errNoManifest(u.dir, "go.mod"))
				continue
			}
			i = c.markUnit("go", gomod, nil)
			if i < 0 {
				continue
			}
			p := &c.out.Publishes[i]
			if p.App || hasGoMain(c.root, memberDir) {
				p.App, p.Kind = true, "app"
			} else {
				p.Kind = "library"
			}
			mods = append(mods, gomod)
		}
		c.goInternalDeps(mods)
	}
}

// goInternalDeps marks the direct require lines that name the module of
// another unit of the same workspace.
func (c *wsContext) goInternalDeps(mods []string) {
	byModule := map[string]string{}
	for _, f := range mods {
		if i := c.pubIndex(f); i >= 0 {
			byModule[c.out.Publishes[i].Name] = f
		}
	}
	for i := range c.out.Depends {
		d := &c.out.Depends[i]
		if d.Ecosystem != "go" || d.Section == "indirect" {
			continue
		}
		if target, ok := byModule[d.Name]; ok && target != d.File {
			d.Internal = true
		}
	}
}

// goWorkUses reads the use directives of a go.work: "use ./x" and use blocks.
func goWorkUses(body []byte) []goUse {
	var out []goUse
	inUse := false
	for i, raw := range strings.Split(string(body), "\n") {
		code, _, _ := strings.Cut(raw, "//")
		line := strings.TrimSpace(code)
		switch {
		case line == "":
		case inUse:
			if line == ")" {
				inUse = false
				continue
			}
			out = append(out, goUse{dir: strings.Trim(line, `"`), line: i + 1})
		case line == "use (" || line == "use(":
			inUse = true
		case strings.HasPrefix(line, "use ") || strings.HasPrefix(line, "use\t"):
			out = append(out, goUse{dir: strings.Trim(strings.TrimSpace(line[3:]), `"`), line: i + 1})
		}
	}
	return out
}

// hasGoMain reports whether dir holds a non-test Go file of package main,
// without entering other modules.
func hasGoMain(root, dir string) bool {
	found, seen := false, 0
	base := joinRoot(root, dir)
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if found {
			return filepath.SkipAll
		}
		if err != nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "testdata", "node_modules", ".git", "tools", "examples", "example", "hack", "scripts", "docs":
				return filepath.SkipDir // a helper program in them does not make the module a program
			}
			if p != base {
				if _, e := os.Stat(filepath.Join(p, "go.mod")); e == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		if seen++; seen > goMainWalkLimit {
			return filepath.SkipAll
		}
		if b, e := osReadFile(p); e == nil && goMainRe.Match(b) {
			found = true
		}
		return nil
	})
	return found
}
