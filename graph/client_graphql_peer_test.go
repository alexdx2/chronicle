package graph

import (
	"strings"
	"testing"
)

const cgpDoc = "mutation CreateDashboardView($n: String!) { createDashboardView(name: $n) { id } }\n" +
	"query ListWidgets { listWidgets { id } }\n" +
	"query LoadMenu { loadMenu { id } }\n"

const cgpPage = "import { useListWidgetsQuery, SaveWidgetConfigDocument } from '../generated';\n" +
	"import { ToastService } from './toast';\n" +
	"export function P() { useListWidgetsQuery(); return client.mutate({ mutation: SaveWidgetConfigDocument }); }\n"

func cgpResolve(t *testing.T, targets ...string) (*Graph, []string) {
	t.Helper()
	files := map[string]string{
		"crm/src/lib/ops.graphql":  cgpDoc,
		"crm/src/pages/editor.tsx": cgpPage,
		"crm/src/pages/other.tsx":  "export const x = 1;\n",
		"crm/src/pages/stripe.tsx": "export const y = 2;\n",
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

func TestCallsService_GraphQLOperationNameIsNoExternalSystem(t *testing.T) {
	g, ext := cgpResolve(t, "CreateDashboardView", "LoadMenu", "ListWidgets", "SaveWidgetConfig", "BillingGateway")
	if len(ext) != 1 || !strings.HasSuffix(ext[0], "billing-gateway") {
		t.Errorf("external systems = %v, want only billing-gateway", ext)
	}
	if got := len(ledgerRowsOf(g, CodeCallGQLOperation)); got != 4 {
		t.Errorf("%s rows = %d, want 4 (operation defined, hook imported, document imported); ext %v", CodeCallGQLOperation, got, ext)
	}
}

func TestCallsService_NonOperationPascalNameStillMints(t *testing.T) {
	_, ext := cgpResolve(t, "BillingGateway")
	if len(ext) != 1 {
		t.Errorf("external systems = %v, want BillingGateway", ext)
	}
}
