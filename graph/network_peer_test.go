package graph

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func TestNetworkPeer(t *testing.T) {
	known := map[string]bool{"tom-api": true}
	symbols := map[string]bool{"TOM_API_URL": true}
	k := func(source string, rel, pkg []string) peerKnowledge {
		set := func(xs []string) map[string]bool {
			m := map[string]bool{}
			for _, x := range xs {
				m[x] = true
			}
			return m
		}
		return peerKnowledge{
			resolves:     func(n string) bool { return known[strings.ToLower(n)] },
			configSymbol: func(s string) bool { return symbols[s] },
			file:         peerFile{source: source, relImports: set(rel), pkgImports: set(pkg)},
		}
	}
	none := k("", nil, nil)
	genai := k("import { GoogleGenAI } from '@google/genai'\nconst ai = new GoogleGenAI({})\n", nil, []string{"GoogleGenAI", "@google/genai"})

	cases := []struct {
		kind, target string
		k            peerKnowledge
		want         bool
	}{
		// hosts and URLs
		{peerHTTPCall, "api.openai.com", none, true},
		{peerCallsService, "api.openai.com", none, true},
		{peerHTTPCall, "https://api.telnyx.com/v2/calls", none, true},
		{peerHTTPCall, "localhost:3000", none, true},
		{peerHTTPCall, "10.0.0.5:8080", none, true},
		{peerHTTPCall, "moj-serwis.fly.dev", none, true},
		{peerHTTPCall, "tom-api.internal/tom/status", none, true},
		{peerHTTPCall, "api.example.com/export/data.json", none, true},
		{peerHTTPCall, "http://notifications:3005/push", none, true},
		{peerHTTPCall, "notifications:3005/push", none, true},
		{peerHTTPCall, "grpc://pricing:50051/pricing.Quotes/Get", none, true},
		{peerHTTPCall, "api.openai.com", k("const r = await fetch('https://api.openai.com/v1/chat')\n", nil, nil), true},
		// names the graph or the configuration knows
		{peerCallsService, "tom-api", none, true},
		{peerHTTPCall, "tom-api", none, true},
		{peerHTTPCall, "tom-api/tom/status", none, true},
		{peerCallsService, "TOM_API_URL", none, true},
		{peerHTTPCall, "${TOM_API_URL}/tom/status", none, true},
		{peerHTTPCall, "${TOM_API_HOST}/tom/status", none, true}, // unknown symbol, names the known service
		// an address variable of a service named by more than one word
		{peerHTTPCall, "${NOTIFY_SVC_URL}/send", none, true},
		{peerHTTPCall, "process.env.PRICING_API_URL", none, true},
		// calls_service: class-shaped and hyphenated names the file does not own
		{peerCallsService, "ExternalPaymentGateway", none, true},
		{peerCallsService, "ExternalPaymentGateway", k("class Checkout { pay() { return this.gateway.charge() } }\n", nil, nil), true},
		{peerCallsService, "Stripe API", none, true},
		{peerCallsService, "pricing-api", none, true},
		{peerCallsService, "notify-svc", k("await call('notify-svc')\n", nil, nil), true},

		// functions and variables
		{peerHTTPCall, "fetchDraft", none, false},
		{peerHTTPCall, "fetchVoiceVersion", none, false},
		{peerCallsService, "fetchDraft", none, false},
		{peerCallsService, "updateState", none, false},
		{peerCallsService, "update_state", none, false},
		{peerHTTPCall, "auto-base", none, false},
		// member accesses
		{peerCallsService, "deps.fetchCallStatus", none, false},
		{peerHTTPCall, "deps.fetchCallStatus", none, false},
		{peerCallsService, "this.client", none, false},
		{peerCallsService, "config.baseUrl", none, false},
		{peerCallsService, "process.env.thing", none, false},
		{peerCallsService, "client.fetchStatus", none, false},
		{peerCallsService, "axios.get", k("const r = await axios.get(url)\n", nil, nil), false},
		// classes the file imports or defines
		{peerCallsService, "GoogleGenAI", genai, false},
		{peerCallsService, "GoogleGenAI", k("import {\n  Modality,\n  GoogleGenAI,\n} from '@google/genai'\n", nil, nil), false},
		{peerCallsService, "PaymentGateway", k("", []string{"PaymentGateway"}, nil), false},
		{peerCallsService, "PaymentGateway", k("export class PaymentGateway {}\n", nil, nil), false},
		{peerCallsService, "PaymentGateway", k("from gateways import PaymentGateway\n", nil, nil), false},
		{peerCallsService, "PaymentGateway", k("import com.acme.PaymentGateway;\n", nil, nil), false},
		{peerCallsService, "post-process", k("", []string{"post-process"}, nil), false},
		// env-like names nobody has a value for
		{peerCallsService, "QA_API_SH", none, false},
		{peerHTTPCall, "QA_API_SH", none, false},
		{peerHTTPCall, "${VOICE_BASE}/v1/health", none, false},
		// files
		{peerCallsService, "scenario.js", none, false},
		{peerCallsService, "post-process.js", none, false},
		{peerCallsService, "lib/run.js", none, false},
		{peerHTTPCall, "lib/run.js", none, false},
		{peerCallsService, "deploy.sh", none, false},
		{peerCallsService, "settings.yaml", none, false},
		{peerHTTPCall, "", none, false},

		// review round 1 — env-like names: an address variable, in an http_call only
		{peerHTTPCall, "ORDERS_URL", none, true},
		{peerHTTPCall, "${INVENTORY_URL}/items", none, true},
		{peerHTTPCall, "process.env.BILLING_HOST", none, true},
		{peerHTTPCall, "os.environ[\"BILLING_HOST\"]/invoices", none, true},
		{peerHTTPCall, "http://${ORDERS_HOST}:8080/orders", none, true},
		{peerHTTPCall, "${CATALOG_BASE_URL}/items", none, true},
		{peerCallsService, "MAX_RETRY_PORT", none, false},
		{peerCallsService, "ORDERS_URL", none, false},
		{peerHTTPCall, "MAX_RETRY_PORT", none, false},
		{peerHTTPCall, "DEFAULT_TIMEOUT_BASE", none, false},
		{peerHTTPCall, "QA_API_BASE", none, false},
		{peerHTTPCall, "${URL}/x", none, false},
		// dotted names without a scheme: a port or a known last label
		{peerHTTPCall, "api.stripe.com", none, true},
		{peerHTTPCall, "api.stripe.com", k("const host = api.stripe.com\n", nil, nil), true},
		{peerHTTPCall, "orders.internal/api", none, true},
		{peerHTTPCall, "cache.prod:6379/x", none, true},
		{peerCallsService, "db.query", none, false},
		{peerHTTPCall, "db.query", none, false},
		{peerHTTPCall, "res.data", none, false},
		{peerHTTPCall, "http.get", none, false},
		{peerCallsService, "orders.service", none, false},
		{peerCallsService, "redis.get", none, false},
		{peerCallsService, "axios.post", none, false},
		// schemes: only http, https, ws, wss, grpc, grpcs; the host must be a host
		{peerHTTPCall, "http://catalog-api:3000/x", none, true},
		{peerHTTPCall, "https://auto-base/api/graphql", none, true},
		{peerHTTPCall, "ws://localhost:8080/ws", none, true},
		{peerHTTPCall, "grpc://pricing.internal:9090", none, true},
		{peerHTTPCall, "https://files.acme.rs/x", none, true},
		{peerHTTPCall, "https://undefined/x", none, false},
		{peerHTTPCall, "http://fetchDraft/x", none, false},
		{peerHTTPCall, "https://deps.loadCall/x", none, false},
		{peerHTTPCall, "https://QA_API/x", none, false},
		{peerHTTPCall, "https://${host()}/x", none, false},
		{peerHTTPCall, "postgres://db:5432/app", none, false},
		{peerHTTPCall, "redis://cache:6379", none, false},
		{peerHTTPCall, "s3://bucket/key", none, false},
		{peerHTTPCall, "mailto:ops@acme.com", none, false},
		{peerHTTPCall, "file://localhost/etc", none, false},
		{peerHTTPCall, "node://fs", none, false},
		{peerHTTPCall, "data://x", none, false},
		{peerCallsService, "amqp://broker.internal:5672", none, false},
	}
	for _, c := range cases {
		got, why := networkPeer(c.kind, c.target, c.k)
		if got != c.want {
			t.Errorf("networkPeer(%s, %q) = %v (%s), want %v", c.kind, c.target, got, why, c.want)
		}
		if !got && why == "" {
			t.Errorf("networkPeer(%s, %q): a refusal with no reason", c.kind, c.target)
		}
	}
}

