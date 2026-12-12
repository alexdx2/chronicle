package graph

import (
	"encoding/json"

	"github.com/alexdx2/chronicle-core/store"
	"strings"
	"testing"
)

const cgpDoc = "mutation CreateDashboardView($n: String!) { createDashboardView(name: $n) { id } }\n" +
	"query ListWidgets { listWidgets { id } }\n" +
	"query LoadMenu { loadMenu { id } }\n" +
	"query Stripe { stripeInfo { id } }\n" +
	"mutation SaveWidgetConfig { saveWidgetConfig }\n"

// the editor imports CreateDashboardView by name, a hook and a document of ListWidgets and SaveWidgetConfig
const cgpPage = "import { CreateDashboardView, useListWidgetsQuery, SaveWidgetConfigDocument } from '../generated';\n" +
	"import { ToastService } from './toast';\n" +
	"export function P() { useListWidgetsQuery(); return client.mutate({ mutation: SaveWidgetConfigDocument }); }\n"

func cgpResolve(t *testing.T, page string, targets ...string) (*Graph, []string) {
	t.Helper()
	files := map[string]string{
		"crm/src/lib/ops.graphql":  cgpDoc,
		"crm/src/pages/editor.tsx": page,
		"crm/src/pages/other.tsx":  "export const x = 1;\n",
	}
	cfg := w13Cfg(t, files)
	var facts []Fact
	for _, tg := range targets {
		facts = append(facts, Fact{Kind: "calls_service", From: "Editor", FromType: "provider", To: tg})
	}
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"crm/src/lib/ops.graphql", []Fact{}},
		srcFacts{"crm/src/pages/editor.tsx", facts},
	)
	return g, externalNames(t, s)
}

func hasExternal(ext []string, suffix string) bool {
	for _, e := range ext {
		if strings.HasSuffix(e, suffix) {
			return true
		}
	}
	return false
}

func TestCallsService_OperationTheFileUsesIsNoExternalSystem(t *testing.T) {
	g, ext := cgpResolve(t, cgpPage, "CreateDashboardView", "ListWidgets", "SaveWidgetConfig", "BillingGateway")
	if len(ext) != 1 || !hasExternal(ext, "billing-gateway") {
		t.Errorf("external systems = %v, want only billing-gateway", ext)
	}
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 3 {
		t.Errorf("%s rows = %d, want 3 (imported by name, hook, document); ext %v", CodeCallGQLOperation, got, ext)
	}
}

// an operation some other file's document defines says nothing about this file
func TestCallsService_BareIndexHitInAnUnrelatedFileStays(t *testing.T) {
	_, ext := cgpResolve(t, "export const y = 2;\n", "Stripe", "LoadMenu")
	if !hasExternal(ext, "stripe") || !hasExternal(ext, "load-menu") {
		t.Errorf("external systems = %v, want stripe and load-menu to stay", ext)
	}
}

// a target that is itself the generated form of an operation is that operation when the file brings it in
func TestCallsService_GeneratedFormTargetNeedsTheFileToImportIt(t *testing.T) {
	page := "import { ListWidgetsDocument, useListWidgetsLazyQuery } from '../generated';\nexport const y = [ListWidgetsDocument, useListWidgetsLazyQuery];\n"
	g, ext := cgpResolve(t, page, "ListWidgetsDocument", "useListWidgetsLazyQuery", "useUnknownThingQuery")
	if hasExternal(ext, "list-widgets-document") || hasExternal(ext, "use-list-widgets-lazy-query") {
		t.Errorf("a generated form the file imports became an external system: %v", ext)
	}
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 2 {
		t.Errorf("%s rows = %d, want 2; ext %v", CodeCallGQLOperation, got, ext)
	}
	// the same target in a file that imports nothing is no evidence about the operation
	_, ext = cgpResolve(t, "export const y = 2;\n", "ListWidgetsDocument")
	if !hasExternal(ext, "list-widgets-document") {
		t.Errorf("a generated-form target of a file that does not import it was suppressed: %v", ext)
	}
}

