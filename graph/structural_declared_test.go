package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

const (
	sdBuilder = "import SchemaBuilder from '@pothos/core';\nexport const builder = new SchemaBuilder({});\n"
)

func sdFieldsSrc(name string) string {
	return "import { builder } from './builder';\nbuilder.queryField('" + name + "', (t) => t.field({}));\n"
}

// A refresh reads the commit it scans: a local edit of the working tree (the field renamed to `draft`) is no
// fact of the commit, whose blob says `current`.
func TestStructuralRefresh_DeclaredPassesReadTheCommitNotTheWorkingTree(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdFieldsSrc("draft"), // the dirty working tree
	})
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdFieldsSrc("current"), // the commit
	}
	srRun(t, g, srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts"))
	if n, _ := s.GetNodeByKey("contract:endpoint:" + srDomain + ":query:/current"); n == nil || n.Status != "active" {
		t.Errorf("the committed field /current = %+v, want active", n)
	}
	if n, _ := s.GetNodeByKey("contract:endpoint:" + srDomain + ":query:/draft"); n != nil && n.Status == "active" {
		t.Errorf("the working tree's /draft became an active endpoint: %+v", n)
	}
	// the edge and its evidence are the commit's: verified against the commit's bytes, hashed from them
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	wantBlob, _ := gitutil.BlobSHA(paths.GitDir(), []byte(sdFieldsSrc("current")))
	seen := 0
	for _, e := range edges {
		if e.ToNodeKey != "contract:endpoint:"+srDomain+":query:/current" {
			continue
		}
		seen++
		if !e.Active {
			t.Errorf("the committed edge is inactive: %+v", e)
		}
		rows, _ := s.ListEvidenceByEdge(e.EdgeID)
		live := 0
		for _, r := range rows {
			if r.ValidToRevisionID != 0 || r.InvalidatedByRevisionID != 0 {
				continue
			}
			live++
			if r.VerificationStatus == "rejected" {
				t.Errorf("evidence of the committed edge is rejected (%s): %+v", r.VerificationReason, r)
			}
			if r.FilePath == "src/graphql/fields.ts" && r.BlobSHA != wantBlob {
				t.Errorf("evidence blob = %q, want the commit's %q", r.BlobSHA, wantBlob)
			}
		}
		if live == 0 {
			t.Errorf("the committed edge has no live evidence: %+v", rows)
		}
	}
	if seen == 0 {
		t.Errorf("no EXPOSES_ENDPOINT edge to /current: %+v", edges)
	}
}

// A refresh where only a standalone GraphQL document changed: the document is a structural input, so its
// operations link to the field the unchanged server declares.
func TestStructuralRefresh_OnlyTheDocumentChanged(t *testing.T) {
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdFieldsSrc("current"),
	}
	srRun(t, g, srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts"))
	f.content["src/graphql/ops.graphql"] = "query Current { current { id } }\n"
	srRun(t, g, srInput(f, "head-2", "src/graphql/ops.graphql"))
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	found := false
	for _, e := range edges {
		if e.Active && e.FromNodeKey == "code:provider:"+srDomain+":src/graphql/ops" && e.ToNodeKey == "contract:endpoint:"+srDomain+":query:/current" {
			found = true
		}
	}
	if !found {
		t.Errorf("the document's call of /current is missing: %+v", edges)
	}
}
