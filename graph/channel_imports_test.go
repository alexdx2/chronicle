package graph

import (
	"reflect"
	"testing"
)

func TestModuleImports_PerFamily(t *testing.T) {
	cases := []struct {
		file, src string
		want      []string
	}{
		{"a.ts", "import {\n  A,\n  B,\n} from 'kafkajs';\n", []string{"kafkajs"}},
		{"a.ts", "export { Kafka } from 'kafkajs';\nexport * from \"ws\";\n", []string{"kafkajs", "ws"}},
		{"a.ts", "import 'side';\nconst x = require('amqplib/callback_api');\nconst y = await import('nats');\n", []string{"side", "amqplib/callback_api", "nats"}},
		{"a.ts", "const o = {\n  from: 'kafka',\n  to: 'ws',\n};\n", nil},
		{"a.ts", "const s = `\nimport x from 'kafkajs';\n`;\n// import y from 'ws'\n/* import z from 'nats' */\n", nil},
		{"a.ts", "import a from './local';\nimport b from '../up';\n", []string{"./local", "../up"}},
		{"a.py", "from confluent_kafka import Producer\nimport faust, pika as p\n", []string{"confluent_kafka", "faust", "pika"}},
		{"a.py", "from .events import OrderCreated\nfrom .kafka import producer\n", nil},
		{"a.py", "from app import events\n\"\"\"\nimport kafka\n\"\"\"\n# import pika\n", []string{"app"}},
		{"A.java", "import org.apache.kafka.streams.KStream;\nimport static org.junit.Assert.*;\n", []string{"org.apache.kafka.streams.KStream", "org.junit.Assert"}},
		{"A.kt", "import org.springframework.amqp.core.Queue\nimport a.b.C as D\n", []string{"org.springframework.amqp.core.Queue", "a.b.C"}},
		{"a.go", "package x\n\nimport \"fmt\"\nimport (\n\t\"os\"\n\tn \"github.com/nats-io/nats.go\"\n)\n", []string{"fmt", "os", "github.com/nats-io/nats.go"}},
		{"A.cs", "using System;\nusing static MassTransit.Foo;\nusing var nats = Open();\nusing (var c = x) { }\nusing K = Confluent.Kafka;\n", []string{"System", "MassTransit.Foo", "Confluent.Kafka"}},
		{"a.rs", "use crate::events::OrderCreated;\nuse self::a::B;\nuse super::c;\nuse rdkafka::producer::FutureProducer;\nuse async_nats::{Client, Options};\nextern crate lapin;\n", []string{"rdkafka.producer.FutureProducer", "async_nats", "lapin"}},
		{"notes.md", "use kafka for the orders topic\nimport kafkajs\n", nil},
		{"a.yaml", "from: kafka\n", nil},
	}
	for _, c := range cases {
		got := moduleImports(c.file, []byte(c.src))
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %q: got %v want %v", c.file, c.src, got, c.want)
		}
	}
}

func TestChannelClass_UnknownTransportStringFallsThrough(t *testing.T) {
	for _, tr := range []string{"unknown", "none", "http", "grpc", "sse", "memory", "internal", "in_process", "event_emitter", "socketio"} {
		if got := ClassifyChannel(tr, nil, false); got != ChannelUnknown {
			t.Errorf("%s: %s", tr, got)
		}
		if got := ClassifyChannel(tr, []string{"kafkajs"}, false); got != ChannelBroker {
			t.Errorf("%s with kafkajs: %s", tr, got)
		}
	}
}

func TestModuleImports_MaskingGaps(t *testing.T) {
	cases := []struct {
		name, file, src string
		want            []string
	}{
		{"mts line comment", "a.mts", "// import { Kafka } from 'kafkajs'\n", nil},
		{"cts block comment", "a.cts", "/* const k = require('kafkajs') */\n", nil},
		{"scala block comment", "a.scala", "/*\nimport org.apache.kafka.X\n*/\nobject A\n", nil},
		{"go raw string", "a.go", "package x\n\nvar s = `\nimport \"github.com/segmentio/kafka-go\"\n`\n", nil},
		{"java text block", "A.java", "class A { String s = \"\"\"\nimport org.apache.kafka.X;\n\"\"\"; }\n", nil},
		{"kotlin raw string", "A.kt", "val s = \"\"\"\nimport org.apache.kafka.X\n\"\"\"\n", nil},
		{"cs verbatim", "A.cs", "class A { string s = @\"\nusing Confluent.Kafka;\n\"; }\n", nil},
		{"rust raw string", "a.rs", "const S: &str = r#\"\nuse rdkafka::X;\n\"#;\n", nil},
		{"rust multi-line string", "a.rs", "const S: &str = \"\nuse rdkafka::X;\n\";\n", nil},
		{"go one-line block", "a.go", "package x\n\nimport (\"fmt\")\n\nvar s = \"github.com/segmentio/kafka-go\"\nvar t = `\n\"github.com/nats-io/nats.go\"\n`\n", []string{"fmt"}},
		{"js regex backtick before import", "a.ts", "const r = /`/; import { Kafka } from 'kafkajs';\n", []string{"kafkajs"}},
		{"js regex backtick then template", "a.ts", "const r = /`/;\nconst t = `\nimport x from 'kafkajs';\n`;\n", nil},
		{"jsx text", "a.tsx", "const A = () => <pre>import k from 'kafkajs'</pre>;\n", nil},
		{"jsx text in function", "a.tsx", "function A() {\n  return (\n    <pre>\n      import k from 'kafkajs'\n    </pre>\n  );\n}\n", nil},
		{"asi imports", "a.ts", "import a from 'a'\nimport b from 'kafkajs'\n", []string{"a", "kafkajs"}},
		{"cs alias generic", "A.cs", "using K = Confluent.Kafka.Producer<string,string>;\n", []string{"Confluent.Kafka.Producer"}},
		{"rust leading colons", "a.rs", "use ::rdkafka::X;\n", []string{"rdkafka.X"}},
		{"rust same-crate mod", "a.rs", "mod kafka;\nuse kafka::X;\n", nil},
	}
	for _, c := range cases {
		got := moduleImports(c.file, []byte(c.src))
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
