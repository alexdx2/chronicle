package scan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W13b part 4, Part A (scan side): who reads a configuration document. named: a literal names it; key: a
// literal spells the entry's key (two or more segments) or a ${...} placeholder holds it; env: the scan hands the
// graph the environment reads (the graph decides who owns what).

func w13mEntries(tab *graph.ConfigHosts, file string) map[string]*graph.EntryReader {
	out := map[string]*graph.EntryReader{}
	for _, list := range [][]graph.ConfigEntry{tab.Entries, tab.EnvDocs} {
		for _, e := range list {
			if e.File == file {
				out[e.Key] = e.Reader
			}
		}
	}
	return out
}

func w13mReader(t *testing.T, tab *graph.ConfigHosts, file, key string) *graph.EntryReader {
	t.Helper()
	m := w13mEntries(tab, file)
	r, ok := m[key]
	if !ok {
		t.Fatalf("no entry %s in %s (entries: %v)", key, file, m)
	}
	return r
}

const w13mYamlDoc = "wren:\n  insurance:\n    base-url: http://insurance:8080\n  patients:\n    base-url: http://patients:8080\n"

// 1: a key document nobody reads beside a loader that reads only the environment: no reader.
func TestW13m_DocumentBesideAnEnvironmentOnlyLoaderHasNoReader(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.yaml": w13mYamlDoc,
		"src/loader.ts":    "export const a = process.env.WREN_INSURANCE_BASE_URL;\nexport const b = process.env.WREN_PATIENTS_BASE_URL;\n",
	})
	for k, r := range w13mEntries(tab, "config/prod.yaml") {
		if r != nil {
			t.Errorf("%s has a reader: %+v", k, r)
		}
	}
	if len(w13mEntries(tab, "config/prod.yaml")) != 2 {
		t.Fatalf("entries = %v", w13mEntries(tab, "config/prod.yaml"))
	}
}

// 2: a literal that names the document makes every entry of it read; a document nothing names stays unread.
func TestW13m_NamedDocumentIsReadWholeAndTheNextOneIsNot(t *testing.T) {
	json1 := "{\n  \"Services\": {\n    \"PatientsBaseUrl\": \"http://patients:8080\",\n    \"InsuranceBaseUrl\": \"http://insurance:8080\"\n  }\n}\n"
	for _, lit := range []string{"config/prod.json", "./config/prod.json", "prod.json", "../config/prod.json", "/etc/app/config/prod.json"} {
		tab := w13uTab(t, map[string]string{
			"config/prod.json": json1, "config/dev.json": json1,
			"src/load.ts": "\nconst f = \"" + lit + "\";\n",
		})
		if !strings.HasPrefix(lit, "/etc") {
			for _, k := range []string{"Services:PatientsBaseUrl", "Services:InsuranceBaseUrl"} {
				r := w13mReader(t, tab, "config/prod.json", k)
				if r == nil || r.How != graph.ReaderNamed || r.File != "src/load.ts" || r.Line != 2 {
					t.Errorf("%q: %s reader = %+v", lit, k, r)
				}
				if r := w13mReader(t, tab, "config/dev.json", k); r != nil {
					t.Errorf("%q: config/dev.json is read: %+v", lit, r)
				}
			}
		} else if r := w13mReader(t, tab, "config/prod.json", "Services:PatientsBaseUrl"); r != nil {
			t.Errorf("an absolute path of another tree names the document: %+v", r)
		}
	}
	// a literal that is only the end of another name does not name it
	tab := w13uTab(t, map[string]string{"config/prod.json": json1, "src/load.ts": "const f = \"preprod.json\";\nconst g = \"other/prod.json\";\n"})
	if r := w13mReader(t, tab, "config/prod.json", "Services:PatientsBaseUrl"); r != nil {
		t.Errorf("reader = %+v", r)
	}
}

