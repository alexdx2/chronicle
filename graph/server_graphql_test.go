package graph

import (
	"fmt"
	"github.com/alexdx2/chronicle-core/store"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// sgHeader binds `b` and `builder` to a Pothos builder and imports the Nexus declarations; it shares line 1
// with the source, so the lines the tests count stay as written.
const sgHeader = "import SchemaBuilder from '@pothos/core'; import { extendType, queryField } from 'nexus'; const b = new SchemaBuilder({}); const builder = b; "

func sgFields(t *testing.T, src string) []string {
	t.Helper()
	writeTree(t, map[string]string{"schema.ts": sgHeader + src})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	f := g.codeFile("schema.ts")
	var out []string
	for _, x := range serverGraphQLFields(f, cfg, g.srvBindings("schema.ts", cfg)) {
		out = append(out, fmt.Sprintf("%s /%s @%d", x.Method, x.Name, x.Line))
	}
	return out
}

func sgWant(t *testing.T, src string, want ...string) {
	t.Helper()
	got := sgFields(t, src)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

func TestServerGraphQL_FieldCalls(t *testing.T) {
	sgWant(t, "b.queryField('shopFlows', (t) =>\n  t.field({ type: [X] }))\n"+
		"b.mutationField(\"setShopModule\", (t) => t.field({}))\n"+
		"builder.subscriptionField('onTick', (t) => t.field({}))\n",
		"QUERY /shopFlows @1", "MUTATION /setShopModule @3", "SUBSCRIPTION /onTick @4")
}

func TestServerGraphQL_FieldsObject(t *testing.T) {
	sgWant(t, "b.queryFields((t) => ({\n"+
		"  alpha: t.field({ type: 'String', resolve: () => 'x' }),\n"+
		"  'beta': t.string({\n    resolve: () => 'y',\n  }),\n"+
		"  gamma: t.int({ args: { inner: t.arg.int() } }),\n"+
		"}))\n"+
		"b.mutationFields((t) => {\n  return {\n    doIt: t.boolean({}),\n  }\n})\n",
		"QUERY /alpha @2", "QUERY /beta @3", "QUERY /gamma @6", "MUTATION /doIt @10")
}

func TestServerGraphQL_RootTypeFields(t *testing.T) {
	sgWant(t, "b.queryType({\n  fields: (t) => ({\n    me: t.field({}),\n    other: t.field({}),\n  }),\n})\n"+
		"b.mutationType({ fields: (t) => ({ go: t.field({}) }) })\n"+
		"b.queryType({})\n",
		"QUERY /me @3", "QUERY /other @4", "MUTATION /go @7")
}

func TestServerGraphQL_NexusExtendType(t *testing.T) {
	sgWant(t, "export const Q = extendType({\n  type: 'Query',\n  definition(t) {\n"+
		"    t.field('plain', { type: 'String' })\n    t.list.field('many', { type: 'String' })\n    t.nonNull.field('must', { type: 'String' })\n  },\n})\n"+
		"extendType({ type: 'Mutation', definition: (t) => { t.field('save', {}) } })\n"+
		"extendType({ type: 'Other', definition(t) { t.field('skipped', {}) } })\n"+
		"queryField('top', { type: 'String' })\n",
		"QUERY /plain @4", "QUERY /many @5", "QUERY /must @6", "MUTATION /save @9", "QUERY /top @11")
}

func TestServerGraphQL_CommentsAndStringsAreNoDeclaration(t *testing.T) {
	sgWant(t, "// b.queryField('commented', (t) => x)\n/* b.mutationField('block', (t) => x) */\n"+
		"const s = \"b.queryField('instring', (t) => x)\";\n"+
		"const tpl = `b.queryField('tpl', (t) => x)`;\n"+
		"b.queryField('real', (t) => x)\n"+
		"b.queryField(name, (t) => x)\n"+
		"b.queryField(`dyn${x}`, (t) => x)\n"+
		"b.queryFields((t) => ({\n  // hidden: t.field({}),\n  shown: t.field({ note: 'inner: 1' }),\n}))\n",
		"QUERY /real @5", "QUERY /shown @10")
}

func TestServerGraphQL_Deterministic(t *testing.T) {
	src := "b.queryFields((t) => ({ b: t.field({}), a: t.field({}) }))\nb.queryField('c', (t) => x)\n"
	a, b := sgFields(t, src), sgFields(t, src)
	if strings.Join(a, "|") != strings.Join(b, "|") || len(a) != 3 {
		t.Errorf("runs differ or wrong: %v / %v", a, b)
	}
}

const sgBuilderFile = "import SchemaBuilder from '@pothos/core';\nexport const builder = new SchemaBuilder({});\n"

const sgServer = "import { builder } from './builder';\n" +
	"\n" +
	"builder.queryField('shopFlows', (t) =>\n" +
	"  t.field({ type: [Flow], resolve: () => [] }))\n" +
	"\n" +
	"builder.mutationFields((t) => ({\n" +
	"  setShopModule: t.field({ type: 'Boolean', resolve: () => true }),\n" +
	"}))\n"

const sgClient = "query ShopFlows { shopFlows { id } }\n" +
	"mutation SetShopModule { setShopModule }\n" +
	"query Gone { removedField { id } }\n"

func TestServerGraphQL_ClientDocumentLinksToPothosServer(t *testing.T) {
	files := map[string]string{
		"src/graphql/flows.ts":    sgServer,
		"src/graphql/ops.graphql": sgClient,
		"src/graphql/builder.ts":  sgBuilderFile,
	}
	cfg := w13Cfg(t, files)
	// the model claims one of the same endpoints too: it must merge, not double
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"src/graphql/flows.ts", []Fact{{Kind: "endpoint", Method: "QUERY", Target: "/shopFlows", From: "Flows", FromType: "controller", Line: 3}}},
		srcFacts{"src/graphql/ops.graphql", []Fact{}},
	)
	for _, k := range []string{"contract:endpoint:demo:query:/shopflows", "contract:endpoint:demo:mutation:/setshopmodule"} {
		n, _ := s.GetNodeByKey(k)
		if n == nil || n.Status != "active" {
			t.Fatalf("server endpoint %s = %+v, want active", k, n)
		}
	}
	exposes := activeEdgesOf(t, s, "EXPOSES_ENDPOINT")
	want := []string{
		"code:controller:demo:src/graphql/flows -> contract:endpoint:demo:mutation:/setshopmodule",
		"code:controller:demo:src/graphql/flows -> contract:endpoint:demo:query:/shopflows",
	}
	if strings.Join(exposes, "|") != strings.Join(want, "|") {
		t.Errorf("EXPOSES_ENDPOINT = %v, want %v", exposes, want)
	}
	calls := cgEdges(t, s)
	from := "code:provider:demo:src/graphql/ops"
	if line := calls[from+" -> contract:endpoint:demo:query:/shopflows"]; line != 1 {
		t.Errorf("client call of shopFlows: line %d, edges %v", line, calls)
	}
	if line := calls[from+" -> contract:endpoint:demo:mutation:/setshopmodule"]; line != 2 {
		t.Errorf("client call of setShopModule: line %d, edges %v", line, calls)
	}
	// evidence of the declared field is the line of its name
	eps, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	lines := map[string][]int{}
	for _, e := range eps {
		ev, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, r := range ev {
			lines[e.ToNodeKey] = append(lines[e.ToNodeKey], r.LineStart)
		}
	}
	if got := lines["contract:endpoint:demo:query:/shopflows"]; len(got) != 1 || got[0] != 3 {
		t.Errorf("shopFlows evidence lines = %v, want [3]", got)
	}
	if got := lines["contract:endpoint:demo:mutation:/setshopmodule"]; len(got) != 1 || got[0] != 7 {
		t.Errorf("setShopModule evidence lines = %v, want [7]", got)
	}
	// the call of a field the server no longer has links to no active server endpoint
	if n, _ := s.GetNodeByKey("contract:endpoint:demo:query:/removedfield"); n != nil && n.Status == "active" {
		t.Errorf("a field nobody declares became an active endpoint: %+v", n)
	}
	if len(ledgerRowsOf(g, CodeEpGQLField)) != 1 {
		t.Errorf("%s rows = %d, want 1 (the model claim merged)", CodeEpGQLField, len(ledgerRowsOf(g, CodeEpGQLField)))
	}
}

