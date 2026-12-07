package graph

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// Server evidence (spec W5). A model that reads a script, a frontend module or
// a client library reads route-looking strings (a QA script calling the
// service, an AngularJS $stateProvider table, a tool class a model calls) and
// states them as endpoints. An endpoint is a route a process SERVES, so a code
// file that registers no route and carries no route annotation of a known
// server framework has no endpoints to give.
//
// FileServerEvidence classifies one file from its own text:
//
//	ServerYes      a route registration or annotation of a server framework
//	ServerNo       a code file with none (client, script, tool, page router)
//	ServerUnknown  not a code file, or nothing to read: facts are kept
//
// Client-side page routers (react-router, vue-router, AngularJS
// $routeProvider/$stateProvider, Next.js app/**/page.tsx) are never evidence:
// no pattern below matches them.

// ServerVerdict is the result of FileServerEvidence.
type ServerVerdict int

const (
	ServerUnknown ServerVerdict = iota
	ServerYes
	ServerNo
)

func (v ServerVerdict) String() string {
	switch v {
	case ServerYes:
		return "server"
	case ServerNo:
		return "no-server-evidence"
	}
	return "unknown"
}

type serverSig struct {
	re  *regexp.Regexp
	why string
}

func sig(why, expr string) serverSig { return serverSig{regexp.MustCompile(expr), why} }

const (
	jsVerbs    = `(?:get|post|put|patch|delete|del|all|head|options|route|use|ws|register|mount)`
	jsPathArg  = `\s*\(\s*(?:['"` + "`" + `]\s*(?:/|\*|['"` + "`" + `])|[A-Za-z_$][\w$.]*\s*,\s*(?:async\b|function\b|\(|[A-Za-z_$][\w$.]*\s*[,)]|[A-Za-z_$][\w$.]*\s*\.))`
	jsGeneric  = `(?:\s*<[^()]{0,300}>)?`
	jsReceiver = `(?:app|application|router|routes?|server|srv|fastify|instance|plugin|hono|elysia|koa|\w*Router|\w*Routes?|\w*App|\w*Server|\w*Controller)`
)

