package viewmodel

import (
	"strings"
	"testing"
)

func countsView(proofs ...EdgeProof) *View {
	e := foldParts(proofs...)
	return &View{Title: "t", Nodes: []VNode{{Key: "a", Name: "A", Type: "service", Layer: "service"}, {Key: "b", Name: "B", Type: "service", Layer: "service"}},
		Edges: []VEdge{e}}
}

// Text and mermaid print the same counts for a folded arrow with unconfirmed
// parts; one marker ("! ") flags the mostly-unconfirmed case in both.
func TestRenderers_FoldedCountsAgreeAndMarkMostlyUnconfirmed(t *testing.T) {
	mostly := countsView(append(repeatProof(ProofStructural, 2), append(repeatProof(ProofAsserted, 7), ProofDerived)...)...)
	txt, mm := RenderText(mostly), RenderMermaid(mostly)
	const want = "! 2 confirmed, 7 unconfirmed, 1 derived"
	for name, out := range map[string]string{"text": txt, "mermaid": mm} {
		if !strings.Contains(out, want) {
			t.Errorf("%s lacks %q:\n%s", name, want, out)
		}
	}
	if !strings.Contains(mm, "-.->") {
		t.Errorf("mostly unconfirmed arrow is not dashed:\n%s", mm)
	}
	minority := countsView(append(repeatProof(ProofStructural, 6), repeatProof(ProofAsserted, 4)...)...)
	txt, mm = RenderText(minority), RenderMermaid(minority)
	for name, out := range map[string]string{"text": txt, "mermaid": mm} {
		if !strings.Contains(out, "6 confirmed, 4 unconfirmed") || strings.Contains(out, "! 6 confirmed") {
			t.Errorf("%s: counts without marker expected:\n%s", name, out)
		}
	}
}
