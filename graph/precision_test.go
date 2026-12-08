package graph

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// endpointNames lists the display names of the active endpoint nodes.
func endpointNames(t *testing.T, s *store.Store) []string {
	t.Helper()
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo", NodeType: "endpoint"})
	var out []string
	for _, n := range nodes {
		if n.Status != "deleted" && n.Status != "stale" {
			out = append(out, n.Name)
		}
	}
	sort.Strings(out)
	return out
}

func channelNames(t *testing.T, s *store.Store) []string {
	t.Helper()
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo"})
	var out []string
	for _, n := range nodes {
		if (n.NodeType == "topic" || n.NodeType == "queue") && n.Status != "deleted" {
			out = append(out, n.Name)
		}
	}
	sort.Strings(out)
	return out
}

func has(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func ep(method, target string) Fact {
	return Fact{Kind: "endpoint", From: "Ctl", FromType: "controller", Method: method, Target: target, Line: 1}
}

// Item 1: a test, fixture or mock file serves no endpoint.
func TestPrecision_TestFilesServeNoEndpoint(t *testing.T) {
	cases := []struct {
		file, method, path string
	}{
		{"src/test/java/com/larkspur/fleet/controller/VehiclesControllerTest.java", "PATCH", "/fleet/v1/vehicles/veh-1001/status"},
		{"tests/Larkspur.Payments.Tests/PaymentsApiTests.cs", "GET", "/api/payments/pay_1001"},
		{"src/test/java/com/larkspur/telemetry/resource/TripsResourceTest.java", "GET", "/telemetry/api/trips/trip-501"},
		{"tests/test_quotes_api.py", "GET", "/api/v1/quotes/q_missing"},
		{"internal/server/echo_test.go", "GET", "/yard/slots/bay-a01"},
		{"test/client.nock.test.ts", "GET", "/api/routes/r-1"},
		{"test/parcels.controller.spec.ts", "GET", "/api/v2/parcels/pcl_9001"},
		{"src/main/fixtures/routes.ts", "GET", "/fixture-only"},
		{"app/mocks/server.ts", "GET", "/mock-only"},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			real := "src/main/app/Real.ts"
			writeTree(t, map[string]string{c.file: "x\n", real: "app.get('/real', handler)\n"})
			g, s, _ := resolveFiles(t, nil,
				srcFacts{c.file, []Fact{ep(c.method, c.path)}},
				srcFacts{real, []Fact{ep("GET", "/real")}})
			got := endpointNames(t, s)
			if has(got, c.method+" "+validate.CanonicalRoutePath(c.path)) {
				t.Fatalf("%s kept the test's endpoint: %v", c.file, got)
			}
			if !has(got, "GET /real") {
				t.Fatalf("the real endpoint is gone: %v", got)
			}
			if !strings.Contains(strings.Join(g.PrecisionDrops(), "\n"), c.file) {
				t.Fatalf("the drop has no reason in the log: %v", g.PrecisionDrops())
			}
		})
	}
}

// Item 2: a declarative / generated client holds calls, not endpoints.
func TestPrecision_ClientFilesServeNoEndpoint(t *testing.T) {
	cfg := &ConfigHosts{}
	cfg.AddDeclaredCall(DeclaredCall{File: "src/main/java/est/TariffApi.java", Line: 8, Class: "TariffApi", Style: "http_exchange", Method: "GET", Path: "/tariff/api/rates/{zone}", Text: `@GetExchange("/{zone}")`})
	cfg.AddDeclaredCall(DeclaredCall{File: "src/Refund/IInvoicesApi.cs", Line: 6, Class: "IInvoicesApi", Style: "refit", Method: "GET", Path: "/billing/api/v1/invoices/{id}", Text: `[Get("/billing/api/v1/invoices/{id}")]`})
	cfg.ClientSpecs = []ClientSpec{{File: "openapi/portal-trips.yaml", Generator: "typescript-fetch", By: "openapitools.json", Line: 7, Text: `"inputSpec": "#{cwd}/openapi/portal-trips.yaml"`}}
	writeTree(t, map[string]string{
		"src/main/java/est/TariffApi.java": "x\n", "src/Refund/IInvoicesApi.cs": "x\n", "openapi/portal-trips.yaml": "x\n", "src/app.ts": "router.get('/trips/:tripId/summary', handler)\n",
	})
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"src/main/java/est/TariffApi.java", []Fact{ep("GET", "/tariff/api/rates/:zone"), ep("POST", "/tariff/api/rates")}},
		srcFacts{"src/Refund/IInvoicesApi.cs", []Fact{ep("GET", "/billing/api/v1/invoices/:id")}},
		srcFacts{"openapi/portal-trips.yaml", []Fact{ep("GET", "/portal/api/trips/{tripId}"), ep("POST", "/portal/api/trips")}},
		srcFacts{"src/app.ts", []Fact{ep("GET", "/trips/:tripId/summary")}})
	got := endpointNames(t, s)
	if len(got) != 1 || got[0] != "GET /trips/:tripId/summary" {
		t.Fatalf("only the server's endpoint stays, got %v\n%v", got, g.PrecisionDrops())
	}
	for _, want := range []string{"http_exchange", "refit", "client generator"} {
		if !strings.Contains(strings.Join(g.PrecisionDrops(), "\n"), want) {
			t.Errorf("no reason mentions %q: %v", want, g.PrecisionDrops())
		}
	}
}

