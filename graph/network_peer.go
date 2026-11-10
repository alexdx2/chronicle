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
)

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
// string (postgres, redis, amqp, s3) or a mail address is not a call.
var peerCallSchemes = map[string]bool{
	"http": true, "https": true, "ws": true, "wss": true, "grpc": true, "grpcs": true,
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
	// "scheme://" or "scheme:" followed by something that is not a port.
	peerSchemeRe     = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.\-]*):(?://|[^0-9/])`)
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
	t := strings.TrimSpace(target)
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

	// An address with a scheme.
	if m := peerSchemeRe.FindStringSubmatch(t); m != nil {
		scheme, rest := strings.ToLower(m[1]), t[len(m[1])+1:]
		if !peerCallSchemes[scheme] || !strings.HasPrefix(rest, "//") {
			return false, "the scheme " + scheme + " is not one a service is called through"
		}
		host := peerHostOf(rest[2:])
		switch {
		case host == "":
			return false, "the address has a scheme and no host"
		case resolves(host):
			return true, ""
		case strings.ContainsAny(host, "${}()[]<>|,;"):
			if sym, isEnv := peerEnvName(host); isEnv {
				return peerEnvSymbol(kind, sym, k)
			}
			return false, "the host of the address is an expression, not a name"
		case strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")) != nil:
			return true, ""
		case peerLocalReceivers[strings.SplitN(host, ".", 2)[0]]:
			return false, "a member of " + strings.SplitN(host, ".", 2)[0] + ", not a host"
		case !peerLowerDNS(host):
			return false, "the host of the address is an identifier, not a host name"
		case !strings.Contains(host, ".") && peerPlaceholderHosts[host]:
			return false, "the host of the address is a placeholder (" + host + ")"
		}
		return true, ""
	}

	host := t
	if kind == peerHTTPCall || strings.ContainsAny(t, "/:") {
		host = peerHostOf(t)
	}
	if resolves(host) {
		return true, ""
	}
	if k.configSymbol != nil && (k.configSymbol(t) || k.configSymbol(host)) {
		return true, ""
	}
	if sym, isEnv := peerEnvName(host); isEnv {
		return peerEnvSymbol(kind, sym, k)
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return true, ""
	}
	// A file: by its own name, or by the path it is written with.
	if ext := strings.ToLower(path.Ext(host)); peerFileExt[ext] {
		return false, "the name is a file (" + ext + "), not a host"
	}
	hasPort := peerHasPort(t, host)
	dotted := strings.Contains(host, ".")
	if ext := strings.ToLower(path.Ext(strings.SplitN(t, "?", 2)[0])); peerFileExt[ext] && !(dotted && peerLowerDNS(host) && (hasPort || peerKnownDomain(host))) {
		return false, "the name is a file (" + ext + "), not a host"
	}

	if dotted {
		if first := strings.SplitN(host, ".", 2)[0]; peerLocalReceivers[first] {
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
		name := host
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

// peerHasPort reports whether the target writes a numeric port after its host.
func peerHasPort(t, host string) bool {
	i := strings.Index(t, host)
	if i < 0 || host == "" {
		return false
	}
	rest := t[i+len(host):]
	if !strings.HasPrefix(rest, ":") {
		return false
	}
	port := rest[1:]
	if j := strings.IndexAny(port, "/?#"); j >= 0 {
		port = port[:j]
	}
	return peerPortRe.MatchString(port)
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

// peerHostOf cuts the host out of "user@host:port/path?query".
func peerHostOf(s string) string {
	if strings.HasPrefix(s, "${") || strings.HasPrefix(s, "{") {
		// A template: the host is the whole placeholder.
		if j := strings.Index(s, "}"); j > 0 {
			return s[:j+1]
		}
	}
	if j := strings.IndexAny(s, "/?#"); j >= 0 {
		s = s[:j]
	}
	if j := strings.LastIndex(s, "@"); j >= 0 {
		s = s[j+1:]
	}
	if strings.HasPrefix(s, "[") { // [::1]:8080
		if j := strings.Index(s, "]"); j > 0 {
			return s[:j+1]
		}
	}
	if j := strings.LastIndex(s, ":"); j > 0 && peerPortRe.MatchString(s[j+1:]) {
		s = s[:j]
	} else if j := strings.Index(s, ":"); j > 0 && strings.Count(s, ":") == 1 {
		s = s[:j]
	}
	return s
}

// peerEnvName reads an env variable out of a host position: NAME itself (all
// caps with an underscore), ${NAME}, $NAME, process.env.NAME, env.NAME,
// os.environ[NAME], os.getenv(NAME). Quotes are already gone (cleanCallTarget).
func peerEnvName(host string) (string, bool) {
	n := strings.TrimSpace(host)
	if strings.HasPrefix(n, "${") && strings.HasSuffix(n, "}") {
		n = strings.TrimSpace(n[2 : len(n)-1])
		if j := strings.Index(n, ":-"); j > 0 {
			n = n[:j]
		}
	} else if strings.HasPrefix(n, "$") {
		n = n[1:]
	}
	n = strings.NewReplacer(`"`, "", `'`, "").Replace(n)
	for _, w := range []string{"process.env.", "import.meta.env.", "os.environ.", "ENV.", "env."} {
		n = strings.TrimPrefix(n, w)
	}
	for _, w := range []string{"process.env[", "os.environ[", "ENV[", "os.getenv(", "System.getenv("} {
		if strings.HasPrefix(n, w) && len(n) > len(w)+1 {
			n = n[len(w) : len(n)-1]
		}
	}
	if envVarRe.MatchString(n) && strings.Contains(n, "_") {
		return n, true
	}
	return "", false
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
	for _, suf := range peerAddressSuffixes {
		if strings.HasSuffix(sym, suf) && len(sym) > len(suf) {
			return true, ""
		}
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
