package verify

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// EndpointPathReadLimit bounds the source examined for path support.
const EndpointPathReadLimit = 256 << 10

const (
	endpointRootMatch = iota + 1
	endpointParameterMatch
)

var (
	endpointSyntax           = regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'|` + "`([^`\\\\]|\\\\.)*`" + `|[()]`)
	endpointRegistration     = regexp.MustCompile(`(?i)(?:@controller|\b(?:get|post|put|patch|delete|head|options|all|route|use|path|re_path|register|handle(?:func)?|map\w+|http(?:get|post|put|patch|delete|head|options)|(?:get|post|put|patch|delete|request)mapping))\s*$`)
	endpointBareRegistration = regexp.MustCompile(`^\s*(?:get|post|put|patch|delete|head|options|match)\s+$`)
	endpointLookup           = regexp.MustCompile(`(?i)\b(?:cache|map)\s*\.\s*get\s*$`)
	endpointExcludedCall     = regexp.MustCompile(`(?:\b(?:fetch|require|import|new\s+URL|axios(?:\s*\.\s*\w+)?|https?\s*\.\s*(?:get|request)|(?:ky|got|superagent)(?:\s*\.\s*\w+)?|httpClient\s*\.\s*\w+|this\s*\.\s*http\s*\.\s*\w+|jQuery\s*\.\s*\w+)|\$(?:http|resource)(?:\s*\.\s*\w+)?|\$\s*\.\s*(?:get|post|put|patch|delete|ajax|getJSON))\s*$`)
	// A browser router declares the states and pages of a client application,
	// not routes a server answers. A file that imports one, or configures the
	// AngularJS providers, has its path literals read as registrations only
	// when they sit inside a registration call.
	endpointClientRouter = regexp.MustCompile(`(?m)^\s*(?:(?:import\b[^'"\n]*?|\}\s*)from\s*|import\s*|(?:(?:export\s+)?(?:const|let|var)\s+[^=\n'"]+=\s*(?:await\s+)?)?(?:require|import)\s*\(\s*)['"](?:vue-router(?:/[\w-]+)?|react-router(?:-dom)?(?:/(?:dom|native))?|@remix-run/router|@angular/router|@reach/router|@tanstack/(?:react-)?router|wouter|navigo|svelte-routing|svelte-spa-router|angular-ui-router|@uirouter/[\w-]+)['"]|\$(?:stateProvider|routeProvider|urlRouterProvider)\b|\bnew\s+VueRouter\b`)
	// A file that registers routes with a server API is not a client application
	// whatever it imports: react-router-dom/server renders on a server too.
	endpointServerForms = regexp.MustCompile(`\b(?:app|server|srv|router|fastify|api|express|koa|hapi|mux|routes?)\s*\.\s*(?:get|post|put|patch|delete|head|options|all|add|route|handle|handlefunc)\s*\(|\bhttps?\s*\.\s*createServer\b|\bcreateServer\s*\(|@Controller\s*\(`)
	// A route object that names a handler or an HTTP method is a server route.
	endpointServerRouteHint = regexp.MustCompile(`\b(?:handler|method)\s*:`)
	endpointImportLiteral   = regexp.MustCompile(`\b(?:from|import)\s*$`)
	endpointRegexRoute      = regexp.MustCompile(`(?:\(|,)\s*/(?:\\.|[^/\\\n])+/[a-z]*\s*[,)]`)
	endpointRegexCall       = regexp.MustCompile(`\b(?:re_path|(?:new\s+)?RegExp)\s*$`)
	endpointOpenAPI         = regexp.MustCompile(`(?m)^\s*(?:"?(?:openapi|swagger)"?\s*:|["']?/[^\s"']*["']?\s*:\s*(?:$|\{|&))`)
	endpointHTTPMethod      = regexp.MustCompile(`^(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|CONNECT|TRACE)\s+`)
	endpointTemplatePrefix  = regexp.MustCompile(`^\$\{[^{}]+\}/`)
	endpointRailsResource   = regexp.MustCompile(`^\s*resources?\s+:\w+`)
)

// CheckEndpointPath checks one claimed model endpoint. A valid result has a
// locator. Unverified means the source did not support the claim. Unsupported
// means the rule cannot tell and callers may use their legacy verifier.
func CheckEndpointPath(content []byte, file, claim string, cited int) *Result {
	return CheckEndpointPathForMethod(content, file, claim, "", cited)
}