// externalsAndCalls lists the active external systems and the targets of the
// active CALLS_SERVICE edges.
func (e *blobEnv) externalsAndCalls(t *testing.T) (ext, calls []string) {
	t.Helper()
	for _, n := range e.activeOfType(t, "external_system") {
		ext = append(ext, n.Name)
	}
	edges, err := e.s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range edges {
		if ed.Active {
			calls = append(calls, ed.ToNodeKey)
		}
	}
	sort.Strings(ext)
	sort.Strings(calls)
	return ext, calls
}

// Each shape a model put in a call target that is not a host: no node, no
// arrow, one unresolved reference per fact.
func TestResolve_CallTargetThatIsNoNetworkPeer(t *testing.T) {
	cases := []struct {
		name, file, source, facts string
		unresolved                int
	}{
		{"function name in http_call", "src/run.ts",
			"async function fetchDraft() { return fetch(`${base}/draft`) }\nawait fetchDraft()\n",
			`[{"kind":"http_call","method":"GET","target":"fetchDraft"},{"kind":"http_call","method":"GET","target":"fetchVoiceVersion"}]`, 2},
		{"member of deps", "src/copilot.ts",
			"export async function run(deps: Deps) { await deps.loadCall(id); await deps.fetchCallStatus(id) }\n",
			`[{"kind":"calls_service","method":"loadCall","to":"deps.loadCall"},{"kind":"calls_service","method":"fetchCallStatus","to":"deps.fetchCallStatus"},{"kind":"calls_service","to":"this.client"},{"kind":"calls_service","to":"config.baseUrl"}]`, 4},
		{"class imported from a package", "src/live.ts",
			"import { GoogleGenAI } from '@google/genai'\nconst ai = new GoogleGenAI({ apiKey })\nawait ai.live.connect({})\n",
			`[{"kind":"import","to":"@google/genai","symbols":["GoogleGenAI"]},{"kind":"calls_service","method":"live.connect","to":"GoogleGenAI"}]`, 1},
		{"class defined in the file", "src/gateway.ts",
			"export class PaymentGateway { charge() {} }\nnew PaymentGateway().charge()\n",
			`[{"kind":"calls_service","method":"charge","to":"PaymentGateway"}]`, 1},
		{"symbol imported from a package", "src/pay.ts",
			"import { ledger } from '@acme/ledger'\nledger.post()\n",
			`[{"kind":"import","to":"@acme/ledger","symbols":["ledger"]},{"kind":"calls_service","to":"ledger"}]`, 1},
		{"env-like name with no value", "src/cookie.ts",
			"export const QA_API_SH = process.env.QA_API_SH ?? '/opt/qa.sh'\nexecFileSync(QA_API_SH, ['enter'])\n",
			`[{"kind":"calls_service","method":"execFileSync","to":"QA_API_SH"}]`, 1},
		{"bare word in http_call", "src/sub.ts",
			"const url = `${autoBase}/api/graphql`\nawait fetch(url)\n",
			`[{"kind":"http_call","method":"POST","target":"auto-base"}]`, 1},
		{"local file names", "src/scheduler.ts",
			"import { sweep } from './relay/audio-archive.js'\nimport { run } from './lib/run.js'\nsweep(); run()\n",
			`[{"kind":"import","to":"./relay/audio-archive.js","symbols":["sweep"]},{"kind":"calls_service","method":"sweep","to":"audio-archive.js"},{"kind":"calls_service","method":"run","to":"lib/run.js"}]`, 2},
		{"constant named like a port", "src/retry.ts",
			"export const MAX_RETRY_PORT = 3\nretry(MAX_RETRY_PORT)\n",
			`[{"kind":"calls_service","method":"retry","to":"MAX_RETRY_PORT"}]`, 1},
		{"member call in http_call", "src/repo.ts",
			"export class Repo { all() { return this.db.query('select 1') } }\n",
			`[{"kind":"http_call","method":"GET","target":"this.db.query"},{"kind":"http_call","method":"GET","target":"db.query"}]`, 2},
		{"address with a scheme that is not a call", "src/store.ts",
			"const pg = connect('postgres://db:5432/app')\nsend('mailto:ops@acme.com')\n",
			`[{"kind":"http_call","method":"GET","target":"postgres://db:5432/app"},{"kind":"http_call","method":"POST","target":"mailto:ops@acme.com"},{"kind":"http_call","method":"GET","target":"https://undefined/x"}]`, 3},
		{"absolute calls_endpoint with an expression for a host", "src/abs.ts",
			"await fetch(`https://${host()}/v1/x`)\n",
			`[{"kind":"calls_endpoint","method":"GET","target":"https://${host()}/v1/x"}]`, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newBlobEnv(t)
			blob := e.checkout(t, c.file, c.source)
			r := e.rev(t)
			e.read(t, r, c.file, blob, c.facts)
			res, err := e.g.ResolveExtractions("testapp", r)
			if err != nil {
				t.Fatal(err)
			}
			ext, calls := e.externalsAndCalls(t)
			if len(ext) != 0 {
				t.Errorf("external systems minted: %v", ext)
			}
			if len(calls) != 0 {
				t.Errorf("active CALLS_SERVICE edges: %v", calls)
			}
			n := 0
			for _, u := range res.Unresolved {
				if u.Kind == "calls_service" || u.Kind == "http_call" {
					n++
					if u.Reason == "" {
						t.Errorf("unresolved %q has no reason", u.Target)
					}
				}
			}
			if n != c.unresolved {
				t.Errorf("unresolved references = %d, want %d: %+v", n, c.unresolved, res.Unresolved)
			}
		})
	}
}

