package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// Camel-case splitting alone loses names the original separator-stripping
// matched ("KafkaJSClient" vs "kafkajs.client"); either rule matching is enough.
func TestFindNodeByNameInDomain_LooseNamePairs(t *testing.T) {
	pairs := []struct{ stored, asked string }{
		{"OAuth2Service", "oauth2.service"},
		{"oauth2.service", "OAuth2Service"},
		{"GraphQLModule", "graphql.module"},
		{"S3Client", "s3client"},
		{"KafkaJSClient", "kafkajs.client"},
		{"ArenaModule", "arena.module"}, // the splitter's own case keeps working
		{"TomApi", "tom-api"},
		{"order_service", "OrderService"},
	}
	for _, p := range pairs {
		g, s, revID := setupTestGraph(t)
		if _, err := s.UpsertNode(store.NodeRow{
			NodeKey: "code:provider:testapp:" + p.stored, Layer: "code", NodeType: "provider", DomainKey: "testapp",
			Name: p.stored, Status: "active", LastSeenRevisionID: revID,
		}); err != nil {
			t.Fatal(err)
		}
		got := g.findNodeByNameInDomain("testapp", p.asked)
		if got == nil || got.Name != p.stored {
			t.Errorf("findNodeByNameInDomain(%q) with %q stored: got %v", p.asked, p.stored, got)
		}
	}
	g, s, revID := setupTestGraph(t)
	s.UpsertNode(store.NodeRow{NodeKey: "code:provider:testapp:alpha", Layer: "code", NodeType: "provider", DomainKey: "testapp", Name: "AlphaService", Status: "active", LastSeenRevisionID: revID})
	if got := g.findNodeByNameInDomain("testapp", "BetaService"); got != nil {
		t.Errorf("unrelated name matched: %v", got)
	}
}
