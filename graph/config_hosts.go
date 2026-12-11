package graph

import (
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// ConfigEntry is one configuration key whose value is an absolute http(s) URL,
// as the scan read it out of a config file. URL is sanitized: no userinfo, no
// query, no fragment.
type ConfigEntry struct {
	Key  string // "Services:PricingApi", "NOTIFY_SVC_URL", "apiUrl", "api.url"
	URL  string // "http://pricing-api:8080"
	Host string // "pricing-api" (no port)
	File string // repo-relative path of the config file
	Dir  string // directory of File ("." for the root)
	// Routing marks an address that sits under a routing key (reverse proxy
	// destinations, gateway routes, upstreams): the configuration is itself the
	// integration, no call site names it.
	Routing bool
	// Channel is the name of a message channel (topic, queue, stream, subject,
	// exchange, subscription) when the key names one and the value is a plain
	// name ("Kafka:Topics:Orders" = "orders-v2"), or when the value is an AWS
	// SQS queue URL (https://sqs.eu-west-1.amazonaws.com/123456789012/orders-inbound):
	// the host says nothing about the system, the last path segment does. An
	// entry with only a Channel has no URL and is not an address.
	Channel string
	// BasePath is the path of the configured address ("/internal" of
	// http://sched:8080/internal), kept only when it reads as a path of words
	// (configBasePath); PathWithheld says the address had a path that was not
	// kept: the base path of calls through this entry is then unknown, not empty.
	BasePath     string
	PathWithheld bool
	// AliasOf is set on an entry that is another name for the value of the read named AliasOf: the field or
	// constant a read is assigned to (`gatewayUrl` of `process.env.BW_GATEWAY_URL ?? "http://..."`). The
	// table keeps it so that the resolver finds the address under that name; as a binding it is no row of
	// its own but an `as` name of the row of the read (W13b Amendment 4). Empty = the entry is not one.
	AliasOf string
	// Reader says how the repository's code reads the document this entry stands in (W13b A1); nil = nothing
	// reads it, or the entry is not of a document. Source-file entries have none: a value the code writes is
	// a default (C3), not a document the code reads.
	Reader *EntryReader
}

// EntryReader is how the code of the repository reads a configuration document, and where.
type EntryReader struct {
	How  string // ReaderNamed | ReaderKey | ReaderEnv
	File string // the source file that reads it
	Line int    // 1-based line of the literal or of the read
}

// The ways a document is read (W13b A1).
const (
	ReaderNamed = "named" // a string literal of a source file names the document
	ReaderKey   = "key"   // a string literal spells the entry's key (or a ${...} placeholder holds it)
	ReaderEnv   = "env"   // an environment file whose variable a source file of a service reads (EnvRead)
)

// EnvRead is one read of an environment variable by name, found in a source file of the repository: the
// first read of a name in a file. A read is one the lexicon's environment reads tell (env_calls, env_roots,
// a function that hands its parameter to one), or, with Spelled set, a string literal that is nothing but
// the name of a variable of two or more words ("BW_OUTAGE_URL"): whatever function takes it, in whatever
// language, the code that spells the whole name of a variable of its own environment file reads it.
type EnvRead struct {
	Name    string
	File    string
	Line    int
	Spelled bool
}

// ClientBinding says a typed HTTP client class (AddHttpClient<T>,
// AddRefitClient<T>) gets its base address from a config key or a literal.
type ClientBinding struct {
	Class string
	Key   string // config key, when the address is read from configuration
	URL   string // sanitized literal address, when it is written in the code
	// Expr is the address expression as the registration writes it
	// (`props.bookingUrl`, `cfg.GeoURL`), when it is neither a key the table
	// knows nor a literal: the resolver reads it like a call base.
	Expr string
	File string // registration file
	Dir  string
}

// ConfigHosts is the per-repo table of config key -> URL the scan builds
// deterministically before extraction. The resolver uses it to give a host to
// a call whose target is only a symbol; the prompt gets keys and hosts.
type ConfigHosts struct {
	// Root is the repository root the scan read the files from; source files
	// named by repo-relative paths are read under it. Empty = ProjectRoot().
	Root string
	// RouteReach: what the entry points of the units reach (spec W10 D5), also when the repository has no route site.
	RouteReach *RouteReach
	// UnitDirs are the directories of the repository's units, also when the repository has no route model (spec W11:
	// a mount fact may be the only thing that gives a table file a prefix).
	UnitDirs []string
	// mountDone: the model mount facts already decided (spec W11), by identity: a resolve reads the configuration again
	// (another domain, a second resolve) and must not decide the same fact twice.
	mountDone map[string]bool
	// KeyReads: the statements a model key fact was verified against as the read of a config key with a literal default
	// (spec W12e E3). The value resolver gives the name each statement assigns that default.
	KeyReads []KeyRead
	// DeployEnv: the values deploy documents give environment variables (spec W11 review: a key is set per deployment).
	DeployEnv []DeployEnvValue
	// EnvDirs: per directory that holds dotenv files ("" is the root), the distinct values those files give each variable
	// (spec W10 D3).
	EnvDirs map[string]map[string][]string
	Entries []ConfigEntry
	// EnvDocs are the entries of the environment files that sit beside the code (config/prod.env, W13b A3): an
	// address with a scheme (URL set) or a bare host under an address name (Host only). Such a file gives the
	// bindings of one environment and nothing else: it stands apart from Entries and HostValues, so that no
	// lookup of the resolver, no prompt and no host test sees it. A call keeps the name it reads, and the
	// value of an environment is joined to it where the fleet is resolved.
	EnvDocs []ConfigEntry
	// EnvReads are the environment variables the source files of the repository read by name; the reader of an
	// environment file's entry is one of them in a file owned by the same service (W13b A1).
	EnvReads []EnvRead
	Clients  []ClientBinding
	Uses     []ConfigUse
	// RuleChannels are the channel facts the project's scan configuration
	// (.depbot/scan.yaml) found deterministically: the resolver turns each
	// into a produces/consumes/declares fact of its file.
	RuleChannels []RuleChannel
	// Aliases say a host name stands for a service (scan.yaml aliases).
	Aliases []HostAlias
	// Hints are convention sentences for the model prompt (scan.yaml routes).
	Hints []string
	// HostValues are address variables whose value is a bare host name
	// (BILLING_HOST=ledger): Key and Host are set, URL is empty. They are no
	// entries — nothing is called because of them — and the resolver reads
	// them only for a call whose host is that variable, when the value names
	// a service of the domain.
	HostValues []ConfigEntry
	// Routes are the Spring Cloud Gateway routes the config pass read from
	// application*.yml / .properties: each is an endpoint the gateway serves
	// (one per Path predicate) and a call to the route's target.
	Routes []GatewayRoute
	// AppNames are the spring.application.name values of the config files,
	// each with the manifest (pom.xml) of the module that owns the file: the
	// name a service is known by to a discovery client (lb://<name>).
	AppNames []AppName
	// RoutePrefixes are the route prefixes declared outside the file that
	// holds the routes (context paths, global prefixes, mounted routers), each
	// with the line that declares it; RouteProps resolve
	// tokens of an in-file path; RouteNotes say what was left alone and why
	// (see route_prefixes.go).
	RoutePrefixes []RoutePrefix
	RouteProps    []RouteProp
	RouteNotes    []RouteNote
	// Skipped are the source files the config pass did not read, each with the
	// reason (lexicon source_limits); the resolver writes one ledger row per file.
	Skipped []SkippedSource
	// DeclaredModels are the stored models files declare by a statement of their own language (a
	// CREATE TABLE of a migration): the resolver writes each as a model fact of its file.
	DeclaredModels []DeclaredModel
	// RouteModel is the route engine's model: sites, scopes and mounts (routes_model.go).
	RouteModel *RouteModel
	// StringConsts are the string constants whose value looks like a channel
	// name or a route, read from constants classes and modules, so a topic
	// imported from another file resolves (see StringConst).
	StringConsts []StringConst
	// Code is the repository's code index (definitions, functions, imports,
	// call sites) the value resolver follows across files; nil when the scan
	// did not build one.
	Code *CodeIndex
	// Bindings are the variables of deployed units that deploy documents bind to
	// an address (bindings.go; spec W7 B5).
	Bindings []EnvBinding
	// Units are the units deployment documents declare, with the names, image, build context and ports
	// each states (address contract, role "unit").
	Units []DeployUnit
	// NamedTables are the address tables (config maps) no workload references whose own name says which declared
	// unit they are the table of (W13b part 5, D2): their rows are that unit's. One entry per table.
	NamedTables []NamedTable
	// DeclaredCalls are the route-annotated methods of declarative HTTP
	// clients (OpenFeign, @HttpExchange, Retrofit, Refit): each is a call.
	DeclaredCalls []DeclaredCall
	// ClientSpecs, ProtoServices and ChannelRenames are what the precision
	// pass (precision.go) decides on: API descriptions a client generator
	// reads, gRPC services of the .proto files, and channel names that stand
	// for another name.
	ClientSpecs    []ClientSpec
	ProtoServices  []ProtoService
	ChannelRenames []ChannelRename
}

// NamedTable is a config map that no workload of the repository references and whose name, without its trailing role
// words, is the name of exactly one unit the repository's deployment documents declare: the unit's table.
type NamedTable struct {
	File  string // the document that holds the table
	Line  int    // the line of the table's name
	Table string // the table's own name
	Unit  string // the unit it is the table of
}

// GatewayRoute is one Spring Cloud Gateway route: `uri` is where traffic is
// forwarded, every Path predicate pattern is a route the gateway serves.
type GatewayRoute struct {
	File    string
	ID      string
	URI     string // as written: lb://customers-service, http://host:8080
	URILine int    // 1-based line of the uri value
	// URIText is what the file holds on that line when it is not the URI itself
	// (an nginx upstream names its server without a scheme).
	URIText string
	Paths   []GatewayPath
}

// GatewayPath is one pattern of a Path predicate, with the line that holds it.
type GatewayPath struct {
	Pattern string
	Line    int
}

// AppName is a spring.application.name read from File; Manifest is the
// pom.xml of the module that owns File ("" when none was found).
type AppName struct {
	Name     string
	File     string
	Manifest string
}

// HostAlias maps a host name to a service name.
type HostAlias struct{ Host, Service string }

// RuleChannel is one channel fact found by a scan-config rule or document.
type RuleChannel struct {
	Rule      string // rule id, for the note
	Source    string // builtin, fleet, project, llm
	File      string
	Line      int
	Text      string // evidence anchor: what the file contains on that line
	Name      string
	Side      string // produce | consume | declare
	Kind      string // topic, queue, stream, ...
	Transport string
}

// ConfigUse is a source line that hands a configuration value (process.env.X,
// config.x, environment.x) to a constructor or client factory call:
// `new NotifyClient(process.env.NOTIFY_SVC_URL)`. The scan reads it from the
// text; the resolver turns it into a call to the value's host.
type ConfigUse struct {
	File   string
	Line   int    // 1-based
	Text   string // the argument expression as written, the evidence anchor
	Callee string // constructor or factory name
	Symbol string // the base the argument was classified from
}

// AddUse records a config value passed to a constructor / factory call.
func (c *ConfigHosts) AddUse(u ConfigUse) {
	if u.File == "" || u.Text == "" || u.Symbol == "" {
		return
	}
	c.Uses = append(c.Uses, u)
}

// SanitizeConfigURL reduces an absolute http(s) URL to scheme://host[:port]:
// userinfo, path, query and fragment never enter the table (a path can hold a
// token: Slack hooks, Telegram /bot<token>/). The call's own path comes from
// the call site. ok is false for anything
// that is not an absolute http(s) URL with a host.
func SanitizeConfigURL(raw string) (clean, host string, ok bool) {
	raw = strings.TrimSpace(raw)
	low := strings.ToLower(raw)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), "${}") {
		return "", "", false
	}
	host = strings.ToLower(u.Hostname())
	clean = u.Scheme + "://" + strings.ToLower(u.Host)
	return clean, host, true
}

