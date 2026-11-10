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

var (
	peerSchemeRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*$`)
	peerHostLabelRe  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9\-]*[A-Za-z0-9])?$`)
	peerTLDRe        = regexp.MustCompile(`^[A-Za-z]{2,}$`)
	peerCamelHumpRe  = regexp.MustCompile(`[a-z][A-Z]`)
	peerPortRe       = regexp.MustCompile(`^[0-9]{1,5}$`)
	peerPascalRe     = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	peerHyphenatedRe = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)+$`)
	peerTitleWordsRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*(?: [A-Z][A-Za-z0-9]*)+$`)
)

// networkPeer answers one question for every fact kind that can mint an
// external_system: can the target name something a service talks to over the
// network? It is the only place that decides it. why says what the name is
// instead when the answer is no.
//
// Yes:
//   - a URL (it has a scheme and a host);
//   - localhost, an IP address, a name with a port ("tom-api:3001"), or a
//     dot-separated host whose last label is letters ("api.openai.com",
//     "moj-serwis.fly.dev", "tom-api.internal"), with or without a path;
//   - a name the graph or the configuration already knows: a service, an alias,
//     a config host, a scan.yaml alias, an infra node, a config or env symbol
//     the config pass has a value for;
//   - an env variable that says by its name that it holds an address
//     (NOTIFY_SVC_URL) and names a service by more than one word: the variable
//     is how another repository's service is written in code;
//   - for calls_service only: a class-shaped name (ExternalPaymentGateway) or a
//     hyphenated lower-case name (pricing-api) that the file neither imports
//     nor defines.
//
// No: a name ending in a source file extension (scenario.js, lib/run.js); a
// dotted name that is a member access (deps.fetchStatus, this.client,
// config.baseUrl, anything the file uses as one); a class the file imports or
// defines (GoogleGenAI from a package); a bare identifier (fetchDraft,
// QA_API_SH); a bare word in an http_call (auto-base).
func networkPeer(kind, target string, k peerKnowledge) (ok bool, why string) {
	t := strings.TrimSpace(target)
	if kind == peerHTTPCall {
		t = cleanCallTarget(t)
	}
	if t == "" {
		return false, "the target is empty"
	}
	resolves := func(n string) bool { return n != "" && k.resolves != nil && k.resolves(n) }

	// A URL.
	if i := strings.Index(t, "://"); i > 0 && peerSchemeRe.MatchString(t[:i]) {
		host := peerHostOf(t[i+3:])
		if host == "" {
			return false, "the address has a scheme and no host"
		}
		if peerEnvShaped(host) {
			return peerEnvSymbol(host, k)
		}
		if strings.ContainsAny(host, "${}()[]<>|,;") {
			return false, "the host of the address is an expression, not a name"
		}
		return true, ""
	}

	if resolves(t) {
		return true, ""
	}
	host := t
	if kind == peerHTTPCall || strings.ContainsAny(t, "/:") {
		host = peerHostOf(t)
	}
	if resolves(host) {
		return true, ""
	}
	if peerEnvShaped(t) || peerEnvShaped(host) {
		return peerEnvSymbol(host, k)
	}
	if k.configSymbol != nil && (k.configSymbol(t) || k.configSymbol(host)) {
		return true, ""
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return true, ""
	}
	// A file: by its own name, or by the path it is written with.
	if ext := strings.ToLower(path.Ext(strings.SplitN(t, "?", 2)[0])); peerFileExt[ext] && !peerDottedHost(host) {
		return false, "the name is a file (" + ext + "), not a host"
	}
	if peerFileExt[strings.ToLower(path.Ext(host))] {
		return false, "the name is a file (" + strings.ToLower(path.Ext(host)) + "), not a host"
	}

	if strings.Contains(host, ".") {
		labels := strings.Split(host, ".")
		if peerLocalReceivers[labels[0]] {
			return false, "a member of " + labels[0] + ", not a host"
		}
		if !peerDottedHost(host) {
			return false, "a dotted identifier path, not a host"
		}
		if k.file.source != "" && peerUsedAsMember(k.file.source, host) {
			return false, "the file uses this name as a member access, not as a host"
		}
		return true, ""
	}

	// One word with a port is an address ("tom-api:3001", "notifications:3005/push").
	if rest := strings.TrimPrefix(t, host); strings.HasPrefix(rest, ":") && peerHostLabelRe.MatchString(host) {
		port := rest[1:]
		if j := strings.IndexAny(port, "/?#"); j >= 0 {
			port = port[:j]
		}
		if peerPortRe.MatchString(port) {
			return true, ""
		}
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

// peerDottedHost reports whether every label of a dotted name is a host label
// and the last one could be a top-level domain. A label with a camel hump
// ("fetchStatus") or an underscore is an identifier.
func peerDottedHost(host string) bool {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !peerHostLabelRe.MatchString(l) || peerCamelHumpRe.MatchString(l) {
			return false
		}
	}
	return peerTLDRe.MatchString(labels[len(labels)-1])
}

// peerEnvShaped reports whether a name is an env variable or a template that
// holds one: ${X}, $X, process.env.X, X_Y.
func peerEnvShaped(name string) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	if strings.HasPrefix(n, "$") || strings.HasPrefix(n, "{") {
		return true
	}
	for _, w := range []string{"process.env.", "import.meta.env.", "os.environ.", "ENV."} {
		if strings.HasPrefix(n, w) {
			return true
		}
	}
	return envVarRe.MatchString(n) && strings.Contains(n, "_")
}