// A structural-only scan or a refresh resolves before the config pass has installed its table: the declared
// passes (server fields, client operations, SDK hosts) still state their endpoints and calls.
func TestServerGraphQL_DeclaredPassesRunWithoutAConfigTable(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/flows.ts":    sgServer,
		"src/graphql/ops.graphql": sgClient,
		"src/graphql/builder.ts":  sgBuilderFile,
		"src/pay.ts":              "import Stripe from 'stripe';\nexport const stripe = new Stripe('k', {});\n",
	})
	_, s, _ := resolveFiles(t, nil,
		srcFacts{"src/graphql/flows.ts", []Fact{}},
		srcFacts{"src/graphql/ops.graphql", []Fact{}},
		srcFacts{"src/pay.ts", []Fact{}},
	)
	for _, k := range []string{"contract:endpoint:demo:query:/shopflows", "contract:endpoint:demo:mutation:/setshopmodule"} {
		if n, _ := s.GetNodeByKey(k); n == nil || n.Status != "active" {
			t.Errorf("server endpoint %s = %+v, want active", k, n)
		}
	}
	calls := cgEdges(t, s)
	if line := calls["code:provider:demo:src/graphql/ops -> contract:endpoint:demo:query:/shopflows"]; line != 1 {
		t.Errorf("client call of shopFlows: line %d, edges %v", line, calls)
	}
	found := false
	for _, e := range activeEdgesOf(t, s, "CALLS_SERVICE") {
		if strings.Contains(e, "src/pay") {
			found = true
		}
	}
	if !found {
		t.Errorf("the SDK call of src/pay.ts is missing: %v", activeEdgesOf(t, s, "CALLS_SERVICE"))
	}
}

