package graph

import (
	"net"
	"path"
	"regexp"
	"strings"
)

// peerFile is what the resolver knows about the file a fact was read from.
type peerFile struct {
	// source is the file's text; "" when it could not be read, and then the
	// rules that need it (a class defined in the file, a dotted name used as a
	// member access) do not apply.
	source string
	// relImports holds the symbols the file imports from relative modules and
	// the stems of those modules; pkgImports the same for packages.
	relImports map[string]bool
	pkgImports map[string]bool
}

// peerKnowledge is what networkPeer may ask about a name.
type peerKnowledge struct {
	// resolves: a service node of the domain, an alias of a service, a host of
	// the config table, a scan.yaml alias or an infra node goes by this name.
	resolves func(name string) bool
	// configSymbol: the config pass has a value for this env variable or key.
	configSymbol func(sym string) bool
	file         peerFile
}

// Fact kinds networkPeer tells apart. calls_endpoint with an absolute target is
// an http_call (resolveOneFact rewrites it before asking).
const (
	peerHTTPCall     = "http_call"
	peerCallsService = "calls_service"
	// peerComputedHost is the host pattern of a call whose host has computed
	// parts ("{tenant.region}.sensors.acme.internal"): a peer when the literal
	// suffix after the last computed part is a host of at least three labels
	// ending in a known domain.
	peerComputedHost = "computed_host"
)

// peerComputedHostOK says a host pattern has such a suffix.
func peerComputedHostOK(pattern string) bool {
	i := strings.LastIndex(pattern, "}")
	if i < 0 {
		return false
	}
	suffix := strings.TrimLeft(pattern[i+1:], ".")
	return strings.Count(suffix, ".") >= 2 && peerLowerDNS(suffix) && peerKnownDomain(suffix)
}

// peerNotAFile lists the extensions that make a name a source or asset file.
var peerFileExt = map[string]bool{
	".js": true, ".ts": true, ".mjs": true, ".cjs": true, ".jsx": true, ".tsx": true,
	".json": true, ".py": true, ".go": true, ".java": true, ".cs": true, ".rb": true,
	".php": true, ".rs": true, ".kt": true, ".sh": true, ".yml": true, ".yaml": true,
	".md": true, ".html": true, ".css": true,
}

// peerLocalReceivers are first labels of a dotted name that make it a member
// access on something the code holds, never a host.
var peerLocalReceivers = map[string]bool{
	"deps": true, "this": true, "self": true, "ctx": true, "config": true,
	"env": true, "process": true,
}

// peerCallSchemes are the schemes a service is called through. A connection
// string (postgres, redis, amqp, s3) or a mail address is not a call. lb is
// the load-balanced discovery address of Spring Cloud (lb://customers-service):
// the host is the name a service registers under.
var peerCallSchemes = map[string]bool{
	"http": true, "https": true, "ws": true, "wss": true, "grpc": true, "grpcs": true, "lb": true,
}

// peerPlaceholderHosts are single-label hosts that stand for "no value".
var peerPlaceholderHosts = map[string]bool{
	"undefined": true, "null": true, "none": true, "nil": true, "host": true,
	"hostname": true, "domain": true, "server": true, "example": true,
	"placeholder": true, "changeme": true, "todo": true,
}

// peerDomains are the last labels that make a scheme-less dotted name a host:
// public top-level domains and the suffixes internal networks use. The list is
// fixed on purpose: `db.query` and `res.data` must not depend on what a file
// happens to contain.
var peerDomains = func() map[string]bool {
	m := map[string]bool{}
	for _, d := range strings.Fields(`com net org io dev app ai co cloud tech info biz me xyz eu pl de uk us fr es it nl se no fi cz ua ca au jp cn in br gov edu
		internal local localhost svc cluster lan corp intranet home test`) {
		m[d] = true
	}
	return m
}()

