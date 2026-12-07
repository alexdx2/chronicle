package graph

import (
	"path"
	"regexp"
	"strings"
)

// Path hygiene for endpoint facts (spec W5). A route path is a literal the
// file shows: no query string, no fragment, and no segment that is a variable
// of the program (a base URL read from the environment, a template
// expression). Such a segment is no part of any route and never becomes a
// `:NAME` parameter.

var (
	envReadRe     = regexp.MustCompile(`process\.env|import\.meta|os\.environ|os\.getenv|getenv\s*\(|\benv\s*\(|System\.getenv|Environment\.GetEnvironmentVariable`)
	braceExprRe   = regexp.MustCompile(`\{[^{}]*[()\[\]+*'"` + "`" + `][^{}]*\}`)
	upperSnakeRe  = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
	settingsRefRe = regexp.MustCompile(`(?i)^(?:process\.env|import\.meta\.env|os\.environ|settings|config|cfg|conf|env|self|this)\b[.\[(]`)
)

func isJVMFile(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".java", ".kt", ".kts", ".scala", ".groovy":
		return true
	}
	return false
}

// badPathSegment says why a path segment is no literal route segment ("" when
// it is one). A Spring `${property}` placeholder is a segment the route
// resolver fills in from configuration, so JVM files keep it.
func badPathSegment(seg string, jvm bool) string {
	switch {
	case seg == ":":
		return "an empty parameter name (`:` with nothing after it)"
	case seg == "{}" || seg == "${}" || seg == "{{}}":
		return "an empty variable"
	case strings.Contains(seg, "`"):
		return "a template literal"
	case strings.Contains(seg, "{{"):
		return "a template expression"
	case strings.Contains(seg, "${") && !jvm:
		return "a template expression (${…}): a variable of the program, not a route segment"
	case envReadRe.MatchString(seg):
		return "an environment read"
	case braceExprRe.MatchString(seg):
		return "an expression in braces"
	case strings.HasPrefix(seg, ":") && strings.ContainsAny(seg, "${}`"):
		return "a parameter whose name is an expression"
	}
	return ""
}

// stripQueryFragment removes `?a=b` and `#frag` from a route path. A `?` that
// ends the path or is followed by `/` is the optional-parameter marker of
// path-to-regexp (`/:id?`, `/user(s)?/x`) and stays.
func stripQueryFragment(p string) (string, bool) {
	out := p
	if i := strings.Index(out, "#"); i >= 0 {
		out = out[:i]
	}
	for i := 0; i < len(out); i++ {
		if out[i] != '?' {
			continue
		}
		if i == len(out)-1 || out[i+1] == '/' || (i > 0 && out[i-1] == ')') {
			continue
		}
		out = out[:i]
		break
	}
	if out == "" {
		out = "/"
	}
	return out, out != p
}

// endpointPathHygiene settles a model endpoint path: the query and fragment
// go; a leading segment that is a variable of the program (a base URL) is not
// part of the route and goes; any other such segment drops the fact. why is
// set when the fact is dropped, note says what was changed.
func endpointPathHygiene(file, p string) (out, note, drop string) {
	jvm := isJVMFile(file)
	out = p
	var notes []string
	if np, changed := stripQueryFragment(out); changed {
		notes = append(notes, "query string or fragment removed")
		out = np
	}
	segs := strings.Split(out, "/")
	first := true
	var kept []string
	for _, s := range segs {
		if s == "" {
			kept = append(kept, s)
			continue
		}
		if why := badPathSegment(s, jvm); why != "" {
			if first {
				notes = append(notes, "leading segment "+s+" is "+why+" (a base, not part of the route): removed")
				first = false
				continue
			}
			return p, "", "the path holds " + why + " at " + s
		}
		first = false
		kept = append(kept, s)
	}
	if len(notes) == 0 {
		return out, "", ""
	}
	joined := strings.Join(kept, "/")
	if strings.Trim(joined, "/") == "" && strings.Trim(out, "/") != "" {
		return p, "", "the path is only a variable of the program (" + strings.TrimSpace(out) + ")"
	}
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return joined, strings.Join(notes, "; "), ""
}

// badPrefixValue says why a collected route prefix is no literal ("" when it
// is one): an identifier, an environment or settings read, a template
// expression, an expression of any kind. Nothing is joined onto the routes
// from such a value.
func badPrefixValue(v string) string {
	t := strings.TrimSpace(v)
	if t == "" {
		return ""
	}
	if strings.ContainsAny(t, "$`\"'()+ \t\n") {
		return "it holds an expression, not a literal"
	}
	if envReadRe.MatchString(t) || settingsRefRe.MatchString(t) {
		return "it is an environment or settings read"
	}
	for _, seg := range strings.Split(t, "/") {
		switch {
		case seg == ":":
			return "it holds an empty parameter name"
		case seg == "{}":
			return "it holds an empty variable"
		case upperSnakeRe.MatchString(seg):
			return "it is a constant's name (" + seg + "), not its value"
		}
	}
	return ""
}

// hasBadPathSegment says a path holds a segment that is no literal.
func hasBadPathSegment(p string, jvm bool) bool {
	for _, s := range strings.Split(p, "/") {
		if s != "" && badPathSegment(s, jvm) != "" {
			return true
		}
	}
	return false
}
