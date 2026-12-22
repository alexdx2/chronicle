package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/store"
)

// A backlog target the structural extractor does not read (a stylesheet, a
// .mjs script) is not owed: its coverage row, reading and hash go and the run
// can end complete (item 25).
func TestStructuralBacklogDropsTargetsTheExtractorDoesNotSupport(t *testing.T) {
	g, s, f := srSetup(t)
	unsupported := []string{"web/button.module.css", "web/card.module.css", "scripts/seed-orders.mjs"}
	for _, p := range unsupported {
		f.content[p] = "x\n"
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: p,
			ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
			t.Fatal(err)
		}
	}
	// The script's bytes never arrive (a dangling symlink, a submodule path): reading it first made it an
	// "unread" file that stayed owed forever, though the extractor would not have read it anyway.
	f.fail["scripts/seed-orders.mjs"] = true
	// enough real files to fill the batch before the unsupported ones are reached
	in := srInput(f, "head-1")
	in.BacklogBatch = 1
	for _, p := range []string{srController, srService} {
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: srDomain, FilePath: p,
			ExtractorID: structural.ExtractorID, ExtractorVersion: "0", Status: "extracted", BlobSHA: "b"}); err != nil {
			t.Fatal(err)
		}
	}
	var res *StructuralResult
	for i := 0; i < 5; i++ {
		res = srRun(t, g, in)
		if len(res.Unread) != 0 {
			t.Fatalf("an unsupported file was read as owed: %+v", res)
		}
		if res.Complete {
			break
		}
	}
	if !res.Complete || res.Backlog != 0 {
		t.Fatalf("an unsupported file is still owed: %+v", res)
	}
	if n, _ := s.CountStructuralHashesNotOnPack(srDomain, rules.PackVersion); n != 0 {
		t.Errorf("backlog = %d", n)
	}
	rows, _ := s.ListCoverage(srDomain)
	for _, r := range rows {
		for _, p := range unsupported {
			if r.FilePath == p {
				t.Errorf("coverage row of %s stays", p)
			}
		}
	}
	got := map[string]bool{}
	for _, d := range g.Ledger().Rows() {
		if d.Code == CodeStructuralUnsupported {
			got[d.File] = true
		}
	}
	for _, p := range unsupported {
		if !got[p] {
			t.Errorf("no %s ledger row for %s", CodeStructuralUnsupported, p)
		}
	}
}

// The scope is per domain: a file the domain's scan scope excludes loses THAT
// domain's structural facts and its coverage row; another domain that includes the
// file keeps its own (item 24).
func TestStructuralBacklogScopeIsPerDomain(t *testing.T) {
	g, s, f := srSetup(t)
	const other = "otherapp"
	if _, err := s.CreateRevision(other, "", "base-sha-2", "manual", "full", "{}"); err != nil {
		t.Fatal(err)
	}
	srOldPackRows(t, g, s, f, "head-1", srController, srControllerTwoRoutes)
	// the other domain states the same file
	revB, err := g.structuralRevisionAt(other, "head-1")
	if err != nil {
		t.Fatal(err)
	}
	r := structural.ExtractFile(srController, []byte(srControllerTwoRoutes), []string{"nestjs"})
	if _, err := s.SaveStructuralExtraction(revB, other, srController, "extracted", r.FromType, r.FactsJSON, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveExtractionsWithOptions(other, revB, ResolveOptions{
		Deterministic: true, ExtractorID: structural.ExtractorID, ExtractorVersion: "1",
		ExtractionRole: store.StructuralExtractionRole, DerivedPasses: &structuralDerivedPasses,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertCoverage(store.CoverageRow{DomainKey: other, FilePath: srController,
		ExtractorID: structural.ExtractorID, ExtractorVersion: "1", Status: "extracted", BlobSHA: "b"}); err != nil {
		t.Fatal(err)
	}
	otherEdge := "code:controller:" + other + ":src/billing-controller->contract:endpoint:" + other + ":get:/billing/invoices:EXPOSES_ENDPOINT"
	if e, err := s.GetEdgeByKey(otherEdge); err != nil || !e.Active {
		t.Fatalf("the other domain's seed edge: %+v, %v", e, err)
	}

	in := srInput(f, "head-1")
	in.InScope = func(p string) bool { return p != srController } // this domain's scope excludes the controller
	res := srRun(t, g, in)
	if !res.Complete || res.Backlog != 0 || res.Processed != 0 {
		t.Fatalf("the excluded file was read: %+v", res)
	}
	if e := srEdge(t, s, srGetEdge); e.Active {
		t.Errorf("the excluding domain still states %s", srGetEdge)
	}
	if e, _ := s.GetEdgeByKey(otherEdge); e == nil || !e.Active {
		t.Errorf("the including domain lost its fact: %+v", e)
	}
	if rows, _ := s.ListCoverage(srDomain); len(rows) != 0 {
		t.Errorf("coverage of the excluding domain stays: %+v", rows)
	}
	if rows, _ := s.ListCoverage(other); len(rows) != 1 {
		t.Errorf("coverage of the including domain changed: %+v", rows)
	}
	logged := false
	for _, d := range g.Ledger().Rows() {
		if d.Code == CodeStructuralOutOfScope && d.File == srController {
			logged = true
		}
	}
	if !logged {
		t.Errorf("no %s ledger row", CodeStructuralOutOfScope)
	}
}

func srActiveKeys(t *testing.T, s *store.Store) map[string]bool {
	t.Helper()
	nodes, err := s.ListNodes(store.NodeFilter{Domain: srDomain, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, n := range nodes {
		out[n.NodeKey] = true
	}
	return out
}

// A restored graph holds the controller's endpoints as referenced entities the structural phase created, each
// with a creation row anchored to the controller's file. A change that deletes the controller retires the
// endpoints and their use cases with it; a controller still present keeps them (item 35).
func TestStructuralRefreshRetiresReferencedEntitiesOfADeletedController(t *testing.T) {
	for _, deleted := range []bool{true, false} {
		g, s, f := srSetup(t)
		srOldPackRows(t, g, s, f, "head-1", srController, srControllerTwoRoutes)
		// the derivations a full scan ran (the flow of each endpoint)
		revID, _ := g.structuralRevisionAt(srDomain, "head-1")
		if _, err := g.ResolveExtractionsWithOptions(srDomain, revID, ResolveOptions{Deterministic: true, ExtractorID: structural.ExtractorID,
			ExtractorVersion: "1", ExtractionRole: store.StructuralExtractionRole}); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{srGetEndpoint, srPostEndpoint, "flow:use_case:" + srDomain + ":get:/billing/invoices"} {
			if !srActiveKeys(t, s)[k] {
				t.Fatalf("seed: %s is not active", k)
			}
		}
		in := srInput(f, "head-1")
		if deleted {
			delete(f.content, srController)
			in.Deleted = []string{srController}
		}
		srRun(t, g, in)
		active := srActiveKeys(t, s)
		for _, k := range []string{srControllerNode, srGetEndpoint, srPostEndpoint,
			"flow:use_case:" + srDomain + ":get:/billing/invoices", "flow:use_case:" + srDomain + ":post:/billing/invoices"} {
			if active[k] == deleted {
				t.Errorf("deleted=%t: %s active = %t", deleted, k, active[k])
			}
		}
		if deleted && len(ledgerRowsOf(g, CodeOrphanReferenced)) == 0 {
			t.Errorf("no %s ledger row", CodeOrphanReferenced)
		}
	}
}
