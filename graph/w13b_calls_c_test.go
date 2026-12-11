package graph

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

const w13ScalaSrc = "package com.marram.scada.clients\n\nimport com.marram.scada.ScadaSettings\nimport zio._\nimport zio.http._\n\nfinal class ScadaClients(client: Client, settings: ScadaSettings):\n  def submitLabSample(plantId: String, payload: String): ZIO[Any, Throwable, Response] =\n    ZIO.scoped {\n      val url = URL.decode(s\"${settings.waterQualityUrl}/api/v1/lab/samples\").toOption.get\n      client.request(Request.post(url, Body.fromString(payload)))\n    }\n\n  def reportPlantIncident(payload: String): ZIO[Any, Throwable, Response] =\n    ZIO.scoped {\n      val url = URL.decode(s\"${settings.outageDispatchUrl}/api/v1/incidents\").toOption.get\n      client.request(Request.post(url, Body.fromString(payload)))\n    }\n\n  def fetchPumpMetadata(pumpId: String): ZIO[Any, Throwable, Response] =\n    ZIO.scoped {\n      val url = URL.decode(s\"${settings.assetRegistryUrl}/api/v1/assets/pumps/$pumpId\").toOption.get\n      client.request(Request.get(url))\n    }\n\n  def pushHistorianPoint(payload: String): ZIO[Any, Throwable, Response] =\n    ZIO.scoped {\n      val url = URL.decode(\"https://historian.honeywell.example/api/points\").toOption.get\n      client.request(Request.post(url, Body.fromString(payload)))\n    }\n\nobject ScadaClients:\n  def layer(settings: ScadaSettings): ZLayer[Client, Nothing, ScadaClients] =\n    ZLayer.fromFunction((client: Client) => new ScadaClients(client, settings))\n"

const w13ScalaSettings = "package com.marram.scada\n\nfinal case class ScadaSettings(\n  port: Int,\n  apiPrefix: String,\n  natsUrl: String,\n  kafkaBrokers: String,\n  kafkaComplianceTopic: String,\n  waterQualityUrl: String,\n  outageDispatchUrl: String,\n  assetRegistryUrl: String\n)\n\nobject ScadaSettings:\n  def load(): ScadaSettings =\n    ScadaSettings(\n      port = sys.env.getOrElse(\"PORT\", \"8083\").toInt,\n      apiPrefix = sys.env.getOrElse(\"SCADA_API_PREFIX\", \"/api/v1\"),\n      natsUrl = sys.env.getOrElse(\"NATS_URL\", \"nats://localhost:4222\"),\n      kafkaBrokers = sys.env.getOrElse(\"KAFKA_BROKERS\", \"localhost:9092\"),\n      kafkaComplianceTopic = sys.env.getOrElse(\"KAFKA_COMPLIANCE_TOPIC\", \"marram.scada.compliance\"),\n      waterQualityUrl = sys.env.getOrElse(\"WATER_QUALITY_URL\", \"http://localhost:8085\"),\n      outageDispatchUrl = sys.env.getOrElse(\"OUTAGE_DISPATCH_URL\", \"http://localhost:8084\"),\n      assetRegistryUrl = sys.env.getOrElse(\"ASSET_REGISTRY_URL\", \"http://localhost:8087\")\n    )\n"

// w13cScada is the Scala repository of the fleet case: the client reads the
// address of another service through a member of its settings.
func w13cScada(t *testing.T) *ConfigHosts {
	t.Helper()
	cfg := w13Cfg(t, map[string]string{
		"src/ScadaClients.scala":  w13ScalaSrc,
		"src/ScadaSettings.scala": w13ScalaSettings,
		"config/base.conf":        "scada {\n  water-quality-url = \"http://localhost:8085\"\n}\n",
	})
	// the config table knows the key under the spelling the settings class uses
	cfg.Add("scada.water-quality-url", "http://localhost:8085", "config/base.conf")
	cfg.Add("waterQualityUrl", "http://localhost:8085", "src/ScadaSettings.scala")
	return cfg
}

// C1 (1): a member in host position inside an interpolated string is a name,
// never a host. Nothing binds it: no host, no port, no base path, one via item
// that carries the name the code writes, the reference addressed to that name.
func TestW13c_NameInHostPositionIsNeverAHost(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/ScadaClients.scala": w13ScalaSrc})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/ScadaClients.scala", []Fact{{Kind: "http_call", From: "ScadaClients", FromType: "module", Target: "${settings.waterQualityUrl}/api/v1/lab/samples", Method: "POST", Line: 11}}})
	key := w13RefNode(t, s, "POST", "/api/v1/lab/samples", "settings.waterQualityUrl")
	if got := w13RefMeta(t, s, key)["addressee"]; got != "settings.waterQualityUrl" {
		t.Errorf("the reference's addressee = %v, want the name", got)
	}
	rows := w13RowsTo(w13Rows(t, s), "CALLS_ENDPOINT", key)
	if len(rows) != 1 {
		t.Fatalf("rows on the reference = %+v", w13Rows(t, s))
	}
	const want = `{"code_path":"/api/v1/lab/samples","method":"POST","role":"call","v":1,"via":[{"callee":"water-quality","kind":"symbol","name":"settings.waterQualityUrl","part":"base"}]}`
	if got := mustJSON(rows[0].addr()); got != want {
		t.Errorf("record = %s\nwant     %s", got, want)
	}
}

