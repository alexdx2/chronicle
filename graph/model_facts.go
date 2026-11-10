package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxModelFactsPerFile is the largest answer one file may contribute.
const MaxModelFactsPerFile = 400

// ErrNotFacts is returned for an answer that is not a list of facts.
var ErrNotFacts = errors.New("facts are not a list of facts")

// maxFactWrapperDepth bounds how many candidate wrappers one fact may nest.
const maxFactWrapperDepth = 4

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

// CleanModelFacts removes "origin" from every fact (only the merge sets it;
// any capitalisation, since the resolver decodes keys case-insensitively),
// drops facts whose kind is neither a schema kind nor an alias spelling the
// resolver maps (flow facts are kept only when allowFlow), and fails with
// ErrTooManyFacts above MaxModelFactsPerFile. dropped counts removed facts.
// Empty input stays empty; input that cannot be read as facts is ErrNotFacts.
func CleanModelFacts(factsJSON string, allowFlow bool) (clean string, dropped int, err error) {
	if t := strings.TrimSpace(factsJSON); t == "" || t == "null" {
		return "", 0, nil
	}
	// Expand the object form the way the resolver does, then clean: the
	// result is always a flat array of flat facts.
	var facts []json.RawMessage
	if json.Unmarshal([]byte(expandStructuredFacts(factsJSON)), &facts) != nil {
		return factsJSON, 0, ErrNotFacts
	}
	if len(facts) > MaxModelFactsPerFile {
		return factsJSON, 0, fmt.Errorf("%w: %d facts, at most %d", ErrTooManyFacts, len(facts), MaxModelFactsPerFile)
	}
	out := make([]map[string]json.RawMessage, 0, len(facts))
	for _, raw := range facts {
		var f map[string]json.RawMessage
		if json.Unmarshal(raw, &f) != nil {
			dropped++
			continue
		}
		// The resolver unwraps candidate wrappers ({"candidate_id", "fact": {...}})
		// to any depth; what is stored must already be flat, so unwrap here the
		// same way, to a bound.
		tooDeep, rejected := false, false
		for depth := 0; ; depth++ {
			cid, wrapped := f["candidate_id"]
			if !wrapped {
				break
			}
			var inner map[string]json.RawMessage
			if json.Unmarshal(f["fact"], &inner) != nil || inner == nil {
				break
			}
			var decision string
			_ = json.Unmarshal(f["decision"], &decision)
			if decision == "reject" {
				rejected = true
				break
			}
			if depth >= maxFactWrapperDepth {
				tooDeep = true
				break
			}
			inner["candidate_id"] = cid
			f = inner
		}
		if tooDeep || rejected {
			dropped++
			continue
		}
		for k := range f {
			if strings.EqualFold(k, "fact") || strings.EqualFold(k, "decision") {
				delete(f, k)
			}
		}
		var kind string
		for k, v := range f {
			switch {
			case strings.EqualFold(k, "origin"):
				delete(f, k)
			case strings.EqualFold(k, "kind"):
				delete(f, k)
				_ = json.Unmarshal(v, &kind)
			}
		}
		_, alias := factKindAliases[kind]
		if !(modelFactKinds[kind] || alias || (allowFlow && kind == "flow")) {
			dropped++
			continue
		}
		f["kind"], _ = json.Marshal(kind)
		out = append(out, f)
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return factsJSON, 0, merr
	}
	return string(b), dropped, nil
}
