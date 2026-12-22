package manifestkind

import "testing"

func TestMessagingClient_ExactAndPrefix(t *testing.T) {
	yes := map[string]string{
		"kafkajs": "kafka", "kafkajs/foo": "kafka", "amqplib/callback_api": "rabbitmq", "@nestjs/microservices": "broker",
		"org.apache.kafka.streams": "kafka", "github.com/nats-io/nats.go/jetstream": "nats", "Confluent.Kafka": "kafka",
		"bullmq": "queue", "confluent_kafka": "kafka", "pika": "rabbitmq", "async-nats": "nats", "@nestjs/bull": "queue",
	}
	for tok, want := range yes {
		if got, ok := MessagingClient(tok); !ok || got != want {
			t.Errorf("%s: got %q %v want %s", tok, got, ok, want)
		}
	}
	for _, tok := range []string{"p-queue", "better-queue", "async-queue", "kafka-extra", "redis", "ioredis", "./kafkajs", "events"} {
		if got, ok := MessagingClient(tok); ok {
			t.Errorf("%s must not be a messaging client (%s)", tok, got)
		}
	}
}

func TestInfraTypeForName_Unchanged(t *testing.T) {
	for _, n := range []string{"kafkajs", "amqplib", "bullmq", "@nestjs/microservices"} {
		if got := InfraTypeForName(n); got != "" {
			t.Errorf("%s: %q", n, got)
		}
	}
	if InfraTypeForName("kafka") != "broker" || InfraTypeForName("orders-db") != "database" {
		t.Error("image table changed")
	}
}

// Item 52: a transport spelled with a cloud prefix, other separators or other case is the same broker.
func TestBrokerTransport_Spellings(t *testing.T) {
	for _, yes := range []string{
		"kafka", "Kafka", "azure-event-hubs", "event-hubs", "Event_Hubs", "azure-eventhubs", "eventhub",
		"azure-service-bus", "service-bus", "Azure.ServiceBus", "servicebus", "easynetq", "EasyNetQ",
		"aws-sqs", "aws_sns", "gcp-pubsub", "google-pubsub", "pub-sub", "redis-streams", "RedisStreams",
	} {
		if !BrokerTransport(yes) {
			t.Errorf("%q must be a broker transport", yes)
		}
	}
	for _, no := range []string{"", "signalr", "azure-signalr", "SignalR", "socket.io", "websocket", "hub", "azure", "aws", "http", "azure-functions"} {
		if BrokerTransport(no) {
			t.Errorf("%q must not be a broker transport", no)
		}
	}
}