// C1 (1b): the claim states the bare name, and the config table knows a key of
// that spelling (the settings class of the repository gives it a default). The
// name is read through the table like any other name it binds: no host made of
// the variable's letters (waterqualityurl), no external system named after it,
// no base path; the via item is the binding's key.
func TestW13c_BareNameTheTableBindsIsNotAHost(t *testing.T) {
	for _, target := range []string{"waterQualityUrl/api/v1/lab/samples", "${settings.waterQualityUrl}/api/v1/lab/samples"} {
		cfg := w13cScada(t)
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/ScadaClients.scala", []Fact{{Kind: "http_call", From: "ScadaClients", FromType: "module", Target: target, Method: "POST", Line: 11}}})
		rows := w13Rows(t, s)
		if len(rows) == 0 {
			t.Fatalf("%s: no call row", target)
		}
		for _, r := range rows {
			a := r.addr()
			w13WantKeys(t, a, "host", "port", "base_path", "host_pattern")
			via := w13Via(t, a)
			if len(via) != 1 || via[0]["name"] != "waterQualityUrl" || via[0]["kind"] != "config" || via[0]["callee"] != "water-quality" {
				t.Errorf("%s: %s %s: via = %v", target, r.edgeType, r.to, via)
			}
		}
		key := w13RefNode(t, s, "POST", "/api/v1/lab/samples", "waterQualityUrl")
		if got := w13RefMeta(t, s, key)["addressee"]; got != "waterQualityUrl" {
			t.Errorf("%s: addressee = %v", target, got)
		}
		if refs := w13ActiveRefs(t, s, "demo"); len(refs) != 1 {
			t.Errorf("%s: reference nodes = %v, want one", target, refs)
		}
		wantOnly(t, target+": external systems", externalNames(t, s), "service:external_system:demo:water-quality")
	}
}

// C1 (1c): the rule that decides a name from a host is one function, and the
// record builder uses it for whatever reached it: a target whose host text is a
// name (no scheme, a capital letter or an underscore) writes no host, however
// the target got there.
func TestW13c_HostIsNameRule(t *testing.T) {
	for _, c := range []struct {
		target string
		name   bool
	}{
		{"waterQualityUrl/api/x", true},
		{"settings.waterQualityUrl/api/x", true},
		{"water_quality_url/api/x", true},
		{"Billing/api/x", true},
		{"billing/api/x", false},
		{"billing:8080/api/x", false},
		{"orders.internal.acme.io/api/x", false},
		{"10.0.0.5:8080/api/x", false},
		{"http://Billing/api/x", false}, // the code writes a scheme: a literal host
		{"https://api.vendor.example/x", false},
		{"${BILLING_URL}/api/x", false}, // an env read is a name too, with its own branch
		{"/api/x", false},
	} {
		if got := hostIsName(c.target); got != c.name {
			t.Errorf("hostIsName(%q) = %v, want %v", c.target, got, c.name)
		}
	}
	// buildCallAddr: a name in host position gives no host whatever else it holds
	cfg := w13Cfg(t, map[string]string{"src/ScadaClients.scala": w13ScalaSrc})
	g, _ := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	a := g.buildCallAddr(callAddrIn{file: "src/ScadaClients.scala", line: 11, method: "post", stated: "waterQualityUrl/api/v1/lab/samples", target: "waterQualityUrl/api/v1/lab/samples"})
	if got, want := mustJSON(a.record()), `{"code_path":"/api/v1/lab/samples","method":"POST","role":"call","v":1,"via":[{"callee":"water-quality","kind":"symbol","name":"settings.waterQualityUrl","part":"base"}]}`; got != want {
		t.Errorf("record = %s\nwant     %s", got, want)
	}
}

// w13cShape lists what a resolve left of the call: the active nodes of the
// kinds a call makes (type and status), and the active edges (type, and the
// types of its ends), without any name.
func w13cShape(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo"})
	byKey := map[string]string{}
	for _, n := range nodes {
		kind := n.NodeType + "/" + n.Status
		byKey[n.NodeKey] = kind
		if n.NodeType == "external_system" || n.NodeType == "endpoint" {
			out = append(out, "node "+kind)
		}
	}
	for _, typ := range []string{"CALLS_SERVICE", "CALLS_ENDPOINT"} {
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: typ})
		for _, e := range edges {
			if e.Active {
				out = append(out, "edge "+typ+" "+byKey[e.FromNodeKey]+" -> "+byKey[e.ToNodeKey])
			}
		}
	}
	sort.Strings(out)
	return out
}

