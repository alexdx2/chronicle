package verify

import (
	"encoding/json"
	"testing"
)

func TestChannelNameEvidence(t *testing.T) {
	tests := []struct {
		label, file, source, claim, status string
		cited, wantLine, previousLine      int
	}{
		{label: "client connected listener", source: "client.on('connected', done)", claim: "connected", status: "unverified"},
		{label: "client subscribed listener", source: "sub.once('subscribed', done)", claim: "subscribed", status: "unverified"},
		{label: "client publication listener with nearby subscription", source: "const sub = client.newSubscription('publication')\nsub.on('publication', done)", claim: "publication", status: "unverified", cited: 2},
		{label: "browser listener", source: "socket.addEventListener('message', done)", claim: "message", status: "unverified"},
		{label: "WebSocket switch", source: "switch (msg.type) { case 'setup': break }", claim: "setup", status: "unverified"},
		{label: "WebSocket type comparison", source: "if (msg.type === 'prompt') handle()", claim: "prompt", status: "unverified"},
		{label: "WebSocket send", source: "socket.send('prompt')", claim: "prompt", status: "unverified"},
		{label: "publisher-named WebSocket send", source: "publisherSocket.send('prompt')", claim: "prompt", status: "unverified"},
		{label: "broker send", source: "publisher.send('orders', payload)", claim: "orders", status: "valid", wantLine: 1},
		{label: "module import", source: "import { push } from './call-state-push'", claim: "call-state-push", status: "unverified"},
		{label: "require path", source: "const push = require('call-state-push')", claim: "call-state-push", status: "unverified"},
		{label: "TypeScript type", source: "type CopilotEvent = { name: string }", claim: "CopilotEvent", status: "unverified"},
		{label: "TypeScript interface", source: "interface CopilotEvent { name: string }", claim: "CopilotEvent", status: "unverified"},
		{label: "HTTP action", source: "deps.adapterCall('bot-call-event', body)", claim: "bot-call-event", status: "unverified"},
		{label: "local emitter", source: "emitter.emit('outbound_dial', event)", claim: "outbound_dial", status: "unverified"},
		{label: "property expression", source: "log(event.name)", claim: "event.name", status: "unverified"},
		{label: "absent", source: "broker.publish('orders', payload)", claim: "returns", status: "unverified"},
		{label: "payload literal", source: "broker.publish('orders', { name: 'returns' })", claim: "returns", status: "unverified"},
		{label: "computed expression's inner literal", source: "broker.publish(buildName('orders'), payload)", claim: "orders", status: "unsupported"},
		{label: "commented broker call", source: "// broker.publish('orders', payload)\nemitter.emit('orders', payload)", claim: "orders", status: "unverified"},
		{label: "Centrifugo subscription", source: "client.newSubscription('publication')", claim: "publication", status: "valid", wantLine: 1},
		{label: "Centrifugo publish", source: "api.publish({ channel: 'support:123', data: event })", claim: "support:123", status: "valid", wantLine: 1},
		{label: "templated channel", source: "client.publish(`support:${id}`, event)", claim: "support:{threadId}", status: "valid", wantLine: 1},
		{label: "concatenated subscription", source: "newSubscription('support:' + id)", claim: "support:{threadId}", status: "valid", wantLine: 1},
		{label: "concatenated publish field", source: "publish({ channel: 'support:' + id })", claim: "support:{threadId}", status: "valid", wantLine: 1},
		{label: "NestJS event pattern", source: "@EventPattern('orders')\nhandle() {}", claim: "orders", status: "valid", wantLine: 1},
		{label: "NestJS message pattern", source: "@MessagePattern('orders')\nhandle() {}", claim: "orders", status: "valid", wantLine: 1},
		{label: "NestJS object message pattern", source: "@MessagePattern({ cmd: 'orders' })\nhandle() {}", claim: "orders", status: "unsupported", cited: 1},
		{label: "NestJS event pattern with payload decorator", source: "@EventPattern('orders')\nasync handle(@Payload() data) {}", claim: "orders", status: "valid", cited: 2, wantLine: 1},
		{label: "non-decorator message pattern", source: "messagePattern('orders')", claim: "orders", status: "unverified"},
		{label: "same-file constant without citation", source: "const TOPIC = 'orders'\nproducer.send({ topic: TOPIC })", claim: "orders", status: "valid", wantLine: 2},
		{label: "same-file constant cited at declaration", source: "const TOPIC = 'orders'\nproducer.send({ topic: TOPIC })", claim: "orders", status: "valid", cited: 1, wantLine: 2},
		{label: "same-file constant cited at use", source: "const TOPIC = 'orders'\nproducer.send({ topic: TOPIC })", claim: "orders", status: "valid", cited: 2, wantLine: 2},
		{label: "unrelated constant", source: "const TOPIC = 'orders'\nproducer.send({ topic: 'returns' })", claim: "orders", status: "unverified", cited: 1},
		{label: "local publish wraps emitter", source: "function publish(name, data) { emitter.emit(name, data) }\npublish('orders', data)", claim: "orders", status: "unverified", cited: 2},
		{label: "local publish arrow wraps emitter", source: "const publish = (name, data) => { emitter.emit(name, data) }\npublish('orders', data)", claim: "orders", status: "unverified", cited: 2},
		{label: "broker method beside local publish", source: "function publish(name, data) { emitter.emit(name, data) }\nbroker.publish('orders', data)", claim: "orders", status: "valid", cited: 2, wantLine: 2},
		{label: "relocate broker citation", source: "const unrelated = 1\nbroker.publish('orders', data)", claim: "orders", status: "valid", cited: 1, previousLine: 1, wantLine: 2},
		{label: "computed publish", source: "realtime.publish(supportChannel(input.thread.id), event)", claim: "supportChannel(input.thread.id)", status: "unsupported"},
		{label: "computed name claimed as concrete", source: "broker.publish(supportChannel(id), event)", claim: "support:42", status: "unsupported", cited: 1},
		{label: "computed name without citation", source: "broker.publish(supportChannel(id), event)", claim: "support:42", status: "unsupported"},
		{label: "computed fallback without citation", source: "broker.publish(config.channel ?? defaultChannel, event)", claim: "support:42", status: "unsupported"},
		{label: "computed name cited at closing line", source: "broker.publish({\n  channel: supportChannel(id),\n  data: event\n})", claim: "support:42", status: "unsupported", cited: 4},
		{label: "payload constructor", file: "Producer.cs", source: `endpoint.Publish(new OrderCreated())`, claim: "OrderCreated", status: "unverified", cited: 1},
		{label: "computed subscription", source: "centrifuge.newSubscription(session.channel)", claim: "support:{threadId}", status: "unsupported", cited: 1},
		{label: "computed subscription with a different spelling", source: "centrifuge.newSubscription(token.channel)", claim: "<dynamic:token.channel>", status: "unsupported", cited: 1},
		{label: "NATS publish", source: "nc.publish('events.orders', payload)", claim: "events.orders", status: "valid", wantLine: 1},
		{label: "NATS subscribe", source: "nc.subscribe('events.orders', opts)", claim: "events.orders", status: "valid", wantLine: 1},
		{label: "second subscribe argument on a generic receiver", source: "sub.subscribe('first', 'second')", claim: "second", status: "valid", wantLine: 1},
		{label: "second psubscribe argument on a generic receiver", source: "sub.psubscribe('first', 'second')", claim: "second", status: "valid", wantLine: 1},
		{label: "multiline Kafka send", source: "producer.send({\n  topic: 'orders',\n  messages\n})", claim: "orders", status: "valid", cited: 4, wantLine: 2},
		{label: "Kafka topics", source: "consumer.subscribe({ topics: ['orders', 'returns'] })", claim: "returns", status: "valid", wantLine: 1},
		{label: "Kafka Confluent", file: "Producer.cs", source: `producer.ProduceAsync("orders", payload)`, claim: "orders", status: "valid", wantLine: 1},
		{label: "AMQP binding", source: "channel.bindQueue('order-queue', 'orders', '#')", claim: "orders", status: "valid", wantLine: 1},
		{label: "AMQP routing key", source: "channel.bindQueue('order-queue', 'orders', 'order.created')", claim: "order.created", status: "unverified"},
		{label: "AMQP queue declaration", source: "ch.assertQueue('orders')", claim: "orders", status: "valid", wantLine: 1},
		{label: "AMQP exchange declaration", source: "ch.assertExchange('orders', 'topic')", claim: "orders", status: "valid", wantLine: 1},
		{label: "AMQP send to queue", source: "ch.sendToQueue('orders', body)", claim: "orders", status: "valid", wantLine: 1},
		{label: "Redis publish", file: "main.go", source: `rdb.Publish(ctx, "orders", body)`, claim: "orders", status: "valid", wantLine: 1},
		{label: "Redis subscribe", source: "redis.sendCommand(['SUBSCRIBE', 'orders'])", claim: "orders", status: "valid", wantLine: 1},
		{label: "literal Redis call command", source: `redis.call("publish", 'chan')`, claim: "chan", status: "valid", wantLine: 1},
		{label: "identifier Redis call command", source: "redis.call(PUBLISH, 'chan')", claim: "chan", status: "unverified"},
		{label: "topic declaration", source: "app.topic('orders')", claim: "orders", status: "valid", wantLine: 1},
		{label: "channel declaration", source: "client.channel('orders')", claim: "orders", status: "valid", wantLine: 1},
		{label: "consumer", source: "ch.consume('orders', handler)", claim: "orders", status: "valid", wantLine: 1},
		{label: "Spring Kafka listener", file: "Orders.java", source: "@KafkaListener(\n  topics = {\"orders\", \"returns\"}, groupId = \"app\"\n)", claim: "returns", status: "valid", cited: 1, wantLine: 2},
		{label: "Spring Kafka group ID", file: "Orders.java", source: `@KafkaListener(topics = "orders", groupId = "returns")`, claim: "returns", status: "unverified"},
		{label: "Spring Kafka placeholder", file: "Orders.java", source: `@KafkaListener(topics = "${orders.topic}")`, claim: "orders", status: "unsupported", cited: 1},
		{label: "Spring Rabbit listener", file: "Orders.java", source: `@RabbitListener(queues = "orders")`, claim: "orders", status: "valid", wantLine: 1},
		{label: "Spring Rabbit queue declaration", file: "Orders.java", source: `@RabbitListener(queuesToDeclare = @Queue(value = "orders"))`, claim: "orders", status: "valid", wantLine: 1},
		{label: "Spring JMS listener", file: "Orders.java", source: `@JmsListener(destination = "orders")`, claim: "orders", status: "valid", wantLine: 1},
		{label: "Spring local event listener", file: "Orders.java", source: `@EventListener(OrderCreated.class)`, claim: "OrderCreated", status: "unverified"},
		{label: "message discriminator", source: "await appendCallEvent(call.id, { type: 'outbound_dial' })", claim: "outbound_dial", status: "unverified"},
		{label: "unknown call with the literal", source: "dispatcher.fire('orders', payload)", claim: "orders", status: "unsupported"},
		{label: "constant read by an unknown call", source: "const TOPIC = 'orders'\ndispatcher.fire(TOPIC, payload)", claim: "orders", status: "unsupported"},
		{label: "constant read only by a listener", source: "const TOPIC = 'orders'\nclient.on(TOPIC, done)", claim: "orders", status: "unverified"},
		{label: "mismatched concatenated prefix", source: "client.publish('support:' + id, data)", claim: "billing:42", status: "unverified"},
		{label: "template with a placeholder prefix", source: "client.publish(`${prefix}:orders`, data)", claim: "billing:orders", status: "unsupported"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = "broker.ts"
			}
			assertion, err := json.Marshal(TextAssertion{Substring: tt.claim, Context: "channel_name", File: file, Line: tt.cited})
			if err != nil {
				t.Fatal(err)
			}
			var previous *Locator
			if tt.previousLine > 0 {
				previous = &Locator{LineStart: tt.previousLine, LineEnd: tt.previousLine}
			}
			result, err := (&TextVerifier{}).Verify([]byte(tt.source), assertion, previous)
			if err != nil || result.Status != tt.status {
				t.Fatalf("want %s, got %+v (%v)", tt.status, result, err)
			}
			if tt.wantLine != 0 && (result.NewLocator == nil || result.NewLocator.LineStart != tt.wantLine) {
				t.Errorf("want locator on line %d, got %+v", tt.wantLine, result.NewLocator)
			}
			if tt.status != "valid" && result.SuggestedAction != KeepAsserted {
				t.Errorf("want assertion kept, got %+v", result)
			}
		})
	}
}