// A path enters the config table only when it is a path of words: every
// segment starts with a lower-case letter and is made of lower-case letters,
// digits and . _ -, is no instance value (isInstanceSegment) and, from twelve
// characters on, is a hyphenated name or letters only. A token a path can hold
// (Slack hooks, Telegram /bot<token>/) is none of these; where one segment is
// not, the whole path is withheld.
var configSegRe = regexp.MustCompile(`^[a-z][a-z0-9_.\-]{0,31}$`)

func safeConfigSegment(seg string) bool {
	if !configSegRe.MatchString(seg) || isInstanceSegment(seg) {
		return false
	}
	if len(seg) >= 12 && !strings.ContainsAny(seg, "-_.") {
		for _, r := range seg {
			if r >= '0' && r <= '9' {
				return false // a long run of letters and digits with no separator reads as a token
			}
		}
	}
	return true
}

// configBasePath reads the path of a configured address: the path when it is
// safe to keep, withheld when the address has a path that is not.
func configBasePath(rawURL string) (path string, withheld bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false
	}
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return "", false
	}
	segs := strings.Split(p, "/")
	for _, seg := range segs {
		if !safeConfigSegment(seg) {
			return "", true
		}
	}
	return "/" + p, false
}

// Add records a key/URL pair read from file; values that are not absolute
// http(s) URLs are ignored.
func (c *ConfigHosts) Add(key, rawURL, file string) {
	clean, host, ok := SanitizeConfigURL(rawURL)
	if key == "" {
		return
	}
	if !ok {
		if name, isChannel := channelConfigValue(key, rawURL); isChannel {
			c.Entries = append(c.Entries, ConfigEntry{Key: key, File: file, Dir: dirOf(file), Channel: name})
		} else if host, isHost := hostOnlyConfigValue(key, rawURL); isHost {
			c.HostValues = append(c.HostValues, ConfigEntry{Key: key, Host: host, File: file, Dir: dirOf(file)})
		}
		return
	}
	bp, withheld := configBasePath(rawURL)
	c.Entries = append(c.Entries, ConfigEntry{Key: key, URL: clean, Host: host, File: file, Dir: dirOf(file), Routing: isRoutingKey(key), Channel: sqsQueueName(rawURL), BasePath: bp, PathWithheld: withheld})
}

