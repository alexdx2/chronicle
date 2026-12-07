package scan

import "testing"

// Python families on the route engine. The expectations are the gold of the per-framework Python
// collector tests the engine replaced (route_prefixes_test.go, route_prefixes_review_test.go,
// route_prefixes_w5_test.go, route_endpoints_test.go).

func TestEnginePythonFastAPIFlaskDjango(t *testing.T) {
	wantRoutes(t, map[string]string{
		"app/main.py": `from fastapi import FastAPI
from app.routers import users
from app.routers.items import router as items_router
from app.core.config import settings
app = FastAPI()
app.include_router(users.router, prefix="/api")
app.include_router(items_router, prefix=settings.API_V1_STR)
`,
		"app/routers/users.py": "from fastapi import APIRouter\nrouter = APIRouter(prefix='/users')\n@router.get('/{id}')\ndef g(id): pass\n",
		"app/routers/items.py": "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/items')\ndef g(): pass\n",
		"app/core/config.py":   "class Settings:\n    API_V1_STR: str = \"/api/v1\"\nsettings = Settings()\n",
		"flask/app.py": `from flask import Flask
from .views import bp
app = Flask(__name__)
app.register_blueprint(bp, url_prefix='/v2')
`,
		"flask/views.py": "from flask import Blueprint\nbp = Blueprint('x', __name__, url_prefix='/own')\n@bp.get('/own/list')\ndef l(): pass\n",
		"dj/urls.py": `from django.urls import path, include
urlpatterns = [path('api/', include('shop.urls')), re_path(r'^legacy/(?P<x>\d+)/', include('old.urls'))]
`,
		"dj/shop/urls.py": "from django.urls import path\nurlpatterns = [path('orders/', v)]\n",
		"dj/old/urls.py":  "urlpatterns = [path('x/', v)]\n",
	},
		"GET /api/users/{id} app/routers/users.py:03",
		"GET /api/v1/items app/routers/items.py:03",
		"GET /v2/own/list flask/views.py:03",
		"/api/orders dj/shop/urls.py:02",
		"/x dj/old/urls.py:01",
	)
}

// a registration prefix overrides the blueprint's own (flask); the nested blueprint follows its parent.
func TestEnginePythonBlueprintOverrideAndNesting(t *testing.T) {
	wantRoutes(t, map[string]string{
		"svc/__init__.py":            "from flask import Flask\nfrom .documents import docs_bp\napp = Flask(__name__)\napp.register_blueprint(docs_bp, url_prefix=\"/api/documents\")\n\n@app.get(\"/health\")\ndef health(): pass\n",
		"svc/documents/__init__.py":  "from .routes import docs_bp\nfrom .templates import templates_bp\ndocs_bp.register_blueprint(templates_bp)\n",
		"svc/documents/routes.py":    "from flask import Blueprint\ndocs_bp = Blueprint('docs', __name__, url_prefix='/documents')\n\n@docs_bp.get('/<doc_id>')\ndef g(doc_id): pass\n\n@docs_bp.post('')\ndef c(): pass\n",
		"svc/documents/templates.py": "from flask import Blueprint\ntemplates_bp = Blueprint('t', __name__)\ntemplates_bp.add_url_rule('/templates/<int:i>', view_func=V.as_view('t'))\n",
	},
		"GET /health svc/__init__.py:06",
		"GET /api/documents/<doc_id> svc/documents/routes.py:04",
		"POST /api/documents svc/documents/routes.py:07",
		"/api/documents/templates/<int:i> svc/documents/templates.py:03",
	)
}

func TestEnginePythonRootFileKeepsItsRouterOwnPrefix(t *testing.T) {
	wantRoutes(t, map[string]string{
		"main.py":         "from fastapi import FastAPI, APIRouter\nfrom app import users as u\napp = FastAPI()\napi = APIRouter(prefix=\"/api\")\napi.include_router(u.router, prefix=\"/users\")\napp.include_router(api)\n",
		"app/users.py":    "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/me')\ndef me(): pass\n",
		"app/__init__.py": "",
	}, "GET /api/users/me app/users.py:03")
}

// a prefix that is not a literal is never a prefix
func TestEnginePythonNonLiteralNeverAPrefix(t *testing.T) {
	wantRoutes(t, map[string]string{
		"py/app/main.py":  "from fastapi import FastAPI\nfrom app import users\napp = FastAPI()\napp.include_router(users.router, prefix=settings.API_PREFIX)\napp.include_router(users.router, prefix=os.environ['PFX'])\n",
		"py/app/users.py": "from fastapi import APIRouter\nrouter = APIRouter()\n@router.get('/me')\ndef me(): pass\n",
	}, "GET /me py/app/users.py:03")
}

// lk-crm-django: DefaultRouter.register routes come from the viewset.
func TestEnginePythonDRFDefaultRouter(t *testing.T) {
	wantRoutes(t, map[string]string{
		"crmsite/urls.py": "from django.urls import include, path\nurlpatterns = [\n    path(\"api/\", include(\"crm.urls\")),\n]\n",
		"crm/__init__.py": "",
		"crm/urls.py":     crmUrls,
		"crm/views.py":    crmViews,
	},
		"GET /api crm/urls.py:05",
		"GET /api/customers crm/views.py:05", "POST /api/customers crm/views.py:05",
		"GET /api/customers/{pk} crm/views.py:05", "PUT /api/customers/{pk} crm/views.py:05",
		"PATCH /api/customers/{pk} crm/views.py:05", "DELETE /api/customers/{pk} crm/views.py:05",
		"POST /api/customers/{pk}/block crm/views.py:08",
	)
}

func TestEnginePythonDRFModesFollowTheViewset(t *testing.T) {
	wantRoutes(t, map[string]string{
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

class ReadOnly(viewsets.ReadOnlyModelViewSet):
    lookup_field = "slug"

    @action(detail=False, methods=["get", "post"])
    def recent(self, request):
        pass

class Partial(mixins.ListModelMixin, mixins.UpdateModelMixin, viewsets.GenericViewSet):
    pass

class Plain(viewsets.ViewSet):
    def list(self, request):
        pass

    def destroy(self, request, pk=None):
        pass
`,
	},
		"GET /reports app/views.py:04", "GET /reports/{slug} app/views.py:04",
		"GET /reports/recent app/views.py:07", "POST /reports/recent app/views.py:07",
		"GET /parts app/views.py:11", "PUT /parts/{pk} app/views.py:11", "PATCH /parts/{pk} app/views.py:11",
		"GET /plain app/views.py:15", "DELETE /plain/{pk} app/views.py:18",
	)
}

// a type nobody registers on a router serves nothing, whatever its method names say.
func TestEnginePythonUnregisteredViewsetServesNothing(t *testing.T) {
	wantRoutes(t, map[string]string{
		"app/views.py": "class V(viewsets.ModelViewSet):\n    def list(self, r):\n        pass\n",
	})
}

// a router nothing mounts serves nothing; the one a module hands to include_router does.
func TestEnginePythonUnmountedRouterServesNothing(t *testing.T) {
	wantRoutes(t, map[string]string{
		"app/main.py":     "from fastapi import FastAPI\nfrom app import users\napp = FastAPI()\napp.include_router(users.router)\n",
		"app/users.py":    "from fastapi import APIRouter\nrouter = APIRouter(prefix='/users')\n@router.get('/me')\ndef me(): pass\n",
		"app/legacy.py":   "from fastapi import APIRouter\nrouter = APIRouter(prefix='/old')\n@router.get('/me')\ndef me(): pass\n",
		"app/__init__.py": "",
	}, "GET /users/me app/users.py:03")
}
