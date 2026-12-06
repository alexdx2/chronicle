package verify

import (
	"strings"
	"testing"
)

func TestEndpointPathEvidence(t *testing.T) {
	tests := []struct {
		name, file, source, path, status string
	}{
		{"mounted parameter", "router.ts", "router.get('/:id', h)", "/api/users/:id", "valid"},
		{"mounted root", "router.ts", "router.get('/', h)", "/api/users", "valid"},
		{"root parameter", "app.ts", "app.get('/:id', h)", "/:id", "valid"},
		{"Django", "urls.py", "path('users/<int:pk>/', v)", "/users/{pk}", "valid"},
		{"regex route", "app.ts", `app.get(/^\/orders/, h)`, "/orders", "unsupported"},
		{"Django regex", "urls.py", `re_path(r"^orders/(\d+)$", v)`, "/orders/{id}", "unsupported"},
		{"registered RegExp", "app.ts", `app.get(new RegExp("^/orders"), h)`, "/orders", "unsupported"},
		{"DRF multiline", "urls.py", "router.register(\n    'users', V)", "/users", "valid"},
		{"DRF", "urls.py", "router.register('users', V)", "/users", "valid"},
		{"wrapped relative path", "app.ts", "app.get(pathFor('users'), h)", "/users", "valid"},
		{"Rails", "config/routes.rb", "get 'users', to: 'users#index'", "/users", "valid"},
		{"Rails resources", "config/routes.rb", "Rails.application.routes.draw do\n  resources :users\nend", "/users/:id", "unsupported"},
		{"Rails resource", "config/routes.rb", "resource :profile", "/profile", "unsupported"},
		{"Laravel", "routes/web.php", "Route::get('users', h)", "/users", "valid"},
		{"minimal API", "Program.cs", `app.MapGet("orders/{id}", h)`, "/orders/{id}", "valid"},
		{"Next.js", "src/app/api/orders/route.ts", "export function GET() {}", "/orders", "unsupported"},
		{"Nuxt API", "server/api/orders.get.ts", "export default defineEventHandler(h)", "/api/orders", "unsupported"},
		{"Nuxt routes", "server/routes/orders.get.ts", "export default defineEventHandler(h)", "/orders", "unsupported"},
		{"SvelteKit", "src/routes/orders/+server.ts", "export function GET() {}", "/orders", "unsupported"},
		{"Remix", "app/routes/orders.tsx", "export function loader() {}", "/orders", "unsupported"},
		{"OpenAPI fragment", "paths.yaml", "/users:\n  get:\n    responses: {}", "/users", "unsupported"},
		{"past read limit", "app.ts", strings.Repeat("// padding\n", 25000) + "app.get('/late', h)", "/late", "unsupported"},
		{"relative import", "app.ts", "import x from './apply'", "/apply", "unverified"},
		{"parent path", "app.ts", "const x = '../apply'", "/apply", "unverified"},
		{"from import", "app.ts", "export {x} from '/apply'", "/apply", "unverified"},
		{"side effect import", "app.ts", "import '/apply'", "/apply", "unverified"},
		{"require", "app.ts", "const x = require('/apply')", "/apply", "unverified"},
		{"fetch", "app.ts", "fetch('/apply')", "/apply", "unverified"},
		{"axios", "app.ts", "axios.post(\n  '/apply', body\n)", "/apply", "unverified"},
		{"http get", "app.ts", "http.get('https://example.test/api/apply')", "/api/apply", "unverified"},
		{"URL builder", "app.ts", "new URL('/apply', issuer)", "/apply", "unverified"},
		{"built URL", "app.ts", "actionUrl: `${base}/twilio/relay-action?cid=demo`,", "/twilio/relay-action?cid=demo", "unverified"},
		{"outbound template", "app.ts", "fetch(`${base}/health`)", "/health", "unverified"},
		{"registration template with mount", "app.ts", "app.get(`${base}/health`, h)", "/v1/health", "valid"},
		{"registration template without mount", "app.ts", "app.get(`${base}/health`, h)", "/health", "valid"},
		{"package", "app.ts", "const x = '@okeep/agent-contract'", "/agent-contract", "unverified"},
		{"partial prefix", "app.ts", "app.get('/users', h)", "/users/orders", "unverified"},
		{"wrong order", "app.ts", "app.get('/users/admin', h)", "/admin/users", "unverified"},
		{"separate literals", "app.ts", "let x = '/orders', y = '/users'", "/orders/users/detail", "unverified"},
		{"matching mounted suffix", "app.ts", "app.get('/users/orders/{id}', h)", "/api/users/orders/:id", "valid"},
		{"plain relative name", "app.ts", "return { name: 'apply' }", "/apply", "unverified"},
		{"cache lookup", "app.ts", "cache.get('users')", "/users", "unverified"},
		{"map lookup", "app.ts", "map.get('apply')", "/apply", "unverified"},
		{"plain parameter", "app.ts", "const x = '/:id'", "/:id", "unverified"},
		{"unrelated root", "app.ts", "doSomething()\napp.get('/', h)", "/nowhere", "unverified"},
		{"multiline parameter", "app.ts", "app.get(\n  '/:id',\n  h)", "/:id", "valid"},
		{"multiline FastAPI parameter", "app.py", "@router.get(\n    \"/{id}\",\n    response_model=Item)", "/items/{id}", "valid"},
		{"multiline root", "app.ts", "app.get(\n  '/', h)", "/", "valid"},
		{"multiline parameter in second argument", "app.ts", "app.get(\n  handler,\n  '/:id')", "/:id", "unverified"},
		{"plain root", "app.ts", "const x = '/'", "/", "unverified"},
		{"parameter shape mismatch", "app.ts", "app.get('/:id', h)", "/api/users", "unverified"},
		{"parameter in mount prefix", "app.ts", "app.get('/:id', h)", "/api/:tenant/:id", "valid"},
		{"wildcard shape mismatch", "app.ts", "app.get('/*', h)", "/api/users/:id", "unverified"},
		{"wildcard shape match", "app.ts", "app.get('/*', h)", "/api/users/{*path}", "valid"},
		{"root shape mismatch", "app.ts", "app.get('/', h)", "/api/users/:id", "unverified"},
		{"NestJS", "controller.ts", "@Controller('users')\n@Get(':id')", "/users/:id", "valid"},
		{"NestJS controller root", "controller.ts", "@Controller('users')\nclass UsersController {\n  @Get()\n  list() {}\n}", "/users", "valid"},
		{"Spring", "Controller.java", `@GetMapping("/x")`, "/x", "valid"},
		{"Spring controller root", "Controller.java", "@RequestMapping(\"/api\")\nclass Controller {\n  @GetMapping\n  void list() {}\n}", "/api", "valid"},
		{"ASP.NET", "Controller.cs", `[HttpGet("orders/{id}")]`, "/orders/{id}", "valid"},
		{"Go mux", "main.go", `mux.HandleFunc("GET /orders/{id}", h)`, "/orders/{id}", "valid"},
		{"Flask or FastAPI", "app.py", `@app.get("/items/{id}")`, "/items/{id}", "valid"},
		{"Go raw string", "main.go", "mux.HandleFunc(`GET /orders/{id}`, h)", "/orders/{id}", "valid"},
		{"call after outbound", "app.ts", "fetch('/items'); app.get('/items', h)", "/items", "valid"},
		{"mount in another file", "app.ts", "app.use('/api', router)", "/api/login", "unsupported"},
		{"mount with matching route", "app.ts", "app.use('/api', router)\nrouter.post('/login', h)", "/api/login", "valid"},
		{"unrelated mount", "app.ts", "app.use('/other', router)", "/api/login", "unverified"},
		{"GraphQL resolver", "resolvers.ts", "const resolvers = { Query: { users: listUsers } }", "/users", "unverified"},
		{"tRPC procedure", "router.ts", "const router = t.router({ users: t.procedure.query(listUsers) })", "/users", "unverified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := CheckEndpointPath([]byte(tt.source), tt.file, tt.path, 1)
			if result.Status != tt.status {
				t.Fatalf("want %s, got %+v", tt.status, result)
			}
		})
	}
}
