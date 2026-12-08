package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/manifest"
)

// Review of W9 (1.3 - 1.7, section 3, section 4): each case ran wrong on the reviewed tree. Route cases run under
// Default, Stripped and Poisoned(<the fixture's invented callee names>).

func ledgerCodes(tbl *graph.ConfigHosts) map[string]int {
	out := map[string]int{}
	if tbl != nil && tbl.RouteModel != nil {
		for _, l := range tbl.RouteModel.Ledger {
			out[l.Code]++
		}
	}
	return out
}

// 1.3: a path under a key that is no path or prefix name is an option of something else, never a scope path.
func TestW9ReviewOptionPathsNeedAPrefixName(t *testing.T) {
	wantW9(t, []string{"register"}, map[string]string{
		"src/index.ts": "import Fastify from 'fastify'\nimport users from './users'\nconst app = Fastify()\napp.register(users, { redirectTo: '/login' })\napp.listen({ port: 3000 })\n",
		"src/users.ts": "export default async function users(app) {\n  app.get('/me', h)\n}\n",
	}, "GET /me")
	wantW9(t, []string{"use", "users"}, map[string]string{
		"src/index.ts": "import express from 'express'\nimport { users } from './users'\nconst app = express()\napp.use(users({ loginPage: '/login' }))\napp.listen(3000)\n",
		"src/users.ts": "import { Router } from 'express'\nexport function users(opts) {\n  const r = Router()\n  r.get('/me', h)\n  return r\n}\n",
	}, "GET /me")
	// the same call under a key that names a path: a scope path
	wantW9(t, []string{"register"}, map[string]string{
		"src/index.ts": "import Fastify from 'fastify'\nimport users from './users'\nconst app = Fastify()\napp.register(users, { prefix: '/u' })\napp.listen({ port: 3000 })\n",
		"src/users.ts": "export default async function users(app) {\n  app.get('/me', h)\n}\n",
	}, "GET /u/me")
}

// 1.4: a route object whose handler sits in a nested object is a registration (and so no outgoing call).
func TestW9ReviewRouteObjectWithNestedHandler(t *testing.T) {
	wantW9(t, []string{"listUsers"}, map[string]string{
		"src/server.js": "const Hapi = require('@hapi/hapi')\nconst server = Hapi.server({ port: 3000 })\nserver.route({ method: 'GET', path: '/users', options: { handler: listUsers, auth: false } })\nserver.route({ method: 'POST', path: '/users', handler: createUser })\nserver.start()\n",
	}, "GET /users", "POST /users")
	wantW9(t, []string{"route"}, map[string]string{
		"src/server.js": "const Hapi = require('@hapi/hapi')\nconst server = Hapi.server({ port: 3000 })\nserver.route({ method: 'GET', path: '/a', config: { handler: (r, h) => 'x' } })\nserver.start()\n",
	}, "GET /a")
	// no handler anywhere in the object: a request, not a registration
	threeLexicons(t, []string{"info"}, func(t *testing.T) {
		if got := routesOnly(t, map[string]string{"src/a.js": "log.info({ method: 'GET', path: '/a', meta: { id: 1, tag: 'x' } })\n"}); len(got) != 0 {
			t.Errorf("composed %q", got)
		}
	})
}

// A plain mount read twice the same way is one reading and writes no W9-MOUNT-DUP row.
func TestW9ReviewIdenticalReadingsWriteNoDupRow(t *testing.T) {
	for _, call := range []string{"mountAt", "use"} {
		files := map[string]string{
			"src/app.ts": "import express from 'express'\nimport { buildApi } from './api'\nconst app = express()\napp." + call + "('/api', buildApi())\napp.listen(3)\n",
			"src/api.ts": "import { Router } from 'express'\nexport function buildApi() {\n  const r = Router()\n  r.get('/x', h)\n  return r\n}\n",
		}
		threeLexicons(t, []string{"mountAt"}, func(t *testing.T) {
			got, tbl := engineRoutes(t, files)
			if len(got) != 1 || !strings.HasPrefix(got[0], "GET /api/x ") {
				t.Errorf("%s: routes %q", call, got)
			}
			if n := ledgerCodes(tbl)[graph.CodeMountDup]; n != 0 {
				t.Errorf("%s: %d W9-MOUNT-DUP rows for one reading: %+v", call, n, tbl.RouteModel.Ledger)
			}
		})
	}
}

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	gitT(t, root, "init", "-q")
	for p, body := range files {
		writeT(t, root, p, body)
	}
	gitT(t, root, "add", "-A")
	gitT(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x")
	return root
}

