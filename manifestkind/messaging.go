package manifestkind

import "strings"

// messagingClients maps the name of a messaging CLIENT LIBRARY (a package, a
// namespace, a module path) to the transport it speaks. It is exact-match, not
// a heuristic over names: an in-process queue library (p-queue) or a cache
// client (redis, ioredis) proves nothing and is absent. Separate from the
// deploy-image table of InfraTypeForName, which answers a different question.
var messagingClients = map[string]string{
	"kafkajs":                        "kafka",
	"kafka-node":                     "kafka",
	"node-rdkafka":                   "kafka",
	"@confluentinc/kafka-javascript": "kafka",
	"org.apache.kafka":               "kafka",
	"org.springframework.kafka":      "kafka",
	"confluent_kafka":                "kafka",
	"kafka":                          "kafka",
	"aiokafka":                       "kafka",
	"faust":                          "kafka",
	"github.com/segmentio/kafka-go":  "kafka",
	"github.com/confluentinc/confluent-kafka-go": "kafka",
	"github.com/IBM/sarama":                      "kafka",
	"github.com/Shopify/sarama":                  "kafka",
	"Confluent.Kafka":                            "kafka",
	"rdkafka":                                    "kafka",
	"amqplib":                                    "rabbitmq",
	"amqp-connection-manager":                    "rabbitmq",
	"@golevelup/nestjs-rabbitmq":                 "rabbitmq",
	"org.springframework.amqp":                   "rabbitmq",
	"com.rabbitmq":                               "rabbitmq",
	"pika":                                       "rabbitmq",
	"aio_pika":                                   "rabbitmq",
	"kombu":                                      "rabbitmq",
	"github.com/rabbitmq/amqp091-go":             "rabbitmq",
	"github.com/streadway/amqp":                  "rabbitmq",
	"RabbitMQ.Client":                            "rabbitmq",
	"lapin":                                      "rabbitmq",
	"nats":                                       "nats",
	"io.nats":                                    "nats",
	"github.com/nats-io/nats.go":                 "nats",
	"NATS.Client":                                "nats",
	"async_nats":                                 "nats",
	"async-nats":                                 "nats",
	"mqtt":                                       "mqtt",
	"org.eclipse.paho":                           "mqtt",
	"paho.mqtt":                                  "mqtt",
	"github.com/eclipse/paho.mqtt.golang":        "mqtt",
	"MQTTnet":                                    "mqtt",
	"bull":                                       "queue",
	"bullmq":                                     "queue",
	"@nestjs/bull":                               "queue",
	"@nestjs/bullmq":                             "queue",
	"celery":                                     "queue",
	"@nestjs/microservices":                      "broker",
	"org.springframework.cloud.stream":           "broker",
	"MassTransit":                                "broker",
	"@google-cloud/pubsub":                       "pubsub",
	"google.cloud.pubsub":                        "pubsub",
	"cloud.google.com/go/pubsub":                 "pubsub",
	"@azure/service-bus":                         "servicebus",
	"Azure.Messaging.ServiceBus":                 "servicebus",
	"Microsoft.Azure.ServiceBus":                 "servicebus",
	"Azure.Messaging.EventHubs":                  "eventhubs",
	"Microsoft.Azure.EventHubs":                  "eventhubs",
	"EasyNetQ":                                   "easynetq",
	"DotPulsar":                                  "pulsar",
	"org.springframework.pulsar":                 "pulsar",
	"Wolverine":                                  "broker",
	"org.apache.pulsar":                          "pulsar",
	"@aws-sdk/client-sqs":                        "sqs",
	"sqs-consumer":                               "sqs",
	"@aws-sdk/client-sns":                        "sns",
}

