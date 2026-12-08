package scan

import (
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"sort"
	"strings"
	"testing"
)

// Spec W9: structure decides before vocabulary. Every route case runs under the shipped lexicon, under
// lexicon.Stripped and under lexicon.Poisoned(<the fixture's invented callee names>): all three must compose
// the same routes. The callee names are invented (none is a word of the shipped lexicon).

func wantW9(t *testing.T, words []string, files map[string]string, want ...string) {
	t.Helper()
	threeLexicons(t, words, func(t *testing.T) {
		got := routesOnly(t, files)
		w := append([]string{}, want...)
		sort.Strings(w)
		if strings.Join(got, "\n") != strings.Join(w, "\n") {
			_, tbl := engineRoutes(t, files)
			t.Errorf("routes:\n got %q\nwant %q\nnotes: %s", got, w, notes(tbl))
		}
	})
}

// R1: a chain with a constructor option, a verb leaf and a grouping call that takes a lambda.
func TestW9R1ChainWithLexiconWordsOnItsLinks(t *testing.T) {
	wantW9(t, []string{"Dock", "hold"}, map[string]string{
		"src/a.ts": "const k = Dock({ lead: \"/k\" }).get(\"/a\", h).hold(\"/b\", (g) => g.post(\"/c\", h))\n",
	}, "GET /k/a", "POST /k/b/c")
}

// R1.5: a call that takes a lambda holding sites is a scope, never a site.
func TestW9R1ScopeIsNeverALeafSite(t *testing.T) {
	wantW9(t, []string{"weave"}, map[string]string{
		"src/a.ts": "top.weave(\"/v\", (b) => b.get(\"/x\", h).put(\"/y\", h))\n",
	}, "GET /v/x", "PUT /v/y")
}

// R1.3: one call, two readers: one mount.
func TestW9R1OneCallOneReading(t *testing.T) {
	wantW9(t, []string{"enlist"}, map[string]string{
		"src/main.ts": "import { kit } from './kit'\nsrv.enlist(kit, { opts: { prefix: \"/p\" } })\n",
		"src/kit.ts":  "export const kit = {\n  setup(s) {\n    s.get(\"/x\", h)\n    s.post(\"/y\", h)\n  },\n}\n",
	}, "GET /p/x", "POST /p/y")
}

// a chain inside an argument, inside a lambda region
func TestW9R1ChainInsideAnArgument(t *testing.T) {
	wantW9(t, []string{"hub", "zone", "attach", "region"}, map[string]string{
		"src/a.ts": "top.region(\"/outer\", (r) => {\n  hub.attach(zone(\"/b\").get(\"/y\", h))\n})\n",
	}, "GET /outer/b/y")
}

// the one call two readers case leaves one W9-MOUNT-DUP row under Poisoned
func TestW9R1MountDupIsInTheLedger(t *testing.T) {
	files := map[string]string{
		"src/main.ts": "import { kit } from './kit'\nsrv.enlist(kit, { opts: { prefix: \"/p\" } })\n",
		"src/kit.ts":  "export const kit = {\n  setup(s) {\n    s.get(\"/x\", h)\n    s.post(\"/y\", h)\n  },\n}\n",
	}
	defer lexicon.UseForTest(lexicon.Poisoned("enlist"))()
	_, tbl := engineRoutes(t, files)
	n := 0
	for _, l := range tbl.RouteModel.Ledger {
		if l.Code == graph.CodeMountDup {
			n++
		}
	}
	if n != 1 {
		t.Errorf("W9-MOUNT-DUP rows = %d, want 1: %+v", n, tbl.RouteModel.Ledger)
	}
}

// R2: a variable is bound to the value of its whole initializer; a function literal nested in it is never the binding.
func TestW9R2VariableBindsTheWholeInitializer(t *testing.T) {
	wantW9(t, []string{"Crate", "bundle", "adopt"}, map[string]string{
		"src/shelf.ts": "export const shelf = new Crate({ lead: \"/s\" }).get(\"/:id\", async ({ q }) => { return q }).post(\"/\", (c) => c)\n",
		"src/app.ts":   "import { shelf } from './shelf'\nconst app = new Crate({ prefix: \"/root\" })\napp.bundle(\"/v2\", (g) => g.adopt(shelf))\napp.boot(80)\n",
	}, "GET /root/v2/s/:id", "POST /root/v2/s")
}

