// Package deps reads dependency manifests deterministically: what a
// repository publishes and what it depends on, per ecosystem, with the file
// and line of every entry. No model is involved; the result feeds the graph
// (role "deps" extraction rows), the repository profile and the federation.
package deps

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// Version identifies the parser in extraction rows.
const Version = "deps@1"

// Package is something a manifest publishes.
type Package struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	// Text is a fragment that sits on Line of the manifest; the evidence for
	// the publication is checked against it.
	Text string `json:"text,omitempty"`
	// App marks a package that is an application (it runs: a start script,
	// a bin, a web framework dependency, a Web SDK or Exe csproj, project
	// scripts) rather than a library. Only applications are services.
	App bool `json:"app,omitempty"`
	// Unit marks a member of a workspace (Gradle multi-project, go.work, Cargo
	// workspace, uv workspace, pnpm/npm workspaces, a .NET solution): it is a
	// service node even when it is a library, because other members depend on
	// it. Kind says what it is: "app", "worker" or "library".
	Unit bool   `json:"unit,omitempty"`
	Kind string `json:"kind,omitempty"`
	// Service is the name the service node goes by when it is not the short
	// name ServiceName derives (a Go module of a workspace keeps its module
	// path: short names collide across modules).
	Service string `json:"service,omitempty"`
	// ImageOnly marks a unit whose only manifest is a Dockerfile (imageunit.go): it is a service
	// and publishes no package.
	ImageOnly bool `json:"image_only,omitempty"`
	// Test marks a test project (a .NET test csproj): never a unit.
	Test bool `json:"test,omitempty"`
}

// DeclaresService reports whether the package is a service node: an
// application, or a unit of a workspace.
func (p Package) DeclaresService() bool { return p.App || p.Unit }

// ServiceName is the name the package's service node goes by.
func (p Package) ServiceName() string {
	if p.Service != "" {
		return p.Service
	}
	return ServiceName(p.Ecosystem, p.Name)
}

// UnitKind is the kind a workspace unit is recorded with ("app", "worker",
// "library"); empty for a package that is not a unit.
func (p Package) UnitKind() string {
	if !p.Unit {
		return ""
	}
	switch {
	case p.Kind != "":
		return p.Kind
	case p.App:
		return "app"
	}
	return "library"
}