var jsServerSigs = []serverSig{
	sig("a NestJS route or message decorator", `@(?:Controller|Get|Post|Put|Delete|Patch|All|Head|Options|MessagePattern|EventPattern|GrpcMethod|GrpcStreamMethod|GrpcService|WebSocketGateway|SubscribeMessage|Resolver|Controller)\s*\(`),
	sig("a route registration on an application or router object", `(?:^|[^\w.$])`+jsReceiver+`\s*\.\s*`+jsVerbs+jsGeneric+jsPathArg),
	sig("a route registration through a custom router (route(METHOD, path, …))", `(?:^|[^\w$])route\s*\(\s*['"`+"`"+`](?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|ANY|ALL|get|post|put|patch|delete)['"`+"`"+`]\s*,\s*['"`+"`"+`/]`),
	sig("a route registration through route(\"METHOD /path\", …)", `(?:^|[^\w$])route\s*\(\s*['"`+"`"+`]\s*(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|ANY|ALL)\s+/`),
	sig("a route registration through addRoute/registerRoute", `\.\s*(?:addRoute|registerRoute|add_route)\s*\(`),
	sig("a Node HTTP/Deno/Bun/worker server", `\b(?:https?\s*\.\s*)?createServer\s*\(|\bBun\s*\.\s*serve\s*\(|\bDeno\s*\.\s*serve\s*\(|addEventListener\s*\(\s*['"]fetch['"]|export\s+default\s*\{[^}]*\bfetch\s*[(:]`),
	sig("a file-convention route handler (export GET/POST/…)", `export\s+(?:async\s+)?(?:function|const)\s+(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b`),
	sig("a Remix/React Router loader or action, an h3/Nitro event handler or a Next.js pages/api handler", `export\s+(?:async\s+)?(?:function|const)\s+(?:loader|action)\b|\bdefineEventHandler\b|\beventHandler\s*\(|\bdefineNitroHandler\b|export\s+default\s+(?:async\s+)?function\s+handler\s*\(\s*(?:req|request)`),
	sig("a GraphQL server or schema", `GraphQLModule\s*\.\s*for\w*|\bApolloDriver\b|\bMercuriusDriver\b|new\s+ApolloServer\b|\bcreateYoga\s*\(|\bmakeExecutableSchema\s*\(|new\s+GraphQLSchema\s*\(|new\s+GraphQLObjectType\s*\(|\bbuildSchema\s*\(|\bextendType\s*\(|\bqueryType\s*\(|\bmutationType\s*\(|(?m)^\s*(?:Query|Mutation|Subscription)\s*:\s*\{`),
	sig("a tRPC router", `\binitTRPC\b|\bpublicProcedure\b|\bprotectedProcedure\b|\bcreateTRPCRouter\b|\bt\s*\.\s*(?:router|procedure)\b`),
	sig("a gRPC server", `\.\s*addService\s*\(|new\s+(?:grpc\s*\.\s*)?Server\s*\(\s*\)|\bbindAsync\s*\(|ServerCredentials`),
	sig("a WebSocket/Socket.IO server", `new\s+(?:WebSocketServer|WebSocket\s*\.\s*Server|ws\s*\.\s*Server)\s*\(|from\s*['"]socket\.io['"]|require\s*\(\s*['"]socket\.io['"]\s*\)|\bio\s*\.\s*on\s*\(\s*['"]connection['"]|\bwss\s*\.\s*on\s*\(\s*['"]connection['"]`),
	sig("a serverless HTTP handler (API Gateway, Azure Functions)", `APIGatewayProxy\w*|event\s*\.\s*httpMethod|event\s*\.\s*requestContext\s*\.\s*http|\bapp\s*\.\s*http\s*\(|\bfunctions\s*\.\s*http\s*\(|HttpRequest\b.*InvocationContext`),
	sig("a framework server import with a route registration", `(?s)(?:from|require\s*\()\s*['"](?:express|koa|@koa/router|koa-router|fastify|@fastify/[\w-]+|hono|@hono/[\w-]+|elysia|restify|@hapi/hapi|hapi|polka|itty-router|micro|connect|h3|@trpc/server|@apollo/server|apollo-server[\w-]*|graphql-yoga|express-graphql|@nestjs/[\w-]+|moleculer|@adonisjs/[\w-]+|sails|@grpc/grpc-js|grpc)['"].*\.\s*`+jsVerbs+`\s*\(\s*['"`+"`"+`]\s*/`),
}

var pyServerSigs = []serverSig{
	sig("a route decorator on an app, router or blueprint", `@\s*(?:app|api|bp|blueprint|router|sock|sio|ns|\w*_?(?:router|blueprint|bp|app|api)|v\d+)\s*\.\s*(?:route|get|post|put|patch|delete|head|options|websocket|api_route|add_url_rule|on|event|message)\s*\(`),
	sig("a web framework application object", `\b(?:FastAPI|APIRouter|Flask|Blueprint|Sanic|Starlette|Quart|Litestar|Robyn|falcon\s*\.\s*App|web\s*\.\s*Application|aiohttp\s*\.\s*web)\s*\(`),
	sig("aiohttp/Starlette route tables", `web\s*\.\s*RouteTableDef|\.\s*add_routes\s*\(|\.\s*router\s*\.\s*add_(?:get|post|put|delete|patch|route|view)\s*\(|\bRoute\s*\(\s*['"]/|\bMount\s*\(\s*['"]/|\bWebSocketRoute\s*\(`),
	sig("a Django/DRF URL table or view class", `\burlpatterns\b|(?:^|[\s\[,(])(?:re_)?path\(\s*r?['"][^'"]*['"]\s*,|(?:^|[\s\[,(])(?:url|re_path)\(\s*r['"]|@api_view\b|\bAPIView\b|\bViewSet\b|\bModelViewSet\b|\bGenericAPIView\b|generics\s*\.\s*\w+View\b|\brouters\s*\.\s*\w*Router\s*\(`),
	sig("a Tornado/Bottle/CherryPy/Pyramid/Hug route", `tornado\s*\.\s*web|\bRequestHandler\b|@route\s*\(|@get\s*\(\s*['"]/|@post\s*\(\s*['"]/|cherrypy\s*\.\s*expose|@view_config\s*\(|config\s*\.\s*add_route\s*\(`),
	sig("a gRPC servicer registration", `add_\w+Servicer_to_server|\bgrpc\s*\.\s*(?:aio\s*\.\s*)?server\s*\(|class\s+\w+Servicer\s*\(`),
	sig("a GraphQL schema", `@strawberry\s*\.\s*type|graphene\s*\.\s*ObjectType|ariadne\b|@\w+\s*\.\s*field\b`),
	sig("a WebSocket server", `websockets\s*\.\s*serve\s*\(|socketio\s*\.\s*(?:Async)?Server\s*\(`),
}

