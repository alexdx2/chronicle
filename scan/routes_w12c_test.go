package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W12c: the shapes of BRIEF-W12c (D1..D6). Names and extensions are invented; every case runs under the shipped
// lexicon, lexicon.Stripped and lexicon.Poisoned, and asserts the endpoint set, not only the ledger.

var w12cWords = append([]string{"zgroup", "zreg", "zroute", "Zpost", "Zget", "Zscope", "ZSettings", "ZApp", "register", "scopeOf",
	"settings", "prefix", "mkgrp", "child", "app", "Zhandle", "verbOf", "sub", "zmk", "zr", "makeReg", "grp", "rows", "chk"}, w12Words...)

func d6Facts(file string, m graph.Fact, site int) map[string][]graph.Fact {
	return map[string][]graph.Fact{file: {m, claim("GET", "/c", site)}}
}

// D6: a verified mount onto a callback group composes the endpoint
func TestW12cD6CallbackGroupComposes(t *testing.T) {
	src := "const root = makeReg()\nfunction boot() {\n  zgroup(root, \"/a/b\", (g) => {\n    g.get(\"/c\", h)\n  })\n}\nboot()\n"
	w11(t, w12cWords, map[string]string{"hub.ts": src}, d6Facts("hub.ts", mount("/a/b", "root", 3), 4), []string{"GET /a/b/c"}, nil)
	// the receiver is the callback's own parameter, or the whole path is written by the model with a front part
	w11(t, w12cWords, map[string]string{"hub.ts": src}, d6Facts("hub.ts", mount("/a/b", "g", 3), 4), []string{"GET /a/b/c"}, nil)
	// one line
	src1 := "const root = makeReg()\nfunction boot() {\n  zgroup(root, \"/a/b\", (g) => g.get(\"/c\", h))\n}\nboot()\n"
	w11(t, w12cWords, map[string]string{"hub.ts": src1}, d6Facts("hub.ts", mount("/a/b", "root", 3), 3), []string{"GET /a/b/c"}, nil)
	// a callback written as a function literal, and a trailing block family
	src2 := "const root = makeReg()\nfunction boot() {\n  zgroup(root, \"/a/b\", function (g) {\n    g.get(\"/c\", h)\n  })\n}\nboot()\n"
	w11(t, w12cWords, map[string]string{"hub.ts": src2}, d6Facts("hub.ts", mount("/a/b", "root", 3), 4), []string{"GET /a/b/c"}, nil)
	// negative twin: no entry point reaches the function that makes the group: the fact is not verified (the engine's own composition stays)
	srcN := "import { zgroup } from './x'\nexport function attachOld(root) {\n  zgroup(root, \"/a/b\", (g) => {\n    g.get(\"/c\", h)\n  })\n}\n"
	filesN := map[string]string{"src/old.ts": srcN, "src/main.ts": "const app = new Crate()\napp.get(\"/live\", h)\napp.boot(80)\n"}
	claimsN := map[string][]graph.Fact{"src/old.ts": {mount("/a/b", "root", 3), claim("GET", "/c", 4)}}
	w11(t, w12cWords, filesN, claimsN, []string{"GET /a/b/c", "GET /live"},
		map[string]int{"W11-MOUNT-VERIFIED": 0, "W11-MOUNT-UNREACHED": 1})
	// negative twin: another path than the code writes
	w11(t, w12cWords, map[string]string{"hub.ts": src}, d6Facts("hub.ts", mount("/a/x", "root", 3), 4), []string{"GET /a/b/c"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

// hubD2 is a unit whose group is made by a constructor (`zmk`) and registered on through an argument.
func hubD2(decl, body string) map[string]string {
	// the handler is a function the repository declares: an argument-style registration needs one (W12f F1 (a))
	return map[string]string{"hub.ts": "const root = makeReg()\n" + decl + body + "root.boot(80)\nfunction h(req) {}\n"}
}

func d2Claims(m graph.Fact, site int) map[string][]graph.Fact {
	return map[string][]graph.Fact{"hub.ts": {m, claim("GET", "/items", site)}}
}

// D1 + D2: the router is the first argument of a registration; the group's mount verifies and composes
func TestW12cD1D2RouterAsArgument(t *testing.T) {
	// the constructor does not take its parent first: only the fact attaches the group (a constructor that does is E2,
	// where the engine composes the group itself)
	grp := "const grp = zmk(\"/v1\", root)\n"
	for _, body := range []string{
		"get(grp, \"/items\", h)\n",                                 // a verb word names the call
		"zr.Get(grp, \"/items\", h)\n",                              // the same on a receiver
		"register(grp, { method: \"GET\", path: \"/items\" }, h)\n", // an object states the verb and the path
	} {
		// the engine reads the site (no NO-SITE) and the verified mount composes it
		w11(t, w12cWords, hubD2(grp, body), d2Claims(mount("/v1", "grp", 2), 3), []string{"GET /v1/items"},
			map[string]int{"W11-MOUNT-VERIFIED": 1, "W7-EP-NO-SITE": 0, "W7-EP-COMPOSED": 1})
		// no mount fact: the site is read, the group's path is not invented
		w11(t, w12cWords, hubD2(grp, body), map[string][]graph.Fact{"hub.ts": {claim("GET", "/items", 3)}}, []string{"GET /items"},
			map[string]int{"W7-EP-NO-SITE": 0})
	}
	// negative twin: another path than the code writes is not applied
	w11(t, w12cWords, hubD2(grp, "get(grp, \"/items\", h)\n"), d2Claims(mount("/v2", "grp", 2), 3), []string{"GET /items"},
		map[string]int{"W11-MOUNT-VERIFIED": 0})
	// negative twin: the group holds no registration at all
	w11(t, w12cWords, hubD2("const grp = zmk(root, \"/v1\")\n", "note(grp)\n"), d2Claims(mount("/v1", "grp", 2), 3), nil, map[string]int{"W11-MOUNT-UNVERIFIED|empty child": 1, "W11-MOUNT-VERIFIED": 0})
	// the router is a parameter of the function that registers
	param := map[string]string{"hub.ts": "const root = makeReg()\nfunction reg(r) {\n  get(r, \"/items\", h)\n}\nreg(root)\nroot.boot(80)\nfunction h(req) {}\n"}
	w11(t, w12cWords, param, map[string][]graph.Fact{"hub.ts": {claim("GET", "/items", 3)}}, []string{"GET /items"}, map[string]int{"W7-EP-NO-SITE": 0})
}

// D1 negatives: no verb callee, a first argument that is no router value, a test file
func TestW12cD1NotARegistration(t *testing.T) {
	grp := "const grp = zmk(root, \"/v1\")\n"
	// log.Info(grp, "/x"): no verb word
	w11(t, w12cWords, hubD2(grp, "log.Info(grp, \"/items\")\n"), d2Claims(mount("/v1", "grp", 2), 3), nil,
		map[string]int{"W11-MOUNT-VERIFIED": 0})
	// strings.Get(other, "/y"): `other` is no value of the unit
	w11(t, w12cWords, hubD2(grp, "strings.Get(other, \"/items\")\n"), d2Claims(mount("/v1", "grp", 2), 3), nil,
		map[string]int{"W11-MOUNT-VERIFIED": 0})
	// the same registration in a test file
	w11(t, w12cWords, map[string]string{"hub.test.ts": "const root = makeReg()\nconst grp = zmk(root, \"/v1\")\nget(grp, \"/items\", h)\nroot.boot(80)\n"},
		map[string][]graph.Fact{"hub.test.ts": {mount("/v1", "grp", 2), claim("GET", "/items", 3)}}, nil, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

// D3: a value child that carries the unit's prefix: the fact is a unit prefix, the ledger names the flow. The flow
// alone is not enough (W12f F4): the engine cannot tell a path setting from a static directory or a log file, so the
// repository must hold a second witness of a route of the unit under the prefix.
func TestW12cD3ValueCarriesThePrefix(t *testing.T) {
	// the second witness: another file of the code writes a path made of the prefix and the first segment of a route
	witness := "export const itemsUrl = \"/svc/x\"\n"
	hub := func(use, other string) map[string]string {
		return map[string]string{"hub.ts": "const settings = new ZSettings(\"/svc\", \"v1\")\nconst app = new ZApp()\n" + use + "app.get(\"/x\", h)\napp.boot(80)\n", "client.ts": other}
	}
	claims := func(target string) map[string][]graph.Fact {
		return map[string][]graph.Fact{"hub.ts": {mount(target, "settings", 1), claim("GET", "/x", 4)}}
	}
	for _, use := range []string{"app.path = settings.root()\n", "app.use(prefix(settings.base))\n"} {
		w11(t, w11Words, hub(use, witness), claims("/svc"), []string{"GET /svc/x"},
			map[string]int{"W11-PREFIX-VERIFIED|flows into the object the unit registers its routes on": 1, "W11-MOUNT-UNVERIFIED": 0, "W12-PREFIX-UNWITNESSED": 0})
		// negative twin: the prefix the code shows is another one
		w11(t, w11Words, hub(use, witness), claims("/other"), []string{"GET /x"}, map[string]int{"W11-PREFIX-VERIFIED": 0})
		// negative twin: no second witness (a static directory and a path setting have the same shape): nothing is applied
		w11(t, w11Words, hub(use, ""), claims("/svc"), []string{"GET /x"},
			map[string]int{"W11-PREFIX-VERIFIED": 0, "W12-PREFIX-UNWITNESSED": 1})
		// negative twin: a path of the code under the prefix, but with no first segment of a route of the unit
		w11(t, w11Words, hub(use, "export const otherUrl = \"/svc/zzz\"\n"), claims("/svc"), []string{"GET /x"},
			map[string]int{"W11-PREFIX-VERIFIED": 0, "W12-PREFIX-UNWITNESSED": 1})
		// negative twin: the route is written under another prefix
		w11(t, w11Words, hub(use, "export const otherUrl = \"/other/x\"\n"), claims("/svc"), []string{"GET /x"},
			map[string]int{"W11-PREFIX-VERIFIED": 0, "W12-PREFIX-UNWITNESSED": 1})
		// the witness is a model endpoint claim of the unit written with the prefix
		w11(t, w11Words, hub(use, ""), map[string][]graph.Fact{"hub.ts": {mount("/svc", "settings", 1), claim("GET", "/x", 4)},
			"other.ts": {claim("GET", "/svc/y", 1)}}, []string{"GET /svc/x"},
			map[string]int{"W11-PREFIX-VERIFIED|an endpoint claim of the unit": 1, "W12-PREFIX-UNWITNESSED": 0})
	}
	// negative twin: the value goes where no prefix of the app comes from
	w11(t, w11Words, hub("log.info(settings.base)\n", witness), claims("/svc"), []string{"GET /x"}, map[string]int{"W11-PREFIX-VERIFIED": 0, "W12-PREFIX-UNWITNESSED": 0})
	w11(t, w11Words, hub("", witness), claims("/svc"), []string{"GET /x"}, map[string]int{"W11-PREFIX-VERIFIED": 0, "W12-PREFIX-UNWITNESSED": 0})
}

// D4: `$word` interpolation and interpolator-prefixed strings are read from the lexicon's data of the family
func TestW12cD4WordInterpolation(t *testing.T) {
	hub := func(ext, pre, base string) (string, map[string]string) {
		f := "hub." + ext
		return f, map[string]string{f: base + "val rows = makeReg()\nrows.get(\"/items\", h)\nboot()\ntree(" + pre + "\"$base/zeb\", rows)\n"}
	}
	for _, c := range []struct{ ext, pre string }{{"scala", "s"}, {"kt", ""}} {
		for _, target := range []string{"$base/zeb", c.pre + "\"$base/zeb\"", "${base}/zeb"} {
			f, files := hub(c.ext, c.pre, "val base = \"/api\"\n")
			w11(t, w12cWords, files, map[string][]graph.Fact{f: {mount(target, "rows", 5), claim("GET", "/items", 3)}},
				[]string{"GET /api/zeb/items"}, map[string]int{"W11-MOUNT-PREFIX-FILLED|/api/zeb": 1, "W11-MOUNT-UNVERIFIED": 0})
			// negative twin: the fact states another path than the interpolation gives
			w11(t, w12cWords, files, map[string][]graph.Fact{f: {mount(strings.Replace(target, "zeb", "zebra", 1), "rows", 5), claim("GET", "/items", 3)}},
				[]string{"GET /items"}, map[string]int{"W11-MOUNT-PREFIX-FILLED": 0})
		}
		// negative twin: the word is no constant of the code: the literal part stays, no value is invented
		f, files := hub(c.ext, c.pre, "val base = load()\n")
		w11(t, w12cWords, files, map[string][]graph.Fact{f: {mount("$base/zeb", "rows", 5), claim("GET", "/items", 3)}},
			[]string{"GET /zeb/items"}, map[string]int{"W11-MOUNT-PREFIX-FILLED|the reference base is not resolved": 1, "W12-MOUNT-REF-RESOLVED": 0})
	}
}

// D5: two statements fit the fact: the one that DECLARES the child is the evidence
func TestW12cD5StatementThatDeclaresTheChild(t *testing.T) {
	hub := func(a, b string) map[string]string {
		return map[string]string{"hub.ts": "const ctx = \"/api\"\nconst root = makeReg()\n" + a + b + "get(grp, \"/items\", h)\nroot.boot(80)\n"}
	}
	decl := "const grp = zmk(root, ctx + \"/zeb\")\n"
	use := "const chk = grp + ctx + \"/zeb\"\n"
	claims := map[string][]graph.Fact{"hub.ts": {mount("ctx + \"/zeb\"", "grp", 0), claim("GET", "/items", 5)}}
	// the declaration comes after a statement that only uses the name, and before one
	w11(t, w12cWords, hub(use, decl), claims, []string{"GET /api/zeb/items"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-LINE-AMBIGUOUS": 0})
	w11(t, w12cWords, hub(decl, use), claims, []string{"GET /api/zeb/items"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-LINE-AMBIGUOUS": 0})
	// negative twin: two statements declare it: nothing is guessed
	w11(t, w12cWords, hub(decl, strings.Replace(decl, "const", "let", 1)), claims, []string{"GET /items"},
		map[string]int{"W12-MOUNT-LINE-AMBIGUOUS": 1, "W12-MOUNT-LINE-FOUND": 0})
	// negative twin: no statement declares it: both only use the name
	w11(t, w12cWords, hub(use, strings.Replace(use, "chk", "chk2", 1)), claims, []string{"GET /items"}, map[string]int{"W12-MOUNT-LINE-FOUND": 0})
}