// A spec no client generator reads, and a server's spec, stay endpoints.
func TestPrecision_OwnOpenAPIStaysEndpoints(t *testing.T) {
	writeTree(t, map[string]string{"api/openapi.yaml": "x\n"})
	_, s, _ := resolveFiles(t, &ConfigHosts{}, srcFacts{"api/openapi.yaml", []Fact{ep("GET", "/policies/{policyId}")}})
	if got := endpointNames(t, s); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

const tyreController = `package com.larkspur.tyres.web

@RestController
@RequestMapping(ApiPaths.BASE)
class TyreController(private val tyres: TyreService) {

    @GetMapping(ApiPaths.BY_ID)
    fun get(@PathVariable("tyreId") tyreId: String): Tyre = tyres.find(tyreId)

    @PostMapping
    fun register(@RequestBody request: RegisterTyreRequest): Tyre = tyres.register(request)
}
`

// Item 3: a constant written in a path is resolved; one nothing defines drops the fact.
func TestPrecision_ConstantsInPaths(t *testing.T) {
	cfg := &ConfigHosts{StringConsts: []StringConst{
		{Name: "BASE", Class: "ApiPaths", Value: "/api/tyres", File: "src/ApiPaths.kt", Line: 4, Text: `const val BASE = "/api/tyres"`},
		{Name: "BY_ID", Class: "ApiPaths", Value: "/{tyreId}", File: "src/ApiPaths.kt", Line: 5, Text: `const val BY_ID = "/{tyreId}"`},
	}}
	file := "src/TyreController.kt"
	writeTree(t, map[string]string{file: tyreController, "src/ApiPaths.kt": "object ApiPaths {\n}\n"})
	g, s, _ := resolveFiles(t, cfg, srcFacts{file, []Fact{
		{Kind: "endpoint", From: "TyreController", FromType: "controller", Method: "GET", Target: "/ApiPaths.BY_ID", Line: 7},
		{Kind: "endpoint", From: "TyreController", FromType: "controller", Method: "POST", Target: "/ApiPaths.BASE", Line: 4},
		{Kind: "endpoint", From: "TyreController", FromType: "controller", Method: "GET", Target: "/ApiPaths.MISSING", Line: 7},
	}})
	got := endpointNames(t, s)
	want := []string{"GET /api/tyres/:tyreId", "POST /api/tyres"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v\n%v", got, want, g.PrecisionDrops())
	}
	// the line that writes the constant vouches for the path; so does the constant's declaration
	files := map[string]bool{}
	for _, rows := range edgeRows(t, s, "EXPOSES_ENDPOINT") {
		for _, r := range rows {
			files[r.FilePath] = true
		}
	}
	if !files[file] || !files["src/ApiPaths.kt"] {
		t.Fatalf("evidence from %v, want the controller and the constants file", files)
	}
	// ...and the files bear it out when they are verified
	for _, f := range []string{file, "src/ApiPaths.kt"} {
		if _, err := g.VerifyFileEvidence(f, 1, "demo"); err != nil {
			t.Fatal(err)
		}
	}
	active := 0
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	for _, e := range edges {
		if e.Active {
			active++
		}
	}
	if active != 2 {
		t.Fatalf("%d active endpoint edges after verification, want 2", active)
	}
	if !strings.Contains(strings.Join(g.PrecisionDrops(), "\n"), "ApiPaths.MISSING") {
		t.Errorf("the unresolvable constant has no logged reason: %v", g.PrecisionDrops())
	}
}

func TestPrecision_ConstSegmentShape(t *testing.T) {
	for seg, want := range map[string]bool{
		"ApiPaths.BY_ID": true, "Routes.USERS": true, "BASE_PATH": true, "Paths.Inner.ID": true,
		"swagger.json": false, "v1.0": false, "Index.html": false, "users": false, "API": false, "{id}": false,
	} {
		if isConstSegment(seg) != want {
			t.Errorf("isConstSegment(%q) = %v", seg, !want)
		}
	}
}

// Item 4: broken and placeholder paths; converter syntaxes are one spelling.
func TestPrecision_BrokenAndPlaceholderPaths(t *testing.T) {
	handler := "package sensors\n\nfunc (h *H) GetSensor(w http.ResponseWriter, r *http.Request) {\n\tsensorID := r.PathValue(\"sensorID\")\n}\n"
	mux := "inner.HandleFunc(\"GET /sensors/{sensorID}\", h.GetSensor)\n"
	files := map[string]string{
		"internal/sensors/handler.go": handler, "internal/server/mux.go": mux,
		"services/d/handler.go": "mux.HandleFunc(\"GET /jobs/{jobID}\", s.getJob)\n",
		"docs/routes.py":        "@docs_bp.get(\"/<doc_id>\")\ndef get_document(doc_id): pass\n",
	}
	writeTree(t, files)
	g, s, _ := resolveFiles(t, nil,
		srcFacts{"internal/sensors/handler.go", []Fact{ep("GET", "/sensorID"), ep("POST", "/sensorID")}},
		srcFacts{"internal/server/mux.go", []Fact{ep("GET", "/v3/sensors/{sensorID}")}},
		srcFacts{"services/d/handler.go", []Fact{ep("GET", "/jobs/{jobID"), ep("GET", "/jobs/{jobID}")}},
		srcFacts{"docs/routes.py", []Fact{ep("GET", "/documents/<doc_id>"), ep("PUT", "/documents/<int:doc_id>/pages/<page>")}})
	got := endpointNames(t, s)
	want := []string{"GET /documents/:doc_id", "GET /jobs/:jobID", "GET /v3/sensors/:sensorID", "PUT /documents/:doc_id/pages/:page"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v\n%v", got, want, g.PrecisionDrops())
	}
}

func TestPrecision_CanonicalRouteSyntaxes(t *testing.T) {
	for in, want := range map[string]string{
		"/d/<doc_id>": "/d/:doc_id", "/d/<int:x>": "/d/:x", "/d/<path:pk>/e": "/d/:pk/e", "/d/:x": "/d/:x", "/d/{x:int}": "/d/:x",
		"/d/{x}": "/d/:x", "/d/${x}": "/d/:x", "/d/:id(\\d+)": "/d/:id", "/d/[id]": "/d/[id]", "/d/<a>.json": "/d/<a>.json",
	} {
		if got := validate.CanonicalRoutePath(in); got != want {
			t.Errorf("CanonicalRoutePath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, bad := range map[string]bool{"/jobs/{jobID": true, "/a/{b}/c": false, "/a/b)": true, "/a b": true, "/a/[id]": false, "/a/<x": true} {
		if (brokenPath(in) != "") != bad {
			t.Errorf("brokenPath(%q) = %q", in, brokenPath(in))
		}
	}
}

// Item 5: gRPC keys are package.Service/Method as the .proto declares them.
func TestPrecision_GRPCKeys(t *testing.T) {
	proto := ProtoService{File: "proto/telematics/v1/telematics.proto", Package: "telematics.v1", Service: "TelematicsService", Methods: []string{"GetPosition", "StreamPositions"}, Line: 5, Text: "service TelematicsService {"}
	cases := []struct {
		name  string
		proto []ProtoService
		path  string
		want  string // "" = dropped
	}{
		{"leading slash goes", []ProtoService{proto}, "/telematics.v1.TelematicsService/GetPosition", "GRPC telematics.v1.TelematicsService/GetPosition"},
		{"package dots lost: the proto's package", []ProtoService{proto}, "/telematicsv1.TelematicsService/GetPosition", "GRPC telematics.v1.TelematicsService/GetPosition"},
		{"no method", []ProtoService{proto}, "/telematics.TelematicsService", ""},
		{"no proto: as written, no slash", nil, "/telematics.v1.TelematicsService/GetPosition", "GRPC telematics.v1.TelematicsService/GetPosition"},
		{"a client copy of the contract", []ProtoService{{File: proto.File, Package: "telematics.v1", Service: "TelematicsService", Methods: proto.Methods, ClientCopy: true, Note: "client.go calls it"}}, "/telematics.v1.TelematicsService/GetPosition", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := "internal/server/telematics_server.go"
			writeTree(t, map[string]string{file: "pb.RegisterTelematicsServiceServer(srv, impl)\n"})
			cfg := &ConfigHosts{ProtoServices: c.proto}
			g, s, _ := resolveFiles(t, cfg, srcFacts{file, []Fact{{Kind: "endpoint", From: "S", FromType: "controller", Method: "GRPC", Target: c.path, Line: 1}}})
			got := endpointNames(t, s)
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("kept %v", got)
				}
				if len(g.PrecisionDrops()) == 0 {
					t.Fatal("dropped without a reason")
				}
				return
			}
			if len(got) != 1 || got[0] != c.want {
				t.Fatalf("got %v want %s", got, c.want)
			}
			if c.name == "package dots lost: the proto's package" {
				// the Go file shows the route as it wrote it; the .proto line vouches for the spelling
				files := map[string]bool{}
				for _, rows := range edgeRows(t, s, "EXPOSES_ENDPOINT") {
					for _, r := range rows {
						files[r.FilePath] = true
					}
				}
				if !files[file] || !files[proto.File] {
					t.Fatalf("evidence from %v, want the Go file and the .proto", files)
				}
			}
		})
	}
}

