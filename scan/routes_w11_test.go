package scan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// Spec W11 B2-B5: mount facts of the model are claims the code must show. Every case runs under the shipped
// lexicon, lexicon.Stripped and lexicon.Poisoned(<the invented callee names>); the names are invented.

func mount(target, to string, line int) graph.Fact {
	return graph.Fact{Kind: "mount", Target: target, To: to, Line: line}
}

func mountKey(target, key string, line int) graph.Fact {
	return graph.Fact{Kind: "mount", Target: target, Key: key, Line: line}
}

// ledgerCount counts the rows of the last run with this code (and this fragment of the row).
func ledgerCount(code, fragment string) int {
	n := 0
	for _, r := range lastLedger {
		if strings.Contains(r, " "+code+" ") && strings.Contains(r, fragment) {
			n++
		}
	}
	return n
}

// w11 runs one case under the three lexicons: the endpoints must be exactly want, and every code of rows must have
// that many ledger rows (a fragment after "|" narrows the row).
func w11(t *testing.T, words []string, files map[string]string, claims map[string][]graph.Fact, want []string, rows map[string]int) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := claimed(t, files, claims)
		w := append([]string{}, want...)
		sort.Strings(w)
		if strings.Join(got, "\n") != strings.Join(w, "\n") {
			t.Errorf("endpoints:\n got %q\nwant %q\nledger:\n  %s", got, w, strings.Join(lastLedger, "\n  "))
		}
		for spec, n := range rows {
			code, frag, _ := strings.Cut(spec, "|")
			if c := ledgerCount(code, frag); c != n {
				t.Errorf("ledger rows %s (%q): got %d want %d\nledger:\n  %s", code, frag, c, n, strings.Join(lastLedger, "\n  "))
			}
		}
	})
}

const w11Hub = "import * as beta from './parts/beta'\nboot()\ntree([\"/a\", [\n  \"/b\", [\n    \"/c\", beta.rows]]])\n"
const w11Beta = "export const rows = makeReg()\nrows.get(\"/:id\", h)\n"

func w11Files() map[string]string {
	return map[string]string{"hub.ts": w11Hub, "parts/beta.ts": w11Beta}
}

var w11Words = []string{"tree", "fetch", "hang", "useBase", "group", "attachOld", "forge"}

func w11Claims(target, to string, line int) map[string][]graph.Fact {
	return map[string][]graph.Fact{"hub.ts": {mount(target, to, line)}, "parts/beta.ts": {claim("GET", "/:id", 2)}}
}

// w11HubTable lists the same nested pieces as a value, which no call of the engine reads as a mount: the fact is the
// only thing that attaches the child (line 5 holds the child).
const w11HubTable = "import * as beta from './parts/beta'\nexport const table = [\n  \"/a\", [\n    \"/b\", [\n      \"/c\", beta.rows]]]\nboot(table)\n"

func w11FilesTable() map[string]string {
	return map[string]string{"hub.ts": w11HubTable, "parts/beta.ts": w11Beta}
}

// 1. nested brackets: the engine reads the call as a mount whose prefix it cannot resolve; the verified path fills it
func TestW11NestedBrackets(t *testing.T) {
	w11(t, w11Words, w11Files(), w11Claims("/a/b/c", "beta.rows", 5), []string{"GET /a/b/c/:id"},
		map[string]int{"W11-MOUNT-PREFIX-FILLED": 1, "W11-MOUNT-VERIFIED": 0})
}

// 1b. nested brackets in a value the engine reads no mount in: the fact adds the mount
func TestW11NestedBracketsOfAValue(t *testing.T) {
	w11(t, w11Words, w11FilesTable(), w11Claims("/a/b/c", "beta.rows", 5), []string{"GET /a/b/c/:id"},
		map[string]int{"W11-MOUNT-VERIFIED": 1})
}

// 2. a gap in the middle: nothing is attached, the child stays where the engine put it
func TestW11GapIsUnverified(t *testing.T) {
	w11(t, w11Words, w11Files(), w11Claims("/a/x/c", "beta.rows", 5), []string{"GET /:id"},
		map[string]int{"W11-MOUNT-UNVERIFIED|path": 1})
	w11(t, w11Words, w11FilesTable(), w11Claims("/a/x/c", "beta.rows", 5), []string{"GET /:id"},
		map[string]int{"W11-MOUNT-UNVERIFIED|path": 1})
}