// C1 (2): the same call written through an environment variable nothing binds
// and through a symbol nothing binds ends in the same kinds of nodes and edges:
// an arrow to the external system the name's words stand for (the name says it
// holds an address), the reference, and the arrow to the reference. Only the
// name and its kind differ.
func TestW13c_EnvAndSymbolNothingBindsEndInTheSameShape(t *testing.T) {
	type res struct {
		shape []string
		via   string
		refs  []string
		ext   []string
	}
	run := func(src, target string) res {
		cfg := w13Cfg(t, map[string]string{"src/c.ts": src})
		_, s, _ := resolveFiles(t, cfg, srcFacts{"src/c.ts", []Fact{{Kind: "http_call", From: "Client", FromType: "provider", Target: target, Method: "POST", Line: 2}}})
		var via string
		for _, r := range w13Rows(t, s) {
			if r.addr() == nil {
				t.Errorf("%s %s: no record", r.edgeType, r.to)
				continue
			}
			w13WantKeys(t, r.addr(), "host", "port", "base_path")
			v := mustJSON(r.addr()["via"])
			if via != "" && via != v {
				t.Errorf("the rows of one call carry two records: %s / %s", via, v)
			}
			via = v
		}
		return res{w13cShape(t, s), via, w13ActiveRefs(t, s, "demo"), externalNames(t, s)}
	}
	env := run("export async function f() {\n  return fetch(`${WATER_QUALITY_URL}/api/v1/lab/samples`);\n}\n", "${WATER_QUALITY_URL}/api/v1/lab/samples")
	sym := run("export async function f(settings: any) {\n  return fetch(`${settings.waterQualityUrl}/api/v1/lab/samples`);\n}\n", "${settings.waterQualityUrl}/api/v1/lab/samples")
	if strings.Join(env.shape, "\n") != strings.Join(sym.shape, "\n") {
		t.Errorf("env:\n  %s\nsymbol:\n  %s", strings.Join(env.shape, "\n  "), strings.Join(sym.shape, "\n  "))
	}
	if len(env.shape) == 0 {
		t.Fatal("nothing was kept")
	}
	wantOnly(t, "env external systems", env.ext, "service:external_system:demo:water-quality")
	wantOnly(t, "symbol external systems", sym.ext, "service:external_system:demo:water-quality")
	if want := `[{"callee":"water-quality","kind":"env","name":"WATER_QUALITY_URL","part":"base","symbol":"WATER_QUALITY_URL"}]`; env.via != want {
		t.Errorf("env via = %s", env.via)
	}
	if want := `[{"callee":"water-quality","kind":"symbol","name":"settings.waterQualityUrl","part":"base"}]`; sym.via != want {
		t.Errorf("symbol via = %s", sym.via)
	}
	// a name that does not say it holds an address keeps the reference and no arrow, for both
	envB := run("export async function f() {\n  return fetch(`${WATER_QUALITY_BASE}/api/v1/lab/samples`);\n}\n", "${WATER_QUALITY_BASE}/api/v1/lab/samples")
	symB := run("export async function f(settings: any) {\n  return fetch(`${settings.waterQualityBase}/api/v1/lab/samples`);\n}\n", "${settings.waterQualityBase}/api/v1/lab/samples")
	if strings.Join(envB.shape, "\n") != strings.Join(symB.shape, "\n") || len(envB.ext) != 0 || len(symB.ext) != 0 {
		t.Errorf("not an address name: env %v %v / symbol %v %v", envB.shape, envB.ext, symB.shape, symB.ext)
	}
}

// C3 (9): the spellings the tests of the engine use keep the word they gave.
// Green before the change and after it.
func TestW13c_CalleeNameKeepsEverySpellingTheTestsUse(t *testing.T) {
	for key, want := range map[string]string{
		"FLEET_URL": "fleet", "clients.fleet-url": "fleet", "Services:Fleet:Url": "fleet", "FleetServiceUrl": "fleet",
		"CRM_BASE_URL": "crm", "PRICING_API_URL": "pricing-api", "BILLING_HOST": "billing", "URL": "", "api.base-url": "api",
		"VITE_API_URL": "api", "NEXT_PUBLIC_CRM_URL": "crm", "partners.base_url": "partners",
		"CLINICS_SERVICE_URL": "clinics", "clinicsServiceUrl": "clinics", "VITE_GATEWAY_URL": "gateway", "SLOTS_BASE": "slots",
		"SLOTS_URL": "slots", "BASE_URL": "", "baseUrl": "", "environment.clinicsServiceUrl": "clinics", "environment.baseUrl": "environment",
		"waterQualityUrl": "water-quality", "WATER_QUALITY_URL": "water-quality", "API_URL": "api", "ApiUrl": "api", "apiUrl": "api",
		"scadaApiUrl": "scada-api", "ScadaApiUrl": "scada-api", "ServiceURL": "", "HOSTNAME": "", "BaseURL": "", "FleetURL": "fleet",
		"FleetAPIBaseURL": "fleet-apibase", "PaymentsHOST": "payments", "ClinicsAPIHost": "clinics-apihost", "fooBARBase": "foo-barbase",
		"OutageDispatchURL": "outage-dispatch", "AssetRegistryURL": "asset-registry", "settings.outageDispatchUrl": "outage-dispatch",
		"URI": "", "HostURL": "",
	} {
		if got := calleeNameFromConfigKey(key); got != want {
			t.Errorf("calleeNameFromConfigKey(%q) = %q, want %q", key, got, want)
		}
	}
}

