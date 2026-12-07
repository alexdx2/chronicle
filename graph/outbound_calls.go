package graph

import (
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/verify"
)

// Outbound calls (spec W2a): what makes a fact a call site, what a config
// default host is worth as a name, and which text of the caller file vouches
// for a call.

// notCallSiteSegments are directory names whose files hold test doubles and
// sample data, never code that calls a service at run time.
var notCallSiteSegments = map[string]bool{
	"fixtures": true, "fixture": true, "__fixtures__": true, "mocks": true, "mock": true, "__mocks__": true,
	"testdata": true, "test-data": true, "test_data": true, "stubs": true, "__snapshots__": true,
}

// notCallSiteExts are config and data files: they hold addresses (the config
// evidence row), never a call.
var notCallSiteExts = map[string]bool{
	".json": true, ".yml": true, ".yaml": true, ".toml": true, ".properties": true, ".ini": true, ".cfg": true,
	".env": true, ".example": true, ".sample": true, ".dist": true, ".template": true, ".tpl": true, ".xml": true, ".md": true,
}

// isNonCallSiteFile says whether a file can hold a call site at all. Test code
// is what the scan already classifies as the tests layer (LayerOf), plus the
// fixture and mock directories and the test-class naming of Java, C#, Ruby and
// PHP; `.env*`, `*.example` and config files contribute addresses.
func isNonCallSiteFile(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	if LayerOf(p) == LayerTests {
		return true
	}
	low := strings.ToLower(p)
	for _, seg := range strings.Split(path.Dir(low), "/") {
		if notCallSiteSegments[seg] {
			return true
		}
	}
	base := path.Base(low)
	ext := path.Ext(base)
	if base == ".env" || strings.HasPrefix(base, ".env.") || notCallSiteExts[ext] ||
		strings.HasPrefix(base, "docker-compose") || strings.HasPrefix(base, "compose.") ||
		strings.HasPrefix(base, "dockerfile") {
		return true
	}
	stem := strings.TrimSuffix(path.Base(p), path.Ext(p))
	switch ext {
	case ".java", ".kt", ".kts", ".scala", ".groovy", ".cs", ".php", ".rb", ".swift":
		for _, suf := range []string{"Test", "Tests", "IT", "ITCase", "Spec", "Specs"} {
			if len(stem) > len(suf) && strings.HasSuffix(stem, suf) && stem[len(stem)-len(suf)-1] != '_' {
				return true
			}
		}
		if strings.HasSuffix(stem, "_spec") || strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "Mock") || strings.HasPrefix(stem, "Fake") {
			return true
		}
	case ".py":
		if strings.HasPrefix(stem, "test_") || strings.HasSuffix(stem, "_test") || stem == "conftest" {
			return true
		}
	}
	return strings.Contains(stem, ".mock") || strings.Contains(stem, ".stub") || strings.HasSuffix(stem, "_mock")
}

