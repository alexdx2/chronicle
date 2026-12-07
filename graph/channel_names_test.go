package graph

import (
	"sort"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func TestChannelConfigValue(t *testing.T) {
	cases := []struct {
		key, value, want string
		ok               bool
	}{
		{"topics.order-created", "orders.created", "orders.created", true},
		{"kafka.order-created", "orders.created", "orders.created", true},
		{"events.paid", "payments.paid", "payments.paid", true},
		{"app.topic.orders", "${ORDERS_TOPIC:orders.created}", "orders.created", true},
		{"app.topic.orders", "${ORDERS_TOPIC:-orders.created}", "orders.created", true},
		{"app.topic.orders", "${ORDERS_TOPIC}", "", false},
		{"kafka.consumer.group-id", "billing", "", false},
		{"kafka.client-id", "billing", "", false},
		{"events.enabled", "true", "", false},
		{"events.retries", "3", "", false},
		{"app.name", "orders", "", false},
	}
	for _, c := range cases {
		got, ok := channelConfigValue(c.key, c.value)
		if ok != c.ok || got != c.want {
			t.Errorf("%s=%s: got %q,%v want %q,%v", c.key, c.value, got, ok, c.want, c.ok)
		}
	}
}

func topicNames(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	for k := range activeKeys(t, s, "topic") {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func consumeFact(to string) srcFacts {
	return srcFacts{"svc/Listener.java", []Fact{{Kind: "consumes", To: to, FromType: "service", Transport: "kafka"}}}
}

func TestChannelNames_ConfigKeyAndEnvDefault(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.Add("events.order-created", "orders.created", "svc/application.yml")
	_, s, _ := resolveFiles(t, cfg, consumeFact("${events.order-created}"))
	wantOnly(t, "topics", topicNames(t, s), "contract:topic:demo:orders-created")

	// no configured value: the default the code writes
	_, s2, _ := resolveFiles(t, &ConfigHosts{}, consumeFact("${ORDER_TOPIC:orders.created}"))
	wantOnly(t, "topics", topicNames(t, s2), "contract:topic:demo:orders-created")

	// the configured value beats the default
	cfg3 := &ConfigHosts{}
	cfg3.Add("ORDER_TOPIC", "orders.v2", "svc/.env")
	_, s3, _ := resolveFiles(t, cfg3, consumeFact("${ORDER_TOPIC:orders.created}"))
	wantOnly(t, "topics", topicNames(t, s3), "contract:topic:demo:orders-v2")
}

func TestChannelNames_ConstantFromAnotherFile(t *testing.T) {
	cfg := &ConfigHosts{StringConsts: []StringConst{
		{Name: "ORDER_CREATED", Class: "Topics", Value: "orders.created", File: "svc/Topics.java", Line: 3, Text: `static final String ORDER_CREATED = "orders.created";`},
	}}
	_, s, _ := resolveFiles(t, cfg, consumeFact("Topics.ORDER_CREATED"))
	wantOnly(t, "topics", topicNames(t, s), "contract:topic:demo:orders-created")
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CONSUMES_TOPIC"})
	if len(edges) != 1 {
		t.Fatalf("edges = %d", len(edges))
	}
	evs, _ := s.ListEvidenceByEdge(edges[0].EdgeID)
	got := false
	for _, ev := range evs {
		if ev.ASTRule == store.ConfigValueRule && ev.FilePath == "svc/Topics.java" {
			got = true
		}
	}
	if !got {
		t.Error("the constant's file is not a second evidence row")
	}
}

func TestChannelConst_Rules(t *testing.T) {
	c := &ConfigHosts{StringConsts: []StringConst{
		{Name: "ORDER_CREATED", Class: "Topics", Value: "orders.created", File: "a/Topics.java"},
		{Name: "SHARED", Class: "A", Value: "one", File: "a/A.java"},
		{Name: "SHARED", Class: "B", Value: "two", File: "b/B.java"},
		{Name: "orders", Value: "should-not-match", File: "x.ts"},
		{Name: "PATH", Value: "/api/x", File: "p.ts"},
	}}
	cases := []struct {
		expr, want string
		ok         bool
	}{
		{"Topics.ORDER_CREATED", "orders.created", true},
		{"ORDER_CREATED", "orders.created", true},
		{"topics.ORDER_CREATED", "orders.created", true},
		{"A.SHARED", "one", true},
		{"SHARED", "", false}, // two different values: ambiguous
		{"orders", "", false}, // a lower-case word is a literal name
		{"orders.created", "", false},
		{"PATH", "", false}, // a route is not a channel name
		{"Other.MISSING", "", false},
	}
	for _, tc := range cases {
		k, ok := c.ChannelConst(tc.expr)
		if ok != tc.ok || (ok && k.Value != tc.want) {
			t.Errorf("%s: got %q,%v want %q,%v", tc.expr, k.Value, ok, tc.want, tc.ok)
		}
	}
}
