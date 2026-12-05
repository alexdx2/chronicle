package headless

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph/prompts"
)

func TestBuiltinPacksV2_ConformanceSuitesPass(t *testing.T) {
	specs := prompts.BuiltinPackV2Specs()
	tested := 0
	for _, spec := range specs {
		if len(spec.Conformance) == 0 {
			continue
		}
		tested++
		if err := RunPackConformance(spec, prompts.BuiltinCatalog()); err != nil {
			t.Errorf("conformance failed for %s: %v", spec.ID, err)
		}
	}
	if tested < 4 {
		t.Fatalf("expected at least 4 built-in packs with conformance suites, got %d", tested)
	}
}
