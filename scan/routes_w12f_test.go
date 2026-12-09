package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W12f: the fixes of the final review of W12 (BRIEF-W12f F1..F7). Names, extensions and paths are invented; every case
// runs under the shipped lexicon, lexicon.Stripped and lexicon.Poisoned, and asserts the endpoint set and the ledger.

var w12fWords = append([]string{"tree", "boot", "Crate", "readKey", "orElse", "fromMaybe", "lookupEnv", "withTrace",
	"ZApp", "zserve", "mkgrp", "zreq", "Zclient", "upstream", "quay", "hub"}, w12Words...)

// F6: a located fact is held to the test of a fact with a line
func TestW12fF6LocatedFactTakesTheStatedLinesTest(t *testing.T) {
	hub := "val base = \"/api\"\nval c = makeReg()\nval rows = makeReg().under(s\"$base/rows\")\nrows.get(\"/items\", h)\nboot()\n"
	files := map[string]string{"hub.scala": hub}
	for _, line := range []int{3, 0} {
		w11(t, w12fWords, files, map[string][]graph.Fact{"hub.scala": {{Kind: "mount", Target: "$base/rows", To: "rows", Line: line}, claim("GET", "/items", 4)}},
			[]string{"GET /api/rows/items"}, map[string]int{"W12-MOUNT-LINE-NOT-FOUND": 0, "W12-MOUNT-LINE-AMBIGUOUS": 0})
	}
}

// F1: an outbound client call with a context or a session first is a call, not a registration on that value
func TestW12fF1ClientCallStaysACall(t *testing.T) {
	main := "const app = new Crate()\nconst session = openSession()\napp.get(\"/live\", h)\nupstream.get(session, \"/v1/health\", onHealth)\napp.boot(80)\nfunction h(req) {}\n"
	for _, cl := range [][]graph.Fact{{claim("GET", "/live", 3)}, {claim("GET", "/live", 3), claim("GET", "/v1/health", 4)}} {
		w11(t, w12fWords, map[string]string{"src/main.ts": main}, map[string][]graph.Fact{"src/main.ts": cl}, []string{"GET /live"}, nil)
	}
	// the value handed to the call is an address-of expression or a plain variable, never a handler
	cli := "const app = new Crate()\napp.get(\"/live\", h)\nasync function load(ctx) {\n  return http.get(ctx, \"/api/v1/orders\", parseOrders)\n}\napp.boot(80)\nfunction h(req) {}\n"
	w11(t, w12fWords, map[string]string{"src/main.ts": cli}, map[string][]graph.Fact{"src/main.ts": {claim("GET", "/live", 2), claim("GET", "/api/v1/orders", 4)}},
		[]string{"GET /live"}, nil)
}

// F1: an argument-style registration needs evidence that its first argument is a router
func TestW12fF1ArgSiteNeedsEvidence(t *testing.T) {
	param := func(extra, tail string) map[string]string {
		return map[string]string{"hub.ts": "const root = makeReg()\n" + extra + "function reg(r) {\n  get(r, \"/items\", h)\n}\nreg(root)\n" + tail + "root.listen(80)\nfunction h(req) {}\n"}
	}
	line := func(extra string) int { return 3 + strings.Count(extra, "\n") }
	// a model claim on the statement, a declared handler and nothing that calls it a client: a route
	w11(t, w12fWords, param("", ""), map[string][]graph.Fact{"hub.ts": {claim("GET", "/items", line(""))}}, []string{"GET /items"},
		map[string]int{"W12-ARG-SITE-UNEVIDENCED": 0, "W7-EP-NO-SITE": 0})
	// negative twin: no claim and no other evidence of a router: no route, and the ledger says why
	w11(t, w12fWords, param("", ""), nil, nil, map[string]int{"W12-ARG-SITE-UNEVIDENCED": 1})
	// the router is shown by another site on it (a receiver-style registration): no claim is needed
	w11(t, w12fWords, param("", "root.get(\"/a\", h)\n"), nil, []string{"GET /a", "GET /items"}, map[string]int{"W12-ARG-SITE-UNEVIDENCED": 0})
	// negative twin: the handler argument is no function (a value): no registration at all, a claim finds no site
	noFn := map[string]string{"hub.ts": "const root = makeReg()\nconst out = []\nfunction reg(r) {\n  get(r, \"/items\", out)\n}\nreg(root)\nroot.boot(80)\n"}
	w11(t, w12fWords, noFn, map[string][]graph.Fact{"hub.ts": {claim("GET", "/items", 4)}}, []string{"GET /items"},
		map[string]int{"W12-ARG-SITE-UNEVIDENCED": 0, "W7-ADD-ROUTE": 0, "W7-EP-COMPOSED": 0})
}

