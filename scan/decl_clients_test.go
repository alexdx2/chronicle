package scan

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

func writeDecl(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var list []string
	for p, body := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		list = append(list, p)
	}
	sort.Strings(list)
	return root, list
}

type declWant struct {
	class, method, path, base, text string
	line                            int
}

func TestDeclaredClients(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  []declWant
	}{
		{"feign", map[string]string{"src/main/java/a/ClaimsClient.java": `package a;

@FeignClient(name = "claims", url = "${clients.claims.url}")
public interface ClaimsClient {

    @GetMapping("/claims/api/claims/{claimId}/documents")
    List<Doc> documents(@PathVariable("claimId") String claimId);

    @PostMapping(path = "/claims/api/claims")
    Claim open(@RequestBody Req r);

    @RequestMapping(method = RequestMethod.DELETE, value = "/claims/api/claims/{id}")
    void drop(String id);
}
`}, []declWant{
			{"ClaimsClient", "GET", "/claims/api/claims/{claimId}/documents", "${clients.claims.url}", `@GetMapping("/claims/api/claims/{claimId}/documents")`, 6},
			{"ClaimsClient", "POST", "/claims/api/claims", "${clients.claims.url}", `@PostMapping(path = "/claims/api/claims")`, 9},
			{"ClaimsClient", "DELETE", "/claims/api/claims/{id}", "${clients.claims.url}", `@RequestMapping(method = RequestMethod.DELETE, value = "/claims/api/claims/{id}")`, 12},
		}},
		{"feign by name with a path prefix", map[string]string{"A.java": `@FeignClient("billing")
@RequestMapping("/v2")
interface BillingApi {
    @GetMapping("/invoices/{id}")
    Invoice get(@PathVariable String id);
}
`}, []declWant{{"BillingApi", "GET", "/v2/invoices/{id}", "http://billing", `@GetMapping("/invoices/{id}")`, 4}}},
		{"http exchange", map[string]string{"T.java": `@HttpExchange("/tariff/api/rates")
public interface TariffApi {

    @GetExchange("/{zone}")
    RateDto rate(@PathVariable String zone);

    @PostExchange
    RateDto publish(@RequestBody NewRate rate);

    @HttpExchange(method = "PUT", url = "/{zone}")
    void put(String zone);
}
`}, []declWant{
			{"TariffApi", "GET", "/tariff/api/rates/{zone}", "", `@GetExchange("/{zone}")`, 4},
			{"TariffApi", "POST", "/tariff/api/rates", "", `@PostExchange`, 7},
			{"TariffApi", "PUT", "/tariff/api/rates/{zone}", "", `@HttpExchange(method = "PUT", url = "/{zone}")`, 10},
		}},
		{"retrofit kotlin", map[string]string{"BookingApi.kt": `interface BookingApi {

    @GET("booking/reservations/{reservationId}")
    suspend fun reservation(@Path("reservationId") id: String): ReservationDto

    @DELETE("booking/reservations/{reservationId}")
    suspend fun cancel(@Path("reservationId") id: String): Response<Unit>

    @HTTP(method = "POST", path = "booking/reservations", hasBody = true)
    suspend fun create(): Unit
}
`}, []declWant{
			{"BookingApi", "GET", "booking/reservations/{reservationId}", "", `@GET("booking/reservations/{reservationId}")`, 3},
			{"BookingApi", "DELETE", "booking/reservations/{reservationId}", "", `@DELETE("booking/reservations/{reservationId}")`, 6},
			{"BookingApi", "POST", "booking/reservations", "", `@HTTP(method = "POST", path = "booking/reservations", hasBody = true)`, 9},
		}},
		{"refit", map[string]string{"IInvoicesApi.cs": `using Refit;

public interface IInvoicesApi
{
    [Get("/billing/api/v1/invoices/{id}")]
    Task<InvoiceDto> GetInvoiceAsync(int id);

    [Post("/billing/api/v1/invoices")]
    Task<InvoiceDto> Create(InvoiceDto body);
}
`}, []declWant{
			{"IInvoicesApi", "GET", "/billing/api/v1/invoices/{id}", "", `[Get("/billing/api/v1/invoices/{id}")]`, 5},
			{"IInvoicesApi", "POST", "/billing/api/v1/invoices", "", `[Post("/billing/api/v1/invoices")]`, 8},
		}},
		{"a declaration implemented in the repository is a server, not a client", map[string]string{
			"Api.java":  "@FeignClient(name = \"x\", url = \"http://x\")\ninterface Api {\n  @GetMapping(\"/y\")\n  Y y();\n}\n",
			"Impl.java": "class ApiImpl implements Api {\n  public Y y() { return null; }\n}\n",
		}, nil},
		{"a Kotlin interface implemented by an object is a server", map[string]string{
			"BookingApi.kt":  "interface BookingApi {\n    @GET(\"booking/x\")\n    suspend fun x(): Unit\n}\n",
			"BookingImpl.kt": "class BookingImpl : BookingApi {\n    override suspend fun x() {}\n}\n",
		}, nil},
		{"not a client: a plain MVC interface and a test", map[string]string{
			"Svc.java":                     "public interface Svc {\n  @GetMapping(\"/x\")\n  X get();\n}\n",
			"src/test/java/a/ApiTest.java": "@FeignClient(name=\"x\", url=\"http://x\")\ninterface Api {\n  @GetMapping(\"/y\")\n  Y y();\n}\n",
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, files := writeDecl(t, c.files)
			tbl := &graph.ConfigHosts{}
			collectDeclaredClients(tbl, newSourceStore(root, tbl), files)
			if len(tbl.DeclaredCalls) != len(c.want) {
				t.Fatalf("calls = %+v, want %d", tbl.DeclaredCalls, len(c.want))
			}
			sort.Slice(tbl.DeclaredCalls, func(i, j int) bool { return tbl.DeclaredCalls[i].Line < tbl.DeclaredCalls[j].Line })
			for i, w := range c.want {
				d := tbl.DeclaredCalls[i]
				if d.Class != w.class || d.Method != w.method || d.Path != w.path || d.Base != w.base || d.Text != w.text || d.Line != w.line {
					t.Errorf("call %d = %+v, want %+v", i, d, w)
				}
			}
		})
	}
}

