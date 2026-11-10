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
	"pulsar": true, "activemq": true, "celery": true,
}

// BrokerTransport says a transport string on a fact names a broker or queue
// (case-insensitive). Any other string proves nothing.
func BrokerTransport(name string) bool {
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
	return false
}
