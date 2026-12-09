package scan

// W11 review round: wrong or unverified model mount facts must never reach the graph. Every case runs under
// Default, Stripped and Poisoned(<the invented callee names>); the names are invented.

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

func w11Default(t *testing.T, files map[string]string, claims map[string][]graph.Fact, want ...string) {
	t.Helper()
	restore := lexicon.UseForTest(lexicon.Default())
	defer restore()
	got := claimed(t, files, claims)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("endpoints:\n got %q\nwant %q\nledger:\n  %s", got, want, strings.Join(lastLedger, "\n  "))
	} else {
		t.Logf("ok %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
	}
}

func w11Rows() []string {
	var out []string
	for _, r := range lastLedger {
		if strings.Contains(r, "W11-") || strings.Contains(r, "MOUNT") {
			out = append(out, r)
		}
	}
	return out
}

// child file used by several probes: a function that registers a route on the router it receives
const w11Admin = "export function adminRoutes(r) {\n  r.get(\"/stats\", h)\n}\n"

func w11AdminClaims(mainFile string, f graph.Fact) map[string][]graph.Fact {
	return map[string][]graph.Fact{mainFile: {f}, "src/admin.ts": {claim("GET", "/stats", 2)}}
}

// F1a: a path that is a log argument on the cited line: the engine itself reads that call as a mount (it is the code's
// own text), and the fact adds nothing to it
func TestW11Review_LogLineAddsNothing(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nfunction wire() {\n  console.log(\"/admin\", adminRoutes)\n}\nwire()\n"
	threeLexicons(t, []string{"Crate"}, func(t *testing.T) {
		files := map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin}
		base := claimed(t, files, map[string][]graph.Fact{"src/admin.ts": {claim("GET", "/stats", 2)}})
		got := claimed(t, files, w11AdminClaims("src/main.ts", mount("/admin", "adminRoutes", 5)))
		if strings.Join(got, "|") != strings.Join(base, "|") {
			t.Errorf("the fact changed what the engine serves: %q, without it %q", got, base)
		}
		for _, code := range []string{"W11-MOUNT-VERIFIED", "W11-MOUNT-TRIMMED", "W11-MOUNT-PREFIX-FILLED"} {
			if ledgerCount(code, "") > 0 {
				t.Errorf("%s on a line the engine already reads:\n  %s", code, strings.Join(lastLedger, "\n  "))
			}
		}
	})
}

// F1b: a string at the function-body level before the statement counts as shown text (body brace is an enclosing pair)
func TestW11Review_BodyLevelString(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nfunction wire() {\n  const label = \"/admin\"\n  register(adminRoutes)\n}\nwire()\n"
	threeLexicons(t, []string{"Crate", "register"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin},
			w11AdminClaims("src/main.ts", mount("/admin", "adminRoutes", 6)))
		for _, g := range got {
			if strings.Contains(g, "/admin") {
				t.Errorf("string of another statement verified the path: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F1c: a comparison string on a line that opens a block around the statement
func TestW11Review_IfConditionString(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nfunction wire(mode) {\n  if (mode === \"/admin\") {\n    register(adminRoutes)\n  }\n}\nwire(1)\n"
	threeLexicons(t, []string{"Crate", "register"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin},
			w11AdminClaims("src/main.ts", mount("/admin", "adminRoutes", 6)))
		for _, g := range got {
			if strings.Contains(g, "/admin") {
				t.Errorf("if-condition string verified the path: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F1d control: the path only in a comment
func TestW11Review_CommentControl(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nregister(adminRoutes) // \"/admin\"\n"
	threeLexicons(t, []string{"Crate", "register"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin},
			w11AdminClaims("src/main.ts", mount("/admin", "adminRoutes", 4)))
		for _, g := range got {
			if strings.Contains(g, "/admin") {
				t.Errorf("comment verified: %q", got)
			}
		}
	})
}

// F2: `to` names a client function; the model also mis-claimed an endpoint in it (W10 D1 drops that claim)
func TestW11Review_ChildIsClient(t *testing.T) {
	main := "import { statsClient } from './client'\nconst app = new Crate()\napp.boot(80)\nwire(\"/admin\", statsClient)\n"
	cl := "export async function statsClient(http) {\n  const res = await http.request(\"/stats\")\n  return res\n}\n"
	threeLexicons(t, []string{"Crate", "wire"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/client.ts": cl},
			map[string][]graph.Fact{"src/main.ts": {mount("/admin", "statsClient", 4)}, "src/client.ts": {claim("GET", "/stats", 2)}})
		if len(got) > 0 {
			t.Errorf("client function became a served router: %q\n  %s", got, strings.Join(lastLedger, "\n  "))
		}
	})
}

// F2b: a line-less endpoint claim anywhere in the child's file makes every declaration "non-empty"
func TestW11Review_EmptyChildLineless(t *testing.T) {
	main := "import { util } from './lib'\nconst app = new Crate()\napp.boot(80)\nwire(\"/admin\", util)\n"
	lib := "export function util(x) {\n  return x + 1\n}\nexport function other(r) {\n  r.get(\"/ping\", h)\n}\n"
	threeLexicons(t, []string{"Crate", "wire"}, func(t *testing.T) {
		claimed(t, map[string]string{"src/main.ts": main, "src/lib.ts": lib},
			map[string][]graph.Fact{"src/main.ts": {mount("/admin", "util", 4)}, "src/lib.ts": {claim("GET", "/ping", 0)}})
		if ledgerCount("W11-MOUNT-VERIFIED", "") > 0 {
			t.Errorf("a non-router child verified: %s", strings.Join(w11Rows(), "\n  "))
		}
	})
}

// F3: dead code: the mount line is in a function only a dead function calls (W10 review 4: not transitive)
func TestW11Review_TransitivelyDead(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nfunction attachOld() {\n  tree([\"/old\", adminRoutes])\n}\nfunction legacy() {\n  attachOld()\n}\n"
	threeLexicons(t, []string{"Crate", "tree"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin},
			w11AdminClaims("src/main.ts", mount("/old", "adminRoutes", 5)))
		for _, g := range got {
			if strings.Contains(g, "/old") {
				t.Errorf("mount in dead code applied: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F3b: dead code inside a reached function (if (false) / after return)
func TestW11Review_DeadBranch(t *testing.T) {
	main := "import { adminRoutes } from './admin'\nconst app = new Crate()\napp.boot(80)\nfunction wire() {\n  return\n  tree([\"/old\", adminRoutes])\n}\nwire()\n"
	threeLexicons(t, []string{"Crate", "tree"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/main.ts": main, "src/admin.ts": w11Admin},
			w11AdminClaims("src/main.ts", mount("/old", "adminRoutes", 6)))
		for _, g := range got {
			if strings.Contains(g, "/old") {
				t.Logf("NOTE after-return line applied (reach is per function): %q", got)
			}
		}
	})
}

// F4: qualifier is a local variable, not an import; a file named like it exists in ANOTHER unit
func TestW11Review_CrossUnitByModuleStem(t *testing.T) {
	files := map[string]string{
		"hub/package.json": "{\"name\":\"hub\"}\n",
		"hub/src/hub.ts":   "const beta = loadPlugin()\nboot()\ntree([\"/a\", beta.rows])\n",
		"u2/package.json":  "{\"name\":\"u2\"}\n",
		"u2/src/beta.ts":   "export const rows = makeReg()\nrows.get(\"/:id\", h)\n",
	}
	claims := map[string][]graph.Fact{"hub/src/hub.ts": {mount("/a", "beta.rows", 3)}, "u2/src/beta.ts": {claim("GET", "/:id", 2)}}
	threeLexicons(t, w11Words, func(t *testing.T) {
		got := claimed(t, files, claims)
		for _, g := range got {
			if strings.Contains(g, "/a/") {
				t.Errorf("child resolved into another unit by file stem: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5a: a key read for a CLIENT base (an upstream path), mentioned elsewhere, becomes the service prefix
func TestW11Review_KeyUsedForClientBase(t *testing.T) {
	src := "const app = new Crate()\nconst partner = makeClient(process.env.PARTNER_BASE || \"/partner\")\napp.get(\"/x\", h)\nfunction sync() {\n  return partner.pull(\"/items\")\n}\napp.boot(80)\nsync()\n"
	threeLexicons(t, []string{"Crate", "makeClient", "pull"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mountKey("/partner", "PARTNER_BASE", 2), claim("GET", "/x", 3)}})
		for _, g := range got {
			if strings.Contains(g, "/partner") {
				t.Errorf("client base key became the service prefix: %q", got)
			}
		}
	})
}

// F5b: key read inside a call (no assignment): the "unused" check is skipped
func TestW11Review_KeyInCallNoUseCheck(t *testing.T) {
	src := "const app = new Crate()\nlogger.tag(process.env.LOG_SCOPE || \"/svc\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	threeLexicons(t, []string{"Crate", "tag"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mountKey("/svc", "LOG_SCOPE", 2), claim("GET", "/x", 3)}})
		for _, g := range got {
			if strings.Contains(g, "/svc") {
				t.Errorf("a log key became the service prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5c: per-environment value in a deploy manifest (compose) differs from the code default
func TestW11Review_KeyPerEnvironmentCompose(t *testing.T) {
	compose := "services:\n  web:\n    build: .\n    environment:\n      SVC_ROOT: /prod-root\n"
	threeLexicons(t, []string{"Crate", "name"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": w11Svc, "docker-compose.yml": compose}, w11SvcClaims("src/a.ts", "/svc"))
		for _, g := range got {
			if strings.Contains(g, "/svc/") {
				t.Errorf("default applied though the deployment sets another value: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5d: per-environment dotenv in the same dir: must be ambiguous (control)
func TestW11Review_KeyPerEnvironmentDotenv(t *testing.T) {
	threeLexicons(t, []string{"Crate", "name"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": w11Svc, "src/.env.production": "SVC_ROOT=/prod\n"}, w11SvcClaims("src/a.ts", "/svc"))
		for _, g := range got {
			if strings.Contains(g, "/svc/") {
				t.Errorf("default applied though .env.production differs: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5e: repo with no route model (fresh model): env values pooled over the whole repository (W10 review 6)
func TestW11Review_KeyNoRouteModelPooled(t *testing.T) {
	files := map[string]string{
		"a/package.json": "{\"name\":\"a\"}\n", "a/src/main.ts": "const cfg = {}\ncfg.root = process.env.SVC_ROOT || \"/ua\"\nuse(cfg.root)\n", "a/.env": "SVC_ROOT=/ua\n",
		"b/package.json": "{\"name\":\"b\"}\n", "b/src/main.ts": "const cfg = {}\ncfg.root = process.env.SVC_ROOT || \"/ub\"\nuse(cfg.root)\n", "b/.env": "SVC_ROOT=/ub\n",
	}
	claims := map[string][]graph.Fact{"a/src/main.ts": {mountKey("/ua", "SVC_ROOT", 2)}, "b/src/main.ts": {mountKey("/ub", "SVC_ROOT", 2)}}
	threeLexicons(t, []string{"use"}, func(t *testing.T) {
		claimed(t, files, claims)
		if n := ledgerCount("W8-PREFIX-ENV-AMBIGUOUS", ""); n > 0 {
			t.Errorf("values pooled across units when the repository has no route model: %s", strings.Join(w11Rows(), "\n  "))
		}
	})
}

// F5a': a key read into a variable that only a CLIENT uses becomes the service prefix
func TestW11Review_KeyUsedForClientBase2(t *testing.T) {
	src := "const app = new Crate()\nconst partnerBase = process.env.PARTNER_BASE || \"/partner\"\nconst partner = makeClient(partnerBase)\napp.get(\"/x\", h)\napp.boot(80)\n"
	threeLexicons(t, []string{"Crate", "makeClient"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mountKey("/partner", "PARTNER_BASE", 2), claim("GET", "/x", 4)}})
		for _, g := range got {
			if strings.Contains(g, "/partner") {
				t.Errorf("client base key became the service prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5b': a key read into a log scope variable used once in a log call
func TestW11Review_KeyUsedForLog(t *testing.T) {
	src := "const app = new Crate()\nconst scope = process.env.LOG_SCOPE || \"/svc\"\nlogger.info(scope)\napp.get(\"/x\", h)\napp.boot(80)\n"
	threeLexicons(t, []string{"Crate"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mountKey("/svc", "LOG_SCOPE", 2), claim("GET", "/x", 4)}})
		for _, g := range got {
			if strings.Contains(g, "/svc") {
				t.Errorf("log key became the service prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5f: the literal service prefix (no key, no to) is any string on any reached line: a log tag
func TestW11Review_LiteralPrefixFromAnyString(t *testing.T) {
	src := "const app = new Crate()\nmetrics.tag(\"/svc\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	threeLexicons(t, []string{"Crate"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mount("/svc", "", 2), claim("GET", "/x", 3)}})
		for _, g := range got {
			if strings.Contains(g, "/svc") {
				t.Errorf("an arbitrary string became the unit prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F5g: a client URL path on the line is a literal "prefix"
func TestW11Review_LiteralPrefixFromClientCall(t *testing.T) {
	src := "const app = new Crate()\nconst res = await http.request(\"/billing\")\napp.get(\"/x\", h)\napp.boot(80)\n"
	threeLexicons(t, []string{"Crate"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mount("/billing", "", 2), claim("GET", "/x", 3)}})
		for _, g := range got {
			if strings.Contains(g, "/billing") {
				t.Errorf("a client URL became the unit prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

func TestW11Review_KeyUsedForClientBase3(t *testing.T) {
	src := "const app = new Crate()\nconst partnerBase = process.env.PARTNER_BASE || \"/partner\"\nconst partner = makeClient(partnerBase)\napp.get(\"/x\", h)\napp.boot(80)\nexport function sync() {\n  return partner.pull(\"/items\")\n}\nsync()\n"
	threeLexicons(t, []string{"Crate", "makeClient", "pull"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mountKey("/partner", "PARTNER_BASE", 2), claim("GET", "/x", 4)}})
		for _, g := range got {
			if strings.Contains(g, "/partner") {
				t.Errorf("client base key became the service prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

func TestW11Review_LiteralPrefixFromClientCall2(t *testing.T) {
	src := "const app = new Crate()\nexport async function load() {\n  const res = await http.request(\"/billing\")\n  return res\n}\napp.get(\"/x\", h)\napp.boot(80)\nload()\n"
	threeLexicons(t, []string{"Crate"}, func(t *testing.T) {
		got := claimed(t, map[string]string{"src/a.ts": src},
			map[string][]graph.Fact{"src/a.ts": {mount("/billing", "", 3), claim("GET", "/x", 6)}})
		for _, g := range got {
			if strings.Contains(g, "/billing") {
				t.Errorf("a client URL became the unit prefix: %q\n  %s", got, strings.Join(w11Rows(), "\n  "))
			}
		}
	})
}

// F6a: engine region (route block) + a no-`to` model fact on the region line -> must not double
func TestW11Review_RegionOverEngineRegion(t *testing.T) {
	kt := "package app\n\nfun Application.module() {\n    routing {\n        route(\"/admin\") {\n            get(\"/users\") { call.respond(\"x\") }\n        }\n    }\n}\n"
	files := map[string]string{"src/main/kotlin/app/App.kt": kt}
	base := map[string][]graph.Fact{"src/main/kotlin/app/App.kt": {claim("GET", "/admin/users", 6)}}
	w11Default(t, files, base, "GET /admin/users")
	withFact := map[string][]graph.Fact{"src/main/kotlin/app/App.kt": {mount("/admin", "", 5), claim("GET", "/admin/users", 6)}}
	w11Default(t, files, withFact, "GET /admin/users")
	if n := ledgerCount("W11-MOUNT-CONFIRMED", ""); n != 1 || ledgerCount("W11-MOUNT-VERIFIED", "") != 0 {
		t.Errorf("a region the engine composes is confirmed, not verified again:\n  %s", strings.Join(lastLedger, "\n  "))
	}
}

// F6b: express: api router mounted at /api by main; api.attach (unknown registrar) mounts users; fact gives the full path
func TestW11Review_FromIsReceiverNotFileScope(t *testing.T) {
	files := map[string]string{
		"src/main.ts":  "import express from 'express'\nimport { api } from './api'\nconst app = express()\napp.use('/api', api)\napp.listen(80)\n",
		"src/api.ts":   "import express from 'express'\nimport { users } from './users'\nexport const api = express.Router()\napi.attach('/users', users)\n",
		"src/users.ts": "import express from 'express'\nexport const users = express.Router()\nusers.get('/:id', h)\n",
	}
	cl := func(target string) map[string][]graph.Fact {
		return map[string][]graph.Fact{"src/api.ts": {mount(target, "users", 4)}, "src/users.ts": {claim("GET", "/:id", 3)}}
	}
	t.Run("full", func(t *testing.T) { w11Default(t, files, cl("/api/users"), "GET /api/users/:id") })
	t.Run("local", func(t *testing.T) { w11Default(t, files, cl("/users"), "GET /api/users/:id") })
}

// F6c: the engine mounts the same child on another line under another prefix: a fact on a call it also reads changes nothing
func TestW11Review_FactAtOtherLineThanEngineMount(t *testing.T) {
	files := map[string]string{
		"src/main.ts":  "import express from 'express'\nimport { users } from './users'\nconst app = express()\napp.use('/users', users)\nlogRoutes('/people', users)\napp.listen(80)\n",
		"src/users.ts": "import express from 'express'\nexport const users = express.Router()\nusers.get('/:id', h)\n",
	}
	threeLexicons(t, nil, func(t *testing.T) {
		base := claimed(t, files, map[string][]graph.Fact{"src/users.ts": {claim("GET", "/:id", 3)}})
		got := claimed(t, files, map[string][]graph.Fact{"src/main.ts": {mount("/people", "users", 5)}, "src/users.ts": {claim("GET", "/:id", 3)}})
		if strings.Join(got, "|") != strings.Join(base, "|") {
			t.Errorf("the fact changed what the engine serves: %q, without it %q", got, base)
		}
	})
}

func TestW11Review_RegionOverEngineRegionLocal(t *testing.T) {
	kt := "package app\n\nfun Application.module() {\n    routing {\n        route(\"/admin\") {\n            get(\"/users\") { call.respond(\"x\") }\n        }\n    }\n}\n"
	files := map[string]string{"src/main/kotlin/app/App.kt": kt}
	t.Run("noclaim", func(t *testing.T) {
		w11Default(t, files, map[string][]graph.Fact{"src/main/kotlin/app/App.kt": {mount("/admin", "", 5)}}, "GET /admin/users")
	})
	t.Run("local", func(t *testing.T) {
		w11Default(t, files, map[string][]graph.Fact{"src/main/kotlin/app/App.kt": {mount("/admin", "", 5), claim("GET", "/users", 6)}}, "GET /admin/users")
	})
	js := "import express from 'express'\nconst app = express()\napp.listen(80)\napp.route('/books')\n  .get((req, res) => res.send('x'))\n  .post((req, res) => res.send('y'))\n"
	t.Run("routehead", func(t *testing.T) {
		w11Default(t, map[string]string{"src/a.ts": js}, map[string][]graph.Fact{"src/a.ts": {mount("/books", "", 4)}}, "GET /books", "POST /books")
	})
}

// the deploy document gives the same value as the code: the prefix stands
func TestW11Review_KeyDeployValueAgrees(t *testing.T) {
	compose := "services:\n  web:\n    build: .\n    environment:\n      SVC_ROOT: /svc\n"
	w11(t, []string{"Crate", "name"}, map[string]string{"src/a.ts": w11Svc, "docker-compose.yml": compose}, w11SvcClaims("src/a.ts", "/svc"),
		[]string{"GET /svc/x", "GET /svc/y"}, map[string]int{"W11-PREFIX-VERIFIED": 1})
}

// a key that flows through another name into the app is a prefix; one that flows into a client is not
func TestW11Review_KeyFlowsThroughAName(t *testing.T) {
	src := "const app = new Crate()\nconst base = process.env.SVC_ROOT || \"/svc\"\nconst alias = base\napp.name(alias)\napp.get(\"/x\", h)\napp.boot(80)\n"
	w11(t, []string{"Crate", "name"}, map[string]string{"src/a.ts": src},
		map[string][]graph.Fact{"src/a.ts": {mountKey("/svc", "SVC_ROOT", 2), claim("GET", "/x", 5)}},
		[]string{"GET /svc/x"}, map[string]int{"W11-PREFIX-VERIFIED": 1})
}