// AddAlias records an entry that is another name for the value the read named read gives (see
// ConfigEntry.AliasOf). Like Add, a value that is no address is ignored.
func (c *ConfigHosts) AddAlias(key, read, rawURL, file string) {
	n := len(c.Entries)
	c.Add(key, rawURL, file)
	if len(c.Entries) > n {
		c.Entries[len(c.Entries)-1].AliasOf = read
	}
}

// hostOnlyConfigValue reports a bare host name ("ledger", "ledger:4000") held
// by a variable whose name says it holds an address (BILLING_HOST, ORDERS_ADDR).
func hostOnlyConfigValue(key, value string) (string, bool) {
	if !peerBareEnvRe.MatchString(key) || !peerAddressNamed(key) {
		return "", false
	}
	a := parseCallAddress(strings.Trim(strings.TrimSpace(value), `"'`))
	if a.scheme != "" || a.env != "" || a.bad != "" || a.path != "" || !peerLowerDNS(a.host) {
		return "", false
	}
	return a.host, true
}

// hostValue returns the host-only value of an address variable.
func (c *ConfigHosts) hostValue(filePath, key string) (ConfigEntry, bool) {
	if c == nil {
		return ConfigEntry{}, false
	}
	var found *ConfigEntry
	for i := range c.HostValues {
		e := &c.HostValues[i]
		if e.Key != key {
			continue
		}
		if found == nil || (isUnder(e.Dir, filePath) && !isUnder(found.Dir, filePath)) {
			found = e
		}
	}
	if found == nil {
		return ConfigEntry{}, false
	}
	return *found, true
}

