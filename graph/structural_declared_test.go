package graph

import (
	"testing"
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
}
