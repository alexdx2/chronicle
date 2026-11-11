package cli

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph/viewmodel"
)

func TestSummary_CountsOnlyDrawnArrows(t *testing.T) {
	v := &viewmodel.View{
		Nodes: []viewmodel.VNode{
			{Key: "a", RenderMode: "card"},
			{Key: "b", RenderMode: "card", Signal: "confidence 60%"},
			{Key: "h", RenderMode: "hidden"},
		},
		Edges: []viewmodel.VEdge{
			{From: "a", To: "b", Signal: "weak"},
			{From: "a", To: "b"},
			{From: "a", To: "h", Signal: "weak"}, // endpoint hidden: not drawn
		},
		Quality: viewmodel.FactQuality{Edges: 4, Structural: 3, Asserted: 1},
	}
	s := viewSummary(v, "c2", "d", "")
	if s["arrows"] != 2 || s["arrow_signals"] != 1 {
		t.Fatalf("arrows=%v arrow_signals=%v want 2, 1", s["arrows"], s["arrow_signals"])
	}
	if q, ok := s["quality"].(viewmodel.FactQuality); !ok || q.Asserted != 1 {
		t.Fatalf("quality missing: %+v", s["quality"])
	}
	if s["signals"] != 1 {
		t.Fatalf("signals=%v", s["signals"])
	}
}
