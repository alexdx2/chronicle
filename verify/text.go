package verify

import (
	"encoding/json"
	"fmt"
	"strings"
)

// TextVerifier is a fallback verifier that does substring/context search.
// Max confidence capped at 0.60 — cannot alone verify architectural edges.
type TextVerifier struct{}

func (v *TextVerifier) Kind() string { return "text_contains" }

// TextAssertion is the expected shape.
type TextAssertion struct {
	Substring string `json:"substring"`
	Context   string `json:"context,omitempty"` // e.g. "import", "class", "function"
	Line      int    `json:"line,omitempty"`
	File      string `json:"file,omitempty"`   // comment syntax for source checks
	Method    string `json:"method,omitempty"` // preferred method when relocating endpoint evidence
}

// EndpointPathContext grades model endpoint paths using route literals.
const EndpointPathContext = "endpoint_path"

// IsEndpointPathAssertion recognizes the context stored on model endpoint evidence.
func IsEndpointPathAssertion(kind string, assertion json.RawMessage) bool {
	return isTextAssertionContext(kind, assertion, EndpointPathContext)
}

// IsChannelNameAssertion recognizes the context stored on model channel evidence.
func IsChannelNameAssertion(kind string, assertion json.RawMessage) bool {
	return isTextAssertionContext(kind, assertion, ChannelNameContext)
}

func isTextAssertionContext(kind string, assertion json.RawMessage, context string) bool {
	if kind != "text_contains" {
		return false
	}
	var a TextAssertion
	return json.Unmarshal(assertion, &a) == nil && a.Context == context
}

func (v *TextVerifier) Verify(fileContent []byte, assertion json.RawMessage, oldLocator *Locator) (*Result, error) {
	var a TextAssertion
	if err := json.Unmarshal(assertion, &a); err != nil {
		return nil, fmt.Errorf("invalid text_contains assertion: %w", err)
	}
	if a.Substring == "" {
		return nil, fmt.Errorf("text_contains assertion missing 'substring' field")
	}

	line := a.Line
	if oldLocator != nil {
		line = oldLocator.LineStart
	}
	switch a.Context {
	case ChannelNameContext:
		return checkChannelName(fileContent, a.File, a.Substring, line), nil
	case EndpointPathContext:
		result := CheckEndpointPathForMethod(fileContent, a.File, a.Substring, a.Method, line)
		if result.Status != "unsupported" {
			return result, nil
		}
		if strings.EqualFold(a.Method, "WS") {
			result.SuggestedAction = KeepAsserted
			return result, nil
		}
		// Conventions, regex routes and unread source can only be checked
		// by the legacy verifier. Keep the claim asserted if it finds no match.
		a.Context = ""
		legacy := verifyTextAssertion(fileContent, a)
		if legacy.Status == "valid" {
			return legacy, nil
		}
		result.SuggestedAction = KeepAsserted
		return result, nil
	}

	return verifyTextAssertion(fileContent, a), nil
}

// verifyTextAssertion locates the text anywhere in the file, then lets the claim's own line stand: a claim that
// cites a line on which its text stands is located there. The first line that holds the text, or one segment
// of it, is a guess; several calls of a file may write the same path, and only the cited line says which one
// the row is about. The status is not changed.
func verifyTextAssertion(fileContent []byte, a TextAssertion) *Result {
	r := locateTextAssertion(fileContent, a)
	if r == nil || r.Status != "valid" || r.NewLocator == nil || a.Line <= 0 || r.NewLocator.LineStart == a.Line {
		return r
	}
	lines := strings.Split(string(fileContent), "\n")
	if a.Line <= len(lines) && containsToken(lines[a.Line-1], a.Substring) {
		r.NewLocator = &Locator{LineStart: a.Line, LineEnd: a.Line}
	}
	return r
}

func locateTextAssertion(fileContent []byte, a TextAssertion) *Result {
	content := string(fileContent)
	lines := strings.Split(content, "\n")

	var matches []int
	for i, line := range lines {
		if containsToken(line, a.Substring) {
			// If context specified, check that the line also matches context
			if a.Context != "" {
				if !lineMatchesContext(line, a.Context) {
					continue
				}
			}
			matches = append(matches, i)
		}
	}

	switch len(matches) {
	case 0:
		// Exact match failed — try weaker fallbacks before declaring missing.
		// Identifiers often differ only in case between the canonical fact and
		// the source (Prisma client accessors: BattleEvent → prisma.battleEvent),
		// and route paths are commonly declared piecewise (NestJS
		// @Controller('arena') + @Post('attack') for "/arena/attack",
		// C# [Route("api/[controller]")] + [HttpGet("history")], SignalR hub
		// method names without the leading slash).
		if r := verifyCaseInsensitive(lines, a); r != nil {
			return r
		}
		if r := verifyRouteSegments(content, lines, a.Substring); r != nil {
			return r
		}
		return &Result{
			Status:          "missing",
			Confidence:      0.60,
			Reason:          fmt.Sprintf("substring %q not found", a.Substring),
			SuggestedAction: "mark_stale",
		}
	case 1:
		loc := &Locator{LineStart: matches[0] + 1, LineEnd: matches[0] + 1}
		return &Result{
			Status:          "valid",
			NewLocator:      loc,
			Confidence:      0.60, // capped
			SuggestedAction: "revalidate",
		}
	default:
		// Multiple matches — ambiguous
		loc := &Locator{LineStart: matches[0] + 1, LineEnd: matches[0] + 1}
		return &Result{
			Status:          "ambiguous",
			NewLocator:      loc,
			Confidence:      0.40,
			Reason:          fmt.Sprintf("found %d occurrences of %q", len(matches), a.Substring),
			SuggestedAction: "needs_claude",
		}
	}
}