var (
	peerLowerLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?$`)
	peerPortRe       = regexp.MustCompile(`^[0-9]{1,5}$`)
	peerPascalRe     = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	peerHyphenatedRe = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)+$`)
	peerTitleWordsRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*(?: [A-Z][A-Za-z0-9]*)+$`)
)

// networkPeer answers one question for every fact kind that can mint an
// external_system: can the target name something a service talks to over the
// network? It is the only place that decides it, and it reads nothing but the
// name and what the graph and the configuration know: no guess from how the
// file's text uses the name. why says what the name is instead when the answer
// is no.
//
// Yes:
//   - a name the graph or the configuration already knows: a service, an alias,
//     a config host, a scan.yaml alias, an infra node, a config or env symbol
//     the config pass has a value for;
//   - an address with one of the schemes a service is called through (http,
//     https, ws, wss, grpc, grpcs) whose host is a host: an IP, localhost, a
//     dotted name of lower-case DNS labels, or one lower-case label that is not
//     a placeholder word (undefined, null, host, example, …);
//   - without a scheme: localhost, an IP, a name with a port ("tom-api:3001"),
//     or a dotted name whose last label is a known top-level or internal domain
//     ("api.openai.com", "moj-serwis.fly.dev", "tom-api.internal");
//   - in an http_call only: an env variable the config pass has no value for,
//     when its name says it holds an address (ORDERS_URL, BILLING_HOST) — as
//     the whole target or as the host of it. That variable is how another
//     repository's service is written in code;
//   - in a calls_service only: a class-shaped name (ExternalPaymentGateway) or
//     a hyphenated lower-case name (pricing-api) that the file neither imports
//     nor defines.
//
// No: any other scheme (postgres, redis, s3, mailto, file, …); a name ending in
// a source file extension (scenario.js, lib/run.js) — that wins over the domain
// list; a dotted name that is a member access (deps.fetchStatus, this.client,
// db.query, res.data); a host with an upper-case letter or an underscore
// (fetchDraft, QA_API); a class the file imports or defines; an env-like name
// that does not end in an address word (MAX_RETRY_PORT, QA_API_SH), and any
// unknown env-like name in a calls_service; a bare word in an http_call.
func networkPeer(kind, target string, k peerKnowledge) (ok bool, why string) {
	if kind == peerComputedHost {
		if peerComputedHostOK(target) {
			return true, ""
		}
		return false, "a computed host with no host name as its literal suffix"
	}
	t := stripCallMethod(target)
	if kind == peerHTTPCall {
		t = cleanCallTarget(t)
	}
	if t == "" {
		return false, "the target is empty"
	}
	resolves := func(n string) bool { return n != "" && k.resolves != nil && k.resolves(n) }
	if resolves(t) || (k.configSymbol != nil && k.configSymbol(t)) {
		return true, ""
	}

	a := parseCallAddress(t)
	if kind == peerHTTPCall {
		a = callAddressOf(target) // whitespace kept for the expression after an env read
	}
	if a.scheme != "" && !peerCallSchemes[a.scheme] {
		return false, "the scheme " + a.scheme + " is not one a service is called through"
	}
	if a.env != "" {
		return peerEnvSymbol(kind, a.env, k)
	}
	host := a.host
	if resolves(host) || (k.configSymbol != nil && k.configSymbol(host)) {
		return true, ""
	}
	if a.bad != "" {
		return false, a.bad
	}
	if host == "" {
		return false, "the address has no host"
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil {
		return true, ""
	}
	if strings.ContainsAny(host, "${}()[]<>|,;") {
		return false, "the host is an expression, not a name"
	}
	first := strings.SplitN(host, ".", 2)[0]
	dotted := strings.Contains(host, ".")

	// An address with a scheme.
	if a.scheme != "" {
		switch {
		case dotted && peerLocalReceivers[first]:
			return false, "a member of " + first + ", not a host"
		case !peerLowerDNS(host):
			return false, "the host of the address is an identifier, not a host name"
		case !dotted && peerPlaceholderHosts[host]:
			return false, "the host of the address is a placeholder (" + host + ")"
		}
		return true, ""
	}

	// A file: by its own name, or by the path it is written with.
	if ext := strings.ToLower(path.Ext(host)); peerFileExt[ext] {
		return false, "the name is a file (" + ext + "), not a host"
	}
	hasPort := a.hasPort
	if ext := strings.ToLower(path.Ext(strings.SplitN(t, "?", 2)[0])); peerFileExt[ext] && !(dotted && peerLowerDNS(host) && (hasPort || peerKnownDomain(host))) {
		return false, "the name is a file (" + ext + "), not a host"
	}

	if dotted {
		if peerLocalReceivers[first] {
			return false, "a member of " + first + ", not a host"
		}
		if !peerLowerDNS(host) {
			return false, "a dotted identifier path, not a host"
		}
		if hasPort || peerKnownDomain(host) {
			return true, ""
		}
		return false, "a dotted name with no port and no known domain at its end: a member access, not a host"
	}

	// One word with a port is an address ("tom-api:3001", "notifications:3005/push").
	if hasPort && peerLowerDNS(host) {
		return true, ""
	}

	if kind == peerCallsService {
		name := t
		if peerTitleWordsRe.MatchString(t) {
			name = strings.ReplaceAll(t, " ", "") // "Stripe API": a product, written in words
		}
		switch {
		case peerPascalRe.MatchString(name):
			if k.file.relImports[name] || k.file.pkgImports[name] || peerImportedIn(k.file.source, name) {
				return false, "the file imports this name: a code reference, not an external system"
			}
			if peerDefinedIn(k.file.source, name) {
				return false, "the file defines this name: a code reference, not an external system"
			}
			return true, ""
		case peerHyphenatedRe.MatchString(name):
			if k.file.relImports[name] || k.file.pkgImports[name] {
				return false, "the file imports a module of this name: a code reference, not an external system"
			}
			return true, ""
		}
	}
	return false, "a bare identifier names no service, alias or configured host"
}

// peerLowerDNS reports whether every label of a name is a DNS label written in
// lower case: no upper-case letter, no underscore. An identifier
// ("fetchDraft", "QA_API", "deps.loadCall") is not.
func peerLowerDNS(host string) bool {
	if host == "" {
		return false
	}
	for _, l := range strings.Split(host, ".") {
		if !peerLowerLabelRe.MatchString(l) {
			return false
		}
	}
	return true
}

// peerKnownDomain reports whether a dotted name ends in a top-level domain or
// an internal suffix of the fixed list.
func peerKnownDomain(host string) bool {
	i := strings.LastIndex(host, ".")
	return i > 0 && peerDomains[host[i+1:]]
}

// peerEnvVar is the name of an environment variable.
const peerEnvVar = `[A-Z][A-Z0-9_]*`

// peerEnvReadRe matches, at the start of a string, one read of an env variable
// in any of the forms code writes it. Quotes are optional: an http_call target
// has lost them (cleanCallTarget), a calls_service target has not.
//
// This list of accessors is the whole of it. A call counts as a read of NAME
// only when its callee is one of them: an env accessor, or a getter of a
// config service (receiver ending in config, configService, cfg or settings,
// method get or getOrThrow) given an UPPER_SNAKE name — a dotted key path
// ('pricing.url') is a config key, not an env variable. `redis.get(NAME)` and
// `localStorage.getItem('NAME')` read a cache and a browser store.
var peerEnvReadRe = regexp.MustCompile(`^(?:` +
	`\$(` + peerEnvVar + `)` + // $NAME
	`|(?:process\.env|import\.meta\.env|os\.environ|ENV|env)\.(` + peerEnvVar + `)` + // process.env.NAME
	`|(?:process\.env|import\.meta\.env|os\.environ|ENV)\[\s*["']?(` + peerEnvVar + `)["']?\s*\]` + // os.environ["NAME"]
	`|(?:os\.environ\.get|os\.getenv|os\.Getenv|System\.getenv|Environment\.GetEnvironmentVariable|ENV\.fetch|getenv|env)` + peerEnvCallArg + // os.getenv("NAME")
	`|(?:[A-Za-z_$][\w$]*\.)*(?:config|configService|cfg|settings)\.(?:get|getOrThrow)(?:<[^<>()]*>)?` + peerEnvCallArg + // this.configService.get<string>('NAME')
	`|(` + peerEnvVar + `)` + // NAME
	`)`)

// peerEnvCallArg is the argument list of an accessor call: the name, quoted or
// not, and optionally a default, which says nothing of which variable is read.
const peerEnvCallArg = `\(\s*["']?(` + peerEnvVar + `)["']?\s*(?:,[^)]*)?\)`

// envReadName reads ONE env-variable read off the front of s and returns the
// variable's name and what follows it. Both the gate (networkPeer) and the
// naming (inferExternalSystemName) go through it, so a form the gate accepts
// is a form the name is taken from. The forms: ${NAME} (and ${NAME:-default},
// ${process.env.NAME}), $NAME, process.env.NAME, process.env["NAME"],
// import.meta.env.NAME, os.environ["NAME"], os.environ.get("NAME"),
// os.getenv("NAME"), os.Getenv("NAME"), System.getenv("NAME"),
// Environment.GetEnvironmentVariable("NAME"), env("NAME"), getenv("NAME"),
// ENV["NAME"], ENV.fetch("NAME"), a config-service getter
// (this.configService.get<string>('NAME')), and NAME itself when it has an underscore (a bare all-caps word
// without one — LOCALHOST — is a host).
func envReadName(s string) (name, rest string, ok bool) {
	if strings.HasPrefix(s, "${") {
		end := strings.Index(s, "}")
		if end < 0 {
			return "", "", false
		}
		inner := strings.TrimSpace(s[2:end])
		if j := strings.Index(inner, ":-"); j > 0 {
			inner = strings.TrimSpace(inner[:j])
		}
		if peerBareEnvRe.MatchString(inner) {
			return inner, s[end+1:], true
		}
		// ${process.env.NAME}, and an expression around one read that leaves
		// it the whole value: ${process.env.NAME!}, ${NAME || 'http://x'}.
		if n, r, iok, glue := envHostRead(inner); iok && !glue && r == "" {
			return n, s[end+1:], true
		}
		return "", "", false
	}
	m := peerEnvReadRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	for i, g := range m[1:] {
		if g == "" {
			continue
		}
		if i == len(m)-2 && !strings.Contains(g, "_") {
			return "", "", false // bare word, no underscore
		}
		return g, s[len(m[0]):], true
	}
	return "", "", false
}

var (
	peerBareEnvRe    = regexp.MustCompile(`^` + peerEnvVar + `$`)
	peerCallMethodRe = regexp.MustCompile(`^(?i:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+`)
	peerURLSchemeRe  = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.\-]*)://`)
	peerAnyVarRe     = regexp.MustCompile(`^\$\{[^{}]+\}`)
)

