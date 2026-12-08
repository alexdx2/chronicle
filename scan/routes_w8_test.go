package scan

import (
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Spec W8 B: scopes and mounts from structure and data flow. Every case runs under the shipped
// lexicon and under lexicon.Stripped (every callee-name list of the routes section emptied); both
// must give the same routes. The callee names below are invented: none is a word of the lexicon.

// w8Words are the invented callee names of the W8 fixtures: the Poisoned mode (spec W9 F0) makes each
// of them a word of every route list, and the routes must not change.
var w8Words = []string{"bundle", "adopt", "boot", "zone", "attach", "lane", "bay", "hook", "wire", "enlist", "setup", "setMountPoint", "withBasePath", "make", "Crate", "Board", "Switch", "Frame", "Items", "Zone", "weave", "Dock", "hold"}

func bothLexicons(t *testing.T, run func(t *testing.T)) {
	t.Helper()
	threeLexicons(t, nil, run)
}

// poisonOf lists the invented words that stand in the fixture.
func poisonOf(files map[string]string) []string {
	var all strings.Builder
	for _, v := range files {
		all.WriteString(v)
	}
	var out []string
	for _, w := range w8Words {
		if strings.Contains(all.String(), w) {
			out = append(out, w)
		}
	}
	return out
}

// threeLexicons runs a case under Default, Stripped and Poisoned(words).
func threeLexicons(t *testing.T, words []string, run func(t *testing.T)) {
	t.Helper()
	for _, mode := range []struct {
		name string
		lx   func() *lexicon.Lexicon
	}{{"default", lexicon.Default}, {"stripped", lexicon.Stripped}, {"poisoned", func() *lexicon.Lexicon { return lexicon.Poisoned(words...) }}} {
		t.Run(mode.name, func(t *testing.T) {
			lx := mode.lx()
			restore := lexicon.UseForTest(lx)
			defer restore()
			run(t)
		})
	}
}

// routesOnly lists "VERB /path" of every composed route, files and lines left out.
func routesOnly(t *testing.T, files map[string]string) []string {
	t.Helper()
	got, _ := engineRoutes(t, files)
	var out []string
	for _, g := range got {
		out = append(out, strings.Join(strings.Fields(g)[:2], " "))
	}
	sort.Strings(out)
	return out
}

func wantW8(t *testing.T, files map[string]string, want ...string) {
	t.Helper()
	threeLexicons(t, poisonOf(files), func(t *testing.T) {
		got := routesOnly(t, files)
		w := append([]string{}, want...)
		sort.Strings(w)
		if strings.Join(got, "\n") != strings.Join(w, "\n") {
			_, tbl := engineRoutes(t, files)
			t.Errorf("routes:\n got %q\nwant %q\nnotes: %s", got, w, notes(tbl))
		}
	})
}

func TestW8ChainWithConstructorPrefixAdoptedInALambda(t *testing.T) {
	wantW8(t, map[string]string{
		"src/shelf.ts": "import { Crate } from 'crate'\nexport const shelf = new Crate({ prefix: \"/shelf\" }).get(\"/:id\", h).post(\"/\", h)\n",
		"src/app.ts": "import { Crate } from 'crate'\nimport { shelf } from './shelf'\n" +
			"const app = new Crate({ prefix: \"/store\" }).get(\"/ping\", h).bundle(\"/v2\", (g) => g.adopt(shelf))\napp.boot(80)\n",
	}, "GET /store/ping", "GET /store/v2/shelf/:id", "POST /store/v2/shelf")
}

func TestW8PrefixLinkThenSitesAndNestedChain(t *testing.T) {
	wantW8(t, map[string]string{
		"src/main.rs": "fn main() {\n    let r = hub::zone(\"/a\").get(\"/x\", h).attach(hub::zone(\"/b\").put(\"/y\", h));\n}\n",
	}, "GET /a/x", "PUT /a/b/y")
	wantW8(t, map[string]string{
		"main.go": "package main\n\nfunc main() {\n\tr := hub.Zone(\"/a\").Get(\"/x\", h).Attach(hub.Zone(\"/b\").Put(\"/y\", h))\n\t_ = r\n}\n",
	}, "GET /a/x", "PUT /a/b/y")
}

func TestW8PathAndLambdaRegionsNested(t *testing.T) {
	wantW8(t, map[string]string{
		"src/Routes.kt": "fun routes() {\n    lane(\"/v1\") {\n        lane(\"/items\") {\n            post(\"/add\", ::add)\n        }\n    }\n}\n",
	}, "POST /v1/items/add")
	wantW8(t, map[string]string{
		"routes.php": "<?php\n$app->bay('/v1', function ($g) {\n    $g->get('/z', $h);\n});\n",
	}, "GET /v1/z")
}

func TestW8NegativesComposeNothingNew(t *testing.T) {
	bothLexicons(t, func(t *testing.T) {
		for name, src := range map[string]string{
			"watch.ts":    "import fs from 'fs'\nfs.watch(\"/var/log\", (e) => log(e))\n",
			"cache.ts":    "const v = cache.get(\"/k\")\n",
			"mw.ts":       "app.use(cors())\n",
			"gotest.go":   "package x\n\nfunc TestX(t *T) {\n\tt.run(\"/x\", func(t *T) {})\n}\n",
			"lane.php":    "<?php\n$x->bay($someVar, fn() => 1);\n",
			"nosites.ts":  "bay(\"/x\", () => { it('works', () => {}) })\n",
			"client.ts":   "import http from 'http'\nhttp.get(\"/v1/x\")\n",
			"spec/a.ts":   "describe(\"/x\", () => { it('y', () => {}) })\n",
			"src/lane.kt": "fun m() {\n    lane(\"/v1\") { log(\"x\") }\n}\n",
		} {
			files := map[string]string{name: src}
			got := routesOnly(t, files)
			for _, g := range got {
				if !strings.HasPrefix(g, "GET /v1/x") && !strings.HasPrefix(g, "GET /k") {
					t.Errorf("%s composed %q", name, g)
				}
			}
		}
	})
}

func TestW8ModulePathReferenceAndStaticCallWithTheRegionParameter(t *testing.T) {
	wantW8(t, map[string]string{
		"src/main.rs":       "mod mods;\nfn main() {\n    wire(mods::items::hook);\n}\n",
		"src/mods/items.rs": "pub fn hook(r: &mut R) {\n    r.get(\"/items\", h);\n}\n",
	}, "GET /items")
	wantW8(t, map[string]string{
		"routes.php":    "<?php\n$app->bay('/v1', function ($g) {\n    Items::hook($g);\n});\n",
		"src/Items.php": "<?php\nclass Items {\n    public static function hook($g) {\n        $g->get('/list', $h);\n    }\n}\n",
	}, "GET /v1/list")
	wantW8(t, map[string]string{
		"app.py": "from board import Board, get\n\n@get(\"/ping\")\ndef ping(req):\n    pass\n\nclass ItemsView:\n    base = \"/items\"\n\n    @get(\"/{id}\")\n    def one(self, req, id):\n        pass\n\napp = Board(root=\"/p\", members=[ItemsView, ping])\n",
	}, "GET /p/ping", "GET /p/items/{id}")
}

func TestW8MapPairsMountReferences(t *testing.T) {
	wantW8(t, map[string]string{
		"app.rb": "Switch.new(\"/a\" => AView.new, \"/b\" => BView.new)\n",
		"a.rb":   "class AView\n  get \"/x\" do\n  end\nend\n",
		"b.rb":   "class BView\n  get \"/y\" do\n  end\nend\n",
	}, "GET /a/x", "GET /b/y")
	wantW8(t, map[string]string{
		"app.py":   "from views import AView, BView\n\napp = Switch({\"/a\": AView, \"/b\": BView})\n",
		"views.py": "class AView:\n    @get(\"/x\")\n    def x(self):\n        pass\n\nclass BView:\n    @get(\"/y\")\n    def y(self):\n        pass\n",
	}, "GET /a/x", "GET /b/y")
}

func TestW8ObjectLiteralWithTheRegisteringMethod(t *testing.T) {
	wantW8(t, map[string]string{
		"src/main.ts": "import { itemsKit } from './kit'\nnode.enlist(itemsKit, { routing: { prefix: \"/k\" } })\n",
		"src/kit.ts":  "export const itemsKit = {\n  setup(srv) {\n    srv.get(\"/x\", h)\n    srv.post(\"/y\", h)\n  },\n}\n",
	}, "GET /k/x", "POST /k/y")
}

func TestW8OwnPrefixByACallOnTheValue(t *testing.T) {
	wantW8(t, map[string]string{
		"routes.php": "<?php\n$app = new Frame();\n$app->setMountPoint('/m');\n$app->get('/x', $h);\n",
	}, "GET /m/x")
	wantW8(t, map[string]string{
		"src/app.ts": "const app = new Crate()\napp.withBasePath('/api')\napp.get('/ping', h)\n",
	}, "GET /api/ping")
}

func TestW8OwnPrefixByAssignmentFromTheEnvironment(t *testing.T) {
	files := map[string]string{
		"src/Main.kt":     "fun main() {\n    Server.make { c ->\n        c.web.rootPath = cfg.root\n        c.web.wire { Items().hook() }\n    }\n}\nval cfg = Cfg()\ncfg.root = System.getenv(\"ROOT\")\n",
		"src/Items.kt":    "class Items {\n    fun hook() {\n        get(\"/list\", ::list)\n    }\n}\n",
		"config/dev.env":  "ROOT=/r\n",
		"config/prod.env": "ROOT=/r\n",
	}
	wantW8(t, files, "GET /r/list")
}

func TestW8Reachability(t *testing.T) {
	// two values of one constructor, one adopted by a root made another way: the other is a part nothing uses
	wantW8(t, map[string]string{
		"src/a.ts": "const used = new Crate()\nused.get('/in', h)\nconst spare = new Crate()\nspare.get('/out', h)\n" +
			"const host = makeHost()\nhost.get('/top', h)\nhost.adopt('/u', used)\n",
	}, "GET /top", "GET /u/in")
	// a function that registers on its parameter and is never called serves nothing; a called one serves where it is called
	wantW8(t, map[string]string{
		"router.go": "package main\n\nfunc OldRoutes(r Router) {\n\tr.Get(\"/old\", h)\n}\n\nfunc NewRoutes(r Router) {\n\tr.Get(\"/new\", h)\n}\n\nfunc main() {\n\tr := Make()\n\tNewRoutes(r)\n}\n",
	}, "GET /new")
	// a decorated method of a class nothing references is served by its decorator
	wantW8(t, map[string]string{
		"app.py": "class Thing:\n    @get(\"/solo\")\n    def one(self):\n        pass\n",
	}, "GET /solo")
	// a unit whose values are all of one kind and none mounted keeps everything served
	wantW8(t, map[string]string{
		"src/b.ts": "const only = new Crate()\nonly.get('/a', h)\n",
	}, "GET /a")
}

// K5: a registration after an early exit a file constant guards, or in a constant-false branch, is no route.
func TestW8DeadBranchRegistersNothing(t *testing.T) {
	wantW8(t, map[string]string{
		"src/a.ts": "const ON = false;\nconst app = new Crate();\nexport function setup() {\n  if (!ON) return;\n  app.get('/dead', h);\n}\nexport function live() {\n  if (ON) { app.get('/dead2', h); }\n  app.get('/live', h);\n}\napp.boot(80)\n",
	}, "GET /live")
}
