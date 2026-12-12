package graph

import (
	"fmt"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

func parseOps(t *testing.T, src string) []string {
	t.Helper()
	cfg := lexicon.Default().Calls.GraphQLDocuments
	var out []string
	for _, op := range ParseClientOperations(src, 1, cfg.Operations, cfg.SkipFields) {
		out = append(out, fmt.Sprintf("%s %s@%d", op.Method, op.Field, op.Line))
	}
	return out
}

func wantOps(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("operations = %v, want %v", got, want)
	}
}

func TestClientOps_MultiOperationFile(t *testing.T) {
	src := `query IsPlatformAdmin { isPlatformAdmin }
query GlobalAssets($where: AssetFilterInput, $skip: Int) { globalAssets(where: $where, skip: $skip) { assets { id } total } }
mutation CreateGlobalAsset($data: CreateAssetInput!) { createGlobalAsset(data: $data) { id } }
subscription OnAsset {
  assetChanged { id }
}
`
	wantOps(t, parseOps(t, src), "QUERY isPlatformAdmin@1", "QUERY globalAssets@2", "MUTATION createGlobalAsset@3", "SUBSCRIPTION assetChanged@5")
}

func TestClientOps_AliasesAndSeveralRootFields(t *testing.T) {
	src := `query Both {
  me: currentUser { id }
  other: user(id: "1") { id }
  __typename
  ...RootFrag
  plain
}
`
	wantOps(t, parseOps(t, src), "QUERY currentUser@2", "QUERY user@3", "QUERY plain@6")
}

func TestClientOps_ArgumentsWithNestedBracesAndStrings(t *testing.T) {
	src := `mutation Create {
  createThing(input: {name: "a } ) { b", tags: ["x", "y"], nested: {k: {z: 1}}}, flag: true) @include(if: $x) {
    id
    child { deeper }
  }
  second(note: """block } string
with { braces""") { id }
}`
	wantOps(t, parseOps(t, src), "MUTATION createThing@2", "MUTATION second@6")
}

func TestClientOps_CommentsAreIgnored(t *testing.T) {
	src := `# query Fake { nope }
query Real { # trailing { brace
  # hidden
  real(x: 1) # another }
  second
}
`
	wantOps(t, parseOps(t, src), "QUERY real@4", "QUERY second@5")
}

func TestClientOps_AnonymousAndShorthand(t *testing.T) {
	wantOps(t, parseOps(t, "{ viewer { id } stats }"), "QUERY viewer@1", "QUERY stats@1")
	wantOps(t, parseOps(t, "query { a }\nmutation ($id: ID!) { b(id: $id) }"), "QUERY a@1", "MUTATION b@2")
	wantOps(t, parseOps(t, "query Q($a: Int = 3) @live { a }"), "QUERY a@1")
}

func TestClientOps_InlineFragmentOnRootType(t *testing.T) {
	src := `query Q {
  ... on Query { viaInline }
  ... @include(if: true) { viaDirective }
  direct
}`
	wantOps(t, parseOps(t, src), "QUERY viaInline@2", "QUERY viaDirective@3", "QUERY direct@4")
}

func TestClientOps_SchemaAndFragmentsGiveNoCalls(t *testing.T) {
	src := `"""The root"""
type Query {
  isPlatformAdmin: Boolean!
  users(first: Int): [User!]!
}
extend type Mutation { renameThing(id: ID!): Thing }
schema { query: Query mutation: Mutation }
input CreateAssetInput { name: String! }
enum Role { ADMIN USER }
interface Node { id: ID! }
union Result = A | B
scalar Date
directive @live on QUERY
fragment UserBits on User { id name }
`
	wantOps(t, parseOps(t, src))
}

func TestClientOps_BracelessDefinitionBeforeOperation(t *testing.T) {
	src := "scalar Date\nunion U = A | B\nquery Q { afterScalar }\n"
	wantOps(t, parseOps(t, src), "QUERY afterScalar@3")
	wantOps(t, parseOps(t, "\xef\xbb\xbfquery Q { withBom }"), "QUERY withBom@1")
}

func TestClientOps_FragmentThenOperation(t *testing.T) {
	src := "fragment F on User { id }\nquery Q { user { ...F } }\n"
	wantOps(t, parseOps(t, src), "QUERY user@2")
}