var goServerSigs = []serverSig{
	sig("a router/HTTP framework import", `"(?:github\.com/go-chi/chi[\w/.]*|github\.com/gin-gonic/gin|github\.com/labstack/echo[\w/.]*|github\.com/gofiber/fiber[\w/.]*|github\.com/gorilla/mux|github\.com/julienschmidt/httprouter|github\.com/emicklei/go-restful[\w/.]*|github\.com/go-kit/kit/transport/http|github\.com/danielgtaylor/huma[\w/.]*|github\.com/uptrace/bunrouter|github\.com/valyala/fasthttp|github\.com/99designs/gqlgen[\w/.]*|github\.com/graphql-go/graphql|github\.com/twitchtv/twirp|connectrpc\.com/connect|github\.com/bufbuild/connect-go|github\.com/grpc-ecosystem/grpc-gateway[\w/.]*|github\.com/kataras/iris[\w/.]*|github\.com/beego/beego[\w/.]*|github\.com/astaxie/beego|github\.com/revel/revel|github\.com/go-martini/martini|github\.com/zeromicro/go-zero[\w/.]*|github\.com/swaggo/[\w/.-]+|github\.com/ant0ine/go-json-rest[\w/.]*|goji\.io[\w/.]*|github\.com/gobuffalo/buffalo)"`),
	sig("an http.Handle/HandleFunc/ServeMux/ListenAndServe registration", `\bhttp\s*\.\s*(?:HandleFunc|Handle|NewServeMux|ListenAndServe|ListenAndServeTLS)\s*\(|\b\w+\s*\.\s*(?:HandleFunc|Handle)\s*\(\s*["`+"`"+`]|\bhttp\s*\.\s*Server\s*\{|\bServeMux\b`),
	sig("a gRPC server registration", `\bRegister\w+Server\s*\(|\bgrpc\s*\.\s*NewServer\s*\(|\bUnimplemented\w+Server\b`),
}