// ServiceName is the name a deployed application goes by: the short name of
// its package, not its registry coordinates. A Maven project
// "com.corp:inventory-spring" runs as "inventory-spring", a Go module
// "github.com/corp/shipping-go/v2" as "shipping-go", a Composer package
// "corp/cms" as "cms". npm, NuGet, PyPI, Cargo and gem names are already short.
func ServiceName(ecosystem, name string) string {
	switch ecosystem {
	case "maven", "gradle":
		if i := strings.LastIndex(name, ":"); i >= 0 {
			return name[i+1:]
		}
	case "go":
		parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
		for len(parts) > 1 && len(parts[len(parts)-1]) > 1 && parts[len(parts)-1][0] == 'v' && allDigits(parts[len(parts)-1][1:]) {
			parts = parts[:len(parts)-1]
		}
		return parts[len(parts)-1]
	case "composer":
		if i := strings.LastIndex(name, "/"); i >= 0 {
			return name[i+1:]
		}
	}
	return name
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Dependency is one dependency entry of a manifest. Text is the exact
// fragment of the manifest line the parser matched.
type Dependency struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Section   string `json:"section,omitempty"`
	Ecosystem string `json:"ecosystem"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Internal  bool   `json:"internal,omitempty"` // ProjectReference / workspace reference inside the repository
	Text      string `json:"text,omitempty"`
}

// Report is the sorted result of a Scan.
type Report struct {
	Publishes []Package    `json:"publishes"`
	Depends   []Dependency `json:"depends"`
	// Warnings lists manifests that were skipped, as "<file>: <error>".
	Warnings []string `json:"warnings,omitempty"`

	// central holds centrally managed versions (NuGet PackageVersion rows of a
	// Directory.Packages.props): they complete other manifests' entries and
	// are not dependencies of the props file.
	central map[string]string
	// parents are Maven <parent> references. Scan keeps only those whose
	// target is published by a manifest of the same scan, as internal
	// dependencies (an aggregator or a shared parent project inside the
	// repository); an outside parent such as spring-boot-starter-parent is
	// not a dependency of the module.
	parents []Dependency
	// aggregators are the Maven manifests with <packaging>pom</packaging>:
	// they bundle modules, they never run, whatever their dependencies are.
	aggregators map[string]bool
}

type parser interface {
	matches(path string) bool
	parse(root, rel string, body []byte) (Report, error)
}

var parsers = []parser{npm{}, nuget{}, gomod{}, python{}, jvm{}, ruby{}, php{}, rust{}, nugetConfig{}, mix{}}

var osReadFile = os.ReadFile

// IsManifest reports whether path is a manifest some parser understands.
func IsManifest(path string) bool {
	for _, p := range parsers {
		if p.matches(path) {
			return true
		}
	}
	return false
}

// EcosystemOfManifest names the ecosystem of a manifest path ("npm", "nuget",
// "go", "python", "maven", "gradle", "gem", "composer", "cargo", "hex"), or "" when path is not a manifest. It
// lets a resolver route a model-origin dependency fact found in a manifest to
// the same package identity the deterministic pass mints.
func EcosystemOfManifest(path string) string {
	b := base(path)
	switch {
	case npm{}.matches(path):
		return "npm"
	case nuget{}.matches(path):
		return "nuget"
	case gomod{}.matches(path):
		return "go"
	case python{}.matches(path):
		return "python"
	case ruby{}.matches(path):
		return "gem"
	case php{}.matches(path):
		return "composer"
	case rust{}.matches(path):
		return "cargo"
	case mix{}.matches(path):
		return "hex"
	case nugetConfig{}.matches(path):
		return "nuget"
	case b == "pom.xml":
		return "maven"
	case jvm{}.matches(path):
		return "gradle"
	}
	return ""
}

// Normalize applies the ecosystem's identity rule.
func Normalize(ecosystem, name string) string {
	name = strings.TrimSpace(name)
	switch ecosystem {
	case "go":
		return name
	default:
		return strings.ToLower(name)
	}
}

// Scan reads the manifests among files (relative paths, as in git ls-files)
// under root. Files that are not manifests are skipped. The result is sorted.
func Scan(root string, files []string) (Report, error) {
	return ScanWithOptions(root, files, Options{})
}

// Options are the facts about the repository that no manifest states.
type Options struct {
	// RepoName names the repository (the domain key). A Gemfile at the
	// repository root states no name, and the checkout folder differs from
	// clone to clone: without a RepoName a root Gemfile names no service.
	RepoName string
	// AllFiles are all tracked files of the repository (not only the manifests): a directory
	// whose only manifest is a Dockerfile is a unit (imageunit.go). Empty = no such units.
	AllFiles []string
}

// rootGemfileName marks the package of a root Gemfile until the repository name
// is known.
const rootGemfileName = "\x00repo"

// ScanWithOptions is Scan with Options.
func ScanWithOptions(root string, files []string, opts Options) (Report, error) {
	var out Report
	if _, err := os.Stat(root); err != nil {
		return Report{}, fmt.Errorf("deps: root: %w", err)
	}
	for _, rel := range files {
		for _, p := range parsers {
			if !p.matches(rel) {
				continue
			}
			body, err := osReadFile(joinRoot(root, rel))
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", rel, err))
				break
			}
			r, err := p.parse(root, rel, stripBOM(body))
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", rel, err))
				break
			}
			markAppsByFramework(&r)
			out.Publishes = append(out.Publishes, r.Publishes...)
			out.Depends = append(out.Depends, r.Depends...)
			out.parents = append(out.parents, r.parents...)
			for file := range r.aggregators {
				if out.aggregators == nil {
					out.aggregators = map[string]bool{}
				}
				out.aggregators[file] = true
			}
			for name, v := range r.central {
				if out.central == nil {
					out.central = map[string]string{}
				}
				if _, ok := out.central[name]; !ok {
					out.central[name] = v
				}
			}
			break
		}
	}
	markAppsByDockerfile(root, files, &out)
	markMavenAppsByMain(root, &out)
	for i := range out.Publishes {
		if out.aggregators[out.Publishes[i].File] {
			out.Publishes[i].App = false
		}
	}
	addInternalParents(&out)
	applyWorkspaces(root, files, &out)
	nameRootGemfile(&out, opts.RepoName)
	addImageUnits(root, opts, &out)
	nameGoServices(&out)
	fillCentralNuGetVersions(out.Depends, out.central)
	sort.Strings(out.Warnings)
	sort.SliceStable(out.Publishes, func(i, j int) bool {
		a, b := out.Publishes[i], out.Publishes[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	sort.SliceStable(out.Depends, func(i, j int) bool {
		a, b := out.Depends[i], out.Depends[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Section != b.Section {
			return a.Section < b.Section
		}
		return a.Version < b.Version
	})
	return out, nil
}

func stripBOM(b []byte) []byte { return []byte(strings.TrimPrefix(string(b), "\ufeff")) }

// lineOf returns the 1-based line that contains the byte offset, 0 if off is
// out of range (for example a failed strings.Index).
func lineOf(body []byte, off int) int {
	if off < 0 || off > len(body) {
		return 0
	}
	return strings.Count(string(body[:off]), "\n") + 1
}

// base is the last element of a slash-separated manifest path.
func base(p string) string { return path.Base(filepath.ToSlash(p)) }

func joinRoot(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }

// appFrameworks are dependencies that make a package an application rather
// than a library: a web or RPC framework, a server runtime, a job host. A
// manifest that declares one publishes a service. (npm and .NET read their own
// signals in their parsers.)
var appFrameworks = map[string][]string{
	"python": {"faust", "faust-streaming", "fastapi", "flask", "django", "starlette", "uvicorn", "gunicorn", "aiohttp", "tornado", "sanic", "quart", "falcon", "celery", "hypercorn", "daphne", "litestar"},
	"maven":  {"org.springframework.boot:spring-boot-starter-web", "org.springframework.boot:spring-boot-starter-webmvc", "org.springframework.boot:spring-boot-starter-webflux", "org.springframework.cloud:spring-cloud-config-server", "org.springframework.cloud:spring-cloud-starter-netflix-eureka-server", "org.springframework.cloud:spring-cloud-starter-gateway", "org.springframework.cloud:spring-cloud-starter-gateway-server-webflux", "org.springframework.cloud:spring-cloud-starter-gateway-server-webmvc", "org.springframework.boot:spring-boot-starter", "io.quarkus:quarkus-resteasy", "io.quarkus:quarkus-rest", "io.micronaut:micronaut-http-server-netty", "io.vertx:vertx-web", "org.apache.kafka:kafka-streams", "io.ktor:ktor-server-core", "io.ktor:ktor-server-netty", "io.javalin:javalin", "org.http4k:http4k-core"},
	"go":     {"github.com/go-chi/chi", "github.com/gin-gonic/gin", "github.com/labstack/echo", "github.com/gofiber/fiber", "github.com/gorilla/mux", "google.golang.org/grpc", "github.com/julienschmidt/httprouter"},
	"cargo":  {"axum", "actix-web", "rocket", "warp", "tide", "poem", "tonic"},
	"gem":    {"rails", "sinatra", "hanami", "grape", "sidekiq", "puma", "padrino"},
	"hex":    {"phoenix", "plug_cowboy", "bandit", "cowboy", "broadway", "oban", "quantum"},
}

func markAppsByFramework(r *Report) {
	if len(r.Publishes) == 0 || len(r.Depends) == 0 {
		return
	}
	for i := range r.Publishes {
		markAppByFramework(&r.Publishes[i], r.Depends)
	}
}

// markAppByFramework marks pub an application when a dependency of its own
// manifest is a web or RPC framework, a server runtime or a job host.
func markAppByFramework(pub *Package, depends []Dependency) {
	if pub.App {
		return
	}
	prefixes, ok := appFrameworks[pub.Ecosystem]
	if !ok {
		return
	}
	for _, d := range depends {
		if d.File != pub.File || d.Ecosystem != pub.Ecosystem || d.Internal || d.Section == "dev" || d.Section == "test" {
			continue
		}
		for _, pre := range prefixes {
			if d.Name == pre || strings.HasPrefix(d.Name, pre+"/") || strings.HasPrefix(d.Name, pre+"-") && pub.Ecosystem != "maven" {
				pub.App = true
				return
			}
		}
	}
}

var dockerRunRe = regexp.MustCompile(`(?im)^\s*(?:CMD|ENTRYPOINT)\b`)

// markAppsByDockerfile: a package published from a directory that has a
// Dockerfile with a CMD or ENTRYPOINT is what that image runs, whatever its
// language or framework: an application. The directories are listed from the
// disk, because callers pass only the manifests.
func markAppsByDockerfile(root string, _ []string, r *Report) {
	dirs := map[string]bool{}
	for i := range r.Publishes {
		if p := &r.Publishes[i]; !p.App {
			dirs[path.Dir(filepath.ToSlash(p.File))] = false
		}
	}
	for dir := range dirs {
		entries, err := os.ReadDir(joinRoot(root, dir))
		if err != nil {
			continue
		}
		for _, e := range entries {
			b := strings.ToLower(e.Name())
			if e.IsDir() || (b != "dockerfile" && !strings.HasPrefix(b, "dockerfile.")) {
				continue
			}
			if body, err := osReadFile(joinRoot(root, path.Join(dir, e.Name()))); err == nil && dockerRunRe.Match(body) {
				dirs[dir] = true
				break
			}
		}
	}
	for i := range r.Publishes {
		p := &r.Publishes[i]
		if !p.App && dirs[path.Dir(filepath.ToSlash(p.File))] {
			p.App = true
		}
	}
}

// addInternalParents turns the Maven <parent> references of the scan into
// internal dependencies when the parent is published by a manifest of the same
// scan (and is not the module itself).
func addInternalParents(r *Report) {
	if len(r.parents) == 0 {
		return
	}
	published := map[string]string{}
	for _, p := range r.Publishes {
		if p.Ecosystem == "maven" {
			published[p.Name] = p.File
		}
	}
	for _, d := range r.parents {
		if file, ok := published[d.Name]; ok && file != d.File {
			r.Depends = append(r.Depends, d)
		}
	}
	r.parents = nil
}

var (
	mavenMainRe       = regexp.MustCompile(`@SpringBootApplication\b|SpringApplication\s*\.\s*run\s*\(|runApplication\s*<`)
	mavenMainMaxFiles = 4000
)

// markMavenAppsByMain: a Maven module whose own sources start a Spring Boot
// application (@SpringBootApplication, SpringApplication.run, Kotlin
// runApplication) is a deployable application, whatever its starters are
// called. Starter names change between Spring Boot generations (-web became
// -webmvc) and server roles hide behind cloud artifacts (config server,
// Eureka server), so the dependency list alone misses real applications.
// The walk stays inside the module directory, skips the directories of nested
// modules (their own manifests are judged on their own sources) and reads at
// most mavenMainMaxFiles source files per module.
func markMavenAppsByMain(root string, r *Report) {
	manifestDirs := map[string]bool{}
	for _, p := range r.Publishes {
		if p.Ecosystem == "maven" && base(p.File) == "pom.xml" {
			manifestDirs[path.Dir(filepath.ToSlash(p.File))] = true
		}
	}
	for i := range r.Publishes {
		p := &r.Publishes[i]
		if p.App || p.Ecosystem != "maven" || base(p.File) != "pom.xml" {
			continue
		}
		dir := path.Dir(filepath.ToSlash(p.File))
		if hasSpringBootMain(root, dir, manifestDirs) {
			p.App = true
		}
	}
}

func hasSpringBootMain(root, dir string, manifestDirs map[string]bool) bool {
	start := joinRoot(root, path.Join(dir, "src", "main"))
	found, seen := false, 0
	_ = filepath.WalkDir(start, func(p string, d os.DirEntry, err error) error {
		if found {
			return filepath.SkipAll
		}
		if err != nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			if rel, e := filepath.Rel(root, p); e == nil && manifestDirs[filepath.ToSlash(rel)] {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := strings.ToLower(filepath.Ext(p)); ext != ".java" && ext != ".kt" {
			return nil
		}
		if seen++; seen > mavenMainMaxFiles {
			return filepath.SkipAll
		}
		// A comment or a javadoc that names the annotation does not start an application.
		if body, e := osReadFile(p); e == nil && mavenMainRe.Match(srccomment.Strip(p, body)) {
			found = true
		}
		return nil
	})
	return found
}

// nameRootGemfile gives the service of a root Gemfile the name of the
// repository, or drops it when the repository has no name here.
func nameRootGemfile(out *Report, repo string) {
	kept := out.Publishes[:0]
	for _, p := range out.Publishes {
		if p.Name == rootGemfileName {
			if repo == "" {
				continue
			}
			p.Name = Normalize("gem", repo)
		}
		kept = append(kept, p)
	}
	out.Publishes = kept
}

// nameGoServices is the one naming rule of Go services: the last segment of the
// module path (ServiceName), and, when two services would share it, the
// shortest suffix of the module path that tells them apart.
func nameGoServices(out *Report) {
	byName := map[string][]int{}
	for i, p := range out.Publishes {
		if p.Ecosystem == "go" && p.DeclaresService() {
			p.Service = ""
			out.Publishes[i].Service = ""
			byName[p.ServiceName()] = append(byName[p.ServiceName()], i)
		}
	}
	for _, idx := range byName {
		if len(idx) < 2 {
			continue
		}
		segs := make([][]string, len(idx))
		maxLen := 0
		for k, i := range idx {
			segs[k] = goModuleSegments(out.Publishes[i].Name)
			if len(segs[k]) > maxLen {
				maxLen = len(segs[k])
			}
		}
		for n := 2; n <= maxLen; n++ {
			seen, unique := map[string]bool{}, true
			for _, sg := range segs {
				s := lastSegments(sg, n)
				if seen[s] {
					unique = false
				}
				seen[s] = true
			}
			if unique || n == maxLen {
				for k, i := range idx {
					out.Publishes[i].Service = lastSegments(segs[k], n)
				}
				break
			}
		}
	}
}

// goModuleSegments splits a module path, dropping a major-version suffix.
func goModuleSegments(mod string) []string {
	parts := strings.Split(strings.Trim(mod, "/"), "/")
	for len(parts) > 1 && len(parts[len(parts)-1]) > 1 && parts[len(parts)-1][0] == 'v' && allDigits(parts[len(parts)-1][1:]) {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func lastSegments(parts []string, n int) string {
	if n > len(parts) {
		n = len(parts)
	}
	return strings.Join(parts[len(parts)-n:], "/")
}
