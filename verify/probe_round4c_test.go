package verify

import (
	"encoding/json"
	"testing"
)

// The second review's probe table (REVIEW-core-4b-gemini.md). Verifier statuses
// map to the grades: valid = supported, unverified = unsupported (positive
// evidence of falseness), unsupported = inconclusive.
const (
	gradeSupported    = "valid"
	gradeUnsupported  = "unverified"
	gradeInconclusive = "unsupported"
	gradeNotFalse     = "not-unverified"
)

func checkGrade(t *testing.T, got, want string) {
	t.Helper()
	if want == gradeNotFalse {
		if got == gradeUnsupported {
			t.Fatalf("a claim that may be true was graded unsupported")
		}
		return
	}
	if got != want {
		t.Fatalf("want %s, got %s", want, got)
	}
}

func TestChannelNameProbeTable(t *testing.T) {
	tests := []struct {
		label, file, source, claim, want string
		cited, previousLine              int
	}{
		{label: "amqplib publish exchange", source: "ch.publish('orders.exchange', 'order.created', buf)", claim: "orders.exchange", want: gradeSupported},
		{label: "amqplib sendToQueue", source: "ch.sendToQueue('order-jobs', buf)", claim: "order-jobs", want: gradeSupported},
		{label: "amqplib bindQueue", source: "ch.bindQueue('order-jobs', 'orders.exchange', 'order.*')", claim: "orders.exchange", want: gradeSupported},
		{label: "amqplib default exchange", source: "ch.publish('', 'order-jobs', buf)", claim: "order-jobs", want: gradeNotFalse},
		{label: "kafkajs send", source: "await producer.send({ topic: 'orders', messages: [{ value: 'x' }] })", claim: "orders", want: gradeSupported},
		{label: "kafkajs subscribe topics", source: "await consumer.subscribe({ topics: ['orders', 'payments'], fromBeginning: true })", claim: "payments", want: gradeSupported},
		{label: "kafkajs sendBatch", source: "await producer.sendBatch({ topicMessages: [{ topic: 'orders', messages: [] }] })", claim: "orders", want: gradeNotFalse},
		{label: "TS typed const", source: "const TOPIC: string = 'orders'\nproducer.send({ topic: TOPIC })", claim: "orders", cited: 1, want: gradeSupported},
		{label: "TS as const", source: "const TOPIC = 'orders' as const\nproducer.send({ topic: TOPIC })", claim: "orders", cited: 1, want: gradeSupported},
		{label: "Spring Kafka listener", file: "Orders.java", source: `@KafkaListener(topics = "orders", groupId = "billing")`, claim: "orders", want: gradeSupported},
		{label: "Spring Kafka placeholder", file: "Orders.java", source: `@KafkaListener(topics = "orders.${app.env}")`, claim: "orders.prod", want: gradeNotFalse},
		{label: "Spring convertAndSend", file: "Orders.java", source: `rabbitTemplate.convertAndSend("orders.exchange", "order.created", payload);`, claim: "orders.exchange", want: gradeSupported},
		{label: "Spring Rabbit bindings", file: "Orders.java", source: `@RabbitListener(bindings = @QueueBinding(value = @Queue(name = "orders.q"), exchange = @Exchange(name = "orders.ex"), key = "k"))`, claim: "orders.ex", want: gradeSupported},
		{label: "Spring JMS", file: "Orders.java", source: `@JmsListener(destination = "orders.queue")`, claim: "orders.queue", want: gradeSupported},
		{label: "NestJS event pattern", source: "@EventPattern('order.created')\nhandle() {}", claim: "order.created", want: gradeSupported},
		{label: "NestJS object pattern", source: "@MessagePattern({ cmd: 'orders' })\nhandle() {}", claim: "orders", cited: 2, want: gradeNotFalse},
		{label: "NestJS client send", source: "this.ordersClient.send('get_order', payload)", claim: "get_order", want: gradeNotFalse},
		{label: "NATS publish", source: "nc.publish('orders.created', sc.encode('hi'))", claim: "orders.created", want: gradeSupported},
		{label: "ioredis subscribe", source: "await sub.subscribe('orders', 'payments')", claim: "payments", want: gradeSupported},
		{label: "ioredis xadd", source: "await redis.xadd('orders:stream', '*', 'event', 'created')", claim: "orders:stream", want: gradeNotFalse},
		{label: "Centrifugo subscription", source: "const sub = centrifuge.newSubscription('support:' + threadId)", claim: "support:{threadId}", want: gradeSupported},
		{label: "Centrifugo publish", source: "await centrifugo.publish({ channel: 'support:123', data })", claim: "support:123", want: gradeSupported},
		{label: "pika basic_publish", file: "pub.py", source: "channel.basic_publish(exchange='orders', routing_key='order.created', body=b'hi')", claim: "orders", want: gradeSupported},
		{label: "pika basic_consume", file: "sub.py", source: "channel.basic_consume(queue='orders.q', on_message_callback=cb)", claim: "orders.q", want: gradeSupported},
		{label: "aiokafka send_and_wait", file: "pub.py", source: `await producer.send_and_wait("orders", b"payload")`, claim: "orders", want: gradeSupported},
		{label: "aiokafka send", file: "pub.py", source: `await producer.send("orders", b"payload")`, claim: "orders", want: gradeSupported},
		{label: "celery send_task", file: "pub.py", source: `celery_app.send_task("tasks.process_order", args=[1])`, claim: "tasks.process_order", want: gradeSupported},
		{label: "sarama ProducerMessage", file: "pub.go", source: `producer.SendMessage(&sarama.ProducerMessage{Topic: "orders", Value: v})`, claim: "orders", want: gradeSupported},
		{label: "sarama group Consume", file: "sub.go", source: `group.Consume(ctx, []string{"orders"}, handler)`, claim: "orders", want: gradeSupported},
		{label: "nats.go Publish", file: "pub.go", source: `nc.Publish("orders.created", data)`, claim: "orders.created", want: gradeSupported},
		{label: "nats.go QueueSubscribe", file: "sub.go", source: `nc.QueueSubscribe("orders.created", "workers", handler)`, claim: "orders.created", want: gradeSupported},
		{label: "shifted computed publish", source: "const x = 1\nbroker.publish(supportChannel(id), data)", claim: "support:42", cited: 1, previousLine: 1, want: gradeInconclusive},
		{label: "computed variable cited on declaration", source: "const ch = supportChannel(id)\nbroker.publish(ch, data)", claim: "support:42", cited: 1, want: gradeInconclusive},
		{label: "socket.io room", source: "io.to('orders-room').emit('order:updated', data)", claim: "orders-room", want: gradeUnsupported},
		{label: "socket.io event", source: "io.to('orders-room').emit('order:updated', data)", claim: "order:updated", want: gradeUnsupported},
		{label: "socket.io join", source: "socket.join('room:123')", claim: "room:123", want: gradeUnsupported},
		{label: "socket.io namespace", source: "io.of('/admin').emit('alert', data)", claim: "alert", want: gradeUnsupported},
		{label: "publisher socket send", source: "publisherSocket.send('prompt')", claim: "prompt", want: gradeUnsupported},
		{label: "client lifecycle", source: "centrifuge.on('connected', onConnect)", claim: "connected", want: gradeUnsupported},
		{label: "message type switch", source: "switch (msg.type) { case 'setup': handle(); break }", claim: "setup", want: gradeUnsupported},
		{label: "Spring application event", file: "Orders.java", source: `applicationEventPublisher.publishEvent(new OrderCreated());`, claim: "OrderCreated", want: gradeUnsupported},
		{label: "local expression-body arrow", source: "const publish = (name, data) => emitter.emit(name, data)\npublish('orders', data)", claim: "orders", cited: 2, want: gradeUnsupported},
		{label: "local typed function", source: "function publish(name: string, data: unknown): void { emitter.emit(name, data) }\npublish('orders', data)", claim: "orders", cited: 2, want: gradeUnsupported},
		{label: "redis.call identifier command", source: "redis.call(PUBLISH, 'chan')", claim: "chan", want: gradeUnsupported},
		{label: "amqplib routing key", source: "ch.publish('orders.exchange', 'order.created', buf)", claim: "order.created", want: gradeUnsupported},
		{label: "import path", source: "import { push } from './call-state-push'", claim: "call-state-push", want: gradeUnsupported},
		{label: "interface name", source: "interface CopilotEvent { type: string }", claim: "CopilotEvent", want: gradeUnsupported},
		{label: "template prefix excludes the claim", source: "client.publish(`support:${id}`, data)", claim: "totally-unrelated", want: gradeUnsupported},
	}
	if len(tests) != 48 {
		t.Fatalf("the probe table has 48 rows, got %d", len(tests))
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = "broker.ts"
			}
			assertion, _ := json.Marshal(TextAssertion{Substring: tt.claim, Context: "channel_name", File: file, Line: tt.cited})
			var previous *Locator
			if tt.previousLine > 0 {
				previous = &Locator{LineStart: tt.previousLine, LineEnd: tt.previousLine}
			}
			result, err := (&TextVerifier{}).Verify([]byte(tt.source), assertion, previous)
			if err != nil {
				t.Fatal(err)
			}
			checkGrade(t, result.Status, tt.want)
		})
	}
}

