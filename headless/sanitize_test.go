package headless

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizeFacts(t *testing.T) {
	in := `[{"kind":"declares_service","to":"x"},{"kind":"dependency","to":"lodash"},
{"kind":"endpoint","method":"POST","target":"https://api.openai.com/v1/responses"},
{"kind":"calls_endpoint","method":"GET","target":"HTTP://host/x"},
{"kind":"endpoint","method":"GET","target":"/v1/lines"},
{"kind":"calls_service","method":"getDb","to":"getDb"},
{"kind":"calls_service","method":"getOdds","to":"OddsClient"},
{"kind":"model","to":"M"}]`
	got, dropped := sanitizeFacts("src/a.ts", nil, json.RawMessage(in))
	var fs []map[string]string
	if err := json.Unmarshal(got, &fs); err != nil {
		t.Fatal(err)
	}
	if dropped != 3 || len(fs) != 5 {
		t.Fatalf("dropped %d, kept %d: %s", dropped, len(fs), got)
	}
	if fs[0]["kind"] != "http_call" || fs[0]["method"] != "POST" || fs[1]["kind"] != "http_call" {
		t.Errorf("absolute URLs must become http_call: %v %v", fs[0], fs[1])
	}
	if fs[2]["kind"] != "endpoint" || fs[3]["to"] != "OddsClient" || fs[4]["kind"] != "model" {
		t.Errorf("legitimate facts changed: %v", fs)
	}

	inj := json.RawMessage(`[{"kind":"injects","to":"readForm"},{"kind":"injects","to":"PrismaService"}]`)
	if g, d := sanitizeFacts("src/a.ts", nil, inj); d != 1 || strings.Contains(string(g), "readForm") {
		t.Errorf("lowercase injects in TS is an imported function: dropped %d: %s", d, g)
	}
	if _, d := sanitizeFacts("app/deps.py", nil, inj); d != 0 {
		t.Errorf("the rule is for JS/TS only (python DI targets are functions), dropped %d", d)
	}

	// The deps pass reads these manifests: its dependency facts are the only
	// ones; the model's declares_service stays.
	for _, p := range []string{"package.json", "svc/go.mod", "Api/Api.csproj", "requirements-dev.txt", "a/pom.xml", "Cargo.toml", "Gemfile", "composer.json"} {
		g, d := sanitizeFacts(p, nil, json.RawMessage(`[{"kind":"declares_service","to":"x"},{"kind":"dependency","to":"y"},{"kind":"publishes_package","to":"z"}]`))
		if d != 2 || !strings.Contains(string(g), "declares_service") || strings.Contains(string(g), "dependency") || strings.Contains(string(g), "publishes_package") {
			t.Errorf("%s: deps pass owns dependency and publishes_package, dropped %d: %s", p, d, g)
		}
	}
	// A manifest the pass does not read keeps the model's dependency facts.
	if g, d := sanitizeFacts("mix.exs", nil, json.RawMessage(`[{"kind":"declares_service","to":"x"},{"kind":"dependency","to":"y"}]`)); d != 0 || !strings.Contains(string(g), "dependency") {
		t.Errorf("mix.exs is not read by the deps pass, dropped %d: %s", d, g)
	}
	// A source file may emit neither (today's rule).
	if g, d := sanitizeFacts("src/x.ts", nil, json.RawMessage(`[{"kind":"dependency","to":"y"}]`)); d != 1 || strings.Contains(string(g), "dependency") {
		t.Errorf("source file dependency must be dropped, dropped %d: %s", d, g)
	}

	same := json.RawMessage(`[ {"kind":"model","to":"M"} ]`)
	if g, d := sanitizeFacts("a.ts", nil, same); d != 0 || string(g) != string(same) {
		t.Errorf("untouched facts must keep their bytes: %s", g)
	}
	if g, d := sanitizeFacts("a.ts", nil, json.RawMessage(`not json`)); d != 0 || string(g) != "not json" {
		t.Errorf("garbage passes through: %s", g)
	}
}

