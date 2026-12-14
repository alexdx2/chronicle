package deps

import "strings"

// unitListFiles are the files besides manifests that list a workspace's units
// (workspace*.go): a change to one changes the report.
var unitListFiles = map[string]bool{
	"pnpm-workspace.yaml": true,
	"lerna.json":          true,
	"go.work":             true,
	"settings.gradle":     true,
	"settings.gradle.kts": true,
}

// Affects reports whether a change to the file at p can change what
// ScanWithOptions reports: a manifest, a file that lists a workspace's units
// (pnpm-workspace.yaml, lerna.json, go.work, settings.gradle, a .NET solution)
// or a Dockerfile (an image unit, an application). A source file only decides
// whether a Go or Maven module is an application (it has a main function); it
// is not listed, so a commit that only adds a main function is seen by the
// next pass over every manifest.
func Affects(p string) bool {
	if IsManifest(p) {
		return true
	}
	b := strings.ToLower(base(p))
	if unitListFiles[b] || strings.HasSuffix(b, ".sln") || strings.HasSuffix(b, ".slnx") {
		return true
	}
	return b == "dockerfile" || strings.HasPrefix(b, "dockerfile.") || strings.HasSuffix(b, ".dockerfile")
}
