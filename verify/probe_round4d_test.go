package verify

import (
	"encoding/json"
	"testing"
)

// The third review's probe rows (REVIEW-core-4c5-gemini.md): a recognised verb
// whose arguments hold the name in a shape the check does not parse is
// inconclusive, never unsupported.
func TestChannelNameProbeRound4d(t *testing.T) {
	tests := []struct {
		label, file, source, claim, want string
		cited                            int
	}{
		{label: "SNS TopicArn literal", source: "sns.publish({ TopicArn: 'arn:aws:sns:us-east-1:123:orders', Message: body }).promise()", claim: "arn:aws:sns:us-east-1:123:orders", want: gradeNotFalse},
		{label: "SNS TopicArn env", source: "sns.publish({ TopicArn: process.env.ORDERS_TOPIC_ARN, Message: body }).promise()", claim: "orders", want: gradeInconclusive},
		{label: "SQS v3 QueueUrl env", source: "sqs.send(new SendMessageCommand({ QueueUrl: process.env.ORDERS_QUEUE_URL, MessageBody: body }))", claim: "orders", want: gradeInconclusive},
		{label: "boto3 QueueUrl env", file: "sqs.py", source: `sqs.send_message(QueueUrl=os.environ["ORDERS_QUEUE_URL"], MessageBody=body)`, claim: "orders", want: gradeInconclusive},
		{label: "Bunny routing_key", file: "pub.rb", source: "ch.default_exchange.publish(payload, routing_key: 'orders.jobs')", claim: "orders.jobs", want: gradeNotFalse},
		{label: "NestJS client emit", source: "this.ordersClient.emit('order.created', payload)", claim: "order.created", want: gradeNotFalse},
		{label: "NATS request", source: "nc.request('orders.lookup', sc.encode('1'))", claim: "orders.lookup", want: gradeNotFalse},
		{label: "exported constant with no reads", file: "topics.ts", source: "export const ORDERS_TOPIC = 'orders.created'", claim: "orders.created", want: gradeNotFalse},
		{label: "guarded computed publish", source: "if (kind === 'orders') {\n  broker.publish(resolveTopic(kind), payload)\n}", claim: "orders", cited: 2, want: gradeInconclusive},
		{label: "Sidekiq queue symbol", file: "mailer.rb", source: "sidekiq_options queue: :mailers, retry: 3", claim: "mailers", want: gradeNotFalse},
		{label: "MassTransit queue URI", file: "Sender.cs", source: `bus.GetSendEndpoint(new Uri("queue:order-service"))`, claim: "order-service", want: gradeNotFalse},
		{label: "Phoenix channel with module", file: "user_socket.ex", source: `channel("room:lobby", MyAppWeb.RoomChannel)`, claim: "room:lobby", want: gradeInconclusive},
		// Positive falseness stays: the literal is in a position that names no channel.
		{label: "payload object after the name stays unsupported", source: "broker.publish('orders', { name: 'returns' })", claim: "returns", want: gradeUnsupported},
		{label: "NestJS emitter emit stays unsupported", source: "eventEmitter.emit('user.login', user)", claim: "user.login", want: gradeUnsupported},
		{label: "payload value stays unsupported", source: "producer.send({ topic: 'orders', messages: [{ value: 'x' }] })", claim: "x", want: gradeUnsupported},
		{label: "unrelated constant stays unsupported", file: "topics.ts", source: "const ORDERS_TOPIC = 'orders.created'", claim: "orders.created", want: gradeUnsupported},
		{label: "HTTP request stays unsupported", source: "http.request('/orders', cb)", claim: "/orders", want: gradeUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = "broker.ts"
			}
			assertion, _ := json.Marshal(TextAssertion{Substring: tt.claim, Context: "channel_name", File: file, Line: tt.cited})
			result, err := (&TextVerifier{}).Verify([]byte(tt.source), assertion, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkGrade(t, result.Status, tt.want)
		})
	}
}

func TestWebSocketProbeRound4d(t *testing.T) {
	tests := []struct {
		label, source, claim, want string
	}{
		{"ws Server with path", "import { Server } from 'ws'; new Server({ server, path: '/relay' })", "/relay", gradeSupported},
		{"ws Server required", "const { Server } = require('ws'); const wss = new Server({ port: 8080, path: '/relay' })", "/relay", gradeSupported},
		{"socket.io Server second argument", "import { Server } from 'socket.io'; new Server(httpServer, { path: '/ws/live' })", "/ws/live", gradeSupported},
		{"socket.io Server first argument", "import { Server } from 'socket.io'; new Server({ path: '/ws/live' })", "/ws/live", gradeSupported},
		{"path as const", "new WebSocketServer({ path: '/relay' as const })", "/relay", gradeSupported},
		{"unknown Server constructor", "const s = new Server({ path: '/relay' })", "/relay", gradeNotFalse},
		{"http Server imported stays unsupported", "import { Server } from 'http'; new Server({ path: '/relay' })", "/relay", gradeUnsupported},
		{"http.Server stays unsupported", "new http.Server({ path: '/relay' })", "/relay", gradeUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			result := CheckEndpointPathForMethod([]byte(tt.source), "server.ts", tt.claim, "WS", 1)
			checkGrade(t, result.Status, tt.want)
		})
	}
}

func TestClientRouterOverreachRound4d(t *testing.T) {
	tests := []struct {
		label, source, want string
	}{
		{"react-router-dom/server registration", "import { StaticRouter } from 'react-router-dom/server'; const HEALTH = '/api/health'; app.get(HEALTH, h)", gradeNotFalse},
		{"react-router-dom/server createServer", "import { StaticRouter } from 'react-router-dom/server'; http.createServer((req, res) => { if (req.url === '/api/health') return res.end('ok'); });", gradeNotFalse},
		{"react-router-dom/server route table", "import { StaticRouter } from 'react-router-dom/server'; const apiRoutes = [{ method: 'GET', path: '/api/health', handler: h }];", gradeNotFalse},
		{"vue-router import with router.add", "import { createMemoryHistory } from 'vue-router'; router.add('GET', '/api/health', h)", gradeNotFalse},
		{"router package named in a string", "const help = \"import { createRouter } from 'vue-router'\"; const routes = [{ path: '/api/health', handler: h }];", gradeNotFalse},
		{"browser router page is still not a route", "import { createBrowserRouter } from 'react-router-dom';\nconst router = createBrowserRouter([\n  { path: '/api/health', element: <Health /> },\n]);", gradeUnsupported},
		{"vue-router page is still not a route", "import { createRouter } from 'vue-router'\nconst routes = [{ path: '/api/health', component: Health }]", gradeUnsupported},
		{"multiline import of a router", "import {\n  createRouter,\n} from 'vue-router'\nconst routes = [{ path: '/api/health', component: Health }]", gradeUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			result := CheckEndpointPath([]byte(tt.source), "server.ts", "/api/health", 1)
			checkGrade(t, result.Status, tt.want)
		})
	}
}

// A method declaration with a typed parameter is not a call holding a name.
func TestChannelNameDeclarationIsNotOpaque(t *testing.T) {
	source := "const TOPIC = 'battle-results';\nexport class P {\n  async publish(event: any) {\n    console.log(`Publishing to ${TOPIC}:`, event);\n  }\n}\n"
	assertion, _ := json.Marshal(TextAssertion{Substring: "battle-results", Context: "channel_name", File: "p.ts"})
	result, err := (&TextVerifier{}).Verify([]byte(source), assertion, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkGrade(t, result.Status, gradeUnsupported)
}