// The shapes that do name a peer keep their node and their arrow.
func TestResolve_CallTargetThatIsANetworkPeer(t *testing.T) {
	cases := []struct {
		name, file, source, facts string
		want                      []string
	}{
		{"hosts and URLs", "src/client.ts",
			"await fetch('https://api.telnyx.com/v2/calls')\nawait fetch(`https://api.openai.com/v1/chat`)\nawait fetch('http://10.0.0.5:8080/health')\nawait fetch('//moj-serwis.fly.dev/ping')\n",
			`[{"kind":"http_call","method":"POST","target":"https://api.telnyx.com/v2/calls"},{"kind":"calls_service","to":"api.openai.com"},{"kind":"http_call","method":"GET","target":"http://10.0.0.5:8080/health"},{"kind":"http_call","method":"GET","target":"moj-serwis.fly.dev/ping"}]`,
			[]string{"10.0.0.5", "api.openai.com", "api.telnyx.com", "moj-serwis.fly.dev"}},
		{"typed client the file does not own", "src/checkout.ts",
			"export class Checkout { constructor(private gw: ExternalPaymentGateway) {} pay() { return this.gw.charge() } }\n",
			`[{"kind":"calls_service","method":"charge","to":"ExternalPaymentGateway"}]`,
			[]string{"ExternalPaymentGateway"}},
		{"another repository's service by its name", "src/quotes.ts",
			"await rpc('pricing-api', 'quote')\nawait fetch(`${process.env.NOTIFY_SVC_URL}/send`)\n",
			`[{"kind":"calls_service","method":"quote","to":"pricing-api"},{"kind":"http_call","method":"POST","target":"${NOTIFY_SVC_URL}/send"}]`,
			[]string{"notify-svc", "pricing-api"}},
		{"websocket to a local port is named by its host", "src/ws.ts",
			"const sock = new WebSocket('ws://localhost:8080/ws')\n",
			`[{"kind":"http_call","method":"GET","target":"ws://localhost:8080/ws"}]`,
			[]string{"localhost"}},
		{"address variable with no value in the repository", "src/orders.ts",
			"await fetch(`${process.env.ORDERS_URL}/orders`)\n",
			`[{"kind":"http_call","method":"GET","target":"${ORDERS_URL}/orders"}]`,
			[]string{"orders"}},
		{"absolute calls_endpoint is a call to its host", "src/abs.ts",
			"await fetch('https://api.deepgram.com/v1/listen')\n",
			`[{"kind":"calls_endpoint","method":"POST","target":"https://api.deepgram.com/v1/listen"}]`,
			[]string{"api.deepgram.com"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newBlobEnv(t)
			blob := e.checkout(t, c.file, c.source)
			r := e.rev(t)
			e.read(t, r, c.file, blob, c.facts)
			e.resolve(t, r)
			ext, calls := e.externalsAndCalls(t)
			if strings.Join(ext, ",") != strings.Join(c.want, ",") {
				t.Errorf("external systems = %v, want %v", ext, c.want)
			}
			if len(calls) != len(c.want) {
				t.Errorf("active CALLS_SERVICE edges = %v, want one per system", calls)
			}
		})
	}
}

