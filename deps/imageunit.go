package deps

import (
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Image-only units (spec W7 B6). A directory whose only manifest is a Dockerfile that builds
// files of its own directory (COPY/ADD of a path the directory holds), with no package manifest
// at or below it, in a repository none of whose directories holds a package manifest, is a unit: a gateway or a proxy image is the whole repository, there is no
// package.json to say so. The unit is named after the directory (the repository, at the root).
// A Dockerfile whose context is somewhere else (its COPY paths are not below it) or that sits
// above a package manifest is a deployment of something else and declares nothing.

// ImageEcosystem is the ecosystem of an image-only unit's package.
const ImageEcosystem = "image"

func addImageUnits(root string, opts Options, r *Report) {
	if len(opts.AllFiles) == 0 {
		return
	}
	tracked := map[string]bool{}
	for _, f := range opts.AllFiles {
		tracked[filepath.ToSlash(f)] = true
	}
	// a repository that has package units has its images beside them: those Dockerfiles
	// deploy or support the packages (a grafana image under docker/), they are no units.
	// Decided once, before any image unit exists: the images of a repository without
	// packages are all units.
	if hasPackageUnit(r) {
		return
	}
	files := make([]string, 0, len(opts.AllFiles))
	for _, f := range opts.AllFiles {
		files = append(files, filepath.ToSlash(f))
	}
	sort.Strings(files)
	unitOf := map[string]bool{} // directories that already have an image unit (Dockerfile and Dockerfile.dev: one unit)
	for _, f := range files {
		b := strings.ToLower(path.Base(f))
		if b != "dockerfile" && !strings.HasPrefix(b, "dockerfile.") && !strings.HasSuffix(b, ".dockerfile") {
			continue
		}
		dir := path.Dir(f)
		if unitOf[dir] {
			continue
		}
		body, err := osReadFile(joinRoot(root, f))
		if err != nil {
			continue
		}
		line, text, ok := copiesOwnFiles(string(body), dir, tracked)
		if !ok {
			continue
		}
		name := path.Base(dir)
		if dir == "." {
			name = opts.RepoName
		}
		if name == "" || name == "." {
			continue
		}
		unitOf[dir] = true
		r.Publishes = append(r.Publishes, Package{Name: name, Ecosystem: ImageEcosystem, File: f, Line: line, Text: text, App: true, ImageOnly: true})
	}
}

// hasPackageUnit: the report holds a package manifest unit (an image-only unit is no package).
func hasPackageUnit(r *Report) bool {
	for _, p := range r.Publishes {
		if !p.ImageOnly {
			return true
		}
	}
	return false
}

// copiesOwnFiles reads the Dockerfile: the first COPY/ADD line with a source that is a file or a
// directory of the Dockerfile's own directory (not a build stage, not a URL, not the whole context).
func copiesOwnFiles(body, dir string, tracked map[string]bool) (line int, text string, ok bool) {
	for i, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(l, "\r"))
		up := strings.ToUpper(t)
		if !strings.HasPrefix(up, "COPY ") && !strings.HasPrefix(up, "ADD ") {
			continue
		}
		var args []string
		for _, w := range strings.Fields(t)[1:] {
			if strings.HasPrefix(w, "--") {
				if strings.HasPrefix(w, "--from") {
					args = nil
					break
				}
				continue
			}
			args = append(args, w)
		}
		if len(args) < 2 {
			continue
		}
		for _, src := range args[:len(args)-1] {
			src = strings.Trim(src, `"'[],`)
			if src == "" || src == "." || src == "./" || strings.Contains(src, "://") || strings.HasPrefix(src, "/") || strings.Contains(src, "$") {
				continue
			}
			rel := path.Clean(path.Join(dir, strings.TrimSuffix(src, "/")))
			if tracked[rel] || anyUnder(tracked, rel+"/") {
				return i + 1, t, true
			}
		}
	}
	return 0, "", false
}

func anyUnder(tracked map[string]bool, prefix string) bool {
	for f := range tracked {
		if strings.HasPrefix(f, prefix) {
			return true
		}
	}
	return false
}
