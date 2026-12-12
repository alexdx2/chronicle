package scan

import (
	"context"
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