// MessagingClient says whether an import specifier names a messaging client
// library and which transport it speaks. A specifier matches a table entry
// exactly or as a prefix on a package boundary ("/" or "."): org.apache.kafka.streams
// matches org.apache.kafka, kafkajs/foo matches kafkajs, kafka-extra does not
// match kafka. Case matters (.NET and Go names are case-sensitive).
func MessagingClient(token string) (transport string, ok bool) {
	t := strings.ReplaceAll(strings.TrimSpace(token), "::", ".")
	if t == "" || strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/") {
		return "", false
	}
	for {
		if tr, hit := messagingClients[t]; hit {
			return tr, true
		}
		i := strings.LastIndexAny(t, "/.")
		if i <= 0 {
			return "", false
		}
		t = t[:i]
	}
}

// brokerTransports are the transport names that mean a broker or a queue
// (besides every transport the client table can return).
var brokerTransports = map[string]bool{
	"kafka": true, "rabbitmq": true, "amqp": true, "nats": true, "jetstream": true, "mqtt": true,
	"sqs": true, "sns": true, "pubsub": true, "servicebus": true, "eventhub": true, "eventhubs": true,
	"kinesis": true, "queue": true, "broker": true, "bull": true, "bullmq": true, "redis-streams": true,
	"pulsar": true, "activemq": true, "celery": true, "iothub": true,
}

// brokerTransportVendors are the cloud prefixes a transport spelling may carry
// ("azure-event-hubs", "aws-sqs", "apache-pulsar", "Confluent Kafka"); they are dropped before the lookup.
var brokerTransportVendors = []string{"azure", "aws", "gcp", "google", "amazon", "apache", "confluent"}

// normalizedBrokerTransports is brokerTransports and the transports the client table returns in the
// comparison form of normalizeTransport, plus EasyNetQ, a client that is named as its own transport.
var normalizedBrokerTransports = func() map[string]bool {
	out := map[string]bool{"easynetq": true}
	for k := range brokerTransports {
		out[normalizeTransport(k)] = true
	}
	for _, tr := range messagingClients {
		out[normalizeTransport(tr)] = true
	}
	return out
}()

// normalizeTransport is the comparison form of a transport spelling: lower case, no separators
// (hyphens, underscores, dots, slashes, spaces) and no vendor prefix.
func normalizeTransport(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, v := range brokerTransportVendors {
		for _, sep := range []string{"-", "_", ".", " ", "/"} {
			n = strings.TrimPrefix(n, v+sep)
		}
	}
	return strings.NewReplacer("-", "", "_", "", ".", "", " ", "", "/", "").Replace(n)
}

// localTransports are the words (compared in the normalized form of normalizeTransport) of a mechanism that never
// leaves the process or the socket: a websocket, SignalR, socket.io, an in-process emitter.
var localTransports = map[string]bool{
	"websocket": true, "websockets": true, "ws": true, "socketio": true, "signalr": true, "hub": true,
	"inprocess": true, "local": true, "eventemitter": true,
}

// LocalTransport says a transport string on a fact names a local mechanism (websocket, SignalR, Azure
// SignalR Service, ASP.NET Core SignalR, socket.io, in-process, an event emitter). The string is split into
// word tokens (case, separators and a cloud prefix do not matter) and it is local when a token, or two
// adjacent tokens joined (socket + io, in + process), is a local word. A string with a broker word anywhere in it
// is never local ("MQTT over WebSockets", "Kafka (local)"), and the single words "hub" and "local" are local only
// as the whole string ("hub", "local"), never as one word among others ("IoT Hub" is a broker).
func LocalTransport(name string) bool {
	if BrokerTransport(name) {
		return false
	}
	if n := normalizeTransport(name); n != "" && localTransports[n] {
		return true
	}
	tokens := transportTokens(name)
	for i, t := range tokens {
		if t != "hub" && t != "local" && localTransports[t] || i+1 < len(tokens) && localTransports[t+tokens[i+1]] {
			return true
		}
	}
	return false
}