func TestWebSocketProbeTable(t *testing.T) {
	tests := []struct {
		label, source, claim, want string
	}{
		{"typed inline upgrade handler", "server.on('upgrade', (req: IncomingMessage, socket: Duplex, head: Buffer): void => {\n  if (req.url?.startsWith('/relay')) go()\n})", "/relay", gradeSupported},
		{"named arrow upgrade handler", "const onUpgrade = (req, socket, head) => {\n  if (req.url === '/relay') go()\n}\nserver.on('upgrade', onUpgrade)", "/relay", gradeSupported},
		{"named typed function upgrade handler", "function onUpgrade(req: IncomingMessage, socket: Duplex, head: Buffer): void {\n  if (req.url === '/relay') go()\n}\nserver.on('upgrade', onUpgrade)", "/relay", gradeSupported},
		{"switch on pathname", "server.on('upgrade', (req, socket, head) => {\n  const { pathname } = new URL(req.url, 'http://localhost')\n  switch (pathname) {\n    case '/relay': go(); break\n  }\n})", "/relay", gradeSupported},
		{"multiline constructor", "const wss = new WebSocketServer({\n  server,\n  path: '/relay',\n})", "/relay", gradeSupported},
		{"SignalR MapHub", "app.MapHub<ScoreHub>(\"/hubs/score\");", "/hubs/score", gradeSupported},
		{"FastAPI websocket", "@app.websocket(\"/ws/chat\")\nasync def chat(ws): pass", "/ws/chat", gradeSupported},
		{"Spring STOMP endpoint", "registry.addEndpoint(\"/ws/stomp\");", "/ws/stomp", gradeSupported},
		{"NestJS gateway", "@WebSocketGateway({ path: '/ws/events' })\nexport class Events {}", "/ws/events", gradeSupported},
		{"Go HandleFunc", "mux.HandleFunc(\"/ws/stream\", handleWS)", "/ws/stream", gradeNotFalse},
		{"express-ws", "app.ws('/ws/chat', handler)", "/ws/chat", gradeSupported},
		{"HTTP method route", "app.get('/relay', handler)", "/relay", gradeUnsupported},
		{"plain HTTP handler", "if (req.url === '/relay') res.end('ok')", "/relay", gradeUnsupported},
		{"nested unrelated path option", "new WebSocketServer({ unrelated: { path: '/ws' } })", "/ws", gradeUnsupported},
		{"non-WebSocket constructor", "new http.Server({ path: '/relay' })", "/relay", gradeUnsupported},
	}
	if len(tests) != 15 {
		t.Fatalf("the probe table has 15 rows, got %d", len(tests))
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			file := "server.ts"
			switch tt.label {
			case "SignalR MapHub":
				file = "Program.cs"
			case "FastAPI websocket":
				file = "chat.py"
			case "Spring STOMP endpoint":
				file = "WebSocketConfig.java"
			case "Go HandleFunc":
				file = "main.go"
			}
			result := CheckEndpointPathForMethod([]byte(tt.source), file, tt.claim, "WS", 1)
			checkGrade(t, result.Status, tt.want)
		})
	}
}