// 3: a literal with interpolated parts names the documents it matches, each part standing for one or more
// characters inside one segment.
func TestW13m_InterpolatedLiteralNamesEveryDocumentItMatches(t *testing.T) {
	yaml1 := "api:\n  url: http://api-svc:8080\n"
	files := map[string]string{
		"config/prod.yaml": yaml1, "config/staging.yaml": yaml1, "config/prod.toml": "api = { url = \"http://x-svc:1\" }\n", "conf/prod.yaml": yaml1,
		"src/load.ts":                  "const f = `config/${env}.yaml`;\n",
		"Svc/Settings.cs":              "var s = $\"appsettings.{name}.json\";\n",
		"appsettings.Production.json":  "{\"Services\": {\"A\": \"http://a-svc:1\"}}\n",
		"appsettings.Development.json": "{\"Services\": {\"A\": \"http://a-dev:1\"}}\n",
	}
	tab := w13uTab(t, files)
	for _, f := range []string{"config/prod.yaml", "config/staging.yaml"} {
		if r := w13mReader(t, tab, f, "api.url"); r == nil || r.How != graph.ReaderNamed || r.File != "src/load.ts" {
			t.Errorf("%s reader = %+v", f, r)
		}
	}
	if r := w13mReader(t, tab, "conf/prod.yaml", "api.url"); r != nil {
		t.Errorf("conf/prod.yaml is not under config/: %+v", r)
	}
	for _, f := range []string{"appsettings.Production.json", "appsettings.Development.json"} {
		if r := w13mReader(t, tab, f, "Services:A"); r == nil || r.File != "Svc/Settings.cs" {
			t.Errorf("%s reader = %+v", f, r)
		}
	}
}

// 4: a literal that spells a two-segment key reads it; the same key spelled only as the name of an environment
// read reads the environment; a one-segment key equal to a literal is no reader.
func TestW13m_KeyLiteralReadsAKeyButNotAnEnvironmentReadNorAShortKey(t *testing.T) {
	doc := "{\n  \"Services\": {\n    \"PatientsBaseUrl\": \"http://patients:8080\",\n    \"InsuranceBaseUrl\": \"http://insurance:8080\"\n  },\n  \"PortalApiUrl\": \"http://portal:80\"\n}\n"
	tab := w13uTab(t, map[string]string{
		"config/prod.json": doc,
		"src/a.ts":         "const a = cfg.get(\"Services:PatientsBaseUrl\");\nconst z = \"PortalApiUrl\";\n",
		"src/b.py":         "x = os.getenv(\"Services:InsuranceBaseUrl\")\n",
	})
	if r := w13mReader(t, tab, "config/prod.json", "Services:PatientsBaseUrl"); r == nil || r.How != graph.ReaderKey || r.File != "src/a.ts" || r.Line != 1 {
		t.Errorf("patients reader = %+v", r)
	}
	if r := w13mReader(t, tab, "config/prod.json", "Services:InsuranceBaseUrl"); r != nil {
		t.Errorf("a key spelled only as the name of an environment read has a reader: %+v", r)
	}
	if r := w13mReader(t, tab, "config/prod.json", "PortalApiUrl"); r != nil {
		t.Errorf("a one-segment key equal to a literal has a reader: %+v", r)
	}
	// the spellings normConfigKey makes equal
	tab = w13uTab(t, map[string]string{"config/prod.json": doc, "src/c.cs": "var u = c[\"services__patientsbaseurl\"];\n"})
	if r := w13mReader(t, tab, "config/prod.json", "Services:PatientsBaseUrl"); r == nil || r.How != graph.ReaderKey {
		t.Errorf("normalised key reader = %+v", r)
	}
	// the environment read by index and by member form
	tab = w13uTab(t, map[string]string{"config/prod.json": doc, "src/d.ts": "const a = process.env[\"Services:InsuranceBaseUrl\"];\n"})
	if r := w13mReader(t, tab, "config/prod.json", "Services:InsuranceBaseUrl"); r != nil {
		t.Errorf("an indexed environment read has a reader: %+v", r)
	}
}

// 5: the key inside a ${...} placeholder, with or without a default, of any length.
func TestW13m_PlaceholderHoldsTheKey(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/application.yml": "wren:\n  insurance:\n    base-url: http://insurance:8080\n  patients:\n    base-url: http://patients:8080\n  other:\n    base-url: http://other:8080\nendpoint: http://e-svc:1\nunused:\n  base-url: http://unused-svc:1\n",
		"src/A.java":             "class A {\n  @Value(\"${wren.insurance.base-url}\") String a;\n  @Value(\"${wren.patients.base-url:http://x-svc:1}\") String b;\n  @Value(\"${endpoint}\") String e;\n}\n",
	})
	for k, line := range map[string]int{"wren.insurance.base-url": 2, "wren.patients.base-url": 3, "endpoint": 4} {
		if r := w13mReader(t, tab, "config/application.yml", k); r == nil || r.How != graph.ReaderKey || r.File != "src/A.java" || r.Line != line {
			t.Errorf("%s reader = %+v, want key at src/A.java:%d", k, r, line)
		}
	}
	for _, k := range []string{"wren.other.base-url", "unused.base-url"} {
		if r := w13mReader(t, tab, "config/application.yml", k); r != nil {
			t.Errorf("%s reader = %+v", k, r)
		}
	}
}

