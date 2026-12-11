package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

const fleetClientJava = `package com.larkspur.returndesk.client;

import org.springframework.web.client.RestClient;

@Component
public class FleetClient {

    private static final String VEHICLE = "/fleet/v1/vehicles/{vehicleId}";
    private static final String VEHICLE_STATUS = VEHICLE + "/status";

    private final RestClient restClient;

    public VehicleDto getVehicle(String vehicleId) {
        try {
            return restClient.get()
                    .uri(VEHICLE, vehicleId)
                    .retrieve()
                    .body(VehicleDto.class);
        } catch (RestClientException e) {
            throw new FleetUnavailableException("could not load vehicle " + vehicleId, e);
        }
    }

    public void updateStatus(String vehicleId, VehicleStatus status) {
        try {
            restClient.patch()
                    .uri(VEHICLE_STATUS, vehicleId)
                    .retrieve()
                    .toBodilessEntity();
        } catch (RestClientException e) {
            throw new FleetUnavailableException("could not update vehicle " + vehicleId, e);
        }
    }
}
`

const fleetApplicationYml = "spring:\n  application:\n    name: returns\n\nclients:\n  fleet-url: ${FLEET_URL:http://localhost:8081}\n"

func fleetConfigTable() *ConfigHosts {
	c := &ConfigHosts{}
	c.Add("FLEET_URL", "http://localhost:8081", "src/main/resources/application.yml")
	c.Add("clients.fleet-url", "http://localhost:8081", "src/main/resources/application.yml")
	return c
}

// edgeEvidenceLines gives, per file, the cited lines of an active edge's rows.
func edgeRows(t *testing.T, s *store.Store, edgeType string) map[string][]store.EvidenceRow {
	t.Helper()
	out := map[string][]store.EvidenceRow{}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: edgeType})
	for _, e := range edges {
		if !e.Active {
			continue
		}
		ev, _ := s.ListEvidenceByEdge(e.EdgeID)
		out[e.ToNodeKey] = append(out[e.ToNodeKey], ev...)
	}
	return out
}

// Root cause 1: the config key lives in application.yml, the caller file holds
// the path (spent through a constant). The caller row asserts text the caller
// holds, cites the call line, and the edge stays active.
func TestOutbound_ConfigKeyNotInCallerKeepsEdgeActive(t *testing.T) {
	code := "src/main/java/com/larkspur/returndesk/client/FleetClient.java"
	cfgFile := "src/main/resources/application.yml"
	writeTree(t, map[string]string{code: fleetClientJava, cfgFile: fleetApplicationYml})
	g, s, _ := resolveFiles(t, fleetConfigTable(), srcFacts{code, []Fact{
		{Kind: "http_call", From: "FleetClient", FromType: "provider", Target: "${FLEET_URL}/fleet/v1/vehicles/{vehicleId}", Method: "GET"},
		{Kind: "http_call", From: "FleetClient", FromType: "provider", Target: "${FLEET_URL}/fleet/v1/vehicles/{vehicleId}/status", Method: "PATCH"},
	}})
	ev := callServiceEvidence(t, g, s, "fleet", code, cfgFile)
	var callLines []int
	for _, e := range ev {
		if e.VerificationStatus == "rejected" || e.EvidenceStatus != "valid" {
			t.Errorf("row %s %s: %s/%s %s", e.FilePath, e.Assertion, e.EvidenceStatus, e.VerificationStatus, e.VerificationReason)
		}
		if e.FilePath == code {
			// the text the row asserts (the record's via names the key: it is no assertion)
			var as struct {
				Substring string `json:"substring"`
			}
			_ = json.Unmarshal([]byte(e.Assertion), &as)
			if strings.Contains(as.Substring, "FLEET_URL") {
				t.Errorf("caller row asserts the config key: %s", e.Assertion)
			}
			callLines = append(callLines, e.LineStart)
		}
	}
	// the GET call is on `restClient.get()` (line 15), the PATCH on line 26
	want := map[int]bool{15: true, 26: true}
	for _, l := range callLines {
		if !want[l] {
			t.Errorf("caller row cites line %d, want one of 15, 26", l)
		}
	}
	if len(callLines) < 2 {
		t.Errorf("caller rows = %v, want both calls", callLines)
	}
}