// 3. an unshown front part is trimmed
func TestW11FrontPartIsTrimmed(t *testing.T) {
	w11(t, w11Words, w11FilesTable(), w11Claims("/svc/a/b/c", "beta.rows", 5), []string{"GET /a/b/c/:id"},
		map[string]int{"W11-MOUNT-TRIMMED": 1})
}

// 4. an invented child, and a bare child declared in two units
func TestW11InventedAndAmbiguousChild(t *testing.T) {
	w11(t, w11Words, w11Files(), w11Claims("/a/b/c", "gamma.rows", 5), []string{"GET /:id"},
		map[string]int{"W11-MOUNT-UNVERIFIED|child": 1})
	files := map[string]string{
		"hub/package.json": "{\"name\":\"hub\"}\n",
		"hub/src/hub.ts":   "boot()\ntree([\"/a\", rows])\n",
		"u1/package.json":  "{\"name\":\"u1\"}\n",
		"u1/src/x.ts":      "export const rows = makeReg()\nrows.get(\"/:id\", h)\n",
		"u2/package.json":  "{\"name\":\"u2\"}\n",
		"u2/src/x.ts":      "export const rows = makeReg()\nrows.get(\"/:id\", h)\n",
	}
	claims := map[string][]graph.Fact{"hub/src/hub.ts": {mount("/a", "rows", 2)}, "u1/src/x.ts": {claim("GET", "/:id", 2)}}
	w11(t, w11Words, files, claims, []string{"GET /:id", "GET /:id"}, map[string]int{"W11-MOUNT-CHILD-AMBIGUOUS": 1})
}

// 5. a mount line inside a function nothing calls
func TestW11UnreachedMountLine(t *testing.T) {
	files := map[string]string{
		"src/main.ts": "const app = new Crate()\napp.get(\"/live\", h)\napp.boot(80)\n",
		"src/old.ts":  "import * as beta from './beta'\nexport function attachOld(p) {\n  tree([\"/v0\", beta.rows])\n}\n",
		"src/beta.ts": "export const rows = makeReg()\nrows.get(\"/items/:id\", h)\n",
	}
	claims := map[string][]graph.Fact{"src/old.ts": {mount("/v0", "beta.rows", 3)}, "src/beta.ts": {claim("GET", "/items/:id", 2)}}
	// the child's own route is the engine's; the unreached mount line attaches nothing under /v0
	w11(t, w11Words, files, claims, []string{"GET /items/:id", "GET /live"},
		map[string]int{"W11-MOUNT-UNREACHED": 1, "W11-MOUNT-VERIFIED": 0})
}

// 6. precedence: the engine wins; a prefix the code did not resolve is filled
func TestW11Precedence(t *testing.T) {
	files := map[string]string{
		"src/main.ts": "import { rows } from './beta'\nconst srv = new Crate()\nsrv.boot(80)\nsrv.hang(\"/p\", rows)\nshim(\"/q\" + rows)\n",
		"src/beta.ts": "export function rows(r) {\n  r.get(\"/items\", h)\n}\n",
	}
	claims := map[string][]graph.Fact{"src/main.ts": {mount("/q", "rows", 5)}, "src/beta.ts": {claim("GET", "/items", 2)}}
	w11(t, []string{"hang"}, files, claims, []string{"GET /p/items"}, map[string]int{"W11-MOUNT-CONFLICT": 1})

	files = map[string]string{
		"src/main.ts": "import { rows } from './beta'\nconst srv = new Crate()\nsrv.boot(80)\nsrv.hang(base + \"/s\", rows)\n",
		"src/beta.ts": "export function rows(r) {\n  r.get(\"/items\", h)\n}\n",
	}
	claims = map[string][]graph.Fact{"src/main.ts": {mount("/g/s", "rows", 4)}, "src/beta.ts": {claim("GET", "/items", 2)}}
	w11(t, []string{"hang"}, files, claims, []string{"GET /s/items"}, map[string]int{"W11-MOUNT-PREFIX-FILLED": 1})
	// the same with the whole path written: the engine's own unresolved mount gets it
	files["src/main.ts"] = "import { rows } from './beta'\nconst srv = new Crate()\nsrv.boot(80)\nsrv.hang(base + \"/s\", rows)\n"
	claims["src/main.ts"] = []graph.Fact{mount("/s", "rows", 4)}
	w11(t, []string{"hang"}, files, claims, []string{"GET /s/items"}, map[string]int{"W11-MOUNT-PREFIX-FILLED": 1})
}

