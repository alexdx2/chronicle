package scan

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// Mechanisms of the engine that no framework owns: a table handed to an including call, a block
// call, a registration that makes a function count, a call that serves the path it stands in.

func TestEngineIncludeOfARouterTable(t *testing.T) {
	wantRoutes(t, map[string]string{
		"crm/urls.py": `from django.urls import include, path
from rest_framework.routers import DefaultRouter
from customers.views import CustomerViewSet
from crm import views

router = DefaultRouter()
router.register(r"customers", CustomerViewSet)

urlpatterns = [
    path("api/", include(router.urls)),
    path("ping/", views.ping),
]
`,
		"customers/views.py": `from rest_framework import viewsets

class CustomerViewSet(viewsets.ModelViewSet):
    pass
`,
	},
		"GET /api crm/urls.py:06",
		"GET /api/customers customers/views.py:03", "POST /api/customers customers/views.py:03",
		"GET /api/customers/{pk} customers/views.py:03", "PUT /api/customers/{pk} customers/views.py:03",
		"PATCH /api/customers/{pk} customers/views.py:03", "DELETE /api/customers/{pk} customers/views.py:03",
		"/ping crm/urls.py:11",
	)
}

const dslRoutes = `package com.acme

import org.springframework.context.annotation.Bean
import org.springframework.context.annotation.Configuration
import org.springframework.web.reactive.function.server.coRouter

@Configuration
class InventoryRoutes {

    @Bean
    fun inventoryRouter(handler: Handler) = coRouter {
        "/internal".nest {
            accept(APPLICATION_JSON).nest {
                POST("/reservations", handler::create)
                GET("/stock/{sku}", handler::stock)
            }
        }
    }
}
`

// A call that is only a trailing block (`"/p".nest { }`) is a mounting call: its literal receiver is the prefix.
func TestEngineBlockCallWithALiteralReceiver(t *testing.T) {
	wantRoutes(t, map[string]string{"src/InventoryRoutes.kt": dslRoutes},
		"POST /internal/reservations src/InventoryRoutes.kt:14",
		"GET /internal/stock/{sku} src/InventoryRoutes.kt:15",
	)
}

// A function whose registration annotation the framework reads only inside a holder type is inert
// in a type that has none: nothing registers it, so it serves nothing.
func TestEngineRegistrationNeedsAHolder(t *testing.T) {
	inert := strings.Replace(dslRoutes, "@Configuration\n", "", 1)
	wantRoutes(t, map[string]string{"src/AdminRoutes.kt": inert})
}

// `use('/graphql', mw, expressMiddleware(server))`: the call with no path of its own serves the path of the
// mounting call it stands in.
func TestEngineCallServesThePathOfItsMount(t *testing.T) {
	wantRoutes(t, map[string]string{
		"src/app.ts": `import express from 'express'
import { expressMiddleware } from '@apollo/server/express4'
const app = express()
app.get('/healthz', (req, res) => res.end())
app.use('/graphql', express.json(), expressMiddleware(server))
`,
	},
		"GET /healthz src/app.ts:04",
		"POST /graphql src/app.ts:05",
	)
}

// Nested modules: the longest module path states the directory an import names, whatever the map order.
func TestEngineGoNestedModulesPickTheLongestModulePath(t *testing.T) {
	files := map[string]string{
		"go.mod":       "module example.com/a\n\ngo 1.22\n",
		"b/go.mod":     "module example.com/a/b\n\ngo 1.22\n",
		"cmd/main.go":  "package main\n\nimport (\n\t\"example.com/a/b/api\"\n\t\"net/http\"\n)\n\nfunc main() {\n\tmux := http.NewServeMux()\n\tapi.Register(mux)\n}\n",
		"b/api/api.go": "package api\n\nimport \"net/http\"\n\nfunc Register(mux *http.ServeMux) {\n\tmux.HandleFunc(\"GET /ping\", nil)\n}\n",
		"api/api.go":   "package api\n\nimport \"net/http\"\n\nfunc Register(mux *http.ServeMux) {\n\tmux.HandleFunc(\"GET /wrong\", nil)\n}\n",
	}
	for i := 0; i < 20; i++ {
		got, _ := engineRoutes(t, files)
		for _, r := range got {
			if strings.Contains(r, "/wrong") && !strings.Contains(r, "api/api.go") {
				t.Fatalf("run %d: %v", i, got)
			}
		}
	}
	root, names := writeFixture(t, files)
	cfg, _ := ReadConfigHosts(root, names)
	b := &routeBuilder{code: cfg.Code, modRoots: map[string]string{".": "example.com/a", "b": "example.com/a/b"}}
	for i := 0; i < 50; i++ {
		fs := b.moduleFiles("cmd/main.go", "example.com/a/b/api")
		if len(fs) != 1 || fs[0] != "b/api/api.go" {
			t.Fatalf("run %d: example.com/a/b/api names %v, want b/api/api.go (the longest module path wins)", i, fs)
		}
	}
}