func TestServerGraphQL_UnrelatedReceiverDeclaresNothing(t *testing.T) {
	sgWant(t, "search.queryField('sku', (t) => x)\n"+
		"index.mutationFields((t) => ({ nope: t.field({}) }))\n"+
		"b.queryField('real', (t) => x)\n",
		"QUERY /real @3")
}

func TestServerGraphQL_NestedShadowedParameterIsNotTheRoots(t *testing.T) {
	sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n    t.field('own', {})\n"+
		"    rows.forEach((t) => {\n      t.field('inner', {})\n    })\n    t.field('after', {})\n  },\n})\n",
		"QUERY /own @4", "QUERY /after @8")
}

func TestServerGraphQL_BuilderComesFromAnImportAndAWrapper(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/wrap.ts":    "export const wrap = (b, n) => b;\n",
		"src/graphql/a.ts":       "import { builder as base } from './builder';\nimport { wrap } from './wrap';\nconst b = wrap(base, 'a');\nb.queryField('viaWrapper', (t) => x)\nbase.queryField('viaAlias', (t) => x)\nother.queryField('nope', (t) => x)\n",
		"src/graphql/c.ts":       "import { builder } from './elsewhere';\nbuilder.queryField('unbound', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	got := func(file string) string {
		var out []string
		for _, x := range serverGraphQLFields(g.codeFile(file), cfg, g.srvBindings(file, cfg)) {
			out = append(out, x.Name)
		}
		return strings.Join(out, ",")
	}
	if a := got("src/graphql/a.ts"); a != "viaWrapper,viaAlias" {
		t.Errorf("a.ts fields = %q", a)
	}
	if c := got("src/graphql/c.ts"); c != "" {
		t.Errorf("c.ts imports a builder from a file that is not there: fields = %q", c)
	}
}

// Only builder.ts changes, and it stops being a builder: the unchanged fields.ts, which is not read again,
// no longer declares /sku.
func TestServerGraphQL_BuilderStopsBeingOneWithoutRereadingTheFields(t *testing.T) {
	r := cgiStart(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/fields.ts":  "import { builder } from './builder';\nbuilder.queryField('sku', (t) => t.field({}));\n",
	})
	const key = "contract:endpoint:demo:query:/sku"
	if n, _ := r.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Fatalf("/sku = %+v, want active", n)
	}
	plain := "export const builder = {};\n"
	r.next(map[string]*string{"src/graphql/builder.ts": &plain})
	if n, _ := r.s.GetNodeByKey(key); n != nil && n.Status == "active" {
		t.Errorf("/sku stays active although its builder is no builder: %+v", n)
	}
	eps := activeEdgesOf(t, r.s, "EXPOSES_ENDPOINT")
	for _, e := range eps {
		if strings.HasSuffix(e, key) {
			t.Errorf("EXPOSES_ENDPOINT to /sku stays active: %v", eps)
		}
	}
	// and it comes back with the builder
	r.next(map[string]*string{"src/graphql/builder.ts": func() *string { s := sgBuilderFile; return &s }()})
	if n, _ := r.s.GetNodeByKey(key); n == nil || n.Status != "active" {
		t.Errorf("/sku after the builder returned = %+v, want active", n)
	}
}