// Root cause 2: a loopback default is no service identity.
func TestOutbound_LoopbackDefaultIsNamedFromTheKey(t *testing.T) {
	code := "src/main/java/com/larkspur/returndesk/client/FleetClient.java"
	writeTree(t, map[string]string{code: fleetClientJava})
	_, s, _ := resolveFiles(t, fleetConfigTable(), srcFacts{code, []Fact{
		{Kind: "http_call", From: "FleetClient", FromType: "provider", Target: "${FLEET_URL}/fleet/v1/vehicles/{vehicleId}", Method: "GET"},
	}})
	wantOnly(t, "external systems", externalNames(t, s), "service:external_system:demo:fleet")
	for _, n := range []string{"localhost", "127.0.0.1"} {
		for _, k := range externalNames(t, s) {
			if strings.HasSuffix(k, ":"+n) {
				t.Errorf("a loopback host became a callee: %s", k)
			}
		}
	}
}

func TestCalleeNameFromConfigKey(t *testing.T) {
	for key, want := range map[string]string{
		"FLEET_URL": "fleet", "clients.fleet-url": "fleet", "Services:Fleet:Url": "fleet", "FleetServiceUrl": "fleet",
		"CRM_BASE_URL": "crm", "PRICING_API_URL": "pricing-api", "BILLING_HOST": "billing", "URL": "", "api.base-url": "api", "VITE_API_URL": "api", "NEXT_PUBLIC_CRM_URL": "crm",
		"partners.base_url": "partners",
	} {
		if got := calleeNameFromConfigKey(key); got != want {
			t.Errorf("calleeNameFromConfigKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for h, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "0.0.0.0": true, "::1": true, "host.docker.internal": true,
		"fleet.test": true, "crm.local": true, "api.example.com": true, "pricing-api": false, "api.larkspur.io": false, "10.0.0.5": false,
	} {
		if got := isLoopbackHost(h); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", h, got, want)
		}
	}
}

// Root cause 3: tests, fixtures, mocks, .env*, *.example and config files are
// not call sites; the same call in a source file is.
func TestOutbound_NonCallSiteFilesEmitNoCall(t *testing.T) {
	call := []Fact{{Kind: "http_call", From: "x", FromType: "provider", Target: "http://pricing-api:8080/prices/all", Method: "GET"}}
	endpointCall := []Fact{{Kind: "calls_endpoint", From: "x", FromType: "provider", Target: "/prices/all", Method: "GET"}}
	for _, p := range []string{
		"src/test/java/com/larkspur/client/FleetClientTest.java", "tests/test_quotes_client.py", "test/pricing.test.ts",
		"tests/Larkspur.Tests/PaymentsClientTests.cs", "src/__mocks__/pricing.ts", "fixtures/calls.ts", "src/main/FleetClientIT.java",
		".env.example", "svc/.env.development", "src/Larkspur.RefundDesk/appsettings.json", "docker-compose.yml", "tests/smoke.sh",
		"config/services.example", "svc/test_client.py",
	} {
		for name, facts := range map[string][]Fact{"http_call": call, "calls_endpoint": endpointCall} {
			_, s, res := resolveFiles(t, &ConfigHosts{}, srcFacts{p, facts})
			if n := len(activeEdgesOf(t, s, "CALLS_SERVICE")) + len(activeEdgesOf(t, s, "CALLS_ENDPOINT")); n != 0 {
				t.Errorf("%s in %s: %d call edges", name, p, n)
			}
			if len(externalNames(t, s)) != 0 || len(res.Unresolved) != 0 {
				t.Errorf("%s in %s: externals %v unresolved %v", name, p, externalNames(t, s), res.Unresolved)
			}
		}
	}
	_, s, _ := resolveFiles(t, &ConfigHosts{}, srcFacts{"src/client/pricing.ts", call})
	if len(activeEdgesOf(t, s, "CALLS_SERVICE")) != 1 {
		t.Errorf("the same call in a source file is lost")
	}
}

func TestIsNonCallSiteFile(t *testing.T) {
	for p, want := range map[string]bool{
		"src/client/pricing.ts": false, "src/main/java/a/FleetClient.java": false, "app/Services/PartnersGateway.php": false,
		"internal/client/dispatch.go": false, "lib/garage_client.rb": false, "src/Clients/IInvoicesApi.cs": false,
		"src/test/java/a/FleetClientTest.java": true, "internal/client/dispatch_test.go": true, "spec/garage_client_spec.rb": true,
		"tests/Larkspur.Tests/PaymentsClientTests.cs": true, ".env": true, "svc/.env.local": true, "a/appsettings.Development.json": true,
		"src/mocks/server.ts": true, "docs/api.md": true, "Dockerfile": true, "src/api/http.ts": false, "src/Contest.java": false,
	} {
		if got := isNonCallSiteFile(p); got != want {
			t.Errorf("isNonCallSiteFile(%q) = %v, want %v", p, got, want)
		}
	}
}

// Root cause 4: a relative path called through a client the file configures
// with a base address becomes a call to that base's host, at the call line.
func TestOutbound_RelativePathThroughConfiguredClient(t *testing.T) {
	type tc struct {
		name   string
		file   string
		src    string
		key    string // config key and its address
		addr   string
		cfgSrc string
		method string
		path   string
		host   string
		line   int // the call line
	}
	cases := []tc{
		{name: "axios instance", file: "src/api/users.ts", key: "VITE_API_URL", addr: "http://users-api:8080", cfgSrc: ".env",
			src:    "import axios from 'axios';\nconst http = axios.create({ baseURL: import.meta.env.VITE_API_URL });\nexport const getUser = (id: string) => http.get('/api/v1/users/' + id);\n",
			method: "GET", path: "/api/v1/users/{id}", host: "users-api", line: 3},
		{name: "fetch wrapper", file: "src/clients/pricing.ts", key: "pricingUrl", addr: "http://pricing-api:9000", cfgSrc: "src/config.ts",
			src:    "import { apiFetch } from './http';\nimport { cfg } from '../config';\nexport const getQuote = (id: string) =>\n  apiFetch(cfg.pricingUrl, `/v1/quotes/${id}`);\n",
			method: "GET", path: "/v1/quotes/{id}", host: "pricing-api", line: 4},
		{name: "requests session", file: "src/checkout/clients/quotes.py", key: "QUOTES_URL", addr: "http://quotes-svc:8000", cfgSrc: ".env",
			src:    "import os\nimport requests\n\nclass QuotesClient(requests.Session):\n    def __init__(self):\n        super().__init__()\n        self.base_url = os.environ[\"QUOTES_URL\"]\n\n    def create(self, body):\n        return self.post(self.base_url + \"/api/v1/quotes\", json=body)\n",
			method: "POST", path: "/api/v1/quotes", host: "quotes-svc", line: 10},
		{name: "httpx client", file: "src/compliance/crm.py", key: "CRM_URL", addr: "http://crm-api:8001", cfgSrc: ".env",
			src:    "import os\nimport httpx\n\n_client = httpx.Client(base_url=os.environ[\"CRM_URL\"])\n\ndef block(customer_id):\n    return _client.post(f\"/api/customers/{customer_id}/block/\")\n",
			method: "POST", path: "/api/customers/{customer_id}/block", host: "crm-api", line: 7},
		{name: "resty", file: "internal/client/geo.go", key: "GEO_URL", addr: "http://geo-svc:7000", cfgSrc: ".env",
			src:    "package client\n\nfunc New() *resty.Client {\n\treturn resty.New().SetBaseURL(os.Getenv(\"GEO_URL\"))\n}\n\nfunc (c *Geo) Lookup(id string) error {\n\t_, err := c.rc.R().Get(\"/v1/geo/\" + id)\n\treturn err\n}\n",
			method: "GET", path: "/v1/geo/{id}", host: "geo-svc", line: 8},
		{name: "guzzle", file: "app/Services/PartnersGateway.php", key: "PARTNERS_URL", addr: "http://partners-api:8080", cfgSrc: ".env",
			src:    "<?php\nclass PartnersGateway {\n  public function __construct() {\n    $this->http = new Client(['base_uri' => env('PARTNERS_URL')]);\n  }\n  public function standing($p) {\n    return $this->http->get(\"/api/partners/$p/standing\");\n  }\n}\n",
			method: "GET", path: "/api/partners/{p}/standing", host: "partners-api", line: 7},
		{name: "laravel Http facade", file: "app/Services/RepairBooking.php", key: "services.garage.url", addr: "http://garage-api:3000", cfgSrc: "config/services.php",
			src:    "<?php\nclass RepairBooking {\n  public function book($id) {\n    return Http::baseUrl(config('services.garage.url'))->post('/api/repairs/'.$id.'/book');\n  }\n}\n",
			method: "POST", path: "/api/repairs/{id}/book", host: "garage-api", line: 4},
		{name: "faraday", file: "lib/garage_client.rb", key: "GARAGE_URL", addr: "http://garage-api:3000", cfgSrc: ".env",
			src:    "require 'faraday'\nclass GarageClient\n  def conn\n    @conn ||= Faraday.new(url: ENV.fetch('GARAGE_URL'))\n  end\n\n  def summary(id)\n    conn.get(\"/api/v1/repairs/#{id}\")\n  end\nend\n",
			method: "GET", path: "/api/v1/repairs/{id}", host: "garage-api", line: 8},
		{name: "webclient", file: "src/main/kotlin/telemetry/TelemetryClient.kt", key: "telemetry.url", addr: "http://telemetry-svc:8080", cfgSrc: "src/main/resources/application.yml",
			src:    "class TelemetryClient(props: Props) {\n  private val client = WebClient.builder().baseUrl(props.telemetryUrl).build()\n\n  fun position(id: String) = client.get()\n    .uri { b -> b.path(\"/v1/positions/{id}\").build(id) }\n    .retrieve()\n}\n",
			method: "GET", path: "/v1/positions/{id}", host: "telemetry-svc", line: 5},
		{name: "go JoinPath", file: "internal/client/dispatch.go", key: "DISPATCH_URL", addr: "http://dispatch-svc:6000", cfgSrc: ".env",
			src:    "package client\n\nfunc (c *D) Send(id string) error {\n\tu, _ := url.JoinPath(os.Getenv(\"DISPATCH_URL\"), \"/v1/dispatch/\"+id)\n\t_, err := http.Get(u)\n\treturn err\n}\n",
			method: "GET", path: "/v1/dispatch/{id}", host: "dispatch-svc", line: 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{c.file: c.src}
			if c.file == "src/clients/pricing.ts" {
				// the wrapper the client calls; its sink takes the base and the path from the caller
				files["src/clients/http.ts"] = "export async function apiFetch(base: string, path: string) {\n  return fetch(`${base}${path}`);\n}\n"
			}
			all := map[string]string{c.cfgSrc: c.key + "=" + c.addr + "\n"}
			for p, b := range files {
				all[p] = b
			}
			writeTree(t, all)
			cfg := &ConfigHosts{Code: indexFiles(files)}
			cfg.Add(c.key, c.addr, c.cfgSrc)
			cfg.Add("telemetry.url", c.addr, c.cfgSrc)
			g, s, res := resolveFiles(t, cfg, srcFacts{c.file, []Fact{
				{Kind: "http_call", From: "Client", FromType: "provider", Target: c.path, Method: c.method},
			}})
			if len(res.Unresolved) != 0 {
				t.Fatalf("unresolved: %+v", res.Unresolved)
			}
			rows := edgeRows(t, s, "CALLS_SERVICE")
			want := "service:external_system:demo:" + c.host
			ev, ok := rows[want]
			if !ok {
				t.Fatalf("no active CALLS_SERVICE to %s: %v", want, activeEdgesOf(t, s, "CALLS_SERVICE"))
			}
			var codeLine int
			for _, e := range ev {
				if e.FilePath == c.file {
					codeLine = e.LineStart
				}
			}
			// the verifier re-checks rows when files are verified
			if _, err := g.VerifyFileEvidence(c.file, 1, "demo"); err != nil {
				t.Fatal(err)
			}
			ev2, _ := s.ListEvidenceByEdge(edgeIDTo(t, s, want))
			for _, e := range ev2 {
				if e.FilePath == c.file {
					codeLine = e.LineStart
					if e.VerificationStatus == "rejected" {
						t.Errorf("caller row rejected: %s (%s)", e.Assertion, e.VerificationReason)
					}
				}
			}
			if codeLine != c.line {
				t.Errorf("call line = %d, want %d", codeLine, c.line)
			}
		})
	}
}

