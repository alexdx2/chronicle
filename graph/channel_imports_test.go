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
	for _, tr := range []string{"unknown", "none", "http", "grpc", "sse", "memory", "internal"} {
		if got := ClassifyChannel(tr, nil, false); got != ChannelUnknown {
			t.Errorf("%s: %s", tr, got)
		}
		if got := ClassifyChannel(tr, []string{"kafkajs"}, false); got != ChannelBroker {
			t.Errorf("%s with kafkajs: %s", tr, got)
		}
	}
}

func TestChannelClass_LocalSpellingsAreNormalized(t *testing.T) {
	for _, tr := range []string{"in_process", "event_emitter", "socketio", "socket.io"} {
		if got := ClassifyChannel(tr, []string{"kafkajs"}, false); got != ChannelLocal {
			t.Errorf("%s: %s", tr, got)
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

func TestModuleImports_JSFamilyRealParse(t *testing.T) {
	k := []string{"kafkajs"}
	longComment := "/*\n * It's a \"long\" comment with `backticks`, a path a/b/c, // slashes and 'quotes'\n" +
		" * import x from 'ws'\n * const y = require(\"nats\")\n */\n"
	nest := "import { Controller, Get } from '@nestjs/common';\nimport { EventPattern } from '@nestjs/microservices';\n\n" +
		"@Controller('orders')\nexport class OrdersController {\n  constructor(private readonly svc: OrdersService) {}\n\n" +
		"  @Get(':id')\n  async one(@Param('id') id: string) {\n    const key = `order:${id}:${this.svc.ns ? `{${this.svc.ns}}` : ''}`;\n" +
		"    return this.svc.get(key);\n  }\n\n  @EventPattern('order.created')\n  handle(@Payload() p: OrderDto) {\n    this.log(`got ${p.id}`);\n  }\n}\n"
	cases := []struct {
		name, file, src string
		want            []string
	}{
		// the regressions of the token scan
		{"bom then import", "a.ts", "\uFEFFimport { Kafka } from 'kafkajs';\n", k},
		{"after ] without semicolon", "a.ts", "const xs = [1, 2]\nimport { Kafka } from 'kafkajs'\n", k},
		{"after > without semicolon", "a.ts", "const m = new Map<string, number>\nimport { Kafka } from 'kafkajs'\n", k},
		{"after template without semicolon", "a.ts", "const s = `a`\nimport { Kafka } from 'kafkajs'\n", k},
		{"after regex without semicolon", "a.ts", "const r = /a{2}/\nimport { Kafka } from 'kafkajs'\n", k},
		{"after ++ without semicolon", "a.ts", "let i = 0\ni++\nimport { Kafka } from 'kafkajs'\n", k},
		{"after nested template", "a.ts", "const ok = true;\nconst s = `a ${ok ? `{` : ''} b`;\nimport { Kafka } from 'kafkajs';\n", k},
		{"after arrow returning regex with brace", "a.ts", "const f = (x) => /\\{/.test(x);\nimport { Kafka } from 'kafkajs';\n", k},

		// the residual false positives of the token scan
		{"regex after arrow with backtick then template", "a.ts", "const f = (x) => /`/.test(x);\nconst t = `\nimport k from 'kafkajs'\n`;\n", nil},
		{"regex after paren with backtick then template", "a.ts", "if (a) /`/.test(b);\nconst t = `\nimport k from 'kafkajs'\n`;\n", nil},
		{"regex after arrow with backtick then template starting with semicolon", "a.ts", "const f = (x) => /`/.test(x);\nconst t = `;\nimport k from 'kafkajs'\n`;\n", nil},
		{"regex after paren with backtick then template starting with semicolon", "a.ts", "if (a) /`/.test(b);\nconst t = `;\nimport k from 'kafkajs'\n`;\n", nil},
		{"jsx text lines in top-level arrow", "a.tsx", "const A = () => (\n<p>\nHow to use\nimport k from 'kafkajs'\n</p>\n);\n", nil},

		// what passed before keeps passing
		{"named one line", "a.ts", "import { Kafka } from 'kafkajs';\n", k},
		{"named multi-line type as", "a.ts", "import {\n  Kafka,\n  type Producer,\n  Consumer as C,\n} from 'kafkajs';\n", k},
		{"default", "a.ts", "import kafka from 'kafkajs';\n", k},
		{"default and named", "a.ts", "import kafka, { Kafka } from 'kafkajs';\n", k},
		{"namespace", "a.ts", "import * as kafka from 'kafkajs';\n", k},
		{"import type", "a.ts", "import type { Kafka } from 'kafkajs';\n", k},
		{"side effect", "a.ts", "import 'kafkajs';\n", k},
		{"export star", "a.ts", "export * from 'kafkajs';\n", k},
		{"export star as", "a.ts", "export * as k from 'kafkajs';\n", k},
		{"export named from", "a.ts", "export { Kafka } from 'kafkajs';\n", k},
		{"require top level", "a.js", "const { Kafka } = require('kafkajs');\n", k},
		{"require in function", "a.cjs", "function connect() {\n  const { Kafka } = require('kafkajs');\n  return new Kafka({});\n}\n", k},
		{"import equals require", "a.ts", "import k = require('kafkajs');\n", k},
		{"dynamic import in async function", "a.mjs", "async function load() {\n  const m = await import('kafkajs');\n  return m;\n}\n", k},
		{"after long block comment", "a.ts", longComment + "import { Kafka } from 'kafkajs';\n", k},
		{"after use strict with semicolon", "a.js", "'use strict';\nimport { Kafka } from 'kafkajs';\n", k},
		{"after use strict without semicolon", "a.js", "'use strict'\nimport { Kafka } from 'kafkajs'\n", k},
		{"shebang then import", "a.mjs", "#!/usr/bin/env node\nimport { Kafka } from 'kafkajs';\n", k},
		{"crlf", "a.ts", "import {\r\n  Kafka,\r\n} from 'kafkajs';\r\nconst x = 1;\r\n", k},
		{"nestjs decorators and templates", "a.ts", nest + "import { Kafka } from 'kafkajs';\n", []string{"@nestjs/common", "@nestjs/microservices", "kafkajs"}},
		{"division and regex then require", "a.js", "function f(a, b) {\n  const r = a / b / 2;\n  const ok = /['\"`]/g.test(String(r));\n  const k = require('kafkajs');\n  return ok && k;\n}\n", k},
		{"tsx self-closing then require", "a.tsx", "export const A = () => <div><br /><Foo bar=\"x\" /></div>;\nconst k = require('kafkajs');\n", k},
		{"jsx in js then require", "a.jsx", "export const A = () => <div><br /></div>;\nconst k = require('kafkajs');\n", k},
		{"after class body", "a.ts", "class A {\n  m() { return 1 }\n}\nimport { Kafka } from 'kafkajs'\n", k},
		{"after declare global", "a.ts", "declare global {\n  interface Window { x: number }\n}\nimport { Kafka } from 'kafkajs';\n", k},
		{"after as const", "a.ts", "const xs = ['a', 'b'] as const\nimport { Kafka } from 'kafkajs'\n", k},
		{"after generics", "a.ts", "function id<T extends Record<string, Array<number>>>(x: T): T { return x }\nconst y = id<{ a: number[] }>({ a: [] })\nimport { Kafka } from 'kafkajs'\n", k},
		{"import attributes", "a.ts", "import cfg from 'kafkajs' with { type: 'json' };\n", k},
		{"mts and cts imports", "a.mts", "import { Kafka } from 'kafkajs';\n", k},
		{"cts require", "a.cts", "import k = require('kafkajs');\nconst n = require('nats');\n", []string{"kafkajs", "nats"}},

		// negatives
		{"object key from", "a.ts", "const o = {\n  from: 'kafkajs',\n};\n", nil},
		{"import text in string", "a.ts", "const s = \"import k from 'kafkajs'\";\nconst r = 'require(\"kafkajs\")';\n", nil},
		{"import text in template", "a.ts", "const s = `\nimport k from 'kafkajs';\nconst x = require('kafkajs');\n`;\n", nil},
		{"line comment", "a.ts", "// import { Kafka } from 'kafkajs'\n// require('kafkajs')\n", nil},
		{"block comment", "a.ts", "/*\nimport { Kafka } from 'kafkajs'\n*/\n", nil},
		{"mts line comment", "a.mts", "// import { Kafka } from 'kafkajs'\n", nil},
		{"cts block comment", "a.cts", "/* const k = require('kafkajs') */\n", nil},
		{"jsx pre text", "a.tsx", "const A = () => <pre>import k from 'kafkajs'</pre>;\n", nil},
		{"member require", "a.js", "const k = loader.require('kafkajs');\n", nil},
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
	// a relative specifier is read as written and never classifies a channel
	if got := ClassifyChannel("", moduleImports("a.ts", []byte("import { producer } from './kafka';\n")), false); got != ChannelUnknown {
		t.Errorf("relative ./kafka: class %s", got)
	}
}

func TestModuleImports_StringMaskResiduals(t *testing.T) {
	cases := []struct {
		name, file, src string
		want            []string
	}{
		{"cs interpolated verbatim @$", "A.cs", "using System;\nclass A { string s = @$\"\nusing Confluent.Kafka;\n\"; }\n", []string{"System"}},
		{"cs interpolated verbatim $@", "A.cs", "using System;\nclass A { string s = $@\"\nusing Confluent.Kafka;\n\"; }\n", []string{"System"}},
		{"go raw string ending in backslash", "a.go", "package x\n\nimport \"fmt\"\n\nvar a = `C:\\`\nvar b = `\nimport \"github.com/segmentio/kafka-go\"\n`\n", []string{"fmt"}},
	}
	for _, c := range cases {
		got := moduleImports(c.file, []byte(c.src))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