// claimedCfg is claimed with a step that changes the configuration the repository gives (a prefix the engine
// composes from a document, for instance).
func claimedCfg(t *testing.T, files map[string]string, claims map[string][]graph.Fact, mod func(*graph.ConfigHosts), opts ...string) []string {
	t.Helper()
	opt := strings.Join(opts, ",")
	t.Helper()
	root, names := writeFixture(t, files)
	cfg, _ := ReadConfigHosts(root, names)
	if mod != nil {
		mod(cfg)
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "w11.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	g := newGraphT(t, s)
	g.SetConfigHosts("demo", cfg)
	rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
	var fps []string
	for fp := range claims {
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	if strings.Contains(opt, "reverse") {
		for i, j := 0, len(fps)-1; i < j; i, j = i+1, j-1 {
			fps[i], fps[j] = fps[j], fps[i]
		}
	}
	for _, fp := range fps {
		b, _ := json.Marshal(claims[fp])
		if _, err := g.SaveFileExtraction(rev, "demo", fp, "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.ResolveExtractions("demo", rev); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(opt, "twice") {
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
	}
	lastLedger = nil
	for _, r := range g.Ledger().Rows() {
		lastLedger = append(lastLedger, r.Outcome+" "+r.Code+" "+r.File+":"+itoaLine(r.Line)+" "+r.Detail)
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	var out []string
	for _, e := range edges {
		if e.Active {
			k := strings.TrimPrefix(e.ToNodeKey, "contract:endpoint:demo:")
			i := strings.Index(k, ":")
			out = append(out, strings.ToUpper(k[:i])+" "+k[i+1:])
		}
	}
	sort.Strings(out)
	return out
}

// w11Cfg is w11 with a configuration step.
func w11Cfg(t *testing.T, words []string, files map[string]string, claims map[string][]graph.Fact, mod func(*graph.ConfigHosts), want []string, rows map[string]int) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := claimedCfg(t, files, claims, mod)
		w := append([]string{}, want...)
		sort.Strings(w)
		if strings.Join(got, "\n") != strings.Join(w, "\n") {
			t.Errorf("endpoints:\n got %q\nwant %q\nledger:\n  %s", got, w, strings.Join(lastLedger, "\n  "))
		}
		for spec, n := range rows {
			code, frag, _ := strings.Cut(spec, "|")
			if c := ledgerCount(code, frag); c != n {
				t.Errorf("ledger rows %s (%q): got %d want %d\nledger:\n  %s", code, frag, c, n, strings.Join(lastLedger, "\n  "))
			}
		}
	})
}

// 7. a prefix read from a key
const w11Svc = "const app = new Crate()\nconst cfg = {}\nfunction boot() {\n  cfg.root = process.env.SVC_ROOT || \"/svc\"\n}\nfunction serve() {\n  app.name(cfg.root)\n  app.get(\"/x\", h)\n  app.get(\"/y\", h)\n  app.boot(80)\n}\nboot()\nserve()\n"
const w11SvcUnused = "const app = new Crate()\nconst cfg = {}\nfunction boot() {\n  cfg.root = process.env.SVC_ROOT || \"/svc\"\n}\nfunction serve() {\n  app.get(\"/x\", h)\n  app.get(\"/y\", h)\n  app.boot(80)\n}\nboot()\nserve()\n"

func w11SvcClaims(file, target string) map[string][]graph.Fact {
	return map[string][]graph.Fact{file: {mountKey(target, "SVC_ROOT", 4), claim("GET", "/x", 8), claim("GET", "/y", 9)}}
}

func TestW11KeyPrefix(t *testing.T) {
	words := []string{"Crate", "name"}
	w11(t, words, map[string]string{"src/a.ts": w11Svc}, w11SvcClaims("src/a.ts", "/svc"),
		[]string{"GET /svc/x", "GET /svc/y"}, map[string]int{"W11-PREFIX-VERIFIED": 1})
	// the environment file says another value
	w11(t, words, map[string]string{"src/a.ts": w11Svc, "src/.env": "SVC_ROOT=/other\n"}, w11SvcClaims("src/a.ts", "/svc"),
		[]string{"GET /x", "GET /y"}, map[string]int{"W8-PREFIX-ENV-AMBIGUOUS|key SVC_ROOT": 1})
	// the fact states another path than the code says
	w11(t, words, map[string]string{"src/a.ts": w11Svc}, w11SvcClaims("src/a.ts", "/wrong"),
		[]string{"GET /x", "GET /y"}, map[string]int{"W11-PREFIX-UNVERIFIED|code says /svc": 1})
	// the name the read is assigned to is used nowhere else
	w11(t, words, map[string]string{"src/a.ts": w11SvcUnused}, w11SvcClaims("src/a.ts", "/svc"),
		[]string{"GET /x", "GET /y"}, map[string]int{"W11-PREFIX-UNVERIFIED|unused": 1})
}

// 7. a monorepo: each unit has its own environment file and gets its own prefix
func TestW11KeyPrefixPerUnit(t *testing.T) {
	files := map[string]string{
		"a/package.json": "{\"name\":\"a\"}\n", "a/src/main.ts": strings.ReplaceAll(w11Svc, "/svc", "/ua"), "a/.env": "SVC_ROOT=/ua\n",
		"b/package.json": "{\"name\":\"b\"}\n", "b/src/main.ts": strings.ReplaceAll(w11Svc, "/svc", "/ub"), "b/.env": "SVC_ROOT=/ub\n",
	}
	claims := map[string][]graph.Fact{
		"a/src/main.ts": {mountKey("/ua", "SVC_ROOT", 4), claim("GET", "/x", 8)},
		"b/src/main.ts": {mountKey("/ub", "SVC_ROOT", 4), claim("GET", "/y", 9)},
	}
	w11(t, []string{"Crate", "name"}, files, claims, []string{"GET /ua/x", "GET /ua/y", "GET /ub/x", "GET /ub/y"}, map[string]int{"W11-PREFIX-VERIFIED": 2})
}

// 8. a prefix the engine composes for the unit stands against the model's
func TestW11EngineContextPrefix(t *testing.T) {
	engine := func(c *graph.ConfigHosts) {
		c.AddRoutePrefix(graph.RoutePrefix{Framework: "engine", Layer: graph.RouteLayerContext, Dir: ".", Prefix: "/e"})
	}
	src := func(base string) string {
		return "const app = new Crate()\napp.tune(\"" + base + "\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	}
	claims := func(base string) map[string][]graph.Fact {
		return map[string][]graph.Fact{"src/a.ts": {mount(base, "", 2), claim("GET", "/x", 3)}}
	}
	w11Cfg(t, []string{"Crate"}, map[string]string{"src/a.ts": src("/e")}, claims("/e"), engine, []string{"GET /e/x"}, map[string]int{"W11-MOUNT-CONFIRMED": 1})
	w11Cfg(t, []string{"Crate"}, map[string]string{"src/a.ts": src("/m")}, claims("/m"), engine, []string{"GET /e/x"}, map[string]int{"W11-PREFIX-CONFLICT": 1})
}

// 9. a literal prefix is the unit's; a prefix on a line that opens a block is the block's
func TestW11LiteralAndBlock(t *testing.T) {
	lit := "const app = new Crate()\napp.mark(\"/lit\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": lit},
		map[string][]graph.Fact{"src/a.ts": {mount("/lit", "", 2), claim("GET", "/x", 3)}},
		[]string{"GET /lit/x"}, map[string]int{"W11-PREFIX-VERIFIED": 1})
	// a call of the lexicon's own prefix words is already read by the engine: the fact confirms, never doubles
	known := "const app = new Crate()\napp.useBase(\"/lit\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": known},
		map[string][]graph.Fact{"src/a.ts": {mount("/lit", "", 2), claim("GET", "/x", 3)}},
		[]string{"GET /lit/x"}, map[string]int{"W11-MOUNT-CONFIRMED": 1, "W11-PREFIX-VERIFIED": 0})
	// the same call by a name the lexicon does not know: the engine composes nothing from it, the fact is the evidence
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": strings.ReplaceAll(known, "useBase", "mark")},
		map[string][]graph.Fact{"src/a.ts": {mount("/lit", "", 2), claim("GET", "/x", 3)}},
		[]string{"GET /lit/x"}, map[string]int{"W11-PREFIX-VERIFIED": 1, "W11-MOUNT-CONFIRMED": 0})
	blk := "const r = new Crate()\nr.boot(80)\ngroup(\"/blk\", () => {\n  r.get(\"/x\", h)\n})\nr.get(\"/y\", h)\n"
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": blk},
		map[string][]graph.Fact{"src/a.ts": {mount("/blk", "", 3), claim("GET", "/x", 4), claim("GET", "/y", 6)}},
		[]string{"GET /blk/x", "GET /y"}, map[string]int{"W11-MOUNT-VERIFIED": 1})
}

