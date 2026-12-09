package headless

import (
	"bytes"
	"encoding/json"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/internal/srccomment"
	"github.com/alexdx2/chronicle-core/verify"
)

var (
	compiledSanitizeRegexMu sync.RWMutex
	compiledSanitizeRegex   = map[string]*regexp.Regexp{}
)

func getSanitizeRegex(pattern string) (*regexp.Regexp, error) {
	compiledSanitizeRegexMu.RLock()
	re, ok := compiledSanitizeRegex[pattern]
	compiledSanitizeRegexMu.RUnlock()
	if ok {
		return re, nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	compiledSanitizeRegexMu.Lock()
	compiledSanitizeRegex[pattern] = re
	compiledSanitizeRegexMu.Unlock()
	return re, nil
}

// manifestFile reports whether path is a package/build manifest, the only kind
// of file the fact schema lets emit declares_service and dependency.
func manifestFile(path string) bool {
	return manifestFileWithRules(path, nil)
}

// manifestFileWithRules is manifestFile plus the manifest names a pack
// declares. A pack may add a manifest the built-in list and the deps pass do
// not know; it may not widen what deps.IsManifest already owns (the dependency
// pass reads those, and declares_service from them stays the built-in list's
// call), so such a name is ignored here.
func manifestFileWithRules(path string, packManifests []string) bool {
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "package.json", "go.mod", "pyproject.toml", "setup.py", "setup.cfg", "pipfile", "pom.xml",
		"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "cargo.toml",
		"composer.json", "gemfile", "mix.exs", "directory.packages.props":
		return true
	}
	if strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".csproj", ".fsproj", ".vbproj":
		return true
	}
	if deps.IsManifest(path) {
		return false
	}
	for _, m := range packManifests {
		ml := strings.ToLower(strings.TrimSpace(m))
		if ml != "" && (base == ml || ext == ml) {
			return true
		}
	}
	return false
}

var (
	tsInlineTypeImportBlockRe = regexp.MustCompile(`(?m)^[ \t]*import[ \t]*\{([^}]*)\}`)
	tsInlineTypeRe            = regexp.MustCompile(`\btype[ \t]+([A-Za-z_$][\w$]*)(?:[ \t]+as[ \t]+([A-Za-z_$][\w$]*))?`)
)

// typeDeclNamesWithRules extracts local type-only declarations and type imports
// driven by the matching Technology Pack v2 sanitize rules.
func typeDeclNamesWithRules(content []byte, rules prompts.PackSanitizeV2) map[string]bool {
	if len(rules.TypeDeclPatterns) == 0 && !rules.InlineTypeImports {
		return nil
	}
	out := map[string]bool{}
	addBraceList := func(list string, inline bool) {
		for _, part := range strings.Split(list, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if inline {
				m := tsInlineTypeRe.FindStringSubmatch(part)
				if m == nil || !strings.HasPrefix(part, "type") {
					continue
				}
				if m[2] != "" {
					out[m[2]] = true
				} else {
					out[m[1]] = true
				}
				continue
			}
			fields := strings.Fields(part)
			if len(fields) > 0 {
				out[fields[len(fields)-1]] = true // `X as Y` binds Y
			}
		}
	}
	for _, pat := range rules.TypeDeclPatterns {
		re, err := getSanitizeRegex(pat)
		if err != nil {
			continue
		}
		isList := strings.Contains(pat, `\{`)
		for _, m := range re.FindAllSubmatch(content, -1) {
			if len(m) < 2 {
				continue
			}
			if isList {
				addBraceList(string(m[1]), false)
			} else {
				out[string(m[1])] = true
			}
		}
	}
	if rules.InlineTypeImports {
		for _, m := range tsInlineTypeImportBlockRe.FindAllSubmatch(content, -1) {
			addBraceList(string(m[1]), true)
		}
	}
	return out
}

// typeFact reports whether a fact of a runtime kind points at a name the file
// only knows as a type.
func typeFact(kind string, f map[string]any, types map[string]bool) bool {
	switch kind {
	case "calls_service", "injects", "provides", "uses_model", "model":
		to, _ := f["to"].(string)
		return types[to]
	case "model_relation":
		to, _ := f["to"].(string)
		from, _ := f["from"].(string)
		return types[to] || types[from]
	}
	return false
}

func startsLower(s string) bool {
	r := []rune(strings.TrimSpace(s))
	return len(r) > 0 && unicode.IsLower(r[0])
}

