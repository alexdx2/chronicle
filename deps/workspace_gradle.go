package deps

import (
	"path"
	"regexp"
	"strings"
)

// Gradle multi-project: settings.gradle(.kts) lists the subprojects with
// include(":libs:fleet-model", ...). A subproject is a unit when it has a
// build script; its name is the last segment of its project path, or the whole
// path (slash-joined) when two subprojects share that segment. A project
// dependency, implementation(project(":libs:fleet-model")), is an internal
// dependency on the unit with that path.

var (
	gradleQuotedRe   = regexp.MustCompile(`["']([^"']+)["']`)
	gradleProjectRe  = regexp.MustCompile(`(\w+)\s*\(?\s*project\(\s*(?:path\s*[:=]\s*)?["'](:?[^"']+)["']`)
	gradleAppRe      = regexp.MustCompile(`org\.springframework\.boot|\bid\s*\(?\s*["']application["']|^\s*application\b|\bmainClass\b|bootJar|io\.ktor\.plugin|io\.quarkus|io\.micronaut\.application`)
	gradleLibraryRe  = regexp.MustCompile("java-library|`java-library`|kotlin-library|`maven-publish`")
	gradleSettings   = []string{"settings.gradle.kts", "settings.gradle"}
	gradleBuildFiles = []string{"build.gradle.kts", "build.gradle"}
)

type gradleUnit struct {
	file string // build script
	name string
	path string // project path without the leading colon: "libs:fleet-model"
}

func gradleWorkspaces(c *wsContext) {
	for _, dir := range c.dirs {
		settingsFile := ""
		var body []byte
		for _, s := range gradleSettings {
			rel := path.Join(dir, s)
			if b, ok := c.read(rel); ok {
				settingsFile, body = rel, b
				break
			}
		}
		if settingsFile == "" {
			continue
		}
		units := map[string]gradleUnit{} // project path -> unit
		type member struct {
			inc   gradleInclude
			build string
		}
		var members []member
		segCount := map[string]int{}
		for _, inc := range gradleIncludes(body) {
			projDir := path.Join(dir, strings.ReplaceAll(inc.path, ":", "/"))
			build := c.manifestOf(projDir, gradleBuildFiles...)
			if build == "" {
				continue // a grouping directory: no build script, no unit
			}
			members = append(members, member{inc, build})
			segCount[gradleLastSegment(inc.path)]++
		}
		for _, m := range members {
			inc, build := m.inc, m.build
			name := gradleLastSegment(inc.path)
			if segCount[name] > 1 {
				name = strings.ReplaceAll(inc.path, ":", "/") // two projects share the last segment: the project path tells them apart
			}
			bodyB, _ := c.read(build)
			ln, text := firstLine(bodyB)
			synth := &Package{Name: name, Ecosystem: "maven", File: build, Line: ln, Text: text}
			i := c.markUnit("maven", build, synth)
			if i < 0 {
				continue
			}
			p := &c.out.Publishes[i]
			if p.Name != name && segCount[gradleLastSegment(inc.path)] > 1 {
				p.Service = name // the build script names its own package; the service still needs a unique name
			}
			if !p.App && gradleAppRe.Match(bodyB) && !gradleLibraryRe.Match(bodyB) {
				p.App = true
			}
			markAppByFramework(p, c.out.Depends)
			if p.App {
				p.Kind = "app"
			} else {
				p.Kind = "library"
			}
			units[inc.path] = gradleUnit{file: build, name: p.Name, path: inc.path}
		}
		for _, u := range units {
			c.gradleProjectDeps(u, units)
		}
	}
}

// gradleLastSegment is the project's own name: the last segment of its path.
func gradleLastSegment(projectPath string) string {
	return projectPath[strings.LastIndex(projectPath, ":")+1:]
}

type gradleInclude struct {
	path string
	line int
}

// gradleIncludes reads the project paths of the include(...) statements of a
// settings script, with the line each is written on. A statement may span
// lines; includeFlat and includeBuild are not subprojects.
func gradleIncludes(body []byte) []gradleInclude {
	var out []gradleInclude
	inInclude, depth := false, 0
	for i, raw := range strings.Split(string(body), "\n") {
		line := raw
		if j := strings.Index(line, "//"); j >= 0 {
			line = line[:j]
		}
		t := strings.TrimSpace(line)
		if !inInclude {
			if !strings.HasPrefix(t, "include") || strings.HasPrefix(t, "includeBuild") || strings.HasPrefix(t, "includeFlat") {
				continue
			}
			rest := strings.TrimPrefix(t, "include")
			if rest != "" && rest[0] != '(' && rest[0] != ' ' && rest[0] != '\t' {
				continue
			}
			inInclude, depth = true, 0
		}
		for _, m := range gradleQuotedRe.FindAllStringSubmatch(line, -1) {
			p := strings.Trim(strings.TrimSpace(m[1]), ":")
			if p != "" {
				out = append(out, gradleInclude{path: p, line: i + 1})
			}
		}
		depth += strings.Count(line, "(") - strings.Count(line, ")")
		if depth <= 0 && !strings.HasSuffix(strings.TrimSpace(line), ",") {
			inInclude = false // a trailing comma continues the argument list
		}
	}
	return out
}

// gradleProjectDeps adds the internal dependencies of one unit: every
// project(":path") of a non-test configuration that names another unit.
func (c *wsContext) gradleProjectDeps(u gradleUnit, units map[string]gradleUnit) {
	body, ok := c.read(u.file)
	if !ok {
		return
	}
	for i, line := range strings.Split(string(body), "\n") {
		for _, m := range gradleProjectRe.FindAllStringSubmatch(line, -1) {
			conf := m[1]
			if strings.HasPrefix(strings.ToLower(conf), "test") || conf == "kapt" || conf == "annotationProcessor" {
				continue
			}
			target, ok := units[strings.TrimPrefix(m[2], ":")]
			if !ok || target.file == u.file {
				continue
			}
			c.internalDep(Dependency{
				Name: target.name, Section: conf, Ecosystem: "maven", File: u.file, Line: i + 1,
				Text: strings.TrimSpace(m[0]),
			}, func(Dependency) bool { return false })
		}
	}
}
