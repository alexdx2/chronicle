package scan

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/llm"
)

// fakeAnswers writes one fake-model answer per file (and an empty default)
// and returns the backend that serves them.
func fakeAnswers(t *testing.T, answers map[string]string) llm.Backend {
	t.Helper()
	dir := t.TempDir()
	answers["default"] = `{"status":"no_runtime_architecture","facts":[]}`
	for rel, body := range answers {
		if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(rel, "/", "__")+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return llm.NewFake(dir)
}

// The merge request the acceptance stand could not build (sales-api, "ask
// pricing-api for a quote"): a client class gains a method, and this time the
// model calls the file a "service" and reads the class's calls to its own
// methods as calls_service to itself. The base graph holds the file as a
// provider.
//
// "service" is not a code type; the registry makes it a provider. The file's
// own facts were keyed through the registry and a reference to the class by
// name was not, so one file was asked for under two keys and its node was
// re-keyed back and forth; an edge from the class to itself was written twice
// under two spellings, and the next re-key brought both to one edge key.
//
// No replay check here: BuildSnapshot works in a database restored from the
// base snapshot, which carries no journal, and removes it when done. The same
// shape is replayed (journal verify) on both update paths in
// e2e.TestUpdatePaths_FileTypeStatedOutsideTheRegistry.
func TestBuildSnapshot_IncrementalFileTypeStatedOutsideTheRegistry(t *testing.T) {
	const client = "Services/PricingClient.cs"
	const controller = "Controllers/OrdersController.cs"
	clientSrc := "namespace SalesApi.Services;\n\npublic class PricingClient\n{\n    private readonly HttpClient _http;\n    public PricingClient(HttpClient http) => _http = http;\n    public async Task<PriceQuote> GetQuoteAsync(string sku) =>\n        (await _http.GetFromJsonAsync<PriceQuote>($\"/prices/{sku}\"))!;\n}\n"
	repo, c1 := newCodeRepoT(t, map[string]string{
		"SalesApi.csproj": "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n  <PropertyGroup>\n    <AssemblyName>SalesApi</AssemblyName>\n  </PropertyGroup>\n</Project>\n",
		client:            clientSrc,
		controller:        "namespace SalesApi.Controllers;\n\n[ApiController]\n[Route(\"orders\")]\npublic class OrdersController : ControllerBase\n{\n    private readonly PricingClient _pricing;\n    public OrdersController(PricingClient pricing) => _pricing = pricing;\n\n    [HttpGet]\n    public IActionResult List() => Ok();\n}\n",
	})
	controllerAnswer := `{"status":"extracted","from_type":"controller","facts":[
		{"kind":"endpoint","method":"GET","target":"/orders","from_type":"controller"},
		{"kind":"injects","to":"PricingClient"}]}`
	base, err := BuildSnapshot(context.Background(), buildIn(repo, c1, t.TempDir(), fakeAnswers(t, map[string]string{
		client:     `{"status":"extracted","from_type":"provider","facts":[{"kind":"injects","to":"HttpClient"}]}`,
		controller: controllerAnswer,
	})))
	if err != nil {
		t.Fatalf("base scan: %v", err)
	}
	domain := decodeT(t, base.Files).Header.Domains[0]
	clientKey := "code:provider:" + domain + ":services/pricing-client"
	injects := "code:controller:" + domain + ":controllers/orders-controller->" + clientKey + ":INJECTS"
	has := func(res *BuildResult, id string) bool {
		s := decodeT(t, res.Files)
		for _, n := range s.Nodes {
			if n.ID == id {
				return true
			}
		}
		for _, e := range s.Edges {
			if e.ID == id {
				return true
			}
		}
		return false
	}
	if !has(base, clientKey) || !has(base, injects) {
		t.Fatalf("base graph lacks %s or %s", clientKey, injects)
	}

	writeT(t, repo, client, strings.Replace(clientSrc, "}\n", "    public async Task<List<PriceQuote>> GetHistoryAsync(string sku) =>\n        (await _http.GetFromJsonAsync<List<PriceQuote>>($\"/prices/{sku}/history\"))!;\n}\n", 1))
	c2 := commitAllT(t, repo, "ask pricing-api for a quote")
	in := buildIn(repo, c2, t.TempDir(), fakeAnswers(t, map[string]string{
		client: `{"status":"extracted","from_type":"service","facts":[
			{"kind":"injects","to":"HttpClient"},
			{"kind":"calls_service","method":"GetQuoteAsync","to":"PricingClient"},
			{"kind":"calls_service","method":"GetHistoryAsync","to":"PricingClient"},
			{"kind":"http_call","method":"GET","target":"/prices/{sku}/history"}]}`,
		controller: controllerAnswer,
	}))
	in.Base = &Base{CodeSha: c1, Files: base.Files}
	head, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatalf("incremental build: %v", err)
	}
	if !head.Incremental || len(head.Failed) != 0 {
		t.Fatalf("incremental %v, failed %v", head.Incremental, head.Failed)
	}
	// One node for the file, under the key it had; the edge onto it stands.
	if !has(head, clientKey) || !has(head, injects) {
		t.Errorf("head graph lacks %s or %s", clientKey, injects)
	}
	s := decodeT(t, head.Files)
	for _, n := range s.Nodes {
		if strings.HasSuffix(n.ID, ":services/pricing-client") && n.ID != clientKey {
			t.Errorf("the file has a second node: %s", n.ID)
		}
	}
	for _, e := range s.Edges {
		if e.From == e.To {
			t.Errorf("edge from a node to itself: %s", e.ID)
		}
	}
}
