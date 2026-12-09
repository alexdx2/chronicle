package scan

import (
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
)

// Spec W12 B2-B4: mount facts in files no family lists (the fallback syntax), found without a usable line, and
// written as the code writes them. Every case runs under the shipped lexicon, lexicon.Stripped and
// lexicon.Poisoned(<the invented callee names>); the names and the extensions (.qz, .wbl) are invented.

var w12Words = []string{"tree", "fetch", "hang", "forge", "attachOld", "attachNew", "zebra", "boot", "serve", "withPrefix", "builder",
	"NewGroup", "Make", "mountScope", "factory", "group", "ctx", "cfg", "ApiV1", "api_prefix", "log", "sendIt", "start", "table"}

func w12Child() map[string]string { return map[string]string{"parts/beta.ts": w11Beta} }

// w12Files is the repository of a case: the child module and the file under test. A file no family lists is
// reached only when a manifest or a reached file names it (review 3.1): the package manifest runs it.
func w12Files(file, src string) map[string]string {
	f := w12Child()
	f[file] = src
	if strings.HasSuffix(file, ".qz") || strings.HasSuffix(file, ".wbl") {
		f["package.json"] = "{\"name\":\"zeb\",\"scripts\":{\"start\":\"zebrun " + file + "\"}}\n"
	}
	return f
}

func w12Claims(file string, mounts ...graph.Fact) map[string][]graph.Fact {
	return map[string][]graph.Fact{file: mounts, "parts/beta.ts": {claim("GET", "/:id", 2)}}
}

// 1. a fallback file: the comment opener `--` is chosen by the file, the attach statement is verified
func TestW12FallbackFileWithDashComments(t *testing.T) {
	src := "-- the hub of the zeb service\n-- boot comes first\nboot()\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(--)": 1})
}

// 1b. another invented extension and another opener
func TestW12FallbackFileWithSemicolonComments(t *testing.T) {
	src := "; the hub of the zeb service\n; boot comes first\nboot()\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.wbl", src), w12Claims("hub.wbl", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(;)": 1})
}

// 1c. a block comment pair is used only when both of its ends are in the file
func TestW12FallbackBlockComment(t *testing.T) {
	src := "{- the old attach\ntree(\"/old\", beta.rows)\n-}\nboot()\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/old", "beta.rows", 2), mount("/a", "beta.rows", 5)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED": 1, "W11-MOUNT-UNVERIFIED|path": 1})
}

// 2. a fact with no line (or one off the file) is found on the one statement that shows it
func TestW12LineFoundUniquely(t *testing.T) {
	src := "-- the hub of the zeb service\n-- boot comes first\nboot()\ntree(\"/a\", beta.rows)\n"
	for _, line := range []int{0, 99} {
		w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", line)),
			[]string{"GET /a/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W12-MOUNT-LINE-FOUND|-> 4": 1, "W11-MOUNT-VERIFIED": 1})
	}
	// a line off the statement: the stated line shows no such path, the code shows it elsewhere
	ts := "import * as beta from './parts/beta'\nboot()\nexport const table = [\n  \"/a\", beta.rows]\nboot(table)\nconst more = 2\nconst last = 3\n"
	w11(t, w12Words, w12Files("hub.ts", ts), w12Claims("hub.ts", mount("/a", "beta.rows", 7)),
		[]string{"GET /a/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 1, "W11-MOUNT-VERIFIED": 1})
	// a stated line that verifies is never moved
	w11(t, w12Words, w12Files("hub.ts", ts), w12Claims("hub.ts", mount("/a", "beta.rows", 4)),
		[]string{"GET /a/:id"}, map[string]int{"W12-MOUNT-LINE-FOUND": 0, "W11-MOUNT-VERIFIED": 1})
}

// 2b. two statements fit: nothing is guessed
func TestW12LineAmbiguous(t *testing.T) {
	ts := "import * as beta from './parts/beta'\nexport const t1 = [\n  \"/a\", beta.rows]\nexport const t2 = [\n  \"/a\", beta.rows]\nboot(t1, t2)\n"
	w11(t, w12Words, w12Files("hub.ts", ts), w12Claims("hub.ts", mount("/a", "beta.rows", 0)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-LINE-AMBIGUOUS": 1, "W12-MOUNT-LINE-FOUND": 0})
	src := "-- one\n-- two\nboot()\ntree(\"/a\", beta.rows)\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 0)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-LINE-AMBIGUOUS": 1})
}

const w12Table = "import * as beta from './parts/beta'\n%s\nexport const table = [\n  %s, beta.rows]\nboot(table)\n"

func w12Hub(decl, entry string) string {
	return strings.Replace(strings.Replace(w12Table, "%s", decl, 1), "%s", entry, 1)
}

// 3. `ctx + "/zeb"` with ctx a constant
func TestW12ExpressionWithConstant(t *testing.T) {
	hub := w12Hub("const ctx = \"/api\"", "ctx + \"/zeb\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", 4)),
		[]string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1, "W12-MOUNT-REF-PARTIAL": 0})
}