var jvmServerSigs = []serverSig{
	sig("a Spring MVC/WebFlux controller or mapping annotation", `@(?:RestController|Controller|RequestMapping|GetMapping|PostMapping|PutMapping|DeleteMapping|PatchMapping|MessageMapping|SubscribeMapping|QueryMapping|MutationMapping|SchemaMapping|BatchMapping|DgsQuery|DgsMutation|DgsData|PayloadRoot|ResponsePayload|ServerEndpoint|WebServlet|WebFilter|GrpcService|GrpcAdvice|ApplicationPath|Endpoint|HttpEndpoint|Route|Routes|RouteMapping|WebSocketMessage)\b`),
	sig("a Micronaut/Quarkus/Jooby/Helidon route annotation", `@(?:Get|Post|Put|Delete|Patch|Head|Options|Trace|Controller|Consumes|Produces|Filter|OnMessage|OnOpen|WebSocket)\s*\(\s*(?:["{]|value\s*=|uri\s*=)`),
	sig("a JAX-RS resource method (an HTTP method designator with no arguments)", `@(?:GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\b[ \t]*(?:\r?\n|@|public\b|protected\b|private\b|fun\b|suspend\b)`),
	sig("a JAX-RS resource (@Path with an HTTP verb)", `(?s)@Path\b.*@(?:GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\b|@(?:GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\b.*@Path\b`),
	sig("a servlet", `extends\s+(?:Http|Generic)Servlet\b|\bdoGet\s*\(|\bdoPost\s*\(|implements\s+(?:javax|jakarta)\.servlet\.Filter`),
	sig("a DSL route registration of a server framework", `(?s)import\s+(?:io\.ktor\.server\.[\w.*]+|io\.ktor\.routing\.[\w.*]+|io\.javalin\.[\w.*]+|spark\.Spark[\w.*]*|io\.vertx\.ext\.web[\w.*]*|ratpack\.[\w.*]+|org\.http4s\.[\w.*]+|akka\.http\.[\w.*]+|play\.api\.mvc\.[\w.*]+|play\.mvc\.[\w.*]+|io\.helidon\.[\w.*]+|org\.eclipse\.jetty\.[\w.*]+|io\.undertow\.[\w.*]+|org\.jooby\.[\w.*]+|io\.jooby\.[\w.*]+|com\.sun\.net\.httpserver\.[\w.*]+|org\.apache\.camel\.[\w.*]+|org\.springframework\.web\.(?:reactive\.function\.server|servlet\.function)\.[\w.*]+|org\.springframework\.cloud\.gateway\.[\w.*]+|io\.rsocket\.[\w.*]+)`),
	sig("a gRPC server implementation", `extends\s+\w+(?:Grpc\.)?\w*ImplBase\b|\bBindableService\b|CoroutineImplBase|\.addService\s*\(|ServerBuilder\s*\.\s*forPort`),
	sig("a Spring Cloud Gateway or router function route", `\bRouteLocatorBuilder\b|\bRouterFunctions\s*\.\s*route\s*\(|\bRouterFunction<`),
	sig("a Spring GraphQL / Netflix DGS resolver", `GraphQLQueryResolver|GraphQLMutationResolver`),
}

var csServerSigs = []serverSig{
	sig("an ASP.NET controller/route attribute", `\[\s*(?:ApiController|Route|HttpGet|HttpPost|HttpPut|HttpDelete|HttpPatch|HttpHead|HttpOptions|AcceptVerbs|HubMethodName|HttpTrigger|Function|ServiceContract|OperationContract|WebGet|WebInvoke)\b`),
	sig("a minimal-API / endpoint routing registration", `\bMap(?:Get|Post|Put|Delete|Patch|Methods|Controllers|Group|Hub|GrpcService|Fallback|Razor\w*|Blazor\w*|ControllerRoute|DefaultControllerRoute|GraphQL|Health\w*)\s*[(<]|\bapp\s*\.\s*Use(?:Endpoints|Routing)\s*\(|\bIEndpointRouteBuilder\b`),
	sig("a controller, hub or gRPC service base class", `:\s*(?:ControllerBase|Controller|Hub|Hub<\w+>|ApiController|ODataController)\b|:\s*[\w.]+\.\w+Base\b|\bServiceBase\b|\bCarterModule\b|\bFastEndpoints\b|\bNancyModule\b|\bServiceStack\b`),
}