// The same repository read again gives the same bytes: no map order reaches the output.
func TestEngineOutputIsDeterministic(t *testing.T) {
	files := map[string]string{
		"app/urls.py": `from rest_framework import routers
from .views import ReadOnly, Partial, Plain

router = routers.SimpleRouter()
router.register(r"reports", ReadOnly)
router.register("parts", Partial)
router.register("plain", Plain)
urlpatterns = router.urls
`,
		"app/views.py": `from rest_framework import mixins, viewsets
from rest_framework.decorators import action

class ReadOnly(viewsets.ModelViewSet):
    @action(detail=False, methods=["get", "post"])
    def recent(self, request):
        pass

    @action(detail=True, methods=["post"])
    def block(self, request, pk=None):
        pass

class Partial(mixins.ListModelMixin, mixins.UpdateModelMixin, viewsets.GenericViewSet):
    pass

class Plain(viewsets.ViewSet):
    def list(self, request):
        pass

    def destroy(self, request, pk=None):
        pass
`,
		"go.mod":       "module example.com/a\n\ngo 1.22\n",
		"b/go.mod":     "module example.com/a/b\n\ngo 1.22\n",
		"cmd/main.go":  "package main\n\nimport (\n\t\"example.com/a/b/api\"\n\t\"net/http\"\n)\n\nfunc main() {\n\tmux := http.NewServeMux()\n\tapi.Register(mux)\n}\n",
		"b/api/api.go": "package api\n\nimport \"net/http\"\n\nfunc Register(mux *http.ServeMux) {\n\tmux.HandleFunc(\"GET /ping\", nil)\n}\n",
		"src/K.kt":     dslRoutes,
		"src/app.ts": `import express from 'express'
const a = express.Router()
const b = express.Router()
const app = express()
a.get('/one', h)
b.get('/two', h)
app.use('/a', a)
app.use('/b', b)
`,
	}
	root, names := writeFixture(t, files)
	var first []byte
	for i := 0; i < 8; i++ {
		cfg, _ := ReadConfigHosts(root, names)
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = b
			continue
		}
		if string(b) != string(first) {
			t.Fatalf("run %d differs from run 0", i)
		}
	}
}

// A prefix written as a constant of another file is the constant's value; a name that is no path
// (a middleware) is never a prefix.
func TestEnginePrefixFromConstant(t *testing.T) {
	wantRoutes(t, map[string]string{
		"src/consts.ts": "export const API_PREFIX = '/api/v2';\n",
		"src/app.ts":    "const app = express();\nconst users = require('./users');\nconst cors = require('cors');\napp.use(API_PREFIX, users);\napp.use(cors, users2);\napp.listen(1);\n",
		"src/users.ts":  "const r = require('express').Router();\nr.get('/u', h);\n",
	},
		"GET /api/v2/u src/users.ts:02",
	)
}

// A router mounted under two different prefixes is served under both (nothing is guessed, nothing is lost);
// a sub-router nothing mounts serves nothing.
func TestEngineRouterMountedTwiceAndOrphan(t *testing.T) {
	wantRoutes(t, map[string]string{
		"src/main2.js":  "const app = express();\nconst t = require('./twice');\napp.use('/a', t);\napp.use('/b', t);\n",
		"src/twice.js":  "const r = require('express').Router();\nr.get('/x', h);\nmodule.exports = r;\n",
		"src/orphan.js": "const router = require('express').Router();\nconst sub = require('./sub');\nrouter.use('/o', sub);\n",
		"src/sub.js":    "const r = require('express').Router();\nr.get('/x', h);\n",
	},
		"GET /a/x src/twice.js:02",
		"GET /b/x src/twice.js:02",
	)
}

// FastAPI: a prefix given as an attribute of an imported settings object, and a Flask blueprint
// whose registration prefix replaces its own.
func TestEnginePythonPrefixThroughSettingsAndReplacement(t *testing.T) {
	wantRoutes(t, map[string]string{
		"app/main.py": `from fastapi import FastAPI
from app.routers.items import router as items_router
from app.core.config import settings
app = FastAPI()
app.include_router(items_router, prefix=settings.API_V1_STR)
`,
		"app/routers/items.py": "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/items')\ndef items():\n    pass\n",
		"app/core/config.py":   "class Settings:\n    API_V1_STR: str = \"/api/v1\"\nsettings = Settings()\n",
		"flask/app.py":         "from flask import Flask\nfrom .views import bp\napp = Flask(__name__)\napp.register_blueprint(bp, url_prefix='/v2')\n",
		"flask/views.py":       "from flask import Blueprint\nbp = Blueprint('x', __name__, url_prefix='/own')\n@bp.get('/list')\ndef lst():\n    pass\n",
	},
		"GET /api/v1/items app/routers/items.py:03",
		"GET /v2/list flask/views.py:03",
	)
}

// A schema statement declares a stored model by shape (lexicon declarations.models): every CREATE TABLE
// of a migration is a model of its file, with the line it stands on; the file counts as read.
func TestConfigPass_CreateTableDeclaresAModel(t *testing.T) {
	root, names := writeFixture(t, map[string]string{
		"migrations/001.sql": "-- tables\nCREATE TABLE IF NOT EXISTS journal_entries (\n  id text\n);\n\ncreate unlogged table \"public\".journal_lines (\n  id text\n);\nCREATE INDEX idx ON journal_lines (id);\n-- CREATE TABLE commented (x int);\n",
		"src/a.ts":           "const s = 'CREATE TABLE not_a_file_of_sql (x int)'\n",
	})
	cfg, parsed := ReadConfigHosts(root, names)
	var got []string
	for _, m := range cfg.DeclaredModels {
		got = append(got, m.File+":"+strconv.Itoa(m.Line)+" "+m.Name)
	}
	want := []string{"migrations/001.sql:2 journal_entries", "migrations/001.sql:6 journal_lines"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("declared models = %v, want %v", got, want)
	}
	read := false
	for _, p := range parsed {
		read = read || p == "migrations/001.sql"
	}
	if !read {
		t.Errorf("the migration is not in the files the config pass read: %v", parsed)
	}
}