// C3 (9): an upper-case run that ends in a word that only says "address" is
// that word and what stands before it.
func TestW13c_CalleeNameSplitsAnUpperCaseRunAtItsAddressWord(t *testing.T) {
	for key, want := range map[string]string{
		"ScadaAPIURL": "scada-api", "BillingHTTPURL": "billing-http", "APIURL": "api", "settings.ScadaAPIURL": "scada-api",
		"c.cfg.ScadaAPIURL": "scada-api", "HTTPURL": "http", "ScadaAPIHOST": "scada-api", "ScadaAPIENDPOINT": "scada-api",
		"ScadaAPIBASEURL": "scada-api",
	} {
		if got := calleeNameFromConfigKey(key); got != want {
			t.Errorf("calleeNameFromConfigKey(%q) = %q, want %q", key, got, want)
		}
	}
	// APIURL says no more than API_URL does
	if a, b := calleeNameFromConfigKey("APIURL"), calleeNameFromConfigKey("API_URL"); a != b {
		t.Errorf("APIURL = %q, API_URL = %q", a, b)
	}
}

const w13cClientsPy = `import httpx
from wr_scheduling.settings import Settings

CLINICIANS_INTERNAL_URL = "http://wr-clinicians.wren.svc.cluster.local:8083"


class PatientsClient:
    def __init__(self, http: httpx.AsyncClient) -> None:
        self._http = http

    async def fetch_patient(self, patient_id: str) -> dict:
        resp = await self._http.get(f"/clinical/v1/patients/{patient_id}")
        resp.raise_for_status()
        return resp.json()


class CliniciansClient:
    def __init__(self, http: httpx.AsyncClient) -> None:
        self._http = http

    async def fetch_clinician(self, clinician_id: str) -> dict:
        resp = await self._http.get(f"/directory/v1/clinicians/{clinician_id}")
        resp.raise_for_status()
        return resp.json()


class NotificationsClient:
    def __init__(self, http: httpx.AsyncClient) -> None:
        self._http = http

    async def send_reminder(self, patient_id: str, message: str) -> dict:
        resp = await self._http.post(
            "/notify/v1/messages/send",
            json={"patientId": patient_id, "channel": "sms", "body": message},
        )
        resp.raise_for_status()
        return resp.json()


class ClientFactory:
    def __init__(self, cfg: Settings) -> None:
        self._cfg = cfg

    def patients(self) -> PatientsClient:
        return PatientsClient(httpx.AsyncClient(base_url=self._cfg.patients_base_url, timeout=5.0))

    def clinicians(self) -> CliniciansClient:
        return CliniciansClient(httpx.AsyncClient(base_url=CLINICIANS_INTERNAL_URL, timeout=5.0))

    def notifications(self) -> NotificationsClient:
        return NotificationsClient(httpx.AsyncClient(base_url=self._cfg.notifications_base_url, timeout=5.0))
`

func w13cClientsFacts() srcFacts {
	return srcFacts{"src/wr_scheduling/clients.py", []Fact{
		{Kind: "http_call", From: "PatientsClient", FromType: "provider", Target: "/clinical/v1/patients/{patient_id}", Method: "GET", Line: 12},
		{Kind: "http_call", From: "CliniciansClient", FromType: "provider", Target: "/directory/v1/clinicians/{clinician_id}", Method: "GET", Line: 22},
		{Kind: "http_call", From: "NotificationsClient", FromType: "provider", Target: "/notify/v1/messages/send", Method: "POST", Line: 32},
	}}
}

const w13cTriageKt = "package health.wren.notify.clients\n\nimport okhttp3.MediaType.Companion.toMediaType\nimport okhttp3.OkHttpClient\nimport okhttp3.Request\nimport okhttp3.RequestBody.Companion.toRequestBody\n\nclass TriageGraphqlClient(private val baseUrl: String) {\n    private val http = OkHttpClient()\n    private val jsonType = \"application/json; charset=utf-8\".toMediaType()\n\n    fun fetchTriageCase(caseId: String): String {\n        val payload = \"\"\"{\"query\":\"query GetCase(${'$'}id: ID!) { triageCase(id: ${'$'}id) { id severity patientId } }\",\"variables\":{\"id\":\"$caseId\"}}\"\"\"\n        val url = \"${baseUrl.trimEnd('/')}/api/triage/graphql\"\n        val req = Request.Builder().url(url).post(payload.toRequestBody(jsonType)).build()\n        http.newCall(req).execute().use { res ->\n            return res.body?.string() ?: \"{}\"\n        }\n    }\n}\n"