func edgeIDTo(t *testing.T, s *store.Store, toKey string) int64 {
	t.Helper()
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	for _, e := range edges {
		if e.ToNodeKey == toKey {
			return e.EdgeID
		}
	}
	t.Fatalf("no edge to %s", toKey)
	return 0
}

// Root cause 5: a route-annotated method of a declarative client is a call at
// the annotation line; the target's base is the annotation's address or the
// registration's.
func TestOutbound_DeclarativeClientMethodsAreCalls(t *testing.T) {
	feign := "package a;\n\n@FeignClient(name = \"claims\", url = \"${clients.claims.url}\")\npublic interface ClaimsClient {\n\n    @GetMapping(\"/claims/api/claims/{claimId}/documents\")\n    List<Doc> documents(String claimId);\n}\n"
	exch := "@HttpExchange(\"/tariff/api/rates\")\npublic interface TariffApi {\n\n    @GetExchange(\"/{zone}\")\n    RateDto rate(String zone);\n}\n"
	retro := "interface BookingApi {\n\n    @GET(\"booking/reservations/{reservationId}\")\n    suspend fun reservation(id: String): ReservationDto\n}\n"
	refit := "using Refit;\n\npublic interface IInvoicesApi\n{\n    [Get(\"/billing/api/v1/invoices/{id}\")]\n    Task<InvoiceDto> Get(int id);\n}\n"
	writeTree(t, map[string]string{
		"src/ClaimsClient.java": feign, "src/TariffApi.java": exch, "src/BookingApi.kt": retro, "src/IInvoicesApi.cs": refit,
		"application.yml": "clients.claims.url: ${CLAIMS_URL:http://localhost:8091}\n",
	})
	cfg := &ConfigHosts{}
	cfg.Add("clients.claims.url", "http://localhost:8091", "application.yml")
	cfg.Add("clients.tariff-url", "http://tariff-svc:8080", "application.yml")
	cfg.Add("BOOKING_URL", "http://booking-svc:9000", "application.yml")
	cfg.Add("Services:Invoices", "http://invoices-svc:8081", "application.yml")
	cfg.AddClient(ClientBinding{Class: "TariffApi", Expr: "${clients.tariff-url}", File: "src/Config.java"})
	cfg.AddClient(ClientBinding{Class: "BookingApi", Key: "BOOKING_URL", File: "src/Clients.kt"})
	cfg.AddClient(ClientBinding{Class: "IInvoicesApi", Key: "Services:Invoices", File: "src/Program.cs"})
	cfg.AddDeclaredCall(DeclaredCall{File: "src/ClaimsClient.java", Line: 6, Class: "ClaimsClient", Style: "feign", Method: "GET",
		Path: "/claims/api/claims/{claimId}/documents", Base: "${clients.claims.url}", Text: `@GetMapping("/claims/api/claims/{claimId}/documents")`})
	cfg.AddDeclaredCall(DeclaredCall{File: "src/TariffApi.java", Line: 4, Class: "TariffApi", Style: "http_exchange", Method: "GET",
		Path: "/tariff/api/rates/{zone}", Text: `@GetExchange("/{zone}")`})
	cfg.AddDeclaredCall(DeclaredCall{File: "src/BookingApi.kt", Line: 3, Class: "BookingApi", Style: "retrofit", Method: "GET",
		Path: "booking/reservations/{reservationId}", Text: `@GET("booking/reservations/{reservationId}")`})
	cfg.AddDeclaredCall(DeclaredCall{File: "src/IInvoicesApi.cs", Line: 5, Class: "IInvoicesApi", Style: "refit", Method: "GET",
		Path: "/billing/api/v1/invoices/{id}", Text: `[Get("/billing/api/v1/invoices/{id}")]`})
	// the model said something else about each file: the file has facts
	var files []srcFacts
	for _, f := range []string{"src/ClaimsClient.java", "src/TariffApi.java", "src/BookingApi.kt", "src/IInvoicesApi.cs"} {
		files = append(files, srcFacts{f, []Fact{{Kind: "declares_service", To: "x"}}})
	}
	g, s, res := resolveFiles(t, cfg, files...)
	if len(res.Unresolved) != 0 {
		t.Fatalf("unresolved: %+v", res.Unresolved)
	}
	rows := edgeRows(t, s, "CALLS_SERVICE")
	for _, c := range []struct{ host, file string }{
		{"claims", "src/ClaimsClient.java"}, {"tariff-svc", "src/TariffApi.java"},
		{"booking-svc", "src/BookingApi.kt"}, {"invoices-svc", "src/IInvoicesApi.cs"},
	} {
		ev, ok := rows["service:external_system:demo:"+c.host]
		if !ok {
			t.Errorf("%s: no active CALLS_SERVICE to %s (have %v)", c.file, c.host, activeEdgesOf(t, s, "CALLS_SERVICE"))
			continue
		}
		if _, err := g.VerifyFileEvidence(c.file, 1, "demo"); err != nil {
			t.Fatal(err)
		}
		ev, _ = s.ListEvidenceByEdge(edgeIDTo(t, s, "service:external_system:demo:"+c.host))
		var code *store.EvidenceRow
		for i := range ev {
			if ev[i].FilePath == c.file {
				code = &ev[i]
			}
		}
		if code == nil || code.VerificationStatus == "rejected" || code.EvidenceStatus != "valid" {
			t.Errorf("%s: caller row = %+v", c.file, code)
		}
	}
	// the call line is the annotation line
	wantLine := map[string]int{"src/ClaimsClient.java": 6, "src/TariffApi.java": 4, "src/BookingApi.kt": 3, "src/IInvoicesApi.cs": 5}
	for _, host := range []string{"claims", "tariff-svc", "booking-svc", "invoices-svc"} {
		ev, _ := s.ListEvidenceByEdge(edgeIDTo(t, s, "service:external_system:demo:"+host))
		for _, e := range ev {
			if w, ok := wantLine[e.FilePath]; ok && e.LineStart != w {
				t.Errorf("%s cites line %d, want %d", e.FilePath, e.LineStart, w)
			}
		}
	}
	// no loopback callee
	for _, n := range externalNames(t, s) {
		if strings.HasSuffix(n, ":localhost") {
			t.Errorf("loopback callee %s", n)
		}
	}
}

