package scan

import (
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
)

// Regression tests of the W12 review (REVIEW-W12 items 1.x, 3.x, 5): each case runs under the shipped lexicon,
// lexicon.Stripped and lexicon.Poisoned(<the invented names>). Names and extensions are invented.

// decisionRows counts the rows that decide a mount fact (its target is in the row); LINE-FOUND only moves it.
func decisionRows() int {
	n := 0
	for _, r := range lastLedger {
		if strings.Contains(r, " target ") && !strings.Contains(r, " W12-MOUNT-LINE-FOUND ") {
			n++
		}
	}
	return n
}

// oneRowPerFact runs a case and asserts one decision row per mount fact (and at most one LINE-FOUND).
func oneRowPerFact(t *testing.T, files map[string]string, claims map[string][]graph.Fact, facts int) {
	t.Helper()
	threeLexicons(t, w12Words, func(t *testing.T) {
		claimed(t, files, claims)
		if got := decisionRows(); got != facts {
			t.Errorf("want %d decision rows, got %d\n  %s", facts, got, strings.Join(lastLedger, "\n  "))
		}
		if n := ledgerCount("W12-MOUNT-LINE-FOUND", ""); n > facts {
			t.Errorf("more LINE-FOUND rows (%d) than facts (%d)", n, facts)
		}
	})
}

// 1.1: an unresolved reference after a literal composes a path the code never serves
func TestW12PartialOnlyInFront(t *testing.T) {
	hub := w12Hub("", "\"/a\" + mid + \"/c\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("\"/a\" + mid + \"/c\"", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|not resolved inside the path": 1, "W12-MOUNT-REF-PARTIAL": 0})
	hub = w12Hub("", "\"/a\" + tail")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("\"/a\" + tail", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|not resolved inside the path": 1, "W12-MOUNT-REF-PARTIAL": 0})
	// control: the same reference in front is the unshown front part
	hub = w12Hub("", "tail + \"/a\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("tail + \"/a\"", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W12-MOUNT-REF-PARTIAL|tail": 1})
}

// 1.2: the code's own reference is resolved, not the one the model qualified
func TestW12DottedReferenceOfAnotherObject(t *testing.T) {
	decl := "const cfg = { base: \"/one\" }\nconst other = { base: \"/two\" }"
	hub := strings.Replace(strings.Replace(w12Table, "%s", decl, 1), "%s", "other.base + \"/x\"", 1)
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("cfg.base + \"/x\"", "beta.rows", 5)),
		[]string{"GET /two/x/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// a reference the statement does not write at all: the model's text is no evidence of a value
	hub = strings.Replace(strings.Replace(w12Table, "%s", decl, 1), "%s", "\"/x\"", 1)
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("cfg.base + \"/x\"", "beta.rows", 5)),
		[]string{"GET /x/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 0, "W11-MOUNT-VERIFIED": 1})
}

// 1.3: a host name is no path, a bare word is no path, a number is no path
func TestW12HostNameAndBareWordAreNoPath(t *testing.T) {
	for _, c := range []struct{ decl, entry string }{
		{"const hostName = \"zeb.example.io\"", "hostName"},
		{"const mode = \"production\"", "mode"},
		{"const flag = true", "flag"},
		{"const hostName = \"zeb.example.io\"", "hostName + \"/x\""},
	} {
		hub := w12Hub(c.decl, c.entry)
		w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount(c.entry, "beta.rows", 4)),
			[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|no path": 1, "W12-MOUNT-REF-RESOLVED": 0})
	}
	// control: one plain segment joined to the literal that carries the slash is a path
	hub := w12Hub("const seg = \"zeb\"", "seg + \"/x\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("seg + \"/x\"", "beta.rows", 4)),
		[]string{"GET /zeb/x/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
}

// 1.4: a constrained route parameter stays path text; `{a.b}` is a reference
func TestW12ConstrainedParameterIsPathText(t *testing.T) {
	hub := w12Hub("", "\"/zeb/{rest:.+}\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("/zeb/{rest:.+}", "beta.rows", 4)),
		[]string{"GET /zeb/:rest/:id"}, map[string]int{"W12-MOUNT-REF-PARTIAL": 0, "W12-MOUNT-REF-RESOLVED": 0, "W11-MOUNT-VERIFIED": 1})
	hub = w12Hub("const ctx = { v: \"/v2\" }", "\"/zeb{ctx.v}\"")
	hub = strings.Replace(hub, "\"/zeb{ctx.v}\"", "`/zeb${ctx.v}`", 1)
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("/zeb{ctx.v}", "beta.rows", 4)),
		[]string{"GET /zeb/v2/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
}

// 1.5: a fallback file with no inferred opener: a commented-out attach is not code
func TestW12NoOpenerCommentIsNotCode(t *testing.T) {
	src := "boot()\n-- tree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 2)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|syntax=fallback(none): the line may be a comment": 1, "W11-MOUNT-VERIFIED": 0})
	// a tie of two openers
	src = "# hub\n# owner\n-- old\n-- tree(\"/a\", beta.rows)\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|fallback(none)": 1, "W11-MOUNT-VERIFIED": 0})
	// a block comment pair with no line opener: the line between its ends
	src = "boot()\n{- old\ntree(\"/a\", beta.rows)\nmore -}\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 3)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
	// control: a line of code in the same kind of file stands
	src = "boot()\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 2)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(none)": 1})
}