// AddClient records a typed client registration.
func (c *ConfigHosts) AddClient(b ClientBinding) {
	if b.Class == "" || (b.Key == "" && b.URL == "" && b.Expr == "") {
		return
	}
	b.Dir = dirOf(b.File)
	c.Clients = append(c.Clients, b)
}

// Empty reports whether the table holds nothing.
func (c *ConfigHosts) Empty() bool {
	return c == nil || (len(c.Entries) == 0 && len(c.Clients) == 0 && len(c.RuleChannels) == 0 && len(c.Routes) == 0)
}

func dirOf(file string) string {
	if i := strings.LastIndex(file, "/"); i >= 0 {
		return file[:i]
	}
	return "."
}

func isUnder(dir, file string) bool {
	if dir == "." || dir == "" {
		return true
	}
	return strings.HasPrefix(file, dir+"/")
}

// normConfigKey makes the spellings of one key compare equal: "A:B", "A__B",
// "a.b" and "A_B"-style names differ only in separator and case.
func normConfigKey(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	k = strings.ReplaceAll(k, "__", ":")
	k = strings.ReplaceAll(k, ".", ":")
	return k
}

// lookup finds the entry for key as seen from the file at filePath. The config
// file nearest to filePath (deepest ancestor directory) wins; among equals the
// file named without an environment suffix wins, then the path order. A key no
// ancestor holds resolves only when exactly one entry in the repo has it.
func (c *ConfigHosts) lookup(filePath, key string) (ConfigEntry, bool) {
	return c.lookupBy(filePath, key, func(e ConfigEntry) bool { return e.URL != "" })
}

// lookupChannel is lookup over the entries that hold a channel name.
func (c *ConfigHosts) lookupChannel(filePath, key string) (ConfigEntry, bool) {
	return c.lookupBy(filePath, key, func(e ConfigEntry) bool { return e.Channel != "" })
}

func (c *ConfigHosts) lookupBy(filePath, key string, keep func(ConfigEntry) bool) (ConfigEntry, bool) {
	if c == nil {
		return ConfigEntry{}, false
	}
	want := normConfigKey(key)
	var near, any []ConfigEntry
	for _, e := range c.Entries {
		if !keep(e) || normConfigKey(e.Key) != want {
			continue
		}
		any = append(any, e)
		if isUnder(e.Dir, filePath) {
			near = append(near, e)
		}
	}
	pick := func(es []ConfigEntry) ConfigEntry {
		sort.SliceStable(es, func(i, j int) bool {
			if len(es[i].Dir) != len(es[j].Dir) {
				return len(es[i].Dir) > len(es[j].Dir)
			}
			vi, vj := variantFile(es[i].File), variantFile(es[j].File)
			if vi != vj {
				return !vi
			}
			return es[i].File < es[j].File
		})
		return es[0]
	}
	if len(near) > 0 {
		return pick(near), true
	}
	hosts := map[string]bool{}
	for _, e := range any {
		hosts[e.URL+"\x00"+e.Channel] = true
	}
	if len(hosts) == 1 {
		return any[0], true
	}
	if len(any) == 0 {
		// The code names a leaf of an options object (extra.apiUrl read as
		// "apiUrl"): accept a key that ends with it when one address stands
		// behind every such key.
		var tail []ConfigEntry
		tails := map[string]bool{}
		for _, e := range c.Entries {
			if keep(e) && strings.HasSuffix(normConfigKey(e.Key), ":"+want) {
				tail = append(tail, e)
				tails[e.URL+"\x00"+e.Channel] = true
			}
		}
		if len(tails) == 1 {
			return pick(tail), true
		}
	}
	return ConfigEntry{}, false
}

// variantFile is true for config files that override a base one for a
// particular environment (appsettings.Development.json, .env.local,
// environment.prod.ts): their values are second choice.
func variantFile(file string) bool {
	base := file[strings.LastIndex(file, "/")+1:]
	switch {
	case strings.HasPrefix(base, "appsettings."):
		return strings.Count(base, ".") > 1
	case strings.HasPrefix(base, ".env."):
		return true
	case strings.HasPrefix(base, "environment."), strings.HasPrefix(base, "config."):
		return strings.Count(base, ".") > 1
	}
	return false
}

