package deps

import (
	"os"
	"path/filepath"
	"testing"
)

func imageUnitsOf(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	var names []string
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, p)
	}
	var manifests []string
	for _, n := range names {
		if IsManifest(n) {
			manifests = append(manifests, n)
		}
	}
	r, err := ScanWithOptions(dir, manifests, Options{RepoName: "edge-gw", AllFiles: names})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range r.Publishes {
		if p.ImageOnly {
			out = append(out, p.Name+" "+p.File)
		}
	}
	return out
}

func TestImageOnlyUnits(t *testing.T) {
	got := imageUnitsOf(t, map[string]string{
		"Dockerfile":           "FROM proxy:1\nCOPY conf/proxy.conf /etc/proxy.conf\n",
		"conf/proxy.conf":      "x",
		"requirements-dev.txt": "pytest\n",
	})
	if len(got) != 1 || got[0] != "edge-gw Dockerfile" {
		t.Errorf("root image-only unit: %v", got)
	}
	if got := imageUnitsOf(t, map[string]string{
		"Dockerfile":   "FROM node\nCOPY package.json .\n",
		"package.json": `{"name":"app","scripts":{"start":"node x"}}`,
	}); len(got) != 0 {
		t.Errorf("a Dockerfile above a package manifest declares nothing: %v", got)
	}
	if got := imageUnitsOf(t, map[string]string{
		"deploy/Dockerfile": "FROM node\nCOPY apps/web/ /app/\n",
		"apps/web/index.js": "x",
	}); len(got) != 0 {
		t.Errorf("a Dockerfile whose context is elsewhere declares nothing: %v", got)
	}
	if got := imageUnitsOf(t, map[string]string{
		"gw/Dockerfile": "FROM envoy\nCOPY --from=build /out/envoy.yaml /etc/envoy.yaml\n",
	}); len(got) != 0 {
		t.Errorf("a COPY from a build stage is no own file: %v", got)
	}
	if got := imageUnitsOf(t, map[string]string{
		"docker/grafana/Dockerfile":  "FROM grafana\nADD ./grafana.ini /etc/grafana.ini\n",
		"docker/grafana/grafana.ini": "x",
		"svc/package.json":           `{"name":"svc","scripts":{"start":"node x"}}`,
	}); len(got) != 0 {
		t.Errorf("an image beside the packages of the repository is no unit: %v", got)
	}
	if got := imageUnitsOf(t, map[string]string{
		"gw/Dockerfile": "FROM envoy\nCOPY envoy.yaml /etc/envoy.yaml\n",
		"gw/envoy.yaml": "x",
	}); len(got) != 1 || got[0] != "gw gw/Dockerfile" {
		t.Errorf("a nested image-only unit is named after its directory: %v", got)
	}
}

// Every Dockerfile of a repository without packages is a unit, not only the first; a second
// Dockerfile of one directory is the same unit.
func TestImageOnlyUnitsEveryDockerfile(t *testing.T) {
	got := imageUnitsOf(t, map[string]string{
		"gateway/Dockerfile":     "FROM gw:1\nCOPY gateway.conf /etc/gw.conf\n",
		"gateway/gateway.conf":   "x",
		"gateway/Dockerfile.dev": "FROM gw:1\nCOPY gateway.conf /etc/gw.conf\n",
		"proxy/Dockerfile":       "FROM px:1\nCOPY proxy.conf /etc/px.conf\n",
		"proxy/proxy.conf":       "x",
	})
	want := []string{"gateway gateway/Dockerfile", "proxy proxy/Dockerfile"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("units = %v, want %v", got, want)
	}
}
