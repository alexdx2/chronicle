package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A member of a parameter (spec W7 B2, params rule). `options.baseUrl`, `this.options.baseUrl` (a
// constructor parameter kept as a field) and `cfg().issuer` (a parameter that is an accessor
// function) are filled in by the callers: at each call site of the function the argument is an
// object literal (or an arrow function returning one) that states the member. The sites that
// resolve must agree; with none, the member stays a parameter. What the member resolves to is
// whatever the site says (a literal host, an environment read, a config key): the value resolver
// names the callee from it like from any other address. Nothing is minted from a host nobody names.

func pidxOf(r *Resolver, c vctx, name string) int {
	_, _, i := r.nameDefs(c, name)
	return i
}

type paramSite struct {
	site CodeCall
	arg  CodeArg
}

// paramArgs returns the argument each call site passes for parameter idx of fn.
func (r *Resolver) paramArgs(fn lexis.Scope, f *lexis.File, idx int) (string, []paramSite) {
	callee := fn.Name
	if f != nil {
		if ts := typeScopeOf(f, fn.ID); ts >= 0 && (isCtorName(fn.Name) || f.Scopes[ts].Name == fn.Name) {
			callee = f.Scopes[ts].Name
		}
	}
	params := fn.Params
	skip := 0
	for skip < len(params) && (params[skip] == "self" || params[skip] == "cls" || params[skip] == "$this") {
		skip++
	}
	var out []paramSite
	sites := r.Index.Calls[callee]
	if len(sites) > 8 {
		sites = sites[:8]
	}
	for _, s := range sites {
		var arg *CodeArg
		for i := range s.Args {
			if s.Args[i].Name != "" && idx < len(params) && s.Args[i].Name == params[idx] {
				arg = &s.Args[i]
			}
		}
		if arg == nil && idx-skip >= 0 && idx-skip < len(s.Args) && s.Args[idx-skip].Name == "" {
			arg = &s.Args[idx-skip]
		}
		if arg != nil {
			out = append(out, paramSite{s, *arg})
		}
	}
	return callee, out
}

// agreeing evaluates one expression per site and returns the value when every site that resolves says
// the same thing.
func (r *Resolver) agreeing(c vctx, callee, what string, sites []paramSite, exprOf func(paramSite) string) (Value, bool) {
	var vals []Value
	for _, ps := range sites {
		expr := exprOf(ps)
		if expr == "" {
			continue
		}
		key := r.defKey(ps.site.File, ps.site.Line, "pmember:"+callee+":"+what)
		if r.visiting == nil {
			r.visiting = map[string]bool{}
		}
		if r.visiting[key] {
			continue
		}
		r.visiting[key] = true
		sc := r.ctxAt(ps.site.File, 0)
		sc.scope, sc.line, sc.depth = ps.site.Scope, ps.site.Line, c.depth+1
		r.quiet++
		v := r.evalText(sc, expr, ps.site.File)
		r.quiet--
		delete(r.visiting, key)
		if v.Known() && !(len(v.Parts) == 1 && v.Parts[0].Kind == PartParam) {
			v.Sites = append([]PrefixSite{{File: ps.site.File, Line: ps.site.Line, Text: lineText(sc.f, ps.site.Line)}}, v.Sites...)
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return Value{}, false
	}
	for _, v := range vals[1:] {
		if v.Canonical() != vals[0].Canonical() {
			r.note(CodeValAmbiguous, what+" of "+callee+" is stated different values")
			return Value{}, false
		}
	}
	return vals[0], true
}

// paramMember follows names[0].names[1:] where names[0] is parameter idx of fn.
func (r *Resolver) paramMember(c vctx, fn lexis.Scope, idx int, names []string) Value {
	pv := paramValue(strings.Join(names, "."))
	if r.Index == nil || c.depth >= maxValueDepth || len(names) < 2 {
		return pv
	}
	if r.holdParams.on && r.holdParams.file == c.file && r.holdParams.scope == fn.ID {
		return pv
	}
	callee, sites := r.paramArgs(fn, c.f, idx)
	fields := names[1:]
	if v, ok := r.agreeing(c, callee, strings.Join(names, "."), sites, func(ps paramSite) string {
		return literalMember(ps.arg.Text, fields)
	}); ok {
		return v
	}
	return pv
}

// thisParamMember: this.options.baseUrl where `options` is a parameter of the type's constructor
// (promoted to a field, or assigned to one: this.options = options).
func (r *Resolver) thisParamMember(c vctx, names []string) (Value, bool) {
	f := c.f
	if f == nil || r.Index == nil || len(names) < 2 {
		return Value{}, false
	}
	ts := typeScopeOf(f, c.scope)
	if ts < 0 {
		return Value{}, false
	}
	field := names[0]
	param := field
	for _, a := range f.Assigns {
		if a.Name == field && (isRecv(a.Recv) || a.Kind == "member") && within(f, a.Scope, ts) {
			if e := strings.TrimSpace(a.Expr); identOnlyRe.MatchString(e) {
				param = e
			}
		}
	}
	for _, s := range f.Scopes {
		if s.Kind != lexis.ScopeFunc || s.Parent != ts {
			continue
		}
		for i, p := range s.Params {
			if strings.TrimLeft(p, "$") == param {
				v := r.paramMember(c, s, i, append([]string{param}, names[1:]...))
				if v.Known() && !(len(v.Parts) == 1 && v.Parts[0].Kind == PartParam) {
					return v, true
				}
				return v, false
			}
		}
	}
	return Value{}, false
}

// paramAccessorMember: cfg().issuer where cfg is parameter idx of fn and the callers pass a
// function that returns an object literal.
func (r *Resolver) paramAccessorMember(c vctx, fn lexis.Scope, idx int, name, member string) (Value, bool) {
	if r.Index == nil || c.depth >= maxValueDepth {
		return Value{}, false
	}
	if r.holdParams.on && r.holdParams.file == c.file && r.holdParams.scope == fn.ID {
		// the sink states the wrapper's address: the member stays a parameter, filled in afterwards
		return paramValue(name + "()." + member), true
	}
	callee, sites := r.paramArgs(fn, c.f, idx)
	return r.agreeing(c, callee, name+"()."+member, sites, func(ps paramSite) string {
		return literalMember(returnedLiteral(ps.arg.Text), []string{member})
	})
}

var (
	arrowHeadRe  = regexp.MustCompile(`^\s*(?:async\s*)?(?:\([^)]*\)|\w+)\s*(?::\s*[\w<>\[\]| .]+)?\s*=>\s*`)
	returnLitRe  = regexp.MustCompile(`\breturn\s*\(?\s*\{`)
	funcHeadRe   = regexp.MustCompile(`^\s*(?:async\s+)?function\b`)
	fieldKeyRe   = regexp.MustCompile(`^\s*(?:"([^"]+)"|'([^']+)'|([A-Za-z_$][\w$]*))\s*(:|,|$)`)
	spreadSkipRe = regexp.MustCompile(`^\s*\.\.\.`)
)

// returnedLiteral is the object literal a function expression returns: `() => ({...})`,
// `() => { return {...} }`, `function () { return {...} }`. "" when it is none of them.
func returnedLiteral(text string) string {
	t := strings.TrimSpace(text)
	if m := arrowHeadRe.FindString(t); m != "" {
		rest := strings.TrimSpace(t[len(m):])
		if strings.HasPrefix(rest, "(") {
			rest = strings.TrimSpace(rest[1:])
			if strings.HasPrefix(rest, "{") {
				return rest
			}
			return ""
		}
		if strings.HasPrefix(rest, "{") {
			if loc := returnLitRe.FindStringIndex(rest); loc != nil {
				return rest[loc[1]-1:]
			}
		}
		return ""
	}
	if funcHeadRe.MatchString(t) {
		if loc := returnLitRe.FindStringIndex(t); loc != nil {
			return t[loc[1]-1:]
		}
	}
	return ""
}

// literalMember is the text of member fields[0] (then fields[1] of that, ...) of the object literal
// that starts text; "" when text is no literal or does not state the member. A shorthand member
// (`{ baseUrl }`) is the name itself.
func literalMember(text string, fields []string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "(") {
		t = strings.TrimSpace(t[1:])
	}
	for _, field := range fields {
		if !strings.HasPrefix(t, "{") {
			return ""
		}
		body, ok := bracketBody(t)
		if !ok {
			return ""
		}
		val, found := "", false
		for _, entry := range splitTopCommas(body) {
			if spreadSkipRe.MatchString(entry) {
				continue
			}
			m := fieldKeyRe.FindStringSubmatch(entry)
			if m == nil {
				continue
			}
			key := m[1] + m[2] + m[3]
			if key != field {
				continue
			}
			if m[4] == ":" {
				val = strings.TrimSpace(entry[strings.Index(entry, ":")+1:])
			} else {
				val = key
			}
			found = true
			break
		}
		if !found {
			return ""
		}
		t = val
	}
	return strings.TrimSpace(t)
}

// bracketBody is the text inside the braces that open s.
func bracketBody(s string) (string, bool) {
	depth, q := 0, byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if q != 0 {
			if ch == '\\' {
				i++
			} else if ch == q {
				q = 0
			}
			continue
		}
		switch ch {
		case '"', '\'', '`':
			q = ch
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
			if depth == 0 {
				return s[1:i], true
			}
		}
	}
	return "", false
}

