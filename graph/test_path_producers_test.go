package graph

import (
	"testing"
)

// A producer row of a test or mock path is withdrawn by every structural refresh, whatever stated it and
// whatever the file's language: the re-judge no longer waits for the file to be in the phase's extracted set
// (item 40), and the ledger names who stated the row (item 43).
func TestStructuralRefreshSupersedesTestPathProducersOfEveryLanguage(t *testing.T) {
	g, s, f := srSetup(t)
	const live = "src/ok.service.ts"
	f.content[live] = "export class Ok {}\n"
	files := []string{
		"src/Orders/OrderPublisherTest.cs", "src/main/java/acme/OrderServiceTest.java", "tests/test_orders.py",
		"src/orders_test.go", "src/broken.spec.ts",
	}
	f.content["src/broken.spec.ts"] = "export class {{{ not typescript\n"
	for _, file := range files {
		seedLegacyProducerRow(t, g, s, file, "parser-"+file, legacyASTExtractorID, "")
		seedLegacyProducerRow(t, g, s, file, "model-"+file, legacyModelExtractorID, "")
	}
	// a producer of a real file keeps its rows: only the path decides here
	seedLegacyProducerRow(t, g, s, "src/billing.cs", "billing.paid", legacyASTExtractorID, "")
	seedLegacyProducerRow(t, g, s, "src/billing.cs", "billing.model", legacyModelExtractorID, "")

	srRun(t, g, srInput(f, "head-1", live))

	for _, file := range files {
		for _, ex := range []string{legacyASTExtractorID, legacyModelExtractorID} {
			rows, err := s.LiveEdgeEvidenceOfFile(file, ex, "PUBLISHES_TOPIC")
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 {
				t.Errorf("%s: %d live %s producer rows survive the refresh", file, len(rows), ex)
			}
		}
		var parser, model bool
		for _, r := range ledgerRowsOf(g, CodeProducerTestPath) {
			if r.File != file {
				continue
			}
			switch r.Origin {
			case OriginAST:
				parser = true
			case OriginModel:
				model = true
			}
		}
		if !parser || !model {
			t.Errorf("%s: ledger rows for the parser row = %t, for the model row = %t (origins come from the row's extractor)", file, parser, model)
		}
	}
	for _, ex := range []string{legacyASTExtractorID, legacyModelExtractorID} {
		rows, err := s.LiveEdgeEvidenceOfFile("src/billing.cs", ex, "PUBLISHES_TOPIC")
		if err != nil || len(rows) != 1 {
			t.Errorf("a producer of a real file lost its %s row: %v, %v", ex, rows, err)
		}
	}
	// a second run states nothing more
	before := len(ledgerRowsOf(g, CodeProducerTestPath))
	srRun(t, g, srInput(f, "head-1", live))
	if after := len(ledgerRowsOf(g, CodeProducerTestPath)); after != before {
		t.Errorf("the second refresh wrote %d more test-path ledger rows", after-before)
	}
}

// Round 3f, item 67: a restored snapshot built by an earlier binary holds a SignalR hub push as a topic. Every
// structural refresh judges the standing producer rows of .cs and JS/TS files by the one channel rule, reading
// the file at the commit: the hub push is superseded (W7-PRODUCES-LOCAL-SKIPPED), a broker send is untouched,
// and a second run changes nothing.
func TestStructuralRefreshSupersedesRestoredHubPushRows(t *testing.T) {
	g, s, f := srSetup(t)
	const live = "src/ok.service.ts"
	f.content[live] = "export class Ok {}\n"
	f.content["src/Chat/ChatHub.cs"] = "using Microsoft.AspNetCore.SignalR;\npublic class ChatHub : Hub { Task T() => Clients.All.SendAsync(\"ReceiveMessage\", 1); }\n"
	f.content["src/Chat/ChatBus.cs"] = "using EasyNetQ;\npublic class ChatBus { Task T() => _bus.SendReceive.SendAsync(\"chat.queue\", b); }\n"
	for _, ex := range []string{legacyASTExtractorID, legacyModelExtractorID} {
		seedLegacyProducerRow(t, g, s, "src/Chat/ChatHub.cs", "ReceiveMessage", ex, "")
		seedLegacyProducerRow(t, g, s, "src/Chat/ChatBus.cs", "chat.queue", ex, "")
	}

	live1 := func(file, ex string) int {
		rows, err := s.LiveEdgeEvidenceOfFile(file, ex, "PUBLISHES_TOPIC")
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	srRun(t, g, srInput(f, "head-1", live))
	for _, ex := range []string{legacyASTExtractorID, legacyModelExtractorID} {
		if n := live1("src/Chat/ChatHub.cs", ex); n != 0 {
			t.Errorf("%s: %d hub push rows survive the refresh", ex, n)
		}
		if n := live1("src/Chat/ChatBus.cs", ex); n != 1 {
			t.Errorf("%s: the broker send of an EasyNetQ file has %d rows, want 1", ex, n)
		}
	}
	before := len(ledgerRowsOf(g, CodeProducesLocalSkipped))
	if before != 2 {
		t.Errorf("local push ledger rows %d, want 2 (one per extractor)", before)
	}
	res := srRun(t, g, srInput(f, "head-1", live))
	if after := len(ledgerRowsOf(g, CodeProducesLocalSkipped)); after != before || res.Superseded != 0 {
		t.Errorf("the second refresh wrote %d more ledger rows and superseded %d", after-before, res.Superseded)
	}
}