// stripCallMethod cuts an HTTP method a model glued in front of the address
// ("GET https://api.acme.com/x").
func stripCallMethod(s string) string {
	s = strings.TrimSpace(s)
	return s[len(peerCallMethodRe.FindString(s)):]
}

// callAddress is a call target read in host position.
type callAddress struct {
	scheme  string // lower case; "" when the target has none
	host    string // the host as written (an IPv6 address without its brackets); "" when env is set
	env     string // the env variable that stands for the whole host
	hasPort bool
	// path is what follows the host and port: "/orders?x=1", "" when nothing does.
	path string
	// pathLit is the first literal of a path built by concatenation (`'/v1'` in
	// `X + '/v1' + id`): the part of the path the source spells out.
	pathLit string
	// template: an env variable in host position with something glued to it.
	template bool
	// bad says why the target is no address at all: a template in host
	// position, or "name:something" that is neither a URL nor a host with a port.
	bad string
}

// parseCallAddress reads scheme, userinfo, host and port off a call target.
// The host is either a literal or ONE env-variable read (envHostRead: the read
// with the expression written around it), optionally followed by ":" and a
// numeric port or one more variable. Text that extends the host of the read
// (${A}${B}, ${A}.acme.com, ${A}-v2) makes a template, not an address.
// It takes the text cleanCallAddress gives (spaces kept, so `as string` and
// `or "x"` read as the words they are) or the fully cleaned one.
func parseCallAddress(t string) callAddress {
	var a callAddress
	rest := t
	if m := peerURLSchemeRe.FindStringSubmatch(rest); m != nil {
		a.scheme, rest = strings.ToLower(m[1]), rest[len(m[0]):]
	}
	endOfHost := func(s string) bool { return s == "" || strings.ContainsRune("/?#", rune(s[0])) }

	if name, after, ok, glue := envHostRead(rest); ok {
		if glue {
			a.bad, a.template = "the host is a template, not one variable", true
			return a
		}
		if strings.HasPrefix(after, ":") {
			port := after[1:]
			if d := len(port) - len(strings.TrimLeft(port, "0123456789")); d > 0 {
				after, a.hasPort = port[d:], true
			} else if v := peerAnyVarRe.FindString(port); v != "" {
				after, a.hasPort = port[len(v):], true
			} else if _, r, vok := envReadName(port); vok {
				after, a.hasPort = r, true
			}
		}
		if !endOfHost(after) {
			a.bad, a.template = "the host is a template, not one variable", true
			return a
		}
		a.env, a.path = name, strings.ReplaceAll(after, " ", "")
		return a
	}
	// A literal host has no spaces to keep: they only matter in the expression
	// after an env read.
	rest = strings.ReplaceAll(rest, " ", "")

	authority := rest
	if j := strings.IndexAny(authority, "/?#"); j >= 0 {
		authority, a.path = authority[:j], authority[j:]
	}
	if j := strings.LastIndex(authority, "@"); j >= 0 {
		if a.scheme == "" {
			a.bad = `"` + authority + `" is neither a URL nor a host with a port`
			return a
		}
		authority = authority[j+1:]
	}
	if strings.HasPrefix(authority, "[") { // [::1]:8080
		end := strings.Index(authority, "]")
		if end < 0 {
			a.bad = "the host is an expression, not a name"
			return a
		}
		a.host = authority[1:end]
		tail := authority[end+1:]
		a.hasPort = strings.HasPrefix(tail, ":") && peerPortRe.MatchString(tail[1:])
		if tail != "" && !a.hasPort {
			a.bad = "the host is an expression, not a name"
		}
		return a
	}
	a.host = authority
	if j := strings.LastIndex(authority, ":"); j >= 0 {
		switch port := authority[j+1:]; {
		case peerPortRe.MatchString(port):
			a.host, a.hasPort = authority[:j], true
		case peerAnyVarRe.FindString(port) == port && port != "":
			a.host, a.hasPort = authority[:j], true // host:${PORT}
		case a.scheme == "" && !strings.ContainsAny(authority, "${}"):
			a.host = authority[:j]
			a.bad = `"` + authority + `" is neither a URL nor a host with a port`
		}
	}
	return a
}