// splitTop splits at commas outside brackets and strings.
func splitTopCommas(s string) []string {
	var out []string
	depth, q, start := 0, byte(0), 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if q != 0 {
			if ch == '\\' {
				i++
			} else if ch == q {
				q = 0
			}
			continue
		}
		switch ch {
		case '"', '\'', '`':
			q = ch
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if strings.TrimSpace(s[start:]) != "" {
		out = append(out, s[start:])
	}
	return out
}

// fillParamMembers gives the members of the sink's function parameters (options.baseUrl,
// this.options.baseUrl) the value the construction sites state, when they agree on one. The
// parameters themselves stay parameters (a wrapper's callers fill those, calls_summary.go).
func (g *Graph) fillParamMembers(res *Resolver, fs *fileSites, c lexis.Call, v Value) Value {
	dotted := false
	for _, p := range v.Parts {
		if p.Kind == PartParam && strings.Contains(p.Text, ".") {
			dotted = true
		}
	}
	if !dotted || res.Index == nil {
		return v
	}
	cx := res.ctxAt(fs.file, c.Line)
	cx.scope = c.Scope
	out := Value{Sites: v.Sites, Entry: v.Entry}
	for _, p := range v.Parts {
		if p.Kind != PartParam || !strings.Contains(p.Text, ".") {
			out.Parts = append(out.Parts, p)
			continue
		}
		var val Value
		if i := strings.Index(p.Text, "()."); i > 0 {
			if _, fn, idx := res.nameDefs(cx, p.Text[:i]); fn != nil {
				val, _ = res.paramAccessorMember(cx, *fn, idx, p.Text[:i], p.Text[i+3:])
			}
		} else {
			val = res.lookupChain(cx, strings.Split(p.Text, "."))
		}
		if !val.Known() || len(val.Parts) == 1 && val.Parts[0].Kind == PartParam {
			out.Parts = append(out.Parts, p)
			continue
		}
		out = appendValue(out, val)
	}
	return out
}