// A name the graph knows resolves whatever its shape; the config pass's host
// stands in for the symbol it has a value for.
func TestResolve_CallTargetKnownToTheGraph(t *testing.T) {
	e := newBlobEnv(t)
	if _, err := e.s.UpsertNode(store.NodeRow{
		NodeKey: "service:service:testapp:tom-api", Layer: "service", NodeType: "service",
		DomainKey: "testapp", Name: "tom-api", Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}",
	}); err != nil {
		t.Fatal(err)
	}
	e.g.SetConfigHosts("testapp", &ConfigHosts{Root: e.root, Entries: []ConfigEntry{
		{Key: "JERRY_API_URL", URL: "http://jerry-api.internal:3002", Host: "jerry-api.internal", File: ".env", Dir: "."},
	}})
	src := "await fetch(`${process.env.JERRY_API_URL}/jerry/status`)\nawait call('tom-api')\n"
	blob := e.checkout(t, "src/client.ts", src)
	r := e.rev(t)
	e.read(t, r, "src/client.ts", blob,
		`[{"kind":"calls_service","to":"tom-api"},{"kind":"http_call","method":"GET","target":"${JERRY_API_URL}/jerry/status"}]`)
	e.resolve(t, r)
	ext, calls := e.externalsAndCalls(t)
	if strings.Join(ext, ",") != "jerry-api.internal" {
		t.Errorf("external systems = %v, want the configured host", ext)
	}
	if len(calls) != 2 || calls[1] != "service:service:testapp:tom-api" {
		t.Errorf("active CALLS_SERVICE edges = %v", calls)
	}
}