func TestW9R2ExportedFunctionLiteralStaysTheBinding(t *testing.T) {
	wantW9(t, []string{"wire"}, map[string]string{
		"src/f.ts":   "export const f = async (g) => { g.get(\"/z\", h) }\n",
		"src/app.ts": "import { f } from './f'\nconst app = new Crate()\napp.get('/top', h)\nf(app)\napp.boot(80)\n",
	}, "GET /top", "GET /z")
}

// R3: an option key with `path` is a scope path when the call carries something that holds sites; a client option otherwise.
func TestW9R3PathOptionDecidedByStructure(t *testing.T) {
	wantW9(t, []string{"Board"}, map[string]string{
		"views.py": "from kit import get\n\nclass ItemsCtl:\n    @get(\"/items\")\n    def items(self):\n        pass\n\n@get(\"/ping\")\ndef ping(req):\n    pass\n",
		"app.py":   "from board import Board\nfrom views import ItemsCtl, ping\n\nv1 = Board(path=\"/api/v1\", members=[ItemsCtl, ping])\n",
	}, "GET /api/v1/items", "GET /api/v1/ping")
	threeLexicons(t, []string{"Client"}, func(t *testing.T) {
		for name, src := range map[string]string{
			"a.py": "c = Client(path=\"/api/v1\", timeout=3)\n",
			"b.py": "http.get(path=\"/x\")\n",
		} {
			if got := routesOnly(t, map[string]string{name: src}); len(got) != 0 {
				t.Errorf("%s composed %q", name, got)
			}
		}
	})
}

// R5: a qualified call resolves to the member of the named type; the mount follows the argument of the registering parameter.
func TestW9R5QualifiedCallAndArgumentPosition(t *testing.T) {
	files := map[string]string{
		"routes.php":    "<?php\n$app = new Frame();\n$app->get('/ping', $h);\n$app->band('/v1', function ($g) {\n    Alpha::wire($g);\n    Beta::wire($this->opts, $g);\n});\n",
		"src/Alpha.php": "<?php\nclass Alpha {\n    public static function wire($r) {\n        $r->get('/alpha', $h);\n    }\n}\n",
		"src/Beta.php":  "<?php\nclass Beta {\n    public static function wire($o, $r) {\n        $r->get('/beta', $h);\n    }\n}\n",
		"src/Gamma.php": "<?php\nclass Gamma {\n    public static function wire($r) {\n        $r->get('/gamma', $h);\n    }\n}\n",
	}
	wantW9(t, []string{"band", "wire"}, files, "GET /ping", "GET /v1/alpha", "GET /v1/beta")
}

func TestW9R5UnresolvedCallIsUnsureNotDropped(t *testing.T) {
	files := map[string]string{
		"routes.php":    "<?php\n$app = new Frame();\n$app->get('/ping', $h);\n$app->band('/v1', function ($g) {\n    Missing::wire($g);\n});\n",
		"src/Delta.php": "<?php\nclass Delta {\n    public static function wire($r) {\n        $r->get('/delta', $h);\n    }\n}\n",
	}
	wantW9(t, []string{"wire"}, files, "GET /ping", "GET /delta")
	defer lexicon.UseForTest(lexicon.Default())()
	_, tbl := engineRoutes(t, files)
	found := false
	for _, l := range tbl.RouteModel.Ledger {
		found = found || l.Code == graph.CodeReachUnsure
	}
	if !found {
		t.Errorf("no %s row: %+v", graph.CodeReachUnsure, tbl.RouteModel.Ledger)
	}
}

// R6: an instance method that registers on an ambient builder mounts where the call stands; a prefix assigned from a
// configuration object follows the field's default.
func TestW9R6InstanceMethodAndConfigObjectPrefix(t *testing.T) {
	files := func(dev, prod string) map[string]string {
		return map[string]string{
			"src/Hub.kt":      "class Hub(val x: Int) {\n    fun plug() {\n        get(\"/h\") { }\n        lane(\"/v1\") { post(\"/s\", ::s) }\n    }\n}\n",
			"src/Main.kt":     "fun main() {\n    val cfg = Cfg()\n    val hub = Hub(1)\n    Server.make { c ->\n        c.web.mountRoot = cfg.root\n        c.web.wire { hub.plug() }\n    }\n}\n",
			"src/Cfg.kt":      "data class Cfg(val root: String = System.getenv(\"ROOT\") ?: \"/r\")\n",
			"config/dev.env":  "ROOT=" + dev + "\n",
			"config/prod.env": "ROOT=" + prod + "\n",
		}
	}
	words := []string{"lane", "make", "wire", "plug"}
	wantW9(t, words, files("/r", "/r"), "GET /r/h", "POST /r/v1/s")
	threeLexicons(t, words, func(t *testing.T) {
		got := routesOnly(t, files("/r", "/q"))
		for _, g := range got {
			if strings.Contains(g, "/r/") || strings.Contains(g, "/q/") {
				t.Errorf("env files disagree, yet %q has a prefix", g)
			}
		}
		_, tbl := engineRoutes(t, files("/r", "/q"))
		ok := false
		for _, l := range tbl.RouteModel.Ledger {
			ok = ok || l.Code == graph.CodePrefixEnvAmbig
		}
		if !ok {
			t.Errorf("no %s row", graph.CodePrefixEnvAmbig)
		}
	})
}

