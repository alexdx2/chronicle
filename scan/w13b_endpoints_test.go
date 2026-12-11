package scan

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// W13b part 3 (E3): a unit-wide prefix that is configured by an expression is read through the repository's value
// resolver, the way a mount or scope prefix is. What the repository gives, applies and the front part is complete;
// what it does not give is unknown, not empty.

// engineAddrs lists the composed routes of the fixture with their records, by "VERB /path".
func engineAddrs(t *testing.T, files map[string]string) map[string]graph.EndpointAddr {
	t.Helper()
	root, names := writeFixture(t, files)
	tbl, _ := ReadConfigHosts(root, names)
	load := func(p string) *lexis.File {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			return nil
		}
		return lexis.Scan(p, raw, nil)
	}
	out := map[string]graph.EndpointAddr{}
	for _, r := range tbl.ComposedRoutes(load) {
		out[strings.TrimSpace(r.Method+" "+r.Path)] = r.Addr
	}
	return out
}

func addrText(a graph.EndpointAddr) string {
	b, c := "<absent>", "<absent>"
	if a.BasePath != nil {
		b = `"` + *a.BasePath + `"`
	}
	if a.BaseComplete != nil {
		c = "false"
		if *a.BaseComplete {
			c = "true"
		}
	}
	return "declared=" + a.DeclaredPath + " base=" + b + " complete=" + c
}

func wantAddrs(t *testing.T, got map[string]graph.EndpointAddr, want map[string]string) {
	t.Helper()
	var g, w []string
	for k, v := range got {
		g = append(g, k+" "+addrText(v))
	}
	for k, v := range want {
		w = append(w, k+" "+v)
	}
	sort.Strings(g)
	sort.Strings(w)
	if strings.Join(g, "\n") != strings.Join(w, "\n") {
		t.Errorf("routes:\n got %q\nwant %q", g, w)
	}
}

const w13nestController = "import { Controller, Get } from '@nestjs/common'\n@Controller('cats')\nexport class Cats {\n  @Get('me') me() {}\n}\n"

func w13nestMain(arg string) string {
	return "import { NestFactory } from '@nestjs/core'\nasync function boot() {\n  const app = await NestFactory.create(AppModule)\n  app.setGlobalPrefix(" + arg + ")\n  await app.listen(3000)\n}\nboot()\n"
}

// 4: an environment read with a non-empty default is a prefix; it is complete.
func TestW13p3UnitPrefixFromEnvReadWithDefault(t *testing.T) {
	files := map[string]string{
		"nest/package.json":           `{"name":"nest"}`,
		"nest/src/main.ts":            w13nestMain("process.env.API_PREFIX || 'api'"),
		"nest/src/cats.controller.ts": w13nestController,
	}
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /api/cats/me": `declared=/me base="/api/cats" complete=true`})
}

// 4b: the same expression read from a settings object of the repository.
func TestW13p3UnitPrefixFromSettingsField(t *testing.T) {
	files := map[string]string{
		"nest/package.json":           `{"name":"nest"}`,
		"nest/src/main.ts":            "import { NestFactory } from '@nestjs/core'\nimport { settings } from './settings'\nasync function boot() {\n  const app = await NestFactory.create(AppModule)\n  app.setGlobalPrefix(settings.prefix)\n}\nboot()\n",
		"nest/src/settings.ts":        "export const settings = { prefix: 'svc' }\n",
		"nest/src/cats.controller.ts": w13nestController,
	}
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /svc/cats/me": `declared=/me base="/svc/cats" complete=true`})
}

// 4c: an environment read nothing gives a value for is unknown: no prefix in the path (as before), and the record
// says the front part is incomplete.
func TestW13p3UnitPrefixFromEnvReadNoValueIsUnknown(t *testing.T) {
	files := map[string]string{
		"nest/package.json":           `{"name":"nest"}`,
		"nest/src/main.ts":            w13nestMain("process.env.GLOBAL_PREFIX"),
		"nest/src/cats.controller.ts": w13nestController,
	}
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /cats/me": `declared=/me base="/cats" complete=false`})
	// a deployment value of the same repository settles it
	files["nest/.env"] = "GLOBAL_PREFIX=/edge\n"
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /edge/cats/me": `declared=/me base="/edge/cats" complete=true`})
}

const w13springController = "package a;\nimport org.springframework.web.bind.annotation.*;\n@RestController\n@RequestMapping(\"/orders\")\npublic class OrderController {\n  @GetMapping(\"/{id}\")\n  public String get(@PathVariable String id) { return id; }\n}\n"

func w13springFiles(props string, extra map[string]string) map[string]string {
	files := map[string]string{
		"pom.xml": "<project><dependencies><dependency><artifactId>spring-boot-starter-web</artifactId></dependency></dependencies></project>",
		"src/main/resources/application.properties": props,
		"src/main/java/a/OrderController.java":      w13springController,
	}
	for k, v := range extra {
		files[k] = v
	}
	return files
}

// 5: a context path configured as `${KEY:}` whose KEY nothing in the repository sets: the unit declared that a
// prefix is configurable and the repository does not say what it is: unknown, not empty.
func TestW13p3EmptyDefaultNoValueIsUnknown(t *testing.T) {
	files := w13springFiles("server.servlet.context-path=${CONTEXT_PATH:}\n", nil)
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /orders/{id}": `declared=/{} base="/orders" complete=false`})
}

// 5b: the same with a deployment document of the repository that sets KEY: the deployment value applies.
func TestW13p3EmptyDefaultWithDeployValueIsResolved(t *testing.T) {
	compose := "services:\n  shop:\n    build: .\n    environment:\n      CONTEXT_PATH: /shop\n"
	files := w13springFiles("server.servlet.context-path=${CONTEXT_PATH:}\n", map[string]string{"docker-compose.yml": compose})
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /shop/orders/{id}": `declared=/{} base="/shop/orders" complete=true`})
}

// 5c: a property that refers to another property of the module's configuration.
func TestW13p3ContextPathFromAnotherProperty(t *testing.T) {
	files := w13springFiles("app.base=/portal\nserver.servlet.context-path=${app.base}\n", nil)
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /portal/orders/{id}": `declared=/{} base="/portal/orders" complete=true`})
}

// 5d: a literal and a non-empty default are what they were: complete, no resolver involved.
func TestW13p3ContextPathLiteralAndDefaultAreComplete(t *testing.T) {
	files := w13springFiles("server.servlet.context-path=/api\n", nil)
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /api/orders/{id}": `declared=/{} base="/api/orders" complete=true`})
	files = w13springFiles("server.servlet.context-path=${CONTEXT_PATH:/dflt}\n", nil)
	wantAddrs(t, engineAddrs(t, files), map[string]string{"GET /dflt/orders/{id}": `declared=/{} base="/dflt/orders" complete=true`})
}
