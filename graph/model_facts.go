package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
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
	"mount": true,
}

// factJSONKeys are the keys the resolver reads into Fact, from its json tags.
// The decoder matches them in any capitalisation; the merge reads them exactly.
var factJSONKeys = func() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeOf(Fact{})
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			keys[name] = true
		}
	}
	return keys
}()

// canonicalFactKeys lower-cases every key Fact reads. When several keys fold
// to one name the exact lower-case key wins, otherwise the first in sorted order.
func canonicalFactKeys(f map[string]json.RawMessage) {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lower := strings.ToLower(k)
		if k == lower || !factJSONKeys[lower] {
			continue
		}
		v := f[k]
		delete(f, k)
		if _, taken := f[lower]; !taken {
			f[lower] = v
		}
	}
}

// decodesAsFact reports whether the resolver can decode this one fact; a
// field of the wrong JSON type would otherwise fail the whole file's facts.
func decodesAsFact(f map[string]json.RawMessage) bool {
	b, err := json.Marshal([]map[string]json.RawMessage{f})
	if err != nil {
		return false
	}
	var facts []Fact
	return json.Unmarshal([]byte(normalizeFacts(string(b))), &facts) == nil
}

// settleFactTarget applies the resolver's alias resolution to one fact, so it
// carries its target in the field the resolver reads for the kind. The field
// the resolver does not read is stripped and the fact kept: it is a
// descriptive extra, not a second target. The fact comes back nil only when
// two spellings of the same target disagree: name against to/target for a
// model or an enum, and to against target for an endpoint whose to is a route.
func settleFactTarget(f map[string]json.RawMessage) map[string]json.RawMessage {
	b, err := json.Marshal(f)
	if err != nil {
		return nil
	}
	var fact map[string]any
	if json.Unmarshal(b, &fact) != nil {
		return nil
	}
	kind, _ := fact["kind"].(string)
	if kind == "model" || kind == "enum" {
		if name, _ := fact["name"].(string); strings.TrimSpace(name) != "" {
			for _, k := range []string{"to", "target"} {
				if v, _ := fact[k].(string); v != "" && !strings.EqualFold(v, name) {
					return nil
				}
			}
		}
	}
	if !normalizeFactAliases(fact) {
		return nil
	}
	if field, unread := factTargetField(kind); unread != "" {
		if other, _ := fact[unread].(string); other != "" {
			if target, _ := fact[field].(string); target != "" {
				if kind == "endpoint" && strings.HasPrefix(other, "/") && !strings.EqualFold(target, other) {
					return nil
				}
				delete(fact, unread)
			}
		}
	}
	out := make(map[string]json.RawMessage, len(fact))
	for k, v := range fact {
		if out[k], err = json.Marshal(v); err != nil {
			return nil
		}
	}
	return out
}

// CleanModelFacts removes "origin" from every fact (only the merge sets it),
// lower-cases every key Fact reads (the resolver decodes keys in any
// capitalisation), drops facts whose kind is neither a schema kind nor an
// alias spelling the resolver maps (flow facts are kept only when allowFlow),
// facts with a field of a JSON type Fact cannot decode and facts that name
// two different targets, settles every kept fact's target with the resolver's
// alias resolution (an alias kind becomes the kind it stands for), and fails
// with ErrTooManyFacts above MaxModelFactsPerFile. dropped counts removed facts.
// Empty input stays empty; an empty object and null are no facts ("[]");
// other input that cannot be read as facts is ErrNotFacts.
func CleanModelFacts(factsJSON string, allowFlow bool) (clean string, dropped int, err error) {
	return CleanModelFactsNoted(factsJSON, allowFlow, nil)
}

// CleanModelFactsNoted is CleanModelFacts that says each dropped fact to note
// (raw is the element as it came; code is a Code* of the ledger).
func CleanModelFactsNoted(factsJSON string, allowFlow bool, note func(raw json.RawMessage, code, detail string)) (clean string, dropped int, err error) {
	if note == nil {
		note = func(json.RawMessage, string, string) {}
	}
	t := strings.TrimSpace(factsJSON)
	if t == "" {
		return "", 0, nil
	}
	if t == "null" {
		return "[]", 0, nil
	}
	if strings.HasPrefix(t, "{") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(t), &obj) == nil && len(obj) == 0 {
			return "[]", 0, nil
		}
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
			note(raw, CodeCleanNotObject, "not a JSON object")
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
			if rejected {
				note(raw, CodeCleanRejected, "the model rejected the candidate")
			} else {
				note(raw, CodeCleanWrapperDeep, "candidate wrappers nested past the bound")
			}
			dropped++
			continue
		}
		for k := range f {
			if strings.EqualFold(k, "fact") || strings.EqualFold(k, "decision") {
				delete(f, k)
			}
		}
		canonicalFactKeys(f)
		delete(f, "origin")
		var kind string
		_ = json.Unmarshal(f["kind"], &kind)
		_, alias := factKindAliases[kind]
		if !(modelFactKinds[kind] || alias || (allowFlow && kind == "flow")) {
			note(raw, CodeCleanKind, "kind "+kind)
			dropped++
			continue
		}
		f["kind"], _ = json.Marshal(kind)
		if kind == "mount" {
			settleMountLine(f)
		}
		if !decodesAsFact(f) {
			note(raw, CodeCleanFieldType, "a field of a JSON type the fact cannot decode")
			dropped++
			continue
		}
		if f = settleFactTarget(f); f == nil {
			note(raw, CodeCleanTwoTargets, "two spellings of the target disagree")
			dropped++
			continue
		}
		if kind == "endpoint" {
			var method, target string
			_ = json.Unmarshal(f["method"], &method)
			_ = json.Unmarshal(f["target"], &target)
			if target == "" {
				_ = json.Unmarshal(f["to"], &target)
			}
			if IsStaticAssetEndpointPath(strings.TrimSpace(method + " " + target)) {
				note(raw, CodeCleanStaticAsset, "a static asset path")
				dropped++
				continue
			}
		}
		out = append(out, f)
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return factsJSON, 0, merr
	}
	return string(b), dropped, nil
}

// settleMountLine turns a mount fact's line given as a string of digits into a
// number; a line that is not a number is removed (the fact stays, unanchored).
func settleMountLine(f map[string]json.RawMessage) {
	raw, ok := f["line"]
	if !ok {
		return
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(str)); err == nil {
			f["line"], _ = json.Marshal(v)
			return
		}
	}
	delete(f, "line")
}
