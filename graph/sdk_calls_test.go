package graph

import (
	"encoding/json"
	"fmt"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

var sdkFiles = map[string]string{
	"src/pay.ts":      "import Stripe from 'stripe';\n\nconst key = 1;\nexport const stripe = new Stripe(key, {});\n",
	"src/idle.ts":     "import OpenAI from 'openai';\nexport const x = 1;\n",
	"src/typeonly.ts": "import type Stripe from 'stripe';\nexport function f(e: Stripe.Event) { return e; }\n",
	"src/typeuse.ts":  "import Stripe from 'stripe';\nexport function f(e: Stripe.Event, g: Array<Stripe.Charge>) { return e; }\n",
	"src/files.ts":    "import { S3Client, type S3ClientConfig } from '@aws-sdk/client-s3';\n// new S3Client in a comment\nexport const c = (cfg: S3ClientConfig) => new S3Client(cfg);\n",
	"src/sub.ts":      "import { AvailableCountry } from 'twilio/lib/rest/api/v2010/account/availablePhoneNumberCountry';\nexport const a: AvailableCountry[] = [];\n",
	"src/req.js":      "const { Resend } = require('resend');\nconst r = new Resend('k');\n",
	"src/pay.test.ts": "import Stripe from 'stripe';\nnew Stripe('k');\n",
	"src/other.ts":    "import axios from 'axios';\naxios.get('/x');\n",
}

func sdkResolve(t *testing.T, opts ResolveOptions) (*Graph, *store.Store) {
	t.Helper()
	cfg := w13Cfg(t, sdkFiles)
	g, s := newTwinGraph(t)
	g.SetConfigHosts("demo", cfg)
	revID, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	var paths []string
	for p := range sdkFiles {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, _ := json.Marshal([]Fact{})
		if _, err := g.SaveFileExtraction(revID, "demo", p, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractionsWithOptions("demo", revID, opts); err != nil {
		t.Fatal(err)
	}
	return g, s
}

// sdkCalls lists "file -> target @line" of the active edges that stand on a source file.
func sdkCalls(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	for _, typ := range []string{"CALLS_SERVICE", "CALLS_ENDPOINT"} {
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: typ})
		for _, e := range edges {
			if !e.Active {
				continue
			}
			ev, _ := s.ListEvidenceByEdge(e.EdgeID)
			for _, r := range ev {
				if strings.HasPrefix(r.FilePath, "src/") {
					out = append(out, fmt.Sprintf("%s -> %s @%d", r.FilePath, e.ToNodeKey, r.LineStart))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestSDKCalls_ImportAndUseCallTheVendorHost(t *testing.T) {
	want := []string{
		"src/files.ts -> service:external_system:demo:s3-amazonaws-com @3", // the comment on line 2 is no use
		"src/pay.ts -> service:external_system:demo:api-stripe-com @4",
		"src/req.js -> service:external_system:demo:api-resend-com @2",
	}
	for name, opts := range map[string]ResolveOptions{"legacy": {}, "deterministic": {Deterministic: true}} {
		_, s := sdkResolve(t, opts)
		got := sdkCalls(t, s)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: calls = %v, want %v", name, got, want)
		}
	}
}

func TestSDKCalls_ResolveIsDeterministic(t *testing.T) {
	_, a := sdkResolve(t, ResolveOptions{})
	_, b := sdkResolve(t, ResolveOptions{})
	if x, y := strings.Join(sdkCalls(t, a), "\n"), strings.Join(sdkCalls(t, b), "\n"); x == "" || x != y {
		t.Errorf("%q vs %q", x, y)
	}
}

func sdkProbe(src string) (binds []string, uses map[string]int) {
	hosts := map[string][]string{"stripe": {"api.stripe.com"}, "@mapbox/mapbox-sdk": {"api.mapbox.com"}, "openai": {"api.openai.com"}}
	f := lexis.Scan("a.ts", []byte(src), nil)
	bs := sdkBindings(f, hosts)
	for _, b := range bs {
		binds = append(binds, b.name)
	}
	uses = map[string]int{}
	for spec, u := range sdkUses(f, bs, []string{"endpoint", "baseURL", "host"}) {
		if !u.overridden {
			uses[spec] = u.line
		}
	}
	return
}

func TestSDKCalls_Bindings(t *testing.T) {
	src := "import Stripe, { Foo as Bar, type Baz } from 'stripe';\nimport * as ns from '@mapbox/mapbox-sdk';\n" +
		"import type T from 'stripe';\nimport other from 'stripe-like';\nconst { a, b: c } = require('stripe/x');\n" +
		"// import Z from 'stripe';\nconst s = \"import Q from 'stripe'\";\n"
	binds, _ := sdkProbe(src)
	if got := strings.Join(binds, ","); got != "Stripe,Bar,Baz,ns,a,c" {
		t.Errorf("bindings = %v", got)
	}
	hosts := map[string][]string{"@mapbox/mapbox-sdk": {"api.mapbox.com"}}
	if h := sdkHostsOf(hosts, "@mapbox/mapbox-sdk/services/geocoding"); len(h) != 1 {
		t.Errorf("subpath: %v", h)
	}
	if h := sdkHostsOf(hosts, "@mapbox/polyline"); h != nil {
		t.Errorf("an offline package of the scope matched: %v", h)
	}
}

// A use is a call: constructed, called, or a member chain ending in a call, on the binding or on an
// instance built from it. A type, a string and a comment are no call.
func TestSDKCalls_OnlyCallsAreUses(t *testing.T) {
	imp := "import Stripe from 'stripe';\n"
	none := map[string]string{
		"type alias":        "export type Cust = Stripe.Customer;\n",
		"record":            "export const m: Record<string, Stripe.Price> = {};\n",
		"tuple":             "let p: [Stripe.Price, number];\n",
		"return type":       "function f(): Promise<Stripe.Price> { return null as any }\n",
		"interface":         "interface X {\n  p: Stripe.Price;\n  q?: Stripe.Customer;\n}\n",
		"instanceof":        "if (e instanceof Stripe.errors.StripeError) {}\n",
		"string":            "const m = 'call Stripe.customers later';\nconst n = `new Stripe(k)`;\n",
		"block comment":     "/*\n new Stripe(k)\n*/\n",
		"line comment":      "// new Stripe(k)\n",
		"multiline generic": "type A = Partial<\n  Stripe.Price\n>;\n",
		"union":             "type T =\n  | Stripe.Price\n  | null;\n",
		"parameter type":    "export function f(e: Stripe.Event, g: Array<Stripe.Charge>) { return e; }\n",
		"import alone":      "export const x = 1;\n",
	}
	for name, body := range none {
		if _, uses := sdkProbe(imp + body); len(uses) != 0 {
			t.Errorf("%s: counted as a use: %v", name, uses)
		}
	}
	yes := map[string]string{
		"new":            "const s = new Stripe(k, {});\n",
		"call":           "const s = Stripe(k);\n",
		"static chain":   "await Stripe.customers.create({});\n",
		"instance chain": "const s = new Stripe(k);\nconst c = await s.customers.create({});\n",
		"this instance":  "class A { s = new Stripe(k); f() { return this.s.customers.list(); } }\n",
	}
	for name, body := range yes {
		if _, uses := sdkProbe(imp + body); uses["stripe"] != 2 && uses["stripe"] != 3 && uses["stripe"] != 4 {
			t.Errorf("%s: no use found: %v", name, uses)
		}
	}
	if _, uses := sdkProbe(imp + "export type T = Stripe.Price;\nconst s = new Stripe(k);\n"); uses["stripe"] != 3 {
		t.Errorf("the first call, past a type use: %v", uses)
	}
}

func TestSDKCalls_LexiconRows(t *testing.T) {
	hosts := lexicon.Default().Calls.SDKHosts
	for spec, want := range map[string]string{
		"@mapbox/mapbox-sdk": "api.mapbox.com", "@mapbox/mapbox-sdk/services/geocoding": "api.mapbox.com",
		"firebase-admin/messaging": "fcm.googleapis.com", "stripe": "api.stripe.com", "twilio/lib/rest": "api.twilio.com",
	} {
		if h := sdkHostsOf(hosts, spec); len(h) == 0 || h[0] != want {
			t.Errorf("%s -> %v, want %s", spec, h, want)
		}
	}
	for _, spec := range []string{"@mapbox/polyline", "@mapbox/mapbox-gl-draw", "firebase-admin", "firebase-admin/auth", "stripe-like"} {
		if h := sdkHostsOf(hosts, spec); h != nil {
			t.Errorf("%s matched %v", spec, h)
		}
	}
}

func TestSDKCalls_OverriddenHostIsNoCall(t *testing.T) {
	imp := "import Stripe from 'stripe';\n"
	for name, body := range map[string]string{
		"host":      "const s = new Stripe(k, { host: 'localhost' });\n",
		"endpoint":  "const s = new Stripe(k, { endpoint: url });\n",
		"baseURL":   "const s = new Stripe(k, { baseURL: u });\n",
		"shorthand": "const s = new Stripe(k, { host });\n",
	} {
		if _, uses := sdkProbe(imp + body); len(uses) != 0 {
			t.Errorf("%s: a client with an overridden host is a call: %v", name, uses)
		}
	}
	if _, uses := sdkProbe(imp + "const s = new Stripe(k, { apiVersion: 'x' });\n"); uses["stripe"] != 2 {
		t.Errorf("a harmless option removed the call: %v", uses)
	}
}

// The import and the use are in the file itself, so reading the file again is all an incremental scan
// needs for its SDK call to follow the code.
func TestSDKCalls_FollowTheFileWhenItIsReadAgain(t *testing.T) {
	r := cgiStart(t, map[string]string{
		"api/src/admin.resolver.ts": cgResolver,
		"src/pay.ts":                "import Stripe from 'stripe';\nexport const s = new Stripe('k');\n",
	})
	if got := sdkCalls(t, r.s); len(got) != 1 {
		t.Fatalf("run 1: %v", got)
	}
	r.next(map[string]*string{"src/pay.ts": strp("import Stripe from 'stripe';\nexport type T = Stripe.Customer;\n")})
	if got := sdkCalls(t, r.s); len(got) != 0 {
		t.Errorf("the use is gone and the file was read again: %v", got)
	}
	r.next(map[string]*string{"src/pay.ts": strp("import Stripe from 'stripe';\nexport const s = new Stripe('k');\n")})
	if got := sdkCalls(t, r.s); len(got) != 1 {
		t.Errorf("the use is back: %v", got)
	}
}
