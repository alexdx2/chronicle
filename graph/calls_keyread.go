package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A base read through a keyed read (W13b K2): an expression that is one call
// whose arguments are literal words only, the last of which ends in a word that
// says "address" (`:asset_url`, `"clients.fleet-url"`), reads the configuration
// key of that name. The shape decides, never the name of the function. It is
// read only where a base is expected: the receiver's base, the base argument of a
// pass-through wrapper, the base part of an address. A name filled by such a call
// is followed to the call.

// keyReadCallRe is a call written as a name chain and one parenthesised argument list.
var keyReadCallRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*(?:(?:\.|::)[A-Za-z_][A-Za-z0-9_]*)*[!?]?)\s*\((.*)\)$`)

var literalWordRe = regexp.MustCompile(`^(?::[A-Za-z_][A-Za-z0-9_]*[?!]?|[A-Za-z_][A-Za-z0-9_]*:)$`)

// keyEndsInAddressWord says the last word of a configuration key is one of the
// words calleeNameFromConfigKey treats as "address".
func keyEndsInAddressWord(key string) bool {
	segs := regexp.MustCompile(`[:.\[\]'"/]+`).Split(strings.TrimSpace(key), -1)
	for i := len(segs) - 1; i >= 0; i-- {
		var toks []string
		for _, part := range strings.FieldsFunc(segs[i], func(r rune) bool { return r == '_' || r == '-' || r == ' ' }) {
			for _, w := range camelSplitRe.FindAllString(part, -1) {
				toks = append(toks, splitAddressRun(w)...)
			}
		}
		if len(toks) == 0 {
			continue
		}
		return genericAddressWords[toks[len(toks)-1]]
	}
	return false
}

// keyReadBase reads expr, written in file at line, as a read of a configuration
// key: expr is the call itself, or a local name the function assigns the call to.
func (g *Graph) keyReadBase(file string, line int, expr string) (Value, bool) {
	expr = strings.TrimSpace(unwrapURL(expr))
	if expr == "" {
		return Value{}, false
	}
	if identOnlyRe.MatchString(expr) {
		e, ok := g.localAssignment(file, line, expr)
		if !ok {
			return Value{}, false
		}
		expr = e
	}
	m := keyReadCallRe.FindStringSubmatch(expr)
	if m == nil {
		return Value{}, false
	}
	// the call is the whole expression: its closing parenthesis is the last character
	open := strings.Index(expr, "(")
	if open < 0 || closeIdx(expr[open:]) != len(expr)-open-1 {
		return Value{}, false
	}
	args := splitTop(m[2], ',')
	if len(args) == 0 {
		return Value{}, false
	}
	last := ""
	for _, a := range args {
		t := strings.TrimSpace(a)
		w := ""
		switch {
		case literalWordRe.MatchString(t):
			w = strings.Trim(t, ":?!")
		case len(t) >= 2 && (t[0] == '"' || t[0] == '\'') && t[len(t)-1] == t[0] && !strings.ContainsAny(t[1:len(t)-1], "\"'`\\#$"+"{}"):
			w = t[1 : len(t)-1]
		default:
			return Value{}, false
		}
		if strings.TrimSpace(w) == "" {
			return Value{}, false
		}
		last = w
	}
	if !keyEndsInAddressWord(last) {
		return Value{}, false
	}
	return Value{Parts: []Part{{Kind: PartKey, Text: last}}}, true
}

// localAssignment is the expression a local name is assigned in the function
// around line (the last assignment before the line).
func (g *Graph) localAssignment(file string, line int, name string) (string, bool) {
	f := g.codeFile(file)
	if f == nil || line <= 0 {
		return "", false
	}
	scope := scopeAtLine(f, line)
	best := -1
	for i, a := range f.Assigns {
		if a.Name != name || a.Recv != "" || a.Kind == "member" || a.Line > line || !within(f, scope, a.Scope) {
			continue
		}
		if best < 0 || a.Line >= f.Assigns[best].Line {
			best = i
		}
	}
	if best < 0 {
		return "", false
	}
	return f.Assigns[best].Expr, true
}

// argBaseOfRepoFunc finds the base a call hands to a function of the repository:
// the function is declared once, a parameter of it is named like a base key (a row
// of calls.base_setters) and stands before the address in its list, and the call's
// argument for it reads as a base (a value, or a keyed read of a configuration key).
func (g *Graph) argBaseOfRepoFunc(fs *fileSites, c lexis.Call, urlIdx int) (Value, bool) {
	if urlIdx <= 0 || fs.generated {
		return Value{}, false
	}
	idx := g.resolver().Index
	if idx == nil {
		return Value{}, false
	}
	fns := idx.FuncsNamed(c.Name())
	if len(fns) != 1 {
		return Value{}, false
	}
	params := fns[0].Params
	for len(params) > 0 && isRecv(params[0]) {
		params = params[1:]
	}
	lx := g.lex()
	var positional []lexis.Arg
	for _, a := range c.Args {
		if a.Name == "" {
			positional = append(positional, a)
		}
	}
	urlPos := -1
	for i, a := range positional {
		if a.Off == c.Args[urlIdx].Off {
			urlPos = i
		}
	}
	for i, p := range params {
		if i >= urlPos || i >= len(positional) || !lx.CallWord("base_keys", strings.TrimLeft(p, "$")) {
			continue
		}
		expr := strings.TrimSpace(positional[i].Text)
		v := g.resolver().Resolve(fs.file, unwrapURL(expr), c.Line)
		if baseUsable(v) {
			return v, true
		}
		return g.keyReadBase(fs.file, c.Line, expr)
	}
	return Value{}, false
}
