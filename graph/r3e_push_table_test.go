package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

type pushRun struct {
	topics     []string          // names of the topics the producer edges end at
	class      map[string]string // topic -> channel_class
	transport  map[string]string // topic -> transport
	localSkips []string          // the ledger rows of W7-PRODUCES-LOCAL-SKIPPED (the raw target)
}

// pushResolve is the whole path of a producer: the file's parser facts, merged with the model's answer
// (MergeASTFactsJSON), then resolved (ResolveExtractions).
func pushResolve(t *testing.T, file, source, model string) pushRun {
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
	merged, from := MergeASTFactsJSON(file, model, "provider", nil)
	g, s, rev := setupTestGraph(t)
	g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
	g.SaveFileExtraction(rev, "testapp", file, "extracted", from, merged, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	run := pushRun{class: map[string]string{}, transport: map[string]string{}}
	edges, err := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range edges {
		if !e.Active {
			continue
		}
		name := e.ToNodeKey[strings.LastIndex(e.ToNodeKey, ":")+1:]
		run.topics = append(run.topics, name)
		var m map[string]any
		_ = json.Unmarshal([]byte(e.Metadata), &m)
		run.class[name], _ = m["channel_class"].(string)
		run.transport[name], _ = m["transport"].(string)
	}
	for _, r := range ledgerRowsOf(g, CodeProducesLocalSkipped) {
		run.localSkips = append(run.localSkips, string(r.Raw))
	}
	sort.Strings(run.topics)
	return run
}

// Round 3f, item 66: the push decision is ONE file-level rule (judgeFactChannel), the same on every path. The
// table runs each row through the merge and the resolve, so the parser candidate, the corroboration and the
// classification are all in it.
func TestSendAsyncPushRuleTable(t *testing.T) {
	const (
		hub = "using Microsoft.AspNetCore.SignalR;\nclass N : Hub { async Task T() { await Clients.All.SendAsync(\"ReceiveMessage\", m); } }\n"
	)
	m := func(to string) string { return `[{"kind":"produces","to":"` + to + `"}]` }
	cases := []struct {
		name, file, src, model string
		wantTopics             []string
		wantLocal              []string // targets skipped as local pushes
		wantClass, wantTransp  map[string]string
		wantNoTransp           []string
	}{
		{name: "SignalR-only hub file, parser only", file: "Src/Hub.cs", src: hub, model: `[]`, wantLocal: []string{"ReceiveMessage"}},
		{name: "SignalR-only hub file, corroborated without a method", file: "Src/Hub.cs", src: hub, model: m("ReceiveMessage"), wantLocal: []string{"ReceiveMessage"}},
		{name: "SignalR-only hub file, transport signalr", file: "Src/Hub.cs", src: hub,
			model: `[{"kind":"produces","to":"ReceiveMessage","transport":"signalr"}]`, wantLocal: []string{"ReceiveMessage"}},
		{name: "SignalR-only hub file, transport Azure SignalR Service", file: "Src/Hub.cs", src: "class N { void T() { Log(); } }\n",
			model: `[{"kind":"produces","to":"ReceiveMessage","transport":"Azure SignalR Service"}]`, wantLocal: []string{"ReceiveMessage"}},
		{name: "SignalR-only hub file, transport ASP.NET Core SignalR", file: "Src/Hub.cs", src: "class N { void T() { Log(); } }\n",
			model: `[{"kind":"produces","to":"ReceiveMessage","transport":"ASP.NET Core SignalR"}]`, wantLocal: []string{"ReceiveMessage"}},
		{name: "hub connection client with a nullable receiver", file: "Src/Client.cs",
			src:       "using Microsoft.AspNetCore.SignalR.Client;\nclass C { HubConnection? _c; async Task F() { await _c?.SendAsync(\"Join\", 1); } }\n",
			model:     `[]`,
			wantLocal: []string{"Join"}},
		{name: "SendAsync with no import at all in a .cs file is a push", file: "Src/Orders.cs",
			src: "class O { async Task F() { await Clients\n .Group($\"o-{id}\")\n .SendAsync(\"OrderChanged\", id); } }\n", model: `[]`, wantLocal: []string{"OrderChanged"}},
		{name: "EasyNetQ-only file SendAsync is kept", file: "Src/Chat.cs",
			src:        "using EasyNetQ;\nclass C { async Task A(byte[] b) { await _bus.SendReceive.SendAsync(\"chat.queue\", b); } }\n",
			model:      `[]`,
			wantTopics: []string{"chat.queue"}, wantClass: map[string]string{"chat.queue": "broker"}, wantTransp: map[string]string{"chat.queue": "easynetq"}},
		{name: "mixed SignalR + EasyNetQ file: every produces is kept (documented limit)", file: "Src/Chat.cs",
			src: "using EasyNetQ;\nusing Microsoft.AspNetCore.SignalR;\nclass Chat : Hub\n{\n  async Task A(byte[] b) { await _bus.SendReceive.SendAsync(\"chat.queue\", b); }\n" +
				"  async Task B() { await Clients.All.SendAsync(\"ReceiveMessage\", 1); }\n}\n",
			model:      `[{"kind":"produces","to":"chat.queue"},{"kind":"produces","to":"ReceiveMessage"}]`,
			wantTopics: []string{"chat.queue", "receivemessage"}, wantClass: map[string]string{"chat.queue": "broker", "receivemessage": "broker"}},
		{name: "Azure Service Bus queue client, method SendAsync", file: "Src/Bus.cs",
			src:        "using Microsoft.Azure.ServiceBus;\nclass B { async Task F(Message msg) { await _queueClient.SendAsync(\"orders\", msg); } }\n",
			model:      `[{"kind":"produces","to":"orders","method":"SendAsync"}]`,
			wantTopics: []string{"orders"}, wantClass: map[string]string{"orders": "broker"}, wantTransp: map[string]string{"orders": "servicebus"}},
		{name: "event hub bus with an Event Hubs using is kept", file: "Src/Telemetry.cs",
			src:        "using Azure.Messaging.EventHubs;\nclass T { async Task F() { await _eventHubBus.SendAsync(\"device.telemetry\", b); } }\n",
			model:      m("device.telemetry"),
			wantTopics: []string{"device.telemetry"}, wantClass: map[string]string{"device.telemetry": "broker"}, wantTransp: map[string]string{"device.telemetry": "eventhubs"}},
		{name: "Spring PulsarTemplate sendAsync", file: "Src/Pub.java",
			src:        "import org.springframework.pulsar.core.PulsarTemplate;\nclass P { void f() { pulsarTemplate.sendAsync(\"orders-topic\", m); } }\n",
			model:      `[{"kind":"produces","to":"orders-topic","method":"sendAsync"}]`,
			wantTopics: []string{"orders-topic"}, wantClass: map[string]string{"orders-topic": "broker"}, wantTransp: map[string]string{"orders-topic": "pulsar"}},
		{name: "Java Pulsar sendAsync with no transport", file: "Src/Pub.java",
			src:        "import org.apache.pulsar.client.api.Producer;\nclass P { void f() { producer.sendAsync(msg); } }\n",
			model:      `[{"kind":"produces","to":"orders-topic","method":"sendAsync"}]`,
			wantTopics: []string{"orders-topic"}, wantClass: map[string]string{"orders-topic": "broker"}, wantTransp: map[string]string{"orders-topic": "pulsar"}},
		{name: "Wolverine SendAsync", file: "Src/Cmd.cs",
			src:        "using Wolverine;\nclass W { async Task F(IMessageBus bus) { await bus.SendAsync(\"billing\", cmd); } }\n",
			model:      `[{"kind":"produces","to":"billing","method":"SendAsync"}]`,
			wantTopics: []string{"billing"}, wantClass: map[string]string{"billing": "broker"}, wantNoTransp: []string{"billing"}},
		{name: "Confluent ProduceAsync, parser only", file: "Src/Pub.cs",
			src:        "using Confluent.Kafka;\nclass P { async Task F() { await _producer.ProduceAsync(\"orders.created\", new Message<string,string>()); } }\n",
			model:      `[]`,
			wantTopics: []string{"orders.created"}, wantClass: map[string]string{"orders.created": "broker"}, wantTransp: map[string]string{"orders.created": "kafka"}},
		{name: "Confluent ProduceAsync, corroborated", file: "Src/Pub.cs",
			src:        "using Confluent.Kafka;\nclass P { async Task F() { await _producer.ProduceAsync(\"orders.created\", new Message<string,string>()); } }\n",
			model:      m("orders.created"),
			wantTopics: []string{"orders.created"}, wantClass: map[string]string{"orders.created": "broker"}, wantTransp: map[string]string{"orders.created": "kafka"}},
		{name: "confluent-kafka transport fact", file: "Src/Pub.cs", src: "class P { void F() { Log(); } }\n",
			model:      `[{"kind":"produces","to":"orders.created","transport":"confluent-kafka"}]`,
			wantTopics: []string{"orders.created"}, wantClass: map[string]string{"orders.created": "broker"}, wantTransp: map[string]string{"orders.created": "kafka"}},
		{name: "Apache Kafka transport fact", file: "Src/Pub.cs", src: "class P { void F() { Log(); } }\n",
			model:      `[{"kind":"produces","to":"orders.created","transport":"Apache Kafka"}]`,
			wantTopics: []string{"orders.created"}, wantClass: map[string]string{"orders.created": "broker"}, wantTransp: map[string]string{"orders.created": "kafka"}},
		{name: "socket.io gateway emit", file: "svc/gateway.ts",
			src:   "@WebSocketGateway() class Gateway { @WebSocketServer() server: Server; update(x: string) { this.server.emit('table-updated', x); } }\n",
			model: `[{"kind":"produces","to":"table-updated","method":"emit"}]`, wantLocal: []string{"table-updated"}},
		{name: "@microsoft/signalr connection.invoke is a local channel (class local, the import decides)", file: "web/hub.ts",
			src:        "import * as signalR from '@microsoft/signalr';\nexport function send(connection: signalR.HubConnection, text: string) { return connection.invoke('SendMessage', text); }\n",
			model:      `[{"kind":"produces","to":"SendMessage","method":"invoke"}]`,
			wantTopics: []string{"sendmessage"}, wantClass: map[string]string{"sendmessage": "local"}},
		{name: "NestJS ClientProxy emit is kept", file: "svc/orders.ts",
			src:        "import { ClientProxy } from '@nestjs/microservices';\nclass S { constructor(private client: ClientProxy) {} go() { this.client.emit('order_created', {}); } }\n",
			model:      `[{"kind":"produces","to":"order_created","method":"emit"}]`,
			wantTopics: []string{"order_created"}, wantClass: map[string]string{"order_created": "broker"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := pushResolve(t, tc.file, tc.src, tc.model)
			// topic nodes are keyed by the normalized channel name
			norm := func(n string) string { return strings.NewReplacer(".", "-", "_", "-").Replace(n) }
			for i, n := range tc.wantTopics {
				tc.wantTopics[i] = norm(n)
			}
			for _, mp := range []map[string]string{tc.wantClass, tc.wantTransp} {
				for k, v := range mp {
					delete(mp, k)
					mp[norm(k)] = v
				}
			}
			if strings.Join(run.topics, ",") != strings.Join(tc.wantTopics, ",") {
				t.Errorf("topics %v, want %v (local skips %v)", run.topics, tc.wantTopics, run.localSkips)
			}
			joined := strings.Join(run.localSkips, "\n")
			for _, want := range tc.wantLocal {
				if !strings.Contains(joined, want) {
					t.Errorf("no local skip row for %q: %v", want, run.localSkips)
				}
			}
			if len(tc.wantLocal) == 0 && len(run.localSkips) != 0 {
				t.Errorf("unexpected local skips: %v", run.localSkips)
			}
			for topic, want := range tc.wantClass {
				if run.class[topic] != want {
					t.Errorf("%s: class %q, want %q", topic, run.class[topic], want)
				}
			}
			for topic, want := range tc.wantTransp {
				if run.transport[topic] != want {
					t.Errorf("%s: transport %q, want %q", topic, run.transport[topic], want)
				}
			}
			for _, topic := range tc.wantNoTransp {
				if run.transport[topic] != "" {
					t.Errorf("%s: transport %q, want none", topic, run.transport[topic])
				}
			}
		})
	}
}

// (c) the local words are local whatever the method; (e) vendor-qualified broker spellings are brokers.
func TestLocalAndBrokerTransportSpellings(t *testing.T) {
	for _, tr := range []string{"signalr", "SignalR", "azure-signalr", "Azure SignalR", "Azure SignalR Service", "ASP.NET Core SignalR", "SignalR Core", "websocket", "WebSocket", "socket.io", "Socket.IO", "socketio", "in-process", "local", "event-emitter"} {
		if !manifestkind.LocalTransport(tr) {
			t.Errorf("%q must be a local transport", tr)
		}
		if manifestkind.BrokerTransport(tr) {
			t.Errorf("%q must not be a broker", tr)
		}
		for _, method := range []string{"", "SendAsync", "emit", "ProduceAsync"} {
			if c, _ := classifyFactChannel(Fact{Kind: "produces", Method: method, Transport: tr}, "Src/X.cs", []string{"Confluent.Kafka"}, false); c != ChannelLocal {
				t.Errorf("%q with method %q: %s, want local whatever the file imports", tr, method, c)
			}
		}
	}
	for _, tr := range []string{"apache-pulsar", "Apache Kafka", "Confluent Kafka", "confluent-kafka", "Google Pub/Sub", "pub/sub", "pulsar", "kafka"} {
		if !manifestkind.BrokerTransport(tr) || manifestkind.LocalTransport(tr) {
			t.Errorf("%q must be a broker, not local", tr)
		}
	}
}
