package scan

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

const gsBuilder = "import SchemaBuilder from '@pothos/core';\nexport const builder = new SchemaBuilder({});\n"
const gsServer = "import { builder } from './builder';\nbuilder.queryField('shopFlows', (t) => t.field({}));\n"
const gsOps = "query ShopFlows { shopFlows { id } }\n"
const gsCaller = "import { gql } from '@apollo/client';\nexport const Q = gql`\n  query Other { shopFlows { id } }\n`;\n"

func gsCalls(t *testing.T, s *store.Store) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, e := range edges {
		if e.Active {
			out[e.FromNodeKey+" -> "+e.ToNodeKey] = true
		}
	}
	return out
}

// A standalone .graphql document is a structural input: a structural-only scan reads it, so its operations
// reach the index and link to the Pothos field, with no model call.
func TestFullScan_NoExtractReadsStandaloneGraphQLDocuments(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"src/graphql/builder.ts":  gsBuilder,
		"src/graphql/flows.ts":    gsServer,
		"src/graphql/ops.graphql": gsOps,
		"src/page.tsx":            gsCaller,
	}, true)
	b := &countingBackend{}
	o := fullOpts(e, b)
	o.NoExtract = true
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	calls := gsCalls(t, e.s)
	if !calls["code:provider:d:src/graphql/ops -> contract:endpoint:d:query:/shopflows"] {
		t.Errorf("the document's call is missing: %v", calls)
	}
	if !calls["code:provider:d:src/page -> contract:endpoint:d:query:/shopflows"] {
		t.Errorf("the TS caller's call is missing: %v", calls)
	}
	if b.total() != 0 {
		t.Errorf("model calls = %d, want 0", b.total())
	}
}

// A full scan resolves `@/graphql/builder` through its import index. A later refresh, which opens the graph
// without that index, must name the file the same way: an unrelated change keeps the field.
func TestRefresh_AliasedBuilderStaysAfterAnUnrelatedChange(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"src/graphql/builder.ts": gsBuilder,
		"src/graphql/flows.ts":   "import { builder } from '@/graphql/builder';\nbuilder.queryField('shopFlows', (t) => t.field({}));\n",
	}, true)
	o := fullOpts(e, &countingBackend{})
	o.NoExtract = true
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	const key = "contract:endpoint:d:query:/shopflows"
	if n, _ := e.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Fatalf("after the full scan %s = %+v, want active", key, n)
	}
	writeT(t, e.root, "src/unrelated.ts", "export const x = 1;\n")
	commitAllT(t, e.root, "unrelated")
	env := Env{RepoDir: e.root, ManifestPath: filepath.Join(e.root, ".depbot", "chronicle.domain.yaml")}
	if _, _, _, serr, err := env.Refresh(e.g, RefreshOptions{}); err != nil || serr != nil {
		t.Fatalf("refresh: %v / %v", err, serr)
	}
	if n, _ := e.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Errorf("after the refresh %s = %+v, want active", key, n)
	}
}

// A commit that empties a .gql document: git returns no bytes and no error. The file is empty, not
// unreadable, and the calls it held are withdrawn. Phase 1 treats .gql like .graphql.
func TestRefresh_EmptiedGqlDocumentWithdrawsItsCalls(t *testing.T) {
	if got := FilterRefreshable([]string{"a/ops.gql", "a/ops.graphql", "a/x.txt"}); len(got) != 2 {
		t.Fatalf("FilterRefreshable = %v, want both documents", got)
	}
	e := newScanRepoT(t, map[string]string{
		"src/graphql/builder.ts": gsBuilder,
		"src/graphql/flows.ts":   gsServer,
		"src/graphql/ops.gql":    gsOps,
	}, true)
	o := fullOpts(e, &countingBackend{})
	o.NoExtract = true
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	const call = "code:provider:d:src/graphql/ops-gql -> contract:endpoint:d:query:/shopflows"
	if !gsCalls(t, e.s)[call] {
		t.Fatalf("the document's call is missing after the full scan: %v", gsCalls(t, e.s))
	}
	writeT(t, e.root, "src/graphql/ops.gql", "")
	commitAllT(t, e.root, "empty the document")
	env := Env{RepoDir: e.root, ManifestPath: filepath.Join(e.root, ".depbot", "chronicle.domain.yaml")}
	out, _, _, serr, err := env.Refresh(e.g, RefreshOptions{})
	if err != nil || serr != nil {
		t.Fatalf("refresh: %v / %v", err, serr)
	}
	if out.Structural != nil && len(out.Structural.Unread) > 0 {
		t.Errorf("the emptied document is recorded as unreadable: %v", out.Structural.Unread)
	}
	if gsCalls(t, e.s)[call] {
		t.Errorf("the emptied document's call stays: %v", gsCalls(t, e.s))
	}
}

// A tracked file under a skipped directory (vendor/) is not in a scan's code index, so it cannot make
// `@/graphql/builder` ambiguous for a sweep either: the endpoint stays after an unrelated edit.
func TestRefresh_SweepIgnoresVendoredTwinOfAliasedBuilder(t *testing.T) {
	e := newScanRepoT(t, map[string]string{
		"vendor/snapshot/graphql/builder.ts": gsBuilder,
		"src/graphql/builder.ts":             gsBuilder,
		"src/graphql/flows.ts":               "import { builder } from '@/graphql/builder';\nbuilder.queryField('shopFlows', (t) => t.field({}));\n",
	}, true)
	o := fullOpts(e, &countingBackend{})
	o.NoExtract = true
	if _, err := FullScan(context.Background(), e.g, o); err != nil {
		t.Fatal(err)
	}
	const key = "contract:endpoint:d:query:/shopflows"
	if n, _ := e.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Fatalf("after the full scan %s = %+v, want active", key, n)
	}
	writeT(t, e.root, "src/graphql/flows.ts", "import { builder } from '@/graphql/builder';\n// touched\nbuilder.queryField('shopFlows', (t) => t.field({}));\n")
	commitAllT(t, e.root, "edit the owner")
	env := Env{RepoDir: e.root, ManifestPath: filepath.Join(e.root, ".depbot", "chronicle.domain.yaml")}
	if _, _, _, serr, err := env.Refresh(e.g, RefreshOptions{Sweep: true, StructuralBatch: -1}); err != nil || serr != nil {
		t.Fatalf("refresh: %v / %v", err, serr)
	}
	if n, _ := e.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Errorf("after the sweep %s = %+v, want active", key, n)
	}
	edges, _ := e.s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	live := 0
	for _, ed := range edges {
		if ed.Active && ed.ToNodeKey == key {
			live++
		}
	}
	if live == 0 {
		t.Errorf("the field's EXPOSES_ENDPOINT edge is gone")
	}
}