// Item 6: schemas, bases and value types are no data models.
func TestPrecision_NotPersistedModels(t *testing.T) {
	const pyModels = `from pydantic import BaseModel
from sqlalchemy.orm import DeclarativeBase, Mapped
from django.db import models


class Base(DeclarativeBase):
    pass


class Station(Base):
    __tablename__ = "stations"


class StationBase(BaseModel):
    name: str


class StationCreate(StationBase):
    pass


class StationRead(StationBase):
    id: int


class Zone(models.Model):
    name = models.CharField(max_length=10)


class ActiveZone(Zone):
    class Meta:
        proxy = True


class Timestamped(models.Model):
    class Meta:
        abstract = True
`
	const java = `package a;

@Embeddable
public class Address {
}

@MappedSuperclass
public abstract class AuditBase {
}

public record QuoteDto(String id) {
}

@Entity
public class Vehicle {
}

@Entity
public record Slot(String id) {
}
`
	writeTree(t, map[string]string{"app/models.py": pyModels, "src/Model.java": java})
	g, s, _ := resolveFiles(t, nil,
		srcFacts{"app/models.py", []Fact{
			{Kind: "model", To: "Base"}, {Kind: "model", To: "Station"}, {Kind: "model", To: "StationBase"}, {Kind: "model", To: "StationCreate"},
			{Kind: "model", To: "StationRead"}, {Kind: "model", To: "Zone"}, {Kind: "model", To: "ActiveZone"}, {Kind: "model", To: "Timestamped"}}},
		srcFacts{"src/Model.java", []Fact{
			{Kind: "model", To: "Address"}, {Kind: "model", To: "AuditBase"}, {Kind: "model", To: "QuoteDto"}, {Kind: "model", To: "Vehicle"}, {Kind: "model", To: "Slot"}}})
	nodes, _ := s.ListNodes(store.NodeFilter{Domain: "demo", NodeType: "model"})
	var got []string
	for _, n := range nodes {
		if n.Status != "deleted" {
			got = append(got, n.Name)
		}
	}
	sort.Strings(got)
	want := []string{"Slot", "Station", "Vehicle", "Zone"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v\n%v", got, want, g.PrecisionDrops())
	}
	if len(g.PrecisionDrops()) != 9 {
		t.Errorf("every drop keeps a reason: %v", g.PrecisionDrops())
	}
}