// 10. a verified mount puts the child under the path; an unverified one changes nothing
func TestW11MountedChildIsServedUnderTheFact(t *testing.T) {
	files := map[string]string{
		"hub.ts":        "import * as beta from './parts/beta'\nboot()\ntree([\"/v\", beta.rows])\n",
		"parts/beta.ts": "export const rows = makeReg()\nrows.get(\"/items/:id\", h)\n",
	}
	claims := func(target string) map[string][]graph.Fact {
		return map[string][]graph.Fact{"hub.ts": {mount(target, "beta.rows", 3)}, "parts/beta.ts": {claim("GET", "/items/:id", 2)}}
	}
	w11(t, w11Words, files, claims("/v"), []string{"GET /v/items/:id"}, map[string]int{"W11-MOUNT-PREFIX-FILLED": 1})
	// absence: an unverified mount changes nothing, the child stays where the engine put it
	w11(t, w11Words, files, claims("/zz"), []string{"GET /items/:id"}, map[string]int{"W11-MOUNT-UNVERIFIED|path": 1, "W11-MOUNT-VERIFIED": 0, "W11-MOUNT-PREFIX-FILLED": 0})
}

// 11. containment: a claim that holds the whole chain of its holder keeps its path; the composition is the chain
// plus the site's own path
func TestW11Containment(t *testing.T) {
	src := "const r = new Crate()\nr.boot(80)\nfunction leafFn(g) {\n  g.get(\"/saved\", h)\n}\nshim(\"/v1/t\" + leafFn)\n"
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": src},
		map[string][]graph.Fact{"src/a.ts": {mount("/v1/t", "leafFn", 6), claim("GET", "/v1/t/saved", 4)}},
		[]string{"GET /v1/t/saved"}, map[string]int{"W11-JOIN-CONTAINED": 1})
	// a legitimate repeat: the site writes the prefix again
	rep := "const r = new Crate()\nr.boot(80)\nfunction leafFn(g) {\n  g.get(\"/u/:id\", h)\n}\nshim(\"/u\" + leafFn)\n"
	w11(t, []string{"Crate"}, map[string]string{"src/a.ts": rep},
		map[string][]graph.Fact{"src/a.ts": {mount("/u", "leafFn", 6), claim("GET", "/u/:id", 4)}},
		[]string{"GET /u/u/:id"}, nil)
}

