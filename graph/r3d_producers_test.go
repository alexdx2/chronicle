package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// Item 51: a corroborating model fact takes the parser's method only when the method is broker evidence
// (ProduceAsync). SendAsync is the call of a SignalR push and of broker clients alike; copying it onto a
// model fact that stated none turned a real EasyNetQ producer into a "websocket push".
func TestUnionDoesNotCopyTheParsersSendAsyncOntoAModelFact(t *testing.T) {
	for _, tc := range []struct {
		method     string
		wantMethod string
	}{
		{"SendAsync", ""},
		{"ProduceAsync", "ProduceAsync"},
	} {
		ast := []map[string]any{{"kind": "produces", "to": "billing.queue", "method": tc.method}}
		llm := []map[string]any{{"kind": "produces", "to": "billing.queue"}}
		out := unionFacts(ast, llm)
		if len(out) != 1 {
			t.Fatalf("%s: %v", tc.method, out)
		}
		got, _ := out[0]["method"].(string)
		if got != tc.wantMethod || out[0]["origin"] != "ast+llm" {
			t.Errorf("%s: corroborated fact = %v, want method %q", tc.method, out[0], tc.wantMethod)
		}
	}
}

func r3dProducerEdge(t *testing.T, file, source, model string) (class, transport string, edges int, local bool) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, file), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	merged, _ := MergeASTFactsJSON(file, model, "provider", nil)
	g, s, rev := setupTestGraph(t)
	g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
	g.SaveFileExtraction(rev, "testapp", file, "extracted", "provider", merged, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	es, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	local = len(ledgerRowsOf(g, CodeProducesLocalSkipped)) > 0
	if len(es) != 1 {
		return "", "", len(es), local
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(es[0].Metadata), &m)
	class, _ = m["channel_class"].(string)
	transport, _ = m["transport"].(string)
	return class, transport, 1, local
}

// The three C# producers, through the merge and the resolve with the model corroborating each.
func TestCSharpSendAsyncProducersThroughMergeAndResolve(t *testing.T) {
	model := func(to string) string { return `[{"kind":"produces","to":"` + to + `"}]` }
	t.Run("EasyNetQ SendAsync is a broker producer and is kept", func(t *testing.T) {
		src := "using EasyNetQ;\npublic class Billing\n{\n    public async Task Bill(byte[] body)\n    {\n        await _bus.SendReceive.SendAsync(\"billing.queue\", body);\n    }\n}\n"
		_, _, edges, local := r3dProducerEdge(t, "Src/Billing.cs", src, model("billing.queue"))
		if edges != 1 || local {
			t.Errorf("edges %d, local skip %v: the EasyNetQ producer was dropped as a push", edges, local)
		}
	})
	t.Run("SignalR Clients.All.SendAsync is a local push", func(t *testing.T) {
		src := "using Microsoft.AspNetCore.SignalR;\npublic class Notifier : Hub\n{\n    public async Task Tell(string m)\n    {\n        await Clients.All.SendAsync(\"parcel.moved\", m);\n    }\n}\n"
		_, _, edges, local := r3dProducerEdge(t, "Src/Notifier.cs", src, model("parcel.moved"))
		if edges != 0 || !local {
			t.Errorf("edges %d, local skip %v: the SignalR push became a topic", edges, local)
		}
	})
	t.Run("ProduceAsync is a kafka producer", func(t *testing.T) {
		src := "using Confluent.Kafka;\npublic class Pub\n{\n    public async Task P(string v)\n    {\n        await _producer.ProduceAsync(\"orders.created\", new Message<string, string> { Value = v });\n    }\n}\n"
		class, transport, edges, _ := r3dProducerEdge(t, "Src/Pub.cs", src, model("orders.created"))
		if edges != 1 || class != "broker" || transport != "kafka" {
			t.Errorf("edges %d class %q transport %q, want one broker/kafka", edges, class, transport)
		}
	})
}

// Item 52: a broker spelled the way its vendor spells it keeps a SendAsync producer; a SignalR transport is
// still a push.
func TestSendAsyncKeepsEveryBrokerSpelling(t *testing.T) {
	for _, tr := range []string{"azure-event-hubs", "event-hubs", "Azure_Event_Hubs", "azure-service-bus", "service-bus", "easynetq", "EasyNetQ", "kafka"} {
		if c, _ := classifyFactChannel(Fact{Kind: "produces", Method: "SendAsync", Transport: tr}, "Src/B.cs", nil, false); c != ChannelBroker {
			t.Errorf("transport %q: a broker client's SendAsync was treated as a push", tr)
		}
	}
	for _, tr := range []string{"", "signalr", "azure-signalr", "websocket", "socket.io"} {
		if c, _ := classifyFactChannel(Fact{Kind: "produces", Method: "SendAsync", Transport: tr}, "Src/B.cs", nil, false); c != ChannelLocal {
			t.Errorf("transport %q: SendAsync must be a push", tr)
		}
	}
}