const w13cMainKt = "package health.wren.notify\n\nimport health.wren.notify.clients.PatientsLookup\nimport health.wren.notify.clients.TriageGraphqlClient\nimport health.wren.notify.clients.VendorDispatchers\nimport health.wren.notify.config.AppConfig\nimport health.wren.notify.messaging.BrokerConsumers\nimport health.wren.notify.routes.NotificationRoutes\nimport io.javalin.Javalin\n\nfun main() {\n    val cfg = AppConfig()\n    val patientsLookup = PatientsLookup(cfg.patientsBaseUrl)\n    val triageClient = TriageGraphqlClient(cfg.triageBaseUrl)\n    val dispatchers = VendorDispatchers(\"+15035550100\", System.getenv(\"SENDGRID_API_KEY\") ?: \"\")\n    val routes = NotificationRoutes(patientsLookup, dispatchers)\n    val consumers = BrokerConsumers(cfg, triageClient)\n    consumers.registerNatsListeners()\n\n    Javalin.create { config ->\n        config.router.contextPath = cfg.contextPath\n        config.router.apiBuilder {\n            routes.register()\n        }\n    }.start(cfg.port)\n}\n"

const w13cAppConfigKt = "package health.wren.notify.config\n\ndata class AppConfig(\n    val port: Int = System.getenv(\"PORT\")?.toIntOrNull() ?: 8088,\n    val contextPath: String = System.getenv(\"NOTIFY_CONTEXT_PATH\") ?: \"/notify\",\n    val patientsBaseUrl: String = System.getenv(\"PATIENTS_BASE_URL\") ?: \"http://localhost:8081\",\n    val triageBaseUrl: String = System.getenv(\"TRIAGE_BASE_URL\") ?: \"http://localhost:8089\",\n    val mongoUri: String = System.getenv(\"MONGODB_URI\") ?: \"mongodb://localhost:27017/wren_notifications\",\n    val rabbitHost: String = System.getenv(\"RABBITMQ_HOST\") ?: \"localhost\",\n    val rxFilledRoutingKey: String = System.getenv(\"RX_FILLED_ROUTING_KEY\") ?: \"wren.pharmacy.rx.filled\",\n    val kafkaBrokers: String = System.getenv(\"KAFKA_BROKERS\") ?: \"localhost:9092\",\n    val natsUrl: String = System.getenv(\"NATS_URL\") ?: \"nats://localhost:4222\",\n    val natsEscalationSubject: String = System.getenv(\"NATS_ESCALATION_SUBJECT\") ?: \"triage.escalation.high\",\n)\n"

const w13cContainerPhp = "<?php\n\ndeclare(strict_types=1);\n\nuse DI\\ContainerBuilder;\nuse GuzzleHttp\\Client;\nuse Wren\\Pharmacy\\Clients\\BillingGateway;\nuse Wren\\Pharmacy\\Clients\\PatientsGateway;\nuse Wren\\Pharmacy\\Clients\\SureScriptsClient;\nuse Wren\\Pharmacy\\Messaging\\RabbitWorker;\n\n$builder = new ContainerBuilder();\n$builder->addDefinitions([\n    PatientsGateway::class => function (): PatientsGateway {\n        $base = rtrim($_ENV['PATIENTS_BASE_URL'] ?? 'http://localhost:8081', '/');\n        return new PatientsGateway(new Client(['base_uri' => $base, 'timeout' => 5.0]));\n    },\n    BillingGateway::class => function (): BillingGateway {\n        $base = rtrim($_ENV['BILLING_BASE_URL'] ?? 'http://localhost:8086', '/');\n        return new BillingGateway(new Client(['base_uri' => $base, 'timeout' => 5.0]));\n    },\n    SureScriptsClient::class => fn(): SureScriptsClient => new SureScriptsClient(new Client(['timeout' => 10.0])),\n    RabbitWorker::class => fn(): RabbitWorker => new RabbitWorker(\n        $_ENV['RABBITMQ_HOST'] ?? 'localhost',\n        $_ENV['RX_FILLED_ROUTING_KEY'] ?? 'wren.pharmacy.rx.filled',\n    ),\n]);\n\nreturn $builder->build();\n"

const w13cPatientsPhp = "<?php\n\ndeclare(strict_types=1);\n\nnamespace Wren\\Pharmacy\\Clients;\n\nuse GuzzleHttp\\Client;\n\nclass PatientsGateway\n{\n    public function __construct(private readonly Client $http) {}\n\n    public function getPatient(string $patientId): array\n    {\n        $res = $this->http->get(\"/clinical/v1/patients/{$patientId}\");\n        return json_decode((string) $res->getBody(), true) ?? [];\n    }\n\n    public function getConsents(string $patientId): array\n    {\n        $res = $this->http->get(\"/clinical/v1/patients/{$patientId}/consents\");\n        return json_decode((string) $res->getBody(), true) ?? [];\n    }\n}\n"