// 1.5: the profile scope re-adds an application file that holds routes, never a sample or a document (at any
// depth), whatever the scope's excludes say.
func TestW9ReviewScopeReAddSkipsExcludedAndSamples(t *testing.T) {
	const app = "const express = require('express')\nconst app = express()\napp.get('/hello', (req, res) => res.send('hi'))\napp.listen(3000)\n"
	root := gitRepo(t, map[string]string{
		"package.json":            "{\"name\":\"lib\"}\n",
		"src/index.ts":            "export function plugin() { return 1 }\n",
		"server/api.js":           app,
		"examples/basic/app.js":   app,
		"docs/snippets/app.js":    app,
		"pkg/examples/inner/a.js": app,
	})
	inv, err := BuildInventory(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	cfg := manifest.ScanConfig{Include: []string{"src/**"}, Exclude: []string{"examples/**", "docs/**"}}
	got := strings.Join(droppedRootFiles(inv.Paths(), &cfg, inv), ",")
	if got != "server/api.js" {
		t.Errorf("re-added %q, want only server/api.js", got)
	}
}

// 1.6 lives in graph (calls_dead tests). 1.7: the files R7 admits.
func TestW9ReviewAdmissionByContent(t *testing.T) {
	root, names := writeFixture(t, map[string]string{
		"Gemfile":               "source \"https://rubygems.org\"\ngem \"rails\"\n",
		"Rakefile":              "require_relative \"config/application\"\nRails.application.load_tasks\n",
		"config.ru":             "require_relative \"config/environment\"\nrun Rails.application\n",
		"config/application.rb": "module X; end\n",
		"config/environment.rb": "x = 1\n",
		"bin/rails":             "#!/usr/bin/env ruby\nAPP_PATH = File.expand_path(\"../config/application\", __dir__)\nrequire_relative \"../config/boot\"\n",
		"config/boot.rb":        "x=1\n",
		"bin/dev":               "#!/usr/bin/env sh\nexec foreman start -f Procfile.dev \"$@\"\n",
		"Procfile.dev":          "web: bin/rails server\n",
		"scripts/deploy":        "#!/bin/bash\nsource \"scripts/env\"\necho \"app/main\"\n",
		"app/main.py":           "x=1\n",
		"Dockerfile.prod":       "FROM ruby\nCOPY \"app/main\" .\n",
		"LICENSE":               "MIT\n",
		"data/Order.avsc":       "{\"type\": \"record\"}\n",
		"app/catalog.rb":        "require_relative \"../data/Order.avsc\"\n",
	})
	adm := admitByContent(newSourceStore(root, &graph.ConfigHosts{}), lexicon.Default(), names)
	for _, p := range []string{"config.ru", "Rakefile", "bin/rails"} {
		if adm[p] != ".rb" {
			t.Errorf("%s not admitted as ruby: %v", p, adm)
		}
	}
	for _, p := range []string{"scripts/deploy", "bin/dev", "Gemfile", "Procfile.dev", "Dockerfile.prod", "LICENSE", "data/Order.avsc"} {
		if adm[p] != "" {
			t.Errorf("%s admitted as %q", p, adm[p])
		}
	}
}

// Section 3: every admission and every early return of the route engine writes a code.
func TestW9ReviewAdmissionWritesRows(t *testing.T) {
	files := map[string]string{
		"boot":           "require_relative \"app/a\"\nSwitch.new(\"/a\" => AView.new)\n",
		"app/a.rb":       "class AView\n  get \"/x\" do\n  end\nend\n",
		"scripts/deploy": "#!/bin/bash\nsource \"scripts/env\"\necho \"app/a\"\n",
	}
	_, tbl := engineRoutes(t, files)
	codes := ledgerCodes(tbl)
	if codes[graph.CodeAdmitFile] != 1 {
		t.Errorf("admitted files rows = %d, want 1: %v", codes[graph.CodeAdmitFile], codes)
	}
	if codes[graph.CodeAdmitSkip] != 1 {
		t.Errorf("skipped scripts rows = %d, want 1: %v", codes[graph.CodeAdmitSkip], codes)
	}
}

func TestW9ReviewScopeAndUnitCallSkipsWriteRows(t *testing.T) {
	// a registrar the vocabulary reads as a leaf site, whose argument holds routes, is a scope; the same call is no
	// application-wide prefix
	defer lexicon.UseForTest(lexicon.Poisoned("weave"))()
	got, tbl := engineRoutes(t, map[string]string{
		"src/main.ts": "import { kit } from './kit'\nsrv.weave(\"/p\", kit)\n",
		"src/kit.ts":  "export const kit = {\n  setup(s) {\n    s.get(\"/x\", h)\n    s.post(\"/y\", h)\n  },\n}\n",
	})
	if len(got) != 2 || !strings.HasPrefix(got[0], "GET /p/x") {
		t.Errorf("routes %q", got)
	}
	codes := ledgerCodes(tbl)
	if codes[graph.CodeScopeNotSite] != 1 || codes[graph.CodeUnitCallSkip] != 1 {
		t.Errorf("rows %v", codes)
	}
}

// Section 4: the cost of a route file grows linearly with its routes.
func denseExpress(n int) map[string]string {
	var b strings.Builder
	b.WriteString("import express from 'express'\nconst app = express()\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "app.get('/r%d', (req, res) => { res.json(svc.load(req.params.id, opts(%d))) })\n", i, i)
	}
	b.WriteString("app.listen(3000)\n")
	return map[string]string{"src/big.ts": b.String()}
}

func TestW9ReviewDenseFileIsLinear(t *testing.T) {
	timeIt := func(n int) (time.Duration, int) {
		st := time.Now()
		got, _ := engineRoutes(t, denseExpress(n))
		return time.Since(st), len(got)
	}
	timeIt(200) // warm
	best := func(n int) (time.Duration, int) { // the fastest of three runs: shared CI runners are noisy
		d, c := timeIt(n)
		for i := 0; i < 2; i++ {
			if d2, _ := timeIt(n); d2 < d {
				d = d2
			}
		}
		return d, c
	}
	small, ns := best(750)
	big, nb := best(3000)
	if ns != 750 || nb != 3000 {
		t.Fatalf("routes %d and %d", ns, nb)
	}
	// four times the routes: linear work is about 4x; a quadratic pass is about 16x
	if big > small*9 {
		t.Errorf("750 routes took %v, 3000 took %v: not linear", small, big)
	}
}

func BenchmarkDenseExpressFile(b *testing.B) {
	files := denseExpress(3000)
	root := b.TempDir()
	for p, body := range files {
		full := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(body), 0o644)
	}
	names := []string{"src/big.ts"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ReadConfigHosts(root, names)
	}
}
