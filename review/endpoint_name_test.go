package review

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/snapshot"
)

func TestRelationshipPhrase_EndpointReadsAsMethodAndPath(t *testing.T) {
	f := ReviewFinding{Kind: ContractRemoved, System: SystemRef{Name: "api"}, Facts: []Fact{{Kind: KindEdge, Edge: &snapshot.Edge{
		Type: "EXPOSES_ENDPOINT", From: "code:controller:shop:src/orders", To: "contract:endpoint:shop:get:/orders/:id",
	}}}}
	if got := relationshipPhrase(f); got != "`api` no longer exposes `GET /orders/:id`" {
		t.Errorf("got %q", got)
	}
	f.Facts[0].Edge.To = "contract:something:shop:x"
	if got := relationshipPhrase(f); !strings.Contains(got, "contract:something:shop:x") {
		t.Errorf("an unknown key must stay as it is, got %q", got)
	}
}
