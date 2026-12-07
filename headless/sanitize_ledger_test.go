package headless

import (
	"encoding/json"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W7 S0: every fact the sanitizer drops or rewrites is said to the ledger with
// its reason code, and saying it changes nothing in the result.
func TestSanitizeFactsNoted_OneRowPerDrop(t *testing.T) {
	const commented = "var app = builder.Build();\n// app.MapPost(\"/old/submit\", Submit);\n"
	cases := []struct {
		name, path, content, fact, outcome, code string
	}{
		{"deps pass owns the manifest", "package.json", "", `{"kind":"dependency","to":"y"}`, graph.OutcomeDropped, graph.CodeSanDepsOwned},
		{"dependency in a source file", "src/x.ts", "", `{"kind":"dependency","to":"y"}`, graph.OutcomeDropped, graph.CodeSanNotManifest},
		{"static asset endpoint", "src/a.ts", "", `{"kind":"endpoint","method":"GET","target":"/logo.png"}`, graph.OutcomeDropped, graph.CodeSanStaticAsset},
		{"absolute URL endpoint", "src/a.ts", "", `{"kind":"endpoint","method":"POST","target":"https://api.openai.com/v1/responses"}`, graph.OutcomeRewritten, graph.CodeSanAbsURLRewrite},
		{"lowercase injects", "src/a.ts", "", `{"kind":"injects","to":"readForm"}`, graph.OutcomeDropped, graph.CodeSanInjectLower},
		{"method named as target", "src/a.ts", "", `{"kind":"calls_service","method":"getDb","to":"getDb"}`, graph.OutcomeDropped, graph.CodeSanSelfMethod},
		{"loopback to a route of the same file", "internal/api/orders_handler.go", "x", `{"kind":"http_call","method":"POST","target":"http://localhost:8080/orders"},{"kind":"endpoint","method":"POST","target":"/orders"}`, graph.OutcomeDropped, graph.CodeSanHandlerLoop},
		{"a type declared in the file", "src/a.ts", "export interface StaleCallDeps { f: () => void }\n", `{"kind":"injects","to":"StaleCallDeps"}`, graph.OutcomeDropped, graph.CodeSanTypeDecl},
		{"commented-out route", "Program.cs", commented, `{"kind":"endpoint","method":"POST","target":"/old/submit"}`, graph.OutcomeDropped, graph.CodeSanCommented},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rows []graph.Disposition
			plain, pd := sanitizeFacts(c.path, []byte(c.content), json.RawMessage("["+c.fact+"]"))
			got, d := sanitizeFactsNoted(builtinSanitizeCatalog(), c.path, []byte(c.content), json.RawMessage("["+c.fact+"]"),
				func(raw json.RawMessage, outcome, code, detail string) {
					rows = append(rows, ledgerRow(c.path, graph.StageSanitize, raw, outcome, code, detail))
				})
			if string(got) != string(plain) || d != pd {
				t.Fatalf("noting changed the result: %s / %s", got, plain)
			}
			if len(rows) != 1 || rows[0].Code != c.code || rows[0].Outcome != c.outcome || rows[0].Kind == "" || rows[0].Stage != graph.StageSanitize {
				t.Fatalf("rows = %+v, want one %s/%s", rows, c.outcome, c.code)
			}
		})
	}
}
