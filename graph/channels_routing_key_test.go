package graph

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Spec W11 B4: a channel claimed under an exchange or queue name is named by the routing key the call passes.
// Every case runs under Default, Stripped and Poisoned(<its invented callee names>); the names are invented.

// keyedChannels runs the claims of a file through the routing-key step and lists the channel names left, sorted.
func keyedChannels(t *testing.T, src string, claims ...Fact) ([]string, *Graph) {
	t.Helper()
	g, _ := sitesOf(t, map[string]string{"a.py": src}, "a.py")
	g.ledger = NewLedger()
	files := g.routingKeyFacts([]fileFacts{{filePath: "a.py", facts: claims}})
	var out []string
	for _, f := range files[0].facts {
		out = append(out, f.Kind+" "+f.To)
	}
	sort.Strings(out)
	return out, g
}

func produces(name string) Fact { return Fact{Kind: "produces", To: name, Line: 3, Transport: "amqp"} }
func consumes(name string) Fact { return Fact{Kind: "consumes", To: name, Line: 3, Transport: "amqp"} }

func wantChannels(t *testing.T, words []string, src string, claims []Fact, want []string, rows map[string]int) {
	t.Helper()
	eachLexicon3(t, words, func(t *testing.T) {
		got, g := keyedChannels(t, src, claims...)
		sort.Strings(want)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("channels: got %q want %q\nledger: %+v", got, want, g.ledger.Rows())
		}
		for code, n := range rows {
			if c := ledgerCount(g, code); c != n {
				t.Errorf("rows %s: got %d want %d\nledger: %+v", code, c, n, g.ledger.Rows())
			}
		}
	})
}

// R1: a keyword argument whose name holds a role word
func TestChannelsW11_KeywordRoutingKey(t *testing.T) {
	src := "def run():\n    fling(payload, hub=\"ex.main\", routing_key=\"a.b\")\n"
	wantChannels(t, []string{"fling"}, src, []Fact{produces("ex.main")}, []string{"produces a.b"}, map[string]int{CodeChRoutingKey: 1})
}

// a value made once from the container call: the key is read on its calls
func TestChannelsW11_ReceiverHop(t *testing.T) {
	src := "KEY = \"a.c\"\ndef run():\n    x = forge(\"ex.main\")\n    x.fling(body, routing_key=KEY)\n"
	wantChannels(t, []string{"forge", "fling"}, src, []Fact{produces("ex.main")}, []string{"produces a.c"}, map[string]int{CodeChRoutingKey: 1})
}

// R2: a parameter of a function the repository declares
func TestChannelsW11_DeclaredWrapperParameter(t *testing.T) {
	src := "def send(exchange, routing, body):\n    pass\ndef run():\n    send(\"ex.main\", \"a.d\", b)\n"
	wantChannels(t, []string{"send"}, src, []Fact{produces("ex.main")}, []string{"produces a.d"}, map[string]int{CodeChRoutingKey: 1})
}

// R3: a positional argument beside the container whose name holds a role word
func TestChannelsW11_NamedPositionalNeighbour(t *testing.T) {
	src := "routing_name = \"a.n\"\ndef run():\n    emit(\"ex.main\", routing_name, body)\n"
	wantChannels(t, []string{"emit"}, src, []Fact{produces("ex.main")}, []string{"produces a.n"}, map[string]int{CodeChRoutingKey: 1})
}

// R4: the position the lexicon gives for a client
func TestChannelsW11_LexiconPosition(t *testing.T) {
	row := lexicon.PositionalRow{Callee: "launch", Key: "next"}
	src := "def run():\n    launch(msg, \"ex.main\", \"a.e\")\n"
	modes := []struct {
		name string
		lx   *lexicon.Lexicon
		want []string
		rows map[string]int
	}{
		{"default", lexicon.WithChannelRows(lexicon.Default(), row), []string{"produces a.e"}, map[string]int{CodeChRoutingKey: 1}},
		{"stripped", lexicon.Stripped(), []string{"produces ex.main"}, map[string]int{CodeChKeyNoRole: 1, CodeChRoutingKey: 0}},
		{"poisoned", lexicon.Poisoned("launch"), []string{"produces a.e"}, map[string]int{CodeChRoutingKey: 1}},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			defer lexicon.UseForTest(m.lx)()
			got, g := keyedChannels(t, src, produces("ex.main"))
			if strings.Join(got, "|") != strings.Join(m.want, "|") {
				t.Errorf("got %q want %q", got, m.want)
			}
			for code, n := range m.rows {
				if c := ledgerCount(g, code); c != n {
					t.Errorf("rows %s: got %d want %d: %+v", code, c, n, g.ledger.Rows())
				}
			}
		})
	}
	// an object where the key would stand is no key, whatever the position says
	obj := "envelope = {\"k\": 1}\ndef run():\n    launch(\"ex.main\", envelope, True)\n"
	defer lexicon.UseForTest(lexicon.Poisoned("launch"))()
	if got, _ := keyedChannels(t, obj, produces("ex.main")); strings.Join(got, "|") != "produces ex.main" {
		t.Errorf("an object renamed the channel: %q", got)
	}
}

