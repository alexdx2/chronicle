package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCleanModelFacts_StripsOrigin(t *testing.T) {
	out, dropped, err := CleanModelFacts(`[{"kind":"injects","to":"X","origin":"ast"}]`, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if strings.Contains(out, "origin") || !strings.Contains(out, `"to":"X"`) {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_DropsUnknownKinds(t *testing.T) {
	in := `[{"kind":"model_field"},{"kind":"declares_channel"},{"kind":"publishes_package"},{"kind":"teleports"},{"kind":"import","to":"a"}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 4 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if !strings.Contains(out, `"import"`) || strings.Contains(out, "teleports") {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_FlowArtifactKeepsFlow(t *testing.T) {
	in := `[{"kind":"flow","name":"f"}]`
	out, dropped, _ := CleanModelFacts(in, true)
	if dropped != 0 || !strings.Contains(out, `"flow"`) {
		t.Errorf("allowFlow: out=%s dropped=%d", out, dropped)
	}
	out, dropped, _ = CleanModelFacts(in, false)
	if dropped != 1 || strings.Contains(out, "flow") {
		t.Errorf("!allowFlow: out=%s dropped=%d", out, dropped)
	}
}

func TestCleanModelFacts_TooMany(t *testing.T) {
	facts := make([]string, 401)
	for i := range facts {
		facts[i] = fmt.Sprintf(`{"kind":"import","to":"m%d"}`, i)
	}
	_, _, err := CleanModelFacts("["+strings.Join(facts, ",")+"]", false)
	if !errors.Is(err, ErrTooManyFacts) {
		t.Errorf("err = %v", err)
	}
}

func TestCleanModelFacts_StripsOriginAnyCase(t *testing.T) {
	out, dropped, err := CleanModelFacts(`[{"kind":"injects","to":"X","Origin":"ast"},{"kind":"injects","to":"Y","ORIGIN":"ast"}]`, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if strings.Contains(strings.ToLower(out), "origin") {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_KindKeyAnyCase(t *testing.T) {
	out, dropped, _ := CleanModelFacts(`[{"Kind":"endpoint","path":"/a"}]`, false)
	if dropped != 0 || !strings.Contains(out, `"kind":"endpoint"`) || strings.Contains(out, `"Kind"`) {
		t.Errorf("out=%s dropped=%d", out, dropped)
	}
}

func TestCleanModelFacts_KeepsResolverAliasKinds(t *testing.T) {
	for alias := range factKindAliases {
		in := `[{"kind":"` + alias + `","to":"X"}]`
		out, dropped, _ := CleanModelFacts(in, false)
		// Kept, and stored as the kind the resolver maps the alias to.
		if facts := parseFacts(out); dropped != 0 || len(facts) != 1 || facts[0]["to"] != "X" || facts[0]["kind"] != factKindAliases[alias] {
			t.Errorf("alias %q: out=%s dropped=%d", alias, out, dropped)
		}
	}
}

func TestCleanModelFacts_NestedWrapperIsFlat(t *testing.T) {
	in := `[{"candidate_id":"c1","decision":"accept","fact":{"kind":"injects","from":"A","to":"Ghost","fact":{"kind":"injects","from":"A","to":"Ghost","origin":"ast"}}}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	low := strings.ToLower(out)
	if strings.Contains(low, "origin") || strings.Contains(low, `"fact"`) || strings.Contains(low, "decision") {
		t.Errorf("out not flat: %s", out)
	}
	if !strings.Contains(out, `"to":"Ghost"`) {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_WrapperBeyondBoundIsDropped(t *testing.T) {
	in := `{"kind":"injects","to":"X","origin":"ast"}`
	for i := 0; i < maxFactWrapperDepth+2; i++ {
		in = `{"candidate_id":"c","fact":` + in + `}`
	}
	out, dropped, err := CleanModelFacts("["+in+"]", false)
	if err != nil || dropped != 1 || strings.Contains(out, "origin") {
		t.Errorf("out=%s dropped=%d err=%v", out, dropped, err)
	}
}

func TestCleanModelFacts_ObjectFormIsExpandedAndFlat(t *testing.T) {
	in := `{"candidate_decisions":[{"candidate_id":"c1","decision":"accept","fact":{"kind":"injects","to":"A","origin":"ast"}}],"additional_facts":[{"kind":"injects","to":"B","origin":"ast"}]}`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if !strings.HasPrefix(out, "[") || strings.Contains(out, "origin") || strings.Contains(out, "additional_facts") {
		t.Errorf("out = %s", out)
	}
	if strings.Count(out, `"kind":"injects"`) != 2 {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_ObjectFormCapped(t *testing.T) {
	facts := make([]string, 401)
	for i := range facts {
		facts[i] = fmt.Sprintf(`{"kind":"import","to":"m%d"}`, i)
	}
	_, _, err := CleanModelFacts(`{"candidate_decisions":[],"additional_facts":[`+strings.Join(facts, ",")+`]}`, false)
	if !errors.Is(err, ErrTooManyFacts) {
		t.Errorf("err = %v", err)
	}
}

func TestCleanModelFacts_NotFactsIsAnError(t *testing.T) {
	for _, in := range []string{`42`, `"x"`, `{"foo":1}`, `true`} {
		if _, _, err := CleanModelFacts(in, false); !errors.Is(err, ErrNotFacts) {
			t.Errorf("%s: err = %v", in, err)
		}
	}
	if out, _, err := CleanModelFacts(`{"candidate_decisions":[],"additional_facts":[]}`, false); err != nil || out != "[]" && out != "null" {
		t.Errorf("empty structured: out=%q err=%v", out, err)
	}
}

func factKeysOf(t *testing.T, out string) []map[string]any {
	t.Helper()
	var facts []map[string]any
	if err := json.Unmarshal([]byte(out), &facts); err != nil {
		t.Fatalf("out is not a fact array: %v: %s", err, out)
	}
	return facts
}

func TestCleanModelFacts_KeysAreCanonical(t *testing.T) {
	out, dropped, err := CleanModelFacts(`[{"Kind":"endpoint","TARGET":"/a","Method":"GET"}]`, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	facts := factKeysOf(t, out)
	if len(facts) != 1 || len(facts[0]) != 3 {
		t.Fatalf("out = %s", out)
	}
	for k, want := range map[string]string{"kind": "endpoint", "target": "/a", "method": "GET"} {
		if got, _ := facts[0][k].(string); got != want {
			t.Errorf("%s = %q; want %q (out %s)", k, got, want, out)
		}
	}
}

func TestCleanModelFacts_FoldedKeysAreDeterministic(t *testing.T) {
	// The exact lower-case key wins; without one, the first in sorted order.
	in := `[{"Kind":"teleports","kind":"import","To":"b","TO":"a"}]`
	first, _, err := CleanModelFacts(in, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		out, dropped, err := CleanModelFacts(in, false)
		if err != nil || dropped != 0 || out != first {
			t.Fatalf("call %d: out=%s dropped=%d err=%v; first=%s", i, out, dropped, err, first)
		}
	}
	facts := factKeysOf(t, first)
	if len(facts) != 1 || facts[0]["kind"] != "import" || facts[0]["to"] != "a" || len(facts[0]) != 2 {
		t.Errorf("out = %s", first)
	}
}

func TestCleanModelFacts_WrongFieldTypeDropsTheFact(t *testing.T) {
	in := `[{"kind":"model_relation","from":["Ghost"],"to":"User"},{"kind":"injects","to":"X","confidence":"high"},{"kind":"import","to":"a"}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 2 {
		t.Fatalf("err=%v dropped=%d out=%s", err, dropped, out)
	}
	var facts []Fact
	if err := json.Unmarshal([]byte(normalizeFacts(out)), &facts); err != nil || len(facts) != 1 || facts[0].To != "a" {
		t.Errorf("facts=%+v err=%v out=%s", facts, err, out)
	}
}

func TestCleanModelFacts_EmptyAnswerIsNoFacts(t *testing.T) {
	for _, in := range []string{`{}`, ` { } `, `null`} {
		out, dropped, err := CleanModelFacts(in, false)
		if err != nil || dropped != 0 || out != "[]" {
			t.Errorf("%q: out=%q dropped=%d err=%v", in, out, dropped, err)
		}
	}
	if _, _, err := CleanModelFacts(`{"foo":1}`, false); !errors.Is(err, ErrNotFacts) {
		t.Errorf("non-empty object: err = %v", err)
	}
}

func TestUnionFacts_ModelFactWithoutFromTakesTheParsers(t *testing.T) {
	for _, llm := range []map[string]any{
		{"kind": "model_relation", "to": "User"},
		{"kind": "model_relation", "to": "User", "from": ""},
	} {
		ast := []map[string]any{{"kind": "model_relation", "from": "Order", "to": "User"}}
		got := unionFacts(ast, []map[string]any{llm})
		if len(got) != 1 || got[0]["from"] != "Order" || got[0]["origin"] != "ast+llm" {
			t.Errorf("got %v", got)
		}
	}
}

// cleanOne cleans one model fact and returns it as the merge reads it.
func cleanOne(t *testing.T, in string) map[string]any {
	t.Helper()
	out, dropped, err := CleanModelFacts("["+in+"]", false)
	if err != nil || dropped != 0 {
		t.Fatalf("%s: err=%v dropped=%d", in, err, dropped)
	}
	facts := parseFacts(out)
	if len(facts) != 1 {
		t.Fatalf("%s: out=%s", in, out)
	}
	return facts[0]
}

func TestFactKey_CleanedModelFactMatchesParserFact(t *testing.T) {
	cases := []struct {
		kind   string
		parser map[string]any
		model  []string
	}{
		{"model", map[string]any{"kind": "model", "name": "User"},
			[]string{`{"kind":"model","to":"User"}`, `{"kind":"model","name":"User"}`, `{"Kind":"model","Name":"x","TO":"user"}`}},
		{"model_relation", map[string]any{"kind": "model_relation", "from": "Order", "to": "User", "field_name": "user"},
			[]string{`{"kind":"model_relation","from":"Order","to":"User"}`, `{"kind":"model_relation","to":"User","target":"User"}`}},
		{"endpoint", map[string]any{"kind": "endpoint", "method": "GET", "target": "status"},
			[]string{`{"kind":"endpoint","method":"GET","target":"/tom/status"}`, `{"kind":"endpoint","method":"get","to":"/tom/status"}`, `{"kind":"endpoint","method":"GET","path":"/tom/status"}`}},
		{"injects", map[string]any{"kind": "injects", "to": "UserService"},
			[]string{`{"kind":"injects","to":"UserService"}`, `{"kind":"di","target":"UserService"}`, `{"kind":"dependency_injection","injected_type":"UserService"}`}},
	}
	for _, c := range cases {
		want := factKey(c.parser)
		for _, m := range c.model {
			if got := factKey(cleanOne(t, m)); got != want {
				t.Errorf("%s: factKey(%s) = %q; parser fact gives %q", c.kind, m, got, want)
			}
		}
	}
	// A value in a field the resolver does not read for the kind is no target.
	parser := map[string]any{"kind": "model_relation", "from": "Order", "to": "User"}
	for _, m := range []string{`{"kind":"model_relation","from":"Order","target":"User"}`, `{"kind":"model_relation","name":"User"}`, `{"kind":"provides","name":"User"}`} {
		if got := factKey(cleanOne(t, m)); got == factKey(parser) || strings.Contains(got, "user") {
			t.Errorf("factKey(%s) = %q: an unread field became the target", m, got)
		}
	}
}

func TestCleanModelFacts_TwoTargetsIsAmbiguous(t *testing.T) {
	for _, in := range []string{
		`{"kind":"model","target":"User","name":"Ghost"}`,
		`{"kind":"model","Target":"User","name":"Ghost"}`,
		`{"kind":"endpoint","method":"GET","target":"/a","to":"/b"}`,
	} {
		out, dropped, err := CleanModelFacts("["+in+"]", false)
		if err != nil || dropped != 1 || out != "[]" {
			t.Errorf("%s: out=%s dropped=%d err=%v", in, out, dropped, err)
		}
	}
	// The same value twice is one target; field_usage reads both fields.
	for _, in := range []string{
		`{"kind":"model","to":"User","target":"user"}`,
		`{"kind":"field_usage","target":"Battle","to":"winnerId","method":"write"}`,
	} {
		cleanOne(t, in)
	}
	if f := cleanOne(t, `{"kind":"field_usage","target":"Battle","to":"winnerId"}`); f["target"] != "Battle" || f["to"] != "winnerId" {
		t.Errorf("field_usage = %v", f)
	}
}

func TestCleanModelFacts_OneStructuredKeyIsTheStructuredForm(t *testing.T) {
	for _, in := range []string{`{"candidate_decisions":[]}`, `{"additional_facts":[]}`} {
		if out, dropped, err := CleanModelFacts(in, false); err != nil || dropped != 0 || out != "[]" {
			t.Errorf("%s: out=%q dropped=%d err=%v", in, out, dropped, err)
		}
	}
	if _, _, err := CleanModelFacts(`{"candidate_decisions":"x"}`, false); !errors.Is(err, ErrNotFacts) {
		t.Errorf("non-list candidate_decisions: err = %v", err)
	}
}

func TestCleanModelFacts_HonestExtraFieldsAreKept(t *testing.T) {
	cases := []struct{ in, field, want string }{
		{`{"kind":"http_call","to":"tom-api","target":"http://tom-api/tom/status","method":"GET"}`, "target", "http://tom-api/tom/status"},
		{`{"kind":"calls_endpoint","to":"TomService","target":"/tom/status"}`, "target", "/tom/status"},
		{`{"kind":"endpoint","to":"TomController","target":"/tom/status","method":"GET"}`, "target", "/tom/status"},
		{`{"kind":"calls_service","to":"TomService","method":"getStatus","endpoint":"/tom/status"}`, "to", "TomService"},
		{`{"kind":"injects","to":"TomService","path":"./tom.service"}`, "to", "TomService"},
		{`{"kind":"model_relation","from":"Order","to":"User","target":"users"}`, "to", "User"},
		{`{"kind":"provides","to":"TomService","target":"tom"}`, "to", "TomService"},
		{`{"kind":"parent","to":"Base","path":"./base"}`, "to", "Base"},
		{`{"kind":"import","to":"./tom.service","symbols":["TomService"],"path":"src/tom.service.ts"}`, "to", "./tom.service"},
		{`{"kind":"uses_model","to":"User","url":"db"}`, "to", "User"},
		{`{"kind":"produces","to":"orders","target":"kafka://orders"}`, "to", "orders"},
		{`{"kind":"consumes","to":"orders","url":"kafka://orders"}`, "to", "orders"},
		{`{"kind":"model","to":"User","path":"prisma/schema.prisma"}`, "to", "User"},
		{`{"kind":"enum","to":"Role","target":"roles"}`, "to", "Role"},
		{`{"kind":"declares_service","to":"tom-api","url":"http://tom-api"}`, "to", "tom-api"},
		{`{"kind":"dependency","to":"express","url":"https://npm/express"}`, "to", "express"},
	}
	for _, c := range cases {
		out, dropped, err := CleanModelFacts("["+c.in+"]", false)
		if err != nil || dropped != 0 {
			t.Errorf("%s: dropped=%d err=%v", c.in, dropped, err)
			continue
		}
		var facts []map[string]any
		if err := json.Unmarshal([]byte(out), &facts); err != nil || len(facts) != 1 {
			t.Errorf("%s: out=%s", c.in, out)
			continue
		}
		unread := "target"
		if c.field == "target" {
			unread = "to"
		}
		if _, still := facts[0][unread]; still {
			t.Errorf("%s: the unread field %q is still in %s", c.in, unread, out)
		}
		if facts[0][c.field] != c.want {
			t.Errorf("%s: %s = %v, want %s (out %s)", c.in, c.field, facts[0][c.field], c.want, out)
		}
	}
	// Two spellings of one target that disagree stay dropped.
	for _, in := range []string{`{"kind":"model","to":"User","name":"Ghost"}`, `{"kind":"enum","target":"Role","name":"Ghost"}`} {
		if _, dropped, _ := CleanModelFacts("["+in+"]", false); dropped != 1 {
			t.Errorf("%s: dropped=%d, want 1", in, dropped)
		}
	}
}
