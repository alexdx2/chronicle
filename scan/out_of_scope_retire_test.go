package scan

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/store"
)

// activeEdgeKeys lists the active edges of the given types, with their keys sorted.
func activeEdgeKeys(t *testing.T, s *store.Store, types ...string) []string {
	t.Helper()
	var out []string
	for _, typ := range types {
		edges, err := s.ListEdges(store.EdgeFilter{EdgeType: typ})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			if e.Active {
				out = append(out, typ+" "+e.EdgeKey)
			}
		}
	}
	sort.Strings(out)
	return out
}

func sweepOnce(t *testing.T, e *scanEnv, env Env, domain string) (deleted int, pending []string) {
	t.Helper()
	head := gitT(t, e.root, "rev-parse", "HEAD")
	res, _, _, err := env.VerifyPhase(e.g, domain, head, head, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.StructuralPhase(e.g, domain, head, -1, true); err != nil {
		t.Fatal(err)
	}
	if res == nil {
		return 0, nil
	}
	return res.DeletedFiles, res.PendingSemantic
}

// A document the configuration readers read on purpose (.env, a compose file, appsettings.json, the root
// package.json) is not out of the scan for being outside the include: scan --full, refresh --sweep, scan --full,
// refresh --sweep keep CALLS_SERVICE and BINDS_ADDRESS standing (item 37a).
func TestSweepDoesNotRetireWhatTheConfigReadersReadOutsideTheInclude(t *testing.T) {
	files := fiveFiles()
	files["src/gateway.ts"] = "const rates = new RatesClient(process.env.RATES_URL ?? '');\nexport const g = rates;\n"
	files[".env"] = "RATES_URL=http://rates:8080\n"
	files["docker-compose.yml"] = outsideCompose
	files["appsettings.json"] = `{"Services":{"Rates":{"BaseUrl":"http://rates:8080"}}}`
	files["package.json"] = `{"name":"acme-gateway","dependencies":{"left-pad":"1.0.0"}}`
	e := newScanRepoT(t, files, true)
	b := &answerBackend{}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	types := []string{"CALLS_SERVICE", "BINDS_ADDRESS", "DEPENDS_ON"}
	first := activeEdgeKeys(t, e.s, types...)
	if !strings.Contains(strings.Join(first, "\n"), "BINDS_ADDRESS") {
		t.Fatalf("the full scan states no binding: %v", first)
	}
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	for round := 1; round <= 2; round++ {
		deleted, _ := sweepOnce(t, e, env, "d")
		if deleted != 0 {
			t.Errorf("round %d: the sweep lists %d files as deleted, want 0", round, deleted)
		}
		if got := activeEdgeKeys(t, e.s, types...); strings.Join(got, "\n") != strings.Join(first, "\n") {
			t.Errorf("round %d: the sweep moved the edges\n before %v\n after  %v", round, first, got)
		}
		if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
			t.Fatal(err)
		}
		if got := activeEdgeKeys(t, e.s, types...); strings.Join(got, "\n") != strings.Join(first, "\n") {
			t.Errorf("round %d: the full scan moved the edges\n before %v\n after  %v", round, first, got)
		}
	}
}