// CheckEndpointPathForMethod also distinguishes WebSocket route evidence from
// HTTP and prefers a matching HTTP method when relocating a citation.
func CheckEndpointPathForMethod(content []byte, file, claim, claimMethod string, cited int) *Result {
	incomplete := len(content) >= EndpointPathReadLimit
	if incomplete {
		content = content[:EndpointPathReadLimit]
		if cited > bytes.Count(content, []byte{'\n'}) {
			return &Result{Status: "unsupported", Reason: "the cited line is outside the path check's read limit"}
		}
	}
	ws := strings.EqualFold(claimMethod, "WS")
	sc := endpointScanOf(content, file, ws)
	if sc.wsResult != nil {
		if result := sc.wsResult(claim, cited); result != nil {
			return result
		}
	}
	if sc.convention {
		return &Result{Status: "unsupported", Reason: "the file uses route conventions or schema declarations"}
	}

	claimParts := endpointParts(claim)
	claimStatic := staticEndpointParts(claimParts)
	best, bestLine := 0, 0
	bestMethodMatch := false
	// the literals that can match: those whose static parts end like the claim's, and those with none
	var cand []int
	if n := len(claimStatic); n > 0 {
		cand = mergeSorted(sc.byLast[claimStatic[n-1]], sc.noStatic)
	} else {
		cand = sc.noStatic
	}
	for _, ei := range cand {
		ev := sc.events[ei]
		score := endpointLiteralScore(ev.literal, ev.inRegistration, ev.pathArgument, claimParts, claimStatic)
		if ev.clientHint {
			score = 0 // a client router's state or page, outside any registration call
		}
		if ev.line == cited && (score > endpointParameterMatch || score > 0 && len(claimStatic) == 0) {
			return endpointPathMatch(cited)
		}
		// A mounted root cannot identify a non-root claim elsewhere
		// in the file. The model must cite that registration.
		if score == 0 || score == endpointRootMatch && len(claimStatic) > 0 &&
			ev.line != cited && !(ev.enclFirst && ev.enclLine == cited) {
			continue
		}
		methodMatch := claimMethod != "" && ev.method == claimMethod
		if score > best || score == best && methodMatch && !bestMethodMatch {
			best, bestLine, bestMethodMatch = score, ev.line, methodMatch
		}
	}
	mountPrefix := false
	if bestLine == 0 {
		for _, ei := range sc.use {
			ev := sc.events[ei]
			parts := endpointParts(ev.literal)
			mountPrefix = mountPrefix || strings.HasPrefix(ev.literal, "/") &&
				len(parts) > 0 && len(parts) < len(claimParts) && slices.Equal(parts, claimParts[:len(parts)])
		}
	}
	switch {
	case bestLine > 0:
		return endpointPathMatch(bestLine)
	case incomplete:
		return &Result{Status: "unsupported", Reason: "the end of the source file is outside the path check's read limit"}
	case sc.regexRoute:
		return &Result{Status: "unsupported", Reason: "the file registers a regular expression route"}
	case mountPrefix:
		return &Result{Status: "unsupported", Reason: "the route may be registered by a mounted router"}
	case sc.railsResource:
		return &Result{Status: "unsupported", Reason: "Rails generates routes from resource declarations"}
	default:
		return &Result{Status: "unverified", Reason: fmt.Sprintf("no matching route path for %q in the file", claim)}
	}
}

// endpointEvent is one path literal of a file that a registration or a path argument may name: everything about it
// that does not depend on the claim.
type endpointEvent struct {
	line                         int
	literal                      string
	inRegistration, pathArgument bool
	method                       string
	clientHint                   bool
	enclFirst                    bool
	enclLine                     int
}

// endpointScan is what one file says about its path literals; the checks of the claims of a file share it.
type endpointScan struct {
	events        []endpointEvent
	byLast        map[string][]int // events whose static parts end with the word
	noStatic      []int            // events with no static part (a root, a parameter)
	use           []int            // the first path argument of a `use` call: a mount prefix
	regexRoute    bool
	railsResource bool
	convention    bool
	// wsResult checks a WebSocket claim against the file (nil when the file is not one the WS rule reads)
	wsResult func(claim string, cited int) *Result
}

func mergeSorted(a, b []int) []int {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	out := make([]int, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j >= len(b) || i < len(a) && a[i] <= b[j]:
			out = append(out, a[i])
			i++
		default:
			out = append(out, b[j])
			j++
		}
	}
	return out
}

var endpointScanCache struct {
	sync.Mutex
	keys  []endpointScanKey
	scans []*endpointScan
}

type endpointScanKey struct {
	file string
	sum  uint32
	n    int
	ws   bool
}