// verifyCaseInsensitive retries the substring search ignoring case.
// Returns nil if there is no unambiguous case-insensitive match.
func verifyCaseInsensitive(lines []string, a TextAssertion) *Result {
	lowered := strings.ToLower(a.Substring)
	var matches []int
	for i, line := range lines {
		if containsToken(strings.ToLower(line), lowered) {
			if a.Context != "" && !lineMatchesContext(line, a.Context) {
				continue
			}
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 0:
		return nil
	case 1:
		loc := &Locator{LineStart: matches[0] + 1, LineEnd: matches[0] + 1}
		return &Result{
			Status:          "valid",
			NewLocator:      loc,
			Confidence:      0.55, // weaker than an exact match
			Reason:          fmt.Sprintf("case-insensitive match for %q", a.Substring),
			SuggestedAction: "revalidate",
		}
	default:
		loc := &Locator{LineStart: matches[0] + 1, LineEnd: matches[0] + 1}
		return &Result{
			Status:          "ambiguous",
			NewLocator:      loc,
			Confidence:      0.40,
			Reason:          fmt.Sprintf("found %d case-insensitive occurrences of %q", len(matches), a.Substring),
			SuggestedAction: "needs_claude",
		}
	}
}

// verifyRouteSegments handles path-like substrings ("/arena/attack",
// "/api/score/{fighterId}/history") whose canonical form never appears
// literally because the route is assembled from parts (controller prefix +
// method decorator/attribute). Every concrete segment must appear in the file
// (case-insensitive); route parameters ({id}, :id, [controller]) are skipped.
// Returns nil if the substring is not path-like or any segment is absent.
func verifyRouteSegments(content string, lines []string, substring string) *Result {
	if !strings.Contains(substring, "/") {
		return nil
	}
	segments := routeSegments(substring)
	if len(segments) == 0 {
		return nil
	}
	loweredContent := strings.ToLower(content)
	for _, seg := range segments {
		if !strings.Contains(loweredContent, strings.ToLower(seg)) {
			return nil
		}
	}
	// Locate the last (most specific) segment for the locator.
	last := strings.ToLower(segments[len(segments)-1])
	line := 1
	for i, l := range lines {
		if strings.Contains(strings.ToLower(l), last) {
			line = i + 1
			break
		}
	}
	return &Result{
		Status:          "valid",
		NewLocator:      &Locator{LineStart: line, LineEnd: line},
		Confidence:      0.50, // weakest verified tier: segments matched individually
		Reason:          fmt.Sprintf("route %q matched by segments (route declared piecewise)", substring),
		SuggestedAction: "revalidate",
	}
}

// RouteSegments is routeSegments for callers outside the package: the concrete
// segments of a route path, parameters and template tokens dropped.
func RouteSegments(path string) []string { return routeSegments(path) }

// routeSegments splits a path into concrete segments, dropping URL scheme,
// route parameters and template tokens.
func routeSegments(path string) []string {
	for _, prefix := range []string{"https://", "http://", "grpc://", "grpcs://", "ws://", "wss://"} {
		path = strings.TrimPrefix(path, prefix)
	}
	var segs []string
	for _, p := range strings.Split(path, "/") {
		p = strings.TrimSpace(p)
		// Route parameters and template tokens can't be matched literally.
		if p == "" ||
			strings.HasPrefix(p, "{") || strings.HasPrefix(p, ":") ||
			strings.HasPrefix(p, "[") || strings.Contains(p, "$") {
			continue
		}
		segs = append(segs, p)
	}
	return segs
}

func lineMatchesContext(line, context string) bool {
	trimmed := strings.TrimSpace(line)
	switch context {
	case "import":
		return strings.HasPrefix(trimmed, "import ") || strings.Contains(trimmed, "require(") || strings.Contains(trimmed, "from ")
	case "class":
		return strings.Contains(trimmed, "class ")
	case "function":
		return strings.Contains(trimmed, "func ") || strings.Contains(trimmed, "function ")
	default:
		return strings.Contains(trimmed, context)
	}
}

// containsToken reports whether sub occurs in line as a whole token: when the
// substring starts (ends) with an identifier character, the character before
// (after) the match must not be one. "battle-results" therefore does not
// verify inside "battle-results-v2" or "my-battle-results", while route
// paths ("/arena/attack"), which start and end with punctuation or whose
// neighbours are free-form, keep matching as before.
func containsToken(line, sub string) bool {
	if sub == "" {
		return false
	}
	// A dotted name ("arena.scores") must not be a segment of a longer dotted
	// name, so '.' counts as a token char for its boundaries; for an undotted
	// name '.' stays a separator ("user" inside "prisma.user.findMany").
	// Non-ASCII bytes are separators (isTokenChar is ASCII only).
	dotted := strings.Contains(sub, ".")
	for from := 0; from <= len(line)-len(sub); {
		i := strings.Index(line[from:], sub)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(sub)
		okBefore := !isTokenChar(sub[0]) || start == 0 || !isTokenChar(line[start-1]) && !(dotted && line[start-1] == '.' && start >= 2 && isTokenChar(line[start-2]))
		okAfter := !isTokenChar(sub[len(sub)-1]) || end == len(line) || !isTokenChar(line[end]) && !(dotted && line[end] == '.' && end+1 < len(line) && isTokenChar(line[end+1]))
		if okBefore && okAfter {
			return true
		}
		from = start + 1
	}
	return false
}

// isTokenChar is a character that continues an identifier or a topic name.
func isTokenChar(c byte) bool {
	return c == '_' || c == '-' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// ContainsToken is containsToken for callers outside the package: whether sub
// occurs in line as a whole token, the test a text_contains assertion is
// checked with.
func ContainsToken(line, sub string) bool { return containsToken(line, sub) }
