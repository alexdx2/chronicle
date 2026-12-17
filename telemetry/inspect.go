package telemetry

import (
	"encoding/json"
	"regexp"
	"strings"
)

// ResultSignals holds structured outcome signals extracted from one MCP call.
type ResultSignals struct {
	ResultCount *int
	EmptyResult bool
	Freshness   string
	Answerable  *bool
	Incomplete  *bool
}

var (
	commitsAheadRE   = regexp.MustCompile(`(?:^|\s)\+\d+(?:\s|$)`)
	scannedHeaderRE  = regexp.MustCompile(`^.*?scanned@[^\s]+`)
)

// ExtractQuery extracts a human-readable primary lookup target from MCP args.
func ExtractQuery(toolName string, params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	from := strArg(params, "from_node_key")
	to := strArg(params, "to_node_key")
	if from != "" && to != "" {
		return from + " -> " + to
	}
	for _, k := range []string{
		"q", "node_key", "command", "term", "pattern",
		"file_path", "path", "domain", "query", "topic",
		"from_node_key", "to_node_key", "title", "verdict",
	} {
		if v := strArg(params, k); v != "" {
			return v
		}
	}
	return ""
}

// ParseFreshnessLine classifies a knowledge line ("knowledge: ...") emitted by
// Core or Pro MCP servers into unscanned | stale | fresh | unknown | "".
func ParseFreshnessLine(knowledgeLine string) string {
	s := strings.ToLower(strings.TrimSpace(knowledgeLine))
	if s == "" {
		return ""
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "knowledge:"))
	if s == "" {
		return ""
	}

	var hasFresh, hasStale, hasUnscanned bool
	for _, rawSeg := range strings.Split(s, " · ") {
		seg := strings.TrimSpace(rawSeg)
		if seg == "" {
			continue
		}
		// Strip leading "<repo> scanned@<sha>" so repo names containing words
		// like "stale", "behind", or "+1" never trigger staleness cues.
		statusPart := seg
		if strings.Contains(seg, "scanned@") {
			statusPart = strings.TrimSpace(scannedHeaderRE.ReplaceAllString(seg, ""))
		}
		if statusPart == "" {
			continue
		}
		if strings.Contains(statusPart, "no scan yet") {
			hasUnscanned = true
			continue
		}
		if isStaleSegment(statusPart) {
			hasStale = true
			continue
		}
		if strings.Contains(statusPart, "current") {
			hasFresh = true
		}
	}

	switch {
	case hasStale:
		return "stale"
	case hasUnscanned && !hasFresh:
		return "unscanned"
	case hasUnscanned && hasFresh:
		return "stale"
	case hasFresh:
		return "fresh"
	default:
		return "unknown"
	}
}

func isStaleSegment(statusPart string) bool {
	for _, cue := range []string{
		"diverged",
		"unscanned commit",
		"not on this branch",
		"failed to parse",
		"not read",
		"node touched",
		"nodes touched",
		"behind",
		"stale",
		"head unknown",
	} {
		if strings.Contains(statusPart, cue) {
			return true
		}
	}
	return commitsAheadRE.MatchString(statusPart)
}