// peerAddressSuffixes are the endings that make an env variable's name say it
// holds the address of a service (ORDERS_URL, CATALOG_BASE_URL, BILLING_HOST).
// _PORT, _BASE and the like say nothing of the kind.
var peerAddressSuffixes = []string{"_URL", "_URI", "_HOST", "_ADDR", "_ENDPOINT"}

// peerEnvSymbol decides an env-like name. One the config pass has a value for
// is a peer in any fact. One it has no value for is a peer only in an
// http_call — where it stands for the address being called — and only when its
// name ends in an address word; in a calls_service it is a constant.
func peerEnvSymbol(kind, sym string, k peerKnowledge) (bool, string) {
	if k.configSymbol != nil && k.configSymbol(sym) {
		return true, ""
	}
	if kind != peerHTTPCall {
		return false, "an env-like name with no value in the repository's config files: a constant, not a service"
	}
	if peerAddressNamed(sym) {
		return true, ""
	}
	return false, "an env-like name that does not say it holds an address (_URL, _URI, _HOST, _ADDR, _ENDPOINT)"
}

// peerDefinedIn reports whether the file declares name as a class, function,
// constant or type.
func peerDefinedIn(source, name string) bool {
	if source == "" || !strings.Contains(source, name) {
		return false
	}
	re, err := regexp.Compile(`\b(?:class|interface|function|const|let|var|type|enum|def|func|struct|record|trait|object|namespace)\s+\*?\s*` + regexp.QuoteMeta(name) + `\b`)
	return err == nil && re.MatchString(source)
}

