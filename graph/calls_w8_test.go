package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Every W8 call test runs twice: with the shipped lexicon and with the callee-name lists of the
// routes and calls sections emptied. A mechanism that gives another answer when the words are gone
// depends on a word (spec W8 A.2). The callee names of the fixtures are invented.
func eachLexicon(t *testing.T, run func(t *testing.T)) {
	t.Helper()
	for name, lx := range map[string]*lexicon.Lexicon{"default": lexicon.Default(), "stripped": lexicon.Stripped()} {
		t.Run(name, func(t *testing.T) {
			restore := lexicon.UseForTest(lx)
			defer restore()
			run(t)
		})
	}
}

func wantSites(t *testing.T, sites []*CallSite, want ...string) {
	t.Helper()
	got := siteLines(sites)
	if got != strings.Join(want, " | ") {
		t.Errorf("sites = %q\nwant    %q", got, strings.Join(want, " | "))
	}
}

// K1: a value built by a chain whose links hold an address and a verb is a request object; the call
// that receives it is the sink, the construction line is never a call.
func TestCallsW8_RequestObjectBuiltByAChain(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "def push(job):\n    req = Msg.Builder().url(\"https://jobs.acme.io/v1/jobs\").post(job).make()\n    return wire.dispatch(req)\n"
		_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "3 POST https://jobs.acme.io/v1/jobs")
		inline := "def push(job):\n    return wire.dispatch(Msg.Builder().url(\"https://jobs.acme.io/v1/jobs\").put(job).make())\n"
		_, sites = sitesOf(t, map[string]string{"a.py": inline}, "a.py")
		wantSites(t, sites, "2 PUT https://jobs.acme.io/v1/jobs")
	})
}

func TestCallsW8_RequestObjectFromAnInitializerBlock(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "fun go(box: Box) {\n    val env = Envelope().apply { endpoint = \"jobs/run\"; verb = POST }\n    box.ship(env)\n}\n"
		_, sites := sitesOf(t, map[string]string{"A.kt": src}, "A.kt")
		wantSites(t, sites, "3 POST jobs/run")
	})
}

func TestCallsW8_RequestObjectByPropertyAssignmentAndLiteral(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "function a(box) {\n  const r = new Req();\n  r.url = 'https://x.acme.io/a';\n  r.method = 'DELETE';\n  return box.ship(r);\n}\nfunction b(box) {\n  return box.ship({ uri: 'https://x.acme.io/b', method: 'PUT' });\n}\n"
		_, sites := sitesOf(t, map[string]string{"a.js": src}, "a.js")
		wantSites(t, sites, "5 DELETE https://x.acme.io/a", "8 PUT https://x.acme.io/b")
	})
}

// A value with an address and no verb, or a verb and no address, is no request object.
func TestCallsW8_NotARequestObject(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "def a(box):\n    link = Msg.Builder().url(\"https://x.acme.io/a\").make()\n    return box.show(link)\n"
		_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites)
	})
}

// K3: a table indexed by the parameter of a wrapper; the caller's literal picks the entry.
func TestCallsW8_KeyedTableThroughAWrapper(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "package c\n\ntype Client struct{ bases map[string]string }\n\nfunc New() *Client {\n\tbases := map[string]string{\"a\": os.Getenv(\"A_URL\"), \"b\": \"https://b.acme.io\"}\n\treturn &Client{bases: bases}\n}\n\nfunc (c *Client) get(key, path string) (*http.Response, error) {\n\treturn http.Get(c.bases[key] + path)\n}\n\nfunc (c *Client) Item(id string) error {\n\t_, err := c.get(\"a\", \"/x/\"+id)\n\treturn err\n}\n\nfunc (c *Client) Bee() error {\n\t_, err := c.get(\"b\", \"/y\")\n\treturn err\n}\n"
		// a second file calls the wrapper: callers outside the wrapper's file are the calls
		caller := "package c\n\nfunc (c *Client) Use(id string) error {\n\t_, err := c.get(\"a\", \"/z/\"+id)\n\treturn err\n}\n"
		g, sites := sitesOf(t, map[string]string{"a.go": src, "b.go": caller}, "b.go")
		wantSites(t, sites, "4 GET A_URL/z/{id}")
		g.ledger = NewLedger()
		g.siteDone = false
		g.derived = nil
		g.siteCache = nil
		bad := "package c\n\nfunc (c *Client) Use() error {\n\t_, err := c.get(\"zz\", \"/z\")\n\treturn err\n}\n"
		g2, _ := sitesOf(t, map[string]string{"a.go": src, "b.go": bad}, "b.go")
		g2.ledger = NewLedger()
		g2.siteDone, g2.derived, g2.siteCache = false, nil, nil
		g2.allSites("b.go")
		found := false
		for _, d := range g2.ledger.Rows() {
			if d.Code == CodeValNoEntry {
				found = true
			}
		}
		if !found {
			t.Errorf("a key no entry has must leave a %s row", CodeValNoEntry)
		}
	})
}