// A ${name} the language itself fills in (a template string) is a variable of the code, never the key of a
// document: only a placeholder the language leaves as written holds a key.
func TestW13m_AVariableInATemplateStringIsNoPlaceholder(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.json": "{\n  \"gatewayPublicUrl\": \"https://api-svc.example\",\n  \"otherUrl\": \"http://other-svc:1\"\n}\n",
		"src/island.tsx":   "export async function load(gatewayPublicUrl: string) {\n  return fetch(`${gatewayPublicUrl}/gw/v1/invoices`);\n}\n",
		"src/A.java":       "class A {\n  @Value(\"${otherUrl}\") String b;\n}\n",
	})
	if r := w13mReader(t, tab, "config/prod.json", "gatewayPublicUrl"); r != nil {
		t.Errorf("a variable of a template string reads the document: %+v", r)
	}
	if r := w13mReader(t, tab, "config/prod.json", "otherUrl"); r == nil || r.How != graph.ReaderKey || r.File != "src/A.java" {
		t.Errorf("a placeholder the language leaves as written is no reader: %+v", r)
	}
}

// A file of a language no family lists is read with the fallback syntax: a variable with a sigil inside a path
// literal stands for a part of one segment, so the literal names every document it can stand for.
func TestW13m_ASigilVariableInAPathOfAFallbackFileNamesTheDocuments(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.json":    "{\n  \"upstreams\": {\"clinics\": \"http://clinics-svc:8082\"}\n}\n",
		"config/staging.json": "{\n  \"upstreams\": {\"clinics\": \"http://clinics-stg:8082\"}\n}\n",
		"lib/Gateway.pm":      "sub startup {\n  my $self = shift;\n  $self->plugin('JSONConfig' => { file => \"config/$env_name.json\" });\n}\n",
	})
	for _, f := range []string{"config/prod.json", "config/staging.json"} {
		if r := w13mReader(t, tab, f, "upstreams:clinics"); r == nil || r.How != graph.ReaderNamed || r.File != "lib/Gateway.pm" || r.Line != 3 {
			t.Errorf("%s reader = %+v, want named at lib/Gateway.pm:3", f, r)
		}
	}
	pl, ok := sigilPathLiteral("config/$env_name.json", []string{"$"}, readerSite{})
	if !ok || !pl.namesFile([]string{"config", "prod.json"}) || !pl.namesFile([]string{"app", "config", "dev.json"}) {
		t.Errorf("the literal does not name the documents of its directory (ok=%v)", ok)
	}
	if pl.namesFile([]string{"other", "prod.json"}) || pl.namesFile([]string{"config", "eu", "prod.json"}) || pl.namesFile([]string{"config", "prod.yaml"}) {
		t.Error("the literal names a document of another directory or type")
	}
	for _, v := range []string{"config/prod.json", "$dir/settings", "see $HOME for config.json", "http://$host/a.json"} {
		if _, ok := sigilPathLiteral(v, []string{"$"}, readerSite{}); ok {
			t.Errorf("%q is read as a path with a variable", v)
		}
	}
}

