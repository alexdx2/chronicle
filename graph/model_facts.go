package graph

import (
	"encoding/json"
	"errors"
	"strings"
)

// MaxModelFactsPerFile is the largest answer one file may contribute.
const MaxModelFactsPerFile = 400

// ErrTooManyFacts is returned by CleanModelFacts for an answer above the cap.
var ErrTooManyFacts = errors.New("too many facts")

// modelFactKinds are the kinds a model may send (graph/prompts/fact_schema.md).
var modelFactKinds = map[string]bool{
	"provides": true, "parent": true, "injects": true, "import": true,
	"endpoint": true, "http_call": true, "calls_endpoint": true,
	"calls_service": true, "uses_model": true, "field_usage": true,
	"produces": true, "consumes": true, "model": true, "enum": true,
	"model_relation": true, "declares_service": true, "dependency": true,
}

// CleanModelFacts removes "origin" from every fact (only the merge sets it),
// drops facts whose kind is not a schema kind (flow facts are kept only when
// allowFlow), and fails with ErrTooManyFacts above MaxModelFactsPerFile.
// dropped counts removed facts. Input that is not a JSON array is returned
// unchanged: later stages report it as they always did.
func CleanModelFacts(factsJSON string, allowFlow bool) (clean string, dropped int, err error) {
	if strings.TrimSpace(factsJSON) == "" {
		return factsJSON, 0, nil
	}
	var facts []json.RawMessage
	if json.Unmarshal([]byte(factsJSON), &facts) != nil {
		return factsJSON, 0, nil
	}
	if len(facts) > MaxModelFactsPerFile {
		return factsJSON, 0, ErrTooManyFacts
	}
	out := make([]map[string]json.RawMessage, 0, len(facts))
	for _, raw := range facts {
		var f map[string]json.RawMessage
		if json.Unmarshal(raw, &f) != nil {
			dropped++
			continue
		}
		var kind string
		_ = json.Unmarshal(f["kind"], &kind)
		if !(modelFactKinds[kind] || (allowFlow && kind == "flow")) {
			dropped++
			continue
		}
		delete(f, "origin")
		out = append(out, f)
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return factsJSON, 0, merr
	}
	return string(b), dropped, nil
}
