package viewmodel

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func TestTopicTransport_EmptyWithoutEvidence(t *testing.T) {
	for _, n := range []store.NodeRow{
		{Name: "orders", Metadata: "{}"},
		{Name: "orders", Metadata: ""},
		{Name: "work-queue", Metadata: `{"other":1}`},
	} {
		if got := topicTransport(n); got != "" {
			t.Errorf("topicTransport(%q, %q) = %q, want empty", n.Name, n.Metadata, got)
		}
	}
}

func TestTopicTransport_FromMetadata(t *testing.T) {
	if got := topicTransport(store.NodeRow{Name: "orders", Metadata: `{"transport":"nats"}`}); got != "nats" {
		t.Errorf("got %q want nats", got)
	}
}