var phpServerSigs = []serverSig{
	sig("a Laravel/Lumen/CodeIgniter route", `\bRoute\s*::\s*(?:get|post|put|patch|delete|any|match|options|resource|apiResource|group|view|redirect|prefix|middleware|controller|fallback|domain|name)\b|\$(?:app|router|routes|route|api|group)\s*->\s*(?:get|post|put|patch|delete|any|map|group|options|add|match|resource)\s*\(`),
	sig("a Laravel 11 application bootstrap that declares its routing", `->\s*withRouting\s*\(`),
	sig("a Symfony/Slim/WordPress/Yii route", `#\[\s*Route\s*\(|@Route\s*\(|#\[\s*AsController\b|register_rest_route\s*\(|add_action\s*\(\s*['"]wp_ajax|extends\s+(?:Controller|BaseController|AbstractController|ResourceController|RestController|ActiveController|WP_REST_Controller|ApiController)\b|\$f3\s*->\s*route`),
}

var rbServerSigs = []serverSig{
	sig("a Rails routes table, controller or engine", `\bRails\s*\.\s*application\s*\.\s*routes\b|\broutes\s*\.\s*draw\b|class\s+\w+\s*<\s*(?:ApplicationController|ActionController::\w+|Rails::Engine|\w+Controller)\b|\bActionController::`),
	sig("a Sinatra/Grape/Roda/Hanami/Padrino application", `Sinatra::|require\s+['"](?:sinatra|grape|roda|hanami|cuba|padrino)\b|\bGrape::API\b|\bHanami::Action\b|\bRoda\b|(?m)^\s*(?:get|post|put|patch|delete|options|head)\s+['"]/`),
	sig("a Rails route DSL line", `(?m)^\s*(?:resources?|namespace|scope|mount|root|match)\s+[:'"]`),
	sig("a gRPC service implementation", `GRPC::GenericService|GRPC::RpcServer`),
	sig("a GraphQL schema", `GraphQL::Schema|Types::QueryType`),
}

var exServerSigs = []serverSig{
	sig("a Phoenix/Plug router, controller or channel", `use\s+\w+Web\s*,\s*:(?:router|controller|channel)|use\s+Plug\.Router|\bPhoenix\.(?:Router|Controller|Channel|Socket|Endpoint)\b|(?m)^\s*(?:get|post|put|patch|delete|options|head|forward|resources|scope|pipe_through|live|socket|channel)\s+["':/]|use\s+GRPC\.Server|use\s+Absinthe`),
}

var rsServerSigs = []serverSig{
	sig("an actix/rocket/axum/warp/tonic/poem route or server", `#\[\s*(?:get|post|put|patch|delete|head|options|route|handler|oai|launch|tonic\s*::\s*async_trait|actix_web\s*::\s*\w+|rocket\s*::\s*\w+)\b|\bHttpServer\s*::\s*new\b|\bweb\s*::\s*(?:resource|scope|get|post|put|delete|patch|route|ServiceConfig)\b|\bRouter\s*::\s*new\s*\(|\.\s*route\s*\(\s*"/|\baxum\s*::|\bwarp\s*::\s*(?:path|get|post|serve)\b|\btonic\s*::\s*transport\s*::\s*Server\b|\.\s*add_service\s*\(|\bpoem\s*::|\bsalvo\s*::|\btide\s*::|\basync_graphql\b`),
}

var swiftServerSigs = []serverSig{
	sig("a Vapor/Hummingbird route", `\bRouteCollection\b|\b(?:app|routes|router)\s*\.\s*(?:get|post|put|delete|patch|on|grouped|webSocket)\s*\(|\.\s*grouped\s*\(`),
}

var dartServerSigs = []serverSig{
	sig("a shelf/dart_frog/serverpod route", `package:(?:shelf|shelf_router|dart_frog|serverpod|conduit|alfred)\b|@Route\s*\.\s*\w+\s*\(`),
}

var cppServerSigs = []serverSig{
	sig("a C++ HTTP server route", `CROW_ROUTE|CROW_BP_ROUTE|ADD_METHOD_TO|\bPistache\s*::|\bRoutes\s*::\s*(?:Get|Post|Put|Delete)\b|\bsvr\s*\.\s*(?:Get|Post|Put|Delete)\s*\(|httplib\s*::\s*Server|\bdrogon\s*::|\bENDPOINT\s*\(`),
}