// 3.1: a block call or an uncalled declaration is dropped with a reason of its own; a namesake is no caller
func TestW12BlockCallAndNamesakeAreNoCall(t *testing.T) {
	src := "-- the hub\n-- serve it\nserve(port) {\n  tree(\"/a\", beta.rows)\n}\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-REACH-AMBIGUOUS|no call of serve": 1, "W11-MOUNT-VERIFIED": 0})
	// the block call has a literal argument: it runs where it stands
	src = "-- the hub\n-- serve it\nserve(\"port\") {\n  tree(\"/a\", beta.rows)\n}\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// a call of the name: it is a declaration then, called
	src = "-- the hub\n-- serve it\nserve(port) {\n  tree(\"/a\", beta.rows)\n}\nserve(80)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// a namesake: another file declares the name and writes it in a string
	src = "-- the hub\n-- old\nattachOld(p) {\n  tree(\"/v0\", beta.rows)\n}\nboot()\n"
	files := w12Files("hub.qz", src)
	files["parts/gamma.ts"] = "export function attachOld() { return \"attachOld\" }\n"
	w11(t, w12Words, files, w12Claims("hub.qz", mount("/v0", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-REACH-AMBIGUOUS": 1, "W11-MOUNT-VERIFIED": 0})
	// the caller is itself uncalled: the inner function is reached only from an uncalled outer one
	src = "-- hub\n-- old\nfunction outerOld(p) {\n  function innerOld(q) {\n    tree(\"/v0\", beta.rows)\n  }\n  innerOld(1)\n}\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/v0", "beta.rows", 5)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNREACHED": 1, "W11-MOUNT-VERIFIED": 0})
	// control: the outer function is called
	src = "-- hub\n-- old\nfunction outerNew(p) {\n  function innerNew(q) {\n    tree(\"/v0\", beta.rows)\n  }\n  innerNew(1)\n}\nouterNew(2)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/v0", "beta.rows", 5)),
		[]string{"GET /v0/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
}