func TestCallsW8_KeyedTableLiteralKey(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "BASES = {'a': os.environ['A_URL'], 'b': 'https://b.acme.io'}\n\ndef f(id):\n    return requests.get(BASES['b'] + '/items/' + id)\n"
		_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "4 GET https://b.acme.io/items/{id}")
	})
}

// K2: a call of code that is not in the repository, given an address with a resolved base, whose
// result is used, is a sink.
func TestCallsW8_FlowSink(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import netx\n\ndef grab(i):\n    body = netx.pull(\"https://data.acme.io/v1/items/\" + i)\n    return body\n"
		g, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "4  https://data.acme.io/v1/items/{i}")
		g.ledger = NewLedger()
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		g.allSites("a.py")
		found := false
		for _, d := range g.ledger.Rows() {
			found = found || d.Code == CodeCallFlowSink
		}
		if !found {
			t.Errorf("a flow sink leaves a %s row", CodeCallFlowSink)
		}
	})
}

func TestCallsW8_FlowSinkNegatives(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		cases := map[string]string{
			"logging, result discarded": "import netx\nimport log\n\ndef a():\n    log.info(\"https://data.acme.io/v1/items\")\n    netx.warn(\"https://data.acme.io/v1/items\")\n",
			"parsed, then sent":         "import netx\nfrom urllib import parse\n\ndef a():\n    u = parse.urlparse(\"https://data.acme.io/v1/items\")\n    return netx.open(u.geturl())\n",
			"only a redirect":           "from web import redirect\n\ndef a():\n    return redirect(\"https://data.acme.io/v1/items\")\n",
			"a function of the repo":    "def helper(u):\n    return u\n\ndef a():\n    return helper(\"https://data.acme.io/v1/items\")\n",
			"a parameter only":          "import netx\n\ndef a(u):\n    return netx.check(u)\n",
		}
		for name, src := range cases {
			_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
			for _, s := range sites {
				if strings.Contains(s.Text, "log.") || strings.Contains(s.Text, "parse.") || strings.Contains(s.Text, "redirect") || strings.Contains(s.Text, "helper(") || strings.Contains(s.Text, "check(") {
					t.Errorf("%s: read as a request: %s", name, siteLines(sites))
				}
			}
		}
	})
}

// K5: constants that are literals rule code out; flags from the environment are live.
func TestCallsW8_DeadBranches(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import os\nimport requests\n\nON = False\nLIVE = os.environ.get('LIVE')\n\ndef a():\n    if not ON:\n        return None\n    return requests.get('https://x.acme.io/dead')\n\ndef b():\n    if ON:\n        requests.get('https://x.acme.io/dead2')\n    return requests.get('https://x.acme.io/live')\n\ndef c():\n    if not LIVE:\n        return None\n    return requests.get('https://x.acme.io/live2')\n"
		g, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "15 GET https://x.acme.io/live", "20 GET https://x.acme.io/live2")
		g.ledger = NewLedger()
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		g.allSites("a.py")
		n := 0
		for _, d := range g.ledger.Rows() {
			if d.Code == CodeDeadBranch {
				n++
			}
		}
		if n != 2 {
			t.Errorf("%d %s rows, want 2", n, CodeDeadBranch)
		}
	})
	eachLexicon(t, func(t *testing.T) {
		src := "const ON = false;\nasync function a() {\n  if (!ON) return;\n  return http.get('https://x.acme.io/dead');\n}\nasync function b() {\n  if (ON) { return http.get('https://x.acme.io/dead2'); }\n  return http.get('https://x.acme.io/live');\n}\n"
		_, sites := sitesOf(t, map[string]string{"a.js": src}, "a.js")
		wantSites(t, sites, "8 GET https://x.acme.io/live")
	})
}

// K6: scheme, host and port from config keys: the target is the host piece.
func TestCallsW8_AddressFromPieces(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import os\nimport requests\n\ndef f():\n    return requests.get(\"{}://{}:{}/p\".format(os.environ[\"SCH\"], os.environ[\"HST\"], os.environ[\"PRT\"]))\n"
		_, sites := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		wantSites(t, sites, "5 GET HST/p")
	})
}

// K8: a zero-argument function of the type that returns a call with one literal names a base.
func TestCallsW8_LocalFunctionBase(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import requests\n\nclass C:\n    def base(self):\n        return self.disc.lookup(\"customers\")\n\n    def owner(self, i):\n        return requests.get(self.base() + \"/owners/\" + i)\n"
		g, _ := sitesOf(t, map[string]string{"a.py": src}, "a.py")
		g.domainConfig.AppNames = []AppName{{Name: "customers", File: "customers/application.yml", Manifest: "customers"}}
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		wantSites(t, g.allSites("a.py"), "8 GET customers/owners/{i}")
	})
}

