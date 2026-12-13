package graph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

func sbFields(g *Graph, file string) (fields string, unknown bool) {
	cfg := lexicon.Default().Calls.GraphQLServer
	b := g.srvBindings(file, cfg)
	var out []string
	for _, x := range serverGraphQLFields(g.codeFile(file), cfg, b) {
		out = append(out, x.Name)
	}
	return strings.Join(out, ","), b.unknown
}

const sbFieldsFile = "import { builder } from './forward';\nbuilder.queryField('shopFlows', (t) => t.field({}));\n"

// fields.ts -> ./forward -> @/graphql/builder: with no import index the builder cannot be named, and that is
// "unknown" for fields.ts too, not "no builder".
func TestServerGraphQL_UnnamedBuilderBehindAForwardingFileIsUnknown(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/forward.ts": "import { builder } from '@/graphql/builder';\nexport { builder };\n",
		"src/graphql/fields.ts":  strings.ReplaceAll(sbFieldsFile, "./forward", "./forward"),
	})
	g, _ := newTwinGraph(t)
	if _, unknown := sbFields(g, "src/graphql/fields.ts"); !unknown {
		t.Errorf("a builder behind an alias nothing could name was taken for no builder")
	}
	// with the index the chain is named
	g.importIndex = &CodeIndex{Files: []string{"src/graphql/builder.ts", "src/graphql/forward.ts", "src/graphql/fields.ts"}}
	if got, unknown := sbFields(g, "src/graphql/fields.ts"); unknown || got != "shopFlows" {
		t.Errorf("with the index: fields %q unknown %v, want shopFlows", got, unknown)
	}
}

// the index names the builder but reading it fails: unknown as well
func TestServerGraphQL_UnreadableIndexedBuilderIsUnknown(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/forward.ts": "import { builder } from '@/graphql/builder';\nexport { builder };\n",
		"src/graphql/fields.ts":  sbFieldsFile,
	})
	g, _ := newTwinGraph(t)
	g.importIndex = &CodeIndex{Files: []string{"src/graphql/builder.ts", "src/graphql/forward.ts", "src/graphql/fields.ts"}}
	if got, unknown := sbFields(g, "src/graphql/fields.ts"); !unknown || got != "" {
		t.Errorf("fields %q unknown %v, want none and unknown", got, unknown)
	}
}

// a wrapper imported through a repository alias that names no file is a deleted file, not an external package
func TestServerGraphQL_WrapperFromADeletedAliasFileIsNoBuilder(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/a.ts": "import { builder } from './builder';\nimport { wrap } from '@/graphql/wrapper';\n" +
			"const b = wrap(builder);\nb.queryField('wrapped', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	g.importIndex = &CodeIndex{Files: []string{"src/graphql/builder.ts", "src/graphql/a.ts"}}
	if got, unknown := sbFields(g, "src/graphql/a.ts"); got != "" || unknown {
		t.Errorf("fields %q unknown %v, want none (the wrapper file is gone)", got, unknown)
	}
	// no index: the alias cannot be named, so what stood stands
	g2, _ := newTwinGraph(t)
	if got, unknown := sbFields(g2, "src/graphql/a.ts"); got != "" || !unknown {
		t.Errorf("no index: fields %q unknown %v, want none and unknown", got, unknown)
	}
}

// a six-hop chain fails cold; it must fail after a shorter lookup cached a dependency it shares, too
func TestServerGraphQL_BuilderChainResultDoesNotDependOnLookupOrder(t *testing.T) {
	files := map[string]string{"src/g/c6.ts": sgBuilderFile}
	for i := 5; i >= 0; i-- {
		files[fmt.Sprintf("src/g/c%d.ts", i)] = fmt.Sprintf("import { builder } from './c%d';\nexport { builder };\n", i+1)
	}
	writeTree(t, files)
	cfg := lexicon.Default().Calls.GraphQLServer
	look := func(order ...string) bool {
		g, _ := newTwinGraph(t)
		g.gqlIdx = &gqlIndex{}
		var got bool
		for _, f := range order {
			got = g.builderNames(f, cfg, 0)["builder"]
		}
		return got
	}
	cold := look("src/g/c0.ts")
	warm := look("src/g/c3.ts", "src/g/c0.ts")
	if cold != warm {
		t.Errorf("c0 is a builder cold=%v but after a lookup of c3 %v", cold, warm)
	}
}

// an arrow that shadows t ends at its own argument: the next argument's t is the root's again
func TestServerGraphQL_ShadowingArrowStopsAtItsArgument(t *testing.T) {
	sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n"+
		"    register((t) => t.field('inner', {}), t.field('own', {}))\n"+
		"    list.map(t => t.field('inner2', {}), [t.field('own2', {})])\n"+
		"  },\n})\n",
		"QUERY /own @4", "QUERY /own2 @5")
}

