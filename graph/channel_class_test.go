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

func TestResolve_ChannelClassPerEcosystem(t *testing.T) {
	cases := []struct{ file, src, class, transport string }{
		{"svc/A.java", "package x;\nimport org.apache.kafka.clients.producer.KafkaProducer;\nclass A {}\n", "broker", "kafka"},
		{"svc/a.py", "from confluent_kafka import Producer\n", "broker", "kafka"},
		{"svc/b.py", "import faust\n", "broker", "kafka"},
		{"svc/a.go", "package x\n\nimport (\n\t\"fmt\"\n\t\"github.com/nats-io/nats.go\"\n)\n", "broker", "nats"},
		{"svc/A.cs", "using Confluent.Kafka;\nclass A {}\n", "broker", "kafka"},
		{"svc/c.ts", "// moved from 'kafkajs'\nconst a = 1;\n", "unknown", ""},
		{"svc/d.ts", "const m = \"message from 'ws' dropped\";\n", "unknown", ""},
	}
	for _, c := range cases {
		g, s, revID := setupTestGraph(t)
		root := t.TempDir()
		g.SetConfigHosts("testapp", &ConfigHosts{Root: root})
		_ = os.MkdirAll(filepath.Join(root, "svc"), 0o755)
		if err := os.WriteFile(filepath.Join(root, c.file), []byte(c.src), 0o644); err != nil {
			t.Fatal(err)
		}
		g.SaveFileExtraction(revID, "testapp", c.file, "extracted", "provider", `[{"kind":"produces","to":"orders","from_type":"provider"}]`, "")
		if _, err := g.ResolveExtractions("testapp", revID); err != nil {
			t.Fatal(err)
		}
		es, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
		if len(es) != 1 {
			t.Fatalf("%s: %d edges", c.file, len(es))
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(es[0].Metadata), &m)
		tr, _ := m["transport"].(string)
		if m["channel_class"] != c.class || tr != c.transport {
			t.Errorf("%s: %v", c.file, m)
		}
	}
}