// isLoopbackHost says a host is a development default or a documentation
// address: it names no service.
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	switch h {
	case "", "localhost", "0.0.0.0", "::1", "::", "host.docker.internal", "host.containers.internal", "gateway.docker.internal",
		"example.com", "example.org", "example.net":
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	for _, suf := range []string{".localhost", ".test", ".local", ".example", ".invalid", ".example.com", ".example.org", ".example.net"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	return false
}

// genericAddressWords end a config key that holds an address; they are not the
// name of the service the address points at.
var genericAddressWords = map[string]bool{
	"url": true, "uri": true, "host": true, "hostname": true, "base": true, "baseurl": true, "baseuri": true, "endpoint": true,
	"addr": true, "address": true, "server": true, "origin": true, "root": true, "api": false,
	"services": true, "clients": true, "service": true, "client": true,
}

var camelSplitRe = regexp.MustCompile(`[A-Z]+[a-z0-9]*|[a-z0-9]+`)

// calleeNameFromConfigKey names the service an address key points at:
// FLEET_URL, clients.fleet-url, Services:Fleet:Url and FleetServiceUrl are all
// "fleet". "" when the key says nothing but "url".
func calleeNameFromConfigKey(key string) string {
	segs := regexp.MustCompile(`[:.\[\]'"/]+`).Split(strings.TrimSpace(key), -1)
	for i := len(segs) - 1; i >= 0; i-- {
		var toks []string
		for _, part := range strings.FieldsFunc(segs[i], func(r rune) bool { return r == '_' || r == '-' || r == ' ' }) {
			for _, w := range camelSplitRe.FindAllString(part, -1) {
				toks = append(toks, strings.ToLower(w))
			}
		}
		for len(toks) > 0 && genericAddressWords[toks[len(toks)-1]] {
			toks = toks[:len(toks)-1]
		}
		if len(toks) == 0 {
			continue
		}
		// build-time prefixes of front-end env variables name no service
		for _, pre := range [][]string{{"vite"}, {"next", "public"}, {"react", "app"}, {"nuxt", "public"}, {"expo", "public"}, {"public"}, {"vue", "app"}} {
			if len(toks) > len(pre) && strings.Join(toks[:len(pre)], "-") == strings.Join(pre, "-") {
				toks = toks[len(pre):]
				break
			}
		}
		if toks[0] == "api" && len(toks) > 1 {
			toks = toks[1:]
		}
		if name := strings.Join(toks, "-"); name != "" {
			return name
		}
	}
	return ""
}

// nameLoopbackDefault gives a call whose host came from a config key with a
// loopback or development default the name of the key: the default is where
// the service runs on a laptop, not who it is. The path stays, and the config
// evidence row still cites the default.
func nameLoopbackDefault(t httpTarget) httpTarget {
	if t.cfg == nil || t.unresolved != nil || t.target == "" || !isLoopbackHost(t.cfg.Host) {
		return t
	}
	name := calleeNameFromConfigKey(t.cfg.Key)
	if name == "" {
		return t
	}
	u, err := url.Parse(strings.TrimSpace(cleanCallTarget(t.target)))
	if err != nil || u.Host == "" || !isLoopbackHost(u.Hostname()) {
		return t
	}
	u.Host = name
	t.target = u.String()
	return t
}

// callAnchor chooses the text of the caller file that vouches for a call and
// the line it stands on. The config key of a call whose base lives in an
// application.yml is not in the caller; the path literal is, or the call
// expression that spends a constant. Order: the whole path on a line that also
// holds the call verb, the whole path, the call verb in a line that looks like
// an HTTP call, the longest leading run of the path, its last segment.
// ok is false when the source cannot be read or nothing in it matches; the
// caller keeps what it had.
func (g *Graph) callAnchor(filePath string, fact Fact, method, pathLit string) (sub string, line int, ok bool) {
	src, rok := g.readSourceForConfig(filePath)
	if !rok {
		return "", 0, false
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	claimed := g.callClaims[filePath]
	if claimed == nil {
		claimed = map[int]bool{}
		if g.callClaims == nil {
			g.callClaims = map[string]map[int]bool{}
		}
		g.callClaims[filePath] = claimed
	}
	hits := func(needle string) []int {
		var out []int
		if needle == "" {
			return nil
		}
		for i, l := range lines {
			if verify.ContainsToken(l, needle) {
				out = append(out, i)
			}
		}
		return out
	}
	verb := callVerbRe(method)
	verbLine := func(i int) bool { return verb != nil && verb.MatchString(lines[i]) }
	pick := func(idx []int, prefer func(int) bool) int {
		best := -1
		for _, i := range idx {
			if prefer != nil && !prefer(i) {
				continue
			}
			if fact.Line > 0 && i+1 == fact.Line {
				return i
			}
			if best < 0 || (claimed[best] && !claimed[i]) {
				best = i
			}
		}
		return best
	}
	finish := func(i int, needle string) (string, int, bool) {
		claimed[i] = true
		sub := needle
		if len(hits(needle)) > 1 {
			if t := strings.TrimSpace(lines[i]); t != "" && len(hits(t)) == 1 {
				sub = t
			}
		}
		return sub, i + 1, true
	}

	if pathLit != "" {
		h := hits(pathLit)
		if i := pick(h, verbLine); i >= 0 {
			return finish(i, pathLit)
		}
		if i := pick(h, nil); i >= 0 {
			return finish(i, pathLit)
		}
	}
	// The call verb on a line (or beside lines) that look like an HTTP call.
	if verb != nil {
		var cand []int
		for i := range lines {
			if verbLine(i) && httpCallish(lines, i) {
				cand = append(cand, i)
			}
		}
		if i := pick(cand, func(i int) bool { return !claimed[i] }); i >= 0 {
			needle := strings.TrimSpace(verb.FindString(lines[i]))
			if needle != "" {
				return finish(i, needle)
			}
		}
	}
	for _, run := range pathRuns(pathLit) {
		if i := pick(hits(run), nil); i >= 0 {
			return finish(i, run)
		}
	}
	return "", 0, false
}

// callVerbRe matches the HTTP method used as a call: .get(, Get(, ->post(,
// HttpMethod.PATCH, "DELETE". nil for a method that is not an HTTP verb.
func callVerbRe(method string) *regexp.Regexp {
	m := strings.ToLower(strings.TrimSpace(method))
	switch m {
	case "get", "post", "put", "patch", "delete", "head", "options":
	case "":
		m = "get"
	default:
		return nil
	}
	return regexp.MustCompile(`(?i)(?:[.>:]\s*` + m + `\s*(?:<[^>()]*>)?\s*\(|\b(?:Http)?Method\.` + m + `\b|["']` + m + `["'])`)
}

var httpCallishRe = regexp.MustCompile(`(?i)client|http|rest|uri\(|url|request|fetch|axios|resty|guzzle|faraday|webclient|retrofit|session|requests\.|api`)

// httpCallish says a line, or one next to it, talks about an HTTP client: a
// bare `.get(` on a map is not a call.
func httpCallish(lines []string, i int) bool {
	for j := i - 2; j <= i+2; j++ {
		if j >= 0 && j < len(lines) && httpCallishRe.MatchString(lines[j]) {
			return true
		}
	}
	return false
}

// pathRuns are the runs of segments of a path that a caller may spell out when
// the rest is composed from constants: the leading runs, longest first, then
// the last segment. Each is at least 4 characters and holds a concrete segment.
func pathRuns(p string) []string {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") {
		return nil
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	concrete := func(s string) bool { return s != "" && !strings.ContainsAny(s[:1], "{:[$") }
	var out []string
	for n := len(segs) - 1; n >= 1; n-- {
		run := "/" + strings.Join(segs[:n], "/")
		for _, s := range segs[:n] {
			if concrete(s) {
				if len(run) >= 4 {
					out = append(out, run)
				}
				break
			}
		}
	}
	if last := segs[len(segs)-1]; concrete(last) && len(last) >= 3 {
		out = append(out, "/"+last)
	}
	return out
}

// sourceHas says the file holds text as a whole token on some line.
func (g *Graph) sourceHas(filePath, text string) (found, readable bool) {
	src, ok := g.readSourceForConfig(filePath)
	if !ok {
		return false, false
	}
	if text == "" {
		return false, true
	}
	for _, l := range strings.Split(src, "\n") {
		if verify.ContainsToken(l, text) || verify.ContainsToken(strings.ToLower(l), strings.ToLower(text)) {
			return true, true
		}
	}
	return false, true
}

// anchorCall keeps the evidence text of a call when the caller file holds it
// and otherwise (the text was a config key that lives elsewhere, or the file
// composes the path from constants) picks the call line's own text. line is
// 0 when no line is known; the verifier then finds it. A path found in the
// file is cited at the line the call stands on, and a context the line does
// not carry ("fetch" on `.post(`) is dropped: it would send the verifier to
// the first line that merely mentions a segment of the path.
func (g *Graph) anchorCall(filePath string, fact Fact, method, pathLit, sub, ctx string) (string, string, int) {
	found, readable := g.sourceHas(filePath, sub)
	if !readable || (found && sub != pathLit) {
		return sub, ctx, fact.Line
	}
	a, line, ok := g.callAnchor(filePath, fact, method, pathLit)
	if !ok {
		return sub, ctx, fact.Line
	}
	if found && a == sub && ctx != "" {
		if src, ok := g.readSourceForConfig(filePath); ok {
			if ls := strings.Split(src, "\n"); line-1 < len(ls) && strings.Contains(ls[line-1], ctx) {
				return a, ctx, line
			}
		}
	}
	return a, "", line
}

// fileBase is the base address of a call whose target is a path only, as the
// caller file (or the config table it points at) gives it.
type fileBase struct {
	target string       // scheme://host[:port], no path
	cfg    *ConfigEntry // the config entry the address came from, nil for a literal
}

var (
	// clientBaseDeclRes find where a client of the file is given its base:
	// axios.create({baseURL: X}), ky/got prefixUrl, httpx base_url=X, a
	// requests.Session subclass's self.base_url = X, Guzzle 'base_uri' => X,
	// resty SetBaseURL(X), Http::baseUrl(X), WebClient/RestClient/Retrofit
	// .baseUrl(X), Faraday.new(url: X), url.JoinPath(X, ...), new Uri(X).
	clientBaseDeclRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:base_?url|prefix_?url|base_?uri|host_?url)\s*[:=]\s*`),
		regexp.MustCompile(`(?i)['"](?:base_?uri|base_?url)['"]\s*(?:=>|:)\s*`),
		regexp.MustCompile(`(?i)(?:\.|::|->)\s*(?:SetBaseURL|SetHostURL|baseUrl|withBaseUrl|prefixUrl)\s*\(\s*`),
		regexp.MustCompile(`Faraday\.new\(\s*(?::url\s*=>\s*|url:\s*)?`),
		regexp.MustCompile(`\bJoinPath\(\s*`),
		regexp.MustCompile(`\bBaseAddress\s*=\s*new Uri\(\s*`),
	}
	identExprRe = regexp.MustCompile(`^(?:this\.|self\.)?[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*$`)
)

// exprAt reads the expression that starts at src[off]: up to the first comma,
// closing bracket, semicolon or line end outside brackets and quotes.
func exprAt(src string, off int) string {
	depth := 0
	var quote byte
	i := off
	for ; i < len(src) && i < off+400; i++ {
		c := src[i]
		switch {
		case quote != 0:
			if c == quote && src[i-1] != '\\' {
				quote = 0
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			if depth == 0 {
				return strings.TrimSpace(src[off:i])
			}
			depth--
		case depth == 0 && (c == ',' || c == ';' || c == '\n'):
			return strings.TrimSpace(src[off:i])
		}
	}
	return strings.TrimSpace(src[off:i])
}

// resolveBaseExpr reads one base expression: a literal address, a config or
// env symbol the table knows, or a name the file assigns one of those to.
func (g *Graph) resolveBaseExpr(filePath, src, expr string, depth int) (fileBase, bool) {
	e := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(expr), "!"))
	if e == "" {
		return fileBase{}, false
	}
	if len(e) >= 2 && (e[0] == '"' || e[0] == '\'' || e[0] == '`') && e[len(e)-1] == e[0] && !strings.Contains(e[1:len(e)-1], "${") {
		lit := e[1 : len(e)-1]
		if clean, _, ok := SanitizeConfigURL(lit); ok {
			return fileBase{target: strings.TrimRight(clean, "/")}, true
		}
		return fileBase{}, false
	}
	if g.domainConfig != nil {
		if _, _, ce, ok := g.domainConfig.ResolveSymbol(filePath, e); ok {
			return fileBase{target: ce.URL, cfg: &ce}, true
		}
	}
	if g.domainConfig != nil && identExprRe.MatchString(e) && strings.Contains(e, ".") {
		// cfg.pricingUrl, props.telemetryUrl: the property of a config object
		// is the entry whose key ends with it, when exactly one does.
		if ce, ok := g.domainConfig.propertyEntry(filePath, e[strings.LastIndex(e, ".")+1:]); ok {
			return fileBase{target: ce.URL, cfg: &ce}, true
		}
	}
	if depth < 2 && identExprRe.MatchString(e) {
		name := regexp.QuoteMeta(strings.TrimPrefix(strings.TrimPrefix(e, "this."), "self."))
		re := regexp.MustCompile(`(?m)(?:^|[\s.(,])` + name + `\s*(?::\s*[\w<>\[\]?|. ]+)?\s*(?::=|=)\s*`)
		if m := re.FindStringIndex(src); m != nil {
			if v := exprAt(src, m[1]); v != "" && v != e {
				return g.resolveBaseExpr(filePath, src, v, depth+1)
			}
		}
	}
	return fileBase{}, false
}