// endpointScanOf reads the path literals of a file once and keeps the last few files' readings: a file with many claims
// is read once, not once per claim.
func endpointScanOf(content []byte, file string, ws bool) *endpointScan {
	key := endpointScanKey{file, crc32.ChecksumIEEE(content), len(content), ws}
	endpointScanCache.Lock()
	for i, k := range endpointScanCache.keys {
		if k == key {
			sc := endpointScanCache.scans[i]
			endpointScanCache.Unlock()
			return sc
		}
	}
	endpointScanCache.Unlock()
	sc := scanEndpointLiterals(content, file, ws)
	endpointScanCache.Lock()
	endpointScanCache.keys = append(endpointScanCache.keys, key)
	endpointScanCache.scans = append(endpointScanCache.scans, sc)
	if len(endpointScanCache.keys) > 6 {
		endpointScanCache.keys, endpointScanCache.scans = endpointScanCache.keys[1:], endpointScanCache.scans[1:]
	}
	endpointScanCache.Unlock()
	return sc
}

func scanEndpointLiterals(content []byte, file string, ws bool) *endpointScan {
	sc := &endpointScan{byLast: map[string][]int{}}
	content = srccomment.Strip(file, content)
	clientRouter := endpointClientRouter.Match(content) && !endpointServerForms.Match(content)
	if ws {
		whole := content
		sc.wsResult = func(claim string, cited int) *Result { return checkWebSocketPath(whole, claim, cited) }
		// Not a Node entry point: the general route rule reads the file, without
		// the literals that are positively plain HTTP.
		content = blankHTTPOnlyPaths(content)
	}
	if endpointPathConvention(file, content) {
		sc.convention = true
		return sc
	}
	regexRoute, railsResource := false, false
	railsRoutesFile := strings.HasSuffix("/"+file, "/config/routes.rb")
	var calls []endpointCall
	fromImport := false
	for i, line := range strings.Split(string(content), "\n") {
		lineNumber := i + 1
		railsResource = railsResource || railsRoutesFile && endpointRailsResource.MatchString(line)
		last := 0
		for _, span := range endpointSyntax.FindAllStringIndex(line, -1) {
			start, end := span[0], span[1]
			prefix := line[last:start]
			last = end
			var enclosing endpointCall
			if len(calls) > 0 {
				call := &calls[len(calls)-1]
				enclosing = *call
				enclosing.firstArgument = call.firstArgument && strings.TrimSpace(prefix) == ""
				call.firstArgument = false
			}
			switch line[start] {
			case '(':
				registration := strings.ToLower(strings.TrimSpace(endpointRegistration.FindString(prefix)))
				lookup := endpointLookup.MatchString(prefix)
				if lookup {
					registration = ""
				}
				isRegex := (registration != "" || enclosing.registration != "") && endpointRegexCall.MatchString(prefix)
				if registration != "" {
					regexRoute = regexRoute || endpointRegexRoute.MatchString(line[start:])
				}
				regexRoute = regexRoute || isRegex
				call := enclosing
				call.firstArgument = registration != ""
				call.excluded = enclosing.excluded || isRegex || endpointExcludedCall.MatchString(prefix)
				if registration != "" || lookup {
					call.registration, call.method, call.line = registration, endpointMethod(registration), lineNumber
				}
				calls = append(calls, call)
			case ')':
				if len(calls) > 0 {
					calls = calls[:len(calls)-1]
				}
			default:
				if enclosing.excluded || endpointImportLiteral.MatchString(prefix) ||
					(fromImport && strings.TrimSpace(prefix) == "") {
					continue
				}
				bareRegistration := endpointBareRegistration.MatchString(prefix)
				inRegistration := bareRegistration || enclosing.registration != ""
				pathArgument := bareRegistration ||
					enclosing.registration != "" && (enclosing.firstArgument || enclosing.line == lineNumber)
				literal := line[start+1 : end-1]
				method := enclosing.method
				switch {
				case bareRegistration:
					method = endpointMethod(strings.TrimSpace(prefix))
				case enclosing.registration == "route" && enclosing.firstArgument &&
					literal != "" && endpointMethod(literal) == literal:
					calls[len(calls)-1].method = literal
					continue
				case inRegistration:
					if verb := endpointHTTPMethod.FindString(literal); verb != "" {
						method = strings.TrimSpace(verb)
					}
				}
				if inRegistration && line[start] == '`' {
					if prefix := endpointTemplatePrefix.FindString(literal); prefix != "" {
						literal = literal[len(prefix)-1:]
					}
				}
				ev := endpointEvent{line: lineNumber, literal: literal, inRegistration: inRegistration, pathArgument: pathArgument,
					method: method, enclFirst: enclosing.firstArgument, enclLine: enclosing.line}
				ev.clientHint = clientRouter && enclosing.registration == "" && !bareRegistration && !endpointServerRouteHint.MatchString(line)
				idx := len(sc.events)
				sc.events = append(sc.events, ev)
				if enclosing.registration == "use" && enclosing.firstArgument {
					sc.use = append(sc.use, idx)
				}
				// the static parts the literal is scored by (a registration cuts a leading method word first)
				scored := literal
				if inRegistration {
					scored = endpointHTTPMethod.ReplaceAllString(scored, "")
				}
				if static := staticEndpointParts(endpointParts(scored)); len(static) > 0 {
					w := static[len(static)-1]
					sc.byLast[w] = append(sc.byLast[w], idx)
				} else {
					sc.noStatic = append(sc.noStatic, idx)
				}
			}
		}
		if len(calls) > 0 && strings.TrimSpace(line[last:]) != "" {
			calls[len(calls)-1].firstArgument = false
		}
		fromImport = endpointImportLiteral.MatchString(line[last:])
	}
	sc.regexRoute, sc.railsResource = regexRoute, railsResource
	return sc
}