var (
	// Configuration["A:B"], config["A:B"], _config["A:B"], settings["A"]
	cfgIndexRe = regexp.MustCompile(`\[\s*["']?([A-Za-z0-9_:.\-]+)["']?\s*\]`)
	// GetValue<string>("A:B"), GetSection("A:B"), GetConnectionString("x"), GetString("A")
	cfgGetRe = regexp.MustCompile(`Get(?:Value|Section|String|ConnectionString)\s*(?:<[^>]*>)?\s*\(\s*["']([^"')]+)["']`)
	// Laravel config('services.partners.url'), Spring env.getProperty("a.b")
	cfgFnRe = regexp.MustCompile(`(?:^|[^\w.])config\s*\(\s*["']([\w\-]+(?:\.[\w\-]+)+)["']\s*(?:,[^()]*)?\)|\.getProperty\s*\(\s*["']([^"')]+)["']`)
	// process.env.X, process.env['X'], env.X, os.environ['X'], os.getenv('X'), Environment.GetEnvironmentVariable("X")
	envAccessRe = regexp.MustCompile(`(?:process\.env\.|import\.meta\.env\.|(?:^|[^A-Za-z.])env\.|ENV\.)([A-Za-z_][A-Za-z0-9_]*)|(?:process\.env|import\.meta\.env|os\.environ|ENV)\s*\[\s*["']([^"']+)["']\s*\]|(?:os\.getenv|Environment\.GetEnvironmentVariable|System\.getenv)\s*\(\s*["']([^"']+)["']`)
	// environment.apiUrl, config.api.url, settings.x (a TS/JS config object)
	objPathRe    = regexp.MustCompile(`^(?:this\.)?(?:[A-Za-z_$][\w$]*\.)*?(?:environment|environments|config|settings|appsettings|appConfig|AppConfig|extra)\.([A-Za-z_][A-Za-z0-9_.]*)$`)
	dottedKeyRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_\-]*(?:\.[A-Za-z0-9_\-]+)+$`)
	lowerIdentRe = regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)
	// Spring / compose style: ${VAR}, ${VAR:-default}
	placeholderRe = regexp.MustCompile(`^\$\{\s*([^}:]+?)\s*(?::-[^}]*)?\}$`)
)

// SymbolKind classifies the base part of a call target.
type SymbolKind int

const (
	SymNone    SymbolKind = iota // a literal host or URL: nothing to resolve
	SymEnv                       // an environment variable
	SymConfig                    // a configuration key or config-object property
	SymUnknown                   // some other expression we cannot read
)

// SplitCallTarget separates a call target into its symbolic base and the path
// after it ("${environment.apiUrl}/orders" -> "${environment.apiUrl}", "/orders").
// The split is at the first "/" outside brackets, braces and parentheses.
func SplitCallTarget(target string) (base, rest string) {
	s := cleanCallTarget(target)
	s = strings.TrimLeft(s, "$@")
	depth := 0
	for i, r := range s {
		switch r {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth > 0 {
				depth--
			}
		case '/':
			if depth == 0 {
				return s[:i], s[i:]
			}
		}
	}
	return s, ""
}

// ClassifyCallBase reads the base of a call target. key is the config key, env
// variable name or object path it refers to.
func ClassifyCallBase(base string) (kind SymbolKind, key string) {
	b := strings.TrimSpace(base)
	if b == "" {
		return SymNone, ""
	}
	low := strings.ToLower(b)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "grpc://") || strings.HasPrefix(low, "grpcs://") {
		return SymNone, ""
	}
	// A template literal is its content: `${cfg.get('X')}` reads as the
	// address parser reads it, once the backticks are gone.
	if len(b) >= 2 && b[0] == '`' && b[len(b)-1] == '`' && !strings.Contains(b[1:len(b)-1], "`") {
		b = strings.TrimSpace(b[1 : len(b)-1])
		if b == "" {
			return SymNone, ""
		}
	}
	// A concatenation onto one env read: what is concatenated says whether
	// the read is still the whole host (plusOperandKind, shared with the
	// address parser).
	if ops := splitTopLevelPlus(b); len(ops) >= 2 {
		if k, key := ClassifyCallBase(ops[0]); k == SymEnv {
			if plusOperandKind(ops[1]) == plusGlue {
				return SymUnknown, ""
			}
			return SymEnv, key
		}
	}
	inner := b
	wrapped := false
	for {
		switch {
		case strings.HasPrefix(inner, "${") && strings.HasSuffix(inner, "}"):
			inner, wrapped = strings.TrimSpace(inner[2:len(inner)-1]), true
			continue
		case strings.HasPrefix(inner, "{") && strings.HasSuffix(inner, "}"):
			inner, wrapped = strings.TrimSpace(inner[1:len(inner)-1]), true
			continue
		case strings.HasPrefix(inner, "$") && len(inner) > 1:
			inner, wrapped = inner[1:], true
			continue
		}
		break
	}
	// One env read that is the whole base, in any form parseCallAddress reads
	// (the forms a call target arrives in once its quotes are gone included).
	if name, rest, ok := envReadName(b); ok && rest == "" {
		return SymEnv, name
	}
	// The same read with an expression around it that leaves it the whole
	// value (`os.environ.get("X") or "http://localhost"`, `String(x)`).
	// What is left after it is the path of the address, if anything.
	if name, _, ok, glue := envHostRead(b); ok {
		if glue {
			return SymUnknown, ""
		}
		return SymEnv, name
	}
	// A source expression that reads a variable among other things
	// (`process.env.X || 'http://localhost'`, `String(process.env.X)`): the
	// config pass passes those. The read must not be glued to more text —
	// `process.env.X.acme.com`, `process.env.X-v2`, `${…X}${…Y}` are templates
	// of an address, not a read of X.
	// A call around the read that is not a value-preserving wrapper
	// (`Number(…)`, `fetch(…)`, `path.join(…, 'a')`) makes something else of
	// it: the address parser does not read those as the variable either.
	if loc := envAccessRe.FindStringSubmatchIndex(inner); loc != nil {
		if tail := inner[loc[1]:]; envReadEnclosed(inner[:loc[0]], tail) && !envReadGlued(tail) {
			m := envAccessRe.FindStringSubmatch(inner)
			for _, g := range m[1:] {
				if g != "" {
					return SymEnv, g
				}
			}
		} else {
			return SymUnknown, ""
		}
	}
	if m := cfgGetRe.FindStringSubmatch(inner); m != nil {
		return SymConfig, m[1]
	}
	if m := cfgFnRe.FindStringSubmatch(inner); m != nil {
		if m[1] != "" {
			return SymConfig, m[1]
		}
		return SymConfig, m[2]
	}
	if strings.ContainsAny(inner, "[(") {
		// Configuration["A:B"], _config["Services"]["X"] ...
		if ms := cfgIndexRe.FindAllStringSubmatch(inner, -1); len(ms) > 0 {
			parts := make([]string, len(ms))
			for i, m := range ms {
				parts[i] = m[1]
			}
			return SymConfig, strings.Join(parts, ":")
		}
		return SymUnknown, ""
	}
	if m := objPathRe.FindStringSubmatch(strings.ReplaceAll(inner, "?.", ".")); m != nil {
		return SymConfig, m[1]
	}
	if m := placeholderRe.FindStringSubmatch(b); m != nil && envVarRe.MatchString(m[1]) {
		return SymEnv, m[1]
	}
	if wrapped {
		// Spring/Quarkus style ${catalog.url} and ${catalog.url:http://x}: a dotted
		// property key, with or without a default
		k := inner
		if i := strings.Index(k, ":"); i > 0 {
			k = k[:i]
		}
		if dottedKeyRe.MatchString(k) {
			return SymConfig, k
		}
	}
	if wrapped && envVarRe.MatchString(inner) {
		return SymEnv, inner
	}
	if wrapped && lowerIdentRe.MatchString(inner) {
		return SymUnknown, "" // ${base}: a local variable, not a name for a service
	}
	if envVarRe.MatchString(inner) && strings.Contains(inner, "_") {
		return SymEnv, inner
	}
	return SymNone, ""
}

