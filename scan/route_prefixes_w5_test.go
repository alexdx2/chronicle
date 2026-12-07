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
		"py/pyproject.toml": "[project]\nname='py'\n",
		"py/app/main.py":    "from fastapi import FastAPI\nfrom app import users\napp = FastAPI()\napp.include_router(users.router, prefix=settings.API_PREFIX)\napp.include_router(users.router, prefix=os.environ['PFX'])\n",
		"py/app/users.py":   "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/me')\ndef me(): pass\n",

		"go/go.mod":      "module example.com/go\n",
		"go/cmd/main.go": "package main\n\nimport \"github.com/go-chi/chi/v5\"\n\nfunc main() {\n\tr := chi.NewRouter()\n\tr.Mount(basePath, sub())\n\tr.Mount(os.Getenv(\"BASE\"), sub())\n}\n",
		"go/cmd/sub.go":  "package main\n\nimport \"github.com/go-chi/chi/v5\"\n\nfunc sub() chi.Router {\n\tr := chi.NewRouter()\n\tr.Get(\"/me\", h)\n\treturn r\n}\n",
	})
	for file, in := range map[string]string{
		"py/app/users.py": "/me",
		"go/cmd/sub.go":   "/me",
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