// configServerSigs read the files that state routes without code: API
// descriptions, gateway and proxy tables, ingress and deployment manifests.
var configServerSigs = []serverSig{
	sig("an OpenAPI/Swagger description", `(?m)^\s*"?(?:openapi|swagger)"?\s*:\s*['"]?\d`),
	sig("an nginx/Apache/HAProxy/Caddy route table", `(?m)^\s*location\s+[~=^*\s]*/|\bproxy_pass\b|\bProxyPass\b|<Location\b|(?m)^\s*(?:frontend|backend)\s+\w+|(?m)^\s*reverse_proxy\b`),
	sig("an Envoy route table", `\bvirtual_hosts\b|\bhttp_connection_manager\b|\broute_config\b`),
	sig("a Traefik router", `traefik\.http\.(?:routers|services)|(?m)^\s*routers\s*:|\bIngressRoute\b`),
	sig("a Spring Cloud Gateway route", `(?s)\bgateway\s*:.*\broutes\s*:|\bpredicates\s*:`),
	sig("a Kong/Ambassador/Istio/Ingress route", `_format_version|\bkind\s*:\s*(?:Ingress|HTTPRoute|VirtualService|Mapping|APIRule|Gateway)\b|(?m)^\s*paths\s*:\s*$`),
	sig("a serverless/API Gateway event", `(?s)\bevents\s*:.*\b(?:http|httpApi)\s*:|x-amazon-apigateway|AWS::ApiGateway|AWS::Serverless::Api|aws_api_gateway`),
	sig("a servlet or Spring XML mapping", `<servlet-mapping>|<url-pattern>|<mvc:|<camelContext|<route\b`),
	sig("a gRPC or GraphQL schema", `(?m)^\s*service\s+\w+\s*\{|(?m)^\s*(?:extend\s+)?type\s+(?:Query|Mutation|Subscription)\b`),
}

var (
	clientInterfaceRe = regexp.MustCompile(`@(?:FeignClient|HttpExchange|RegisterRestClient|RegisterClient|ReactiveFeignClient)\b|\bretrofit2\b|\bokhttp3\b`)
	serverClassRe     = regexp.MustCompile(`@(?:RestController|Controller|ControllerAdvice|RestControllerAdvice)\b`)
)

// serverFamily maps an extension to the signatures of its language, and says
// whether a file of that kind without them is a "no" (code) or unknown.
func serverFamily(ext string) (sigs []serverSig, code bool) {
	switch ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return jsServerSigs, true
	case ".vue", ".svelte", ".html", ".htm", ".astro", ".sh", ".bash", ".zsh", ".ps1", ".bat", ".cmd":
		return nil, true
	case ".py", ".pyi":
		return pyServerSigs, true
	case ".go":
		return goServerSigs, true
	case ".java", ".kt", ".kts", ".scala", ".groovy", ".sc":
		return jvmServerSigs, true
	case ".cs", ".vb", ".fs":
		return csServerSigs, true
	case ".php":
		return phpServerSigs, true
	case ".rb", ".rake", ".ru":
		return rbServerSigs, true
	case ".ex", ".exs":
		return exServerSigs, true
	case ".rs":
		return rsServerSigs, true
	case ".swift":
		return swiftServerSigs, true
	case ".dart":
		return dartServerSigs, true
	case ".c", ".cc", ".cpp", ".cxx", ".h", ".hpp", ".hh":
		return cppServerSigs, true
	case ".yml", ".yaml", ".json", ".conf", ".xml", ".proto", ".graphql", ".gql", ".graphqls", ".tf", ".hcl", ".toml", ".properties", ".template":
		return configServerSigs, false
	}
	return nil, false
}