// envReadGlued reports whether the source text right after an env read extends
// the host the read stands for; envReadTail says what does.
func envReadGlued(tail string) bool {
	_, glue := envReadTail(tail)
	return glue
}

// ResolveSymbol gives the sanitized base URL a symbolic base stands for.
func (c *ConfigHosts) ResolveSymbol(filePath, base string) (kind SymbolKind, key string, e ConfigEntry, ok bool) {
	kind, key = ClassifyCallBase(base)
	if kind == SymNone || kind == SymUnknown || key == "" {
		return kind, key, ConfigEntry{}, false
	}
	e, ok = c.lookup(filePath, key)
	return kind, key, e, ok
}

// ClientBase gives the base URL a typed client is registered with. classes are
// the names the calling code goes by (file name, owning class, interface).
func (c *ConfigHosts) ClientBase(filePath string, classes ...string) (ConfigEntry, bool) {
	if c == nil {
		return ConfigEntry{}, false
	}
	var cand []ClientBinding
	for _, b := range c.Clients {
		for _, n := range classes {
			if n != "" && strings.EqualFold(b.Class, n) {
				cand = append(cand, b)
				break
			}
		}
	}
	sort.SliceStable(cand, func(i, j int) bool {
		di, dj := isUnder(cand[i].Dir, filePath), isUnder(cand[j].Dir, filePath)
		if di != dj {
			return di
		}
		return cand[i].File < cand[j].File
	})
	for _, b := range cand {
		if b.URL != "" {
			if clean, host, ok := SanitizeConfigURL(b.URL); ok {
				return ConfigEntry{Key: b.Class, URL: clean, Host: host, File: b.File, Dir: b.Dir}, true
			}
		}
		if b.Key != "" {
			if e, ok := c.lookup(b.File, b.Key); ok {
				return e, true
			}
		}
		if b.Expr != "" {
			if _, _, e, ok := c.ResolveSymbol(b.File, b.Expr); ok {
				return e, true
			}
			if i := strings.LastIndex(b.Expr, "."); i >= 0 {
				if e, ok := c.propertyEntry(b.File, b.Expr[i+1:]); ok {
					return e, true
				}
			}
		}
	}
	return ConfigEntry{}, false
}