// peerImportedIn reports whether the file's import statements name the symbol
// (the import facts say the same; this reads the text for a file whose facts
// carry no imports).
func peerImportedIn(source, name string) bool {
	if source == "" || !strings.Contains(source, name) {
		return false
	}
	q := regexp.QuoteMeta(name)
	for _, p := range []string{
		`(?s)\bimport\s+(?:type\s+)?[^'";]*?\b` + q + `\b[^'";]*?\bfrom\s*['"]`, // import { X } from '...'
		`(?m)^[^\n=]*\b` + q + `\b[^\n=]*=\s*require\s*\(`,                      // const { X } = require('...')
		`(?m)^\s*from\s+\S+\s+import\s+[^\n]*\b` + q + `\b`,                     // from m import X
		`(?m)^\s*(?:import|using)\s+(?:static\s+)?[\w.]*\b` + q + `\s*;`,        // import a.b.X; / using A.B.X;
	} {
		if re, err := regexp.Compile(p); err == nil && re.MatchString(source) {
			return true
		}
	}
	return false
}

// callAddressOf reads a call target the way every caller must: the method a
// model glued in front is cut, quotes and concatenation signs are dropped, and
// parseCallAddress reads the rest.
func callAddressOf(target string) callAddress {
	raw := stripCallMethod(target)
	if a, ok := plusAddress(raw); ok {
		return a
	}
	return parseCallAddress(cleanCallAddress(raw))
}

// What a `+` adds to ONE env read, by the operand written after the sign in
// the source (quotes kept). The classifier (ClassifyCallBase, through
// envReadTail) and the address parser (plusAddress) both ask plusOperand, so
// they agree, with or without spaces around the sign:
//
//   - a string literal that starts with "/", "?" or "#": the call's path;
//   - a literal ":" (then a literal port, an identifier or another env read),
//     or a literal that starts with ":": the port;
//   - a bare identifier or any other expression (path, suffix, tenant):
//     a path the code builds — `base + path` — not part of the host;
//   - a literal that starts with anything else ('v2', '-x', '.acme.com'), or
//     another env read directly (A + B): glue. The host is a template.
type plusKind int

