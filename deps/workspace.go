package deps

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// A workspace is a set of manifests a repository declares as one build:
// a Gradle multi-project, a go.work, a Cargo or uv workspace, pnpm/npm
// workspaces, a .NET solution. Its members are units: each is a service node
// with its own manifest and a kind (app, worker, library), and a dependency
// of one member on another is a service-to-service dependency whose evidence
// is the manifest line that declares it.
//
// The pass runs after the per-manifest parsers: it only reads the workspace
// files they ignore, marks the members' packages as units, synthesizes the
// package of a member whose manifest names none (a Gradle subproject), and
// marks or adds the dependency entries that point at another unit. A
// workspace root that only lists its members is never a unit.

// wsPass is one ecosystem's workspace detector.
type wsPass func(c *wsContext)

var wsPasses = []wsPass{gradleWorkspaces, goWorkspaces, cargoWorkspaces, uvWorkspaces, npmWorkspaces, dotnetWorkspaces}

// wsContext is what a workspace pass sees: the repository root, the report it
// edits, the manifests of the scan and the directories that may hold a
// workspace file (every ancestor of a manifest).
type wsContext struct {
	root      string
	out       *Report
	manifests map[string]bool
	dirs      []string
	// members records, per ecosystem, the manifests that belong to a
	// workspace, and ecosystems that had a workspace at all.
	members   map[string]bool
	ecosystem map[string]bool
}

func applyWorkspaces(root string, files []string, out *Report) {
	if len(out.Publishes) == 0 && len(files) == 0 {
		return
	}
	c := &wsContext{root: root, out: out, manifests: map[string]bool{}, members: map[string]bool{}, ecosystem: map[string]bool{}}
	dirSet := map[string]bool{".": true}
	for _, f := range files {
		f = filepath.ToSlash(f)
		c.manifests[f] = true
		for d := path.Dir(f); d != "." && d != "/" && !dirSet[d]; d = path.Dir(d) {
			dirSet[d] = true
		}
	}
	for d := range dirSet {
		c.dirs = append(c.dirs, d)
	}
	sort.Strings(c.dirs)
	for _, p := range wsPasses {
		p(c)
	}
	c.dropStrayApps()
	c.finishKinds()
}

func (c *wsContext) warn(file, code string, err error) {
	c.out.Warnings = append(c.out.Warnings, newError(code, file, err).Error())
}

// read returns the workspace file at a repository-relative path, if it exists.
func (c *wsContext) read(rel string) ([]byte, bool) {
	b, err := osReadFile(joinRoot(c.root, rel))
	if err != nil {
		if !os.IsNotExist(err) {
			c.warn(rel, CodeWorkspaceParse, err)
		}
		return nil, false
	}
	return stripBOM(b), true
}

func (c *wsContext) exists(rel string) bool {
	_, err := os.Stat(joinRoot(c.root, rel))
	return err == nil
}

// pubIndex returns the index of the package a manifest publishes, -1 if none.
func (c *wsContext) pubIndex(file string) int {
	for i := range c.out.Publishes {
		if c.out.Publishes[i].File == file {
			return i
		}
	}
	return -1
}

// markUnit makes the package of file a unit of the workspace of ecosystem eco,
// synthesizing it from synth when the manifest published none. It returns the
// package's index, or -1 when there is nothing to mark (a test project, no
// package and no synthesis).
func (c *wsContext) markUnit(eco, file string, synth *Package) int {
	i := c.pubIndex(file)
	if i < 0 {
		if synth == nil {
			return -1
		}
		c.out.Publishes = append(c.out.Publishes, *synth)
		i = len(c.out.Publishes) - 1
	}
	p := &c.out.Publishes[i]
	if p.Test {
		return -1
	}
	p.Unit = true
	c.members[eco+"|"+file] = true
	c.ecosystem[eco] = true
	return i
}

// internalDep marks the dependency entry (file, name) internal, or appends d
// when the manifest parser produced no such entry. name is compared by equal
// Name and File.
func (c *wsContext) internalDep(d Dependency, existing func(Dependency) bool) {
	d.Internal = true
	for i := range c.out.Depends {
		e := &c.out.Depends[i]
		if e.File == d.File && e.Ecosystem == d.Ecosystem && existing(*e) {
			if e.Internal {
				return
			}
			e.Internal = true
			e.Name = d.Name
			return
		}
	}
	c.out.Depends = append(c.out.Depends, d)
}