// F1: a mount fact the engine's own reading confirms shows its child to be a router: the registrations on it need no
// endpoint claim
func TestW12fF1ConfirmedMountIsEvidenceOfARouter(t *testing.T) {
	files := map[string]string{"hub/const.go": w12eGoConst, "hub/routes.go": w12eGoRoutes, "hub/handlers.go": "package hub\n\nfunc listZebs() {}\n\nfunc getZeb() {}\n",
		"main.go": "package main\n\nfunc main() {\n\tapi := quay.New()\n\tquay.Get(api, \"/health\", serveLive)\n\thub.Routes(api)\n}\n\nfunc serveLive() {}\n"}
	health := []graph.Fact{claim("GET", "/health", 5)}
	w11(t, w12eWords, files, map[string][]graph.Fact{"main.go": health, "hub/routes.go": {mount("/zebs", "zebs", 5), mount("/{zebId}", "item", 6)}},
		[]string{"GET /health", "GET /hub/v1/zebs", "GET /hub/v1/zebs/:zebid"}, map[string]int{"W11-MOUNT-CONFIRMED": 2, "W12-ARG-SITE-UNEVIDENCED": 0})
	// negative twin: no fact and no claim on the group's registrations: nothing shows a router, no route
	w11(t, w12eWords, files, map[string][]graph.Fact{"main.go": health}, []string{"GET /health"}, map[string]int{"W12-ARG-SITE-UNEVIDENCED": 2})
}

// F2: a key read is seen only through a real link: the same file, or the same unit with an import
func TestW12fF2KeyReadNeedsALink(t *testing.T) {
	a := "const conf = {}\nconf.prefix = readKey(\"A_PREFIX\", \"/alpha\")\nconst app = new Crate()\napp.get(conf.prefix + \"/ping\", h)\napp.boot(80)\nfunction h(req) {}\n"
	pkg := func(n string) string { return "{\"name\":\"" + n + "\"}\n" }
	claimA := map[string][]graph.Fact{"svc-a/src/a.ts": {mountKey("/alpha", "A_PREFIX", 2), claim("GET", "/alpha/ping", 4)}}
	with := func(bName, b string, bClaims []graph.Fact) (map[string]string, map[string][]graph.Fact) {
		files := map[string]string{"svc-a/src/a.ts": a, "svc-a/package.json": pkg("a"), "svc-b/src/" + bName: b, "svc-b/package.json": pkg("b")}
		cl := map[string][]graph.Fact{"svc-a/src/a.ts": claimA["svc-a/src/a.ts"], "svc-b/src/" + bName: bClaims}
		return files, cl
	}
	// a loop variable of another unit that has the same bare field name
	b := "const app = new Crate()\nfor (const row of rows) {\n  app.get(row.prefix + \"/items\", h)\n}\napp.boot(81)\nfunction h(req) {}\n"
	files, cl := with("b.ts", b, []graph.Fact{claim("GET", "/items", 3)})
	w11(t, w12fWords, files, cl, []string{"GET /alpha/ping"}, map[string]int{"W7-EP-NO-SITE": 1})
	// a free name of another unit
	b = "const app = new Crate()\napp.get(prefix + \"/items\", h)\napp.boot(81)\nfunction h(req) {}\n"
	files, cl = with("b.ts", b, []graph.Fact{claim("GET", "/items", 2)})
	w11(t, w12fWords, files, cl, []string{"GET /alpha/ping"}, map[string]int{"W7-EP-NO-SITE": 1})
	// the link: a file of the same unit imports the configuration object
	a2 := "export const conf = {}\nconf.prefix = readKey(\"A_PREFIX\", \"/alpha\")\n"
	b = "import { conf } from './conf'\nconst app = new Crate()\napp.get(conf.prefix + \"/items\", h)\napp.boot(80)\nfunction h(req) {}\n"
	linked := map[string]string{"svc-a/src/conf.ts": a2, "svc-a/src/b.ts": b, "svc-a/package.json": pkg("a")}
	w11(t, w12fWords, linked, map[string][]graph.Fact{"svc-a/src/conf.ts": {mountKey("/alpha", "A_PREFIX", 2)}, "svc-a/src/b.ts": {claim("GET", "/items", 3)}},
		[]string{"GET /alpha/items"}, nil)
	// negative twin: the same two files with no import
	b2 := strings.Replace(b, "import { conf } from './conf'\n", "", 1)
	unlinked := map[string]string{"svc-a/src/conf.ts": a2, "svc-a/src/b.ts": b2, "svc-a/package.json": pkg("a")}
	w11(t, w12fWords, unlinked, map[string][]graph.Fact{"svc-a/src/conf.ts": {mountKey("/alpha", "A_PREFIX", 2)}, "svc-a/src/b.ts": {claim("GET", "/items", 2)}},
		nil, map[string]int{"W7-EP-NO-SITE": 1})
}