const (
	plusOperand plusKind = iota
	plusPath
	plusPort
	plusGlue
)

func plusOperandKind(op string) plusKind {
	op = strings.TrimLeft(op, envTailSpace)
	if op == "" {
		return plusOperand
	}
	if q := op[0]; q == '\'' || q == '"' || q == '`' {
		lit := op[1:]
		if lit == "" || lit[0] == q {
			return plusOperand // an empty literal adds nothing
		}
		switch lit[0] {
		case '/', '?', '#':
			return plusPath
		case ':':
			return plusPort
		}
		return plusGlue
	}
	if _, _, ok := envReadName(op); ok {
		return plusGlue
	}
	return plusOperand
}

// splitTopLevelPlus splits source text at the concatenation signs that stand
// outside every quote, bracket and template placeholder. One part: no such
// sign.
func splitTopLevelPlus(s string) []string {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch {
			case c == '\\':
				i++
			case c == quote:
				quote = 0
			case quote == '`' && c == '$' && i+1 < len(s) && s[i+1] == '{':
				// A placeholder: skip to its closing brace.
				d := 0
				for ; i < len(s); i++ {
					if s[i] == '{' {
						d++
					} else if s[i] == '}' {
						d--
						if d == 0 {
							break
						}
					}
				}
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case '+':
			if depth != 0 {
				continue
			}
			if (i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '=')) || (i > 0 && s[i-1] == '+') {
				continue // ++ and +=
			}
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// plusAddress reads a target that concatenates onto ONE env read, from the
// source text: `X + path`, `X+':'+PORT`, `A + B`. ok is false when the target
// is not that (no top-level `+`, or the first operand is not a bare env read)
// or when the cleaned text reads the same (a literal path or ":8080").
func plusAddress(raw string) (callAddress, bool) {
	ops := splitTopLevelPlus(strings.TrimSpace(raw))
	if len(ops) < 2 {
		return callAddress{}, false
	}
	head := parseCallAddress(cleanCallAddress(ops[0]))
	if head.env == "" || head.bad != "" || head.template || head.path != "" || head.hasPort {
		return callAddress{}, false
	}
	switch plusOperandKind(ops[1]) {
	case plusGlue:
		return callAddress{bad: "the host is a template, not one variable", template: true}, true
	case plusOperand:
		return head, true
	case plusPort:
		if strings.Trim(strings.TrimSpace(ops[1]), "\"'`") != ":" {
			return callAddress{}, false // ':8080…' — the cleaned text says it
		}
		// ':' then the port, whatever names it; a literal path may follow.
		head.hasPort = true
		for i := 3; i < len(ops); i++ {
			if plusOperandKind(ops[i]) == plusPath {
				head.path = plusPathText(ops[i:])
				head.pathLit = cleanCallTarget(ops[i])
				break
			}
		}
		return head, true
	case plusPath:
		// A literal path, then identifiers or literals: the path the code
		// builds, the same with and without spaces around each sign.
		head.path = plusPathText(ops[1:])
		head.pathLit = cleanCallTarget(ops[1])
		return head, true
	}
	return callAddress{}, false
}

// plusPathText joins the operands of a path chain into one path: quotes and
// the whitespace around each operand go, the operands are written one after
// the other (`'/v1/' + id + '/items'` is "/v1/id/items").
func plusPathText(ops []string) string {
	var b strings.Builder
	for _, op := range ops {
		b.WriteString(cleanCallTarget(op))
	}
	return b.String()
}

var (
	callConcatRe     = regexp.MustCompile(`\s+\+\s*|\s*\+\s+`)
	callSpaceRunRe   = regexp.MustCompile(`\s+`)
	callOpenSpaceRe  = regexp.MustCompile(`([(\[,])\s+`)
	callCloseSpaceRe = regexp.MustCompile(`\s+([)\],])`)
	// The wrappers that do not change which host an env read stands for:
	// String(x), new URL(x), encodeURI(x) and plain parentheses. Any other
	// callee (Number, JSON.parse, path.join, fetch, redis.get, …) makes
	// something else of the value, and the target is not a read of it.
	envWrapperRe    = regexp.MustCompile(`^(?:String|new\s+URL|encodeURI)?\(`)
	envTypeAssertRe = regexp.MustCompile(`^(?:as|satisfies)\s+[A-Za-z_$][\w$.<>\[\]|&]*`)
	envTailLabelRe  = regexp.MustCompile(`^\??\.([A-Za-z0-9_$\-]+)`)
	envTailMemberRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)
)

