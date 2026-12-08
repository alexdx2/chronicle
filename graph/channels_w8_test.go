package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

func TestChannelsW8_ClaimOnlyOnAHandlerParameterIsDropped(t *testing.T) {
	src := "app.get('/x', (req, reply) => {\n  reply.emit(\"a\")\n  bus.emit(\"b\")\n})\n"
	f := lexis.Scan("a.ts", []byte(src), nil)
	sites := []RouteSite{{File: "a.ts", Line: 1}}
	if !channelOnlyOnHandlers(f, sites, "a") {
		t.Error("a name only passed to reply.emit is no channel")
	}
	if channelOnlyOnHandlers(f, sites, "b") {
		t.Error("a name passed to a call on another object stays")
	}
	if channelOnlyOnHandlers(f, sites, "never") {
		t.Error("a name the file does not write is not judged here")
	}
	f2 := lexis.Scan("a.ts", []byte("app.get('/x', (req, reply) => {\n  reply.emit(\"a\")\n})\nconst T = \"a\"\n"), nil)
	if channelOnlyOnHandlers(f2, sites, "a") {
		t.Error("a literal elsewhere keeps the claim")
	}
}

func TestChannelsW8_CallExpressionIsNoName(t *testing.T) {
	if !channelIsExpression("topicFor(order)") || channelIsExpression("orders.created") || channelIsExpression("orders.{id}") {
		t.Error("only a call expression is no name")
	}
}
