package scan

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// Spec W10: claims anchored in the code, reachability from the entry points, generic path flow. Every case runs under
// the shipped lexicon, lexicon.Stripped and lexicon.Poisoned(<the invented callee names>).

// lastLedger holds the ledger rows of the last claimed run (for failures).
var lastLedger []string

// claimed runs the model's claims (by file) through the resolver over the route model of the files and lists the
// active endpoints as "VERB /path".
func claimed(t *testing.T, files map[string]string, claims map[string][]graph.Fact) []string {
	t.Helper()
	root, names := writeFixture(t, files)
	cfg, _ := ReadConfigHosts(root, names)
	s, err := store.Open(filepath.Join(t.TempDir(), "w10.db"))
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
	for _, fp := range fps {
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
			k := e.ToNodeKey // contract:endpoint:demo:get:/path
			k = strings.TrimPrefix(k, "contract:endpoint:demo:")
			i := strings.Index(k, ":")
			out = append(out, strings.ToUpper(k[:i])+" "+k[i+1:])
		}
	}
	sort.Strings(out)
	return out
}

func claim(method, path string, line int) graph.Fact {
	return graph.Fact{Kind: "endpoint", Method: method, Target: path, FromType: "controller", Line: line}
}

func wantClaims(t *testing.T, words []string, files map[string]string, claims map[string][]graph.Fact, want ...string) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := claimed(t, files, claims)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("endpoints:\n got %q\nwant %q\nledger:\n  %s", got, want, strings.Join(lastLedger, "\n  "))
		}
	})
}

const w10Loader = "import { table } from './table'\nfor (const row of table.rows) {\n  hub.enrol(table.lead + row.at, row.run, row.verbs)\n}\n"
const w10Table = "export const table = {\n  lead: \"/v1/things\",\n  rows: [{ at: \"/{id}\", verbs: [\"GET\"], run: H }],\n}\n"

// D1: a claim in a file with no site is a site of its own when its anchor is written there and the entry points reach it.
func TestW10D1ClaimAnchoredInATableFile(t *testing.T) {
	wantClaims(t, []string{"enrol"}, map[string]string{"src/loader.ts": w10Loader, "src/table.ts": w10Table},
		map[string][]graph.Fact{"src/table.ts": {claim("GET", "/v1/things/{id}", 3)}},
		"GET /v1/things/:id")
}

// D1/D5: a table file nothing requires is not reached.
func TestW10D1UnrequiredTableIsDropped(t *testing.T) {
	stale := strings.Replace(w10Table, "table", "stale", 1)
	wantClaims(t, []string{"enrol"}, map[string]string{"src/loader.ts": w10Loader, "src/table.ts": w10Table, "src/stale.ts": stale},
		map[string][]graph.Fact{"src/stale.ts": {claim("GET", "/v1/things/{id}", 3)}})
}

// D1: a path tree written as nested calls.
func TestW10D1ClaimAnchoredInAPathTree(t *testing.T) {
	tree := "export function tree(r) {\n  r.stretch(\"a\", () => {\n    r.stretch(\"b\", Id, () => {\n      r.choose(() => { handle() })\n    })\n  })\n}\n"
	main := "import { tree } from './tree'\nconst r = make()\ntree(r)\nboot(r)\n"
	wantClaims(t, []string{"stretch", "choose"}, map[string]string{"src/tree.ts": tree, "src/main.ts": main},
		map[string][]graph.Fact{"src/tree.ts": {claim("GET", "/a/b/{id}", 4)}},
		"GET /a/b/:id")
}

// D1 negative: a claim whose last literal segment the file does not write.
func TestW10D1ClaimWithNoAnchorIsDropped(t *testing.T) {
	wantClaims(t, []string{"enrol"}, map[string]string{"src/loader.ts": w10Loader, "src/table.ts": w10Table},
		map[string][]graph.Fact{"src/table.ts": {claim("GET", "/v1/gadgets/{id}", 3)}})
}

// D6: small matching and site rules.
func TestW10D6CatchAllAfterAPrefixLink(t *testing.T) {
	wantW9(t, []string{"Dock", "run"}, map[string]string{"a.ts": "const k = Dock(\"/p\").run(h)\n"}, "ANY /p/*")
}

func TestW10D6VerbWordOnATrailingLink(t *testing.T) {
	wantW9(t, []string{"wire", "verbs"}, map[string]string{"a.ts": "const app = new Crate()\napp.boot(80)\napp.wire(\"/p\", h).verbs(GET)\n"}, "GET /p")
}