const w13cBillingPhp = "<?php\n\ndeclare(strict_types=1);\n\nnamespace Wren\\Pharmacy\\Clients;\n\nuse GuzzleHttp\\Client;\n\nclass BillingGateway\n{\n    public function __construct(private readonly Client $http) {}\n\n    public function createClaim(string $patientId, string $rxId, int $amountCents): array\n    {\n        $res = $this->http->post('/api/v2/billing/claims', [\n            'json' => [\n                'patientId' => $patientId,\n                'referenceId' => $rxId,\n                'amountCents' => $amountCents,\n            ],\n        ]);\n        return json_decode((string) $res->getBody(), true) ?? [];\n    }\n}\n"

// w13cAt is the record of the call whose evidence row stands on file:line.
func w13cAt(t *testing.T, s *store.Store, file string, line int) map[string]any {
	t.Helper()
	for _, r := range w13Rows(t, s) {
		if r.file == file && r.line == line && r.addr() != nil {
			return r.addr()
		}
	}
	t.Fatalf("no call record at %s:%d in %v", file, line, w13Rows(t, s))
	return nil
}

func w13cViaNames(t *testing.T, a map[string]any) string {
	t.Helper()
	if _, ok := a["via"]; !ok {
		return ""
	}
	var names []string
	for _, v := range w13Via(t, a) {
		names = append(names, fmt.Sprint(v["name"])+"/"+fmt.Sprint(v["callee"]))
	}
	return strings.Join(names, ",")
}

const w13cTwoClientsPy = `import httpx

A_URL = "http://a.internal:8080"
a = httpx.Client(base_url=A_URL)
b = httpx.Client(base_url=settings.other_url)


def from_a():
    return a.get("/a")


def from_b():
    return b.get("/b")


def from_unknown(c):
    return c.get("/x")
`

func w13cTwoClientsFacts(file string) srcFacts {
	return srcFacts{file, []Fact{
		{Kind: "http_call", From: "from_a", FromType: "provider", Target: "/a", Method: "GET", Line: 9},
		{Kind: "http_call", From: "from_b", FromType: "provider", Target: "/b", Method: "GET", Line: 13},
		{Kind: "http_call", From: "from_unknown", FromType: "provider", Target: "/x", Method: "GET", Line: 17},
	}}
}

// C2a (3): a file with two clients, one built on a literal constant and one on
// a name that does not evaluate. A call on a receiver nothing follows is not
// given the constant's host: the file does not set exactly one base.
func TestW13c_FileWithTwoBasesGivesNoBaseToAnUnfollowedReceiver(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"src/two.py": w13cTwoClientsPy})
	_, s, _ := resolveFiles(t, cfg, w13cTwoClientsFacts("src/two.py"))
	// the receivers nothing follows (b's base does not evaluate, c is a parameter) carry no
	// host of the constant: no record carries it
	for _, r := range w13Rows(t, s) {
		if r.line != 9 {
			t.Errorf("line %d: a call on an unfollowed receiver was kept with %v", r.line, r.addr())
		}
	}
	if got := w13cAt(t, s, "src/two.py", 9); got["host"] != "a.internal" || got["port"] != "8080" {
		t.Errorf("the call on the client built on the constant lost its base: %v", got)
	}
}

// C2a (4): a file that writes exactly one base expression: an unfollowed
// receiver gets it, as before.
func TestW13c_FileWithOneBaseGivesItToAnUnfollowedReceiver(t *testing.T) {
	src := "import httpx\n\nA_URL = \"http://a.internal:8080\"\nclient = httpx.Client(base_url=A_URL)\n\n\ndef from_unknown(c):\n    return c.get(\"/x\")\n"
	cfg := w13Cfg(t, map[string]string{"src/one.py": src})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"src/one.py", []Fact{{Kind: "http_call", From: "from_unknown", FromType: "provider", Target: "/x", Method: "GET", Line: 8}}})
	got := w13cAt(t, s, "src/one.py", 8)
	if got["host"] != "a.internal" || got["port"] != "8080" {
		t.Errorf("record = %v, want the file's one base", got)
	}
}

// C2b (5): three classes receive an HTTP client through the constructor; a
// factory in the same file builds them with three different bases.
func TestW13c_ConstructorClientTakesTheBaseOfItsConstructionSite(t *testing.T) {
	const f = "src/wr_scheduling/clients.py"
	cfg := w13Cfg(t, map[string]string{f: w13cClientsPy})
	_, s, _ := resolveFiles(t, cfg, w13cClientsFacts())
	p := w13cAt(t, s, f, 12)
	w13WantKeys(t, p, "host", "port", "base_path")
	if got := w13cViaNames(t, p); got != "self._cfg.patients_base_url/patients" {
		t.Errorf("line 12 via = %q", got)
	}
	c := w13cAt(t, s, f, 22)
	if c["host"] != "wr-clinicians.wren.svc.cluster.local" || c["port"] != "8083" {
		t.Errorf("line 22 keeps the literal host and port: %v", c)
	}
	w13WantKeys(t, c, "via")
	n := w13cAt(t, s, f, 32)
	w13WantKeys(t, n, "host", "port", "base_path")
	if got := w13cViaNames(t, n); got != "self._cfg.notifications_base_url/notifications" {
		t.Errorf("line 32 via = %q", got)
	}
}