// 1.7: a file no family lists is reached only when something names it
func TestW12BackupAndSnapshotAreNotReached(t *testing.T) {
	src := "import * as beta from './parts/beta'\nboot()\ntree(\"/old\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.ts.orig", src), w12Claims("hub.ts.orig", mount("/old", "beta.rows", 3)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNREACHED|no entry point reaches the file": 1, "W11-MOUNT-VERIFIED": 0})
	snap := "// snapshot v1\n// do not edit\nexports[`hub 1`] = `\ntree(\"/old\", beta.rows)\n`;\n"
	w11(t, w12Words, w12Files("__snapshots__/hub.test.ts.snap", snap), w12Claims("__snapshots__/hub.test.ts.snap", mount("/old", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
	// a file another reached file writes the path of is reached
	files := w12Files("hub.qz", "-- hub\n-- hub\nboot()\ntree(\"/a\", beta.rows)\n")
	files["main.ts"] = "import './hub.qz'\nboot()\n"
	delete(files, "package.json")
	w11(t, w12Words, files, w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// a string of a reached file that equals the stem
	files["main.ts"] = "run('./hub')\nboot()\n"
	w11(t, w12Words, files, w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// a manifest that does not write the path names nothing
	files["main.ts"] = "boot()\n"
	files["package.json"] = "{\"scripts\":{\"start\":\"zebrun other.qz\"}}\n"
	w11(t, w12Words, files, w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNREACHED|no entry point reaches the file": 1})
}

// 1.8: the search is capped by the statements it tests, and says so; one statement among 450 lines is found
func TestW12LocateFindsOneAmongManyLines(t *testing.T) {
	var b strings.Builder
	b.WriteString("import * as beta from './parts/beta'\nexport const table = [\n  \"/a\", beta.rows]\nboot(table)\n")
	for i := 0; i < 450; i++ {
		b.WriteString("log(beta.rows.size, " + itoaLine(i) + ")\n")
	}
	w11(t, w12Words, w12Files("hub.ts", b.String()), w12Claims("hub.ts", mount("/a", "beta.rows", 0)),
		[]string{"GET /a/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-LINE-AMBIGUOUS": 0})
	// past the cap: its own reason, never AMBIGUOUS
	b.Reset()
	b.WriteString("import * as beta from './parts/beta'\nexport const table = [\n  \"/a\", beta.rows]\nboot(table)\n")
	for i := 0; i < 4300; i++ {
		b.WriteString("log(beta.rows.size, " + itoaLine(i) + ")\n")
	}
	w11(t, w12Words, w12Files("hub.ts", b.String()), w12Claims("hub.ts", mount("/a", "beta.rows", 0)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-LINE-TOO-MANY|too many candidate lines": 1, "W12-MOUNT-LINE-AMBIGUOUS": 0})
}

// 1.8: a key matches as a word: SVC_ROOT is not SVC_ROOT_V2
func TestW12KeyLocatedAsAWord(t *testing.T) {
	ts := "const app = new Crate()\nconst cfg = {}\nconst alt = process.env.SVC_ROOT_V2 || \"/v2\"\nfunction boot() {\n  cfg.root = process.env.SVC_ROOT || \"/svc\"\n}\nfunction serve() {\n  app.name(cfg.root)\n  app.get(\"/x\", h)\n  app.get(\"/y\", h)\n  app.boot(80)\n}\nboot()\nserve()\n"
	w11(t, []string{"Crate", "name"}, map[string]string{"src/a.ts": ts},
		map[string][]graph.Fact{"src/a.ts": {mountKey("/svc", "SVC_ROOT", 0), claim("GET", "/x", 9), claim("GET", "/y", 10)}},
		[]string{"GET /svc/x", "GET /svc/y"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-LINE-AMBIGUOUS": 0, "W11-PREFIX-VERIFIED": 1})
}

// 5: one decision row per fact, a line found for an expression target
func TestW12OneDecisionRowPerFact(t *testing.T) {
	hub := w12Hub("const ctx = \"/api\"", "ctx + \"/zeb\"")
	oneRowPerFact(t, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", 0)), 1)
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", 0)),
		[]string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-REF-RESOLVED": 1})
	src := "-- a\n-- b\nboot()\ntree(\"/a\", beta.rows)\ntree(\"/b\", beta.rows)\n"
	oneRowPerFact(t, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 0), mount("/b", "beta.rows", 99)), 2)
}

// 3.3: recall: a separator or an operator is no comment opener; two bytes that merely occur are no block pair
func TestW12FallbackOpenerRecall(t *testing.T) {
	src := "; a\n; b\nboot(); tree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.wbl", src), w12Claims("hub.wbl", mount("/a", "beta.rows", 3)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	src = "-- a\n-- b\nstart(*opts)\ntree(\"/a\", beta.rows)\nq = \"n(*)\"\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(--)": 1})
	// the concatenation operator of the fallback syntax
	src = "-- a\n-- b\nctx = \"/api\"\nboot()\ntree(ctx .. \"/zeb\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("ctx .. \"/zeb\"", "beta.rows", 5)),
		[]string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
}

// a lineless prefix of the service (no child) never lands on a request string
func TestW12LinelessPrefixIsNotPlacedOnARequest(t *testing.T) {
	hub := "import * as beta from './parts/beta'\nboot()\npushOut(\"/api/users\")\n"
	files := map[string]string{"hub.ts": hub, "parts/beta.ts": w11Beta}
	claims := map[string][]graph.Fact{"hub.ts": {{Kind: "mount", Target: "/api"}}, "parts/beta.ts": {claim("GET", "/:id", 2)}}
	w11(t, w12Words, files, claims, []string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

// a minified line of a fallback file is not lexed (the source limits hold for it too)
func TestW12MinifiedFallbackFileIsSkipped(t *testing.T) {
	long := strings.Repeat("x=1 ", 4000)
	src := "-- a\n-- b\nboot()\n" + long + "tree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

// cost: the reach of a fallback file reads the tree once, not once per fact
func TestW12FallbackReachCostIsLinear(t *testing.T) {
	run := func(nFiles int) time.Duration {
		files := w12Child()
		body := strings.Repeat("export const v = compute(1, 2, 3) // filler text filler text\n", 40)
		for i := 0; i < nFiles; i++ {
			files["lib/f"+itoaLine(i)+".ts"] = body
		}
		var b strings.Builder
		b.WriteString("-- hub\n-- fns\n")
		var facts []graph.Fact
		for i := 0; i < 20; i++ {
			ln := 3 + i*3
			b.WriteString("function fx" + itoaLine(i) + "(p) {\n  tree(\"/v" + itoaLine(i) + "\", beta.rows)\n}\n")
			facts = append(facts, mount("/v"+itoaLine(i), "beta.rows", ln+1))
		}
		for i := 0; i < 20; i++ {
			b.WriteString("fx" + itoaLine(i) + "(1)\n")
		}
		files["hub.qz"] = b.String()
		files["package.json"] = "{\"scripts\":{\"start\":\"zebrun hub.qz\"}}\n"
		st := time.Now()
		got := claimed(t, files, map[string][]graph.Fact{"hub.qz": facts, "parts/beta.ts": {claim("GET", "/:id", 2)}})
		if len(got) != 20 {
			t.Errorf("want 20 routes, got %d\n%s", len(got), strings.Join(lastLedger, "\n"))
		}
		return time.Since(st)
	}
	best := func(n int) time.Duration {
		d := run(n)
		if d2 := run(n); d2 < d {
			d = d2
		}
		return d
	}
	run(100)
	small, big := best(250), best(1000)
	if big > small*6 {
		t.Errorf("250 files took %v, 1000 took %v: not linear", small, big)
	}
}
