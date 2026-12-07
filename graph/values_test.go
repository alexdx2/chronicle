package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// testResolver builds a resolver over in-memory files, with the code index the
// scan builds from them.
func testResolver(files map[string]string) *Resolver {
	cache := map[string]*lexis.File{}
	idx := &CodeIndex{}
	types := NewIndexTypes()
	for p, s := range files {
		f := lexis.Scan(p, []byte(s), nil)
		cache[p] = f
		idx.AddFile(f, types)
	}
	idx.Finish(types)
	return &Resolver{Index: idx, Load: func(p string) *lexis.File { return cache[p] }}
}

type valueRow struct {
	name  string
	files map[string]string
	file  string
	expr  string
	line  int
	want  string
}

func runValueRows(t *testing.T, rows []valueRow) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			res := testResolver(r.files)
			got := res.Resolve(r.file, r.expr, r.line).Canonical()
			if got != r.want {
				t.Errorf("Resolve(%q) = %q, want %q", r.expr, got, r.want)
			}
		})
	}
}

// One row per rule of the resolver and per language family that spells it.
func TestResolver_Rules(t *testing.T) {
	runValueRows(t, []valueRow{
		// 1. literals and interpolation
		{"ts template", map[string]string{"a.ts": "const x = 1;\n"}, "a.ts", "`/v1/quotes/${encodeURIComponent(quoteId)}`", 0, "/v1/quotes/{quoteId}"},
		{"python f-string", map[string]string{"a.py": "x = 1\n"}, "a.py", `f"/v3/sensors/{sensor_id}"`, 0, "/v3/sensors/{sensor_id}"},
		{"ruby interpolation", map[string]string{"a.rb": "x = 1\n"}, "a.rb", `"/api/v1/repairs/#{id}"`, 0, "/api/v1/repairs/{id}"},
		{"csharp interpolation", map[string]string{"a.cs": "class A {}\n"}, "a.cs", `$"/orders/{orderId}"`, 0, "/orders/{orderId}"},
		{"php interpolation", map[string]string{"a.php": "<?php\n"}, "a.php", `"/x/{$id}"`, 0, "/x/{id}"},
		{"kotlin template", map[string]string{"a.kt": "val x = 1\n"}, "a.kt", `"/trips/${tripId}"`, 0, "/trips/{tripId}"},
		{"go sprintf", map[string]string{"a.go": "package a\n"}, "a.go", `fmt.Sprintf("/jobs/%s/assign", jobID)`, 0, "/jobs/{jobID}/assign"},
		{"rust format", map[string]string{"a.rs": "fn f() {}\n"}, "a.rs", `format!("/zones/{}", zone_id)`, 0, "/zones/{zone_id}"},
		{"csharp string.Format", map[string]string{"a.cs": "class A {}\n"}, "a.cs", `string.Format("/o/{0}/l/{1}", a, b)`, 0, "/o/{a}/l/{b}"},
		{"js replace placeholder", map[string]string{"a.ts": "x\n"}, "a.ts", `"/cars/{id}".replace("{id}", carId)`, 0, "/cars/{carId}"},
		// 2. concatenation, appenders, builder chains
		{"ts concat", map[string]string{"a.ts": "x\n"}, "a.ts", `"/v1/quotes/" + id`, 0, "/v1/quotes/{id}"},
		{"php concat", map[string]string{"a.php": "<?php\n"}, "a.php", `"/x/" . $id`, 0, "/x/{id}"},
		{"go JoinPath", map[string]string{"a.go": "package a\n"}, "a.go", `url.JoinPath("http://dispatch", "api/v1/jobs", jobID, "assign")`, 0, "http://dispatch/api/v1/jobs/{jobID}/assign"},
		{"python urljoin", map[string]string{"a.py": "x=1\n"}, "a.py", `urljoin(base, f"/items/{item_id}")`, 0, "{base}/items/{item_id}"},
		{"ruby URI.join", map[string]string{"a.rb": "x=1\n"}, "a.rb", `URI.join("http://svc", "/a/", "b")`, 0, "http://svc/a/b"},
		{"java builder chain", map[string]string{"A.java": "class A {}\n"}, "A.java", `uriBuilder.path("/telemetry/api/trips").pathSegment(tripId).build()`, 0, "/telemetry/api/trips/{tripId}"},
		// 3. names
		{"same-file const", map[string]string{"a.ts": "const BASE = '/api/v1';\nfunction f(id) { return BASE + '/x/' + id; }\n"}, "a.ts", `BASE + "/x/" + id`, 2, "/api/v1/x/{id}"},
		{"class const java", map[string]string{"A.java": "class Paths {\n static final String TRIPS = \"/t\";\n}\n"}, "A.java", `Paths.TRIPS`, 0, "/t"},
		{"object member ts", map[string]string{"a.ts": "export const Topics = { A: 'orders.a' };\n"}, "a.ts", `Topics.A`, 0, "orders.a"},
		{"imported const kotlin", map[string]string{"Paths.kt": "const val TRIPS = \"/telemetry/api/trips\"\n", "T.kt": "import app.Paths.TRIPS\nclass T { fun f() {} }\n"}, "T.kt", `TRIPS`, 0, "/telemetry/api/trips"},
		{"imported const ts", map[string]string{"src/paths.ts": "export const PRICING = '/pricing';\n", "src/a.ts": "import { PRICING } from './paths.js';\nx\n"}, "src/a.ts", `PRICING + "/q"`, 0, "/pricing/q"},
		{"local assignment python", map[string]string{"a.py": "def f(tenant):\n    url = f\"https://{tenant.region}.s.larkspur.internal/v3\"\n    return url\n"}, "a.py", `url`, 3, "https://{tenant.region}.s.larkspur.internal/v3"},
		{"env default ts", map[string]string{"a.ts": "const base = process.env.FOO_URL ?? 'http://localhost:1';\n"}, "a.ts", `base`, 0, "FOO_URL"},
		{"env python", map[string]string{"a.py": "import os\nBASE = os.environ.get('SVC_URL', 'http://x')\n"}, "a.py", `BASE + "/p"`, 0, "SVC_URL/p"},
		{"env ruby fetch", map[string]string{"a.rb": "BASE = ENV.fetch(\"A_URL\", \"http://a\")\n"}, "a.rb", `BASE`, 0, "A_URL"},
		{"env go", map[string]string{"a.go": "package a\nvar base = os.Getenv(\"X_URL\")\n"}, "a.go", `base + "/y"`, 0, "X_URL/y"},
		{"env index", map[string]string{"a.ts": "x\n"}, "a.ts", `process.env["Q_URL"]`, 0, "Q_URL"},
		{"env helper function", map[string]string{"a.ts": "function required(name: string): string {\n  const v = process.env[name];\n  return v;\n}\nexport const config = { pricingUrl: required('PRICING_URL') };\n"}, "a.ts", `config.pricingUrl`, 0, "PRICING_URL"},
		{"this member through param", map[string]string{
			"c.ts":      "export class V2 {\n  private baseUrl: string;\n  constructor(baseUrl: string) {\n    this.baseUrl = baseUrl.replace(/\\/+$/, \"\");\n  }\n  get(id) {\n    return 1;\n  }\n}\n",
			"server.ts": "import { V2 } from './c.js';\nimport { loadConfig } from './config.js';\nconst config = loadConfig();\nconst v2 = new V2(config.damageUrl);\n",
			"config.ts": "export function loadConfig(env = process.env) {\n  const raw = env.DAMAGE_URL?.trim();\n  return {\n    damageUrl: raw.replace(/x/, ''),\n  };\n}\n",
		}, "c.ts", `this.baseUrl`, 6, "DAMAGE_URL"},
		{"ambiguity", map[string]string{"a.ts": "const A = '/one';\nconst A = '/two';\n"}, "a.ts", `A`, 0, "{?}"},
		{"cycle", map[string]string{"a.ts": "const A = B;\nconst B = A;\n"}, "a.ts", `A`, 0, "{?}"},
		{"unknown name", map[string]string{"a.ts": "x\n"}, "a.ts", `mystery + "/x"`, 0, "{mystery}/x"},
	})
}