// cleanCallAddress is cleanCallTarget for the address parser: quotes and
// concatenation signs go, but one space stays where the code had whitespace
// (none next to a bracket or a comma), because after an env read `as string`,
// `or "x"` and `-v2` are told apart by it. parseCallAddress drops the spaces
// from everything but that expression.
func cleanCallAddress(target string) string {
	s := strings.NewReplacer("'", "", "\"", "", "`", "").Replace(strings.TrimSpace(target))
	s = callConcatRe.ReplaceAllString(s, "")
	s = callSpaceRunRe.ReplaceAllString(s, " ")
	s = callOpenSpaceRe.ReplaceAllString(s, "$1")
	s = callCloseSpaceRe.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

// envHostRead reads ONE env-variable read in host position together with the
// expression written around it, and says whether that expression extends the
// host. The read is envReadName's, bare or inside a value-preserving wrapper
// or parentheses whose one argument it is: String(x), new URL(x),
// encodeURI(x), (x || 'd'), (x as string). No other callee wraps a read. rest is what follows the expression: "", a port, a path.
// glue: see envReadTail.
func envHostRead(s string) (name, rest string, ok, glue bool) {
	if n, r, rok := envReadName(s); rok {
		rest, glue = envReadTail(r)
		return n, rest, true, glue
	}
	open := envWrapperRe.FindString(s)
	if open == "" {
		return "", "", false, false
	}
	end := balancedEnd(s, len(open)-1)
	if end < 0 {
		return "", "", false, false
	}
	inner := s[len(open):end]
	n, r, iok, g := envHostRead(inner)
	if !iok || (!g && strings.TrimSpace(r) != "") || commaAtTopLevel(inner) {
		return "", "", false, false
	}
	if g {
		return n, "", true, true
	}
	rest, glue = envReadTail(s[end+1:])
	return n, rest, true, glue
}

// commaAtTopLevel reports whether s holds a comma outside every bracket: a
// second argument of the call s is the argument list of. A wrapper preserves
// the value only of its one argument.
func commaAtTopLevel(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return false
			}
			depth--
		case ',':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// envReadEnclosed says whether the text written before an env read leaves it
// the value of the expression: every call still open there is a
// value-preserving wrapper (envWrapperRe) and the read is its one argument
// (after is the text that follows the read). `Number(`, `fetch(`,
// `path.join(a, ` and `new URL(x, base)` are not.
func envReadEnclosed(before, after string) bool {
	var opens []int
	for i := 0; i < len(before); i++ {
		switch before[i] {
		case '(':
			opens = append(opens, i)
		case ')':
			if len(opens) > 0 {
				opens = opens[:len(opens)-1]
			}
		}
	}
	if len(opens) > 0 && commaAtTopLevel(after) {
		return false
	}
	for k, o := range opens {
		callee := envCalleeRe.FindString(before[:o])
		if w := strings.Join(strings.Fields(callee), " "); w != "" && w != "String" && w != "new URL" && w != "encodeURI" {
			return false
		}
		until := len(before)
		if k+1 < len(opens) {
			until = opens[k+1] - len(envCalleeRe.FindString(before[:opens[k+1]]))
		}
		if strings.Trim(before[o+1:until], envTailSpace+"\"'`${") != "" {
			return false // the read is not the wrapper's first argument
		}
	}
	return true
}

// envCalleeRe reads the callee written right before an opening parenthesis.
var envCalleeRe = regexp.MustCompile(`(?:new\s+)?[A-Za-z_$][\w$.]*(?:<[^<>()]*>)?$`)

// balancedEnd gives the index of the bracket that closes the one at s[open],
// or -1.
func balancedEnd(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

const envTailClosers = "\"'`)]}"

// envTailSpace is the whitespace an expression may be wrapped with: a tail on
// the next line is the same tail.
const envTailSpace = " \t\r\n"

// envReadTail reads the expression written after an env read and returns what
// follows it in the address (rest: "", ":port…", "/path…", "?query…").
//
// Not glue — the read is still the whole host:
//   - the TypeScript non-null assertion `!`;
//   - a type assertion: ` as T`, ` satisfies T` (repeated);
//   - a method call or property access on the value: `.replace(…)`, `.trim()`,
//     `.length`, `.origin`, `[0]`;
//   - a default or any other operator with its right-hand side, to the end:
//     `|| 'x'`, `?? 'x'`, ` or "x"`, ` if c else "x"`, ` in y`, ` instanceof Y`;
//   - a concatenated path, query or port, with or without spaces around the
//     sign: `+'/v1'`, ` + '/v1'` (rest is the path).
//
// Glue — the text extends the HOST, and the target is a template:
//   - a second variable written right after it (`${A}${B}`);
//   - a suffix right after it or concatenated to it (`${A}-v2`, `${A}v2`,
//     `A+'-v2'`);
//   - dot-labels right after it whose last label is a top-level or internal
//     domain of the fixed list (`process.env.A.acme.com`, `${A}.internal`).
//
// A word needs whitespace before it to be an operator: the caller passes text
// whose whitespace is kept (cleanCallAddress, or source code). Whitespace is
// any of it, a line break included: a wrapped expression reads the same.
func envReadTail(tail string) (rest string, glue bool) {
	for {
		t := strings.TrimLeft(tail, envTailSpace)
		spaced := len(t) != len(tail)
		if t == "" {
			return "", false
		}
		switch c := t[0]; {
		case c == '+' && !strings.HasPrefix(t, "++") && !strings.HasPrefix(t, "+="):
			// A concatenation, with or without spaces around the sign. What is
			// concatenated decides: a path, query or port follows the host; a
			// "-suffix" or ".domain" extends it; anything else (a variable, a
			// word) is an operand the read does not depend on.
			// plusOperandKind reads the operand as the source wrote it; a
			// target whose quotes are already gone is judged by its first
			// character.
			switch plusOperandKind(t[1:]) {
			case plusGlue:
				return "", true
			case plusPath, plusPort:
				return strings.TrimLeft(t[1:], envTailSpace+"\"'`"), false
			}
			next := strings.TrimLeft(t[1:], envTailSpace+"\"'`")
			if next == "" {
				return "", false
			}
			switch next[0] {
			case '/', '?', '#', ':':
				return next, false
			case '-', '.':
				tail = next
				continue
			}
			return "", false
		case c == '/' || c == '#' || c == ':':
			return t, false
		case strings.IndexByte(envTailClosers, c) >= 0:
			// The closers of the read or of what wraps it (source text only):
			// what stands after them is judged as if they were not there.
			tail = t[1:]
			if spaced && !strings.HasPrefix(tail, " ") {
				tail = " " + tail
			}
			continue
		case c == '?' && !spaced && !strings.HasPrefix(t, "??") && !strings.HasPrefix(t, "?."):
			return t, false // a query string
		case c == '!' && !strings.HasPrefix(t, "!="):
			tail = t[1:]
			continue
		case (c == '(' || c == '[') && !spaced:
			end := balancedEnd(t, 0)
			if end < 0 {
				return "", false
			}
			tail = t[end+1:]
			continue
		case c == '.' || strings.HasPrefix(t, "?."):
			// The chain of dot-labels written here: a domain when its last
			// label is one, a member access otherwise.
			chain, last := t, ""
			for {
				m := envTailLabelRe.FindStringSubmatch(chain)
				if m == nil {
					break
				}
				last, chain = m[1], chain[len(m[0]):]
			}
			if last == "" {
				return "", !spaced // "X." and then no name
			}
			if strings.HasPrefix(chain, "(") {
				end := balancedEnd(chain, 0)
				if end < 0 {
					return "", false
				}
				tail = chain[end+1:]
				continue
			}
			if !spaced && (peerDomains[strings.ToLower(last)] || !envTailMemberRe.MatchString(last)) {
				return "", true
			}
			tail = chain
			continue
		case spaced && envTypeAssertRe.MatchString(t):
			tail = t[len(envTypeAssertRe.FindString(t)):]
			continue
		case spaced:
			return "", false // an operator and its right-hand side
		case c == '|' || c == '=' || c == '&' || c == '<' || c == '>' || c == '*' || c == ',' || c == ';' || c == '?' || c == '!' || c == '%' || c == '^':
			return "", false // an operator written without spaces
		}
		// Anything else stands right after the read: a second variable, a
		// suffix, a word.
		return "", true
	}
}

// envHostName is the name a call to an env variable with no known value goes
// by: the stem of the variable (BILLING_HOST → billing).
func envHostName(env string) string {
	if name, ok := envVarServiceName("${" + env + "}"); ok {
		return name
	}
	return strings.ToLower(env)
}

// peerAddressNamed reports whether an env variable's name ends in an address
// word with at least one word before it.
func peerAddressNamed(sym string) bool {
	for _, suf := range peerAddressSuffixes {
		if strings.HasSuffix(sym, suf) && len(sym) > len(suf) {
			return true
		}
	}
	return false
}