// 12. a claim anchored on the line of a verified mount names the mount
func TestW11MountLineIsNoRoute(t *testing.T) {
	hub := "import * as beta from './parts/beta'\nconst r = new Crate()\nr.boot(80)\ntree([\"/a\", [\"/b\",\n  [\"/c\", beta.rows]]], () => 1)\ncache.get(key)\n"
	files := map[string]string{"hub.ts": hub, "parts/beta.ts": w11Beta}
	claims := map[string][]graph.Fact{"hub.ts": {mount("/a/b/c", "beta.rows", 5), claim("ANY", "/a/b/c", 5)}, "parts/beta.ts": {claim("GET", "/:id", 2)}}
	w11(t, []string{"Crate", "tree", "fetch"}, files, claims, []string{"GET /a/b/c/:id"},
		map[string]int{"W10-EP-PREFIX-AS-ROUTE": 1})
}

// 13. a mount fact in a test file
func TestW11FileClass(t *testing.T) {
	files := map[string]string{"spec/hub_test.ts": w11Hub, "parts/beta.ts": w11Beta}
	claims := map[string][]graph.Fact{"spec/hub_test.ts": {mount("/a/b/c", "beta.rows", 5)}}
	w11(t, w11Words, files, claims, []string{"GET /:id"}, map[string]int{"W11-MOUNT-FILE-CLASS": 1})
}

