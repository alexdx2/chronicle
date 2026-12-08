package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Local function bases (spec W8 K8): the resolver follows a call of a zero-argument function or
// method of the same type or module to its single return expression. A return expression that is a
// call chain with exactly one string literal for argument and no other address part names its base
// by that literal (`return disc.lookup("customers")`: the base is `customers`), as a config key
// the repository does not bind: the site is added deterministically, whatever the model said.

var (
	exprBodyRe = regexp.MustCompile(`\)\s*(?::\s*[\w<>\[\]?.,\s]+?\s*)?=>?\s*(\S.*?);?\s*$`)
)

// localBase evaluates `name()` / `this.name()`: the named base the function returns.
func (r *Resolver) localBase(c vctx, callee []string) (Value, bool) {
	f := c.f
	if f == nil || len(callee) == 0 || len(callee) > 2 || len(callee) == 2 && !isRecv(callee[0]) {
		return Value{}, false
	}
	name := callee[len(callee)-1]
	ts := typeScopeOf(f, c.scope)
	var fn *lexis.Scope
	for i := range f.Scopes {
		s := &f.Scopes[i]
		if s.Kind != lexis.ScopeFunc || s.Name != name || len(realParams(s.Params, f.Family)) != 0 {
			continue
		}
		if typeScopeOf(f, s.ID) != ts {
			continue
		}
		if fn != nil {
			return Value{}, false // two functions of the name: ambiguous
		}
		fn = s
	}
	if fn == nil {
		return Value{}, false
	}
	expr, line := returnExpr(f, fn)
	if expr == "" {
		return Value{}, false
	}
	lit, ok := namedBase(f.Path, expr)
	if !ok || !r.Cfg.namesPeer(lit) {
		return Value{}, false // a lookup of something else (a message, a setting) is no base
	}
	return Value{Parts: []Part{{Kind: PartKey, Text: lit}}, Sites: []PrefixSite{{File: c.file, Line: line, Text: lineText(f, line)}}}, true
}

func realParams(ps []string, family string) []string {
	syn, _ := lexicon.Default().Syntax(family)
	var out []string
	for _, p := range ps {
		if !lexicon.HasWord(syn.SelfWords, p) {
			out = append(out, p)
		}
	}
	return out
}

// returnExpr is the one return expression of a function ("" when it has none or several).
func returnExpr(f *lexis.File, fn *lexis.Scope) (string, int) {
	masked := strings.Split(string(f.MaskedBytes()), "\n")
	expr, line, n := "", 0, 0
	for l := fn.Line; l <= fn.EndLine && l-1 < len(masked); l++ {
		if m := returnLineRe().FindStringSubmatch(masked[l-1]); m != nil {
			expr, line = m[1], l
			n++
		}
	}
	if n == 1 {
		return expr, line
	}
	if n == 0 && fn.Line-1 < len(masked) {
		if m := exprBodyRe.FindStringSubmatch(masked[fn.Line-1]); m != nil && fn.EndLine <= fn.Line+1 {
			return m[1], fn.Line
		}
		// a body written on the line of the declaration: `{ return x }`
		if m := inlineReturnRe().FindStringSubmatch(masked[fn.Line-1]); m != nil && fn.EndLine <= fn.Line {
			return strings.TrimSpace(m[1]), fn.Line
		}
	}
	return "", 0
}

// namedBase reads a call chain with exactly one string literal argument and no other argument.
func namedBase(file, expr string) (string, bool) {
	lf := lexis.Scan(file, []byte(strings.TrimSpace(expr)), nil)
	if lf == nil || !lf.Known() || len(lf.Calls) == 0 {
		return "", false
	}
	lit, n := "", 0
	for _, c := range lf.Calls {
		for _, a := range c.Args {
			if a.Str < 0 || a.Str >= len(lf.Strs) {
				return "", false
			}
			parts := lf.Strs[a.Str].Parts
			if len(parts) != 1 || parts[0].IsExpr || strings.TrimSpace(parts[0].Lit) == "" {
				return "", false
			}
			lit = parts[0].Lit
			n++
		}
	}
	return lit, n == 1
}

// namesPeer says the repository itself names lit as a service: an application name of a module, the host of a
// gateway route, or the host of a configured address. A lookup by a name nothing of the repository calls
// a service names no base.
func (c *ConfigHosts) namesPeer(lit string) bool {
	if c == nil {
		return false
	}
	l := strings.ToLower(strings.TrimSpace(lit))
	for _, a := range c.AppNames {
		if strings.ToLower(a.Name) == l {
			return true
		}
	}
	for _, r := range c.Routes {
		if h := strings.ToLower(strings.TrimPrefix(r.URI, "lb://")); h == l || strings.HasPrefix(h, l+":") || strings.HasPrefix(h, l+"/") {
			return true
		}
	}
	for _, e := range c.Entries {
		if e.Host != "" && strings.ToLower(e.Host) == l {
			return true
		}
	}
	for _, e := range c.HostValues {
		if strings.ToLower(e.Host) == l {
			return true
		}
	}
	return false
}

// returnLineRe matches a line that is a return statement; inlineReturnRe a body written on one line: `{ return x }`.
// The word that opens the statement is the lexicon's (values.return_words).
func returnLineRe() *regexp.Regexp {
	lx := lexicon.Default()
	return lx.Pattern("return_line", func() string { return `^\s*` + lexicon.Alt(lx.Values.ReturnWords) + `\s+(.+?);?\s*$` })
}

func inlineReturnRe() *regexp.Regexp {
	lx := lexicon.Default()
	return lx.Pattern("return_inline", func() string {
		return `\{\s*` + lexicon.Alt(lx.Values.ReturnWords) + `\s+([^;{}]+?)\s*;?\s*\}`
	})
}