// fileClientBase finds the base a path-only call goes through when the caller
// file configures it: a client built with a base address, or a wrapper called
// with the base as the argument before the path
// (`apiFetch(cfg.pricingUrl, "/v1/quotes/" + id)`). The base must resolve to a
// literal address or an entry of the config table; a base that is computed
// at run time resolves to nothing.
func (g *Graph) fileClientBase(filePath, rest string) (fileBase, bool) {
	if g.domainConfig == nil && !strings.Contains(rest, "/") {
		return fileBase{}, false
	}
	src, ok := g.readSourceForConfig(filePath)
	if !ok {
		return fileBase{}, false
	}
	type cand struct {
		off  int
		expr string
	}
	var cands []cand
	for _, re := range clientBaseDeclRes {
		for _, m := range re.FindAllStringIndex(src, -1) {
			cands = append(cands, cand{m[0], exprAt(src, m[1])})
		}
	}
	// wrapper(base, "/path…")
	if lead := pathLead(rest); lead != "" {
		re := regexp.MustCompile("([A-Za-z_$][\\w$.\\[\\]'\"]*)\\s*,\\s*[`'\"]" + regexp.QuoteMeta(lead))
		for _, m := range re.FindAllStringSubmatchIndex(src, -1) {
			cands = append(cands, cand{m[0], src[m[2]:m[3]]})
		}
	}
	sortCands := func() {
		for i := 1; i < len(cands); i++ {
			for j := i; j > 0 && cands[j].off < cands[j-1].off; j-- {
				cands[j], cands[j-1] = cands[j-1], cands[j]
			}
		}
	}
	sortCands()
	for _, c := range cands {
		if b, ok := g.resolveBaseExpr(filePath, src, c.expr, 0); ok {
			return b, true
		}
	}
	return fileBase{}, false
}