// a wrapper that calls `iterator.return(builder)` (a method) and then returns something else gives no builder
func TestServerGraphQL_MethodNamedReturnIsNoWrapperReturn(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/a.ts": "import { builder } from './builder';\n" +
			"function wrap(b) { iterator.return(b); return mock; }\n" +
			"const m = wrap(builder);\nm.queryField('phantomField', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	if got, _ := sbFields(g, "src/graphql/a.ts"); got != "" {
		t.Errorf("fields %q, want none: `iterator.return(b)` is no return of the builder", got)
	}
}

// a bare path from a root of the repository that no file answers to may be a package or a deleted file:
// which is not told, so what stood stands and nothing new is bound
func TestServerGraphQL_BareImportNoFileAnswersToIsUnknown(t *testing.T) {
	for _, spec := range []string{"wrappers/graphql/wrapper", "lodash/identity"} {
		writeTree(t, map[string]string{
			"src/graphql/builder.ts": sgBuilderFile,
			"src/compat/lodash/x.ts": "export const x = 1;\n",
			"src/graphql/a.ts": "import { builder } from './builder';\nimport { wrap } from '" + spec + "';\n" +
				"const b = wrap(builder);\nb.queryField('wrapped', (t) => x)\n",
		})
		g, _ := newTwinGraph(t)
		g.importIndex = &CodeIndex{Files: []string{"src/graphql/builder.ts", "src/graphql/a.ts", "src/compat/lodash/x.ts"}}
		if got, unknown := sbFields(g, "src/graphql/a.ts"); got != "" || !unknown {
			t.Errorf("%s: fields %q unknown %v, want none and unknown", spec, got, unknown)
		}
	}
}

// the pinned tree has the relative wrapper and it cannot be read: unknown, the evidence stands
func TestServerGraphQL_UnreadableRelativeWrapperIsUnknown(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/a.ts": "import { builder } from './builder';\nimport { wrap } from './wrapper';\n" +
			"const b = wrap(builder);\nb.queryField('wrapped', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	g.commitBlobs = func(p string) (string, bool) { return "blob", p == "src/graphql/wrapper.ts" }
	if got, unknown := sbFields(g, "src/graphql/a.ts"); got != "" || !unknown {
		t.Errorf("fields %q unknown %v, want none and unknown", got, unknown)
	}
}

func TestServerGraphQL_NestedGenericFunctionReturnIsNotTheWrappers(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/a.ts": "import { builder } from './builder';\n" +
			"function wrap(b) { function helper<T>(x: T) { return b } return {} }\n" +
			"const m = wrap(builder);\nm.queryField('phantom', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	if got, _ := sbFields(g, "src/graphql/a.ts"); got != "" {
		t.Errorf("fields %q, want none", got)
	}
}

func TestServerGraphQL_ArrowSpanSkipsSpacedAndFunctionTypeArguments(t *testing.T) {
	for call, line := range map[string]string{"pass <A, B>(t.field('inner', {}))": "@4", "pass<A, () => B>(t.field('inner', {}))": "@4", "pass<\n A,\n B\n>(t.field('inner', {}))": "@7"} {
		sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n"+
			"    register([(t) => "+call+", t.field('own', {})])\n"+
			"  },\n})\n",
			"QUERY /own "+line)
	}
}

// the commit has the relative builder and it cannot be read: unknown, not absent
func TestServerGraphQL_UnreadableRelativeBuilderIsUnknown(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/fields.ts": "import { builder } from './builder';\nbuilder.queryField('kept', (t) => t.field({}));\n",
	})
	g, _ := newTwinGraph(t)
	g.commitBlobs = func(p string) (string, bool) {
		return "blob", p == "src/graphql/builder.ts" || p == "src/graphql/fields.ts"
	}
	if got, unknown := sbFields(g, "src/graphql/fields.ts"); got != "" || !unknown {
		t.Errorf("fields %q unknown %v, want none and unknown", got, unknown)
	}
	g2, _ := newTwinGraph(t) // not in the commit either: absent
	if _, unknown := sbFields(g2, "src/graphql/fields.ts"); unknown {
		t.Errorf("a builder the commit does not have was taken for unknown")
	}
}

func TestServerGraphQL_ArrowSpanSkipsTypeArguments(t *testing.T) {
	sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n"+
		"    register([(t) => pass<A, B>(t.field('inner', {})), t.field('own', {})])\n"+
		"  },\n})\n",
		"QUERY /own @4")
}