func templateOps(t *testing.T, file, src string) []string {
	t.Helper()
	var out []string
	for _, op := range clientOperations(lexicon.Default(), file, src, nil) {
		out = append(out, fmt.Sprintf("%s %s@%d", op.Method, op.Field, op.Line))
	}
	return out
}

func TestClientOps_GqlTagInTSXHasSourceLines(t *testing.T) {
	src := "import { useQuery, useMutation, gql } from '@apollo/client';\n" +
		"\n" +
		"const SET_MERCHANT_PLAN = gql`\n" +
		"  mutation SetMerchantPlan($id: ID!, $plan: String!) { setMerchantPlan(id: $id, plan: $plan) { id } }\n" +
		"`;\n" +
		"\n" +
		"export const Q = gql`query Merchants { merchants { id } }`;\n" +
		"const Many = graphql(`\n" +
		"  query Two {\n" +
		"    first\n" +
		"    second(arg: \"`\")\n" +
		"  }\n" +
		"`);\n" +
		"// const Old = gql`query Gone { gone }`;\n" +
		"export function Page() { return <div/>; }\n"
	wantOps(t, templateOps(t, "src/Admin.tsx", src),
		"MUTATION setMerchantPlan@4", "QUERY merchants@7", "QUERY first@10", "QUERY second@11")
}

func TestClientOps_InterpolationInsideRootNameIsSkipped(t *testing.T) {
	src := "const A = gql`\n  query Q {\n    ${field}(id: 1) { id }\n    get${Name} { id }\n    fine { ...F }\n  }\n  ${FRAG}\n`;\n" +
		"const B = gql`\n  query R { stable(id: ${id}) { id } }\n  ${Frag}\n`;\n"
	wantOps(t, templateOps(t, "a.ts", src), "QUERY fine@5", "QUERY stable@10")
}

func TestClientOps_ServerSDLInTemplateAndNonOperationTags(t *testing.T) {
	src := "const typeDefs = gql`\n  type Query { hello: String }\n`;\nconst x = notgql`query Q { a }`;\nconst y = foo.gql`query Q { a }`;\nconst u = `${base}/api/graphql`;\nconst v = `x` + '/graphql' + `{ field }`;\n"
	wantOps(t, templateOps(t, "server.ts", src))
}

func TestClientOps_UnknownExtensionIsNoDocument(t *testing.T) {
	wantOps(t, templateOps(t, "notes.md", "query Q { a }"))
	wantOps(t, templateOps(t, "ops.gql", "query Q { a }"), "QUERY a@1")
}

func TestClientOps_Deterministic(t *testing.T) {
	src := "query A { x y }\nmutation B { z }\n"
	a, b := parseOps(t, src), parseOps(t, src)
	wantOps(t, a, b...)
}

func TestClientOps_TagAtColumnZeroAfterANewline(t *testing.T) {
	for name, src := range map[string]string{
		"first line":    "gql`query Q { a }`",
		"after newline": "\ngql`query Q { a }`",
		"after blank":   "const x = 1;\n\ngql`query Q { a }`;\n",
		"call form":     "\ngraphql(`query Q { a }`)",
		"crlf":          "x;\r\ngql`query Q { a }`",
		"back to back":  "gql`query A { a }`\ngql`query B { b }`",
	} {
		got := templateOps(t, "x.ts", src)
		if len(got) == 0 {
			t.Errorf("%s: no operation found", name)
		}
	}
	wantOps(t, templateOps(t, "x.ts", "x;\n\ngql`query Q { a }`"), "QUERY a@3")
	wantOps(t, templateOps(t, "x.ts", "gql`query A { a }`\ngql`query B { b }`"), "QUERY a@1", "QUERY b@2")
}

func TestClientOps_TagInABlockCommentIsNoDocument(t *testing.T) {
	src := "/*\ngql`query Gone { gone }`\n*/\nconst a = gql`query Real { real }`;\n"
	lx := lexicon.Default()
	f := lexis.Scan("a.ts", []byte(src), nil)
	var got []string
	for _, op := range clientOperations(lx, "a.ts", src, f.Mask) {
		got = append(got, op.Field)
	}
	if strings.Join(got, ",") != "real" {
		t.Errorf("operations = %v", got)
	}
}
