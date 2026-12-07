package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/store"
)

const (
	gwScripts = "shop-gateway/src/main/resources/static/scripts/"
)

// browserFixture resolves the given files' facts in a repository of the given
// Maven modules (each an application).
func browserFixture(t *testing.T, modules []string, files ...srcFacts) (*store.Store, *ResolveExtractionsResult) {
	t.Helper()
	g, s := newTwinGraph(t)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	var rep deps.Report
	for _, m := range modules {
		rep.Publishes = append(rep.Publishes, deps.Package{Name: "org.acme:" + m, Ecosystem: "maven", File: m + "/pom.xml", Line: 3, Text: "artifactId", App: true})
	}
	if _, err := g.WriteDepsExtractions("demo", rev, rep); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, _ := json.Marshal(f.facts)
		if _, err := g.SaveFileExtraction(rev, "demo", f.path, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	res, err := g.ResolveExtractions("demo", rev)
	if err != nil {
		t.Fatal(err)
	}
	return s, res
}

func callEdges(t *testing.T, s *store.Store) []string { return activeEdgesOf(t, s, "CALLS_SERVICE") }

func hasEdge(edges []string, fromContains, toSuffix string) bool {
	for _, e := range edges {
		if strings.Contains(e, fromContains+" ->") && strings.HasSuffix(e, toSuffix) {
			return true
		}
	}
	return false
}

// A root-relative call from a script the gateway serves is a call to the
// gateway, the repository's one web entry point.
func TestBrowserCalls_RootRelativeURLIsACallToTheWebEntryPoint(t *testing.T) {
	s, res := browserFixture(t, []string{"shop-gateway", "shop-customers"},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}}},
		srcFacts{gwScripts + "pages/VetsPage.js", []Fact{{Kind: "http_call", Target: "`/api/vet/vets`", Method: "GET", Line: 10}}},
	)
	got := callEdges(t, s)
	for _, from := range []string{"owners-page", "vets-page"} {
		if !hasEdge(got, from, "service:service:demo:shop-gateway") {
			t.Errorf("%s: no CALLS_SERVICE to the web entry point in %v", from, got)
		}
	}
	for _, e := range got {
		if strings.Contains(e, "shop-customers") || strings.Contains(e, "external_system") {
			t.Errorf("the relative call went elsewhere: %s", e)
		}
	}
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", res.Unresolved)
	}
}

// A path without the leading slash is relative to the page too; its first
// segment is not a host.
func TestBrowserCalls_RelativeURLWithoutLeadingSlashIsNotAHost(t *testing.T) {
	s, res := browserFixture(t, []string{"shop-gateway"},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "api/customer/owners", Method: "GET", Line: 12}}},
	)
	got := callEdges(t, s)
	if !hasEdge(got, "owners-page", "service:service:demo:shop-gateway") {
		t.Fatalf("CALLS_SERVICE = %v", got)
	}
	if names := externalNames(t, s); len(names) != 0 {
		t.Errorf("a node was minted for the first path segment: %v", names)
	}
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", res.Unresolved)
	}
}

// With two services serving browser code there is no one entry point: the
// call is not a call to one of them. It is not dropped either (spec W6): it is
// an outbound call, to the boundary endpoint the path names.
func TestBrowserCalls_SeveralWebEntryPointsStayUnresolved(t *testing.T) {
	s, res := browserFixture(t, []string{"shop-gateway", "shop-admin"},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}}},
		srcFacts{"shop-admin/src/main/resources/static/app.js", []Fact{{Kind: "http_call", Target: "/api/admin/users", Method: "GET", Line: 3}}},
	)
	if got := callEdges(t, s); len(got) != 0 {
		t.Errorf("an ambiguous entry point was chosen: %v", got)
	}
	got := activeEdgesOf(t, s, "CALLS_ENDPOINT")
	if len(got) != 2 || !hasEdge(got, "owners-page", "contract:endpoint:demo:get:/api/customer/owners") || !hasEdge(got, "app", "contract:endpoint:demo:get:/api/admin/users") {
		t.Errorf("CALLS_ENDPOINT = %v, want one outbound edge per call", got)
	}
	if len(res.Unresolved) != 0 {
		t.Errorf("unresolved = %+v", res.Unresolved)
	}
}

// A relative URL outside browser code (a server file, a Java client) is not a
// call to the entry point.
func TestBrowserCalls_ServerCodeRelativeURLIsNotLinked(t *testing.T) {
	s, res := browserFixture(t, []string{"shop-gateway", "shop-customers"},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}}},
		srcFacts{"shop-customers/src/main/java/Client.java", []Fact{{Kind: "http_call", Target: "/internal/ping", Method: "GET", Line: 5}}},
	)
	for _, e := range callEdges(t, s) {
		if strings.Contains(e, "client") {
			t.Errorf("a server file's relative path was linked: %s", e)
		}
	}
	// the server file's path is an outbound call: its own edge, not the entry point's
	if got := activeEdgesOf(t, s, "CALLS_ENDPOINT"); !hasEdge(got, "client", "contract:endpoint:demo:get:/internal/ping") {
		t.Errorf("the server file's call is not an outbound edge: %v (unresolved %+v)", got, res.Unresolved)
	}
}