// 3b. `${cfg.root}/zeb` with root read from a config key that has a default
func TestW12InterpolationWithConfigDefault(t *testing.T) {
	decl := "const cfg = { root: process.env.ZEB_ROOT || \"/zr\" }"
	hub := w12Hub(decl, "`${cfg.root}/zeb`")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("${cfg.root}/zeb", "beta.rows", 4)),
		[]string{"GET /zr/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	// the environment file gives the key a second value: the reference is ambiguous, nothing is applied
	files := w12Files("hub.ts", hub)
	files[".env"] = "ZEB_ROOT=/ze\n"
	w11(t, w12Words, files, w12Claims("hub.ts", mount("${cfg.root}/zeb", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 0, "W8-PREFIX-ENV-AMBIGUOUS": 1})
}

// 3c. a bare constant as the whole target, and a constant joined to a path as the code writes it in a path call
func TestW12BareConstantAndJoinedPath(t *testing.T) {
	hub := w12Hub("const ApiV1 = \"/api/v1\"", "ApiV1")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ApiV1", "beta.rows", 4)),
		[]string{"GET /api/v1/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
	hub = w12Hub("const api_prefix = \"/zeb\"", "api_prefix + \"/chain-of-custody\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("api_prefix/chain-of-custody", "beta.rows", 4)),
		[]string{"GET /zeb/chain-of-custody/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 1})
}

// 3d. a reference nothing resolves: the literal part stays, no value is invented
func TestW12UnresolvedReferenceIsPartial(t *testing.T) {
	hub := w12Hub("", "ctxPath + \"/patients\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ctxPath + \"/patients\"", "beta.rows", 4)),
		[]string{"GET /patients/:id"}, map[string]int{"W12-MOUNT-REF-PARTIAL|ctxPath": 1, "W12-MOUNT-REF-RESOLVED": 0})
	// a target of references only, none resolved: nothing is attached
	hub = w12Hub("", "ApiV1")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ApiV1", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|ApiV1": 1, "W12-MOUNT-REF-PARTIAL": 0})
}

// 3e. the same expressions in a fallback file
func TestW12ExpressionInFallbackFile(t *testing.T) {
	src := "-- the hub of the zeb service\n-- boot comes first\nctx = \"/api\"\nboot()\ntree(ctx + \"/zeb\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("ctx + \"/zeb\"", "beta.rows", 5)),
		[]string{"GET /api/zeb/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED|syntax=fallback(--)": 1})
}

// N1. an attach in a comment of a fallback file: the opener the file chose hides it
func TestW12CommentedAttachInFallbackFile(t *testing.T) {
	src := "-- the old attach, kept for the record\n-- tree(\"/a\", beta.rows)\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 2)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|path": 1, "W11-MOUNT-VERIFIED": 0})
	// the same text with a file whose comment opener is another one: here `--` is no comment, the code is read
	src = "# the hub\n# the second line\n-- tree(\"/a\", beta.rows)\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 3)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(#)": 1})
}

// N2. an attach inside a function nothing calls: reach drops it, in a fallback file too
func TestW12UncalledAttachFunctionInFallbackFile(t *testing.T) {
	// no declaration word: `attachOld(p) { }` is a block call or a declaration, and nothing calls it (its own reason)
	src := "-- the hub\n-- the old attach\nattachOld(p) {\n  tree(\"/v0\", beta.rows)\n}\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/v0", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W12-MOUNT-REACH-AMBIGUOUS": 1, "W11-MOUNT-VERIFIED": 0})
	// a declaration word: an uncalled function is referenced by nothing
	src = "-- the hub\n-- the old attach\nfunction attachOld(p) {\n  tree(\"/v0\", beta.rows)\n}\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/v0", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNREACHED|referenced by nothing": 1, "W12-MOUNT-REACH-AMBIGUOUS": 0, "W11-MOUNT-VERIFIED": 0})
	// control: the function is called
	src = "-- the hub\n-- the new attach\nattachNew(p) {\n  tree(\"/v1\", beta.rows)\n}\nboot()\nattachNew(7)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/v1", "beta.rows", 4)),
		[]string{"GET /v1/:id"}, map[string]int{"W11-MOUNT-UNREACHED": 0, "W11-MOUNT-VERIFIED": 1})
	// control: the function is called from another file of the repository
	files := w12Files("hub.qz", "-- the hub\n-- the new attach\nattachNew(p) {\n  tree(\"/v1\", beta.rows)\n}\n")
	files["main.wbl"] = "; main\n; run\nattachNew(7)\nboot()\n"
	files["package.json"] = "{\"scripts\":{\"start\":\"zebrun hub.qz main.wbl\"}}\n"
	w11(t, w12Words, files, w12Claims("hub.qz", mount("/v1", "beta.rows", 4)),
		[]string{"GET /v1/:id"}, map[string]int{"W11-MOUNT-UNREACHED": 0, "W11-MOUNT-VERIFIED": 1})
}

