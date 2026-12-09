package graph

import (
	"encoding/json"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// A consumer named by a pattern joins what it matches (spec W11 B4, review round). A queue bound with `orders.*`
// consumes every key the pattern covers, so each produced channel the pattern matches gets the consumer's edge too;
// the pattern keeps its own channel node. The words that stand for "one word" and "any number of words" are the
// lexicon's (channels.wildcard_one, channels.wildcard_many), the match is the broker's topic semantics: words joined
// by dots, a word of the pattern matches the same word, one wildcard word matches one word, a many-wildcard any
// number of them (none too).

// topicPatternMatch says a produced name falls under a consumer's pattern.
func topicPatternMatch(pattern, name string, one, many map[string]bool) bool {
	p, n := strings.Split(pattern, "."), strings.Split(name, ".")
	var match func(i, j int) bool
	memo := map[[2]int]bool{}
	seen := map[[2]int]bool{}
	match = func(i, j int) bool {
		k := [2]int{i, j}
		if seen[k] {
			return memo[k]
		}
		var r bool
		switch {
		case i == len(p):
			r = j == len(n)
		case many[p[i]]:
			r = match(i+1, j) || j < len(n) && match(i, j+1)
		case j == len(n):
			r = false
		case one[p[i]]:
			r = match(i+1, j+1)
		default:
			r = strings.EqualFold(p[i], n[j]) && match(i+1, j+1)
		}
		seen[k], memo[k] = true, r
		return r
	}
	return match(0, 0)
}

func wordSet(ws []string) map[string]bool {
	m := map[string]bool{}
	for _, w := range ws {
		m[w] = true
	}
	return m
}

func hasWildcardWord(name string, one, many map[string]bool) bool {
	for _, w := range strings.Split(name, ".") {
		if one[w] || many[w] {
			return true
		}
	}
	return false
}

// joinPatternConsumers gives the consumers of a pattern channel an edge to every produced channel the pattern matches.
// It runs after the facts of the batch are resolved, so the order of the files and of the scans changes nothing.
func (g *Graph) joinPatternConsumers(domainKey string, revisionID int64) {
	lx := g.lex()
	one, many := wordSet(lx.Channels.WildcardOne), wordSet(lx.Channels.WildcardMany)
	if len(one)+len(many) == 0 {
		return
	}
	topics, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "topic"})
	if err != nil {
		return
	}
	var patterns, concrete []store.NodeRow
	for _, n := range topics {
		if hasWildcardWord(n.Name, one, many) {
			patterns = append(patterns, n)
		} else {
			concrete = append(concrete, n)
		}
	}
	if len(patterns) == 0 {
		return
	}
	active := true
	produced := map[int64]bool{}
	for _, t := range concrete {
		if es, _ := g.store.ListEdges(store.EdgeFilter{ToNodeID: t.NodeID, EdgeType: "PUBLISHES_TOPIC", Active: &active}); len(es) > 0 {
			produced[t.NodeID] = true
		}
	}
	for _, p := range patterns {
		consumers, _ := g.store.ListEdges(store.EdgeFilter{ToNodeID: p.NodeID, EdgeType: "CONSUMES_TOPIC", Active: &active})
		if len(consumers) == 0 {
			continue
		}
		for _, t := range concrete {
			if !produced[t.NodeID] || !topicPatternMatch(p.Name, t.Name, one, many) {
				continue
			}
			for _, ce := range consumers {
				g.joinConsumer(ce, t, p, revisionID)
			}
		}
	}
}

// joinConsumer writes the edge of a pattern consumer to one produced channel, with the evidence of the pattern edge.
func (g *Graph) joinConsumer(ce store.EdgeRow, t, pattern store.NodeRow, revisionID int64) {
	key := ce.FromNodeKey + "->" + t.NodeKey + ":CONSUMES_TOPIC"
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(ce.Metadata), &meta)
	meta["matched_pattern"] = pattern.Name
	raw, _ := json.Marshal(meta)
	row := ce
	row.EdgeID, row.EdgeKey, row.ToNodeID, row.ToNodeKey, row.Metadata = 0, key, t.NodeID, t.NodeKey, string(raw)
	row.LastSeenRevisionID, row.ValidFromRevisionID = revisionID, 0
	if _, err := g.store.UpsertEdge(row); err != nil {
		return
	}
	evs, _ := g.store.ListEvidenceByEdge(ce.EdgeID)
	have := map[string]bool{}
	if joined, err := g.store.GetEdgeByKey(key); err == nil && joined != nil {
		mine, _ := g.store.ListEvidenceByEdge(joined.EdgeID)
		for _, e := range mine {
			have[evidenceSig(e)] = true
		}
	}
	for _, e := range evs {
		if e.EvidenceStatus == "stale" || e.EvidencePolarity == "negative" || have[evidenceSig(e)] {
			continue
		}
		have[evidenceSig(e)] = true
		_, _ = g.resolverEdgeEvidence(key, validate.EvidenceInput{
			SourceKind: e.SourceKind, FilePath: e.FilePath, LineStart: e.LineStart, LineEnd: e.LineEnd,
			ExtractorID: e.ExtractorID, ExtractorVersion: e.ExtractorVersion, ASTRule: e.ASTRule,
			Confidence: e.Confidence, RevisionID: revisionID, Assertion: e.Assertion, AssertionKind: e.AssertionKind,
		})
	}
}

func evidenceSig(e store.EvidenceRow) string {
	return e.FilePath + "\x00" + itoa(e.LineStart) + "\x00" + e.Assertion + "\x00" + e.ExtractorID
}