// Root cause 6: gateway routes (Envoy, Traefik) are endpoints of any method on
// the route path and a call to the upstream, each with evidence the file holds.
func TestOutbound_GatewayRoutesEnvoyAndTraefik(t *testing.T) {
	envoy := "route:\n  - match: { prefix: \"/api/orders\" }\n    route: { cluster: orders_svc }\nclusters:\n  - socket_address: { address: orders, port_value: 8080 }\n"
	traefik := "services:\n  billing:\n    labels:\n      - \"traefik.http.routers.bill.rule=PathPrefix(`/api/bill`)\"\n"
	writeTree(t, map[string]string{"gw/envoy.yaml": envoy, "gw/compose.yml": traefik})
	cfg := &ConfigHosts{Routes: []GatewayRoute{
		{File: "gw/envoy.yaml", ID: "envoy route orders_svc", URI: "http://orders:8080", URIText: "orders", URILine: 5,
			Paths: []GatewayPath{{Pattern: "/api/orders", Line: 2}}},
		{File: "gw/compose.yml", ID: "traefik router bill", URI: "http://billing", URIText: "traefik.http.routers.bill.rule", URILine: 4,
			Paths: []GatewayPath{{Pattern: "/api/bill", Line: 4}}},
	}}
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"gw/envoy.yaml", []Fact{{Kind: "declares_service", To: "x"}}},
		srcFacts{"gw/compose.yml", []Fact{{Kind: "declares_service", To: "x"}}})
	exp := activeEdgesOf(t, s, "EXPOSES_ENDPOINT")
	for _, want := range []string{"contract:endpoint:demo:any:/api/orders", "contract:endpoint:demo:any:/api/bill"} {
		ok := false
		for _, e := range exp {
			ok = ok || strings.HasSuffix(e, want)
		}
		if !ok {
			t.Errorf("no ANY endpoint %s in %v", want, exp)
		}
	}
	for _, file := range []string{"gw/envoy.yaml", "gw/compose.yml"} {
		if _, err := g.VerifyFileEvidence(file, 1, "demo"); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"orders", "billing"} {
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
		found := false
		for _, e := range edges {
			if !strings.HasSuffix(e.ToNodeKey, ":"+host) {
				continue
			}
			found = true
			if !e.Active {
				t.Errorf("CALLS_SERVICE to %s inactive", host)
			}
			ev, _ := s.ListEvidenceByEdge(e.EdgeID)
			if len(ev) == 0 {
				t.Errorf("%s: no evidence", host)
			}
			for _, r := range ev {
				if r.VerificationStatus == "rejected" || r.EvidenceStatus != "valid" {
					t.Errorf("%s: row %s %s %s/%s", host, r.FilePath, r.Assertion, r.EvidenceStatus, r.VerificationStatus)
				}
			}
		}
		if !found {
			t.Errorf("no CALLS_SERVICE to %s: %v", host, activeEdgesOf(t, s, "CALLS_SERVICE"))
		}
	}
}

func TestOutbound_GatewayRouteWithoutUpstreamIsOnlyAnEndpoint(t *testing.T) {
	writeTree(t, map[string]string{"gw/nginx.conf": "location = /healthz {\n  return 200;\n}\n"})
	cfg := &ConfigHosts{Routes: []GatewayRoute{{File: "gw/nginx.conf", ID: "nginx location /healthz", Paths: []GatewayPath{{Pattern: "/healthz", Line: 1}}}}}
	_, s, res := resolveFiles(t, cfg, srcFacts{"gw/nginx.conf", []Fact{{Kind: "declares_service", To: "x"}}})
	if got := activeEdgesOf(t, s, "CALLS_SERVICE"); len(got) != 0 {
		t.Errorf("CALLS_SERVICE %v", got)
	}
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved %+v", res.Unresolved)
	}
	found := false
	for _, e := range activeEdgesOf(t, s, "EXPOSES_ENDPOINT") {
		found = found || strings.HasSuffix(e, "contract:endpoint:demo:any:/healthz")
	}
	if !found {
		t.Errorf("no ANY /healthz endpoint: %v", activeEdgesOf(t, s, "EXPOSES_ENDPOINT"))
	}
}
