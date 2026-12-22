package graph

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// seedRestoredProducerRow lays down what a restored snapshot holds for a producer: a chronicle-scan row on a
// PUBLISHES_TOPIC edge with the given metadata, the evidence text in the assertion, and no stored scan reading.
func seedRestoredProducerRow(t *testing.T, g *Graph, s *store.Store, file, topic, substring, metadata string) {
	t.Helper()
	stem := strings.TrimSuffix(file, filepath.Ext(file))
	src := g.ensureNodeID(srDomain, 1, "code:provider:"+srDomain+":"+stem, "Legacy", file)
	toKey := "contract:topic:" + srDomain + ":" + topic
	dst := g.ensureNodeID(srDomain, 1, toKey, topic, "")
	edge, err := s.UpsertEdge(store.EdgeRow{EdgeKey: "code:provider:" + srDomain + ":" + stem + "->" + toKey + ":PUBLISHES_TOPIC",
		FromNodeID: src, ToNodeID: dst, EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true, Metadata: metadata})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: edge, FilePath: file, SourceKind: "file",
		ExtractorID: legacyModelExtractorID, AssertionKind: "text_contains", Assertion: `{"substring":"` + substring + `"}`, Confidence: 0.9}); err != nil {
		t.Fatal(err)
	}
}

// Round 3g, item 74: the re-judge of a restored producer row takes the fact's transport from the edge's own
// metadata when no reading is stored. A broker producer in a .cs file that imports SignalR and no messaging
// client (the model said rabbitmq) is kept, as a fresh scan keeps it; a hub row whose metadata says websocket or
// signalr is a push and is superseded.
func TestRestoredProducerRowKeepsItsBrokerTransportFromTheEdgeMetadata(t *testing.T) {
	g, s, f := srSetup(t)
	const live = "src/ok.service.ts"
	f.content[live] = "export class Ok {}\n"
	const hubSrc = "using Microsoft.AspNetCore.SignalR;\npublic class %s { Task T() => _client.SendAsync(\"%s\", 1); }\n"
	files := map[string]string{
		"Mixed/OrderStatusService.cs": "order.status",
		"Mixed/NotifyHub.cs":          "notify.moved",
		"Mixed/SocketHub.cs":          "socket.moved",
	}
	for file, topic := range files {
		f.content[file] = strings.Replace(strings.Replace(hubSrc, "%s", strings.TrimSuffix(filepath.Base(file), ".cs"), 1), "%s", topic, 1)
	}
	seedRestoredProducerRow(t, g, s, "Mixed/OrderStatusService.cs", "order.status", `SendAsync("order.status"`, `{"channel_class":"broker","transport":"rabbitmq"}`)
	seedRestoredProducerRow(t, g, s, "Mixed/NotifyHub.cs", "notify.moved", `SendAsync("notify.moved"`, `{"channel_class":"broker","transport":"signalr"}`)
	seedRestoredProducerRow(t, g, s, "Mixed/SocketHub.cs", "socket.moved", `SendAsync("socket.moved"`, `{"channel_class":"broker","transport":"websocket"}`)

	srRun(t, g, srInput(f, "head-1", live))

	liveRows := func(file string) int {
		rows, err := s.LiveEdgeEvidenceOfFile(file, legacyModelExtractorID, "PUBLISHES_TOPIC")
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if n := liveRows("Mixed/OrderStatusService.cs"); n != 1 {
		t.Errorf("the rabbitmq producer has %d live rows after the re-judge, want 1", n)
	}
	for _, file := range []string{"Mixed/NotifyHub.cs", "Mixed/SocketHub.cs"} {
		if n := liveRows(file); n != 0 {
			t.Errorf("%s: a hub push whose metadata says %s kept %d live rows", file, "websocket/signalr", n)
		}
	}
	before := len(ledgerRowsOf(g, CodeProducesLocalSkipped))
	if before != 2 {
		t.Errorf("local push ledger rows = %d, want 2", before)
	}
	srRun(t, g, srInput(f, "head-1", live))
	if after := len(ledgerRowsOf(g, CodeProducesLocalSkipped)); after != before || liveRows("Mixed/OrderStatusService.cs") != 1 {
		t.Errorf("the second run changed something (ledger %d -> %d)", before, after)
	}
}

// Round 3g, item 75: a Blazor component or a Razor view is of the C# family for the push rule, and its @using
// lines are its imports.
func TestRazorFilesAreOfTheCSharpFamilyForThePushRule(t *testing.T) {
	signalR := "@using Microsoft.AspNetCore.SignalR.Client\n@using System\n@* @using EasyNetQ *@\n<h1>chat</h1>\n@code { async Task Go() { await hub.SendAsync(\"Say\", 1); } }\n"
	easy := "@using EasyNetQ\n<h1>orders</h1>\n@code { async Task Go() { await bus.SendReceive.SendAsync(\"orders.q\", body); } }\n"
	for _, tc := range []struct {
		file, src string
		wantClass ChannelClass
		wantImp   []string
	}{
		{"Pages/Chat.razor", signalR, ChannelLocal, []string{"Microsoft.AspNetCore.SignalR.Client", "System"}},
		{"Views/Chat.cshtml", signalR, ChannelLocal, []string{"Microsoft.AspNetCore.SignalR.Client", "System"}},
		{"Pages/Orders.razor", easy, ChannelBroker, []string{"EasyNetQ"}},
	} {
		imports := moduleImports(tc.file, []byte(tc.src))
		if strings.Join(imports, ",") != strings.Join(tc.wantImp, ",") {
			t.Errorf("%s: imports %v, want %v", tc.file, imports, tc.wantImp)
		}
		got := judgeFactChannel(Fact{Kind: "produces", To: "x", Method: "SendAsync"}, tc.file, imports, false)
		if got.Class != tc.wantClass {
			t.Errorf("%s: class %q, want %q", tc.file, got.Class, tc.wantClass)
		}
	}
	// the push of a Blazor component makes no topic: the fact's own judgement says so too
	v := judgeFactChannel(Fact{Kind: "produces", To: "x"}, "Pages/Chat.razor", []string{"Microsoft.AspNetCore.SignalR.Client"}, false)
	if v.Class != ChannelLocal || v.LocalPush == "" {
		t.Errorf("a produces fact in a razor file that imports SignalR: %+v", v)
	}
}

// Round 3g, item 77: the transport label. The fact's own specific transport wins when the file imports a client
// of it; otherwise the first import-proven transport; otherwise the fact's own specific transport.
func TestTransportLabelPrefersTheFactsOwnTransportWhenAnImportProvesIt(t *testing.T) {
	for _, tc := range []struct {
		name, transport string
		imports         []string
		want            string
	}{
		{"own proven by the second import", "rabbitmq", []string{"kafkajs", "amqplib"}, "rabbitmq"},
		{"own not proven: the first import", "rabbitmq", []string{"kafkajs"}, "kafka"},
		{"no import: the fact's own", "rabbitmq", nil, "rabbitmq"},
		{"generic broker: the import", "broker", []string{"kafkajs", "amqplib"}, "kafka"},
		{"generic queue, no import: none", "queue", nil, ""},
		{"generic queue, bull import only: none", "queue", []string{"bullmq"}, ""},
		{"spelled with a vendor", "Azure Service Bus", []string{"amqplib"}, "rabbitmq"},
	} {
		v := judgeFactChannel(Fact{Kind: "produces", To: "t", Transport: tc.transport}, "bridge.ts", tc.imports, false)
		if v.Class != ChannelBroker || v.Transport != tc.want {
			t.Errorf("%s: %+v, want broker/%q", tc.name, v, tc.want)
		}
	}
}
