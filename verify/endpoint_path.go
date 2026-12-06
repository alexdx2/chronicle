package verify

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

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
	endpointExcludedCall     = regexp.MustCompile(`\b(?:fetch|require|import|new\s+URL|axios(?:\s*\.\s*\w+)?|https?\s*\.\s*(?:get|request))\s*$`)
	endpointImportLiteral    = regexp.MustCompile(`\b(?:from|import)\s*$`)
	endpointRegexRoute       = regexp.MustCompile(`(?:\(|,)\s*/(?:\\.|[^/\\\n])+/[a-z]*\s*[,)]`)
	endpointRegexCall        = regexp.MustCompile(`\b(?:re_path|(?:new\s+)?RegExp)\s*$`)
	endpointOpenAPI          = regexp.MustCompile(`(?m)^\s*(?:"?(?:openapi|swagger)"?\s*:|["']?/[^\s"']*["']?\s*:\s*(?:$|\{|&))`)
	endpointHTTPMethod       = regexp.MustCompile(`^(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|CONNECT|TRACE)\s+`)
	endpointTemplatePrefix   = regexp.MustCompile(`^\$\{[^{}]+\}/`)
	endpointRailsResource    = regexp.MustCompile(`^\s*resources?\s+:\w+`)
)

// CheckEndpointPath checks one claimed model endpoint. A valid result has a
// locator. Unverified means the source did not support the claim. Unsupported
// means the rule cannot tell and callers may use their legacy verifier.
func CheckEndpointPath(content []byte, file, claim string, cited int) *Result {
	return checkEndpointPath(content, file, claim, "", cited)
}

func checkEndpointPath(content []byte, file, claim, claimMethod string, cited int) *Result {
	incomplete := len(content) >= EndpointPathReadLimit
	if incomplete {
		content = content[:EndpointPathReadLimit]
		if cited > bytes.Count(content, []byte{'\n'}) {
			return &Result{Status: "unsupported", Reason: "the cited line is outside the path check's read limit"}
		}
	}
	content = srccomment.Strip(file, content)
	if endpointPathConvention(file, content) {
		return &Result{Status: "unsupported", Reason: "the file uses route conventions or schema declarations"}
	}

	claimParts := endpointParts(claim)
	claimStatic := staticEndpointParts(claimParts)
	best, bestLine := 0, 0
	bestMethodMatch := false
	regexRoute, mountPrefix, railsResource := false, false, false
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
				pathArgument := bareRegistration || enclosing.firstArgument ||
					(enclosing.registration != "" && enclosing.line == lineNumber)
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
				if enclosing.registration == "use" && enclosing.firstArgument {
					parts := endpointParts(literal)
					mountPrefix = mountPrefix || strings.HasPrefix(literal, "/") &&
						len(parts) > 0 && len(parts) < len(claimParts) && slices.Equal(parts, claimParts[:len(parts)])
				}
				score := endpointLiteralScore(literal, inRegistration, pathArgument, claimParts, claimStatic)
				if lineNumber == cited && (score > endpointParameterMatch || score > 0 && len(claimStatic) == 0) {
					return endpointPathMatch(cited)
				}
				// A mounted root cannot identify a non-root claim elsewhere
				// in the file. The model must cite that registration.
				if score == 0 || score == endpointRootMatch && len(claimStatic) > 0 &&
					lineNumber != cited && !(enclosing.firstArgument && enclosing.line == cited) {
					continue
				}
				methodMatch := claimMethod != "" && method == claimMethod
				if score > best || score == best && methodMatch && !bestMethodMatch {
					best, bestLine, bestMethodMatch = score, lineNumber, methodMatch
				}
			}
		}
		if len(calls) > 0 && strings.TrimSpace(line[last:]) != "" {
			calls[len(calls)-1].firstArgument = false
		}
		fromImport = endpointImportLiteral.MatchString(line[last:])
	}
	switch {
	case bestLine > 0:
		return endpointPathMatch(bestLine)
	case incomplete:
		return &Result{Status: "unsupported", Reason: "the end of the source file is outside the path check's read limit"}
	case regexRoute:
		return &Result{Status: "unsupported", Reason: "the file registers a regular expression route"}
	case mountPrefix:
		return &Result{Status: "unsupported", Reason: "the route may be registered by a mounted router"}
	case railsResource:
		return &Result{Status: "unsupported", Reason: "Rails generates routes from resource declarations"}
	default:
		return &Result{Status: "unverified", Reason: fmt.Sprintf("no matching route path for %q in the file", claim)}
	}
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