// memberDirs expands the member patterns of a workspace file in dir base into
// the directories that hold a manifest named one of names. A pattern without
// a wildcard names its directory; a pattern starting with "!" excludes.
// Patterns may use "*", "?" and "**".
func (c *wsContext) memberDirs(base string, patterns []string, names ...string) []string {
	var include, exclude []string
	for _, p := range patterns {
		p = strings.TrimSpace(filepath.ToSlash(p))
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if p == "" {
			continue
		}
		full := path.Clean(path.Join(base, p))
		if neg {
			exclude = append(exclude, full)
		} else {
			include = append(include, full)
		}
	}
	has := func(dir string) bool {
		for _, n := range names {
			if c.manifests[path.Join(dir, n)] {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	var out []string
	for _, dir := range c.dirs {
		if !has(dir) {
			continue
		}
		in := false
		for _, p := range include {
			if globMatch(p, dir) {
				in = true
				break
			}
		}
		if !in {
			continue
		}
		skip := false
		for _, p := range exclude {
			if globMatch(p, dir) {
				skip = true
				break
			}
		}
		if !skip && !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	return out
}

// manifestOf returns the repository-relative manifest named one of names in dir.
func (c *wsContext) manifestOf(dir string, names ...string) string {
	for _, n := range names {
		if p := path.Join(dir, n); c.manifests[p] {
			return p
		}
	}
	return ""
}

// globMatch matches a slash path against a pattern whose segments may use
// path.Match wildcards; a "**" segment stands for any number of segments.
func globMatch(pattern, name string) bool {
	return globSegs(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func globSegs(p, n []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			for len(p) > 1 && p[1] == "**" {
				p = p[1:]
			}
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(n); i++ {
				if globSegs(p[1:], n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		if ok, err := path.Match(p[0], n[0]); err != nil || !ok {
			return false
		}
		p, n = p[1:], n[1:]
	}
	return len(n) == 0
}

// lineOfText is the 1-based line of body that contains needle, 0 if none; from
// is the first line (1-based) to look at.
func lineOfText(body []byte, needle string, from int) int {
	for i, l := range strings.Split(string(body), "\n") {
		if i+1 >= from && strings.Contains(l, needle) {
			return i + 1
		}
	}
	return 0
}

// lineText is the trimmed text of a 1-based line of body.
func lineText(body []byte, line int) string {
	lines := strings.Split(string(body), "\n")
	if line < 1 || line > len(lines) {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(lines[line-1], "\r"))
}

// firstLine is the first non-blank line of body and its text.
func firstLine(body []byte) (int, string) {
	for i, l := range strings.Split(string(body), "\n") {
		if t := strings.TrimSpace(strings.TrimRight(l, "\r")); t != "" {
			return i + 1, t
		}
	}
	return 1, ""
}

// workerNameHint: a member whose name ends in one of these runs a job loop, not a server.
var workerSuffixes = []string{"worker", "consumer", "daemon", "scheduler", "cron", "jobs"}

func hasWorkerName(name string) bool {
	n := strings.ToLower(name)
	n = n[strings.LastIndexAny(n, "/:")+1:]
	for _, s := range workerSuffixes {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return false
}

// finishKinds settles Kind of every unit that has none yet: an application
// runs (a worker when its name says so), anything else is a library. A name
// never makes a library run: only runnable evidence does.
func (c *wsContext) finishKinds() {
	for i := range c.out.Publishes {
		p := &c.out.Publishes[i]
		if !p.Unit || p.Kind != "" {
			continue
		}
		switch {
		case p.App && hasWorkerName(p.Name):
			p.Kind = "worker"
		case p.App:
			p.Kind = "app"
		default:
			p.Kind = "library"
		}
	}
}

// codeExts are the source files that make a directory more than a manifest.
var codeExts = map[string]bool{
	".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".mjs": true, ".cjs": true, ".py": true, ".go": true,
	".java": true, ".kt": true, ".scala": true, ".cs": true, ".fs": true, ".rs": true, ".rb": true, ".ex": true,
	".exs": true, ".php": true, ".swift": true, ".c": true, ".cc": true, ".cpp": true,
}

const codeWalkLimit = 400

// hasCode reports whether dir (repository-relative) holds source files,
// looking at most codeWalkLimit files deep into it.
func hasCode(root, dir string) bool {
	found, seen := false, 0
	_ = filepath.WalkDir(joinRoot(root, dir), func(p string, d os.DirEntry, err error) error {
		if found {
			return filepath.SkipAll
		}
		if err != nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "vendor", "target", "bin", "obj", "dist", "build":
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > codeWalkLimit {
			return filepath.SkipAll
		}
		if codeExts[strings.ToLower(filepath.Ext(p))] {
			found = true
		}
		return nil
	})
	return found
}

// dropStrayApps demotes a manifest that no workspace of its ecosystem lists,
// that sits below the repository root and has no code of its own: a leftover
// package.json of a tool or a fixture directory is not a service.
func (c *wsContext) dropStrayApps() {
	for i := range c.out.Publishes {
		p := &c.out.Publishes[i]
		if !p.App || p.Unit || !c.ecosystem[wsEcosystem(p.Ecosystem)] || c.members[wsEcosystem(p.Ecosystem)+"|"+p.File] {
			continue
		}
		dir := path.Dir(p.File)
		if dir == "." || hasCode(c.root, dir) {
			continue
		}
		p.App = false
	}
}

// wsEcosystem maps a package ecosystem to the workspace family that lists its
// members (Gradle declares Maven coordinates).
func wsEcosystem(eco string) string {
	if eco == "gradle" {
		return "maven"
	}
	return eco
}

// errNoManifest is the cause of a member entry whose directory holds no manifest.
func errNoManifest(member, manifest string) error {
	return fmt.Errorf("member %q has no %s", member, manifest)
}