// transportTokens splits a transport string into its lower-case alphanumeric words.
func transportTokens(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

// brokerWordIn finds a broker word inside a longer transport string, token-wise: a word, or two adjacent words
// joined (service + bus, event + hubs, iot + hub, pub + sub), that the broker table names in its normalized
// form. The generic words "queue" and "broker" name no transport and count only as the whole string, and a
// vendor prefix word (azure, aws, ...) is not a candidate.
func brokerWordIn(name string) (string, bool) {
	tokens := transportTokens(name)
	vendor := func(t string) bool {
		for _, v := range brokerTransportVendors {
			if t == v {
				return true
			}
		}
		return false
	}
	for i, t := range tokens {
		if vendor(t) {
			continue
		}
		if t != "queue" && t != "broker" && normalizedBrokerTransports[t] {
			return t, true
		}
		if i+1 < len(tokens) {
			if pair := t + tokens[i+1]; normalizedBrokerTransports[pair] {
				return pair, true
			}
		}
	}
	return "", false
}

// BrokerTransportLabel is the transport label a broker transport string stands for: the table spelling whose
// normalized form the string has ("Apache Kafka" and "confluent-kafka" are kafka, "Azure Service Bus" is
// servicebus). The generic words "broker" and "queue" name no transport and give "". A string that is no broker
// gives "".
func BrokerTransportLabel(name string) string {
	if !BrokerTransport(name) {
		return ""
	}
	n := normalizeTransport(name)
	if !wholeBrokerTransport(name) {
		n, _ = brokerWordIn(name) // "MQTT over WebSockets" is mqtt
	}
	best := ""
	for k := range brokerTransports {
		if normalizeTransport(k) == n && (best == "" || k < best) {
			best = k
		}
	}
	for _, tr := range messagingClients {
		if normalizeTransport(tr) == n && (best == "" || tr < best) {
			best = tr
		}
	}
	if best == "" {
		best = n
	}
	if best == "broker" || best == "queue" {
		return ""
	}
	return best
}

// signalRNamespaces are the .NET namespaces of SignalR: a file that imports one (or a sub-namespace such as
// .Client) talks to a hub.
var signalRNamespaces = []string{"Microsoft.AspNetCore.SignalR", "Microsoft.AspNet.SignalR"}

// SignalRImport says an import specifier is a SignalR namespace or one below it.
func SignalRImport(spec string) bool {
	s := strings.TrimSpace(spec)
	for _, ns := range signalRNamespaces {
		if s == ns || strings.HasPrefix(s, ns+".") {
			return true
		}
	}
	return false
}

// BrokerTransport says a transport string on a fact names a broker or queue
// (case-insensitive; separators and a cloud prefix do not matter: azure-event-hubs,
// Event_Hubs, service-bus, EasyNetQ). Any other string proves nothing.
func BrokerTransport(name string) bool {
	if wholeBrokerTransport(name) {
		return true
	}
	_, ok := brokerWordIn(name)
	return ok
}

// wholeBrokerTransport: the whole string, in its table or normalized spelling, is a broker transport.
func wholeBrokerTransport(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if brokerTransports[n] {
		return true
	}
	for _, tr := range messagingClients {
		if tr == n {
			return true
		}
	}
	return normalizedBrokerTransports[normalizeTransport(n)]
}

// publishClients are client libraries that are mostly caches: their import
// proves nothing, but a publish call on them is pub/sub.
var publishClients = map[string]string{"redis": "redis", "ioredis": "redis"}

// PublishClient says an import specifier names a client whose publish call is a
// broker publication (redis, ioredis). It is not a messaging client: a file that
// only reads and writes keys through it states no channel.
func PublishClient(token string) (transport string, ok bool) {
	t := strings.TrimSpace(token)
	if t == "" || strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/") {
		return "", false
	}
	if i := strings.IndexByte(t, '/'); i > 0 && !strings.HasPrefix(t, "@") {
		t = t[:i]
	}
	tr, ok := publishClients[t]
	return tr, ok
}
