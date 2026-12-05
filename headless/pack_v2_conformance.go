package headless

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alexdx2/chronicle-core/graph/prompts"
)

// RunPackConformance evaluates every conformance case declared on spec against
// SanitizeFactsWithCatalog (including any rules spec adds to cat).
func RunPackConformance(spec *prompts.PackSpecV2, cat *prompts.Catalog) error {
	if spec == nil {
		return fmt.Errorf("conformance: nil spec")
	}
	if cat == nil {
		cat = prompts.BuiltinCatalog()
	}
	cat.AddV2(spec, prompts.SourceProject)
	for _, tc := range spec.Conformance {
		if err := RunPackConformanceCase(tc, cat); err != nil {
			return fmt.Errorf("pack %s case %q: %w", spec.ID, tc.Name, err)
		}
	}
	return nil
}

// RunPackConformanceCase runs one PackConformanceCase through SanitizeFactsWithCatalog
// and asserts MustKeep and MustDrop expectations.
func RunPackConformanceCase(tc prompts.PackConformanceCase, cat *prompts.Catalog) error {
	rawBytes, err := json.Marshal(tc.RawFacts)
	if err != nil {
		return err
	}
	clean, _ := SanitizeFactsWithCatalog(cat, tc.Path, []byte(tc.Content), rawBytes)
	var kept []map[string]any
	if err := json.Unmarshal(clean, &kept); err != nil {
		return fmt.Errorf("unmarshal sanitized facts: %w", err)
	}
	matchesExp := func(f map[string]any, exp prompts.PackFactExpectation) bool {
		str := func(k string) string { v, _ := f[k].(string); return strings.TrimSpace(v) }
		if exp.Kind != "" && !strings.EqualFold(str("kind"), exp.Kind) {
			return false
		}
		if exp.Method != "" && !strings.EqualFold(str("method"), exp.Method) {
			return false
		}
		if exp.Target != "" && str("target") != exp.Target {
			return false
		}
		if exp.To != "" && str("to") != exp.To {
			return false
		}
		if exp.From != "" && str("from") != exp.From {
			return false
		}
		return true
	}
	for _, want := range tc.MustKeep {
		found := false
		for _, f := range kept {
			if matchesExp(f, want) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("expected kept fact %+v missing from %s", want, clean)
		}
	}
	for _, forb := range tc.MustDrop {
		for _, f := range kept {
			if matchesExp(f, forb) {
				return fmt.Errorf("forbidden fact %+v survived in %s", forb, clean)
			}
		}
	}
	return nil
}
