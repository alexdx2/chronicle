package graph

import "testing"

// H2 (review W9 1.1, 1.2, controller finding): a claim is dropped only on positive evidence that its name is no
// channel. The origin of the receiver is followed into the repository (imports, wrappers, fields, typed
// declarations with generic arguments); when it cannot be determined the claim stays and the ledger says so.

func chJudge(t *testing.T, files map[string]string, file, name string) (string, string) {
	t.Helper()
	g, _ := sitesOf(t, files, file)
	return g.channelPositive(file, name)
}

func TestChannelsW9_ClientsFromAnotherFileAndWrappers(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		file  string
		ch    string
	}{
		{"client exported from a repository module", map[string]string{
			"src/kafka.ts":  "import { Kafka } from 'kafkajs'\nexport const producer = new Kafka({ brokers: [] }).producer()\n",
			"src/orders.ts": "import { producer } from './kafka'\nexport async function place() {\n  await producer.send({ topic: 'orders.created', messages: [] })\n}\n",
		}, "src/orders.ts", "orders.created"},
		{"repository wrapper service", map[string]string{
			"src/bus.ts":    "import { Kafka } from 'kafkajs'\nexport class EventBus {\n  private p = new Kafka({ brokers: [] }).producer()\n  publish(topic: string, m: any) { return this.p.send({ topic, messages: [m] }) }\n}\n",
			"src/orders.ts": "import { EventBus } from './bus'\nexport class Orders {\n  constructor(private readonly bus: EventBus) {}\n  async place() { await this.bus.publish('orders.created', {}) }\n}\nnew Orders(new EventBus()).place()\n",
		}, "src/orders.ts", "orders.created"},
		{"go struct field", map[string]string{
			"pub.go":  "package pub\n\nimport \"github.com/nats-io/nats.go\"\n\ntype P struct {\n\tnc *nats.Conn\n}\n\nfunc (p *P) Send(b []byte) error {\n\treturn p.nc.Publish(\"orders.created\", b)\n}\n",
			"main.go": "package pub\n\nfunc run(p *P) { p.Send(nil) }\n",
		}, "pub.go", "orders.created"},
		{"go struct field with a receiver named like a keyword", map[string]string{
			"pub.go":  "package pub\n\nimport \"github.com/nats-io/nats.go\"\n\ntype P struct {\n\tnc *nats.Conn\n}\n\nfunc (this *P) Send(b []byte) error {\n\treturn this.nc.Publish(\"orders.created\", b)\n}\n",
			"main.go": "package pub\n\nfunc run(p *P) { p.Send(nil) }\n",
		}, "pub.go", "orders.created"},
		{"go multi-assign binds every name", map[string]string{
			"pub.go": "package pub\n\nimport \"github.com/nats-io/nats.go\"\n\nfunc Send(b []byte) error {\n\tnc, _ := nats.Connect(\"x\")\n\treturn nc.Publish(\"orders.created\", b)\n}\n",
		}, "pub.go", "orders.created"},
		{"go multi-assign with an error name", map[string]string{
			"pub.go": "package pub\n\nimport \"github.com/nats-io/nats.go\"\n\nfunc Send(b []byte) error {\n\tnc, err := nats.Connect(\"x\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nc.Publish(\"orders.created\", b)\n}\n",
		}, "pub.go", "orders.created"},
		{"c# generic type with a comma", map[string]string{
			"Pub.cs": "using Confluent.Kafka;\npublic class OrderPublisher\n{\n    private readonly IProducer<string, string> _producer;\n    public OrderPublisher(IProducer<string, string> producer) { _producer = producer; }\n    public async Task Publish(string v)\n    {\n        await _producer.ProduceAsync(\"orders.created\", new Message<string, string> { Value = v });\n    }\n}\n",
			"Use.cs": "public class C { void M(OrderPublisher p) { p.Publish(\"x\"); } }\n",
		}, "Pub.cs", "orders.created"},
		{"java generic field with a comma", map[string]string{
			"Pub.java": "import org.springframework.kafka.core.KafkaTemplate;\npublic class OrderPublisher {\n    private final KafkaTemplate<String, OrderEvent> template;\n    public OrderPublisher(KafkaTemplate<String, OrderEvent> t) { this.template = t; }\n    public void publish(OrderEvent e) { template.send(\"orders.created\", e); }\n}\n",
			"Use.java": "public class C { void m(OrderPublisher p) { p.publish(null); } }\n",
		}, "Pub.java", "orders.created"},
		{"java field without generics", map[string]string{
			"Pub.java": "import org.springframework.kafka.core.KafkaTemplate;\npublic class OrderPublisher {\n    private final KafkaTemplate tpl;\n    public void publish(OrderEvent e) { tpl.send(\"orders.created\", e); }\n}\n",
			"Use.java": "public class C { void m(OrderPublisher p) { p.publish(null); } }\n",
		}, "Pub.java", "orders.created"},
		{"python channel imported from a repository module", map[string]string{
			"app/messaging.py": "import pika\nchannel = pika.BlockingConnection().channel()\n",
			"app/orders.py":    "from app.messaging import channel\n\ndef place():\n    channel.basic_publish(exchange=\"\", routing_key=\"orders.created\", body=b\"\")\n",
		}, "app/orders.py", "orders.created"},
		{"python module imported whole under an alias", map[string]string{
			"app/messaging.py": "import pika\nchannel = pika.BlockingConnection().channel()\n",
			"app/orders.py":    "import app.messaging as msg\n\ndef place():\n    msg.channel.basic_publish(exchange=\"\", routing_key=\"orders.created\", body=b\"\")\n",
		}, "app/orders.py", "orders.created"},
		{"consumer in a method called through an instance in another file (constructor without new)", map[string]string{
			"src/Consumers.kt": "import io.nats.client.Connection\n\nclass Consumers(private val cfg: Cfg, private val client: Connection) {\n    fun registerNatsListeners() {\n        client.subscribe(\"orders.q\")\n    }\n}\n",
			"src/Main.kt":      "fun main() {\n    val consumers = Consumers(cfg, client)\n    consumers.registerNatsListeners()\n}\n",
		}, "src/Consumers.kt", "orders.q"},
	}
	eachLexicon3(t, []string{"drop", "emit", "publish"}, func(t *testing.T) {
		for _, c := range cases {
			if code, why := chJudge(t, c.files, c.file, c.ch); code != "" {
				t.Errorf("%s: dropped %s (%s)", c.name, code, why)
			}
		}
	})
}