// a function that receives the builder binds it only when it gives the builder back
func TestServerGraphQL_WrapperThatDoesNotReturnTheBuilderBindsNothing(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/wrap.ts": "export function proxied<B extends object>(builder: B, s: string): B { return new Proxy(builder, {}); }\n" +
			"export function same(builder, s) { return builder; }\n" +
			"export const arrow = (builder, s) => builder;\n" +
			"export function makeSearchIndex(builder) { register(builder); return { size: 1 }; }\n",
		"src/graphql/a.ts": "import { builder } from './builder';\nimport { proxied, same, arrow, makeSearchIndex } from './wrap';\n" +
			"const p = proxied(builder, 'p');\nconst s = same(builder, 's');\nconst a = arrow(builder, 'a');\nconst m = makeSearchIndex(builder);\n" +
			"p.queryField('viaProxy', (t) => x)\ns.queryField('viaSame', (t) => x)\na.queryField('viaArrow', (t) => x)\nm.queryField('viaIndex', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	var out []string
	for _, x := range serverGraphQLFields(g.codeFile("src/graphql/a.ts"), cfg, g.srvBindings("src/graphql/a.ts", cfg)) {
		out = append(out, x.Name)
	}
	if got := strings.Join(out, ","); got != "viaProxy,viaSame,viaArrow" {
		t.Errorf("fields = %q, want viaProxy,viaSame,viaArrow", got)
	}
}

// a wrapper that lives in a package the scan does not read stays a wrapper
func TestServerGraphQL_WrapperFromAnUnreadPackageStaysAWrapper(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/a.ts":       "import { builder } from './builder';\nimport { agentSurfaceBuilder } from '@okeep/agent-server/graphql';\nconst b = agentSurfaceBuilder(builder, 'x');\nb.queryField('wrapped', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	var out []string
	for _, x := range serverGraphQLFields(g.codeFile("src/graphql/a.ts"), cfg, g.srvBindings("src/graphql/a.ts", cfg)) {
		out = append(out, x.Name)
	}
	if got := strings.Join(out, ","); got != "wrapped" {
		t.Errorf("fields = %q, want wrapped", got)
	}
}

// a named function inside definition(t) has a t of its own
func TestServerGraphQL_NestedNamedFunctionHasItsOwnParameter(t *testing.T) {
	sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n    t.field('own', {})\n"+
		"    function helper(t) {\n      t.field('inner', {})\n    }\n"+
		"    const h2 = (t) => {\n      t.field('inner2', {})\n    }\n    t.field('after', {})\n  },\n})\n",
		"QUERY /own @4", "QUERY /after @11")
}

// an import alias of a Nexus declaration is the declaration
func TestServerGraphQL_NexusImportAlias(t *testing.T) {
	writeTree(t, map[string]string{"schema.ts": "import { extendType as extend, queryField as qf } from 'nexus';\n" +
		"extend({\n  type: 'Query',\n  definition(t) { t.field('aliased', {}) },\n})\nqf('direct', { type: 'X' })\n"})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	var out []string
	for _, x := range serverGraphQLFields(g.codeFile("schema.ts"), cfg, g.srvBindings("schema.ts", cfg)) {
		out = append(out, x.Name)
	}
	if got := strings.Join(out, ","); got != "aliased,direct" {
		t.Errorf("fields = %q, want aliased,direct", got)
	}
}

// a builder import chain cut at the depth limit is not remembered as the answer of the files it passed
func TestServerGraphQL_CutImportChainIsNotCached(t *testing.T) {
	files := map[string]string{"src/g/f0.ts": sgBuilderFile}
	for i := 1; i <= 7; i++ {
		files[fmt.Sprintf("src/g/f%d.ts", i)] = fmt.Sprintf("import { builder } from './f%d';\nexport { builder };\n", i-1)
	}
	files["src/g/use.ts"] = "import { builder } from './f2';\nbuilder.queryField('near', (t) => x)\n"
	files["src/g/far.ts"] = "import { builder } from './f7';\nbuilder.queryField('far', (t) => x)\n"
	writeTree(t, files)
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	names := func(file string) string {
		var out []string
		for _, x := range serverGraphQLFields(g.codeFile(file), cfg, g.srvBindings(file, cfg)) {
			out = append(out, x.Name)
		}
		return strings.Join(out, ",")
	}
	// asked first about the far file (cut), then the near one: the near answer must not depend on the order
	_ = names("src/g/far.ts")
	if got := names("src/g/use.ts"); got != "near" {
		t.Errorf("near fields after a cut lookup = %q, want near", got)
	}
}