// peerEnvSymbol decides an env-shaped name: the config pass has its value, or
// the service it is named after is known, or the variable says it holds an
// address and names a service by more than one word.
func peerEnvSymbol(name string, k peerKnowledge) (bool, string) {
	sym := strings.TrimSpace(name)
	for _, pre := range []string{"${", "$", "{"} {
		sym = strings.TrimPrefix(sym, pre)
	}
	sym = strings.TrimSuffix(sym, "}")
	if j := strings.Index(sym, ":-"); j > 0 {
		sym = sym[:j]
	}
	for _, w := range []string{"process.env.", "import.meta.env.", "os.environ.", "ENV.", "env."} {
		sym = strings.TrimPrefix(sym, w)
	}
	sym = strings.TrimSpace(sym)
	if k.configSymbol != nil && k.configSymbol(sym) {
		return true, ""
	}
	derived, ok := envVarServiceName(name)
	if !ok {
		return false, "a configuration symbol with no value in the repository's config files"
	}
	if k.resolves != nil && k.resolves(derived) {
		return true, ""
	}
	if envVarRe.MatchString(sym) {
		tokens := strings.Split(sym, "_")
		if len(tokens) > 1 && envVarSuffixNoise[tokens[len(tokens)-1]] && strings.Contains(derived, "-") {
			return true, ""
		}
	}
	return false, "a configuration symbol with no value in the repository's config files"
}

// peerUsedAsMember reports whether the file uses a dotted name in code
// (`axios.get(...)`, `${client.base}`) and nowhere as a host literal
// ('https://api.x.com', "api.x.com").
func peerUsedAsMember(source, name string) bool {
	member := false
	for from := 0; ; {
		i := strings.Index(source[from:], name)
		if i < 0 {
			break
		}
		i += from
		from = i + len(name)
		var before, after byte = ' ', ' '
		if i > 0 {
			before = source[i-1]
		}
		if from < len(source) {
			after = source[from]
		}
		if peerWordByte(after) || after == '-' {
			continue // a longer name
		}
		switch {
		case before == '/' || before == '\'' || before == '"' || before == '`' || before == '@':
			return false // written as an address
		case peerWordByte(before) || before == '.' || before == '-' || before == '$':
			continue // the tail of a longer name
		default:
			member = true
		}
	}
	return member
}

func peerWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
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