// C2b (6): the type and the site that builds it are two files joined by an
// import, and what the type receives is an address string.
func TestW13c_AddressStringParameterTakesTheNameOfTheConstructionSite(t *testing.T) {
	const cls = "src/main/kotlin/health/wren/notify/clients/TriageGraphqlClient.kt"
	cfg := w13Cfg(t, map[string]string{
		cls: w13cTriageKt,
		"src/main/kotlin/health/wren/notify/Main.kt":             w13cMainKt,
		"src/main/kotlin/health/wren/notify/config/AppConfig.kt": w13cAppConfigKt,
	})
	_, s, _ := resolveFiles(t, cfg, srcFacts{cls, []Fact{{Kind: "http_call", From: "TriageGraphqlClient", FromType: "provider", Target: "${baseUrl}/api/triage/graphql", Method: "POST", Line: 16}}})
	a := w13cAt(t, s, cls, 16)
	w13WantKeys(t, a, "host", "port", "base_path")
	vs := w13Via(t, a)
	if len(vs) != 1 || vs[0]["name"] != "cfg.triageBaseUrl" || vs[0]["callee"] != "triage" || vs[0]["symbol"] != "baseUrl" || vs[0]["kind"] != "symbol" {
		t.Errorf("via = %v, want cfg.triageBaseUrl (callee triage, symbol baseUrl)", vs)
	}
}

// C2b (6): a client built inline at the construction site, in another file.
func TestW13c_InlineClientAtTheConstructionSiteGivesItsBase(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{
		"config/container.php":            w13cContainerPhp,
		"src/Clients/PatientsGateway.php": w13cPatientsPhp,
		"src/Clients/BillingGateway.php":  w13cBillingPhp,
	})
	_, s, _ := resolveFiles(t, cfg,
		srcFacts{"src/Clients/PatientsGateway.php", []Fact{{Kind: "http_call", From: "PatientsGateway", FromType: "provider", Target: "/clinical/v1/patients/{patientId}", Method: "GET", Line: 15}}},
		srcFacts{"src/Clients/BillingGateway.php", []Fact{{Kind: "http_call", From: "BillingGateway", FromType: "provider", Target: "/api/v2/billing/claims", Method: "POST", Line: 15}}})
	for file, want := range map[string]string{
		"src/Clients/PatientsGateway.php": "PATIENTS_BASE_URL/patients",
		"src/Clients/BillingGateway.php":  "BILLING_BASE_URL/billing",
	} {
		a := w13cAt(t, s, file, 15)
		w13WantKeys(t, a, "host", "port", "base_path")
		if got := w13cViaNames(t, a); got != want {
			t.Errorf("%s via = %q, want %q", file, got, want)
		}
	}
}

const w13cOneClientPy = `class Reports:
    def __init__(self, http):
        self._http = http

    def pull(self):
        return self._http.get("/reports")
`

// C2b (7): two construction sites with different bases answer nothing; two
// with the same expression answer that base.
func TestW13c_SeveralConstructionSites(t *testing.T) {
	run := func(second string) map[string]any {
		site := "import httpx\nfrom reports import Reports\n\n\ndef one(cfg):\n    return Reports(httpx.Client(base_url=cfg.reports_url))\n\n\ndef two(cfg):\n    return Reports(httpx.Client(base_url=" + second + "))\n"
		cfg := w13Cfg(t, map[string]string{"reports.py": w13cOneClientPy, "wiring.py": site})
		_, s, _ := resolveFiles(t, cfg, srcFacts{"reports.py", []Fact{{Kind: "http_call", From: "Reports", FromType: "provider", Target: "/reports", Method: "GET", Line: 6}}})
		return w13cAt(t, s, "reports.py", 6)
	}
	differ := run("cfg.other_url")
	w13WantKeys(t, differ, "host", "port", "base_path", "via")
	same := run("cfg.reports_url")
	if got := w13cViaNames(t, same); got != "cfg.reports_url/reports" {
		t.Errorf("two sites with the same expression: via = %q", got)
	}
}

// C2b (8): the only construction site is in a test file: it does not count.
func TestW13c_ConstructionSiteInATestFileDoesNotCount(t *testing.T) {
	site := "import httpx\nfrom reports import Reports\n\n\ndef test_pull(cfg):\n    return Reports(httpx.Client(base_url=cfg.reports_url))\n"
	cfg := w13Cfg(t, map[string]string{"reports.py": w13cOneClientPy, "tests/test_reports.py": site})
	_, s, _ := resolveFiles(t, cfg, srcFacts{"reports.py", []Fact{{Kind: "http_call", From: "Reports", FromType: "provider", Target: "/reports", Method: "GET", Line: 6}}})
	w13WantKeys(t, w13cAt(t, s, "reports.py", 6), "host", "port", "base_path", "via")
}

