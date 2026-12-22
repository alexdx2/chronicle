package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

func TestChannelClass_TransportOnFact(t *testing.T) {
	if got := ClassifyChannel("nats", nil, false); got != ChannelBroker {
		t.Fatalf("got %s", got)
	}
	if got := ClassifyChannel("", nil, true); got != ChannelBroker {
		t.Fatalf("rule channel: got %s", got)
	}
}

func TestChannelClass_BrokerClientInFile(t *testing.T) {
	for _, imp := range [][]string{{"kafkajs", "events"}, {"amqplib/callback_api"}, {"@nestjs/microservices"}, {"bullmq"}, {"nats"}} {
		if got := ClassifyChannel("", imp, false); got != ChannelBroker {
			t.Errorf("%v: got %s", imp, got)
		}
	}
}

func TestChannelClass_LocalEmitter(t *testing.T) {
	for _, imp := range []string{"node:events", "ws", "events", "socket.io", "@nestjs/event-emitter"} {
		if got := ClassifyChannel("", []string{imp}, false); got != ChannelLocal {
			t.Errorf("%s: got %s", imp, got)
		}
	}
}

func TestChannelClass_UnknownIsNotLocal(t *testing.T) {
	if got := ClassifyChannel("", []string{"./util", "../events"}, false); got != ChannelUnknown {
		t.Fatalf("got %s", got)
	}
	if got := ClassifyChannel("", nil, false); got != ChannelUnknown {
		t.Fatalf("no imports: got %s", got)
	}
}

func TestResolve_SameServiceKafkaAndEmitter(t *testing.T) {
	g, s, revID := setupTestGraph(t)
	domain := "testapp"
	a := `[{"kind":"import","to":"kafkajs","origin":"ast"},{"kind":"produces","to":"orders","from_type":"provider"}]`
	b := `[{"kind":"import","to":"events","origin":"ast"},{"kind":"consumes","to":"message","from_type":"provider"}]`
	g.SaveFileExtraction(revID, domain, "svc/src/a.ts", "extracted", "provider", a, "")
	g.SaveFileExtraction(revID, domain, "svc/src/b.ts", "extracted", "provider", b, "")
	if _, err := g.ResolveExtractions(domain, revID); err != nil {
		t.Fatal(err)
	}
	class := func(typ string) string {
		es, _ := s.ListEdges(store.EdgeFilter{EdgeType: typ})
		if len(es) != 1 {
			t.Fatalf("%s edges: %d", typ, len(es))
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(es[0].Metadata), &m)
		c, _ := m["channel_class"].(string)
		return c
	}
	if c := class("PUBLISHES_TOPIC"); c != "broker" {
		t.Errorf("orders: %q", c)
	}
	if c := class("CONSUMES_TOPIC"); c != "local" {
		t.Errorf("message: %q", c)
	}
}

