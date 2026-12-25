package graph

import (
	"net"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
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
	if isTestDoubleFile(p) {
		return true
	}
	low := strings.ToLower(p)
	base := path.Base(low)
	ext := path.Ext(base)
	if base == ".env" || strings.HasPrefix(base, ".env.") || notCallSiteExts[ext] ||
		strings.HasPrefix(base, "docker-compose") || strings.HasPrefix(base, "compose.") ||
		strings.HasPrefix(base, "dockerfile") {
		return true
	}
	return false
}

// IsTestFile says a file is test code or a test double.
func IsTestFile(p string) bool { return isTestDoubleFile(p) }

// isTestDoubleFile says a file is test code or a test double: the tests layer,
// a test path of the lexicon, a fixture, mock, stub or testdata directory, and
// the test-class and mock naming of Java, C#, Ruby, PHP and Python. One rule
// for everything that asks whether a file can hold production code (call sites,
// producer calls).
func isTestDoubleFile(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	if LayerOf(p) == LayerTests || lexicon.Default().IsTestPath(p) {
		return true
	}
	low := strings.ToLower(p)
	for _, seg := range strings.Split(path.Dir(low), "/") {
		if notCallSiteSegments[seg] {
			return true
		}
	}
	ext := path.Ext(low)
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

// addressWordsLongestFirst are the words genericAddressWords knows, longest first.
var addressWordsLongestFirst = func() []string {
	var ws []string
	for w, generic := range genericAddressWords {
		if generic {
			ws = append(ws, w)
		}
	}
	sort.Slice(ws, func(i, j int) bool {
		if len(ws[i]) != len(ws[j]) {
			return len(ws[i]) > len(ws[j])
		}
		return ws[i] < ws[j]
	})
	return ws
}()

// splitAddressRun reads one word of a key: an upper-case run that ends in a
// word that only says "address" is that word and what stands before it
// (ScadaAPIURL: the run APIURL is api and url; BillingHTTPURL: http and url).
// Any other word is itself, lower-cased.
func splitAddressRun(w string) []string {
	lw := strings.ToLower(w)
	if len(w) < 4 || strings.ToUpper(w) != w || genericAddressWords[lw] {
		return []string{lw}
	}
	var tail []string
	for {
		cut := false
		for _, word := range addressWordsLongestFirst {
			if len(lw) >= len(word)+2 && strings.HasSuffix(lw, word) {
				tail = append([]string{word}, tail...)
				lw = lw[:len(lw)-len(word)]
				cut = true
				break
			}
		}
		if !cut {
			break
		}
	}
	return append([]string{lw}, tail...)
}

// calleeNameFromConfigKey names the service an address key points at:
// FLEET_URL, clients.fleet-url, Services:Fleet:Url and FleetServiceUrl are all
// "fleet". "" when the key says nothing but "url".
func calleeNameFromConfigKey(key string) string {
	segs := regexp.MustCompile(`[:.\[\]'"/]+`).Split(strings.TrimSpace(key), -1)
	for i := len(segs) - 1; i >= 0; i-- {
		var toks []string
		for _, part := range strings.FieldsFunc(segs[i], func(r rune) bool { return r == '_' || r == '-' || r == ' ' }) {
			for _, w := range camelSplitRe.FindAllString(part, -1) {
				toks = append(toks, splitAddressRun(w)...)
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

// liveFile is the lexical model of a source file, read once per resolve.
func (g *Graph) liveFile(filePath string) *lexis.File {
	if f, ok := g.liveCache[filePath]; ok {
		return f
	}
	src, ok := g.readSourceForConfig(filePath)
	var f *lexis.File
	if ok {
		f = lexis.ScanLex(filePath, []byte(src), nil)
	}
	if g.liveCache == nil {
		g.liveCache = map[string]*lexis.File{}
	}
	g.liveCache[filePath] = f
	return f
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