func TestW10D6EveryVerbOfANestedChain(t *testing.T) {
	wantW9(t, []string{"at"}, map[string]string{"a.ts": "const app = new Crate()\napp.boot(80)\napp.at(\"/p\", get(a).post(b))\n"}, "GET /p", "POST /p")
}

func TestW10D6ClaimMatchesASiteWhoseLocalIsEmpty(t *testing.T) {
	files := map[string]string{"a.ts": "const app = new Crate({ prefix: \"/q\" })\napp.get(\"\", h)\napp.boot(80)\n"}
	wantClaims(t, []string{"Crate"}, files, map[string][]graph.Fact{"a.ts": {claim("GET", "/q", 2)}}, "GET /q")
	wantClaims(t, []string{"Crate"}, files, map[string][]graph.Fact{"a.ts": {claim("GET", "/", 2)}}, "GET /q")
}

// D5: a holder no entry point reaches serves nothing.
func TestW10D5UncalledAttachServesNothing(t *testing.T) {
	wantW9(t, []string{"Make", "adopt"}, map[string]string{
		"src/main.ts": "import { attachOld } from './old'\nconst app = new Crate()\napp.get(\"/live\", h)\napp.boot(80)\n",
		"src/old.ts":  "export function attachOld(p) {\n  const o = Make(\"/v0\")\n  o.get(\"/x\", h)\n  p.adopt(o)\n}\n",
	}, "GET /live")
}

func TestW10D5TypeNothingReferencesServesNothing(t *testing.T) {
	wantW9(t, []string{"wire"}, map[string]string{
		"src/main.ts":  "const app = new Crate()\napp.get(\"/live\", h)\napp.boot(80)\n",
		"src/shelf.ts": "export class Shelf {\n  wire(r) {\n    r.get(\"/s\", h)\n  }\n}\n",
	}, "GET /live")
}

func TestW10D5ValueOfAnUncalledBuilderServesNothing(t *testing.T) {
	wantW9(t, []string{"Make"}, map[string]string{
		"src/main.ts":  "import { setup } from './setup'\nconst a = 1\nboot(a)\n",
		"src/setup.ts": "export function setup() {\n  return 1\n}\nexport function build() {\n  return Make(\"/v9\").get(\"/y\", h)\n}\n",
	})
}

// D4.1/D4.2: a variable bound to a list is a value that holds the sites among its elements; a keyword argument that
// names it mounts it under the call's path.
func TestW10D4ListValueMountedByKeyword(t *testing.T) {
	wantW9(t, []string{"Leaf", "Nest"}, map[string]string{
		"rows.py": "rows = [Leaf(\"/\", run=a, verbs=[\"GET\"])]\n",
		"app.py":  "from rows import rows\nNest(lead=\"/p\", rows=rows)\n",
	}, "GET /p")
}

// D4.5: an unreferenced value built beside a live list serves nothing and gives the live routes no prefix.
func TestW10D4UnreferencedValueBesideALiveList(t *testing.T) {
	wantW9(t, []string{"Leaf", "Nest"}, map[string]string{
		"routes.py": "live = [Leaf(\"/a\", run=a, verbs=[\"GET\"])]\nold = Nest(lead=\"/old\", rows=[Leaf(\"/b\", run=b, verbs=[\"GET\"])])\nNest(lead=\"/v\", rows=live)\n",
	}, "GET /v/a")
}

// D4.4: a type whose base type is constructed with a path gives it to the routes its methods register, helpers included.
func TestW10D4BaseTypePathReachesMethodsAndHelpers(t *testing.T) {
	wantW9(t, []string{"wire"}, map[string]string{
		"a.kt": "class Q : Base(\"/q\") {\n  override fun put(r: R) {\n    r.get(\"/w\") { }\n    Q2.wire(s, r)\n  }\n}\nobject Q2 {\n  fun wire(s: S, r: R) {\n    r.get(\"/z\") { }\n  }\n}\n",
	}, "GET /q/w", "GET /q/z")
}

// D3: one path evaluator: a template over a constant member, a prefix key on a constructor whose value later receives sites.
func TestW10D3TemplateOverAConstantMember(t *testing.T) {
	wantW9(t, []string{"Crate"}, map[string]string{
		"a.ts": "const grp = { root: \"/v1/w\" }\nconst app = new Crate()\napp.boot(80)\napp.get(`${grp.root}/:id`, h)\n",
	}, "GET /v1/w/:id")
}