func TestSanitizeFacts_TypesAreNotServicesOrModels(t *testing.T) {
	src := []byte("import type { Prisma, Row } from 'x'\nimport { getDb, type Fact, type Old as Renamed } from './db'\n" +
		"export interface StaleCallDeps { finalize: () => void }\nexport type LineState = 'a' | 'b'\n" +
		"export class VoiceService {}\n")
	facts := json.RawMessage(`[
{"kind":"calls_service","method":"finalize","to":"StaleCallDeps"},
{"kind":"injects","to":"StaleCallDeps"},
{"kind":"model","to":"LineState"},
{"kind":"uses_model","to":"Row"},
{"kind":"uses_model","to":"Fact"},
{"kind":"model_relation","from":"Renamed","to":"X"},
{"kind":"calls_service","method":"x","to":"VoiceService"},
{"kind":"uses_model","to":"Tenant"},
{"kind":"enum","to":"LineState"}]`)
	got, dropped := sanitizeFacts("src/a.ts", src, facts)
	var fs []map[string]string
	_ = json.Unmarshal(got, &fs)
	if dropped != 6 || len(fs) != 3 {
		t.Fatalf("dropped %d kept %d: %s", dropped, len(fs), got)
	}
	if fs[0]["to"] != "VoiceService" || fs[1]["to"] != "Tenant" || fs[2]["kind"] != "enum" {
		t.Errorf("kept the wrong facts: %v", fs)
	}
	// the same facts in a Go file are not touched: the rule is TS-only
	if _, d := sanitizeFacts("a.go", src, facts); d != 0 {
		t.Errorf("non-JS file dropped %d", d)
	}
}

func TestSanitizeFacts_DropsFactsCitingCommentedOutCode(t *testing.T) {
	src := `var app = builder.Build();
app.MapGet("/health", () => "ok");
/*
app.MapGet("/legacy/ping", () => "pong");
*/
// app.MapPost("/old/submit", Submit);
var v2 = app.MapGroup("/api/v2");
v2.MapGet("/orders/{id}/status", Status);
await producer.ProduceAsync("order-placed", msg); // not "order-cancelled"
`
	facts := `[
	 {"kind":"endpoint","method":"GET","target":"/health"},
	 {"kind":"endpoint","method":"GET","target":"/legacy/ping"},
	 {"kind":"endpoint","method":"POST","target":"/old/submit"},
	 {"kind":"endpoint","method":"GET","target":"/api/v2/orders/{id}/status"},
	 {"kind":"produces","to":"order-placed"},
	 {"kind":"produces","to":"order-cancelled"},
	 {"kind":"endpoint","method":"GET","target":"/not/in/file"}]`
	out, dropped := sanitizeFacts("Program.cs", []byte(src), json.RawMessage(facts))
	if dropped != 3 {
		t.Fatalf("dropped = %d, want 3 (legacy, old/submit, order-cancelled): %s", dropped, out)
	}
	for _, gone := range []string{"/legacy/ping", "/old/submit", "order-cancelled"} {
		if strings.Contains(string(out), gone) {
			t.Errorf("fact %s survived", gone)
		}
	}
	for _, kept := range []string{`"/health"`, "order-placed", "/not/in/file", "/status"} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("fact %s was dropped", kept)
		}
	}
	// a cited comment line drops the fact only if its anchor is commented out too
	cited := `[{"kind":"endpoint","method":"GET","target":"/legacy/ping","line":4}]`
	if _, d := sanitizeFacts("Program.cs", []byte(src), json.RawMessage(cited)); d != 1 {
		t.Errorf("commented-out route kept (dropped %d)", d)
	}
	wrong := `[{"kind":"endpoint","method":"GET","target":"/health","line":6}]`
	if _, d := sanitizeFacts("Program.cs", []byte(src), json.RawMessage(wrong)); d != 0 {
		t.Errorf("live route dropped on a comment line (dropped %d)", d)
	}
}

