package scan

import (
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

const sweepScopeManifest = `domains:
  d:
    scan:
      include: ["src/**", "marketing/**"]
      exclude: ["**/__tests__/**", "marketing/**", "**/*.module.css", "scripts/dev/**"]
tech: [nestjs]
`

const (
	sweepCtrlSrc = `@Controller('parcels')
export class ParcelController {
  @Get('list')
  list() { return []; }
}
`
	sweepSpecSrc = `import { ParcelController } from '../parcel.controller';

@Injectable()
export class ParcelFixture {
  constructor(private readonly parcels: ParcelController) {}
  make() { return this.parcels.list(); }
}
`
	sweepMarketingSrc = `@Controller('promo')
export class PromoController {
  @Get('banner')
  banner() { return 1; }
}
`
	sweepOldSrc = `@Injectable()
export class OldService {
  run() { return 1; }
}
`
)

// seedOldPack states a file's facts the way an earlier pack did (version "1"),
// the state a graph restore leaves: structural rows and a coverage row, no
// content record.
func seedOldPack(t *testing.T, g *graph.Graph, s *store.Store, rev int64, file, source string) {
	t.Helper()
	r := structural.ExtractFile(file, []byte(source), []string{"nestjs"})
	if _, err := s.SaveStructuralExtraction(rev, "d", file, "extracted", r.FromType, r.FactsJSON, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "d", FilePath: file,
		ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
		t.Fatal(err)
	}
}

// A restored graph holds old-pack facts of files the domain's scope excludes. One
// refresh --sweep retires them (edges, nodes, coverage, ledger rows), re-reads the
// in-scope old-pack files and ends complete with no backlog; a second run changes
// nothing (item 24).
func TestSweepRetiresStructuralFactsOfFilesTheDomainScopeExcludes(t *testing.T) {
	files := map[string]string{
		"src/parcel.controller.ts":             sweepCtrlSrc,
		"src/__tests__/parcel.fixture.spec.ts": sweepSpecSrc,
		"src/old.service.ts":                   sweepOldSrc,
		"marketing/promo.controller.ts":        sweepMarketingSrc,
		".depbot/chronicle.domain.yaml":        sweepScopeManifest,
	}
	root, head := newCodeRepoT(t, files)
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	s, err := store.Open(filepath.Join(root, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	g := newGraphT(t, s)
	env := Env{RepoDir: root, ManifestPath: filepath.Join(root, ".depbot", "chronicle.domain.yaml")}

	rev, err := s.CreateRevision("d", "", head, "ci_pipeline", "incremental", `{"kind":"restore"}`)
	if err != nil {
		t.Fatal(err)
	}
	for p, src := range files {
		if p == ".depbot/chronicle.domain.yaml" {
			continue
		}
		seedOldPack(t, g, s, rev, p, src)
	}
	if _, err := g.ResolveExtractionsWithOptions("d", rev, graph.ResolveOptions{
		Deterministic: true, ExtractorID: structural.ExtractorID, ExtractorVersion: "1",
		ExtractionRole: store.StructuralExtractionRole,
	}); err != nil {
		t.Fatal(err)
	}
	active := func() map[string]bool {
		edges, err := s.ListEdges(store.EdgeFilter{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, e := range edges {
			if e.Active {
				out[e.EdgeKey] = true
			}
		}
		return out
	}
	before := active()
	if len(before) == 0 {
		t.Fatal("the seed produced no active edge")
	}
	var excludedEdges []string
	importEdge := ""
	for k := range before {
		if containsAny(k, "promo-controller", "parcel-fixture") {
			excludedEdges = append(excludedEdges, k)
		}
		if containsAny(k, "parcel-fixture") && containsAny(k, "parcel-controller") {
			importEdge = k
		}
	}
	if importEdge == "" {
		t.Fatalf("the excluded test file's edge to the controller is not in the seed: %v", before)
	}

	sweep := func() *graph.StructuralResult {
		t.Helper()
		if _, _, _, err := env.VerifyPhase(g, "d", head, head, true); err != nil {
			t.Fatal(err)
		}
		res, err := env.StructuralPhase(g, "d", head, -1, true)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := sweep()
	if res == nil || !res.Complete || res.Backlog != 0 {
		t.Fatalf("the sweep did not end complete: %+v", res)
	}
	after := active()
	for _, k := range excludedEdges {
		if after[k] {
			t.Errorf("edge %s of an excluded file is still active", k)
		}
	}
	if !after["code:controller:d:src/parcel-controller->contract:endpoint:d:get:/parcels/list:EXPOSES_ENDPOINT"] {
		t.Errorf("the in-scope controller's route did not survive: %v", after)
	}
	cov, _ := s.ListCoverage("d")
	for _, c := range cov {
		if c.ExtractorID != structural.ExtractorID {
			continue
		}
		if c.FilePath == "src/__tests__/parcel.fixture.spec.ts" || c.FilePath == "marketing/promo.controller.ts" {
			t.Errorf("coverage row of the excluded %s stays", c.FilePath)
		}
		if c.ExtractorVersion != rules.PackVersion {
			t.Errorf("coverage of %s is on pack %s", c.FilePath, c.ExtractorVersion)
		}
	}
	gone := map[string]bool{}
	for _, d := range g.Ledger().Rows() {
		if d.Code == graph.CodeStructuralOutOfScope {
			gone[d.File] = true
		}
	}
	for _, p := range []string{"src/__tests__/parcel.fixture.spec.ts", "marketing/promo.controller.ts"} {
		if !gone[p] {
			t.Errorf("no %s ledger row for %s", graph.CodeStructuralOutOfScope, p)
		}
	}

	// a second run changes nothing
	snapshot := after
	res2 := sweep()
	if res2 != nil && (!res2.Complete || res2.Backlog != 0 || res2.Superseded != 0 || res2.Processed != 0) {
		t.Errorf("second sweep: %+v", res2)
	}
	again := active()
	if len(again) != len(snapshot) {
		t.Errorf("second sweep changed the active edges: %d -> %d", len(snapshot), len(again))
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}
