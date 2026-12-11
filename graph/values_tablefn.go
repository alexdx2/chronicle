package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A function that reads a table by its parameter (spec W13b K1). A function of the same file takes one
// parameter, binds the names of a table entry read by that parameter (`a, b = TABLE.read(param)`,
// `a = TABLE[param]`), and returns an expression made of those names. The shape decides, never the name of the
// function or of the read: the table is a literal the file assigns, the read is a call or an index whose one
// argument is the parameter, the entry is a literal list whose positions the names take. A caller that passes a
// literal gets the return expression evaluated on that entry's elements; a caller that passes its own
// parameter gets a PartIndex that remembers the function, so a wrapper summary puts the caller's literal in.

var (
	tableFnBindRe = regexp.MustCompile(`^\s*(?:\w+\s+)?[\[(]?\s*([A-Za-z_$][\w$]*(?:\s*,\s*[A-Za-z_$][\w$]*)*)\s*[\])]?\s*=\s*([^=].*?)\s*;?\s*$`)
	tableFnReadRe = regexp.MustCompile(`^([@\w$.:]+?)(?:\.[\w$]+!?\(\s*([A-Za-z_$][\w$]*)\s*\)|\[\s*([A-Za-z_$][\w$]*)\s*\])$`)
	returnWordRe  = regexp.MustCompile(`^\s*return\s+`)
)

// tableFnShape is what a function reads: the table it indexes, the names it binds, the expression it returns.
type tableFnShape struct {
	chain []string
	names []string
	ret   string
	param string
}

// tableFnShapeOf reads the shape of a one-parameter function; ok is false for any other function.
func tableFnShapeOf(f *lexis.File, fn *lexis.Scope) (tableFnShape, bool) {
	ps := realParams(fn.Params, f.Family)
	if len(ps) != 1 {
		return tableFnShape{}, false
	}
	param := strings.TrimLeft(ps[0], "$&*")
	masked := strings.Split(string(f.MaskedBytes()), "\n")
	var body []string
	for l := fn.Line + 1; l < fn.EndLine && l-1 < len(masked); l++ {
		if strings.TrimSpace(masked[l-1]) != "" {
			body = append(body, masked[l-1])
		}
	}
	if len(body) < 2 {
		return tableFnShape{}, false
	}
	sh := tableFnShape{param: param, ret: returnWordRe.ReplaceAllString(strings.TrimSpace(body[len(body)-1]), "")}
	for _, ln := range body[:len(body)-1] {
		m := tableFnBindRe.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		rd := tableFnReadRe.FindStringSubmatch(strings.TrimSpace(m[2]))
		if rd == nil || rd[2] != param && rd[3] != param {
			continue
		}
		if sh.chain != nil {
			return tableFnShape{}, false // two reads of a table: not the shape
		}
		for _, n := range strings.Split(m[1], ",") {
			sh.names = append(sh.names, strings.TrimSpace(n))
		}
		for _, c := range strings.FieldsFunc(rd[1], func(r rune) bool { return r == '.' || r == ':' }) {
			sh.chain = append(sh.chain, strings.TrimLeft(c, "@"))
		}
	}
	if sh.chain == nil || sh.ret == "" {
		return tableFnShape{}, false
	}
	return sh, true
}

// tableFnCall evaluates `name(arg)` for a function of the same file with the shape above.
func (p *px) tableFnCall(callee []string, key Value) (Value, bool) {
	r, c := p.r, p.c
	f := c.f
	if f == nil || len(callee) == 0 || len(callee) > 2 || len(callee) == 2 && !isRecv(callee[0]) || len(key.Parts) != 1 {
		return Value{}, false
	}
	name := callee[len(callee)-1]
	ts := typeScopeOf(f, c.scope)
	var fn *lexis.Scope
	for i := range f.Scopes {
		s := &f.Scopes[i]
		if s.Kind != lexis.ScopeFunc || s.Name != name || typeScopeOf(f, s.ID) != ts {
			continue
		}
		if fn != nil {
			return Value{}, false
		}
		fn = s
	}
	if fn == nil {
		return Value{}, false
	}
	sh, ok := tableFnShapeOf(f, fn)
	if !ok {
		return Value{}, false
	}
	dc := r.ctxAt(c.file, fn.Line)
	dc.depth = c.depth + 1
	defs := r.tableDefs(dc, sh.chain)
	if len(defs) == 0 {
		return Value{}, false
	}
	switch key.Parts[0].Kind {
	case PartLit:
		return r.tableFnEntry(c.file, fn.Line, defs, sh, key.Parts[0].Text), true
	case PartParam:
		d := defs[0]
		return Value{Parts: []Part{{Kind: PartIndex, Text: sh.chain[len(sh.chain)-1], Key: key.Parts[0].Text,
			Table: PrefixSite{File: d.file, Line: d.line}, Fn: PrefixSite{File: c.file, Line: fn.Line}}},
			Sites: []PrefixSite{{File: d.file, Line: d.line, Text: lineOfFile(r, d.file, d.line)}}}, true
	}
	return Value{}, false
}