const w13cOnboardingRb = "require \"faraday\"\nrequire \"json\"\nrequire_relative \"../clients/brackwater_http\"\n\nmodule Brackwater\n  module Services\n    class OnboardingService\n      EMAIL_ENDPOINT = \"https://notify.postmark-util.example/v1/email\"\n\n      def initialize(billing_url: ENV.fetch(\"BW_BILLING_URL\", \"http://bw-billing-core:5001\"))\n        @billing_url = billing_url\n      end\n\n      def open_initial_statement(account_id, email)\n        invoice = Brackwater::Clients::BrackwaterHttp.call(\n          @billing_url,\n          :post,\n          \"/billing/api/v1/invoices\",\n          body: { account_id: account_id, cycle: \"initial\" }\n        )\n        Faraday.post(\n          EMAIL_ENDPOINT,\n          JSON.generate({ to: email, template: \"welcome_statement\", invoice_id: invoice[\"id\"] }),\n          \"Content-Type\" => \"application/json\"\n        )\n        invoice\n      end\n    end\n  end\nend\n"

// C4 (10): the receiver word of `Faraday.post(EMAIL_ENDPOINT, ..)` is a row of
// the lexicon's client words, so the call site is the line that sends (21), and
// the evidence row of the model's fact, which names the constant (line 8),
// stands there.
func TestW13c_FaradayCallStandsOnTheSendingLine(t *testing.T) {
	const f = "lib/services/onboarding_service.rb"
	cfg := w13Cfg(t, map[string]string{f: w13cOnboardingRb})
	_, s, _ := resolveFiles(t, cfg, srcFacts{f, []Fact{{Kind: "http_call", From: "OnboardingService", FromType: "provider", Target: "https://notify.postmark-util.example/v1/email", Method: "POST", Line: 8}}})
	rows := w13Rows(t, s)
	if len(rows) == 0 {
		t.Fatal("no call row")
	}
	for _, r := range rows {
		if r.file != f || r.line != 21 {
			t.Errorf("%s %s: row stands on %s:%d, want %s:21", r.edgeType, r.to, r.file, r.line, f)
		}
	}
}

// C2b (5b): the model states one of the three calls only; the other two are
// requests of the code on a client whose base is a name, and the site is added
// with that name, as it was added with the constant's host before.
func TestW13c_SiteOnAClientWithANamedBaseIsAddedWithTheName(t *testing.T) {
	const f = "src/wr_scheduling/clients.py"
	cfg := w13Cfg(t, map[string]string{f: w13cClientsPy})
	_, s, _ := resolveFiles(t, cfg, srcFacts{f, []Fact{
		{Kind: "http_call", From: "CliniciansClient", FromType: "provider", Target: "/directory/v1/clinicians/{clinician_id}", Method: "GET", Line: 22},
	}})
	if got := w13cViaNames(t, w13cAt(t, s, f, 12)); got != "self._cfg.patients_base_url/patients" {
		t.Errorf("line 12 via = %q", got)
	}
	if got := w13cViaNames(t, w13cAt(t, s, f, 32)); got != "self._cfg.notifications_base_url/notifications" {
		t.Errorf("line 32 via = %q", got)
	}
	if c := w13cAt(t, s, f, 22); c["host"] != "wr-clinicians.wren.svc.cluster.local" {
		t.Errorf("line 22 = %v", c)
	}
}

// C4 (10b): the call that sits beside the Faraday request is no Faraday request:
// its claim (an imported client's call; its result is read in the request's body) stays on its own
// line, not moved onto the request that was found.
func TestW13c_ClaimOfAnotherCallIsNotMovedToTheFaradayRequest(t *testing.T) {
	const f = "lib/services/onboarding_service.rb"
	cfg := w13Cfg(t, map[string]string{f: w13cOnboardingRb})
	_, s, _ := resolveFiles(t, cfg, srcFacts{f, []Fact{
		{Kind: "http_call", From: "OnboardingService", FromType: "provider", Target: "BW_BILLING_URL/billing/api/v1/invoices", Method: "POST", Line: 15},
		{Kind: "http_call", From: "OnboardingService", FromType: "provider", Target: "https://notify.postmark-util.example/v1/email", Method: "POST", Line: 8},
	}})
	for _, r := range w13Rows(t, s) {
		wantLine := 21
		if strings.Contains(r.to, "billing") {
			wantLine = 18
		}
		if r.line != wantLine {
			t.Errorf("%s %s stands on line %d, want %d", r.edgeType, r.to, r.line, wantLine)
		}
	}
	if len(w13Rows(t, s)) < 3 {
		t.Errorf("rows = %v", w13Rows(t, s))
	}
}