// 6: the scan hands the graph the environment reads (the lexicon's env_calls and env_roots) and reads the
// environment files beside the code as documents; an example file is not read, a deployment directory is part 2's.
func TestW13m_EnvReadsAndEnvFilesBesideTheCode(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.env":         "PATIENTS_BASE_URL=http://patients:8080\n",
		"config/staging.env":      "PATIENTS_BASE_URL=http://patients-stg:8080\n",
		"config/prod.example.env": "PATIENTS_BASE_URL=http://patients-ex:8080\n",
		"deploy/prod.env":         "PATIENTS_BASE_URL=http://patients-dep:8080\n",
		".env.production":         "PORTAL_URL=http://portal-svc:80\n",
		"src/env.ts":              "export const p = process.env.PATIENTS_BASE_URL;\nexport const q = process.env[\"Q_URL\"];\n",
		"src/main.go":             "package main\nvar a = os.Getenv(\"GO_URL\")\n",
		"src/lib.rs":              "let a = std::env::var(\"RS_URL\");\n",
		"src/svc.py":              "a = os.environ[\"PY_URL\"]\nb = os.environ.get(\"PY2_URL\", \"x\")\n",
		"src/App.cs":              "var a = Environment.GetEnvironmentVariable(\"CS_URL\");\n",
		"src/w.rb":                "a = ENV.fetch(\"RB_URL\", \"x\")\n",
		"src/not.ts":              "const a = config.NOT_AN_ENV;\nconst b = \"SOME_LITERAL\";\n",
	})
	got, spelled := map[string]string{}, map[string]string{}
	for _, r := range tab.EnvReads {
		if r.Spelled {
			spelled[r.Name] = fmt.Sprintf("%s:%d", r.File, r.Line)
			continue
		}
		got[r.Name] = fmt.Sprintf("%s:%d", r.File, r.Line)
	}
	want := map[string]string{"PATIENTS_BASE_URL": "src/env.ts:1", "Q_URL": "src/env.ts:2", "GO_URL": "src/main.go:2", "RS_URL": "src/lib.rs:1",
		"PY_URL": "src/svc.py:1", "PY2_URL": "src/svc.py:2", "CS_URL": "src/App.cs:1", "RB_URL": "src/w.rb:1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("env reads = %v\nwant       %v", got, want)
	}
	// a literal that is nothing but a name is a read of its own kind: spelled, never one the lexicon told
	if want := map[string]string{"SOME_LITERAL": "src/not.ts:2"}; !reflect.DeepEqual(spelled, want) {
		t.Errorf("spelled names = %v, want %v", spelled, want)
	}
	for _, f := range []string{"config/prod.env", "config/staging.env", ".env.production"} {
		if len(w13mEntries(tab, f)) == 0 {
			t.Errorf("%s is not read as a configuration document", f)
		}
	}
	if m := w13mEntries(tab, "config/prod.example.env"); len(m) != 0 {
		t.Errorf("an example file is read: %v", m)
	}
}

// A function that hands a parameter of its own to an environment read makes the literal in its calls an
// environment read; under a function that does not, the literal is a spelled name and nothing more.
func TestW13m_EnvReadThroughAWrapper(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.env": "PATIENTS_BASE_URL=http://patients:8080\n",
		"cfg/config.go": "package cfg\nfunc Load() {\n\ta := getEnv(\"PATIENTS_BASE_URL\", \"http://localhost:1\")\n\tb := plain(\"NOT_READ_URL\", \"x\")\n}\n" +
			"func getEnv(key, fallback string) string {\n\tif v := os.Getenv(key); v != \"\" {\n\t\treturn v\n\t}\n\treturn fallback\n}\n" +
			"func plain(key, fallback string) string { return fallback }\n",
		"cfg/cfg.py": "def env_or(name, d=None):\n    return os.environ.get(name, d)\n\nx = env_or(\"PY_WRAPPED\", \"v\")\n",
	})
	got := map[string]bool{}
	for _, r := range tab.EnvReads {
		if !r.Spelled {
			got[r.Name] = true
		}
	}
	for _, n := range []string{"PATIENTS_BASE_URL", "PY_WRAPPED"} {
		if !got[n] {
			t.Errorf("no environment read of %s through its wrapper: %v", n, tab.EnvReads)
		}
	}
	if got["NOT_READ_URL"] {
		t.Errorf("a function that reads nothing made an environment read the lexicon tells: %v", tab.EnvReads)
	}
}

// A string literal that is nothing but the name of a variable, of two or more words, is a read of the
// variable whatever takes it: a call with no parentheses, a method of what an environment call returns, a
// table of names. One word, a literal that holds more than the name, a literal with an interpolated part
// and a comment are not.
func TestW13m_AWholeNameInALiteralIsASpelledRead(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"lib/config.ml":   "let load () = {\n  fleet = env_or \"FLEET_SERVICE_URL\" \"http://tw-fleet:8086\";\n}\n",
		"src/Settings.hs": "load = do\n  clinics <- fromMaybe \"http://x:1\" <$> lookupEnv \"CLINICS_SERVICE_URL\"\n",
		"src/Grid.java":   "class Grid {\n  String u = System.getenv().getOrDefault(\"BW_OUTAGE_URL\", \"http://o:1\");\n}\n",
		"lib/http.rb":     "PEERS = {\n  patients: [\"PATIENTS_BASE_URL\", \"http://localhost:8081\"],\n}\n",
		"src/no.ts": "const a = \"PORT\";\nconst b = \"see GATEWAY_URL for the address\";\nconst c = `${p}_SERVICE_URL`;\n" +
			"// \"COMMENTED_OUT_URL\"\nconst d = \"_LEADING_URL\";\n",
	})
	got := map[string]string{}
	for _, r := range tab.EnvReads {
		if !r.Spelled {
			t.Errorf("%s is told by the lexicon: %+v", r.Name, r)
		}
		got[r.Name] = fmt.Sprintf("%s:%d", r.File, r.Line)
	}
	want := map[string]string{"FLEET_SERVICE_URL": "lib/config.ml:2", "CLINICS_SERVICE_URL": "src/Settings.hs:2",
		"BW_OUTAGE_URL": "src/Grid.java:2", "PATIENTS_BASE_URL": "lib/http.rb:2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spelled names = %v\nwant            %v", got, want)
	}
}