func absoluteURL(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// loopbackURL reports whether s is an absolute URL whose host is exactly
// localhost, 127.0.0.1 or ::1 ("http://localhost.example.com" is not).
func loopbackURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// genericLoopbackPaths are routes nearly every service serves and nearly every
// service calls on its neighbours: a gateway that serves GET /health and calls
// http://localhost:4000/health on a downstream makes a real call, so these
// paths never identify a handler echoing its own route.
var genericLoopbackPaths = map[string]bool{
	"": true, "/": true, "/health": true, "/healthz": true, "/ready": true, "/readyz": true,
	"/live": true, "/livez": true, "/metrics": true, "/ping": true, "/status": true, "/version": true,
}

// selfLoopback reports whether target is a loopback URL whose path is one of
// the routes this very file serves (routes: the paths of its relative endpoint
// facts) and is not a generic path (genericLoopbackPaths). That is a handler
// echoing its own route: a model mistaking the served route for an outbound
// call. The port is not compared: only the path says what the model confused.
// A loopback call to anything else (a Dapr or other sidecar on localhost, a
// neighbouring local process, a downstream's /health) is a real outbound call
// and is kept.
func selfLoopback(target string, routes map[string]bool) bool {
	if len(routes) == 0 || !loopbackURL(target) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return false
	}
	p := strings.TrimRight(u.Path, "/")
	if genericLoopbackPaths[strings.ToLower(p)] {
		return false
	}
	return routes[p]
}

// sanitizeFacts enforces schema invariants plus Technology Pack v2 sanitize rules
// using the built-in catalog.
func sanitizeFacts(path string, content []byte, facts json.RawMessage) (json.RawMessage, int) {
	return SanitizeFactsWithCatalog(builtinSanitizeCatalog(), path, content, facts)
}

var (
	builtinSanitizeOnce sync.Once
	builtinSanitizeCat  *prompts.Catalog
)

// builtinSanitizeCatalog is the built-in catalog, built once. A run sanitizes
// with its own catalog (SanitizeFactsWithCatalog), never with this.
func builtinSanitizeCatalog() *prompts.Catalog {
	builtinSanitizeOnce.Do(func() { builtinSanitizeCat = prompts.BuiltinCatalog() })
	return builtinSanitizeCat
}

// SanitizeFactsWithCatalog enforces universal fact_schema invariants together
// with declarative PackSanitizeV2 rules from cat matching path.
func SanitizeFactsWithCatalog(cat *prompts.Catalog, path string, content []byte, facts json.RawMessage) (json.RawMessage, int) {
	return sanitizeFactsNoted(cat, path, content, facts, nil)
}