func TestIsBrowserCode(t *testing.T) {
	cases := []struct {
		file, src string
		want      bool
	}{
		{"app/src/main/resources/static/scripts/a.js", "", true},
		{"web/public/index.html", "", true},
		{"web/src/App.tsx", "import React from 'react'", true},
		{"web/src/App.tsx", "export const x = 1", false},
		{"web/src/App.tsx", "import { useState } from 'react';", true},
		{"web/src/main.js", "document.getElementById('app')", true},
		{"server/src/index.js", "const app = express(); app.get('/x', h)", false},
		{"app/static/a.test.js", "", false},
		{"app/static/readme.md", "", false},
		{"app/static/node_modules/x/a.js", "", false},
		// comments are not use of the DOM or a framework
		{"server/src/util.ts", "// document.querySelector('x')\nexport const x = 1;", false},
		{"server/src/util.ts", "/* import React from 'react' */\nexport const x = 1;", false},
		// a server renderer is not a page
		{"server/src/ssr.tsx", "import React from 'react';\nimport { renderToString } from 'react-dom/server';\nrenderToString(<App />)", false},
		{"web/src/App.tsx", "import React from 'react';\nimport { createRoot } from 'react-dom/client';", true},
	}
	for _, c := range cases {
		if got := isBrowserCode(c.file, c.src); got != c.want {
			t.Errorf("isBrowserCode(%q, %q) = %v, want %v", c.file, c.src, got, c.want)
		}
	}
}

// An incremental scan that reads one of two web apps still sees both entry
// points: the other app's files are in the snapshot, not in this revision.
func TestBrowserCalls_IncrementalScanSeesEveryEntryPointOfTheSnapshot(t *testing.T) {
	g, s := newTwinGraph(t)
	rev1, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	var rep deps.Report
	for _, m := range []string{"shop-gateway", "shop-admin"} {
		rep.Publishes = append(rep.Publishes, deps.Package{Name: "org.acme:" + m, Ecosystem: "maven", File: m + "/pom.xml", Line: 3, Text: "artifactId", App: true})
	}
	if _, err := g.WriteDepsExtractions("demo", rev1, rep); err != nil {
		t.Fatal(err)
	}
	save := func(rev int64, file string, facts []Fact) {
		b, _ := json.Marshal(facts)
		if _, err := g.SaveFileExtraction(rev, "demo", file, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	save(rev1, gwScripts+"pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}})
	save(rev1, "shop-admin/src/main/resources/static/app.js", []Fact{{Kind: "http_call", Target: "/api/admin/users", Method: "GET", Line: 3}})
	if _, err := g.ResolveExtractions("demo", rev1); err != nil {
		t.Fatal(err)
	}
	if got := callEdges(t, s); len(got) != 0 {
		t.Fatalf("the full scan chose an entry point among two: %v", got)
	}
	// The next revision touches only the gateway page.
	rev2, _ := s.CreateRevision("demo", "s2", "", "manual", "incremental", "{}")
	save(rev2, gwScripts+"pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 13}})
	if _, err := g.ResolveExtractions("demo", rev2); err != nil {
		t.Fatal(err)
	}
	if got := callEdges(t, s); len(got) != 0 {
		t.Errorf("the incremental scan saw one entry point and linked it: %v", got)
	}
}

// A browser file that no service manifest owns is not served by the entry
// point of another directory.
func TestBrowserCalls_FileOutsideEveryServiceStaysUnresolved(t *testing.T) {
	s, res := browserFixture(t, []string{"shop-gateway"},
		srcFacts{gwScripts + "pages/OwnersPage.js", []Fact{{Kind: "http_call", Target: "/api/customer/owners", Method: "GET", Line: 12}}},
		srcFacts{"mobile-web/public/app.js", []Fact{{Kind: "http_call", Target: "/api/mobile/items", Method: "GET", Line: 4}}},
	)
	got := callEdges(t, s)
	if !hasEdge(got, "owners-page", "service:service:demo:shop-gateway") {
		t.Errorf("the gateway's own page lost its link: %v", got)
	}
	for _, e := range got {
		if strings.Contains(e, "app") && !strings.Contains(e, "owners-page") {
			t.Errorf("a file outside every service was linked: %s", e)
		}
	}
	found := hasEdge(activeEdgesOf(t, s, "CALLS_ENDPOINT"), "app", "contract:endpoint:demo:get:/api/mobile/items") && len(res.Unresolved) == 0
	if !found {
		t.Errorf("the mobile-web call is not an outbound edge: %v (unresolved %+v)", activeEdgesOf(t, s, "CALLS_ENDPOINT"), res.Unresolved)
	}
}