// A read the lexicon tells stands in place of the spelled name of the same file, wherever each is.
func TestW13m_AReadTheLexiconTellsReplacesTheSpelledName(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"src/a.go": "package a\nvar names = []string{\"ORDERS_BASE_URL\"}\nvar u = os.Getenv(\"ORDERS_BASE_URL\")\n",
		"src/b.go": "package a\nfunc Load() { x := getEnv(\"STOCK_BASE_URL\", \"\") }\nfunc getEnv(key, fb string) string { return os.Getenv(key) }\n",
	})
	got := map[string]string{}
	for _, r := range tab.EnvReads {
		got[r.Name] = fmt.Sprintf("%s:%d spelled=%v", r.File, r.Line, r.Spelled)
	}
	want := map[string]string{"ORDERS_BASE_URL": "src/a.go:3 spelled=false", "STOCK_BASE_URL": "src/b.go:2 spelled=false"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reads = %v\nwant    %v", got, want)
	}
}

// A bare host under a name that says it holds an address is an entry of the document like an address with
// a scheme: it gets the document's reader.
func TestW13m_ABareHostOfANamedDocumentGetsItsReader(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.env": "ORDERS_HOST=orders.prod.svc.cluster.local\nBILLING_GRPC_ADDR=billing.prod.svc.cluster.local:9086\n",
		"src/load.ts":     "dotenv.config({ path: \"config/prod.env\" });\n",
	})
	seen := map[string]string{}
	for _, e := range tab.EnvDocs {
		if e.File == "config/prod.env" && e.URL == "" && e.Reader != nil {
			seen[e.Key] = e.Reader.How + " " + e.Reader.File
		}
	}
	want := map[string]string{"ORDERS_HOST": "named src/load.ts", "BILLING_GRPC_ADDR": "named src/load.ts"}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("readers of the bare hosts = %v, want %v (entries %+v)", seen, want, tab.EnvDocs)
	}
}

// 7: a struct field called like a key of a dead document, with no literal, is no reader.
func TestW13m_FieldCalledLikeAKeyIsNoReader(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"config/prod.yaml": "Portal:\n  ApiUrl: http://portal:80\n",
		"src/cfg.go":       "package cfg\ntype Config struct {\n\tPortalApiUrl string\n\tApiUrl string\n}\nfunc u(c Config) string { return c.Portal.ApiUrl }\n",
	})
	if r := w13mReader(t, tab, "config/prod.yaml", "Portal.ApiUrl"); r != nil {
		t.Errorf("reader = %+v", r)
	}
}

// 9: the table is the same on every run.
func TestW13m_ReadersAreDeterministic(t *testing.T) {
	files := map[string]string{
		"config/prod.yaml": w13mYamlDoc, "config/dev.yaml": w13mYamlDoc, "config/prod.env": "A_URL=http://a-svc:1\n",
		"src/a.ts": "const a = \"config/prod.yaml\"; const b = process.env.A_URL; const c = \"wren.patients.base-url\";\n",
		"src/b.py": "x = \"config/prod.yaml\"\ny = os.getenv(\"A_URL\")\n",
	}
	a, b := w13uTab(t, files), w13uTab(t, files)
	ja, jb := w13uJSON(a.Entries)+w13uJSON(a.EnvReads), w13uJSON(b.Entries)+w13uJSON(b.EnvReads)
	if ja != jb {
		t.Errorf("two reads differ:\n%s\n%s", ja, jb)
	}
	if r := w13mReader(t, a, "config/prod.yaml", "wren.insurance.base-url"); r == nil || r.File != "src/a.ts" {
		t.Errorf("the first reader in file order must win: %+v", r)
	}
}
