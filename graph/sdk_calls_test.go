package graph

import (
	"encoding/json"
	"fmt"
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

func TestSDKCalls_Bindings(t *testing.T) {
	hosts := map[string][]string{"stripe": {"api.stripe.com"}, "@mapbox": {"api.mapbox.com"}}
	src := "import Stripe, { Foo as Bar, type Baz } from 'stripe';\nimport * as ns from '@mapbox/mapbox-sdk';\n" +
		"import type T from 'stripe';\nimport other from 'stripe-like';\nconst { a, b: c } = require('stripe/x');\n"
	var got []string
	for _, b := range sdkBindings(src, hosts) {
		got = append(got, b.name)
	}
	if strings.Join(got, ",") != "Stripe,Bar,ns,a,c" {
		t.Errorf("bindings = %v", got)
	}
	if h := sdkHostsOf(hosts, "@mapbox/geocoding"); len(h) != 1 || h[0] != "api.mapbox.com" {
		t.Errorf("scope prefix: %v", h)
	}
}