// N3. a reference that resolves to an address is no path
func TestW12ReferenceResolvingToAHostIsDropped(t *testing.T) {
	hub := w12Hub("const hostBase = \"https://host\"", "hostBase")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("hostBase", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|no path": 1, "W12-MOUNT-REF-RESOLVED": 0})
	hub = w12Hub("const port = 8080", "port + \"/x\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("port + \"/x\"", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|no path": 1})
}

// N4. a literal fragment the statement does not show
func TestW12LiteralFragmentNotOnTheStatement(t *testing.T) {
	hub := w12Hub("const ctx = \"/api\"", "ctx + \"/other\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("ctx + \"/zeb\"", "beta.rows", 4)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|path": 1, "W12-MOUNT-REF-RESOLVED": 0})
}

// N5. `{id}` is a route parameter of the path, never a reference
func TestW12ParamIsNotAReference(t *testing.T) {
	hub := w12Hub("", "\"/zeb/{id}\"")
	w11(t, w12Words, w12Files("hub.ts", hub), w12Claims("hub.ts", mount("/zeb/{id}", "beta.rows", 4)),
		[]string{"GET /zeb/:id/:id"}, map[string]int{"W12-MOUNT-REF-RESOLVED": 0, "W12-MOUNT-REF-PARTIAL": 0, "W11-MOUNT-VERIFIED": 1})
}

// N6. a quote inside a word of a fallback file opens no string: the line is not swallowed
func TestW12ApostropheInAWordOfAFallbackFile(t *testing.T) {
	src := "-- don't mind this file\n-- it's a hub\nsay don't do it; tree(\"/a\", beta.rows) it's fine\nboot()\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 3)),
		[]string{"GET /a/:id"}, map[string]int{"W11-MOUNT-VERIFIED|syntax=fallback(--)": 1})
}

// a fallback file the lexicon cannot read as text stays unknown: nothing is verified in it
func TestW12BinaryFileIsNotRead(t *testing.T) {
	src := "-- hub\n-- hub\x00\ntree(\"/a\", beta.rows)\n"
	w11(t, w12Words, w12Files("hub.qz", src), w12Claims("hub.qz", mount("/a", "beta.rows", 3)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|not code the reader knows": 1})
}

// a file of a data extension is no fallback file
func TestW12NonCodeExtensionIsNotFallback(t *testing.T) {
	src := "# hub\n# hub\ntree(\"/a\", beta.rows)\n"
	// a document is refused by its class before its syntax is asked
	w11(t, w12Words, w12Files("hub.txt", src), w12Claims("hub.txt", mount("/a", "beta.rows", 3)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-FILE-CLASS": 1, "W11-MOUNT-VERIFIED": 0})
	// a data extension of the lexicon that no class refuses stays unknown: it is not read with the fallback syntax
	w11(t, w12Words, w12Files("hub.csv", src), w12Claims("hub.csv", mount("/a", "beta.rows", 3)),
		[]string{"GET /:id"}, map[string]int{"W11-MOUNT-VERIFIED": 0, "W11-MOUNT-UNVERIFIED|not code the reader knows": 1})
}

// B2: the fallback reading is linear in the size of the file
func TestW12FallbackFileIsLinear(t *testing.T) {
	dense := func(n int) map[string]string {
		var b strings.Builder
		b.WriteString("-- dense\n-- file\nboot()\n")
		for i := 0; i < n; i++ {
			b.WriteString("-- row\ntree(\"/r" + itoaLine(i) + "\", item" + itoaLine(i) + ") it's don't\n")
		}
		b.WriteString("tree(\"/a\", beta.rows)\n")
		return w12Files("hub.qz", b.String())
	}
	timeIt := func(n int) time.Duration {
		st := time.Now()
		claimed(t, dense(n), w12Claims("hub.qz", mount("/a", "beta.rows", 0)))
		return time.Since(st)
	}
	timeIt(200)
	best := func(n int) time.Duration {
		d := timeIt(n)
		for i := 0; i < 2; i++ {
			if d2 := timeIt(n); d2 < d {
				d = d2
			}
		}
		return d
	}
	small, big := best(750), best(3000)
	if big > small*9 {
		t.Errorf("750 statements took %v, 3000 took %v: not linear", small, big)
	}
}
