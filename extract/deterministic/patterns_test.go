package deterministic

import (
	"strings"
	"testing"
)

func TestExtractCandidates_CS_HttpAndKafka(t *testing.T) {
	src := `
[ApiController]
[Route("api/[controller]")]
public class BattleController : ControllerBase {
    [HttpGet("{id}")]
    public IActionResult Get(int id) => Ok();
}
`
	cands := ExtractCandidates("src/BattleController.cs", []byte(src))
	if len(cands) < 1 {
		t.Fatalf("expected endpoint candidate, got %d", len(cands))
	}
	found := false
	for _, c := range cands {
		if c.Kind == "endpoint" && c.Method == "GET" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected GET endpoint, got %+v", cands)
	}

	kafka := `await producer.ProduceAsync("battle-results", msg);
consumer.Subscribe("battle-results");`
	kc := ExtractCandidates("src/Consumer.cs", []byte(kafka))
	var produce, consume bool
	for _, c := range kc {
		if c.Kind == "produces" && c.To == "battle-results" {
			produce = true
		}
		if c.Kind == "consumes" && c.To == "battle-results" {
			consume = true
		}
	}
	if !produce || !consume {
		t.Fatalf("expected produce+consume, got %+v", kc)
	}
}

func TestExtractCandidates_CSProj(t *testing.T) {
	src := `<Project><AssemblyName>TomApi</AssemblyName></Project>`
	cands := ExtractCandidates("Tom.Api.csproj", []byte(src))
	if len(cands) != 1 || cands[0].Kind != "declares_service" || cands[0].To != "TomApi" {
		t.Fatalf("unexpected: %+v", cands)
	}
}

// Round 3f, item 66: a C# SendAsync("literal") call is a plain candidate, whatever its receiver: the method is
// stated, no transport is guessed (the file decides at resolve).
func TestSendAsyncCandidateIsPlain(t *testing.T) {
	src := "class N { async Task T() {\n  await Clients.All.SendAsync(\"A\", m);\n  await x?.SendAsync(\"B\");\n  await _bus\n    .SendAsync(\"C\", b);\n  await y!.SendAsync(msg);\n} }"
	var got []string
	for _, c := range ExtractCandidates("Src/X.cs", []byte(src)) {
		if c.Kind == "produces" {
			got = append(got, c.To)
			if c.Method != "SendAsync" || c.Transport != "" {
				t.Errorf("%s: method %q transport %q, want SendAsync and none", c.To, c.Method, c.Transport)
			}
		}
	}
	if strings.Join(got, ",") != "A,B,C" {
		t.Errorf("candidates %v, want A,B,C", got)
	}
}