// pathLead is the first concrete segment run of a path, enough to find the
// literal that spells it ("/api/v1/users/{id}" -> "/api/v1").
func pathLead(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	var lead []string
	for _, s := range segs {
		if s == "" || strings.ContainsAny(s[:1], "{:[$") {
			break
		}
		lead = append(lead, s)
		if len(lead) == 2 {
			break
		}
	}
	if len(lead) == 0 {
		return ""
	}
	return "/" + strings.Join(lead, "/")
}

func normKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// propertyEntry finds the one config entry whose key ends with the property of
// a config object read in code, letters and digits only compared
// (telemetryUrl, telemetry.url and TELEMETRY_URL are one key).
func (c *ConfigHosts) propertyEntry(filePath, prop string) (ConfigEntry, bool) {
	want := normKey(prop)
	if len(want) < 4 {
		return ConfigEntry{}, false
	}
	var found []ConfigEntry
	for _, e := range c.Entries {
		if e.URL == "" || e.Channel != "" {
			continue
		}
		if k := normKey(e.Key); k == want || strings.HasSuffix(k, want) {
			found = append(found, e)
		}
	}
	if len(found) == 0 {
		return ConfigEntry{}, false
	}
	// several entries with one address (the same key in .env and compose) are one
	for _, e := range found[1:] {
		if e.URL != found[0].URL {
			return ConfigEntry{}, false
		}
	}
	return found[0], true
}

// IsNonCallSiteFile is isNonCallSiteFile for the scan: a test, fixture, mock,
// .env / .example or config file is no call site.
func IsNonCallSiteFile(p string) bool { return isNonCallSiteFile(p) }
