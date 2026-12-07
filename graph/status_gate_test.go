package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// Deterministic facts never depend on what the model said about the file:
// a body-less client interface is type_only for a model, and its declared
// calls still stand. Only a file the scan has no coverage row for (or a failed
// read) is out of reach.
func TestDeterministicFactsIgnoreTheModelsFileStatus(t *testing.T) {
	// The coverage statuses the pipeline writes (model_*, config_only, skipped) and
	// the per-file statuses a model answers with.
	for _, status := range []string{"model_facts", "model_empty", "model_empty_with_candidates", "config_only", "skipped",
		"extracted", "no_runtime_architecture", "type_only", "generated"} {
		t.Run(status, func(t *testing.T) {
			const f = "src/main/java/Api.java"
			g, s := newTwinGraph(t)
			cfg := &ConfigHosts{
				DeclaredCalls: []DeclaredCall{{File: f, Line: 5, Method: "GET", Path: "/x", Class: "Api", Style: "feign", Text: `@GetMapping("/x")`}},
				RouteModel: &RouteModel{
					Nodes: []RouteNode{{File: "src/main/java/Ctl.java", Kind: "type", Name: "Ctl"}},
					Sites: []RouteSite{{File: "src/main/java/Ctl.java", Line: 4, Text: `@GetMapping("/orders")`, Node: 0, Verbs: []string{"GET"}, Local: &RoutePath{Text: "/orders"}}},
				},
			}
			g.SetConfigHosts("demo", cfg)
			rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
			for _, p := range []string{f, "src/main/java/Ctl.java"} {
				if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "demo", FilePath: p, ExtractorID: "chronicle-scan", Status: status}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.ResolveExtractions("demo", rev); err != nil {
				t.Fatal(err)
			}
			wantLedger(t, g, CodeAddCall, OutcomeAdded, f)
			wantLedger(t, g, CodeAddRoute, OutcomeAdded, "src/main/java/Ctl.java")
			for _, r := range g.Ledger().Rows() {
				if r.Code == CodeAddFileNotScanned {
					t.Errorf("a covered file was refused: %+v", r)
				}
			}
		})
	}
	t.Run("a failed read is not coverage", func(t *testing.T) {
		const f = "src/main/java/Api.java"
		g, s := newTwinGraph(t)
		g.SetConfigHosts("demo", &ConfigHosts{DeclaredCalls: []DeclaredCall{{File: f, Line: 5, Method: "GET", Path: "/x", Class: "Api", Style: "feign", Text: "t"}}})
		rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
		if err := s.UpsertCoverage(store.CoverageRow{DomainKey: "demo", FilePath: f, ExtractorID: "chronicle-scan", Status: "failed"}); err != nil {
			t.Fatal(err)
		}
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		wantLedger(t, g, CodeAddFileNotScanned, OutcomeDropped, f)
	})
}

// The cited line of a call may be a comment that names the route; the anchor
// is the code that sends, and the move is recorded.
func TestCallAnchorSkipsComments(t *testing.T) {
	const f = "src/report.ts"
	writeTree(t, map[string]string{f: "/**\n * Posts the report to /api/reports.\n */\nexport async function send(body: string) {\n  return fetch(`${base}/api/reports`, { method: 'POST', body });\n}\n"})
	g, _, _ := resolveFiles(t, nil)
	fact := Fact{Kind: "http_call", Method: "POST", Target: "/api/reports", Line: 2}
	a, _, line := g.siteAnchor(f, fact, "POST", "/api/reports", "/api/reports", "")
	if line != 5 || !strings.Contains(a, "/api/reports") {
		t.Fatalf("anchor = %q at %d, want line 5", a, line)
	}
	wantLedger(t, g, CodeAnchorComment, OutcomeRewritten, f)
}

func TestCallAnchorClearsALineThatIsOnlyAComment(t *testing.T) {
	const f = "src/doc.ts"
	writeTree(t, map[string]string{f: "// calls POST /api/ghost somewhere\nexport const x = 1;\n"})
	g, _, _ := resolveFiles(t, nil)
	_, _, line := g.siteAnchor(f, Fact{Kind: "http_call", Method: "POST", Line: 1}, "POST", "/api/ghost", "/api/ghost", "")
	if line != 0 {
		t.Errorf("line = %d, want 0", line)
	}
	r := wantLedger(t, g, CodeAnchorComment, OutcomeRewritten, f)
	var raw map[string]any
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &raw); err != nil {
			t.Errorf("raw: %v", err)
		}
	}
}
