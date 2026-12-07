package scan

import "testing"

// .NET, PHP, Ruby, Elixir and Rust on the route engine. The expectations are the gold of the
// ASP.NET / Laravel collector tests the engine replaced (route_prefixes_test.go); Rails, Phoenix and
// axum have no collector of their own: their routes are read by lexicon rows alone.

func TestEngineNetMapGroupAndAttributes(t *testing.T) {
	wantRoutes(t, map[string]string{
		"Api/Api.csproj": "<Project/>",
		"Api/Program.cs": `var builder = WebApplication.CreateBuilder(args);
var app = builder.Build();
app.UsePathBase("/svc");
var api = app.MapGroup("/api");
api.MapOrders();
app.Run();
`,
		"Api/OrdersEndpoints.cs":             "public static class OrdersEndpoints { public static RouteGroupBuilder MapOrders(this RouteGroupBuilder g) { g.MapGet(\"/orders\", H); return g; } }\n",
		"Api/Controllers/ItemsController.cs": "[ApiController]\n[ApiVersion(\"1.0\")]\n[Route(\"api/v{version:apiVersion}/[controller]\")]\npublic class ItemsController {\n  [HttpGet(\"{id}\")]\n  public IActionResult Get(int id) { return null; }\n}\n",
	},
		"GET /svc/api/orders Api/OrdersEndpoints.cs:01",
		"GET /svc/api/v1/items/{id} Api/Controllers/ItemsController.cs:05",
	)
}

// lk-payments-minimal: a group handed to an extension method, a group derived inside it.
func TestEngineNetExtensionMethodGroups(t *testing.T) {
	wantRoutes(t, map[string]string{
		"src/Program.cs": "var app = builder.Build();\nvar api = app.MapGroup(\"/api\");\napi.MapPaymentEndpoints();\n",
		"src/Endpoints/PaymentEndpoints.cs": `public static class PaymentEndpoints
{
    public static RouteGroupBuilder MapPaymentEndpoints(this RouteGroupBuilder group)
    {
        var g = group.MapGroup("/payments");
        g.MapGet("/{paymentId}", GetPayment);
        g.MapPost("/", Capture);
        g.MapPost("/{paymentId}/refund", Refund);
        return group;
    }
}
`,
	},
		"GET /api/payments/{paymentId} src/Endpoints/PaymentEndpoints.cs:06",
		"POST /api/payments src/Endpoints/PaymentEndpoints.cs:07",
		"POST /api/payments/{paymentId}/refund src/Endpoints/PaymentEndpoints.cs:08",
	)
}

func TestEngineLaravelRouteFilesAndGroups(t *testing.T) {
	wantRoutes(t, map[string]string{
		"bootstrap/app.php": "return Application::configure()\n    ->withRouting(\n        web: __DIR__.'/../routes/web.php',\n        api: __DIR__.'/../routes/api.php',\n        health: '/up',\n    )\n",
		"routes/api.php":    "<?php\nRoute::prefix('v1')->group(function () {\n    Route::apiResource('partners', P::class)->only(['index', 'show']);\n    Route::post('partners/{partner}/suspend', [P::class, 'suspend']);\n});\n",
		"routes/web.php":    "<?php Route::get('/', fn() => 1);\n",
		"old/app/Providers/RouteServiceProvider.php": "Route::prefix('rest')\n    ->middleware('api')\n    ->group(base_path('old/routes/api.php'));\n",
		"old/routes/api.php":                         "<?php\nRoute::get('/u', fn() => 1);\n",
	},
		"GET /up bootstrap/app.php:05",
		"GET /api/v1/partners routes/api.php:03",
		"GET /api/v1/partners/{id} routes/api.php:03",
		"POST /api/v1/partners/{partner}/suspend routes/api.php:04",
		"GET / routes/web.php:01",
		"GET /rest/u old/routes/api.php:02",
	)
}

func TestEngineLaravelCustomApiPrefix(t *testing.T) {
	wantRoutes(t, map[string]string{
		"bootstrap/app.php": "->withRouting(\n api: __DIR__.'/../routes/api.php',\n apiPrefix: 'v1',\n)\n",
		"routes/api.php":    "<?php\nRoute::get('/u', fn() => 1);\n",
	}, "GET /v1/u routes/api.php:02")
}

func TestEngineRailsRoutes(t *testing.T) {
	wantRoutes(t, map[string]string{
		"config/routes.rb": `Rails.application.routes.draw do
  get "up" => "rails/health#show", as: :rails_health_check

  namespace :api do
    namespace :v1 do
      resources :repairs, only: [:index, :show, :create] do
        member do
          post :close
        end
      end
    end
  end
end
`,
	},
		"GET /up config/routes.rb:02",
		"GET /api/v1/repairs config/routes.rb:06",
		"POST /api/v1/repairs config/routes.rb:06",
		"GET /api/v1/repairs/{id} config/routes.rb:06",
		"POST /api/v1/repairs/{id}/close config/routes.rb:08",
	)
}

func TestEnginePhoenixRoutes(t *testing.T) {
	wantRoutes(t, map[string]string{
		"lib/web/router.ex": `defmodule Web.Router do
  use Web, :router

  scope "/", Web do
    pipe_through :api

    get "/health", HealthController, :index
  end

  scope "/api", Web do
    pipe_through :api

    resources "/templates", TemplateController, only: [:index, :show]
    post "/send", SendController, :create
  end
end
`,
	},
		"GET /health lib/web/router.ex:07",
		"GET /api/templates lib/web/router.ex:13",
		"GET /api/templates/{id} lib/web/router.ex:13",
		"POST /api/send lib/web/router.ex:14",
	)
}

func TestEngineAxumRoutes(t *testing.T) {
	wantRoutes(t, map[string]string{
		"src/lib.rs":        "pub fn build_app(state: AppState) -> Router {\n    Router::new()\n        .route(\"/health\", get(handlers::health::check))\n        .nest(\"/api\", api_router())\n        .with_state(state)\n}\n",
		"src/routes/mod.rs": "pub fn api_router() -> Router<AppState> {\n    Router::new()\n        .route(\"/routes/:route_id\", get(h::get_route))\n        .route(\"/routes\", post(h::create_route).get(h::list_routes))\n}\n",
	},
		"GET /health src/lib.rs:03",
		"GET /api/routes/:route_id src/routes/mod.rs:03",
		"POST /api/routes src/routes/mod.rs:04",
		"GET /api/routes src/routes/mod.rs:04",
	)
}