// a file reached first at the end of a long import chain (cut short there) must not leave its short answer
// behind for the file that imports it directly, whichever import is read first
func TestServerGraphQL_BuilderFoundThroughSharedFileInEitherImportOrder(t *testing.T) {
	for _, chainFirst := range []bool{true, false} {
		files := map[string]string{
			"src/g/b0.ts":     sgBuilderFile,
			"src/g/s1.ts":     "import { builder } from './b0';\nexport { builder };\n",
			"src/g/shared.ts": "import { builder } from './s1';\nexport { builder };\n",
			"src/g/c3.ts":     "import { builder } from './shared';\nexport { builder };\n",
			"src/g/c2.ts":     "import { builder } from './c3';\nexport { builder };\n",
			"src/g/c1.ts":     "import { builder } from './c2';\nexport { builder };\n",
		}
		chain := "import { builder as viaChain } from './c1';\n"
		direct := "import { builder } from './shared';\n"
		imports := direct + chain
		if chainFirst {
			imports = chain + direct
		}
		files["src/g/use.ts"] = imports + "builder.queryField('direct', (t) => x)\n"
		writeTree(t, files)
		g, _ := newTwinGraph(t)
		cfg := lexicon.Default().Calls.GraphQLServer
		var out []string
		for _, x := range serverGraphQLFields(g.codeFile("src/g/use.ts"), cfg, g.srvBindings("src/g/use.ts", cfg)) {
			out = append(out, x.Name)
		}
		if got := strings.Join(out, ","); got != "direct" {
			t.Errorf("chainFirst=%v: fields = %q, want direct", chainFirst, got)
		}
	}
}

// a builder passed to a function whose result is another function's: nested returns are not the wrapper's
func TestServerGraphQL_NestedReturnIsNotTheWrappersOwn(t *testing.T) {
	writeTree(t, map[string]string{
		"src/graphql/builder.ts": sgBuilderFile,
		"src/graphql/wrap.ts": "export function makeSearchIndex(builder) {\n  function helper() { return builder; }\n  const each = (x) => { return builder; };\n  return { size: helper() };\n}\n" +
			"export const bare = builder => builder;\nexport const paren = (builder) => builder;\n" +
			"export const block = (builder) => { register(); return builder; };\n" +
			"export function noReturn(builder) { builder.x(); }\n",
		"src/graphql/a.ts": "import { builder } from './builder';\nimport { makeSearchIndex, bare, paren, block, noReturn } from './wrap';\n" +
			"const i = makeSearchIndex(builder);\nconst b1 = bare(builder);\nconst b2 = paren(builder);\nconst b3 = block(builder);\nconst n = noReturn(builder);\n" +
			"i.queryField('viaIndex', (t) => x)\nb1.queryField('viaBare', (t) => x)\nb2.queryField('viaParen', (t) => x)\nb3.queryField('viaBlock', (t) => x)\nn.queryField('viaNoReturn', (t) => x)\n",
	})
	g, _ := newTwinGraph(t)
	cfg := lexicon.Default().Calls.GraphQLServer
	var out []string
	for _, x := range serverGraphQLFields(g.codeFile("src/graphql/a.ts"), cfg, g.srvBindings("src/graphql/a.ts", cfg)) {
		out = append(out, x.Name)
	}
	if got := strings.Join(out, ","); got != "viaBare,viaParen,viaBlock" {
		t.Errorf("fields = %q, want viaBare,viaParen,viaBlock", got)
	}
}

// a helper declared as the last thing in definition(t) has a t of its own
func TestServerGraphQL_NestedHelperAtTheEndOfTheCallback(t *testing.T) {
	sgWant(t, "extendType({\n  type: 'Query',\n  definition(t) {\n    t.field('own', {})\n    function helper(t) { t.field('inner', {}) }\n  },\n})\n"+
		"extendType({ type: 'Mutation', definition: (t) => { t.field('a', {}); const h = (t) => { t.field('b', {}) } } })\n"+
		"extendType({ type: 'Query', definition(t) { function helper(t) { t.field('inner', {}) }}})\n",
		"QUERY /own @4", "MUTATION /a @8")
}