func TestResolver_Notes(t *testing.T) {
	res := testResolver(map[string]string{"a.ts": "const A = '/one';\nconst A = '/two';\nconst C = D;\nconst D = C;\n"})
	for _, c := range []struct{ expr, code string }{{"A", CodeValAmbiguous}, {"C", CodeValCycle}, {"nothing", CodeValUnknownName}} {
		v := res.Resolve("a.ts", c.expr, 0)
		found := false
		for _, n := range v.Notes {
			if n.Code == c.code {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: notes %v lack %s", c.expr, v.Notes, c.code)
		}
	}
}

func TestResolver_Address(t *testing.T) {
	a := litValue("https://{tenant.region}.sensors.larkspur.internal/v3/sensors/{sensor_id}/{?}").Address()
	if a.HostPattern != "{tenant.region}.sensors.larkspur.internal" || a.Host != "" || len(a.Path) != 4 || a.Path[2].Param != "sensor_id" || !a.Path[3].Unknown {
		t.Errorf("address = %+v", a)
	}
	if p := a.PathPattern(); p != "/v3/sensors/{sensor_id}/**" {
		t.Errorf("pattern = %q", p)
	}
}

// indexFiles is the code index the scan builds from in-memory files.
func indexFiles(files map[string]string) *CodeIndex {
	idx := &CodeIndex{}
	types := NewIndexTypes()
	for p, s := range files {
		idx.AddFile(lexis.Scan(p, []byte(s), nil), types)
	}
	idx.Finish(types)
	return idx
}
