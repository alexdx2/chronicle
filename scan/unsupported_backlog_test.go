package scan

import (
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// Old-pack coverage rows of file types the structural extractor does not read
// (stylesheets, a .mjs script) are not owed: the run drops them and ends complete
// (item 25), whether it is a sweep or the plain backlog drain.
func TestStructuralPhaseDoesNotOweUnsupportedBacklogFiles(t *testing.T) {
	for _, sweep := range []bool{true, false} {
		files := map[string]string{
			"src/parcel.controller.ts":      sweepCtrlSrc,
			"web/a.module.css":              ".a{}\n",
			"web/b.module.css":              ".b{}\n",
			"scripts/seed-parcels.mjs":      "export const seed = 1;\n",
			".depbot/chronicle.domain.yaml": "domains:\n  d:\n    scan:\n      include: [\"**\"]\ntech: [nestjs]\n",
		}
		root, head := newCodeRepoT(t, files)
		paths.SetProjectRoot(root)
		s, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
		if err != nil {
			t.Fatal(err)
		}
		g := newGraphT(t, s)
		env := Env{RepoDir: root, ManifestPath: filepath.Join(root, ".depbot", "chronicle.domain.yaml")}
		_, err = s.CreateRevision("d", "", head, "ci_pipeline", "incremental", `{"kind":"restore"}`)
		if err != nil {
			t.Fatal(err)
		}
		for p := range files {
			if p == ".depbot/chronicle.domain.yaml" {
				continue
			}
			if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "d", FilePath: p,
				ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
				t.Fatal(err)
			}
		}
		res, err := env.StructuralPhase(g, "d", head, -1, sweep)
		if err != nil {
			t.Fatal(err)
		}
		if res == nil || !res.Complete || res.Backlog != 0 {
			t.Errorf("sweep=%t: %+v", sweep, res)
		}
		cov, _ := s.ListCoverage("d")
		for _, c := range cov {
			if c.FilePath != "src/parcel.controller.ts" && c.ExtractorID == structural.ExtractorID {
				t.Errorf("sweep=%t: coverage row of %s stays", sweep, c.FilePath)
			}
		}
		unsupported := 0
		for _, d := range g.Ledger().Rows() {
			if d.Code == graph.CodeStructuralUnsupported {
				unsupported++
			}
		}
		if unsupported != 3 {
			t.Errorf("sweep=%t: %d unsupported ledger rows, want 3", sweep, unsupported)
		}
		s.Close()
		paths.SetProjectRoot("")
	}
}
