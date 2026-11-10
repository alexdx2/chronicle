package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