// The gate and the name come from one reading of the target: what passes is
// named by its host, or by the stem of the one env variable that stands for it.
func TestNetworkPeer_NameOfWhatPasses(t *testing.T) {
	none := peerKnowledge{}
	cases := []struct {
		target string
		ok     bool
		name   string
	}{
		// every accepted way to read an env variable
		{"${BILLING_HOST}", true, "billing"},
		{"$BILLING_HOST", true, "billing"},
		{"process.env.BILLING_HOST", true, "billing"},
		{"process.env['BILLING_HOST']", true, "billing"},
		{`process.env["BILLING_HOST"]`, true, "billing"},
		{`os.environ["BILLING_HOST"]/invoices`, true, "billing"},
		{"os.environ['BILLING_HOST']", true, "billing"},
		{`os.environ.get("BILLING_HOST")`, true, "billing"},
		{`os.getenv("BILLING_HOST")/invoices`, true, "billing"},
		{`System.getenv("BILLING_HOST")`, true, "billing"},
		{`Environment.GetEnvironmentVariable("BILLING_HOST")`, true, "billing"},
		{`env("BILLING_HOST")`, true, "billing"},
		{"BILLING_HOST", true, "billing"},
		{"${process.env.BILLING_HOST}/invoices", true, "billing"},
		{"ORDERS_URL", true, "orders"},
		{"${ORDERS_URL}/items", true, "orders"},
		{"${ORDERS_URL}?page=1", true, "orders"},
		// one variable is the whole host, with a port or a port variable at most
		{"http://${ORDERS_HOST}:8080/orders", true, "orders"},
		{"http://${ORDERS_HOST}:${ORDERS_PORT}/x", true, "orders"},
		{"${ORDERS_URL}${PATH_X}", false, ""},
		{"https://${TENANT_URL}.acme.com/x", false, ""},
		{"${ORDERS_URL}-v2/x", false, ""},
		{"http://${ORDERS_HOST}:${ORDERS_PORT}${SUFFIX_URL}/x", false, ""},
		{"https://api-${REGION_HOST}/x", false, ""},
		// scheme, userinfo, query, fragment, IPv6, a method in front
		{"HTTPS://api.stripe.com/x", true, "api.stripe.com"},
		{"https://user:pass@api.acme.com", true, "api.acme.com"},
		{"https://user:pass@api.acme.com:8443/x", true, "api.acme.com"},
		{"http://api.acme.com?q=1", true, "api.acme.com"},
		{"http://api.acme.com#top", true, "api.acme.com"},
		{"api.acme.com?q=1", true, "api.acme.com"},
		{"http://[::1]:8080", true, "::1"},
		{"https://[2001:db8::1]/x", true, "2001:db8::1"},
		{"[::1]:8080", true, "::1"},
		{"GET https://api.acme.com/x", true, "api.acme.com"},
		{"post http://catalog-api:3000/x", true, "catalog-api"},
		{"ws://localhost:8080/ws", true, "localhost"},
		{"WSS://stream.acme.io/feed", true, "stream.acme.io"},
		{"http://notifications:3005/push", true, "notifications"},
	}
	for _, c := range cases {
		ok, why := networkPeer(peerHTTPCall, c.target, none)
		if ok != c.ok {
			t.Errorf("networkPeer(http_call, %q) = %v (%s), want %v", c.target, ok, why, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got := inferExternalSystemName(stripCallMethod(c.target)); got != c.name {
			t.Errorf("name of %q = %q, want %q", c.target, got, c.name)
		}
	}

	// name:something-that-is-no-port is not called a scheme.
	if ok, why := networkPeer(peerHTTPCall, "orders:latest", none); ok || strings.Contains(why, "scheme") {
		t.Errorf(`networkPeer("orders:latest") = %v (%s): want a refusal that does not call "orders" a scheme`, ok, why)
	}
	if ok, why := networkPeer(peerHTTPCall, "postgres://db:5432/app", none); ok || !strings.Contains(why, "scheme") {
		t.Errorf("postgres:// = %v (%s): want a refusal naming the scheme", ok, why)
	}

	for target, want := range map[string]string{
		"ws://localhost:8080/ws":                "/ws",
		"wss://stream.acme.io/feed?x=1":         "/feed",
		"grpcs://pricing.internal:9090/p.Q/Get": "/p.Q/Get",
		"HTTPS://api.stripe.com/v1/charges":     "/v1/charges",
		"http://api.acme.com?q=1":               "",
		"https://user:pass@api.acme.com/x#frag": "/x",
		"http://tom-api:3001/tom/status":        "/tom/status",
		"${TOM_API_URL}/tom/status":             "/tom/status",
	} {
		if got := extractPathFromURL(target); got != want {
			t.Errorf("extractPathFromURL(%q) = %q, want %q", target, got, want)
		}
	}
}

// Through the resolver: every env-read form of one address variable lands on
// one node named by the variable's stem; a template in host position mints nothing.
func TestResolve_EnvReadFormsNameOneNode(t *testing.T) {
	forms := []string{
		"${BILLING_HOST}/invoices", "$BILLING_HOST/invoices", "process.env.BILLING_HOST/invoices",
		"process.env['BILLING_HOST']/invoices", `os.environ[\"BILLING_HOST\"]/invoices`, `os.environ.get(\"BILLING_HOST\")/invoices`,
		`os.getenv(\"BILLING_HOST\")/invoices`, `System.getenv(\"BILLING_HOST\")/invoices`,
		`Environment.GetEnvironmentVariable(\"BILLING_HOST\")/invoices`, `env(\"BILLING_HOST\")/invoices`, "BILLING_HOST/invoices",
		"http://${BILLING_HOST}:8080/invoices", "http://${BILLING_HOST}:${BILLING_PORT}/invoices",
		"GET ${BILLING_HOST}/invoices",
	}
	for _, form := range forms {
		t.Run(form, func(t *testing.T) {
			e := newBlobEnv(t)
			blob := e.checkout(t, "src/billing.ts", "const host = BILLING_HOST\nawait fetch(host + '/invoices')\n")
			r := e.rev(t)
			e.read(t, r, "src/billing.ts", blob, `[{"kind":"http_call","method":"GET","target":"`+form+`"}]`)
			e.resolve(t, r)
			ext, calls := e.externalsAndCalls(t)
			if strings.Join(ext, ",") != "billing" || len(calls) != 1 {
				t.Errorf("external systems = %v, calls = %v; want one node named billing", ext, calls)
			}
		})
	}
	for _, form := range []string{"${ORDERS_URL}${PATH_X}", "https://${TENANT_URL}.acme.com/x", "${ORDERS_URL}-v2/x"} {
		t.Run(form, func(t *testing.T) {
			e := newBlobEnv(t)
			blob := e.checkout(t, "src/orders.ts", "await fetch(ORDERS_URL + TENANT_URL + '/x')\n")
			r := e.rev(t)
			e.read(t, r, "src/orders.ts", blob, `[{"kind":"http_call","method":"GET","target":"`+form+`"}]`)
			e.resolve(t, r)
			if ext, calls := e.externalsAndCalls(t); len(ext) != 0 || len(calls) != 0 {
				t.Errorf("external systems = %v, calls = %v; want none", ext, calls)
			}
		})
	}
}