func TestW10D3UnresolvedPathGivesNoRoute(t *testing.T) {
	wantW9(t, []string{"Crate"}, map[string]string{
		"a.ts": "const app = new Crate()\napp.boot(80)\napp.get(`${missing.root}/:id`, h)\n",
	})
}

func TestW10D3ConstructorKeywordPrefixWithLaterSites(t *testing.T) {
	// known limit: poisoning the constructor name itself makes a lexicon reader take its positional "a" as a prefix
	wantW9(t, []string{"pack"}, map[string]string{
		"a.kt": "fun main() {\n  val pack = Pack(\"a\", lead = \"/x\")\n  pack.get(\"/y\") { }\n}\n",
	}, "GET /x/y")
}

// D3: a parameter takes the argument of its caller; an environment read takes the values of the environment files and
// its fallback (agreeing: the value; disagreeing: no prefix and an ambiguity row).
func TestW10D3ParameterAndEnvironmentFiles(t *testing.T) {
	env := map[string]string{".env": "CTX=/g\n", ".env.prod": "CTX=/g\n"}
	files := func(src string, env map[string]string) map[string]string {
		m := map[string]string{"a.ts": src}
		for k, v := range env {
			m[k] = v
		}
		return m
	}
	src := "function load() {\n  const c = {}\n  c.root = process.env.CTX || \"/g\"\n  return c\n}\nconst cfg = load()\nfunction plug(ctx) {\n  hub.get(ctx + \"/s\", h)\n}\nplug(cfg.root)\nboot()\n"
	wantW9(t, []string{"plug", "boot"}, files(src, env), "GET /g/s")
	wantW9(t, []string{"plug", "boot"}, files(src, map[string]string{".env": "CTX=/g\n", ".env.prod": "CTX=/h\n"}))
}

// D3: an accessor that returns the field a factory sets.
func TestW10D3AccessorOfAFactoryField(t *testing.T) {
	src := "class Cfg {\n  ctx() { return this.root }\n}\nfunction load() {\n  const c = new Cfg()\n  c.root = process.env.CTX || \"/g\"\n  return c\n}\nconst cfg = load()\nfunction plug(ctx) {\n  hub.get(ctx + \"/s\", h)\n}\nplug(cfg.ctx())\nboot()\n"
	wantW9(t, []string{"plug", "boot"}, map[string]string{"a.ts": src, ".env": "CTX=/g\n", ".env.prod": "CTX=/g\n"}, "GET /g/s")
}

// D3: a settings object built by a factory or a positional constructor feeds a prefix.
func TestW10D3FactoryAndPositionalSettingsFeedAPrefix(t *testing.T) {
	app := func(build string) map[string]string {
		return map[string]string{"a.py": "class S:\n    def __init__(self, root):\n        self.root = root\n\n    @classmethod\n    def make(cls):\n        return cls(root=env(\"R\", \"/o\"))\n\nclass App:\n    def __init__(self):\n        self.s = " + build + "\n\n    def build(self):\n        g = Group(a, b, lead=f\"{self.s.root}/v1\")\n\n        @g.get(\"/z\")\n        def z(): pass\n\nboot()\n"}
	}
	wantW9(t, []string{"Group", "boot"}, app("S.make()"), "GET /o/v1/z")
	wantW9(t, []string{"Group", "boot"}, app("S(\"/p\")"), "GET /p/v1/z")
}

// D4.3: a parameter invoked inside a scope runs the caller's lambda there.
func TestW10D4ParameterInvokedInAScope(t *testing.T) {
	wantW9(t, []string{"cfgx", "root"}, map[string]string{
		"a.rs": "fn cfgx(f: F) -> R {\n    root().nest(\"/v\", f(root()))\n}\nfn a() -> R {\n    Router::new().route(\"/x\", get(h))\n}\nfn main() {\n    cfgx(|g| g.nest(\"/a\", a()));\n}\n",
	}, "GET /v/a/x")
}

// D4.3: a function whose return value is a lambda that calls a registering function with its own parameter.
func TestW10D4FunctionReturningALambdaThatRegisters(t *testing.T) {
	wantW9(t, []string{"attachx", "make"}, map[string]string{
		"a.ts": "const c = \"/c\"\nfunction wire(d, r) {\n  r.get(\"/z\", h)\n}\nfunction make() {\n  return (rules) => wire(d, rules)\n}\nconst hub = Make()\nhub.attachx(c + \"/s\", make())\nhub.boot()\n",
	}, "GET /c/s/z")
}
