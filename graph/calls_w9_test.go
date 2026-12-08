package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Every W9 call test runs under Default, Stripped and Poisoned(<its invented callee names>): the structure of the
// code decides before the vocabulary does (spec W9 F0).
func eachLexicon3(t *testing.T, words []string, run func(t *testing.T)) {
	t.Helper()
	for _, mode := range []struct {
		name string
		lx   *lexicon.Lexicon
	}{{"default", lexicon.Default()}, {"stripped", lexicon.Stripped()}, {"poisoned", lexicon.Poisoned(words...)}} {
		t.Run(mode.name, func(t *testing.T) {
			restore := lexicon.UseForTest(mode.lx)
			defer restore()
			run(t)
		})
	}
}

func ledgerCount(g *Graph, code string) int {
	n := 0
	for _, d := range g.ledger.Rows() {
		if d.Code == code {
			n++
		}
	}
	return n
}

// K9: a brace on a line of its own closes the early exit; a claim anchored in a dead range is dropped.
func TestCallsW9_DeadBlockWithBracesOnTheirOwnLines(t *testing.T) {
	eachLexicon3(t, []string{"send"}, func(t *testing.T) {
		src := "const bool ON = false;\nvoid run(Client c)\n{\n    if (!ON)\n    {\n        return;\n    }\n    http.get(\"https://x.acme.io/dead\");\n}\nvoid live(Client c)\n{\n    http.get(\"https://x.acme.io/live\");\n}\n"
		g, sites := sitesOf(t, map[string]string{"a.cpp": src}, "a.cpp")
		wantSites(t, sites, "12 GET https://x.acme.io/live")
		g.ledger = NewLedger()
		fs := g.callSites("a.cpp")
		got := g.matchClaims("a.cpp", fs, g.allSites("a.cpp"), []Fact{{Kind: "http_call", Line: 8, Target: "https://x.acme.io/dead", Method: "GET", Origin: "model"}})
		if len(got) != 0 || ledgerCount(g, CodeDeadBranch) != 1 {
			t.Errorf("a claim at the dead line stays: %+v rows=%d", got, ledgerCount(g, CodeDeadBranch))
		}
	})
}

// K9: an address that only dead code sends is dead: a claim anchored where it is built is dropped.
func TestCallsW9_AddressOnlyDeadCodeUses(t *testing.T) {
	eachLexicon3(t, []string{"Push"}, func(t *testing.T) {
		src := "package c\n\nconst enabled = false\n\ntype Client struct{ endpoint string }\n\nfunc New() *Client {\n\treturn &Client{endpoint: \"https://x.acme.io/v1/push\"}\n}\n\nfunc (c *Client) Push(b []byte) error {\n\tif !enabled {\n\t\treturn nil\n\t}\n\t_, err := http.Post(c.endpoint, \"application/json\", nil)\n\treturn err\n}\n"
		g, sites := sitesOf(t, map[string]string{"c.go": src}, "c.go")
		wantSites(t, sites)
		g.ledger = NewLedger()
		fs := g.callSites("c.go")
		got := g.matchClaims("c.go", fs, g.allSites("c.go"), []Fact{{Kind: "http_call", Line: 8, Target: "https://x.acme.io/v1/push", Method: "POST", Origin: "model"}})
		if len(got) != 0 || ledgerCount(g, CodeCallDeadUse) != 1 {
			t.Errorf("claim at the constructor stays: %+v rows=%d %+v", got, ledgerCount(g, CodeCallDeadUse), g.ledger.Rows())
		}
	})
}

// K11: a claim at a pass-through wrapper's own sink line, naming a parameter, is dropped when callers carry the call.
func TestCallsW9_ClaimAtAWrapperLine(t *testing.T) {
	eachLexicon3(t, []string{"apiFetch"}, func(t *testing.T) {
		files := map[string]string{
			"src/http.ts":    "export async function apiFetch(base: string, path: string) {\n  return http.get(`${base}${path}`);\n}\n",
			"src/pricing.ts": "import { apiFetch } from './http';\nexport const q = (id: string) =>\n  apiFetch('https://pricing.acme.io', `/v1/quotes/${id}`);\n",
			"src/damage.ts":  "import { apiFetch } from './http';\nexport const d = () => apiFetch('https://damage.acme.io', '/v2/damages');\n",
		}
		g, _ := sitesOf(t, files, "src/http.ts")
		g.ledger = NewLedger()
		fs := g.callSites("src/http.ts")
		got := g.matchClaims("src/http.ts", fs, g.allSites("src/http.ts"), []Fact{{Kind: "http_call", Line: 2, Target: "base", Method: "GET", Origin: "model"}})
		if len(got) != 0 || ledgerCount(g, CodeCallWrapperLine) != 1 {
			t.Errorf("wrapper-line claim stays: %+v rows=%d", got, ledgerCount(g, CodeCallWrapperLine))
		}
	})
}
