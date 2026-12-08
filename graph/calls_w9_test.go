package graph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"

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

// W10 C: a string argument that is a verb word is the method of the call, never its address.
func TestCallsW10_VerbWordArgumentIsNotTheAddress(t *testing.T) {
	eachLexicon3(t, []string{"pull"}, func(t *testing.T) {
		src := "import netx\n\ndef grab(i):\n    body = netx.pull(\"GET\", \"https://data.acme.io/v1/items/\" + i)\n    return body\n"
		g, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		if len(sites) != 1 || !strings.Contains(sites[0].Target(), "https://data.acme.io/v1/items/") {
			t.Errorf("sites = %s", siteLines(sites))
		}
		g.ledger = NewLedger()
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		g.allSites("a.py")
		_ = g
	})
}

// W10 D5: a call inside a type nothing references sends nothing (W9-CALL-UNREACHED); a live type's does.
func TestCallsW10_CallInAnUnreferencedType(t *testing.T) {
	eachLexicon3(t, []string{"pushx"}, func(t *testing.T) {
		src := "import requests\n\nclass Live:\n    def go(self):\n        return requests.get(\"https://x.acme.io/live\")\n\nclass Old:\n    def go(self):\n        return requests.get(\"https://x.acme.io/old\")\n"
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.py"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		idx := &CodeIndex{}
		types := NewIndexTypes()
		idx.AddFile(lexis.Scan("a.py", []byte(src), nil), types)
		idx.Finish(types)
		g := &Graph{}
		g.domainConfig = &ConfigHosts{Root: dir, Code: idx, RouteReach: &RouteReach{Files: map[string]bool{"a.py": true},
			Spans: map[string][]ReachSpan{"a.py": {{Lo: 7, Hi: 9, Name: "Old", Kind: "type"}}}}}
		g.coveredSet = map[string]bool{"a.py": true}
		g.ledger = NewLedger()
		got := g.allSites("a.py")
		if len(got) != 1 || !strings.Contains(got[0].Target(), "/live") || ledgerCount(g, CodeCallUnreached) != 1 {
			t.Errorf("sites = %s rows=%d", siteLines(got), ledgerCount(g, CodeCallUnreached))
		}
	})
}

// W10 C: a handler that hands its request and an address to a call outside the repository forwards the request.
func TestCallsW10_ForwardingThroughALibraryCall(t *testing.T) {
	eachLexicon3(t, []string{"web"}, func(t *testing.T) {
		src := "import relay from 'relay-lib'\napp.all('/p/*', (req, res) => {\n  relay.web(req, res, { target: process.env.SVC_URL })\n})\n"
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.ts"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		idx := &CodeIndex{}
		types := NewIndexTypes()
		idx.AddFile(lexis.Scan("a.ts", []byte(src), nil), types)
		idx.Finish(types)
		g := &Graph{}
		g.domainConfig = &ConfigHosts{Root: dir, Code: idx,
			Entries: []ConfigEntry{{Key: "SVC_URL", URL: "http://svc.acme.io:8080", Host: "svc.acme.io", File: ".env", Dir: "."}},
			RouteModel: &RouteModel{Nodes: []RouteNode{{File: "a.ts", Kind: "file"}},
				Sites: []RouteSite{{File: "a.ts", Line: 2, Node: 0, Verbs: []string{"ANY"}, Local: &RoutePath{Text: "/p/*"}}}}}
		g.coveredSet = map[string]bool{"a.ts": true}
		g.ledger = NewLedger()
		got := g.allSites("a.ts")
		if len(got) != 1 || got[0].Method != "ANY" || got[0].Target() != "SVC_URL/*" {
			t.Errorf("sites = %s", siteLines(got))
		}
	})
}