type endpointCall struct {
	registration  string
	method        string
	line          int
	firstArgument bool
	excluded      bool
}

func endpointMethod(word string) string {
	word = strings.ToLower(word)
	word = strings.TrimPrefix(strings.TrimPrefix(word, "http"), "map")
	word = strings.TrimSuffix(word, "mapping")
	switch word {
	case "get", "post", "put", "patch", "delete", "head", "options", "connect", "trace":
		return strings.ToUpper(word)
	default:
		return ""
	}
}

func endpointPathMatch(line int) *Result {
	return &Result{Status: "valid", NewLocator: &Locator{LineStart: line, LineEnd: line},
		Confidence: 0.60, SuggestedAction: "revalidate"}
}

func endpointPathConvention(file string, content []byte) bool {
	file = "/" + strings.TrimPrefix(strings.ReplaceAll(file, `\`, "/"), "/")
	switch ext := strings.ToLower(path.Ext(file)); ext {
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".mts", ".cts":
		base := path.Base(file)
		return (strings.Contains(file, "/app/") && base == "route"+ext) ||
			strings.Contains(file, "/pages/api/") ||
			strings.Contains(file, "/server/api/") || strings.Contains(file, "/server/routes/") ||
			base == "+server"+ext ||
			strings.Contains(file, "/app/routes/") || strings.HasPrefix(file, "/routes/")
	case ".json", ".yaml", ".yml":
		return endpointOpenAPI.Match(content)
	case ".proto", ".graphql", ".graphqls", ".gql":
		return true
	}
	return false
}

// endpointLiteralScore prefers the most specific matching literal on fallback.
// A relative bare word needs registration context to distinguish it from an
// identifier or a string enum.
func endpointLiteralScore(literal string, registration, pathArgument bool, claim, claimStatic []string) int {
	if registration {
		literal = endpointHTTPMethod.ReplaceAllString(literal, "")
	}
	if literal == "" || strings.HasPrefix(literal, "./") || strings.HasPrefix(literal, "../") ||
		strings.HasPrefix(literal, "//") || strings.HasPrefix(literal, "@") || strings.HasPrefix(literal, "${") ||
		strings.Contains(literal, "://") || strings.ContainsAny(literal, " \t\\") {
		return 0
	}
	parts := endpointParts(literal)
	static := staticEndpointParts(parts)
	if len(static) > 0 {
		if (registration || strings.Contains(literal, "/")) && len(static) <= len(claimStatic) &&
			slices.Equal(static, claimStatic[len(claimStatic)-len(static):]) {
			return len(static) + endpointParameterMatch
		}
		return 0
	}
	if !pathArgument {
		return 0
	}
	if len(parts) == 0 {
		if literal == "/" && (len(claim) == 0 || !endpointParam(claim[len(claim)-1])) {
			return endpointRootMatch
		}
		return 0
	}
	// Mount prefixes can have parameters of their own.
	if len(parts) > len(claim) {
		return 0
	}
	suffix := claim[len(claim)-len(parts):]
	for i, part := range parts {
		if !endpointParam(suffix[i]) || endpointWildcard(part) != endpointWildcard(suffix[i]) {
			return 0
		}
	}
	return endpointParameterMatch
}

func endpointParts(raw string) []string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.Trim(raw, "/")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "/")
}

func staticEndpointParts(parts []string) []string {
	var static []string
	for _, part := range parts {
		if !endpointParam(part) {
			static = append(static, part)
		}
	}
	return static
}

func endpointParam(s string) bool {
	return strings.HasPrefix(s, ":") || strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") ||
		strings.HasPrefix(s, "<") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "${")
}

func endpointWildcard(s string) bool {
	return strings.HasPrefix(s, "*") || strings.HasPrefix(s, "{*") || strings.HasPrefix(s, "[...") ||
		strings.HasPrefix(s, "[[...") || strings.HasPrefix(s, "<path:") ||
		strings.HasPrefix(s, ":") && strings.HasSuffix(s, "*")
}