// F3: the default of a key belongs to the key's own statement
func TestW12fF3DefaultBelongsToTheKeysStatement(t *testing.T) {
	settings := "-- settings\nboot()\nroot <- lookupEnv \"HUB_ROOT\"\nver <- fromMaybe \"/hub\" <$> lookupEnv \"HUB_VER\"\n"
	api := "const app = new Crate()\napp.get(\"/zebs\", h)\napp.boot(80)\nfunction h(req) {}\n"
	files := map[string]string{"cfg/settings.qz": settings, "src/api.ts": api, "package.json": "{\"name\":\"zeb\",\"scripts\":{\"start\":\"zebrun cfg/settings.qz\"}}\n"}
	run := func(key string, line int, verified int) {
		t.Helper()
		w11(t, w12fWords, files, map[string][]graph.Fact{"cfg/settings.qz": {mountKey("/hub", key, line)}, "src/api.ts": {claim("GET", "/zebs", 2)}}, []string{"GET /zebs"},
			map[string]int{"W12-KEY-READ-VERIFIED|" + key: verified})
	}
	run("HUB_VER", 4, 1)  // the default is written before the key, on the key's own statement
	run("HUB_ROOT", 3, 0) // twin: the key has no default; the next statement's default is not its own
	// twin: two different literals next to the key choose no default
	two := map[string]string{"hub.ts": "const conf = {}\nconf.prefix = readKey(\"/a\", \"HUB_X\", \"/b\")\nconst app = new Crate()\napp.get(conf.prefix + \"/x\", h)\napp.boot(80)\nfunction h(req) {}\n"}
	w11(t, w12fWords, two, map[string][]graph.Fact{"hub.ts": {mountKey("/a", "HUB_X", 2), claim("GET", "/x", 4)}}, nil,
		map[string]int{"W12-KEY-DEFAULT-TWO": 1, "W12-KEY-READ-VERIFIED|HUB_X": 0})
	// a section name in front of the key is no rival of a rooted default after it (the read's callee is a word the
	// poisoned lexicon leaves alone: as a path joiner it would join its three arguments, which is what such a word means)
	sect := map[string]string{"hub.ts": "const conf = {}\nconf.prefix = zcfgOf(\"zsection\", \"HUB_Y\", \"/hub\")\nconst app = new Crate()\napp.get(conf.prefix + \"/x\", h)\napp.boot(80)\nfunction h(req) {}\n"}
	w11(t, w12fWords, sect, map[string][]graph.Fact{"hub.ts": {mountKey("/hub", "HUB_Y", 2), claim("GET", "/x", 4)}}, []string{"GET /hub/x"},
		map[string]int{"W12-KEY-DEFAULT-TWO": 0, "W12-KEY-READ-VERIFIED|HUB_Y": 1})
}