// the default exchange and a fanout
func TestChannelsW11_FanoutAndDefaultExchange(t *testing.T) {
	fan := "def run():\n    fling(body, hub=\"fan.out\", routing_key=\"\")\n"
	wantChannels(t, []string{"fling"}, fan, []Fact{produces("fan.out")}, []string{"produces fan.out"},
		map[string]int{CodeChRoutingKey: 0, CodeChKeyNoRole: 0, CodeChKeyWildcard: 0, CodeChKeyUnresolved: 0})
	def := "def run():\n    fling(body, hub=\"\", routing_key=\"q.one\")\n"
	wantChannels(t, []string{"fling"}, def, []Fact{produces("q.one")}, []string{"produces q.one"}, map[string]int{CodeChRoutingKey: 0})
}

// wildcards
func TestChannelsW11_Wildcards(t *testing.T) {
	all := "def run():\n    fling(body, hub=\"ex.main\", binding_key=\"#\")\n"
	wantChannels(t, []string{"fling"}, all, []Fact{consumes("ex.main")}, []string{"consumes ex.main"}, map[string]int{CodeChKeyWildcard: 1})
	part := "def run():\n    fling(body, hub=\"ex.main\", binding_key=\"a.*\")\n"
	wantChannels(t, []string{"fling"}, part, []Fact{consumes("ex.main")}, []string{"consumes a.*"}, map[string]int{CodeChRoutingKey: 1})
}

// a message key is no routing key
func TestChannelsW11_MessageKeyIsNoRoutingKey(t *testing.T) {
	src := "def run():\n    push(\"orders\", key=oid, value=v)\n"
	wantChannels(t, []string{"push"}, src, []Fact{produces("orders")}, []string{"produces orders"}, map[string]int{CodeChRoutingKey: 0})
}

// two keys for one claim: one fact per key
func TestChannelsW11_TwoKeysTwoFacts(t *testing.T) {
	src := "def run():\n    fling(body, hub=\"ex.main\", routing_key=\"a.f\")\n    fling(body, hub=\"ex.main\", routing_key=\"a.g\")\n"
	wantChannels(t, []string{"fling"}, src, []Fact{produces("ex.main")}, []string{"produces a.f", "produces a.g"}, map[string]int{CodeChRoutingKey: 1})
}

// a consumer that names the queue a bind call takes with its binding key
func TestChannelsW11_ConsumerBindingKey(t *testing.T) {
	src := "def run():\n    tie(queue=\"q.in\", hub=\"ex.main\", binding_key=\"a.h\")\n"
	wantChannels(t, []string{"tie"}, src, []Fact{consumes("q.in")}, []string{"consumes a.h"}, map[string]int{CodeChRoutingKey: 1})
}

// how the key is read
func TestChannelsW11_KeyResolution(t *testing.T) {
	konst := "K = \"a.k\"\ndef run():\n    fling(body, hub=\"ex.main\", routing_key=K)\n"
	wantChannels(t, []string{"fling"}, konst, []Fact{produces("ex.main")}, []string{"produces a.k"}, map[string]int{CodeChRoutingKey: 1})
	settings := "class Settings:\n    k_routing = \"a.s\"\nsettings = Settings()\ndef run():\n    fling(body, hub=\"ex.main\", routing_key=settings.k_routing)\n"
	wantChannels(t, []string{"fling"}, settings, []Fact{produces("ex.main")}, []string{"produces a.s"}, map[string]int{CodeChRoutingKey: 1})
	unknown := "def run():\n    fling(body, hub=\"ex.main\", routing_key=compute_key())\n"
	wantChannels(t, []string{"fling"}, unknown, []Fact{produces("ex.main")}, []string{"produces ex.main"}, map[string]int{CodeChKeyUnresolved: 1, CodeChRoutingKey: 0})
}
