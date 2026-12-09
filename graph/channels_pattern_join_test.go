package graph

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A consumer named by a pattern joins every produced key the pattern matches, in the broker's topic semantics. The
// join is in the graph; the consumer keeps the pattern as its own channel.
func TestChannelsW11_PatternConsumerJoinsMatchingProducedKeys(t *testing.T) {
	eachLexicon3(t, nil, func(t *testing.T) {
		g, s, rev := setupTestGraph(t)
		domain := "testapp"
		save := func(file, facts string) { g.SaveFileExtraction(rev, domain, file, "extracted", "provider", facts, "") }
		save("svc/src/p1.ts", `[{"kind":"produces","to":"orders.created","transport":"amqp","from_type":"provider"},{"kind":"produces","to":"orders.paid.eu","transport":"amqp","from_type":"provider"},{"kind":"produces","to":"audit.login","transport":"amqp","from_type":"provider"}]`)
		save("svc/src/one.ts", `[{"kind":"consumes","to":"orders.*","transport":"amqp","from_type":"provider"}]`)
		save("svc/src/many.ts", `[{"kind":"consumes","to":"orders.#","transport":"amqp","from_type":"provider"}]`)
		save("svc/src/all.ts", `[{"kind":"consumes","to":"#","transport":"amqp","from_type":"provider"}]`)
		save("svc/src/lit.ts", `[{"kind":"consumes","to":"audit.login","transport":"amqp","from_type":"provider"}]`)
		if _, err := g.ResolveExtractions(domain, rev); err != nil {
			t.Fatal(err)
		}
		// a second resolve adds nothing
		if _, err := g.ResolveExtractions(domain, rev); err != nil {
			t.Fatal(err)
		}
		active := true
		es, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CONSUMES_TOPIC", Active: &active})
		var got []string
		for _, e := range es {
			from := e.FromNodeKey[strings.LastIndex(e.FromNodeKey, "/")+1:]
			to := strings.TrimPrefix(e.ToNodeKey, "contract:topic:"+domain+":")
			got = append(got, from+" "+to)
		}
		sort.Strings(got)
		want := []string{
			"all #", "all audit-login", "all orders-created", "all orders-paid-eu",
			"lit audit-login",
			"many orders-#", "many orders-created", "many orders-paid-eu",
			"one orders-*", "one orders-created",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("consumes edges:\n got %q\nwant %q", got, want)
		}
	})
}

func TestChannelsW11_TopicPatternSemantics(t *testing.T) {
	one, many := wordSet([]string{"*"}), wordSet([]string{"#"})
	for _, c := range []struct {
		pat, name string
		want      bool
	}{
		{"a.*", "a.b", true}, {"a.*", "a.b.c", false}, {"a.*", "a", false}, {"a.#", "a", true}, {"a.#", "a.b.c", true},
		{"#", "x.y", true}, {"*.b", "a.b", true}, {"*.b", "b", false}, {"a.#.z", "a.z", true}, {"a.#.z", "a.m.n.z", true},
		{"a.#.z", "a.m.n", false}, {"A.*", "a.b", true}, {"a.b", "a.b", true}, {"a.b", "a.c", false},
	} {
		if got := topicPatternMatch(c.pat, c.name, one, many); got != c.want {
			t.Errorf("%q vs %q: got %v want %v", c.pat, c.name, got, c.want)
		}
	}
}