// F5: a fact with no line that locates nowhere is dropped with the true reason; an unknown file keeps the old text
func TestW12fF5LineNotFoundNamesWhatWasMissing(t *testing.T) {
	src := "const root = makeReg()\nroot.get(\"/x\", h)\nroot.boot(80)\nfunction h(req) {}\n"
	files := map[string]string{"hub.ts": src}
	run := func(f graph.Fact, frag string) {
		t.Helper()
		w11(t, w12fWords, files, map[string][]graph.Fact{"hub.ts": {f, claim("GET", "/x", 2)}}, []string{"GET /x"},
			map[string]int{"W12-MOUNT-LINE-NOT-FOUND|" + frag: 1, "W11-MOUNT-UNVERIFIED|not code the reader knows": 0})
	}
	run(mount("/zeb", "ghost", 0), "child word")
	run(graph.Fact{Kind: "mount", Target: "/zeb/qq"}, "path text")
	run(mountKey("/zeb", "GHOST_KEY", 0), "key")
	// twin: a file the reader does not know keeps the old text
	bin := "-- hub\n-- hub\x00\ntree(\"/a\", beta.rows)\n"
	w11(t, w12fWords, w12Files("hub.qz", bin), w12Claims("hub.qz", mount("/a", "beta.rows", 0)), []string{"GET /:id"},
		map[string]int{"W11-MOUNT-UNVERIFIED|not code the reader knows": 1, "W12-MOUNT-LINE-NOT-FOUND": 0})
}

// F6, the other families and the twins: another family's interpolation, the tail not shown, the tail shown twice
func TestW12fF6LocatedFactTwins(t *testing.T) {
	kt := map[string]string{"hub.kt": "val base = \"/api\"\nval rows = makeReg().under(\"$base/rows\")\nrows.get(\"/items\", h)\nboot()\n"}
	for _, line := range []int{2, 0} {
		w11(t, w12fWords, kt, map[string][]graph.Fact{"hub.kt": {{Kind: "mount", Target: "$base/rows", To: "rows", Line: line}, claim("GET", "/items", 3)}},
			[]string{"GET /api/rows/items"}, map[string]int{"W12-MOUNT-LINE-NOT-FOUND": 0})
	}
	// twin: no statement shows the tail the fact states
	other := map[string]string{"hub.kt": "val base = \"/api\"\nval rows = makeReg().under(\"$base/zed\")\nrows.get(\"/items\", h)\nboot()\n"}
	w11(t, w12fWords, other, map[string][]graph.Fact{"hub.kt": {{Kind: "mount", Target: "$base/rows", To: "rows"}, claim("GET", "/items", 3)}},
		[]string{"GET /items"}, map[string]int{"W12-MOUNT-LINE-NOT-FOUND": 1, "W11-MOUNT-VERIFIED": 0})
	// twin: two statements show the same tail
	twice := map[string]string{"hub.kt": "val base = \"/api\"\nval rows = makeReg()\nrows.get(\"/items\", h)\nboot(rows, \"$base/rows\")\ntree(rows, \"$base/rows\")\n"}
	w11(t, w12fWords, twice, map[string][]graph.Fact{"hub.kt": {{Kind: "mount", Target: "$base/rows", To: "rows"}, claim("GET", "/items", 3)}},
		[]string{"GET /items"}, map[string]int{"W12-MOUNT-LINE-AMBIGUOUS": 1, "W11-MOUNT-VERIFIED": 0})
}

// F7: the links of a name chain come from the family's reference separators and the lexicon's chain_links. The file
// is read with the fallback syntax, where no assignment names the field: the name is found by walking the chain.
func TestW12fF7ChainLinksComeFromData(t *testing.T) {
	api := "const app = new Crate()\napp.get(\"/zebs\", h)\napp.boot(80)\nfunction h(req) {}\n"
	run := func(read, frag string) {
		t.Helper()
		files := map[string]string{"cfg/settings.qz": "-- settings\nboot()\ncfg { rootPath: " + read + " }\n", "src/api.ts": api,
			"package.json": "{\"name\":\"zeb\",\"scripts\":{\"start\":\"zebrun cfg/settings.qz\"}}\n"}
		w11(t, w12fWords, files, map[string][]graph.Fact{"cfg/settings.qz": {mountKey("/hub", "HUB_ROOT", 3)}, "src/api.ts": {claim("GET", "/zebs", 2)}},
			[]string{"GET /zebs"}, map[string]int{"W12-KEY-READ-VERIFIED|" + frag: 1})
	}
	run("env.read(\"HUB_ROOT\", \"/hub\")", "into rootPath")  // the family's separator
	run("env?.read(\"HUB_ROOT\", \"/hub\")", "into rootPath") // a lexicon chain link
	run("env!.read(\"HUB_ROOT\", \"/hub\")", "into rootPath") // another one
	// twin: a mark that is neither a separator nor a chain link ends the chain: the field is not named
	run("env ~ read(\"HUB_ROOT\", \"/hub\")", "assigned to no name")
}
