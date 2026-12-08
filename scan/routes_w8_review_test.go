package scan

import (
	"sort"
	"strings"
	"testing"
)

// Negatives of the W8 review (items 1.4, 3.4, 4): each runs under the shipped and the stripped lexicon.

// 1.4: a router that mounts a router made by the same constructor is the application, not a part.
func TestW8SameConstructorValueThatMountsIsARoot(t *testing.T) {
	wantW8(t, map[string]string{
		"package.json": "{}",
		"src/app.ts":   "import { Tarn } from 'tarn'\nconst app = new Tarn()\nconst books = new Tarn()\nbooks.get('/', h)\napp.get('/ping', h)\napp.route('/books', books)\nexport default app\n",
		"src/admin.ts": "import { Fell } from 'fell'\nconst adm = new Fell()\nadm.get('/stats', h)\nadm.listen(3001)\n",
	}, "GET /ping", "GET /books", "GET /stats")
	wantW8(t, map[string]string{
		"go.mod":  "module x\n",
		"main.go": "package main\n\nfunc main() {\n\tr := hub.NewZone()\n\tr.Get(\"/health\", h)\n\tapi := hub.NewZone()\n\tapi.Get(\"/users\", h)\n\tr.Mount(\"/api\", api)\n\tm := hub.NewMux()\n\tm.Get(\"/metrics\", h)\n\thub.Serve(\":9\", r)\n}\n",
	}, "GET /health", "GET /api/users", "GET /metrics")
}

// 1.4: the constructor of a name is the one of its own scope, not of another function's value of the name.
func TestW8ConstructorIsTheOneOfTheValuesScope(t *testing.T) {
	wantW8(t, map[string]string{
		"src/a.ts": "const app = new Crate()\nconst books = new Crate()\nbooks.get('/', h)\napp.get('/ping', h)\napp.adopt('/books', books)\n" +
			"export function worker() {\n  const app = makeHost()\n  app.get('/w', h)\n}\nworker()\n",
	}, "GET /ping", "GET /books", "GET /w")
}

// 3.4: an option that names an address (baseURL) is the base of a client, never the prefix of a router.
func TestW8AddressOptionIsNoRoutePrefix(t *testing.T) {
	wantW8(t, map[string]string{
		"src/a.ts": "const srv = new Crate({ baseURL: '/api' })\nsrv.get('/users', h)\nsrv.boot(80)\n",
	}, "GET /users")
	wantW8(t, map[string]string{
		"src/a.ts": "const srv = new Crate({ prefix: '/api' })\nsrv.get('/users', h)\nsrv.boot(80)\n",
	}, "GET /api/users")
}

// A name in the position of a prefix that reads as no path is never guessed: the routes stay unprefixed.
func TestW8NonPathPrefixIsNeverGuessed(t *testing.T) {
	wantW8(t, map[string]string{
		"routes.php": "<?php\n$x->bay($someVar, function ($g) {\n    $g->get('/z', $h);\n});\n",
	}, "GET /z")
}

// The negatives of the spec compose exactly what they composed before W8: nothing, except the one
// client call the pre-W8 engine already read as a registration.
func TestW8NegativesComposeExactly(t *testing.T) {
	bothLexicons(t, func(t *testing.T) {
		cases := map[string]struct {
			src  string
			want []string
		}{
			"watch.ts":    {"import fs from 'fs'\nfs.watch(\"/var/log\", (e) => log(e))\n", nil},
			"cache.ts":    {"const v = cache.get(\"/k\")\n", nil},
			"mw.ts":       {"app.use(cors())\n", nil},
			"gotest.go":   {"package x\n\nfunc TestX(t *T) {\n\tt.run(\"/x\", func(t *T) {})\n}\n", nil},
			"lane.php":    {"<?php\n$x->bay($someVar, fn() => 1);\n", nil},
			"nosites.ts":  {"bay(\"/x\", () => { it('works', () => {}) })\n", nil},
			"client.ts":   {"import http from 'http'\nhttp.get(\"/v1/x\")\n", []string{"GET /v1/x"}},
			"spec/a.ts":   {"describe(\"/x\", () => { it('y', () => {}) })\n", nil},
			"src/lane.kt": {"fun m() {\n    lane(\"/v1\") { log(\"x\") }\n}\n", nil},
		}
		var names []string
		for n := range cases {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, name := range names {
			c := cases[name]
			got := routesOnly(t, map[string]string{name: c.src})
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("%s composed %q, want %q", name, got, c.want)
			}
		}
	})
}