// a type that merely shares the generated name is no use of the operation
func TestCallsService_TypeOnlyReferenceIsNoUse(t *testing.T) {
	page := "import { ListWidgetsQuery } from '../generated';\nexport type R = ListWidgetsQuery;\n"
	_, ext := cgpResolve(t, page, "ListWidgets")
	if !hasExternal(ext, "list-widgets") {
		t.Errorf("a type-only reference suppressed the call: %v", ext)
	}
}

// a name the graph knows as a service stays a service, whatever a document and the file's imports say
func TestCallsService_KnownServiceIsNotSuppressed(t *testing.T) {
	files := map[string]string{
		"crm/src/lib/ops.graphql":  cgpDoc,
		"crm/src/pages/editor.tsx": "import { Stripe } from '../generated';\nexport const y = Stripe;\n",
	}
	cfg := w13Cfg(t, files)
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	if _, err := s.UpsertNode(store.NodeRow{NodeKey: "service:service:demo:stripe", Layer: "service", NodeType: "service", DomainKey: "demo", Name: "stripe",
		Status: "active", FirstSeenRevisionID: revID, LastSeenRevisionID: revID, Confidence: 1, Freshness: 1, TrustScore: 1, Metadata: "{}"}); err != nil {
		t.Fatal(err)
	}
	for p, facts := range map[string][]Fact{
		"crm/src/lib/ops.graphql":  {},
		"crm/src/pages/editor.tsx": {{Kind: "calls_service", From: "Editor", FromType: "provider", To: "Stripe"}},
	} {
		b, _ := json.Marshal(facts)
		if _, err := g.SaveFileExtraction(revID, "demo", p, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractions("demo", revID); err != nil {
		t.Fatal(err)
	}
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 0 {
		t.Errorf("a known service was suppressed as an operation (%d rows)", got)
	}
	if edges := activeEdgesOf(t, s, "CALLS_SERVICE"); len(edges) != 1 || !strings.HasSuffix(edges[0], "service:service:demo:stripe") {
		t.Errorf("CALLS_SERVICE = %v, want the edge to the stripe service", edges)
	}
}

// an inline `type` specifier brings no value: a type alias of it is no use of the operation (the name is
// still an import, which the peer gate reads as a code reference, so the gate under test is the ledger row)
func TestCallsService_InlineTypeImportIsNoUse(t *testing.T) {
	page := "import { type ListWidgetsDocument } from './types';\nexport type R = ListWidgetsDocument;\n"
	g, _ := cgpResolve(t, page, "ListWidgetsDocument")
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 0 {
		t.Errorf("an inline type import was taken for a use of the operation: %d rows", got)
	}
	// imported by value but only named in a type alias: no value reference either
	page = "import { ListWidgetsDocument } from '../generated';\nexport type R = ListWidgetsDocument;\n"
	g, _ = cgpResolve(t, page, "ListWidgetsDocument")
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 0 {
		t.Errorf("a type alias alone was taken for a use of the operation: %d rows", got)
	}
	// the value reference makes it one
	page = "import { ListWidgetsDocument } from '../generated';\nexport const y = [ListWidgetsDocument];\n"
	g, _ = cgpResolve(t, page, "ListWidgetsDocument")
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 1 {
		t.Errorf("a value use was not taken for a use of the operation: %d rows", got)
	}
}

// the name the ledger states for a call does not depend on map order
func TestCallsService_OperationReasonIsDeterministic(t *testing.T) {
	page := "import { ListWidgetsDocument, useListWidgetsQuery, useListWidgetsLazyQuery, useListWidgetsSuspenseQuery } from '../generated';\n" +
		"export const y = [ListWidgetsDocument, useListWidgetsQuery, useListWidgetsLazyQuery, useListWidgetsSuspenseQuery];\n"
	var first string
	for i := 0; i < 20; i++ {
		g, _ := cgpResolve(t, page, "ListWidgets")
		var all []string
		for _, r := range ledgerRowsOf(g, CodeCallGQLOperation) {
			all = append(all, r.Detail)
		}
		got := strings.Join(all, "|")
		if i == 0 {
			first = got
		} else if got != first {
			t.Fatalf("ledger differs between runs:\n%s\n%s", first, got)
		}
	}
}
