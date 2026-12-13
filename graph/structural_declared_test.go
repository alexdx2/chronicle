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

func sdAliasFieldsSrc(name string) string {
	return "import { builder } from '@/graphql/builder';\nbuilder.queryField('" + name + "', (t) => t.field({}));\n"
}

func sdEndpointActive(s *store.Store, name string) bool {
	n, _ := s.GetNodeByKey("contract:endpoint:" + srDomain + ":query:/" + name)
	return n != nil && n.Status == "active"
}

func sdFiles(f *srFiles) func() ([]string, error) {
	return func() ([]string, error) {
		var out []string
		for p := range f.content {
			out = append(out, p)
		}
		return out, nil
	}
}

// A commit that only deletes the builder: nothing is extracted, yet the fields that hung on it are gone.
func TestStructuralRefresh_DeletionOnlyRunWithdrawsWhatHungOnTheFile(t *testing.T) {
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdFieldsSrc("current"),
	}
	srRun(t, g, srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts"))
	if !sdEndpointActive(s, "current") {
		t.Fatalf("/current is not active after the first run")
	}
	delete(f.content, "src/graphql/builder.ts")
	in := srInput(f, "head-2")
	in.Deleted = []string{"src/graphql/builder.ts"}
	srRun(t, g, in)
	if sdEndpointActive(s, "current") {
		t.Errorf("/current stays active although the builder it hangs on is deleted")
	}
}

// A full scan names `@/graphql/builder` through its import index; a later refresh must name it the same way,
// and where it cannot (no index) it must keep what the scan derived.
func TestStructuralRefresh_AliasedBuilderSurvivesAnUnrelatedChange(t *testing.T) {
	for _, withIndex := range []bool{true, false} {
		g, s, f := srSetup(t)
		f.content = map[string]string{
			"src/graphql/builder.ts": sdBuilder,
			"src/graphql/fields.ts":  sdAliasFieldsSrc("current"),
		}
		first := srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts")
		first.ListFiles = sdFiles(f)
		srRun(t, g, first)
		if !sdEndpointActive(s, "current") {
			t.Fatalf("index=%v: /current is not active after the first run", withIndex)
		}
		f.content["src/other.ts"] = "export const x = 1;\n"
		in := srInput(f, "head-2", "src/other.ts")
		if withIndex {
			in.ListFiles = sdFiles(f)
		}
		srRun(t, g, in)
		if !sdEndpointActive(s, "current") {
			t.Errorf("index=%v: /current was withdrawn by an unrelated change", withIndex)
		}
	}
}

// With the index, a builder that is gone is gone: the fields lose their endpoint.
func TestStructuralRefresh_AliasedBuilderDeletedIsWithdrawnWithTheIndex(t *testing.T) {
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdAliasFieldsSrc("current"),
	}
	first := srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts")
	first.ListFiles = sdFiles(f)
	srRun(t, g, first)
	delete(f.content, "src/graphql/builder.ts")
	in := srInput(f, "head-2")
	in.Deleted = []string{"src/graphql/builder.ts"}
	in.ListFiles = sdFiles(f)
	srRun(t, g, in)
	if sdEndpointActive(s, "current") {
		t.Errorf("/current stays active although its aliased builder is deleted")
	}
}