// sanitizeFactsNoted is SanitizeFactsWithCatalog that says each drop and
// rewrite to note (the fact ledger), when note is set.
func sanitizeFactsNoted(cat *prompts.Catalog, path string, content []byte, facts json.RawMessage, note func(raw json.RawMessage, outcome, code, detail string)) (json.RawMessage, int) {
	if note == nil {
		note = func(json.RawMessage, string, string, string) {}
	}
	var items []json.RawMessage
	if json.Unmarshal(facts, &items) != nil {
		return facts, 0
	}
	if cat == nil {
		cat = builtinSanitizeCatalog()
	}
	rules := cat.SanitizeRulesFor(path)
	manifest := manifestFileWithRules(path, rules.ManifestBasenames)
	depsOwned := deps.IsManifest(path)
	types := typeDeclNamesWithRules(content, rules)
	commented, _ := srccomment.Mask(path, content)

	routes := map[string]bool{} // routes this file serves, from its own endpoint facts
	parsedItems := make([]map[string]any, len(items))
	for i, raw := range items {
		var f map[string]any
		if json.Unmarshal(raw, &f) == nil {
			parsedItems[i] = f
			if k, _ := f["kind"].(string); k == "endpoint" {
				t, _ := f["target"].(string)
				if t != "" && !absoluteURL(t) {
					routes[strings.TrimRight(t, "/")] = true
				}
			}
		}
	}

	out := make([]json.RawMessage, 0, len(items))
	dropped, changed := 0, false
	for i, raw := range items {
		f := parsedItems[i]
		if f == nil {
			out = append(out, raw)
			continue
		}
		kind, _ := f["kind"].(string)
		str := func(k string) string { s, _ := f[k].(string); return s }
		switch {
		case (kind == "dependency" || kind == "publishes_package") && depsOwned:
			// The deterministic deps pass owns what these manifests say about
			// dependencies and publications; a model fact would only duplicate it.
			note(raw, graph.OutcomeDropped, graph.CodeSanDepsOwned, "the deterministic deps pass owns what this manifest says")
			dropped++
			changed = true
			continue
		case (kind == "declares_service" || kind == "dependency") && !manifest:
			note(raw, graph.OutcomeDropped, graph.CodeSanNotManifest, "the file is no manifest")
			dropped++
			changed = true
			continue
		case kind == "endpoint" && graph.IsStaticAssetEndpointPath(strings.TrimSpace(str("method")+" "+firstNonEmpty(str("target"), str("to"), str("name")))):
			note(raw, graph.OutcomeDropped, graph.CodeSanStaticAsset, "a static asset path")
			dropped++
			changed = true
			continue
		case (kind == "endpoint" || kind == "calls_endpoint") && absoluteURL(str("target")):
			// An absolute URL is an outbound call, never a route: rewritten, not
			// dropped, loopback or not (as before the loopback rule existed).
			orig := raw
			f["kind"] = "http_call"
			b, err := json.Marshal(f)
			if err == nil {
				raw = b
				changed = true
				note(orig, graph.OutcomeRewritten, graph.CodeSanAbsURLRewrite, kind+" with an absolute URL became http_call")
			}
		case kind == "http_call" && rules.StripHandlerLoopback && selfLoopback(firstNonEmpty(str("target"), str("to"), str("name")), routes):
			note(raw, graph.OutcomeDropped, graph.CodeSanHandlerLoop, "a call to a route this file serves")
			dropped++
			changed = true
			continue
		case types != nil && typeFact(kind, f, types):
			note(raw, graph.OutcomeDropped, graph.CodeSanTypeDecl, "a type declaration of the file")
			dropped++
			changed = true
			continue
		case kind == "injects" && rules.RejectLowercaseInjects && startsLower(str("to")):
			note(raw, graph.OutcomeDropped, graph.CodeSanInjectLower, "a lower-case injected name")
			dropped++
			changed = true
			continue
		case kind == "calls_service" && str("method") != "" && strings.EqualFold(str("to"), str("method")):
			note(raw, graph.OutcomeDropped, graph.CodeSanSelfMethod, "the target equals the method")
			dropped++
			changed = true
			continue
		case commented != nil && commentedOut(path, content, commented, kind, f):
			note(raw, graph.OutcomeDropped, graph.CodeSanCommented, "the fact points only at commented-out code")
			dropped++
			changed = true
			continue
		}
		out = append(out, raw)
	}
	if !changed {
		return facts, 0
	}
	b, err := json.Marshal(out)
	if err != nil {
		return facts, 0
	}
	return b, dropped
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// commentedOut says whether the source lines a fact points at are all inside
// comments: a commented-out `// app.MapGet("/legacy/ping", ...)` is not a
// route. The fact carries no line, so it is found by its anchor text (the
// route path, the call's path, the topic string); a fact whose anchor is not in
// the file, or appears once outside a comment, is kept.
func commentedOut(path string, content []byte, mask []bool, kind string, f map[string]any) bool {
	str := func(k string) string { s, _ := f[k].(string); return strings.TrimSpace(s) }
	var anchor string
	switch kind {
	case "endpoint", "calls_endpoint", "mount":
		anchor = str("target")
	case "http_call":
		t := str("target")
		if absoluteURL(t) {
			t = t[strings.Index(t, "//")+2:]
			if j := strings.Index(t, "/"); j >= 0 {
				anchor = t[j:]
			}
		} else if i := strings.Index(t, "/"); i >= 0 {
			anchor = t[i:]
		}
	case "produces", "consumes":
		anchor = str("to")
	}
	// Host-only calls and topic facts have no path to look for: the line decides.
	skipAnchor := kind == "produces" || kind == "consumes" ||
		(kind == "http_call" && anchor == "")
	if line, ok := f["line"].(float64); ok && line >= 1 {
		if !lineInComment(content, mask, int(line)) {
			return false
		}
		if skipAnchor {
			return true
		}
		// The line alone is not enough (a doc comment above a live route):
		// the anchor must also occur only inside comments.
		return anchorOnlyInComments(content, mask, anchor, kind == "endpoint")
	}
	return anchorOnlyInComments(content, mask, anchor, kind == "endpoint")
}

// anchorOnlyInComments is true when the anchor text occurs in the file and
// every occurrence is inside a comment.
func anchorOnlyInComments(content []byte, mask []bool, anchor string, bySegments bool) bool {
	full := anchor
	// A route with parameters ("/orders/{id}") is written other ways in code;
	// judge only the literal head of it.
	if i := strings.IndexAny(anchor, "{:<["); i > 0 {
		anchor = strings.TrimRight(anchor[:i], "/")
	}
	// "/api/orders" may be written "api/orders" in a route attribute: any live
	// spelling keeps the fact.
	anchor = strings.TrimPrefix(anchor, "/")
	if len(anchor) < 3 {
		return false
	}
	text := string(content)
	found, live := false, false
	for from := 0; ; {
		i := strings.Index(text[from:], anchor)
		if i < 0 {
			break
		}
		at := from + i
		found = true
		if !mask[at] {
			live = true
			break
		}
		from = at + len(anchor)
	}
	if !found || live {
		return false
	}
	// A route assembled from a prefix and a decorator never appears joined in
	// code; the joined text in a comment must not drop it when every segment
	// is also written in live code.
	return !(bySegments && segmentsInLiveCode(content, mask, full))
}

// segmentsInLiveCode is true when the route path has at least two concrete
// segments and every one of them is a path token of a string literal in live
// code (outside comments): bounded on each side by a quote or a slash,
// case-sensitive. An identifier such as `items` or `OrdersController` is not a
// route segment; a prefix literal "/orders" plus a method literal "/items" are.
func segmentsInLiveCode(content []byte, mask []bool, anchor string) bool {
	segs := verify.RouteSegments(anchor)
	if len(segs) < 2 {
		return false
	}
	live := make([]byte, len(content))
	for i, c := range content {
		if i < len(mask) && mask[i] && c != '\n' {
			c = ' '
		}
		live[i] = c
	}
	tokens := map[string]bool{}
	for i := 0; i < len(live); i++ {
		q := live[i]
		if q != '"' && q != '\'' && q != '`' {
			continue
		}
		j := i + 1
		for j < len(live) && live[j] != q && (q == '`' || live[j] != '\n') {
			if live[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(live) || live[j] != q {
			continue
		}
		for _, tok := range strings.Split(string(live[i+1:j]), "/") {
			tokens[tok] = true
		}
		i = j
	}
	for _, s := range segs {
		if !tokens[s] {
			return false
		}
	}
	return true
}

// lineInComment is true when every non-blank byte of the 1-based line is
// inside a comment.
func lineInComment(content []byte, mask []bool, line int) bool {
	start, n := 0, 1
	for n < line {
		i := bytes.IndexByte(content[start:], '\n')
		if i < 0 {
			return false
		}
		start += i + 1
		n++
	}
	end := start
	for end < len(content) && content[end] != '\n' {
		end++
	}
	seen := false
	for i := start; i < end; i++ {
		if c := content[i]; c == ' ' || c == '\t' || c == '\r' {
			continue
		}
		seen = true
		if !mask[i] {
			return false
		}
	}
	return seen
}

// ValidateTrialAnswer applies the production answer parser and fact cleaning to
// pack trial output. It does not claim that surviving facts are semantically true.
func ValidateTrialAnswer(path string, content []byte, answer string) (int, error) {
	parsed, err := parseAnswer(answer)
	if err != nil {
		return 0, err
	}
	clean, _ := sanitizeFacts(path, content, parsed.Facts)
	raw, _, err := graph.CleanModelFacts(string(clean), false)
	if err != nil {
		return 0, err
	}
	return countFacts(json.RawMessage(raw)), nil
}

// ledgerRow is a Disposition of a model fact as the answer's JSON shows it.
func ledgerRow(file, stage string, raw json.RawMessage, outcome, code, detail string) graph.Disposition {
	var head struct {
		Kind string `json:"kind"`
		Line int    `json:"line"`
	}
	_ = json.Unmarshal(raw, &head)
	return graph.Disposition{File: file, Line: head.Line, Kind: head.Kind, Origin: graph.OriginModel, Stage: stage,
		Raw: raw, Outcome: outcome, Code: code, Detail: detail}
}