// domainFileEvidence counts the evidence rows of one file that stand on a domain's nodes or on edges leaving
// them, by status.
func domainFileEvidence(t *testing.T, s *store.Store, domain, file string) map[string]int {
	t.Helper()
	out := map[string]int{}
	count := func(rows []store.EvidenceRow) {
		for _, r := range rows {
			if r.FilePath == file && !strings.HasPrefix(r.ExtractorID, "chronicle:resolve:") {
				out[r.EvidenceStatus]++

			}
		}
	}
	nodes, err := s.ListNodes(store.NodeFilter{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		rows, err := s.ListEvidenceByNode(n.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		count(rows)
	}
	edges, err := s.ListEdges(store.EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range edges {
		if store.DomainFromNodeKey(e.FromNodeKey) != domain {
			continue
		}
		rows, err := s.ListEvidenceByEdge(e.EdgeID)
		if err != nil {
			t.Fatal(err)
		}
		count(rows)
	}
	return out
}

// Two domains scan shared/**; a then excludes it. a's sweep retires a's reading of the files and nothing of b's:
// the verify phase's deleted list is domain-agnostic, so a path in it would mark b's valid evidence on the
// existing file stale ("file not found") and no later scan would repair it (item 37b).
func TestSweepOfOneDomainLeavesAnotherDomainsEvidenceOnTheSharedFileValid(t *testing.T) {
	files := map[string]string{
		"shared/orders.ts":  "route('GET', '/orders', h)\n",
		"shared/billing.ts": "route('GET', '/billing', h)\n",
	}
	e := newScanRepoT(t, files, false)
	b := &answerBackend{answers: map[string]string{
		"shared/orders.ts":  ctrlAnswer("/orders"),
		"shared/billing.ts": ctrlAnswer("/billing"),
	}}
	// A multi-domain scan hands each file to one owner, so each domain is scanned alone, under a manifest
	// that names it, the way two repositories' scans would meet on one database.
	for _, d := range []string{"a", "b"} {
		writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  "+d+":\n    scan:\n      include: [\"shared/**\"]\ntech: [typescript]\n")
		if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"shared/orders.ts", "shared/billing.ts"} {
		if ev := domainFileEvidence(t, e.s, "b", f); ev["valid"]+ev["revalidated"] == 0 {
			t.Fatalf("domain b holds no live evidence on %s after its scan: %v", f, ev)
		}
		if ev := domainFileEvidence(t, e.s, "a", f); ev["valid"]+ev["revalidated"]+ev["stale"] == 0 {
			t.Fatalf("domain a holds no evidence on %s after its scan: %v", f, ev)
		}
	}
	before := domainFileEvidence(t, e.s, "b", "shared/orders.ts")

	writeT(t, e.root, ".depbot/chronicle.domain.yaml",
		"domains:\n  a:\n    scan:\n      include: [\"shared/**\"]\n      exclude: [\"shared/**\"]\n  b:\n    scan:\n      include: [\"shared/**\"]\ntech: [typescript]\n")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}
	sweepOnce(t, e, env, "a")

	for _, f := range []string{"shared/orders.ts", "shared/billing.ts"} {
		bev := domainFileEvidence(t, e.s, "b", f)
		if bev["stale"] != 0 || bev["invalidated"] != 0 || bev["superseded"] != 0 {
			t.Errorf("a's sweep closed b's evidence on %s: %v", f, bev)
		}
		if aev := domainFileEvidence(t, e.s, "a", f); aev["valid"]+aev["revalidated"]+aev["stale"] != 0 {
			t.Errorf("a still holds live or stale evidence on %s it no longer scans: %v", f, aev)
		}
	}
	if after := domainFileEvidence(t, e.s, "b", "shared/orders.ts"); after["valid"] != before["valid"] || after["revalidated"] != before["revalidated"] {
		t.Errorf("b's evidence moved: before %v after %v", before, after)
	}
	cov, err := e.s.ListCoverage("a")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cov {
		if strings.HasPrefix(c.FilePath, "shared/") && (c.ExtractorID == "chronicle-scan" || c.ExtractorID == "chronicle-structural" || c.ExtractorID == "chronicle-ast") {
			t.Errorf("a keeps %s coverage of %s", c.ExtractorID, c.FilePath)
		}
	}
	if cov, _ := e.s.ListCoverage("b"); len(cov) == 0 {
		t.Errorf("b lost its coverage")
	}
}

// journalAndObligationCounts reads the rows a quiet sweep must not add.
func quietCounters(t *testing.T, s *store.Store) [3]int {
	t.Helper()
	var out [3]int
	for i, q := range []string{
		"SELECT COUNT(*) FROM journal_outbox WHERE subject_key LIKE '%legacy/%' OR fields LIKE '%legacy/%'",
		"SELECT COUNT(*) FROM scan_obligations WHERE target_key LIKE '%legacy/%'",
		"SELECT COUNT(*) FROM evidence_verification_runs WHERE file_path LIKE 'legacy/%'",
	} {
		if err := s.QueryRowScan(q, &out[i]); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return out
}

// A repository scanned by the model with a broad include whose manifest is then narrowed: the first sweep retires
// the excluded files' facts and coverage, the second one is silent (item 37c).
func TestSweepAfterNarrowingTheManifestRetiresOnceAndThenConverges(t *testing.T) {
	files := map[string]string{
		"src/orders.ts":      "route('GET', '/orders', h)\n",
		"legacy/old.ts":      "route('GET', '/old', h)\n",
		"legacy/older.ts":    "route('GET', '/older', h)\n",
		"docker-compose.yml": outsideCompose,
	}
	e := newScanRepoT(t, files, false)
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"**/*.ts\"]\ntech: [typescript]\n")
	b := &answerBackend{answers: map[string]string{
		"src/orders.ts":   ctrlAnswer("/orders"),
		"legacy/old.ts":   ctrlAnswer("/old"),
		"legacy/older.ts": ctrlAnswer("/older"),
	}}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Fatal(err)
	}
	if ev := domainFileEvidence(t, e.s, "d", "legacy/old.ts"); ev["valid"]+ev["revalidated"] == 0 {
		t.Fatalf("the full scan left no live evidence on legacy/old.ts: %v", ev)
	}
	writeT(t, e.root, ".depbot/chronicle.domain.yaml", "domains:\n  d:\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\n")
	env := Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"}

	sweepOnce(t, e, env, "d")
	for _, f := range []string{"legacy/old.ts", "legacy/older.ts"} {
		if ev := domainFileEvidence(t, e.s, "d", f); ev["valid"]+ev["revalidated"]+ev["stale"] != 0 {
			t.Errorf("the first sweep left evidence on %s: %v", f, ev)
		}
	}
	cov, err := e.s.ListCoverage("d")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cov {
		if strings.HasPrefix(c.FilePath, "legacy/") {
			t.Errorf("the first sweep left %s coverage of %s", c.ExtractorID, c.FilePath)
		}
	}
	if ev := domainFileEvidence(t, e.s, "d", "src/orders.ts"); ev["valid"]+ev["revalidated"] == 0 {
		t.Errorf("the sweep retired the in-scope file: %v", ev)
	}

	counters := quietCounters(t, e.s)
	deleted, pending := sweepOnce(t, e, env, "d")
	if deleted != 0 || len(pending) != 0 {
		t.Errorf("the second sweep: deleted_files=%d pending_semantic=%v", deleted, pending)
	}
	if after := quietCounters(t, e.s); after != counters {
		t.Errorf("the second sweep wrote rows: journal_outbox/scan_obligations/evidence_verification_runs %v -> %v", counters, after)
	}
}

// The twin fold belongs to a full scan's resolve; the extraction of an incremental snapshot build (the same
// fullRun.extract) does not fold (item 44).
func TestIncrementalBuildExtractDoesNotFoldTwinsAFullScanDoes(t *testing.T) {
	for _, full := range []bool{true, false} {
		e := newScanRepoT(t, fiveFiles(), true)
		head := gitT(t, e.root, "rev-parse", "HEAD")
		rev, err := e.s.CreateRevision("d", "", head, "manual", "full", "{}")
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, typ := range []string{"module", "provider"} {
			n := store.NodeRow{NodeKey: "code:" + typ + ":d:src/f1", Layer: "code", NodeType: typ, DomainKey: "d",
				Name: "f1", FilePath: "src/f1.ts", Status: "active", LastSeenRevisionID: rev, Metadata: "{}"}
			if _, err := e.s.UpsertNode(n); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, n.NodeKey)
		}
		m, err := manifest.LoadFile(e.root + "/.depbot/chronicle.domain.yaml")
		if err != nil {
			t.Fatal(err)
		}
		run := &fullRun{g: e.g, o: fullOpts(e, &answerBackend{}), m: m, head: head,
			env: Env{RepoDir: e.root, ManifestPath: e.root + "/.depbot/chronicle.domain.yaml"},
			rep: &FullReport{Domains: []DomainReport{}}}
		guide, err := run.guide()
		if err != nil {
			t.Fatal(err)
		}
		if err := run.extract(context.Background(), manifest.DomainEntry{Key: "d"}, []string{"src/f2.ts"}, &DomainReport{}, guide, full); err != nil {
			t.Fatal(err)
		}
		folded := 0
		for _, k := range keys {
			if n, err := e.s.GetNodeByKey(k); err == nil && n.Status == "deleted" {
				folded++
			}
		}
		if full && folded != 1 || !full && folded != 0 {
			t.Errorf("full=%t: %d twins folded", full, folded)
		}
	}
}
