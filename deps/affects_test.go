package deps

import "testing"

func TestAffects(t *testing.T) {
	for p, want := range map[string]bool{
		"package.json":                  true,
		"packages/brand/package.json":   true,
		"go.mod":                        true,
		"services/api/pom.xml":          true,
		"Directory.Packages.props":      true,
		"pnpm-workspace.yaml":           true,
		"lerna.json":                    true,
		"go.work":                       true,
		"settings.gradle.kts":           true,
		"app/App.sln":                   true,
		"deploy/Dockerfile":             true,
		"deploy/Dockerfile.prod":        true,
		"deploy/api.dockerfile":         true,
		"src/index.ts":                  false,
		"README.md":                     false,
		"package-lock.json":             false,
		"src/package.json.ts":           false,
		"docs/dockerfile-notes.md":      false,
		".depbot/chronicle.domain.yaml": false,
	} {
		if got := Affects(p); got != want {
			t.Errorf("Affects(%q) = %v, want %v", p, got, want)
		}
	}
}
