package headless

import (
	"slices"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph/prompts"
)

// For every built-in pack that has a .md match: line, the packs ForContent
// attaches and the packs For (coverage version) names are exactly what the
// match line says — by extension, then by content tokens unless the file has
// one of the pack's always-extensions. The YAML specs attached to the same
// packs must not change a single selection (dotnet once lost .cshtml, .razor,
// .sln, .props and .config to its YAML exts).
func TestGuideSelection_MdMatchLinesAreUnchangedByV2Specs(t *testing.T) {
	cat := prompts.BuiltinCatalog()
	var ids []string
	for _, m := range cat.Metas() {
		ids = append(ids, m.ID)
	}
	guide := NewGuide(cat, ids)
	contains := func(refs []prompts.PackRef, id string) bool {
		return slices.ContainsFunc(refs, func(r prompts.PackRef) bool { return r.ID == id })
	}
	checked := 0
	for _, id := range ids {
		p, _ := cat.Get(id)
		exts, always, tokens, ok := prompts.ParseMatchLine(prompts.ExtractMatchSection(p.Content))
		if !ok || p.Source != prompts.SourceBuiltin {
			continue
		}
		if len(exts) == 0 {
			exts = []string{".zz"} // a pack with no ext applies to every file; any ext shows it
		}
		for _, ext := range exts {
			path := "src/sample" + ext
			cases := []struct {
				name, content string
			}{{"no token", "plain text with nothing special"}}
			for _, tok := range tokens {
				cases = append(cases, struct{ name, content string }{"token " + tok, "x " + tok + " y"})
			}
			for _, c := range cases {
				wantContent := len(tokens) == 0 || slices.Contains(always, ext) || strings.Contains(c.name, "token ")
				_, forRefs := guide.For(path)
				_, ctxRefs := guide.ForContent(path, []byte(c.content))
				if !contains(forRefs, id) {
					t.Errorf("%s %s: For() must name the pack by extension", id, path)
				}
				if got := contains(ctxRefs, id); got != wantContent {
					t.Errorf("%s %s (%s): ForContent attached=%v, match line says %v", id, path, c.name, got, wantContent)
				}
				checked++
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d selections checked", checked)
	}
	// The regression itself, spelled out.
	for _, p := range []string{"Views/Index.cshtml", "Pages/App.razor", "All.sln", "Directory.Build.props", "web.config"} {
		if _, refs := guide.ForContent(p, []byte("anything")); !contains(refs, "dotnet") {
			t.Errorf("%s lost the dotnet pack", p)
		}
	}
}

// The expected selections below are written out by hand from the match: line of
// each built-in .md pack as it stood in HEAD (git show HEAD:graph/prompts/technologies/<id>.md),
// not computed by the code under test:
//
//	dotnet     ext=.cs,.csproj,.fs,.vb,.cshtml,.razor,.sln,.props,.config
//	graphql    ext=.graphql,.gql,.ts,.tsx,.js,.jsx; always=.graphql,.gql; contains=graphql, GraphQL, gql
//	kafka      contains=kafka, Kafka, Confluent.Kafka, KafkaJS, kafkajs   (no ext: every file by extension)
//	nestjs     ext=.ts,.tsx; contains=@nestjs/
//	prisma     ext=.prisma,.ts,.tsx,.js,.jsx; always=.prisma; contains=prisma, Prisma, PrismaClient
//	typescript ext=.ts,.tsx,.mts,.cts,.js,.jsx,.mjs,.cjs
//
// For(path) names a pack by extension alone; ForContent(path, content) keeps a
// pack with tokens only when the content has one of them (case-sensitive) or the
// file has one of its always-extensions.
type selectionCase struct {
	path    string
	content string
	byExt   bool // For(path) must name the pack
	withCtx bool // ForContent(path, content) must attach it
}

var headSelectionTable = map[string][]selectionCase{
	"dotnet": {
		{"Program.cs", "x", true, true}, {"App.csproj", "x", true, true}, {"a.fs", "x", true, true},
		{"a.vb", "x", true, true}, {"Views/Index.cshtml", "x", true, true}, {"Pages/App.razor", "x", true, true},
		{"All.sln", "x", true, true}, {"Directory.Build.props", "x", true, true}, {"web.config", "x", true, true},
		{"a.ts", "x", false, false}, {"a.go", "x", false, false}, {"a.java", "x", false, false},
		{"a.py", "x", false, false}, {"a.rs", "x", false, false}, {"a.md", "x", false, false},
	},
	"graphql": {
		{"schema.graphql", "type Query { a: Int }", true, true}, {"q.gql", "query { a }", true, true},
		{"a.ts", "export const x = 1", true, false}, {"a.ts", "import { gql } from 'apollo'", true, true},
		{"a.tsx", "const Q = GraphQL", true, true}, {"a.js", "plain", true, false}, {"a.js", "graphql(", true, true},
		{"a.jsx", "gql`x`", true, true},
		{"a.mjs", "gql`x`", false, false}, {"a.cjs", "graphql", false, false}, {"a.cs", "graphql", false, false},
		{"a.go", "graphql", false, false}, {"a.py", "graphql", false, false}, {"a.java", "graphql", false, false},
		{"a.ts", "GRAPHQL", true, false}, // tokens are case-sensitive as written
	},
	"kafka": {
		{"a.ts", "plain", true, false}, {"a.go", "plain", true, false}, {"a.py", "plain", true, false},
		{"a.cs", "plain", true, false}, {"a.rs", "plain", true, false}, {"deep/x.zz", "plain", true, false},
		{"a.ts", "import { Kafka } from 'kafkajs'", true, true}, {"a.go", "kafka.NewWriter", true, true},
		{"a.cs", "using Confluent.Kafka;", true, true}, {"a.py", "from kafkajs import x", true, true},
		{"a.ts", "KafkaJS", true, true}, {"a.ts", "KAFKA", true, false},
	},
	"nestjs": {
		{"a.ts", "import { Controller } from '@nestjs/common'", true, true}, {"a.tsx", "@nestjs/core", true, true},
		{"a.ts", "plain", true, false}, {"a.tsx", "plain", true, false},
		{"a.js", "@nestjs/common", false, false}, {"a.jsx", "@nestjs/common", false, false},
		{"a.mts", "@nestjs/common", false, false}, {"a.cts", "@nestjs/common", false, false},
		{"a.mjs", "@nestjs/common", false, false}, {"a.cjs", "@nestjs/common", false, false},
		{"a.go", "@nestjs/common", false, false},
	},
	"prisma": {
		{"schema.prisma", "model A {}", true, true}, {"a.ts", "plain", true, false},
		{"a.ts", "this.prisma.user.findMany()", true, true}, {"a.tsx", "PrismaClient", true, true},
		{"a.js", "Prisma.sql", true, true}, {"a.jsx", "plain", true, false},
		{"a.mjs", "prisma", false, false}, {"a.cjs", "PrismaClient", false, false}, {"a.mts", "prisma", false, false},
		{"a.go", "prisma", false, false}, {"a.cs", "prisma", false, false}, {"a.py", "prisma", false, false},
	},
	"typescript": {
		{"a.ts", "x", true, true}, {"a.tsx", "x", true, true}, {"a.mts", "x", true, true}, {"a.cts", "x", true, true},
		{"a.js", "x", true, true}, {"a.jsx", "x", true, true}, {"a.mjs", "x", true, true}, {"a.cjs", "x", true, true},
		{"a.go", "x", false, false}, {"a.py", "x", false, false}, {"a.cs", "x", false, false},
		{"a.java", "x", false, false}, {"a.rs", "x", false, false}, {"a.graphql", "x", false, false},
	},
}

// Every technology that had a .md pack in HEAD selects exactly what HEAD's match
// line said, against a table written by hand (not by ParseMatchLine).
func TestGuideSelection_MatchesHeadTable(t *testing.T) {
	cat := prompts.BuiltinCatalog()
	var ids []string
	for _, m := range cat.Metas() {
		ids = append(ids, m.ID)
	}
	guide := NewGuide(cat, ids)
	contains := func(refs []prompts.PackRef, id string) bool {
		return slices.ContainsFunc(refs, func(r prompts.PackRef) bool { return r.ID == id })
	}
	for _, id := range []string{"dotnet", "graphql", "kafka", "nestjs", "prisma", "typescript"} {
		if !slices.Contains(ids, id) {
			t.Fatalf("built-in pack %q missing from the catalog", id)
		}
	}
	for id, cases := range headSelectionTable {
		for _, c := range cases {
			_, forRefs := guide.For(c.path)
			_, ctxRefs := guide.ForContent(c.path, []byte(c.content))
			if got := contains(forRefs, id); got != c.byExt {
				t.Errorf("%s For(%q): pack attached=%v, HEAD says %v", id, c.path, got, c.byExt)
			}
			if got := contains(ctxRefs, id); got != c.withCtx {
				t.Errorf("%s ForContent(%q, %q): pack attached=%v, HEAD says %v", id, c.path, c.content, got, c.withCtx)
			}
		}
	}
}