// 14. one child mounted on two lines is served twice; two prefixes on one line are applied neither
func TestW11TwoLinesAndTwoPrefixes(t *testing.T) {
	hub := "import * as beta from './parts/beta'\nboot()\ntree([\"/v1\", [\"/x\", beta.rows]])\nboot()\nboot()\nboot()\nboot()\nboot()\ntree([\"/v2\", [\"/x\", beta.rows]])\n"
	claims := map[string][]graph.Fact{"hub.ts": {mount("/v1/x", "beta.rows", 3), mount("/v2/x", "beta.rows", 9)}, "parts/beta.ts": {claim("GET", "/:id", 2)}}
	w11(t, w11Words, map[string]string{"hub.ts": hub, "parts/beta.ts": w11Beta}, claims,
		[]string{"GET /v1/x/:id", "GET /v2/x/:id"}, map[string]int{"W11-MOUNT-PREFIX-FILLED": 2})
	one := "import * as beta from './parts/beta'\nboot()\ntree([\"/v1\", [\"/y\", beta.rows]], [\"/v2\", [\"/z\", beta.rows]])\n"
	claims = map[string][]graph.Fact{"hub.ts": {mount("/v1/y", "beta.rows", 3), mount("/v2/z", "beta.rows", 3)}, "parts/beta.ts": {claim("GET", "/:id", 2)}}
	w11(t, w11Words, map[string]string{"hub.ts": one, "parts/beta.ts": w11Beta}, claims, []string{"GET /:id"}, map[string]int{"W8-MOUNT-AMBIGUOUS": 2})
}

// mountRows counts the ledger rows of the last run that are about a mount fact.
func mountRows() int {
	n := 0
	for _, r := range lastLedger {
		f := strings.Fields(r)
		if len(f) > 1 && (strings.HasPrefix(f[1], "W11-MOUNT-") || strings.HasPrefix(f[1], "W11-PREFIX-")) || strings.Contains(r, " W8-MOUNT-AMBIGUOUS ") && strings.Contains(r, "two prefixes") {
			n++
		}
	}
	return n
}

// 15. the order of the files and a second resolve change nothing; one row per mount fact
func TestW11Determinism(t *testing.T) {
	hub := "import * as beta from './parts/beta'\nboot()\ntree([\"/v1\", [\"/x\", beta.rows]])\nboot()\nboot()\nboot()\nboot()\nboot()\ntree([\"/v2\", [\"/x\", beta.rows]])\n"
	files := map[string]string{"hub.ts": hub, "parts/beta.ts": w11Beta}
	claims := map[string][]graph.Fact{"hub.ts": {mount("/v1/x", "beta.rows", 3), mount("/v2/x", "beta.rows", 9), mount("/nope", "beta.rows", 3)},
		"parts/beta.ts": {claim("GET", "/:id", 2)}}
	threeLexicons(t, w11Words, func(t *testing.T) {
		base := claimedCfg(t, files, claims, nil)
		if mountRows() != 3 {
			t.Fatalf("want one row per mount fact (3), got %d:\n  %s", mountRows(), strings.Join(lastLedger, "\n  "))
		}
		for _, opt := range [][]string{{"reverse"}, {"twice"}, {"reverse", "twice"}} {
			got := claimedCfg(t, files, claims, nil, opt...)
			if strings.Join(got, "\n") != strings.Join(base, "\n") {
				t.Errorf("%v: got %q want %q", opt, got, base)
			}
			if mountRows() != 3 {
				t.Errorf("%v: want one row per mount fact (3), got %d:\n  %s", opt, mountRows(), strings.Join(lastLedger, "\n  "))
			}
		}
	})
}