// InspectMCPResult derives count, emptiness, freshness, answerability, and
// incompleteness signals from an MCP tool result without mutating it.
func InspectMCPResult(toolName, firstBlockText, knowledgeLine string, isErr bool) ResultSignals {
	sig := ResultSignals{
		Freshness: ParseFreshnessLine(knowledgeLine),
	}
	if isErr {
		return sig
	}
	trimmed := strings.TrimSpace(firstBlockText)
	if trimmed == "" {
		return sig
	}
	if trimmed == "null" {
		n := 0
		sig.ResultCount = &n
		sig.EmptyResult = true
		return sig
	}

	var arr []any
	if json.Unmarshal([]byte(trimmed), &arr) == nil {
		n := len(arr)
		sig.ResultCount = &n
		sig.EmptyResult = n == 0
		return sig
	}

	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) != nil || obj == nil {
		return sig
	}

	if v, ok := obj["incomplete"].(bool); ok {
		sig.Incomplete = &v
	}
	if v, ok := obj["answerable"].(bool); ok {
		sig.Answerable = &v
		if sig.Freshness == "" {
			if !v {
				if raw, _ := json.Marshal(obj["reasons"]); strings.Contains(strings.ToLower(string(raw)), "stale") ||
					strings.Contains(strings.ToLower(string(raw)), "behind") ||
					strings.Contains(strings.ToLower(string(raw)), "unscanned") {
					sig.Freshness = "stale"
				}
			} else if st, ok := obj["fresh"].(bool); ok && st {
				sig.Freshness = "fresh"
			}
		}
	}

	// Unwrap truncated responses if present: {"results": ..., "total_count": N}.
	target := obj
	if inner, ok := obj["results"].(map[string]any); ok {
		target = inner
		if inc, ok := inner["incomplete"].(bool); ok && sig.Incomplete == nil {
			sig.Incomplete = &inc
		}
	} else if _, hasResArr := obj["results"].([]any); hasResArr {
		if total, ok := numArg(obj, "total_count"); ok {
			sig.ResultCount = &total
			sig.EmptyResult = total == 0
			return sig
		}
	}

	switch toolName {
	case "chronicle_node_search":
		setCountFromArray(target, &sig, "nodes", "results", "matches", "hits", "items")
	case "chronicle_impact":
		if n, ok := numArg(target, "total_impacted"); ok {
			sig.ResultCount = &n
			sig.EmptyResult = n == 0
		} else if n, ok := numArg(obj, "total_count"); ok {
			sig.ResultCount = &n
			sig.EmptyResult = n == 0
		} else {
			setCountFromArray(target, &sig, "impacts", "impacted", "nodes", "callers")
		}
	case "chronicle_query_path":
		setCountFromArray(target, &sig, "paths")
	case "chronicle_query_deps", "chronicle_query_reverse_deps":
		setCountFromArray(target, &sig, "dependencies", "deps", "nodes", "results", "items")
	case "chronicle_subgraph":
		setCountFromArray(target, &sig, "nodes")
	case "chronicle_insights":
		setCountFromArray(target, &sig, "findings", "insights", "hotspots")
	}

	return sig
}

// ImplicitFeedback translates explicit negative/gap actions into a feedback
// telemetry event so accuracy tracking works even when the agent uses native
// Chronicle correction tools instead of chronicle_feedback.
func ImplicitFeedback(toolName string, params map[string]any, isErr bool) *Event {
	if isErr || len(params) == 0 {
		return nil
	}
	switch toolName {
	case "chronicle_certify":
		status := strings.ToLower(strings.TrimSpace(strArg(params, "status")))
		if status == "rejected" {
			return &Event{
				Kind:       KindFeedback,
				TargetTool: toolName,
				Verdict:    "inaccurate",
				NodeKey:    strArg(params, "node_key"),
				Note:       strArg(params, "note"),
			}
		}
	case "chronicle_evidence_add":
		pol := strings.ToLower(strings.TrimSpace(strArg(params, "polarity")))
		sk := strings.ToLower(strings.TrimSpace(strArg(params, "source_kind")))
		if pol == "negative" && sk == "user_feedback" {
			return &Event{
				Kind:       KindFeedback,
				TargetTool: toolName,
				Verdict:    "inaccurate",
				NodeKey:    strArg(params, "node_key"),
				Note:       strArg(params, "excerpt"),
			}
		}
	case "chronicle_report_discovery":
		return &Event{
			Kind:       KindFeedback,
			TargetTool: toolName,
			Verdict:    "incomplete",
			Note:       strArg(params, "title"),
		}
	}
	return nil
}

func setCountFromArray(obj map[string]any, sig *ResultSignals, keys ...string) {
	for _, k := range keys {
		if arr, ok := obj[k].([]any); ok {
			n := len(arr)
			sig.ResultCount = &n
			sig.EmptyResult = n == 0
			return
		}
	}
}

func strArg(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return strings.TrimSpace(v)
}

func numArg(m map[string]any, k string) (int, bool) {
	v, exists := m[k]
	if !exists || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}
