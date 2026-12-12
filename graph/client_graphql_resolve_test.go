package graph

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

const cgResolver = `import { Resolver, Query, Mutation } from '@nestjs/graphql';

@Resolver()
export class AdminResolver {
  @Query()
  isPlatformAdmin(): boolean { return true; }

  @Mutation()
  setMerchantPlan(): boolean { return true; }
}
`

const cgOpsFile = "# client operations\n" +
	"query IsPlatformAdmin { isPlatformAdmin }\n" +
	"query Other { notServed { id } }\n"

const cgPage = "import { useMutation, gql } from '@apollo/client';\n" +
	"\n" +
	"const SET_MERCHANT_PLAN = gql`\n" +
	"  mutation SetMerchantPlan($id: ID!, $plan: String!) {\n" +
	"    setMerchantPlan(id: $id, plan: $plan) { id }\n" +
	"  }\n" +
	"`;\n" +
	"export function Page() { useMutation(SET_MERCHANT_PLAN); return null; }\n"

func cgEdges(t *testing.T, s *store.Store) map[string]int {
	t.Helper()
	out := map[string]int{}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})
	for _, e := range edges {
		if !e.Active {
			continue
		}
		ev, _ := s.ListEvidenceByEdge(e.EdgeID)
		for _, r := range ev {
			out[e.FromNodeKey+" -> "+e.ToNodeKey] = r.LineStart
		}
	}
	return out
}

func cgResolve(t *testing.T) (map[string]int, *store.Store) {
	t.Helper()
	return cgResolveWith(t, ResolveOptions{})
}

func cgResolveWith(t *testing.T, opts ResolveOptions) (map[string]int, *store.Store) {
	t.Helper()
	files := map[string]string{
		"api/src/admin.resolver.ts":             cgResolver,
		"crm/src/lib/graphql/admin.graphql":     cgOpsFile,
		"crm/src/components/AdminMerchants.tsx": cgPage,
	}
	cfg := w13Cfg(t, files)
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	for _, f := range []srcFacts{
		{"api/src/admin.resolver.ts", []Fact{
			{Kind: "endpoint", Method: "QUERY", Target: "/isPlatformAdmin", From: "AdminResolver", FromType: "controller"},
			{Kind: "endpoint", Method: "MUTATION", Target: "/setMerchantPlan", From: "AdminResolver", FromType: "controller"},
		}},
		// the model judged both client files to hold no runtime architecture
		{"crm/src/lib/graphql/admin.graphql", []Fact{}},
		{"crm/src/components/AdminMerchants.tsx", []Fact{}},
	} {
		b, _ := json.Marshal(f.facts)
		if _, err := g.SaveFileExtraction(revID, "demo", f.path, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractionsWithOptions("demo", revID, opts); err != nil {
		t.Fatal(err)
	}
	return cgEdges(t, s), s
}

func TestClientGraphQL_OperationsLinkToTheResolversEndpoints(t *testing.T) {
	edges, s := cgResolve(t)
	opsFrom := "code:provider:demo:crm/src/lib/graphql/admin"
	pageFrom := "code:provider:demo:crm/src/components/admin-merchants"
	wantQuery := "contract:endpoint:demo:query:/isplatformadmin"
	wantMutation := "contract:endpoint:demo:mutation:/setmerchantplan"
	for _, n := range []string{wantQuery, wantMutation} {
		if node, _ := s.GetNodeByKey(n); node == nil || node.Status != "active" {
			t.Fatalf("server endpoint %s = %+v, want active", n, node)
		}
	}
	if got, ok := edges[opsFrom+" -> "+wantQuery]; !ok || got != 2 {
		t.Errorf("edge of the .graphql file to %s: line %d (found %v), want line 2; edges %v", wantQuery, got, ok, edges)
	}
	if got, ok := edges[pageFrom+" -> "+wantMutation]; !ok || got != 5 {
		t.Errorf("edge of the .tsx file to %s: line %d (found %v), want line 5; edges %v", wantMutation, got, ok, edges)
	}
}

func TestClientGraphQL_UnservedOperationMintsNoServedEndpoint(t *testing.T) {
	_, s := cgResolve(t)
	n, _ := s.GetNodeByKey("contract:endpoint:demo:query:/notserved")
	if n != nil && n.Status == "active" {
		t.Errorf("an operation nobody serves became an active endpoint: %+v", n)
	}
}

func TestClientGraphQL_ResolveIsDeterministic(t *testing.T) {
	render := func() string {
		edges, _ := cgResolve(t)
		var rows []string
		for k, line := range edges {
			rows = append(rows, k+"@"+itoa(line))
		}
		sort.Strings(rows)
		return strings.Join(rows, "\n")
	}
	a, b := render(), render()
	if a == "" || a != b {
		t.Errorf("two resolves differ:\n%s\n---\n%s", a, b)
	}
}

func TestClientGraphQL_DeterministicResolveLinksAndMintsNothing(t *testing.T) {
	edges, s := cgResolveWith(t, ResolveOptions{Deterministic: true})
	if _, ok := edges["code:provider:demo:crm/src/lib/graphql/admin -> contract:endpoint:demo:query:/isplatformadmin"]; !ok {
		t.Errorf("no edge of the .graphql file to the served query; edges %v", edges)
	}
	if _, ok := edges["code:provider:demo:crm/src/components/admin-merchants -> contract:endpoint:demo:mutation:/setmerchantplan"]; !ok {
		t.Errorf("no edge of the .tsx file to the served mutation; edges %v", edges)
	}
	if n, _ := s.GetNodeByKey("contract:endpoint:demo:query:/notserved"); n != nil {
		t.Errorf("deterministic resolve minted a node for an operation nobody serves: %+v", n)
	}
	if len(edges) != 2 {
		t.Errorf("edges = %v, want the two served operations only", edges)
	}
}