func TestChannelsW9_NoChannelByPositiveEvidence(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		file  string
		ch    string
		want  string
	}{
		{"a name that shares a path segment with an external import", map[string]string{
			"src/db.ts":  "import { PrismaClient } from '@prisma/client'\nexport const db = new PrismaClient()\n",
			"src/a.ts":   "import { LocalBus } from './bus'\nconst client = new LocalBus()\nclient.emit('alpha')\n",
			"src/bus.ts": "export class LocalBus { emit(n: string) {} }\n",
		}, "src/a.ts", "alpha", CodeChRepoReceiver},
		{"a side-effect import binds nothing", map[string]string{
			"src/a.ts": "import 'reflect-metadata'\nconst bus = new Emitter()\nbus.emit('alpha')\n",
		}, "src/a.ts", "alpha", CodeChRepoReceiver},
		{"a bare call of a runtime builtin", map[string]string{
			"app/a.py": "def f():\n    print(\"orders.created\")\n",
		}, "app/a.py", "orders.created", CodeChRepoReceiver},
		{"a repository wrapper that hands the name to nothing outside", map[string]string{
			"src/bus.ts": "export class LocalBus {\n  private log: string[] = []\n  emit(n: string) { this.log.push(n) }\n}\n",
			"src/a.ts":   "import { LocalBus } from './bus'\nconst b = new LocalBus()\nb.emit('alpha')\n",
		}, "src/a.ts", "alpha", CodeChRepoReceiver},
		{"a value in a DTO keyword argument", map[string]string{
			"app/dto.py": "class ShipDto:\n    pass\n",
			"app/a.py":   "from app.dto import ShipDto\nx = ShipDto(status=\"shipped_ok\")\n",
		}, "app/a.py", "shipped_ok", CodeChNoSite},
		{"a consumer in a method nothing calls", map[string]string{
			"app/d.py": "import pika\nclass W:\n    def run(self):\n        ch = pika.connect()\n        ch.subscribe(\"orders.q\")\n",
		}, "app/d.py", "orders.q", CodeChUnreached},
		{"a consumer in a method whose name no file mentions but a homonym type is called", map[string]string{
			"src/A.kt": "import io.nats.client.Connection\n\nclass Alpha(private val c: Connection) {\n    fun listen() { c.subscribe(\"orders.q\") }\n}\n",
		}, "src/A.kt", "orders.q", CodeChUnreached},
	}
	eachLexicon3(t, []string{"drop", "emit", "publish"}, func(t *testing.T) {
		for _, c := range cases {
			if code, why := chJudge(t, c.files, c.file, c.ch); code != c.want {
				t.Errorf("%s: got %q (%s), want %q", c.name, code, why, c.want)
			}
		}
	})
}

// A receiver whose origin nothing shows stays, with a row that says it is unsure.
func TestChannelsW9_UnknownOriginStaysUnsure(t *testing.T) {
	eachLexicon3(t, []string{"drop"}, func(t *testing.T) {
		code, _ := chJudge(t, map[string]string{"app/a.py": "def f(ch):\n    ch.drop(\"orders.created\", b\"\")\n"}, "app/a.py", "orders.created")
		if code != CodeChUnsure {
			t.Errorf("a parameter of no known type: %q", code)
		}
	})
}

// The method is reached by a call on an instance of its type in another file; a homonym on an unknown receiver
// keeps the claim, a method nobody mentions does not.
func TestChannelsW9_MethodReachedThroughInstance(t *testing.T) {
	files := map[string]string{
		"src/Consumers.kt": "import io.nats.client.Connection\n\nclass Consumers(private val client: Connection) {\n    fun registerNatsListeners() {\n        client.subscribe(\"orders.q\")\n    }\n}\n",
		"src/Main.kt":      "fun main() {\n    val consumers = Consumers(client)\n    consumers.registerNatsListeners()\n}\n",
	}
	if code, why := chJudge(t, files, "src/Consumers.kt", "orders.q"); code != "" {
		t.Errorf("called through an instance: %q %s", code, why)
	}
	delete(files, "src/Main.kt")
	files["src/Other.kt"] = "fun other() { }\n"
	if code, _ := chJudge(t, files, "src/Consumers.kt", "orders.q"); code != CodeChUnreached {
		t.Errorf("never called: %q", code)
	}
}