func TestResolve_ChannelClassReadsPackageImportsFromSource(t *testing.T) {
	g, s, revID := setupTestGraph(t)
	root := t.TempDir()
	g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
	if err := os.MkdirAll(filepath.Join(root, "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "import { Kafka } from 'kafkajs';\nconst x = 'orders';\n"
	if err := os.WriteFile(filepath.Join(root, "svc", "a.ts"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	g.SaveFileExtraction(revID, "testapp", "svc/a.ts", "extracted", "provider", `[{"kind":"produces","to":"orders","from_type":"provider"}]`, "")
	if _, err := g.ResolveExtractions("testapp", revID); err != nil {
		t.Fatal(err)
	}
	es, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if len(es) != 1 || !strings.Contains(es[0].Metadata, `"broker"`) {
		t.Fatalf("%+v", es)
	}
}

func TestChannelClass_InProcessQueueLibIsNotBroker(t *testing.T) {
	if got := ClassifyChannel("", []string{"p-queue", "events"}, false); got != ChannelLocal {
		t.Fatalf("got %s", got)
	}
}

func TestChannelClass_LocalTransportStrings(t *testing.T) {
	for _, tr := range []string{"websocket", "WS", "socket.io", "in-process", "inprocess", "Local", "event-emitter", "eventemitter"} {
		if got := ClassifyChannel(tr, nil, false); got != ChannelLocal {
			t.Errorf("%s: %s", tr, got)
		}
	}
	if got := ClassifyChannel("kafka", nil, false); got != ChannelBroker {
		t.Errorf("kafka: %s", got)
	}
}

func resolveOne(t *testing.T, file, src, facts string) map[string]any {
	t.Helper()
	g, s, revID := setupTestGraph(t)
	root := t.TempDir()
	g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
	_ = os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o755)
	if err := os.WriteFile(filepath.Join(root, file), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	g.SaveFileExtraction(revID, "testapp", file, "extracted", "provider", facts, "")
	if _, err := g.ResolveExtractions("testapp", revID); err != nil {
		t.Fatal(err)
	}
	es, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
	if len(es) != 1 {
		t.Fatalf("%s: %d edges", file, len(es))
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(es[0].Metadata), &m)
	return m
}

func TestResolve_ChannelClassPerEcosystem(t *testing.T) {
	cases := []struct{ file, src, class, transport string }{
		{"svc/A.java", "package x;\nimport org.apache.kafka.clients.producer.KafkaProducer;\nclass A {}\n", "broker", "kafka"},
		{"svc/B.java", "import org.apache.kafka.streams.KStream;\n", "broker", "kafka"},
		{"svc/K.kt", "import org.springframework.amqp.core.Queue\n", "broker", "rabbitmq"},
		{"svc/a.py", "from confluent_kafka import Producer\n", "broker", "kafka"},
		{"svc/b.py", "import faust\n", "broker", "kafka"},
		{"svc/c.py", "from .events import OrderCreated\n", "unknown", ""},
		{"svc/d.py", "from app import events\n", "unknown", ""},
		{"svc/e.py", "from .kafka import producer\nimport kafka_utils\n", "unknown", ""},
		{"svc/a.go", "package x\n\nimport (\n\t\"fmt\"\n\t\"github.com/nats-io/nats.go\"\n)\n", "broker", "nats"},
		{"svc/b.go", "package x\n\nimport \"github.com/acme/app/kafka\"\n", "unknown", ""},
		{"svc/A.cs", "using Confluent.Kafka;\nclass A {}\n", "broker", "kafka"},
		{"svc/B.cs", "using MassTransit;\n", "broker", ""},
		{"svc/C.cs", "class A { void F() { using var nats = Open(); } }\nusing var nats = Open();\n", "unknown", ""},
		{"svc/a.rs", "use crate::events::OrderCreated;\nuse crate::kafka::Producer;\n", "unknown", ""},
		{"svc/c.ts", "// moved from 'kafkajs'\nconst a = 1;\n", "unknown", ""},
		{"svc/d.ts", "const m = \"message from 'ws' dropped\";\n", "unknown", ""},
		{"svc/e.ts", "import {\n  Kafka,\n} from 'kafkajs';\n", "broker", "kafka"},
		{"svc/f.ts", "export { Kafka } from 'kafkajs';\n", "broker", "kafka"},
		{"svc/g.ts", "const o = { from: 'kafka', x: 1 };\nconst p = {\n  from: 'ws',\n};\n", "unknown", ""},
		{"svc/h.ts", "const t = `\nimport x from 'kafkajs';\n`;\n", "unknown", ""},
		{"svc/i.ts", "import { Processor } from '@nestjs/bull';\n", "broker", "queue"},
		{"svc/j.ts", "import { EventEmitter } from 'events';\n", "local", ""},
		{"svc/k.ts", "import nats from 'nats-streaming-helpers';\n", "unknown", ""},
		{"svc/notes.md", "use kafka for the orders topic\nimport kafkajs\n", "unknown", ""},
	}
	for _, c := range cases {
		m := resolveOne(t, c.file, c.src, `[{"kind":"produces","to":"orders","from_type":"provider"}]`)
		tr, _ := m["transport"].(string)
		if m["channel_class"] != c.class || tr != c.transport {
			t.Errorf("%s: %v", c.file, m)
		}
	}
}

func TestChannelEdge_TransportNotErasedByLaterEmptyFact(t *testing.T) {
	src := "import { Kafka } from 'kafkajs';\n"
	for _, facts := range []string{
		`[{"kind":"produces","to":"orders","transport":"rabbitmq","from_type":"provider"},{"kind":"produces","to":"orders","from_type":"provider"}]`,
		`[{"kind":"produces","to":"orders","from_type":"provider"},{"kind":"produces","to":"orders","transport":"rabbitmq","from_type":"provider"}]`,
	} {
		m := resolveOne(t, "svc/a.ts", src, facts)
		if m["channel_class"] != "broker" || m["transport"] != "kafka" {
			t.Errorf("%v", m)
		}
	}
}

func TestASTProducerPrecision(t *testing.T) {
	for _, tc := range []struct{ name, file, source, topic, class, code string }{
		{"unknown", "svc/notify.ts", `notifier.send('+48500100200', 'hello');`, "", "", CodeProducerUnknownChannel},
		{"socket", "svc/socket.ts", `import { io } from 'socket.io-client'; socket.emit('join_room', { id }, 'ack-text');`, "", "", CodeProducesLocalSkipped},
		{"broker", "svc/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "orders.created", "broker", ""},
		{"test", "svc/something.test.ts", `import { EventEmitter } from 'node:events'; emitter.emit('made-up');`, "", "", CodeProducerTestPath},
		{"gateway", "svc/gateway.ts", `@WebSocketGateway() class Gateway { @WebSocketServer() server: Server; update(x: string) { this.server.emit('table-updated', x); } }`, "", "", CodeProducesLocalSkipped},
		{"redis-publish", "svc/pubsub.ts", `import Redis from 'redis'; redis.publish('orders.created', payload);`, "orders.created", "broker", ""},
		{"ioredis-publish", "svc/pubsub2.ts", `import Redis from 'ioredis'; this.redis.publish('orders.created', payload);`, "orders.created", "broker", ""},
		{"redis-cache-only", "svc/cache.ts", `import Redis from 'ioredis'; cache.send('orders.created', payload);`, "", "", CodeProducerUnknownChannel},
		{"nestjs-websockets-only", "svc/ws.ts", `import { WebSocketGateway } from '@nestjs/websockets'; hub.emit('table-updated', x);`, "", "", CodeProducesLocalSkipped},
		{"eventemitter2-only", "svc/ee.ts", `import { EventEmitter2 } from 'eventemitter2'; bus.emit('order.placed', x);`, "", "", CodeProducesLocalSkipped},
		{"mocks-dir", "svc/__mocks__/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "", "", CodeProducerTestPath},
		{"fixtures-dir", "svc/fixtures/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "", "", CodeProducerTestPath},
		{"stubs-dir", "svc/stubs/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "", "", CodeProducerTestPath},
		{"testdata-dir", "svc/testdata/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "", "", CodeProducerTestPath},
		{"csharp-no-import", "svc/Publisher.cs", `await _producer.ProduceAsync("parcel.dispatched", msg);`, "parcel.dispatched", "broker", ""},
		{"csharp-contest", "svc/Contest.cs", `using Confluent.Kafka; await _producer.ProduceAsync("parcel.dispatched", msg);`, "parcel.dispatched", "broker", ""},
		{"csharp-latest", "svc/Latest.cs", `using Confluent.Kafka; await _producer.ProduceAsync("parcel.dispatched", msg);`, "parcel.dispatched", "broker", ""},
		{"csharp-test", "svc/ParcelTest.cs", `await _producer.ProduceAsync("parcel.dispatched", msg);`, "", "", CodeProducerTestPath},
		{"csharp-tests", "svc/ParcelTests.cs", `await _producer.ProduceAsync("parcel.dispatched", msg);`, "", "", CodeProducerTestPath},
		{"signalr", "svc/Hub.cs", `await Clients.All.SendAsync("parcel.dispatched", msg);`, "", "", CodeProducesLocalSkipped},
		{"ioredis-events", "svc/mixed.ts", `import Redis from 'ioredis'; import { EventEmitter } from 'events'; redis.publish('parcel.dispatched', payload);`, "parcel.dispatched", "broker", ""},
		{"ioredis-nest-ws", "svc/mixed.ts", `import Redis from 'ioredis'; import { WebSocketGateway } from '@nestjs/websockets'; redis.publish('parcel.dispatched', payload);`, "parcel.dispatched", "broker", ""},
		{"queue-in-test", "svc/parcel.spec.ts", `class Parcel { constructor(@InjectQueue('parcel.dispatched') private q: Queue) {} }`, "", "", CodeProducerTestPath},
		{"queue-in-mock", "svc/__mocks__/parcel.ts", `class Parcel { constructor(@InjectQueue('parcel.dispatched') private q: Queue) {} }`, "", "", CodeProducerTestPath},
		{"contests-is-no-test-dir", "svc/contests/producer.ts", `import { Kafka } from 'kafkajs'; producer.publish('orders.created', payload);`, "orders.created", "broker", ""},
	} {
		for _, merge := range []bool{false, true} {
			if !merge && !structural.Supported(tc.file) {
				continue
			}
			path := "structural"
			if merge {
				path = "merge"
			}
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				g, s, rev := setupTestGraph(t)
				absolute := filepath.Join(t.TempDir(), filepath.Base(tc.file))
				if err := os.WriteFile(absolute, []byte(tc.source), 0600); err != nil {
					t.Fatal(err)
				}
				g.channelSourceReader = func(string) ([]byte, error) { return []byte(tc.source), nil }
				tech := []string{"nestjs"}
				r := structural.ExtractFile(tc.file, []byte(tc.source), tech)
				facts, from := r.FactsJSON, r.FromType
				if merge {
					merged, typ := MergeASTFacts(absolute, nil, "", tech)
					b, err := json.Marshal(merged)
					if err != nil {
						t.Fatal(err)
					}
					facts, from = string(b), typ
				}
				g.SaveFileExtraction(rev, "testapp", tc.file, "extracted", from, facts, "")
				if _, err := g.ResolveExtractionsWithOptions("testapp", rev, ResolveOptions{Deterministic: !merge}); err != nil {
					t.Fatal(err)
				}
				edges, err := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
				if err != nil {
					t.Fatal(err)
				}
				nodes, err := s.ListNodes(store.NodeFilter{NodeType: "topic"})
				if err != nil {
					t.Fatal(err)
				}
				if tc.topic == "" {
					code := tc.code
					row := wantLedger(t, g, code, OutcomeDropped, tc.file)
					wantStage := StagePrecision
					if code == CodeProducesLocalSkipped {
						wantStage = StageResolve
					}
					if row.Stage != wantStage || (merge && row.Origin != OriginAST) || len(ledgerRowsOf(g, code)) != 1 {
						t.Fatalf("unexpected precision disposition: %+v", row)
					}
					if len(edges) != 0 || len(nodes) != 0 {
						t.Fatalf("got %d edges and %d topics", len(edges), len(nodes))
					}
				} else if len(edges) != 1 || len(nodes) != 1 || nodes[0].Name != tc.topic || !strings.Contains(edges[0].Metadata, `"channel_class":"`+tc.class+`"`) {
					t.Fatalf("unexpected edges or topics: %+v %+v", edges, nodes)
				}
			})
		}
	}
}

// A reading stored before the producer_candidate flag existed carries the
// parser's produces fact with origin "ast" and nothing else: the gate judges it
// too. A fact the model also stated (ast+llm) and a pure model fact stand.
func TestProducerGateJudgesEveryParserOnlyFact(t *testing.T) {
	for _, tc := range []struct {
		name, file, origin string
		wantTopic          bool
		code               string
		wantOrigin         string // the ledger origin of the drop: who stated the fact (item 43)
	}{
		{"legacy-ast-unknown", "svc/notify.ts", "ast", false, CodeProducerUnknownChannel, OriginAST},
		{"legacy-ast-test", "svc/a.spec.ts", "ast", false, CodeProducerTestPath, OriginAST},
		{"ast+llm", "svc/notify.ts", "ast+llm", true, "", ""},
		{"model", "svc/notify.ts", "", true, "", ""},
		// A producer a test or mock file states is no architecture, whoever states it (item 30); the ledger
		// records who stated it: a pure model fact is not recorded as the parser's.
		{"ast+llm-test", "svc/a.spec.ts", "ast+llm", false, CodeProducerTestPath, OriginAST},
		{"model-test", "svc/a.spec.ts", "", false, CodeProducerTestPath, OriginModel},
		{"llm-test", "svc/__mocks__/a.ts", "llm", false, CodeProducerTestPath, OriginModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s, rev := setupTestGraph(t)
			g.channelSourceReader = func(string) ([]byte, error) { return []byte(`notifier.send('orders.created', 1);`), nil }
			facts := `[{"kind":"produces","to":"orders.created","method":"send","from_type":"provider","confidence":0.95,"origin":"` + tc.origin + `"}]`
			g.SaveFileExtraction(rev, "testapp", tc.file, "extracted", "provider", facts, "")
			if _, err := g.ResolveExtractions("testapp", rev); err != nil {
				t.Fatal(err)
			}
			edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
			if tc.wantTopic != (len(edges) == 1) {
				t.Fatalf("edges = %d, want topic %t", len(edges), tc.wantTopic)
			}
			if tc.code != "" {
				if row := wantLedger(t, g, tc.code, OutcomeDropped, tc.file); row.Origin != tc.wantOrigin {
					t.Errorf("ledger origin of the drop = %q, want %q", row.Origin, tc.wantOrigin)
				}
			}
		})
	}
}

func TestLocalChannelSkipsHaveTheirOwnCodes(t *testing.T) {
	g, s, rev := setupTestGraph(t)
	facts := `[{"kind":"produces","to":"tick","transport":"local","from_type":"provider"},{"kind":"produces","to":"tick","transport":"websocket","from_type":"provider"},{"kind":"consumes","to":"tick","transport":"local","from_type":"provider"}]`
	g.SaveFileExtraction(rev, "testapp", "svc/ticker.ts", "extracted", "provider", facts, "")
	if _, err := g.ResolveExtractions("testapp", rev); err != nil {
		t.Fatal(err)
	}
	if edges, _ := s.ListEdges(store.EdgeFilter{}); len(edges) != 0 {
		t.Fatalf("edges = %+v", edges)
	}
	wantLedger(t, g, CodeProducesLocalSkipped, OutcomeDropped, "svc/ticker.ts")
	if rows := ledgerRowsOf(g, CodeProducesLocalSkipped); len(rows) != 2 {
		t.Errorf("local producer skips: %+v", rows)
	}
	wantLedger(t, g, CodeConsumesLocalSkipped, OutcomeDropped, "svc/ticker.ts")
	if rows := ledgerRowsOf(g, CodeSkipUncoded); len(rows) != 0 {
		t.Fatalf("uncoded skips: %+v", rows)
	}
}

// The C# ProduceAsync call is broker evidence of the parser's fact whether or not the model also stated
// it (ast+llm); a pure model fact has no such evidence (item 33).
func TestClassifyFactChannelCSharpProduceAsyncByOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin string
		want   ChannelClass
	}{{"ast", ChannelBroker}, {"ast+llm", ChannelBroker}, {"", ChannelUnknown}, {"llm", ChannelUnknown}} {
		got, transport := classifyFactChannel(Fact{Kind: "produces", Method: "ProduceAsync", Origin: tc.origin}, "Src/Pub.cs", nil, false)
		if got != tc.want || (tc.want == ChannelBroker && transport != "kafka") {
			t.Errorf("origin %q: %s %q, want %s", tc.origin, got, transport, tc.want)
		}
	}
}

// SendAsync is a socket push only when the fact names no transport or a local one: a broker client with a
// SendAsync method keeps its broker transport (item 34).
func TestSendAsyncIsLocalOnlyWithoutABrokerTransport(t *testing.T) {
	for _, tc := range []struct {
		transport string
		want      ChannelClass
	}{{"", ChannelLocal}, {"local", ChannelLocal}, {"websocket", ChannelLocal}, {"signalr", ChannelLocal}, {"SignalR", ChannelLocal},
		{"hub", ChannelLocal}, {"azure-signalr", ChannelLocal}, {"socketio", ChannelLocal},
		{"pulsar", ChannelBroker}, {"eventhubs", ChannelBroker}, {"kafka", ChannelBroker}} {
		got, _ := classifyFactChannel(Fact{Kind: "produces", Method: "SendAsync", Transport: tc.transport}, "svc/Hub.cs", nil, false)
		if got != tc.want {
			t.Errorf("transport %q: %s, want %s", tc.transport, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, file, transport string
		wantEdge              bool
	}{
		{"pulsar producer", "svc/Publisher.cs", "pulsar", true},
		{"signalr hub", "svc/Hub.cs", "", false},
		{"signalr transport", "svc/SignalRHub.cs", "signalr", false},
		{"hub transport", "svc/Hub2.cs", "hub", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s, rev := setupTestGraph(t)
			facts := `[{"kind":"produces","to":"parcel.dispatched","method":"SendAsync","transport":"` + tc.transport + `","from_type":"provider"}]`
			g.SaveFileExtraction(rev, "testapp", tc.file, "extracted", "provider", facts, "")
			if _, err := g.ResolveExtractions("testapp", rev); err != nil {
				t.Fatal(err)
			}
			edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
			if (len(edges) == 1) != tc.wantEdge {
				t.Fatalf("%d edges, want edge %t", len(edges), tc.wantEdge)
			}
			if !tc.wantEdge {
				wantLedger(t, g, CodeProducesLocalSkipped, OutcomeDropped, tc.file)
			} else if !strings.Contains(edges[0].Metadata, `"channel_class":"broker"`) {
				t.Errorf("edge metadata %s", edges[0].Metadata)
			}
		})
	}
}

// The parser's ProduceAsync method rides along when the model corroborates the fact with a bare
// {"kind":"produces","to":"x"}: parser-only and corroborated facts both resolve to broker/kafka (item 41).
func TestMergeKeepsTheParsersMethodOnACorroboratedProducer(t *testing.T) {
	const file = "Src/OrderPublisher.cs"
	const source = "public class OrderPublisher\n{\n    public async Task Publish(string v)\n    {\n        await _producer.ProduceAsync(\"orders.created\", new Message<string, string> { Value = v });\n    }\n}\n"
	for _, tc := range []struct {
		name, model, origin string
	}{
		{"parser only", `[]`, "ast"},
		{"corroborated without a method", `[{"kind":"produces","to":"orders.created"}]`, "ast+llm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "Src"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, file), []byte(source), 0o644); err != nil {
				t.Fatal(err)
			}
			paths.SetProjectRoot(root)
			t.Cleanup(func() { paths.SetProjectRoot("") })
			merged, _ := MergeASTFactsJSON(file, tc.model, "provider", nil)
			var facts []Fact
			if err := json.Unmarshal([]byte(merged), &facts); err != nil {
				t.Fatalf("merged %s: %v", merged, err)
			}
			var produces []Fact
			for _, f := range facts {
				if f.Kind == "produces" {
					produces = append(produces, f)
				}
			}
			if len(produces) != 1 || produces[0].Origin != tc.origin {
				t.Fatalf("merged producers = %+v, want one with origin %s", produces, tc.origin)
			}
			if produces[0].Method != "ProduceAsync" {
				t.Errorf("the corroborated fact lost the parser's method: %+v", produces[0])
			}
			g, s, rev := setupTestGraph(t)
			g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
			g.SaveFileExtraction(rev, "testapp", file, "extracted", "provider", merged, "")
			if _, err := g.ResolveExtractions("testapp", rev); err != nil {
				t.Fatal(err)
			}
			edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
			if len(edges) != 1 {
				t.Fatalf("%d edges, want 1", len(edges))
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(edges[0].Metadata), &m)
			if m["channel_class"] != "broker" || m["transport"] != "kafka" {
				t.Errorf("edge metadata = %v, want broker/kafka", m)
			}
		})
	}
}