// PromptSection renders the table as a short block for the extraction prompt:
// keys and hosts only. The URL's path, userinfo and query never appear.
func (c *ConfigHosts) PromptSection(filePath string) string {
	if c.Empty() && (c == nil || len(c.Hints) == 0) {
		return ""
	}
	type row struct{ key, host, class, channel string }
	seen := map[string]bool{}
	var rows []row
	for _, e := range c.Entries {
		if e.File == filePath {
			// the file that defines the value shows it to the model itself;
			// telling it "the host is filled in for you" there makes it skip
			// the very line that holds the address
			continue
		}
		if !isUnder(e.Dir, filePath) && len(c.Entries) > 60 {
			continue
		}
		k := e.Key + "\x00" + e.Host
		if seen[k] {
			continue
		}
		seen[k] = true
		rows = append(rows, row{key: e.Key, host: e.Host, channel: e.Channel})
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].key < rows[j].key || (rows[i].key == rows[j].key && rows[i].host < rows[j].host)
	})
	if len(rows) == 0 && len(c.Clients) == 0 && len(c.Hints) == 0 {
		return ""
	}
	if len(rows) > 40 {
		rows = rows[:40]
	}
	var b strings.Builder
	b.WriteString("\n\n## Known config values\nThese configuration keys of this repository hold the hosts below. When a call's address is one of these keys (a configuration key, an environment variable, a settings property: Configuration[\"..\"], process.env.X, os.getenv(\"X\"), @Value, environment.x), report the call with the key as the target; the host is filled in for you.\n")
	for _, r := range rows {
		if r.channel != "" {
			b.WriteString("- " + r.key + " -> channel \"" + r.channel + "\" (the name of a topic, queue, stream or subject: a produce/consume of that channel, not an HTTP host)\n")
			continue
		}
		b.WriteString("- " + r.key + " -> " + r.host + "\n")
	}
	if len(c.Clients) > 0 {
		b.WriteString("Typed HTTP clients registered with a base address from configuration: ")
		var names []string
		seenC := map[string]bool{}
		for _, cl := range c.Clients {
			if !seenC[cl.Class] {
				seenC[cl.Class] = true
				names = append(names, cl.Class)
			}
		}
		sort.Strings(names)
		b.WriteString(strings.Join(names, ", ") + ". A call made through one of them with only a path (\"/prices/{sku}\") is an http_call with that path as the target.\n")
	}
	if len(c.Hints) > 0 {
		b.WriteString("\n## Conventions of this repository\nThe project's scan configuration states:\n")
		for _, h := range c.Hints {
			b.WriteString("- " + strings.TrimSpace(h) + "\n")
		}
	}
	return b.String()
}

// routingKeyWords are config key parts that say the value is where traffic is
// sent on behalf of callers: reverse proxies, API gateways, load balancers.
var routingKeyWords = []string{"reverseproxy", "destinations", "upstream", "proxy_pass", "proxypass", "downstream", "gateway.routes", "gateway:routes", "backends"}