// A reader that succeeds with no bytes (a commit that empties the document) reports an empty file, not an
// unreadable one: the calls the document held are withdrawn.
func TestStructuralRefresh_EmptiedDocumentIsEmptyNotUnreadable(t *testing.T) {
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts":  sdBuilder,
		"src/graphql/fields.ts":   sdFieldsSrc("current"),
		"src/graphql/ops.graphql": "query Current { current { id } }\n",
	}
	srRun(t, g, srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts", "src/graphql/ops.graphql"))
	in := srInput(f, "head-2", "src/graphql/ops.graphql")
	in.ReadFile = func(string) ([]byte, error) { return nil, nil }
	res := srRun(t, g, in)
	if len(res.Unread) > 0 {
		t.Errorf("the emptied document is unread: %v", res.Unread)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, e := range edges {
		if e.Active && e.FromNodeKey == "code:provider:"+srDomain+":src/graphql/ops" {
			t.Errorf("the emptied document still calls: %+v", e)
		}
	}
}

// The field owner itself changes in a run that has no import index: the builder it hangs on cannot be named,
// so what an earlier resolve derived for it stands through the structural replacement too.
func TestStructuralRefresh_UnnamedBuilderKeepsFieldEvidenceThroughReplacement(t *testing.T) {
	g, s, f := srSetup(t)
	f.content = map[string]string{
		"src/graphql/builder.ts": sdBuilder,
		"src/graphql/fields.ts":  sdAliasFieldsSrc("current"),
	}
	first := srInput(f, "head-1", "src/graphql/builder.ts", "src/graphql/fields.ts")
	first.ListFiles = sdFiles(f)
	srRun(t, g, first)
	if !sdEndpointActive(s, "current") {
		t.Fatalf("/current is not active after the first run")
	}
	f.content["src/graphql/fields.ts"] = "// edited\n" + sdAliasFieldsSrc("current")
	srRun(t, g, srInput(f, "head-2", "src/graphql/fields.ts")) // no ListFiles
	if !sdEndpointActive(s, "current") {
		t.Errorf("/current was withdrawn although its builder could not be named")
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	live := 0
	for _, e := range edges {
		if e.Active && e.ToNodeKey == "contract:endpoint:"+srDomain+":query:/current" {
			live++
		}
	}
	if live == 0 {
		t.Errorf("the EXPOSES_ENDPOINT edge of /current is gone: %+v", edges)
	}
}

// A caller file that also declares a field through an aliased builder the index cannot name (two files bear
// the alias): what hangs on the unnamed builder stands, but the call derived from the client operation the
// file uses is judged by the document alone, and follows it when the document changes.
func TestStructuralRefresh_UnnamedBuilderDoesNotKeepAnObsoleteClientCall(t *testing.T) {
	g, s, f := srSetup(t)
	app := "import { ShopDocument } from './gen';\nimport { builder } from '@/graphql/builder';\n" +
		"export function P() { return useQuery(ShopDocument); }\n" +
		"builder.queryField('own', (t) => t.field({}));\n"
	f.content = map[string]string{
		"src/graphql/builder.ts":     sdBuilder,
		"lib/src/graphql/builder.ts": sdBuilder,
		"src/app.ts":                 app,
		"src/ops.graphql":            "query Shop { current { id } }\n",
		"srv/fields.ts":              "import { builder } from './builder';\nbuilder.queryField('current', (t) => t.field({}));\nbuilder.queryField('other', (t) => t.field({}));\n",
		"srv/builder.ts":             sdBuilder,
	}
	first := srInput(f, "head-1", "src/graphql/builder.ts", "lib/src/graphql/builder.ts", "src/app.ts", "src/ops.graphql", "srv/fields.ts", "srv/builder.ts")
	first.ListFiles = sdFiles(f)
	srRun(t, g, first)
	calls := func() []string {
		var out []string
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
		for _, e := range edges {
			if e.Active && e.FromNodeKey == "code:provider:"+srDomain+":src/app" {
				out = append(out, e.ToNodeKey)
			}
		}
		return out
	}
	if got := calls(); len(got) != 1 || got[0] != "contract:endpoint:"+srDomain+":query:/current" {
		t.Fatalf("after the first run the caller's calls = %v, want /current", got)
	}
	f.content["src/ops.graphql"] = "query Shop { other { id } }\n"
	in := srInput(f, "head-2", "src/ops.graphql")
	in.ListFiles = sdFiles(f)
	srRun(t, g, in)
	if got := calls(); len(got) != 1 || got[0] != "contract:endpoint:"+srDomain+":query:/other" {
		t.Errorf("after the document changed the caller's calls = %v, want only /other", got)
	}
}