func TestSanitizeFacts_CommentMentionKeepsFact(t *testing.T) {
	src := "// GET /orders\n[HttpGet(\"/orders\")]\nvoid List() {} // see http://pricing-api\n"
	route := `[{"kind":"endpoint","method":"GET","target":"/orders","line":1}]`
	if _, d := sanitizeFacts("C.cs", []byte(src), json.RawMessage(route)); d != 0 {
		t.Errorf("route under a doc comment dropped (%d)", d)
	}
	host := `[{"kind":"http_call","method":"GET","target":"http://pricing-api"}]`
	if _, d := sanitizeFacts("C.cs", []byte(src), json.RawMessage(host)); d != 0 {
		t.Errorf("host-only call dropped (%d)", d)
	}
}

func TestSanitize_EndpointInCodeAndCommentIsKept(t *testing.T) {
	src := `from fastapi import APIRouter

router = APIRouter(prefix="/orders")

# GET /orders/items - the list of items
@router.get("/items")
def items():
    return []
`
	facts := `[{"kind":"endpoint","method":"GET","target":"/orders/items"}]`
	out, dropped := sanitizeFacts("orders.py", []byte(src), json.RawMessage(facts))
	if dropped != 0 || !strings.Contains(string(out), "/orders/items") {
		t.Fatalf("a route built from prefix + decorator was dropped (%d): %s", dropped, out)
	}
}

func TestSanitize_EndpointOnlyInCommentIsDropped(t *testing.T) {
	src := `from fastapi import APIRouter

router = APIRouter(prefix="/orders")

# GET /orders/items - not implemented yet
def listing():
    return []
`
	facts := `[{"kind":"endpoint","method":"GET","target":"/orders/items"}]`
	out, dropped := sanitizeFacts("orders.py", []byte(src), json.RawMessage(facts))
	if dropped != 1 {
		t.Fatalf("a route that only a comment mentions was kept (%d): %s", dropped, out)
	}
}

func TestSanitize_SegmentsNeedLiveStringLiterals(t *testing.T) {
	drop := []struct{ name, file, src, fact string }{
		{"identifiers items/users", "a.ts", "const users = 1;\nconst items = 2;\n// GET /users/items\n",
			`{"kind":"endpoint","method":"GET","target":"/users/items"}`},
		{"single segment, controller class", "a.cs", "class OrdersController {}\n// GET /orders\n",
			`{"kind":"endpoint","method":"GET","target":"/orders"}`},
		{"param path, controller class", "a.cs", "class OrdersController {}\n// GET /orders/:id\n",
			`{"kind":"endpoint","method":"GET","target":"/orders/:id"}`},
		{"substrings of identifiers", "a.ts", "const capital = 1;\nconst pingable = 2;\n// GET /api/ping\n",
			`{"kind":"endpoint","method":"GET","target":"/api/ping"}`},
		{"calls_endpoint is not by segments", "a.py", "router = APIRouter(prefix=\"/orders\")\n@router.get(\"/items\")\n# calls /orders/items\n",
			`{"kind":"calls_endpoint","method":"GET","target":"/orders/items"}`},
	}
	for _, c := range drop {
		_, d := sanitizeFacts(c.file, []byte(c.src), json.RawMessage("["+c.fact+"]"))
		if d != 1 {
			t.Errorf("%s: kept a route that only a comment holds", c.name)
		}
	}
	nest := "@Controller('orders')\nclass C {\n  // GET /orders/items\n  @Get('items')\n  list() {}\n}\n"
	_, d := sanitizeFacts("c.ts", []byte(nest), json.RawMessage(`[{"kind":"endpoint","method":"GET","target":"/orders/items"}]`))
	if d != 0 {
		t.Errorf("NestJS controller + method literal was dropped")
	}
}