func isRoutingKey(key string) bool {
	k := strings.ToLower(key)
	for _, w := range routingKeyWords {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

var sqsHostRe = regexp.MustCompile(`(?i)^(?:sqs\.[a-z0-9\-]+|[a-z0-9\-]+)\.amazonaws\.com$`)

// sqsQueueName returns the queue of an SQS queue URL, "" for anything else.
func sqsQueueName(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !sqsHostRe.MatchString(u.Hostname()) || !strings.HasPrefix(strings.ToLower(u.Hostname()), "sqs.") && !strings.Contains(strings.ToLower(u.Hostname()), "queue") {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) == 2 && len(parts[0]) >= 8 && parts[1] != "" { // /<account id>/<queue name>
		return parts[1]
	}
	return ""
}

// Lookup is the exported form of the table's key lookup, for callers that need
// to know which config file a key's value comes from.
func (c *ConfigHosts) Lookup(filePath, key string) (ConfigEntry, bool) {
	return c.lookup(filePath, key)
}

var (
	// A key names a channel when it says so itself (topic, queue, ...) or sits
	// under a broker or messaging section (kafka.order-created, events.paid).
	channelKeyWords = regexp.MustCompile(`(?i)(?:topic|queue|stream|subject|channel|exchange|subscription|destination|kafka|rabbit|amqp|sqs|sns|pubsub|nats|mqtt|messaging|events?\b|\bbus\b)`)
	notChannelKey   = regexp.MustCompile(`(?i)timeout|ttl|size|count|max|min|group|enabled|partition|replica|retention|offset|concurrency|retry|auto|type|format|serde|serializ|class|bootstrap|server|prefix|suffix|pattern|regex|interval|delay|batch|acks|compression|policy|client|user|pass|secret|token|host|port|url|uri|address|version|mode|level|path|security|ssl|sasl|credential`)
	channelNameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-/:+#*>]{1,119}$`)
	// ${ENV:default} and ${ENV:-default}: the default is the name the code
	// uses when nothing sets the variable.
	envDefaultRe = regexp.MustCompile(`^\$\{\s*([^:}\s]+)\s*:-?\s*([^}$]*?)\s*\}$`)
)

// channelConfigValue says whether a config entry names a message channel: the
// key says topic/queue/stream/subject/channel/exchange/subscription/destination
// (or sits under a broker section) and the value is a plain name, or an
// ${ENV:default} whose default is one (no URL, spaces, lists or numbers).
func channelConfigValue(key, value string) (string, bool) {
	v := strings.TrimSpace(value)
	if m := envDefaultRe.FindStringSubmatch(v); m != nil {
		v = m[2]
	}
	if !channelNameRe.MatchString(v) || strings.EqualFold(v, "true") || strings.EqualFold(v, "false") || strings.EqualFold(v, "null") {
		return "", false
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return "", false
	}
	if !channelKeyWords.MatchString(key) || notChannelKey.MatchString(key) {
		return "", false
	}
	return v, true
}

// ChannelEnvDefault reads a channel written as ${KEY:default} in code: the key
// and the default. ok is false for any other spelling.
func ChannelEnvDefault(expr string) (key, def string, ok bool) {
	m := envDefaultRe.FindStringSubmatch(strings.TrimSpace(expr))
	if m == nil || !channelNameRe.MatchString(m[2]) {
		return "", "", false
	}
	return m[1], m[2], true
}

// ChannelConst resolves an expression that names a string constant defined in
// another file (Topics.ORDER_CREATED, ORDER_TOPIC, topics.ORDERS) to its value.
// The constant must be a channel-like plain string and be defined once (all
// definitions of the name agree); a lower-case unqualified word is a literal
// name, never a constant.
func (c *ConfigHosts) ChannelConst(expr string) (StringConst, bool) {
	expr = strings.TrimSuffix(strings.TrimSpace(expr), "()")
	if expr == "" || !constExprRe.MatchString(expr) {
		return StringConst{}, false
	}
	parts := strings.Split(expr, ".")
	name, class := parts[len(parts)-1], ""
	if len(parts) > 1 {
		class = parts[len(parts)-2]
	}
	if !constUpperRe.MatchString(name) && (class == "" || !unicode.IsUpper(rune(class[0]))) {
		return StringConst{}, false
	}
	return c.ConstNamed(expr, func(k StringConst) bool { return channelNameRe.MatchString(k.Value) })
}

var (
	constExprRe  = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*$`)
	constUpperRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)
)

// AddChannel records a channel name declared by infrastructure or connector
// configuration under a reserved key (see scan/config_declared.go); the key
// policy of Add does not apply.
func (c *ConfigHosts) AddChannel(key, name, file string) {
	name = strings.TrimSpace(name)
	if key == "" || !channelNameRe.MatchString(name) {
		return
	}
	c.Entries = append(c.Entries, ConfigEntry{Key: key, File: file, Dir: dirOf(file), Channel: name})
}

// ChannelValue resolves an expression a rule captured in place of a literal
// ("settings.ORDERS_TOPIC", "cfg.topics.orders", "ORDERS_TOPIC") to the channel
// name a configuration key holds. The expression, its last segment, and the
// dotted-to-colon spelling are tried against the channel entries nearest to file.
func (c *ConfigHosts) ChannelValue(file, expr string) (name, key string, ok bool) {
	e, ok := c.ChannelEntry(file, expr)
	if !ok {
		return "", "", false
	}
	return e.Channel, e.Key, true
}

// ChannelEntry is ChannelValue that returns the configuration entry it read.
func (c *ConfigHosts) ChannelEntry(file, expr string) (ConfigEntry, bool) {
	if c == nil {
		return ConfigEntry{}, false
	}
	expr = strings.TrimSuffix(strings.TrimSpace(expr), "()")
	tries := []string{expr}
	if i := strings.LastIndexAny(expr, "."); i >= 0 {
		tries = append(tries, expr[i+1:])
	}
	for _, t := range tries {
		if e, found := c.lookupChannel(file, t); found {
			return e, true
		}
		if e, found := c.lookupChannel(file, strings.ToUpper(t)); found {
			return e, true
		}
	}
	return ConfigEntry{}, false
}

// AddChannelValue records a configuration value a project's scan config marks
// as a channel name (config.keys: as: channel). Names are taken as written.
func (c *ConfigHosts) AddChannelValue(key, name, file string) {
	name = strings.TrimSpace(name)
	if key == "" || name == "" || strings.ContainsAny(name, " \t\n") {
		return
	}
	c.Entries = append(c.Entries, ConfigEntry{Key: key, File: file, Dir: dirOf(file), Channel: name})
}

// AddAddressValue records a configuration value a project's scan config marks
// as an address (config.keys: as: address), without the key-name policy.
func (c *ConfigHosts) AddAddressValue(key, rawURL, file string) {
	clean, host, ok := SanitizeConfigURL(rawURL)
	if !ok || key == "" {
		return
	}
	bp, withheld := configBasePath(rawURL)
	c.Entries = append(c.Entries, ConfigEntry{Key: key, URL: clean, Host: host, File: file, Dir: dirOf(file), Routing: isRoutingKey(key), BasePath: bp, PathWithheld: withheld})
}

// DropKeys removes every entry whose key matches (config.keys: as: ignore).
func (c *ConfigHosts) DropKeys(match func(key string) bool) {
	out := c.Entries[:0]
	for _, e := range c.Entries {
		if !match(e.Key) {
			out = append(out, e)
		}
	}
	c.Entries = out
}
