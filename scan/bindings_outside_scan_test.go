package scan

import (
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

const outsideCompose = "services:\n  rates:\n    image: ghcr.io/acme/acme-rates:1\n  sync:\n    image: ghcr.io/acme/acme-sync:1\n    environment:\n      RATES_URL: http://rates:8080\n"

func activeBindings(t *testing.T, s *store.Store) []string {
	t.Helper()
	edges, err := s.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range edges {
		if e.Active {
			out = append(out, e.EdgeKey+" "+e.Metadata)
		}
	}
	return out
}

// Deploy documents under a path outside the scan (a build output, editor history) state no
// binding: a full scan that stated them would see every refresh retire them again (item 26).
func TestBindingsOfDeployDocumentsOutsideTheScanAreNotStated(t *testing.T) {
	for _, dir := range []string{"svc/target/classes", "svc/build", "svc/.history", "svc/dist", "web/node_modules/x"} {
		got := bindingsOf(t, map[string]string{dir + "/docker-compose.yml": outsideCompose})
		if len(got) != 0 {
			t.Errorf("%s: %v", dir, got)
		}
	}
	got := bindingsOf(t, map[string]string{"svc/docker-compose.yml": outsideCompose})
	if len(got) != 1 {
		t.Errorf("an in-scope compose file states %v", got)
	}
}

// A repository whose build output holds a compose file: full scan, refresh and full scan
// agree, and the second scan retires nothing (item 26).
func TestBindingsOutsideTheScanDoNotFlipBetweenFullScanAndRefresh(t *testing.T) {
	files := fiveFiles()
	files["svc/docker-compose.yml"] = outsideCompose
	files["svc/target/classes/docker-compose.yml"] = strings.ReplaceAll(outsideCompose, "acme-rates", "acme-ghost")
	files["svc/build/docker-compose.yml"] = strings.ReplaceAll(outsideCompose, "acme-rates", "acme-phantom")
	e := newScanRepoT(t, files, true)
	b := &answerBackend{}
	rep, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	first := activeBindings(t, e.s)
	for _, k := range first {
		if strings.Contains(k, "ghost") || strings.Contains(k, "phantom") {
			t.Errorf("a binding of a document outside the scan was stated: %s", k)
		}
	}
	if len(first) == 0 {
		t.Fatalf("the in-scope compose file states no binding: %+v", rep)
	}
	head := gitT(t, e.root, "rev-parse", "HEAD")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	if _, _, _, err := env.VerifyPhase(e.g, "d", head, head, true); err != nil {
		t.Fatal(err)
	}
	if _, err := env.StructuralPhase(e.g, "d", head, -1, true); err != nil {
		t.Fatal(err)
	}
	if after := activeBindings(t, e.s); strings.Join(after, "\n") != strings.Join(first, "\n") {
		t.Errorf("the refresh moved the bindings:\n before %v\n after  %v", first, after)
	}
	rep2, err := FullScan(context.Background(), e.g, fullOpts(e, b))
	if err != nil {
		t.Fatal(err)
	}
	if again := activeBindings(t, e.s); strings.Join(again, "\n") != strings.Join(first, "\n") {
		t.Errorf("the second full scan moved the bindings:\n before %v\n after  %v", first, again)
	}
	if r := rep2.Domains[0].Retired; r != 0 {
		t.Errorf("an unchanged repository retired %d on the second full scan", r)
	}
}

// A configuration file at a path outside the scan states no host either.
func TestConfigHostsOfFilesOutsideTheScanAreNotRead(t *testing.T) {
	read := func(p string) int {
		root := t.TempDir()
		writeT(t, root, p, `{"Services":{"Rates":{"BaseUrl":"http://rates.internal:8080"}}}`)
		tab, _ := ReadConfigHosts(root, []string{p})
		return len(tab.Entries) + len(tab.EnvDocs)
	}
	if read("svc/appsettings.json") == 0 {
		t.Fatal("an in-scope configuration file yields no entry")
	}
	for _, p := range []string{"svc/build/appsettings.json", "svc/target/classes/appsettings.json", "svc/.history/appsettings_1.json"} {
		if n := read(p); n != 0 {
			t.Errorf("%s yields %d entries", p, n)
		}
	}
}
