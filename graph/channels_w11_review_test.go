package graph

// W11 review round for B4: the routing-key rename needs the transport, the role of the call and a binding of the callee.

import (
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"sort"
	"strings"
	"testing"
)

func w11Keyed(t *testing.T, files map[string]string, file string, claims ...Fact) ([]string, *Graph) {
	t.Helper()
	g, _ := sitesOf(t, files, file)
	g.ledger = NewLedger()
	out := g.routingKeyFacts([]fileFacts{{filePath: file, facts: claims}})
	var got []string
	for _, f := range out[0].facts {
		got = append(got, f.Kind+" "+f.To)
	}
	sort.Strings(got)
	return got, g
}

func w11Want(t *testing.T, words []string, files map[string]string, file string, claims []Fact, want ...string) {
	t.Helper()
	eachLexicon3(t, words, func(t *testing.T) {
		got, g := w11Keyed(t, files, file, claims...)
		sort.Strings(want)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			var rows []string
			for _, r := range g.ledger.Rows() {
				rows = append(rows, r.Code+" "+r.Detail)
			}
			t.Errorf("got %q want %q\n  %s", got, want, strings.Join(rows, "\n  "))
		}
	})
}

// K1: Kafka message key; the repository declares an unrelated function of the same bare name with a "routing" parameter
func TestChannelsW11Review_KafkaKeyBareNameR2(t *testing.T) {
	files := map[string]string{
		"svc/orders.py":      "from kafka import KafkaProducer\nREGION = \"eu\"\ndef run(p):\n    p.send(\"orders\", REGION)\n",
		"other/amqp_util.py": "def send(exchange, routing_key, body):\n    pass\n",
	}
	w11Want(t, nil, files, "svc/orders.py", []Fact{{Kind: "produces", To: "orders", Line: 4, Transport: "kafka"}}, "produces orders")
}

// K2: variable key (a wrapper parameter): must stay (unresolved), never become the parameter's name
func TestChannelsW11Review_VariableKeyParam(t *testing.T) {
	src := "def publish(ch, body, routing_key):\n    ch.basic_publish(exchange=\"ex.main\", routing_key=routing_key, body=body)\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: "amqp"}}, "produces ex.main")
}

func TestChannelsW11Review_VariableKeyCamel(t *testing.T) {
	src := "def publish(ch, body, eventType):\n    ch.basic_publish(exchange=\"ex.main\", routing_key=eventType, body=body)\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: "amqp"}}, "produces ex.main")
}

// K3: producer claim; the same file also binds a consumer queue to the exchange with a pattern
func TestChannelsW11Review_ProducerTakesBindKey(t *testing.T) {
	src := "def setup(ch):\n    ch.queue_bind(queue=\"audit\", exchange=\"ex.main\", routing_key=\"audit.#\")\ndef run(ch, body):\n    ch.basic_publish(exchange=\"ex.main\", routing_key=\"orders.created\", body=body)\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "ex.main", Line: 4, Transport: "amqp"}}, "produces orders.created")
}

// K4: a payload string in the 2-argument template form (default exchange: the first argument IS the routing key)
func TestChannelsW11Review_TwoArgTemplatePayload(t *testing.T) {
	src := "import org.springframework.amqp.rabbit.core.RabbitTemplate;\n\nclass P {\n  void run(RabbitTemplate t) {\n    t.convertAndSend(\"orders.queue\", \"ping\");\n  }\n}\n"
	w11Want(t, nil, map[string]string{"src/P.java": src}, "src/P.java", []Fact{{Kind: "produces", To: "orders.queue", Line: 5, Transport: "amqp"}}, "produces orders.queue")
}

// K5: a consumer bound with a pattern keeps the pattern as its channel (the join to the produced keys is the graph's)
func TestChannelsW11Review_ConsumerWildcardBindingKeepsPattern(t *testing.T) {
	src := "def setup(ch):\n    ch.queue_bind(queue=\"q.in\", exchange=\"ex.main\", routing_key=\"orders.*\")\n    ch.basic_consume(queue=\"q.in\", on_message_callback=cb)\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "consumes", To: "q.in", Line: 3, Transport: "amqp"}}, "consumes orders.*")
}