// K4: a handler passes its incoming parameter to a wrapper that ends in a call outside the
// repository, the address ends with a value read from the parameter: a forwarded request.
func TestCallsW8_ForwardingRoute(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		relay := "package c\n\nimport \"example.com/netx\"\n\ntype Up struct{ bases map[string]string }\n\nfunc NewUp() *Up {\n\tbases := map[string]string{\"a\": os.Getenv(\"A_URL\")}\n\treturn &Up{bases: bases}\n}\n\nfunc (u *Up) Relay(c *Ctx, key, path string) error {\n\turl := u.bases[key] + path + c.Param(\"rest\")\n\treturn netx.Pass(c, url)\n}\n"
		routes := "package c\n\nfunc routes(r *Router, up *Up) {\n\tr.Any(\"/p/*\", func(c *Ctx) error {\n\t\treturn up.Relay(c, \"a\", \"/x\")\n\t})\n}\n"
		g, _ := sitesOf(t, map[string]string{"a.go": relay, "b.go": routes}, "b.go")
		g.domainConfig.RouteModel = &RouteModel{Nodes: []RouteNode{{File: "b.go", Kind: "func", Name: "routes"}},
			Sites: []RouteSite{{File: "b.go", Line: 4, Node: 0, Registrar: "Any", Local: &RoutePath{Text: "/p/*"}}}}
		g.ledger = NewLedger()
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		wantSites(t, g.allSites("b.go"), "5 ANY A_URL/x/*")
		found := false
		for _, d := range g.ledger.Rows() {
			found = found || d.Code == CodeCallForward
		}
		if !found {
			t.Errorf("a forwarded request leaves a %s row", CodeCallForward)
		}
		// the same wrapper called outside a route handler is no forwarding
		plain := "package c\n\nfunc other(up *Up, c *Ctx) error {\n\treturn up.Relay(c, \"a\", \"/x\")\n}\n"
		g2, _ := sitesOf(t, map[string]string{"a.go": relay, "b.go": plain}, "b.go")
		g2.domainConfig.RouteModel = &RouteModel{}
		g2.siteDone, g2.derived, g2.siteCache = false, nil, nil
		for _, s := range g2.allSites("b.go") {
			if s.Method == "ANY" {
				t.Errorf("a wrapper called outside a route handler is no forwarding: %s", siteLines([]*CallSite{s}))
			}
		}
	})
}

// K7: a claim on the construction of a client value of an imported type moves to the calls made on
// that value whose result is used; with no such call it is dropped.
func TestCallsW8_ClaimOnAClientValue(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "import { Parcel } from \"@acme/ship-sdk\";\nexport class Shipper {\n  private client = new Parcel({ key: \"k\" });\n  quote(id: string) {\n    const r = this.client.quote(id);\n    return r;\n  }\n  log(id: string) {\n    this.client.note(id);\n  }\n}\n"
		g, _ := sitesOf(t, map[string]string{"a.ts": src}, "a.ts")
		g.ledger = NewLedger()
		fs := g.callSites("a.ts")
		got := g.matchClaims("a.ts", fs, g.allSites("a.ts"), []Fact{{Kind: "http_call", Line: 3, Target: "shipping", Origin: "model"}})
		if len(got) != 1 || got[0].Line != 5 || got[0].Target != "shipping" {
			t.Errorf("claim not moved to the call with a used result: %+v", got)
		}
		got = g.matchClaims("a.ts", fs, g.allSites("a.ts"), []Fact{{Kind: "http_call", Line: 3, Origin: "model"}})
		if len(got) != 1 || got[0].Target != "ship-sdk" {
			t.Errorf("the target is the package name: %+v", got)
		}
		decl := "import { Parcel } from \"com.acme.sdk.Parcel\";\nexport class Shipper {\n  private client = new Parcel({ key: \"k\" });\n}\n"
		g2, _ := sitesOf(t, map[string]string{"a.ts": decl}, "a.ts")
		g2.ledger = NewLedger()
		got = g2.matchClaims("a.ts", g2.callSites("a.ts"), g2.allSites("a.ts"), []Fact{{Kind: "http_call", Line: 3, Origin: "model"}})
		dropped := false
		for _, d := range g2.ledger.Rows() {
			dropped = dropped || d.Code == CodeCallDeclOnly
		}
		if len(got) != 0 || !dropped {
			t.Errorf("a claim on a declaration nothing calls is dropped %s: %+v", CodeCallDeclOnly, got)
		}
		if packageNameOf("com.acme.sdk.Parcel") != "acme" || packageNameOf("@acme/ship-sdk") != "ship-sdk" {
			t.Errorf("package names: %s %s", packageNameOf("com.acme.sdk.Parcel"), packageNameOf("@acme/ship-sdk"))
		}
	})
}

// A name and its value is a setter, not a request.
func TestCallsW8_FlowSinkIgnoresKeyValueSetters(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "package c\n\nimport \"os\"\n\nfunc a() error {\n\tif err := os.Setenv(\"API_BASE\", \"http://localhost:8095\"); err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n"
		_, sites := sitesOf(t, map[string]string{"a.go": src}, "a.go")
		wantSites(t, sites)
	})
}

// A request built inside test code is no call.
func TestCallsW8_RequestObjectInATestIsNoCall(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "#[cfg(test)]\nmod tests {\n    #[tokio::test]\n    async fn ok() {\n        let r = app.oneshot(Request::builder().method(Method::POST).uri(\"/calculate\").body(b).unwrap()).await;\n    }\n}\n"
		_, sites := sitesOf(t, map[string]string{"main.rs": src}, "main.rs")
		wantSites(t, sites)
	})
}