// 16. the mount file is unchanged and only the child is read again: the mount applies from the stored reading
func TestW11Incremental(t *testing.T) {
	threeLexicons(t, w11Words, func(t *testing.T) {
		files := w11Files()
		root, names := writeFixture(t, files)
		s, err := store.Open(filepath.Join(t.TempDir(), "w11inc.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		paths.SetProjectRoot(root)
		t.Cleanup(func() { paths.SetProjectRoot("") })
		claims := w11Claims("/a/b/c", "beta.rows", 5)
		run := func(only ...string) (*graph.Graph, []string) {
			cfg, _ := ReadConfigHosts(root, names)
			g := newGraphT(t, s)
			g.SetConfigHosts("demo", cfg)
			rev, _ := s.CreateRevision("demo", "s", "", "manual", "full", "{}")
			for _, fp := range only {
				b, _ := json.Marshal(claims[fp])
				if _, err := g.SaveFileExtraction(rev, "demo", fp, "extracted", "", string(b), ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.ResolveExtractions("demo", rev); err != nil {
				t.Fatal(err)
			}
			lastLedger = nil
			for _, r := range g.Ledger().Rows() {
				lastLedger = append(lastLedger, r.Outcome+" "+r.Code+" "+r.File+":"+itoaLine(r.Line)+" "+r.Detail)
			}
			edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
			var out []string
			for _, e := range edges {
				if e.Active {
					out = append(out, strings.TrimPrefix(e.ToNodeKey, "contract:endpoint:demo:"))
				}
			}
			sort.Strings(out)
			return g, out
		}
		_, first := run("hub.ts", "parts/beta.ts")
		if len(first) != 1 || !strings.HasSuffix(first[0], "/a/b/c/:id") {
			t.Fatalf("first run: %q\n  %s", first, strings.Join(lastLedger, "\n  "))
		}
		// the child changes on disk; the hub does not
		if err := os.WriteFile(filepath.Join(root, "parts/beta.ts"), []byte(w11Beta+"// edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, second := run("parts/beta.ts")
		if len(second) != 1 || !strings.HasSuffix(second[0], "/a/b/c/:id") {
			t.Fatalf("second run: %q\n  %s", second, strings.Join(lastLedger, "\n  "))
		}
		if n := ledgerCount("W11-MOUNT-PREFIX-FILLED", ""); n != 1 {
			t.Errorf("second run: want the stored mount decided once, got %d rows\n  %s", n, strings.Join(lastLedger, "\n  "))
		}
	})
}

// B4 end to end: a channel the model claimed under an exchange name reaches the graph under its routing key.
func TestW11ChannelNamedByRoutingKey(t *testing.T) {
	threeLexicons(t, []string{"fling"}, func(t *testing.T) {
		files := map[string]string{"svc/pub.py": "import pika\nK = \"orders.created\"\n\ndef run(body):\n    ch = pika.channel()\n    ch.fling(body, hub=\"ex.main\", routing_key=K)\n"}
		root, names := writeFixture(t, files)
		cfg, _ := ReadConfigHosts(root, names)
		s, err := store.Open(filepath.Join(t.TempDir(), "w11ch.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		paths.SetProjectRoot(root)
		t.Cleanup(func() { paths.SetProjectRoot("") })
		g := newGraphT(t, s)
		g.SetConfigHosts("demo", cfg)
		rev, _ := s.CreateRevision("demo", "s1", "", "manual", "full", "{}")
		facts := []graph.Fact{{Kind: "produces", To: "ex.main", Line: 6, Method: "publish", Transport: "amqp"}}
		b, _ := json.Marshal(facts)
		if _, err := g.SaveFileExtraction(rev, "demo", "svc/pub.py", "extracted", "", string(b), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "PUBLISHES_TOPIC"})
		var got []string
		for _, e := range edges {
			if e.Active {
				got = append(got, e.ToNodeKey)
			}
		}
		if len(got) != 1 || !strings.HasSuffix(got[0], ":orders-created") {
			var rows []string
			for _, r := range g.Ledger().Rows() {
				rows = append(rows, r.Outcome+" "+r.Code+" "+r.Detail)
			}
			t.Errorf("topics = %q\n  %s", got, strings.Join(rows, "\n  "))
		}
	})
}