// pathServerEvidence is the evidence a file's place states: a file-convention
// route (Next.js app/**/route.ts, pages/api, SvelteKit +server, Nuxt
// server/api, Rails config/routes.rb, Play conf/routes).
func pathServerEvidence(p string) string {
	slashed := "/" + strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	base := path.Base(slashed)
	stem := strings.TrimSuffix(base, path.Ext(base))
	switch {
	case strings.Contains(slashed, "/pages/api/"):
		return "a Next.js pages/api route file"
	case strings.Contains(slashed, "/app/") && stem == "route" && isJSExt(path.Ext(base)):
		return "a Next.js route handler file"
	case strings.HasPrefix(base, "+server."):
		return "a SvelteKit +server endpoint file"
	case (strings.Contains(slashed, "/server/api/") || strings.Contains(slashed, "/server/routes/")) && isJSExt(path.Ext(base)):
		return "a Nuxt/Nitro server route file"
	case strings.HasSuffix(slashed, "/config/routes.rb"):
		return "the Rails routes file"
	case strings.HasSuffix(slashed, "/conf/routes"):
		return "the Play routes file"
	}
	return ""
}

func isJSExt(e string) bool {
	switch strings.ToLower(e) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return true
	}
	return false
}

// FileServerEvidence says whether a file serves routes, from its path and
// text. why names the evidence ("" for unknown).
func FileServerEvidence(p, raw string) (ServerVerdict, string) {
	if why := pathServerEvidence(p); why != "" {
		return ServerYes, why
	}
	ext := strings.ToLower(path.Ext(p))
	sigs, code := serverFamily(ext)
	if sigs == nil && !code {
		return ServerUnknown, ""
	}
	src := raw
	if code {
		src = string(srccomment.Strip(p, []byte(raw)))
	}
	if code && (ext == ".java" || ext == ".kt" || ext == ".kts" || ext == ".scala" || ext == ".groovy") &&
		clientInterfaceRe.MatchString(src) && !serverClassRe.MatchString(src) {
		return ServerNo, "a declarative HTTP client interface (Feign, HTTP Interface, Retrofit): its routes are calls"
	}
	for _, s := range sigs {
		if s.re.MatchString(src) {
			return ServerYes, s.why
		}
	}
	if code {
		return ServerNo, "no route registration or route annotation of a known server framework"
	}
	return ServerUnknown, ""
}

var grpcServerSigs = []*regexp.Regexp{
	regexp.MustCompile(`\bRegister\w+Server\s*\(`),
	regexp.MustCompile(`\bUnimplemented\w+Server\b`),
	regexp.MustCompile(`@GrpcService\b|@GrpcMethod\b|@GrpcStreamMethod\b|@GrpcStreamCall\b`),
	regexp.MustCompile(`\bMapGrpcService\s*<`),
	regexp.MustCompile(`add_\w+Servicer_to_server`),
	regexp.MustCompile(`class\s+\w+Servicer\s*\(`),
	regexp.MustCompile(`\w+ImplBase\b|\bBindableService\b|CoroutineImplBase`),
	regexp.MustCompile(`:\s*[\w.]+\.\w+Base\b`),
	regexp.MustCompile(`\.\s*addService\s*\(|\bgrpc\s*\.\s*NewServer\s*\(|\bgrpc\s*\.\s*(?:aio\s*\.\s*)?server\s*\(`),
	regexp.MustCompile(`\btonic\s*::\s*async_trait\b|\badd_service\s*\(`),
	regexp.MustCompile(`GRPC::GenericService|use\s+GRPC\.Server`),
}

// GRPCServerEvidence says whether a file registers or implements a gRPC
// server: a generated Register*Server, @GrpcService, MapGrpcService,
// add_*Servicer_to_server, a Nest @GrpcMethod. A client stub, a contract
// copy or a tool class with a method of that name is not.
func GRPCServerEvidence(p, raw string) bool {
	src := string(srccomment.Strip(p, []byte(raw)))
	for _, re := range grpcServerSigs {
		if re.MatchString(src) {
			return true
		}
	}
	return false
}
