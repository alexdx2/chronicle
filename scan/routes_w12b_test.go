package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W12b: the shapes of BRIEF-W12b (C1..C6). Each has a positive case and a negative twin; names and extensions are
// invented, and every case runs under the shipped lexicon, lexicon.Stripped and lexicon.Poisoned.

// c1 runs the table shape of w12Hub: the code writes entry, the fact says target.
func c1(t *testing.T, decl, entry, target string, want []string, rows map[string]int) {
	t.Helper()
	hub := w12Hub(decl, entry)
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount(target, "beta.rows", 4)), want, rows)
}

// C1: the path is what the code's expression says, not the model's text
func TestW12bC1CodeExpressionIsTheEvidence(t *testing.T) {
	cfg := "const cfg = { root: \"/api\" }\nconst base = cfg.root"
	// the model writes the reference the code reaches through a local
	c1(t, cfg, "base + \"/zeb\"", "cfg.root + \"/zeb\"", []string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	c1(t, cfg, "`${base}/zeb`", "${cfg.root}/zeb", []string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// a bare constant, the model's target is the constant's name
	c1(t, "const ROOT_CONST = \"/zr\"", "ROOT_CONST", "ROOT_CONST", []string{"GET /zr/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// "/" + CONST: the slash is written by the code, the model's text names the whole path
	c1(t, "const SEG_CONST = \"zeb\"", "\"/\" + SEG_CONST", "/zeb", []string{"GET /zeb/:id"}, nil)

	// negative twins: the code's expression and the model's literal fragment disagree
	c1(t, cfg, "base + \"/zed\"", "cfg.root + \"/zeb\"", []string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED": 1, "W12-MOUNT-REF-RESOLVED": 0})
	// an unrelated string next to the path is not the path
	c1(t, "const other = \"/zz\"", "other", "/zeb", []string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED": 1})
	// a constant nothing resolves
	c1(t, "const ROOT_CONST = pickRoot()", "ROOT_CONST", "ROOT_CONST", []string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED": 1})
}

// C2: the stated line is a few lines off and shows neither the path nor the reference
func TestW12bC2SearchRunsOnEveryNotShown(t *testing.T) {
	var b strings.Builder
	b.WriteString("import * as beta from './parts/beta'\nboot()\n")
	for i := 0; i < 5; i++ {
		b.WriteString("const pad" + itoaLine(i) + " = " + itoaLine(i) + "\n")
	}
	b.WriteString("const ctx = \"/api\"\nexport const table = [\n  ctx + \"/zeb\", beta.rows]\nboot(table)\n")
	src := b.String() // the statement is at lines 9..10
	for _, line := range []int{3, 5, 12, 15} {
		w11(t, w12Words, w12Files("hub.ts", src), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", line)),
			[]string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-REF-RESOLVED": 1})
	}
	// twins: two statements that show it, or none
	two := src + "export const table2 = [\n  ctx + \"/zeb\", beta.rows]\nboot(table2)\n"
	w11(t, w12Words, w12Files("hub.ts", two), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", 5)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-LINE-AMBIGUOUS": 1, "W12-MOUNT-LINE-FOUND": 0})
	w11(t, w12Words, w12Files("hub.ts", src), w12Claims("hub.ts", mount("ctx + \"/nope\"", "beta.rows", 5)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED": 1, "W11-MOUNT-VERIFIED": 0})
}

// C3: a bare word written as a string literal is a literal segment
func TestW12bC3BareWordIsALiteralSegment(t *testing.T) {
	src := "-- hub\n-- zeb\nboot()\ntree(\"zeb\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("zeb", "beta.rows", 4)),
		[]string{"GET /zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 0, "W11-MOUNT-VERIFIED": 1})
	hub := w12Hub("", "\"zeb\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("zeb", "beta.rows", 4)),
		[]string{"GET /zeb/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// twin: the word is a name the code never binds, and the string is another word
	src = "-- hub\n-- zeb\nboot()\ntree(zeb, beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("zeb", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
	src = "-- hub\n-- zeb\nboot()\ntree(\"zed\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("zeb", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

const w12bLocal = "const ctx = \"/api\"\nfunction boot() {\n  %s\n  child.get(\"/x\", h)\n}\nboot()\n"

func w12bFacts(file string, m graph.Fact, site int) map[string][]graph.Fact {
	return map[string][]graph.Fact{file: {m, claim("GET", "/x", site)}}
}

// C4: the statement declares the child itself
func TestW12bC4StatementDeclaresTheChild(t *testing.T) {
	// a typed local (a clike family)
	java := "class Hub {\n  void boot() {\n    Router child = factory(ctx + \"/zeb\");\n    child.get(\"/x\", h);\n  }\n  static String ctx = \"/api\";\n}\n"
	w11(t, w12Words, map[string]string{"Hub.java": java},
		w12bFacts("Hub.java", mount("ctx + \"/zeb\"", "child", 3), 4), []string{"GET /api/zeb/x"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// an untyped local with a short declaration
	src := strings.Replace(w12bLocal, "%s", "const child = group(ctx + \"/zeb\")", 1)
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("ctx + \"/zeb\"", "child", 3), 4), []string{"GET /api/zeb/x"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// twin: a typed local that no route is registered on is an empty child
	java = "class Hub {\n  void boot() {\n    Router child = factory(ctx + \"/zeb\");\n    other.get(\"/x\", h);\n  }\n  static String ctx = \"/api\";\n}\n"
	w11(t, w12Words, map[string]string{"Hub.java": java},
		w12bFacts("Hub.java", mount("ctx + \"/zeb\"", "child", 3), 4), []string{"GET /x"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
	// an attribute assignment whose receiver is the child
	src = strings.Replace(w12bLocal, "%s", "child.path = \"/zeb\"", 1)
	src = strings.Replace(src, "function boot() {", "const child = makeReg()\nfunction boot() {", 1)
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "child", 4), 5), []string{"GET /zeb/x"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
	// twin: the assigned value is no path
	src = strings.Replace(w12bLocal, "%s", "child.path = \"zeb.example.io\"", 1)
	src = strings.Replace(src, "function boot() {", "const child = makeReg()\nfunction boot() {", 1)
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "child", 4), 5), []string{"GET /x"}, map[string]int{"W11-MOUNT-VERIFIED": 0})
}

// C5: the strings of a fallback file are visible to shownText (a declaration or an assignment in front of them)
func TestW12bC5FallbackFileStrings(t *testing.T) {
	run := func(stmt, target string, want []string, verified int) {
		t.Helper()
		src := "-- hub\n-- zeb\nboot()\n" + stmt + "\n"
		w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount(target, "beta.rows", 4)), want,
			map[string]int{"W11-MOUNT-VERIFIED": verified})
	}
	run("local x = Make(\"/zeb\", \"v1\", beta.rows)", "/zeb", []string{"GET /zeb/:id"}, 1)
	run("beta.rows.path = \"/zeb\"", "/zeb", []string{"GET /zeb/:id"}, 1)
	// twins: the string that is shown is another one
	run("local x = Make(\"/zed\", \"v1\", beta.rows)", "/zeb", []string{"GET /:id"}, 0)
	run("beta.rows.path = \"/zed\"", "/zeb", []string{"GET /:id"}, 0)
	// an assignment of a value that is no path
	run("beta.rows.path = \"zeb.example.io\"", "/zeb", []string{"GET /:id"}, 0)
}

// C6: a literal mount argument in a callback group: the callback's region is the child
func TestW12bC6CallbackGroup(t *testing.T) {
	src := "const root = makeReg()\nfunction boot() {\n  group(root, \"/zeb\", (g) => {\n    g.get(\"/x\", h)\n  })\n}\nboot()\n"
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "root", 3), 4), []string{"GET /zeb/x"}, map[string]int{"W11-MOUNT-CONFIRMED": 1, "W11-MOUNT-UNVERIFIED": 0})
	// a block body instead of a function literal
	src = "const root = makeReg()\nfunction boot() {\n  group(root, \"/zeb\", function (g) {\n    g.get(\"/x\", h)\n  })\n}\nboot()\n"
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "root", 3), 4), []string{"GET /zeb/x"}, map[string]int{"W11-MOUNT-UNVERIFIED": 0})
	// twin: the literal of the call is another path than the fact's
	src = "const root = makeReg()\nfunction boot() {\n  group(root, \"/zed\", (g) => {\n    g.get(\"/x\", h)\n  })\n}\nboot()\n"
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "root", 3), 4), []string{"GET /zed/x"}, map[string]int{"W11-MOUNT-UNVERIFIED": 1, "W11-MOUNT-CONFIRMED": 0})
	// twin: a plain call with a string after the receiver is no group: the string before the anchor is the path
	src = "const root = makeReg()\nfunction boot() {\n  group(root, \"/zeb\", cb)\n}\nboot()\n"
	w11(t, w12Words, map[string]string{"hub.ts": src},
		w12bFacts("hub.ts", mount("/zeb", "root", 3), 4), nil, map[string]int{"W11-MOUNT-VERIFIED": 0, "W11-MOUNT-CONFIRMED": 0})
}

// B3/B4 are not a clike-family matter: a family with its own concatenation operator and reference separators
func TestW12bExpressionInAnotherFamily(t *testing.T) {
	py := "import beta\nzbase = \"/api\"\ntable = [\n    zbase + \"/zeb\", beta.rows]\nboot(table)\n"
	files := map[string]string{"hub.py": py, "beta.py": "rows = makeReg()\nrows.get(\"/:id\", h)\n"}
	claims := map[string][]graph.Fact{"hub.py": {mount("zbase + \"/zeb\"", "beta.rows", 0)}, "beta.py": {claim("GET", "/:id", 2)}}
	w11(t, w12Words, files, claims, []string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-REF-RESOLVED": 1})
	// twin: the statement writes another path (W12f F6: a located fact is held to the test a fact with a line gets, so a
	// path whose tail IS shown is trimmed to the tail, as it is at a stated line; here no tail of the fact is shown)
	files["hub.py"] = strings.Replace(strings.Replace(py, "/api", "/other", 1), "/zeb", "/zed", 1)
	claims["hub.py"] = []graph.Fact{mount("/api/zeb", "beta.rows", 0)}
	w11(t, w12Words, files, claims, []string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0, "W12-MOUNT-LINE-NOT-FOUND": 1, "W12-MOUNT-REF-RESOLVED": 0})
}