// Item 7: a message class, a task name, a settings attribute and an ARN are no channel names.
func TestPrecision_Channels(t *testing.T) {
	const listener = `package a;

import com.larkspur.garage.repair.RepairClosed;

public class RepairAuditLog {
    @EventListener
    public void on(RepairClosed event) { }
}
`
	const producer = `class P {
    void send() { kafkaTemplate.send(Topics.DAMAGE_REPORTED, new DamageReportedEvent(id)); }
}
`
	const quoted = `client.emit("OrderCreated", payload)` + "\nimport { client } from 'bus-sdk';\n"
	const mt = `public class PaymentCapturedConsumer : IConsumer<PaymentCaptured> { }` + "\n"
	const worker = `async def run(settings):
    consumer = AIOKafkaConsumer(settings.damage_reported_topic)
`
	const celeryPy = `celery_app.send_task("billing.tasks.issue_invoice", queue="billing")` + "\n"
	const tasks = `@celery_app.task(name="reports.tasks.generate_utilization_report")` + "\ndef gen(): pass\n"
	const sns = `sns_client.publish(TopicArn=fleet_events_topic_arn)` + "\n"
	writeTree(t, map[string]string{
		"src/RepairAuditLog.java": listener, "src/Producer.java": producer, "src/emit.ts": quoted, "src/PaymentCapturedConsumer.cs": mt,
		"src/worker.py": worker, "reports/billing_trigger.py": celeryPy, "reports/tasks.py": tasks, "returns/publisher.py": sns,
		"settings.py": "x\n", ".env.example": "x\n",
	})
	cfg := &ConfigHosts{}
	cfg.AddChannelValue("damage_reported_topic", "fleet.damage.reported.v1", "src/settings.py")
	cfg.Add("FLEET_EVENTS_TOPIC_ARN", "arn:aws:sns:eu-central-1:123456789012:lk-fleet-events", ".env.example")
	cfg.ChannelRenames = []ChannelRename{
		{From: "PaymentCaptured", To: "payment-captured", Scope: "src/PaymentCapturedConsumer.cs", Reason: "kebab formatter", SiteFile: "Program.cs", SiteLn: "15"},
		{From: "billing.tasks.issue_invoice", To: "billing", Reason: "queue", SiteFile: "reports/billing_trigger.py", SiteLn: "1"},
		{From: "reports.tasks.generate_utilization_report", To: "reports", Reason: "task_routes", SiteFile: "reports/celery_app.py", SiteLn: "17"},
		{From: "reports.tasks.orphan", To: "", Reason: "no queue", SiteFile: "reports/tasks.py", SiteLn: "9"},
	}
	prod := func(file, to string) srcFacts {
		return srcFacts{file, []Fact{{Kind: "produces", From: "X", FromType: "provider", To: to, Line: 1}}}
	}
	cons := func(file, to string) srcFacts {
		return srcFacts{file, []Fact{{Kind: "consumes", From: "X", FromType: "provider", To: to, Line: 1}}}
	}
	g, s, _ := resolveFiles(t, cfg,
		cons("src/RepairAuditLog.java", "com.larkspur.garage.repair.RepairClosed"),
		prod("src/Producer.java", "DamageReportedEvent"),
		prod("src/emit.ts", "OrderCreated"),
		cons("src/PaymentCapturedConsumer.cs", "PaymentCaptured"),
		cons("src/worker.py", "settings.damage_reported_topic"),
		prod("reports/billing_trigger.py", "billing.tasks.issue_invoice"),
		cons("reports/tasks.py", "reports.tasks.generate_utilization_report"),
		prod("returns/publisher.py", "FLEET_EVENTS_TOPIC_ARN"))
	got := channelNames(t, s)
	want := []string{"OrderCreated", "billing", "fleet.damage.reported.v1", "lk-fleet-events", "payment-captured", "reports"}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v\n%v", got, want, g.PrecisionDrops())
	}
}

func TestPrecision_ChannelDrops(t *testing.T) {
	writeTree(t, map[string]string{"app.py": "x\n", "s.py": "settings.nothing_defined\n"})
	cfg := &ConfigHosts{ChannelRenames: []ChannelRename{{From: "reports.tasks.orphan", To: "", Reason: "a Celery task name that no queue places", SiteFile: "reports/tasks.py", SiteLn: "9"}}}
	g, s, _ := resolveFiles(t, cfg,
		srcFacts{"app.py", []Fact{{Kind: "consumes", From: "X", FromType: "provider", To: "reports.tasks.orphan", Line: 1}}},
		srcFacts{"s.py", []Fact{{Kind: "consumes", From: "X", FromType: "provider", To: "settings.nothing_defined", Line: 1}}})
	if got := channelNames(t, s); len(got) != 0 {
		t.Fatalf("kept %v", got)
	}
	if len(g.PrecisionDrops()) != 2 {
		t.Fatalf("each drop has a reason: %v", g.PrecisionDrops())
	}
}
