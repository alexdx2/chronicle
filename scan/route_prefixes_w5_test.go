package scan

import (
	"strings"
	"testing"
)

// Spec W5: a prefix is a string literal, or a constant the scan resolves.
// An identifier, an environment read, a template expression or an empty value
// is never one, and never becomes a `:` / `:NAME` segment of a route.
func TestRoutePrefixW5_NonLiteralNeverAPrefix(t *testing.T) {
	tbl := routeFixture(t, map[string]string{
		"node/package.json": `{"name":"node"}`,
		"node/src/main.ts": "import express from 'express'\nimport usersRouter from './users'\nimport adminRouter from './admin'\nimport opsRouter from './ops'\n" +
			"const app = express()\nconst BASE = process.env.API_BASE\n" +
			"app.use(BASE, usersRouter)\n" +
			"app.use(process.env.ADMIN_BASE, adminRouter)\n" +
			"app.use(`${process.env.ROOT}/v2`, opsRouter)\n",
		"node/src/users.ts": "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",
		"node/src/admin.ts": "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",
		"node/src/ops.ts":   "import { Router } from 'express'\nexport const r = Router()\nr.get('/me', h)\nexport default r\n",

		"nest/package.json":           `{"name":"nest"}`,
		"nest/src/main.ts":            "import { NestFactory } from '@nestjs/core'\nasync function boot() {\n  const app = await NestFactory.create(AppModule)\n  app.setGlobalPrefix(process.env.GLOBAL_PREFIX)\n  await app.listen(3000)\n}\n",
		"nest/src/cats.controller.ts": "import { Controller, Get } from '@nestjs/common'\n@Controller('cats')\nexport class Cats {\n  @Get('me') me() {}\n}\n",

		"fast/package.json":  `{"name":"fast"}`,
		"fast/src/app.ts":    "import Fastify from 'fastify'\nimport plugin from './plugin'\nconst fastify = Fastify()\nfastify.register(plugin, { prefix: process.env.API_PREFIX })\nfastify.register(plugin, { prefix: PREFIX_FROM_NOWHERE })\n",
		"fast/src/plugin.ts": "import { FastifyPluginAsync } from 'fastify'\nconst p: FastifyPluginAsync = async (f) => { f.get('/me', h) }\nexport default p\n",

		"py/pyproject.toml": "[project]\nname='py'\n",
		"py/app/main.py":    "from fastapi import FastAPI\nfrom app import users\napp = FastAPI()\napp.include_router(users.router, prefix=settings.API_PREFIX)\napp.include_router(users.router, prefix=os.environ['PFX'])\n",
		"py/app/users.py":   "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/me')\ndef me(): pass\n",

		"go/go.mod":      "module example.com/go\n",
		"go/cmd/main.go": "package main\n\nimport \"github.com/go-chi/chi/v5\"\n\nfunc main() {\n\tr := chi.NewRouter()\n\tr.Mount(basePath, sub())\n\tr.Mount(os.Getenv(\"BASE\"), sub())\n}\n",
		"go/cmd/sub.go":  "package main\n\nimport \"github.com/go-chi/chi/v5\"\n\nfunc sub() chi.Router {\n\tr := chi.NewRouter()\n\tr.Get(\"/me\", h)\n\treturn r\n}\n",
	})
	for file, in := range map[string]string{
		"node/src/users.ts": "/me", "node/src/admin.ts": "/me", "node/src/ops.ts": "/me",
		"nest/src/cats.controller.ts": "/me",
		"fast/src/plugin.ts":          "/me",
		"py/app/users.py":             "/me",
		"go/cmd/sub.go":               "/me",
	} {
		got := tbl.ApplyRoutePrefix(file, in)
		if got.Path != in {
			t.Errorf("%s: %s became %q (sites %+v): a non-literal was taken for a prefix", file, in, got.Path, got.Sites)
		}
		if strings.Contains(got.Path, ":") || strings.Contains(got.Path, "$") {
			t.Errorf("%s: %q holds a parameter segment made of a prefix", file, got.Path)
		}
	}
}