// tableFnEntryAt resolves a PartIndex made by tableFnCall with the literal a caller passes.
func (r *Resolver) tableFnEntryAt(pt Part, key string) Value {
	f := (*lexis.File)(nil)
	if r.Load != nil {
		f = r.Load(pt.Fn.File)
	}
	if f == nil {
		return unknownValue()
	}
	for i := range f.Scopes {
		fn := &f.Scopes[i]
		if fn.Kind != lexis.ScopeFunc || fn.Line != pt.Fn.Line {
			continue
		}
		sh, ok := tableFnShapeOf(f, fn)
		if !ok {
			return unknownValue()
		}
		c := r.ctxAt(pt.Table.File, pt.Table.Line)
		var at []defRef
		for _, d := range r.tableDefs(c, sh.chain) {
			if d.file == pt.Table.File && d.line == pt.Table.Line {
				at = append(at, d)
			}
		}
		if len(at) == 0 {
			return unknownValue()
		}
		v := r.tableFnEntry(pt.Fn.File, fn.Line, at, sh, key)
		v.Notes = append(v.Notes, r.notes...)
		r.notes = nil
		return v
	}
	return unknownValue()
}

// tableFnEntry evaluates the return expression of the function on the elements of the entry of one literal key.
func (r *Resolver) tableFnEntry(file string, fnLine int, defs []defRef, sh tableFnShape, key string) Value {
	for _, d := range defs {
		ps, _ := tableLiteral(d.expr)
		for _, e := range ps {
			if e.Key != key {
				continue
			}
			elems := []string{e.Val}
			if inner, ok := listLiteral(e.Val); ok {
				elems = inner
			}
			if len(elems) < len(sh.names) {
				r.note(CodeValNoEntry, sh.chain[len(sh.chain)-1]+" entry \""+key+"\" has fewer elements than the function reads")
				return unknownValue()
			}
			expr := sh.ret
			for i, n := range sh.names {
				expr = replaceWord(expr, n, elems[i])
			}
			c := r.ctxAt(file, fnLine)
			c.depth++
			v := r.evalText(c, expr, file)
			v.Sites = append([]PrefixSite{{File: d.file, Line: d.line, Text: lineOfFile(r, d.file, d.line)}}, v.Sites...)
			return v
		}
	}
	r.note(CodeValNoEntry, sh.chain[len(sh.chain)-1]+" has no entry for the key \""+key+"\"")
	return unknownValue()
}

// listLiteral reads `[a, b]` as its elements.
func listLiteral(expr string) ([]string, bool) {
	t := strings.TrimSpace(expr)
	if len(t) < 2 || t[0] != '[' || closeIdx(t) != len(t)-1 {
		return nil, false
	}
	var out []string
	for _, e := range splitTop(t[1:len(t)-1], ',') {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out, len(out) > 0
}

// replaceWord replaces every whole-word occurrence of name outside quotes.
func replaceWord(s, name, with string) string {
	var b strings.Builder
	var q byte
	isW := func(c byte) bool {
		return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case q != 0:
			if c == q && s[i-1] != '\\' {
				q = 0
			}
		case c == '"' || c == '\'' || c == '`':
			q = c
		case strings.HasPrefix(s[i:], name) && (i == 0 || !isW(s[i-1]) && s[i-1] != '.') && (i+len(name) == len(s) || !isW(s[i+len(name)])):
			b.WriteString(with)
			i += len(name)
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}