// the calls of the other role name no key of this claim: a publish is no binding and a bind is no publication
func TestChannelsW11Review_RoleOfTheCall(t *testing.T) {
	pub := "def run(ch, body):\n    ch.basic_publish(exchange=\"ex.main\", routing_key=\"orders.created\", body=body)\n"
	w11Want(t, nil, map[string]string{"a.py": pub}, "a.py", []Fact{{Kind: "consumes", To: "ex.main", Line: 2, Transport: "amqp"}}, "consumes ex.main")
	bind := "def setup(ch):\n    ch.queue_bind(queue=\"audit\", exchange=\"ex.main\", routing_key=\"audit.#\")\n"
	w11Want(t, nil, map[string]string{"a.py": bind}, "a.py", []Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: "amqp"}}, "produces ex.main")
}

// a claim with no transport, or one a key does not name, is never renamed
func TestChannelsW11Review_TransportMustBeKeyed(t *testing.T) {
	src := "def run(ch, body):\n    ch.basic_publish(exchange=\"ex.main\", routing_key=\"orders.created\", body=body)\n"
	for _, tr := range []string{"", "kafka", "nats"} {
		w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: tr}}, "produces ex.main")
	}
}

// R2 across files: the wrapper the call imports names the key; a function of the same name nobody imports does not
func TestChannelsW11Review_WrapperBoundByImport(t *testing.T) {
	wrapper := "def send(exchange, routing, body):\n    pass\n"
	call := "from util import send\ndef run(b):\n    send(\"ex.main\", \"a.d\", b)\n"
	claims := []Fact{{Kind: "produces", To: "ex.main", Line: 3, Transport: "amqp"}}
	w11Want(t, nil, map[string]string{"svc/pub.py": call, "svc/util.py": wrapper}, "svc/pub.py", claims, "produces a.d")
	alone := "def run(b):\n    send(\"ex.main\", \"a.d\", b)\n"
	w11Want(t, nil, map[string]string{"svc/pub.py": alone, "other/util.py": wrapper}, "svc/pub.py",
		[]Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: "amqp"}}, "produces ex.main")
	// a method of an object of unknown type is not that function either
	method := "def run(p, b):\n    p.send(\"ex.main\", \"a.d\", b)\n"
	w11Want(t, nil, map[string]string{"svc/pub.py": method, "svc/util.py": wrapper}, "svc/pub.py",
		[]Fact{{Kind: "produces", To: "ex.main", Line: 2, Transport: "amqp"}}, "produces ex.main")
}

// K6: Kafka: the message key keyword (no role word) - control
func TestChannelsW11Review_KafkaKeywordKey(t *testing.T) {
	src := "def run(p):\n    p.send(\"orders\", key=\"k1\", value=b\"x\")\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "orders", Line: 2, Transport: "kafka"}}, "produces orders")
}

// K7: Kafka record where the key variable carries the word "routing" (sharding key named routing)
func TestChannelsW11Review_KafkaRoutingNamedKey(t *testing.T) {
	src := "ROUTING_SHARD = \"eu-1\"\ndef run(p, v):\n    p.produce(\"orders\", ROUTING_SHARD, v)\n"
	w11Want(t, nil, map[string]string{"a.py": src}, "a.py", []Fact{{Kind: "produces", To: "orders", Line: 3, Transport: "kafka"}}, "produces orders")
}

// the three-argument template form names exchange, key and message; the lexicon row says so, and Stripped has no row
func TestChannelsW11Review_TemplateRowNeedsItsArguments(t *testing.T) {
	src := "import org.springframework.amqp.rabbit.core.RabbitTemplate;\n\nclass P {\n  void run(RabbitTemplate t) {\n    t.convertAndSend(\"ex.main\", \"orders.created\", msg);\n  }\n}\n"
	claim := Fact{Kind: "produces", To: "ex.main", Line: 5, Transport: "amqp"}
	for name, c := range map[string]struct {
		lx   *lexicon.Lexicon
		want string
	}{"default": {lexicon.Default(), "produces orders.created"}, "stripped": {lexicon.Stripped(), "produces ex.main"}} {
		t.Run(name, func(t *testing.T) {
			defer lexicon.UseForTest(c.lx)()
			got, _ := w11Keyed(t, map[string]string{"src/P.java": src}, "src/P.java", claim)
			if strings.Join(got, "|") != c.want {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
}