// R7: a file no extension lists is admitted by its content.
func TestW9R7FileAdmissionByContent(t *testing.T) {
	wantW9(t, []string{"Switch"}, map[string]string{
		"boot":     "require_relative \"app/a\"\nSwitch.new(\"/a\" => AView.new)\n",
		"app/a.rb": "class AView\n  get \"/x\" do\n  end\nend\n",
	}, "GET /a/x")
	// a shebang names the family
	wantW9(t, []string{"Switch"}, map[string]string{
		"bin/serve": "#!/usr/bin/env ruby\nSwitch.new(\"/a\" => AView.new)\n",
		"app/a.rb":  "class AView\n  get \"/x\" do\n  end\nend\n",
	}, "GET /a/x")
	// a file that is required by a file of a family
	wantW9(t, []string{"Switch"}, map[string]string{
		"app/main.rb": "require_relative \"boot\"\n",
		"boot":        "Switch.new(\"/a\" => AView.new)\n",
		"app/a.rb":    "class AView\n  get \"/x\" do\n  end\nend\n",
	}, "GET /a/x")
	// negative: no shebang, no reference
	wantW9(t, []string{"Switch"}, map[string]string{
		"notes":    "Switch.new(\"/a\" => AView.new)\n",
		"app/a.rb": "class AView\n  get \"/x\" do\n  end\nend\n",
	}, "GET /x")
}

// R9: structural site shapes.
func TestW9R9StructuralSiteShapes(t *testing.T) {
	wantW9(t, []string{"place"}, map[string]string{
		"src/a.ts": "node.place({ verb: \"POST\", at: \"/a\", run: async (r) => r })\n",
	}, "POST /a")
	wantW9(t, []string{"at", "bind", "run"}, map[string]string{
		"src/a.rs": "fn main() {\n    Zone::at(\"/z\").bind(\"\", verbs::get().run(h));\n}\n",
	}, "GET /z")
	threeLexicons(t, []string{"put", "info"}, func(t *testing.T) {
		for name, src := range map[string]string{
			"a.ts": "cache.put({ key: \"/a\", ttl: 3, cb: f })\n",
			"b.ts": "log.info({ method: \"GET\", url: \"/a\" })\n",
		} {
			if got := routesOnly(t, map[string]string{name: src}); len(got) != 0 {
				t.Errorf("%s composed %q", name, got)
			}
		}
	})
}

// R8: reachability completion.
func TestW9R8UncalledBuildersServeNothing(t *testing.T) {
	// a function that registers on a value derived from its parameter is a parameter function: uncalled, it serves nothing
	wantW9(t, []string{"Fold"}, map[string]string{
		"router.go": "package main\n\nfunc Old(p R) {\n\tv := p.Fold(\"/old\")\n\tv.Get(\"/x\", h)\n}\n\nfunc New(p R) {\n\tv := p.Fold(\"/new\")\n\tv.Get(\"/y\", h)\n}\n\nfunc main() {\n\tr := Make()\n\tr.Get(\"/top\", h)\n\tNew(r)\n}\n",
	}, "GET /top", "GET /new/y")
	// a builder method that returns what it registers, un-annotated and uncalled, serves nothing
	wantW9(t, []string{"build", "done"}, map[string]string{
		"src/Routes.kt": "fun legacy(): Rt = build().get(\"/v0\", h).done()\n\nfun main() {\n    val r = Make()\n    r.get(\"/top\", h)\n}\n",
	}, "GET /top")
	// two constructions of one kind, one listed in a mounted value: the other serves nothing
	wantW9(t, []string{"Board", "Host"}, map[string]string{
		"app.py": "from board import Board, get\n\n@get(\"/ping\")\ndef ping(req):\n    pass\n\n@get(\"/pong\")\ndef pong(req):\n    pass\n\nused = Board(path=\"/u\", members=[ping])\nspare = Board(path=\"/s\", members=[pong])\nhost = Host(\"/top\", members=[used])\n",
	}, "GET /top/u/ping")
}