func TestDeclaredClientRegistrations(t *testing.T) {
	root, files := writeDecl(t, map[string]string{
		"BookingClients.kt": `object BookingClients {
    fun create(): BookingApi =
        Retrofit.Builder()
            .baseUrl(System.getenv("BOOKING_URL"))
            .addConverterFactory(GsonConverterFactory.create())
            .build()
            .create(BookingApi::class.java)
}
`,
		"TariffClientConfig.java": `@Configuration
class TariffClientConfig {
    @Bean
    TariffApi tariffApi(WebClient.Builder builder, @Value("${clients.tariff-url}") String tariffUrl) {
        WebClient webClient = builder.baseUrl(tariffUrl).build();
        HttpServiceProxyFactory factory = HttpServiceProxyFactory.builderFor(WebClientAdapter.create(webClient)).build();
        return factory.createClient(TariffApi.class);
    }
}
`,
		"Literal.java": `class L { Api api() { return new Retrofit.Builder().baseUrl("http://geo-svc:7000").build().create(GeoApi.class); } }`,
	})
	tbl := &graph.ConfigHosts{}
	collectDeclaredClients(tbl, newSourceStore(root, tbl), files)
	got := map[string]graph.ClientBinding{}
	for _, b := range tbl.Clients {
		got[b.Class] = b
	}
	if b := got["BookingApi"]; b.Key != "BOOKING_URL" {
		t.Errorf("BookingApi = %+v", b)
	}
	if b := got["TariffApi"]; b.Expr != "${clients.tariff-url}" {
		t.Errorf("TariffApi = %+v", b)
	}
	if b := got["GeoApi"]; b.URL != "http://geo-svc:7000" {
		t.Errorf("GeoApi = %+v", b)
	}
}
