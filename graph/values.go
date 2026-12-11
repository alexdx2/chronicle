package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The value resolver: ONE mechanism that says what an expression of the code
// evaluates to, for every language family. It replaces the separate readers
// that each followed a constant, a base address, a channel name or a
// placeholder in their own way.
//
// An expression becomes a Value: a list of parts, each a literal, a parameter
// (a name the code fills in at run time), an environment variable, a config
// key, a config entry, or an unknown piece. The rules, in order:
//
//  1. literals and interpolations (${x}, {x}, #{x}, %s, {} with arguments);
//  2. concatenation, path appenders (join a base and segments), builder chains;
//  3. names: the enclosing scopes of the file, the file, imported symbols, the
//     repository-wide unique constant, the config table, function parameters
//     (followed through the call sites of the function); a name bound twice
//     to different values is unknown, never guessed;
//  4. an address: a literal host, a computed host (pattern), a key nothing
//     binds;
//  5. a key name is not a value.
//
// Depth is capped and cycles are cut. Every failure is a ValueNote with a
// ledger code. Spellings (which calls are transparent, which read the
// environment) are rows of scan/builtin/lexicon.yaml, never code.

// PartKind classifies one piece of a Value.
type PartKind uint8

// Part kinds.
const (
	PartLit     PartKind = iota // literal text
	PartParam                   // a name filled in at run time: {id}
	PartUnknown                 // a piece nothing could say
	PartEnv                     // an environment variable (Default: the literal default)
	PartKey                     // a config key no file of the repository binds
	PartEntry                   // a config entry of the table (Text: its address)
	PartIndex                   // a keyed table indexed by a parameter: Text the table, Key the parameter, Table where it is written
)

// Part is one piece of a Value.
type Part struct {
	Kind    PartKind
	Text    string
	Default string
	// Key and Table: a PartIndex is `table[key]` where key is a parameter a caller fills in; a wrapper summary
	// resolves it with the caller's literal (tableEntry).
	Key   string
	Table PrefixSite
	// Fn: a PartIndex read through a function of the file that returns an expression of the entry (tableFnCall).
	Fn PrefixSite
}

// ValueNote is one thing the resolver could not decide, with a ledger code.
type ValueNote struct{ Code, Detail string }

// Value is what an expression evaluates to.
type Value struct {
	Parts []Part
	Sites []PrefixSite // every definition followed
	Notes []ValueNote
	// Entry is the first config entry the value came through, for evidence.
	Entry *ConfigEntry
}

// Bound says some piece is a value the code or the environment fixes (a
// literal, an env variable, a key, an entry), not only parameters.
func (v Value) Bound() bool {
	for _, p := range v.Parts {
		if p.Kind != PartParam && p.Kind != PartUnknown && p.Kind != PartIndex {
			return true
		}
	}
	return false
}

// Known says no piece is unknown.
func (v Value) Known() bool {
	for _, p := range v.Parts {
		if p.Kind == PartUnknown || p.Kind == PartIndex {
			return false
		}
	}
	return len(v.Parts) > 0
}

// Empty says the value has no part.
func (v Value) Empty() bool { return len(v.Parts) == 0 }

// Canonical writes the value in the one spelling the call classifier reads:
// literals as written, a parameter as {name}, an unknown piece as {?}, an env
// variable or key by its name, a config entry by its address.
func (v Value) Canonical() string {
	var b strings.Builder
	for _, p := range v.Parts {
		switch p.Kind {
		case PartParam:
			b.WriteString("{" + p.Text + "}")
		case PartUnknown:
			b.WriteString("{?}")
		case PartIndex:
			b.WriteString("{" + p.Text + "[" + p.Key + "]}")
		default:
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// Seg is one piece of a path.
type Seg struct {
	Lit     string
	Param   string
	Unknown bool
}

// Address is a value read as an address.
type Address struct {
	Scheme, Host string
	HostPattern  string // computed host: "{tenant.region}.sensors.acme.internal"
	ConfigKey    string
	EnvVar       string
	Path         []Seg
}

var addrSchemeRe = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.\-]*)://`)

// Address reads the value as scheme, host and path.
func (v Value) Address() Address {
	var a Address
	if len(v.Parts) > 0 {
		switch v.Parts[0].Kind {
		case PartEnv:
			a.EnvVar = v.Parts[0].Text
		case PartKey:
			a.ConfigKey = v.Parts[0].Text
		}
	}
	s := v.Canonical()
	rest := s
	if m := addrSchemeRe.FindStringSubmatch(rest); m != nil {
		a.Scheme, rest = strings.ToLower(m[1]), rest[len(m[0]):]
		host := rest
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host, rest = host[:i], rest[i:]
		} else {
			rest = ""
		}
		if strings.ContainsAny(host, "{}") {
			a.HostPattern = host
		} else {
			a.Host = host
		}
	} else if a.EnvVar != "" || a.ConfigKey != "" {
		name := v.Parts[0].Text
		rest = strings.TrimPrefix(s, name)
	}
	rest = strings.ReplaceAll(rest, "{?}", "\x00")
	for _, seg := range strings.Split(strings.Split(strings.Trim(rest, "/"), "?")[0], "/") {
		seg = strings.ReplaceAll(seg, "\x00", "{?}")
		switch {
		case seg == "":
		case seg == "{?}":
			a.Path = append(a.Path, Seg{Unknown: true})
		case strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && strings.Count(seg, "{") == 1:
			a.Path = append(a.Path, Seg{Param: seg[1 : len(seg)-1]})
		case strings.Contains(seg, "{?}"):
			a.Path = append(a.Path, Seg{Unknown: true})
		default:
			a.Path = append(a.Path, Seg{Lit: seg})
		}
	}
	return a
}

// PathPattern writes the path with every unknown segment as ** ("" when the
// path has none).
func (a Address) PathPattern() string {
	unknown := false
	var b strings.Builder
	for _, s := range a.Path {
		b.WriteString("/")
		switch {
		case s.Unknown:
			b.WriteString("**")
			unknown = true
		case s.Param != "":
			b.WriteString("{" + s.Param + "}")
		default:
			b.WriteString(s.Lit)
		}
	}
	if !unknown {
		return ""
	}
	return b.String()
}

// Value builders.

func litValue(s string) Value {
	if s == "" {
		return Value{}
	}
	return Value{Parts: []Part{{Kind: PartLit, Text: s}}}
}

func unknownValue() Value { return Value{Parts: []Part{{Kind: PartUnknown}}} }

func paramValue(name string) Value { return Value{Parts: []Part{{Kind: PartParam, Text: name}}} }

func (v *Value) merge(o Value) {
	v.Sites = append(v.Sites, o.Sites...)
	v.Notes = append(v.Notes, o.Notes...)
	if v.Entry == nil {
		v.Entry = o.Entry
	}
}

func appendValue(a, b Value) Value {
	out := Value{Parts: append(append([]Part{}, a.Parts...), b.Parts...)}
	out.merge(a)
	out.merge(b)
	// adjacent literals are one
	var ps []Part
	for _, p := range out.Parts {
		if n := len(ps); n > 0 && p.Kind == PartLit && ps[n-1].Kind == PartLit {
			ps[n-1].Text += p.Text
			continue
		}
		ps = append(ps, p)
	}
	out.Parts = ps
	return out
}

// joinValue joins b to a as path segments: one slash between them.
func joinValue(a, b Value) Value {
	if a.Empty() {
		return b
	}
	if b.Empty() {
		return a
	}
	a2 := Value{Parts: append([]Part{}, a.Parts...), Sites: a.Sites, Notes: a.Notes, Entry: a.Entry}
	if n := len(a2.Parts); a2.Parts[n-1].Kind == PartLit {
		a2.Parts[n-1].Text = strings.TrimRight(a2.Parts[n-1].Text, "/")
	}
	b2 := Value{Parts: append([]Part{}, b.Parts...), Sites: b.Sites, Notes: b.Notes, Entry: b.Entry}
	sep := "/"
	if b2.Parts[0].Kind == PartLit {
		b2.Parts[0].Text = strings.TrimLeft(b2.Parts[0].Text, "/")
		if strings.HasPrefix(b2.Parts[0].Text, "?") || strings.HasPrefix(b2.Parts[0].Text, "#") {
			sep = ""
		}
	}
	return appendValue(appendValue(a2, litValue(sep)), b2)
}

// Resolver evaluates expressions. Load reads one repository file with lexis
// (nil when unreadable); Index answers about other files; Cfg is the config
// table; Lex the vocabulary (nil: the embedded lexicon).
type Resolver struct {
	Load  func(path string) *lexis.File
	Cfg   *ConfigHosts
	Index *CodeIndex
	Lex   *lexicon.Lexicon

	visiting map[string]bool
	quiet    int
	notes    []ValueNote

	// holdParams is a function whose parameters stay parameters: a call
	// summary (calls_summary.go) wants the address as the function states it,
	// not as one of its callers fills it.
	holdParams struct {
		file  string
		scope int
		on    bool
	}
}

// maxValueDepth caps how many definitions one value follows.
const maxValueDepth = 6

func (r *Resolver) lx() *lexicon.Lexicon {
	if r.Lex == nil {
		r.Lex = lexicon.Default()
	}
	return r.Lex
}

func (r *Resolver) note(code, detail string) {
	if r.quiet > 0 {
		return
	}
	r.notes = append(r.notes, ValueNote{code, detail})
}

type vctx struct {
	file  string
	f     *lexis.File
	scope int
	line  int
	depth int
}

func (r *Resolver) ctxAt(file string, line int) vctx {
	c := vctx{file: file, line: line}
	if r.Load != nil {
		c.f = r.Load(file)
	}
	if c.f != nil && line > 0 {
		c.scope = scopeAtLine(c.f, line)
	}
	return c
}

func scopeAtLine(f *lexis.File, line int) int {
	best, span := 0, 1<<30
	for _, s := range f.Scopes {
		if s.Line <= line && line <= s.EndLine && s.EndLine-s.Line <= span {
			best, span = s.ID, s.EndLine-s.Line
		}
	}
	return best
}

// Resolve evaluates the expression written in file at line (0: unknown).
func (r *Resolver) Resolve(file, expr string, line int) Value {
	return r.resolveIn(r.ctxAt(file, line), expr, file)
}

func (r *Resolver) resolveIn(c vctx, expr, lexPath string) Value {
	v := r.evalText(c, expr, lexPath)
	v.Notes = append(v.Notes, r.notes...)
	r.notes = nil
	return v
}

func (r *Resolver) evalText(c vctx, expr, lexPath string) Value {
	if c.depth > maxValueDepth {
		r.note(CodeValDepth, "more than "+itoa(maxValueDepth)+" definitions deep: "+clip(expr))
		return unknownValue()
	}
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return Value{}
	}
	lf := lexis.ScanLex(lexPath, []byte(expr), r.Lex)
	if lf.Family == "" && c.f != nil && c.f.Family == lexicon.FallbackFamily {
		// an expression written in a file read with the fallback syntax is read with it (spec W12 B2)
		lf = lexis.ScanFallback(lexPath, []byte(expr), r.Lex)
	}
	if lf.Family == "" {
		return unknownValue()
	}
	p := &px{r: r, c: c, f: lf, src: expr, end: len(lf.Toks)}
	v := p.expr()
	if p.i < p.end {
		// something the grammar did not read: what was read stands, the rest is unknown
		v = appendValue(v, unknownValue())
	}
	return v
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

func itoa(n int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + itoaN(n)) }

func itoaN(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// px parses and evaluates one expression over the tokens lexis made of it.
type px struct {
	r    *Resolver
	c    vctx
	f    *lexis.File
	src  string
	i    int
	end  int
	php  bool
	peek int
}

// interpPrefix says the token at i is an interpolator word of the family written right before a string literal.
func (p *px) interpPrefix(i int) bool {
	return interpPrefixAt(p.r.lx(), p.f, i, p.end)
}

// interpPrefixAt: toks[i] is a word the family lists in interp_prefixes and the next token is a string that starts
// where the word ends.
func interpPrefixAt(lx *lexicon.Lexicon, f *lexis.File, i, end int) bool {
	if f == nil || i < 0 || i+1 >= end || f.Toks[i].Kind != lexis.Ident || f.Toks[i+1].Kind != lexis.Str || f.Toks[i].End != f.Toks[i+1].Off {
		return false
	}
	syn, ok := lx.Syntax(f.Family)
	return ok && lexicon.HasWord(syn.InterpPrefixes, f.Toks[i].Text)
}

func (p *px) tok(i int) (lexis.Tok, bool) {
	if i < 0 || i >= p.end {
		return lexis.Tok{}, false
	}
	return p.f.Toks[i], true
}

func (p *px) isP(i int, s string) bool {
	t, ok := p.tok(i)
	return ok && (t.Kind == lexis.Punct || t.Kind == lexis.Op) && t.Text == s
}

func (p *px) isWord(i int, s string) bool {
	t, ok := p.tok(i)
	return ok && t.Kind == lexis.Ident && t.Text == s
}

// closeOf returns the index of the bracket that closes the one at i.
func (p *px) closeOf(i int) int {
	depth := 0
	for k := i; k < p.end; k++ {
		t := p.f.Toks[k]
		if t.Kind != lexis.Punct {
			continue
		}
		switch t.Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return p.end
}

// splitArgs splits toks (a, b) at top-level commas.
func (p *px) splitArgs(a, b int) [][2]int {
	var out [][2]int
	depth, start := 0, a
	for k := a; k < b; k++ {
		t := p.f.Toks[k]
		if t.Kind == lexis.Punct {
			switch t.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			case ",":
				if depth == 0 {
					out = append(out, [2]int{start, k})
					start = k + 1
				}
			}
		}
	}
	if start < b {
		out = append(out, [2]int{start, b})
	}
	return out
}

// sub evaluates tokens [a,b) in the same context.
func (p *px) sub(a, b int) Value {
	q := &px{r: p.r, c: p.c, f: p.f, src: p.src, i: a, end: b}
	v := q.expr()
	if q.i < q.end {
		v = appendValue(v, unknownValue())
	}
	return v
}

// argValue evaluates one argument, dropping a `name:` / `name=` keyword.
func (p *px) argValue(rg [2]int) Value {
	a := rg[0]
	if a+1 < rg[1] && p.f.Toks[a].Kind == lexis.Ident && (p.isP(a+1, ":") || p.isP(a+1, "=")) && !p.isP(a+2, "=") {
		a += 2
	}
	return p.sub(a, rg[1])
}

func (p *px) expr() Value {
	left := p.term()
	for p.i < p.end {
		switch {
		case p.isP(p.i, "+"), p.isP(p.i, ".") && p.phpConcat():
			p.i++
			right := p.term()
			left = appendValue(left, right)
		case p.isWord(p.i, "if") && p.r.famOf(p.c) == "python":
			// `a if cond else b`: either branch; a known one wins
			el := p.topWord(p.i+1, "else")
			if el < 0 {
				return left
			}
			p.i = p.end
			right := p.sub(el+1, p.end)
			left = alternative(left, right)
		case p.isP(p.i, "?") && !p.isP(p.i+1, "?") && !p.isP(p.i+1, "."):
			// `cond ? a : b`: the branches; the condition is left out
			col := p.topPunct(p.i+1, ":")
			if col < 0 {
				return left
			}
			a := p.sub(p.i+1, col)
			b := p.sub(col+1, p.end)
			p.i = p.end
			left = alternative(a, b)
		case p.isP(p.i, "?") && p.isP(p.i+1, "?"), p.isP(p.i, "||"), p.isWord(p.i, "or"):
			if p.isP(p.i, "?") {
				p.i++
			}
			p.i++
			right := p.term()
			left = alternative(left, right)
		default:
			return left
		}
	}
	return left
}

// topWord finds the word at bracket depth 0 in [a, end).
func (p *px) topWord(a int, w string) int {
	depth := 0
	for k := a; k < p.end; k++ {
		t := p.f.Toks[k]
		if t.Kind == lexis.Punct {
			switch t.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if depth == 0 && t.Kind == lexis.Ident && t.Text == w {
			return k
		}
	}
	return -1
}

// topPunct finds the punctuation at bracket depth 0 in [a, end).
func (p *px) topPunct(a int, s string) int {
	depth := 0
	for k := a; k < p.end; k++ {
		t := p.f.Toks[k]
		if t.Kind == lexis.Punct {
			switch t.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
			if depth == 0 && t.Text == s {
				return k
			}
		}
	}
	return -1
}

// phpConcat: in PHP a lone dot between operands is concatenation.
func (p *px) phpConcat() bool {
	return p.r.famOf(p.c) == "php"
}

func (r *Resolver) famOf(c vctx) string {
	if c.f != nil {
		return c.f.Family
	}
	return r.lx().FamilyOf(c.file)
}

// alternative is `a ?? b`: an env read keeps b as its default, a known a wins.
func alternative(a, b Value) Value {
	if len(a.Parts) == 1 && a.Parts[0].Kind == PartEnv && a.Parts[0].Default == "" && b.Known() && len(b.Parts) == 1 && b.Parts[0].Kind == PartLit {
		a.Parts[0].Default = b.Parts[0].Text
		a.merge(b)
		return a
	}
	if a.Known() {
		return a
	}
	if b.Known() {
		return b
	}
	return a
}

func (p *px) term() Value {
	// prefix words and operators that do not change the text
	for p.i < p.end {
		t := p.f.Toks[p.i]
		if p.interpPrefix(p.i) {
			p.i++ // `s"$x/y"`: the word only says the string is a template (spec W12c D4)
			continue
		}
		if t.Kind == lexis.Ident && (t.Text == "new" || t.Text == "await" || t.Text == "not" || t.Text == "ref" || t.Text == "mut" || t.Text == "move") ||
			t.Kind == lexis.Punct && (t.Text == "!" || t.Text == "&" || t.Text == "*" || t.Text == "-") {
			p.i++
			continue
		}
		break
	}
	if p.i >= p.end {
		return Value{}
	}
	var cur *Value
	var chain []string
	method := ""
	accessor := "" // the one-name call the value comes from: cfg() in cfg().issuer
	t := p.f.Toks[p.i]
	startOff := t.Off
	switch {
	case t.Kind == lexis.Str:
		v := p.strValue(t.Str)
		cur = &v
		p.i++
	case t.Kind == lexis.Num:
		v := litValue(t.Text)
		cur = &v
		p.i++
	case t.Kind == lexis.Punct && t.Text == "(":
		cl := p.closeOf(p.i)
		v := p.sub(p.i+1, cl)
		cur = &v
		p.i = cl + 1
	case t.Kind == lexis.Punct && t.Text == "{":
		cl := p.closeOf(p.i)
		p.i = cl + 1
		return unknownValue()
	case t.Kind == lexis.Punct && t.Text == "@" && p.i+1 < p.end:
		chain = []string{"this"}
		p.i++
	case t.Kind == lexis.Ident:
		chain = []string{t.Text}
		p.i++
	default:
		p.i++
		return unknownValue()
	}
loop:
	for p.i < p.end {
		t := p.f.Toks[p.i]
		switch {
		case (t.Text == "." || t.Text == "?." || t.Text == "::" || t.Text == "->" || t.Text == "&.") && p.i+1 < p.end && p.f.Toks[p.i+1].Kind == lexis.Ident:
			if t.Text == "." && p.phpConcat() {
				break loop // in PHP a dot concatenates; members use ->
			}
			name := p.f.Toks[p.i+1].Text
			if cur != nil {
				method = name
			} else {
				chain = append(chain, name)
			}
			p.i += 2
		case t.Kind == lexis.Punct && t.Text == "(":
			cl := p.closeOf(p.i)
			args := p.splitArgs(p.i+1, cl)
			var v Value
			if cur != nil {
				v = p.call(cur, []string{method}, args, "")
			} else {
				end := cl
				if end >= p.end {
					end = p.end - 1
				}
				v = p.call(nil, chain, args, p.src[startOff:p.f.Toks[end].End])
				if len(chain) == 1 && len(args) == 0 {
					accessor = chain[0]
				}
			}
			if cur != nil {
				accessor = ""
			}
			cur, chain, method = &v, nil, ""
			p.i = cl + 1
		case t.Kind == lexis.Punct && t.Text == "[":
			cl := p.closeOf(p.i)
			if cur == nil && len(chain) > 0 {
				idx := p.sub(p.i+1, cl)
				v := p.index(chain, idx)
				cur, chain = &v, nil
			}
			p.i = cl + 1
		case t.Kind == lexis.Punct && t.Text == "!" && !p.isP(p.i+1, "="):
			p.i++
		case t.Kind == lexis.Ident && t.Text == "as":
			p.i = p.end
		default:
			break loop
		}
	}
	if cur != nil {
		if method != "" && accessor != "" && !cur.Known() {
			// cfg().issuer: the member of what a parameter function returns
			if _, fn, idx := p.r.nameDefs(p.c, accessor); fn != nil {
				if v, ok := p.r.paramAccessorMember(p.c, *fn, idx, accessor, method); ok {
					return v
				}
			}
		}
		return *cur
	}
	return p.r.lookupChain(p.c, chain)
}

// strValue turns a literal into a value: literal parts, interpolated parts
// evaluated, a parameter when the interpolated name is not known.
func (p *px) strValue(idx int) Value {
	if idx < 0 || idx >= len(p.f.Strs) {
		return unknownValue()
	}
	s := p.f.Strs[idx]
	var out Value
	for _, part := range s.Parts {
		if !part.IsExpr {
			out = appendValue(out, litValue(part.Lit))
			continue
		}
		out = appendValue(out, p.interp(part.Expr))
	}
	return out
}

// interp evaluates one interpolated expression: its value when the code
// fixes it, else a parameter named after the expression.
func (p *px) interp(expr string) Value {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return Value{}
	}
	p.r.quiet++
	v := p.r.evalText(p.c, expr, p.lexPath())
	p.r.quiet--
	if v.Known() || indexOnly(v) {
		return v
	}
	return paramValue(paramName(expr))
}

// indexOnly says the value is a keyed table read by a parameter (a PartIndex) and
// nothing else is unknown: an interpolated name that holds `table[key]` keeps the
// read, so a caller's literal picks the entry (W13b K1) instead of the name
// becoming a parameter of its own.
func indexOnly(v Value) bool {
	idx := false
	for _, pt := range v.Parts {
		switch pt.Kind {
		case PartUnknown:
			return false
		case PartIndex:
			idx = true
		}
	}
	return idx
}

func (p *px) lexPath() string {
	if p.c.file != "" {
		return p.c.file
	}
	return "x.ts"
}

var paramNameRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// paramName names a parameter after the last identifier of its expression
// (encodeURIComponent(damageId) -> damageId, tenant.region -> tenant.region).
func paramName(expr string) string {
	expr = strings.TrimSpace(expr)
	for strings.HasSuffix(expr, ")") {
		i := strings.LastIndex(expr, "(")
		if i <= 0 {
			break
		}
		inner := strings.TrimSpace(expr[i+1 : len(expr)-1])
		if inner == "" {
			expr = expr[:i]
			continue
		}
		expr = inner
	}
	expr = strings.Trim(expr, "$@ ")
	if m := regexp.MustCompile(`^[A-Za-z_][\w]*(?:(?:\.|->|::)[A-Za-z_][\w]*)*$`).FindString(expr); m != "" {
		return strings.ReplaceAll(strings.ReplaceAll(m, "->", "."), "::", ".")
	}
	if ids := paramNameRe.FindAllString(expr, -1); len(ids) > 0 {
		return ids[len(ids)-1]
	}
	return "value"
}

// call evaluates a call: recv is the value the method is called on (nil for a
// plain function), callee its name chain.
func (p *px) call(recv *Value, callee []string, args [][2]int, text string) Value {
	r := p.r
	lx := r.lx()
	name := ""
	if len(callee) > 0 {
		name = callee[len(callee)-1]
	}
	arg := func(i int) (Value, bool) {
		if i < len(args) {
			return p.argValue(args[i]), true
		}
		return Value{}, false
	}
	if recv != nil {
		switch {
		case lx.ValueWord("replace_methods", name):
			return p.replaceCall(*recv, args)
		case lx.ValueWord("transparent_methods", name):
			return *recv
		case lx.ValueWord("path_appenders", name):
			out := *recv
			for i := range args {
				a, _ := arg(i)
				out = joinValue(out, a)
			}
			return out
		case name == "format" && len(args) > 0:
			return p.format(*recv, args)
		}
		return *recv
	}
	// an accessor: `cfg.ctx()` where the method returns one field of its own value (spec W10 D3)
	if len(callee) == 2 && len(args) == 0 && r.Index != nil && r.Load != nil && !isRecv(callee[0]) {
		for _, fn := range r.Index.FuncsNamed(callee[1]) {
			ff := r.Load(fn.File)
			if ff == nil || fn.Scope < 0 || fn.Scope >= len(ff.Scopes) || typeScopeOf(ff, fn.Scope) < 0 {
				continue
			}
			s := ff.Scopes[fn.Scope]
			if ret, _ := returnExpr(ff, &s); ret != "" {
				if field := accessorField(ret, ff.Family); field != "" {
					if v := r.lookupChain(p.c, []string{callee[0], field}); v.Known() && len(v.Parts) > 0 && v.Bound() {
						return v
					}
				}
			}
		}
	}
	// a method of a name chain: baseUrl.replace(...), builder.path(x)
	if len(callee) > 1 {
		if lx.ValueWord("replace_methods", name) || lx.ValueWord("transparent_methods", name) {
			r.quiet++
			rv := r.lookupChain(p.c, callee[:len(callee)-1])
			r.quiet--
			if rv.Bound() || len(rv.Parts) == 1 && rv.Parts[0].Kind == PartParam {
				if lx.ValueWord("replace_methods", name) {
					return p.replaceCall(rv, args)
				}
				return rv
			}
		}
	}
	if _, ok := lx.DottedSuffix("env_calls", callee); ok && len(args) > 0 {
		key, _ := arg(0)
		if len(key.Parts) == 1 && key.Parts[0].Kind == PartLit {
			def := ""
			if d, ok := arg(1); ok && len(d.Parts) == 1 && d.Parts[0].Kind == PartLit {
				def = d.Parts[0].Text
			}
			return Value{Parts: []Part{{Kind: PartEnv, Text: key.Parts[0].Text, Default: def}}}
		}
	}
	if _, ok := lx.DottedSuffix("format_calls", callee); ok && len(args) > 0 {
		t, _ := arg(0)
		return p.format(t, args[1:])
	}
	if _, dotted := lx.DottedSuffix("path_appenders", callee); dotted || lx.ValueWord("path_appenders", name) {
		var out Value
		if len(callee) > 1 {
			r.quiet++
			rv := r.lookupChain(p.c, callee[:len(callee)-1])
			r.quiet--
			if rv.Known() && rv.Bound() {
				out = rv
			}
		}
		for i := range args {
			a, _ := arg(i)
			out = joinValue(out, a)
		}
		if !out.Empty() {
			return out
		}
	}
	if lx.ValueWord("transparent_calls", name) && len(args) > 0 {
		a, _ := arg(0)
		return a
	}
	// strings.TrimSpace(x): a transparent method called as a function of its subject
	if lx.ValueWord("transparent_methods", name) && len(args) > 0 {
		a, _ := arg(0)
		return a
	}
	// a module-level normaliser: a call whose first argument is an address value and whose other arguments are only
	// literals (a separator, a flag, a pattern) gives the address back (spec W10 C)
	if len(args) > 1 && recv == nil && len(callee) == 1 {
		if first, _ := arg(0); first.Bound() && !first.Empty() && (first.Parts[0].Kind == PartEnv || first.Parts[0].Kind == PartKey || first.Parts[0].Kind == PartEntry ||
			first.Parts[0].Kind == PartLit && strings.Contains(first.Parts[0].Text, "://")) {
			literalRest := true
			for i := 1; i < len(args); i++ {
				a, _ := arg(i)
				if len(a.Parts) != 1 || a.Parts[0].Kind != PartLit {
					literalRest = false
				}
			}
			if literalRest {
				return first
			}
		}
	}
	// a function of the repository that reads the environment by the name it is given
	if len(args) > 0 {
		if key, _ := arg(0); len(key.Parts) == 1 && key.Parts[0].Kind == PartLit && r.readsEnvOfParam(p.c, name, 0) {
			return Value{Parts: []Part{{Kind: PartEnv, Text: key.Parts[0].Text}}, Sites: []PrefixSite{{File: p.c.file, Line: p.c.line}}}
		}
	}
	// a function of the same file that reads a table by its parameter and returns an expression of the entry (spec W13b K1)
	if len(args) == 1 && recv == nil {
		if key, _ := arg(0); len(key.Parts) == 1 && (key.Parts[0].Kind == PartLit || key.Parts[0].Kind == PartParam) {
			if v, ok := p.tableFnCall(callee, key); ok {
				return v
			}
		}
	}
	// a zero-argument function of the same type that returns a named base (spec W8 K8)
	if len(args) == 0 && recv == nil {
		if v, ok := r.localBase(p.c, callee); ok {
			return v
		}
	}
	// an accessor of the repository that returns a config read with a default (spec W12e E3)
	if len(args) == 0 {
		if v, ok := r.accessorValue(p.c, callee); ok {
			return v
		}
	}
	// an accessor the config pass reads (config('services.x.url'), @Value, viper-style getters)
	if text != "" {
		if v, ok := r.configValue(p.c, text); ok {
			return v
		}
	}
	return unknownValue()
}

// replaceCall: recv.replace("{x}", v) gives the placeholder named x the value.
func (p *px) replaceCall(recv Value, args [][2]int) Value {
	if len(args) < 2 {
		return recv
	}
	old := p.argValue(args[0])
	if len(old.Parts) != 1 || old.Parts[0].Kind != PartLit {
		return recv // a regular expression: the text stands
	}
	key := strings.Trim(old.Parts[0].Text, "{}:<>$ ")
	if key == "" || key != strings.TrimSpace(old.Parts[0].Text) && !strings.ContainsAny(old.Parts[0].Text, "{}:<>$") {
		return recv
	}
	nv := p.argValue(args[1])
	if !strings.ContainsAny(old.Parts[0].Text, "{}:<>$") {
		return recv
	}
	if !nv.Known() {
		nv = paramValue(paramName(p.src[p.f.Toks[args[1][0]].Off:p.f.Toks[args[1][1]-1].End]))
	}
	var out Value
	for _, pt := range recv.Parts {
		switch {
		case pt.Kind == PartParam && pt.Text == key:
			out = appendValue(out, nv)
		case pt.Kind == PartLit && strings.Contains(pt.Text, old.Parts[0].Text):
			segs := strings.Split(pt.Text, old.Parts[0].Text)
			for i, s := range segs {
				if i > 0 {
					out = appendValue(out, nv)
				}
				out = appendValue(out, litValue(s))
			}
		default:
			out = appendValue(out, Value{Parts: []Part{pt}})
		}
	}
	out.merge(recv)
	return out
}

var fmtVerbRe = regexp.MustCompile(`%[-+# 0]*\d*(?:\.\d+)?[sdvqfx]|\{\d*\}|\{\d+:[^}]*\}`)

// format fills the placeholders of a template value with the arguments.
func (p *px) format(tmpl Value, args [][2]int) Value {
	var vals []Value
	for _, a := range args {
		v := p.argValue(a)
		if !v.Known() {
			v = paramValue(paramName(p.src[p.f.Toks[a[0]].Off:p.f.Toks[a[1]-1].End]))
		}
		vals = append(vals, v)
	}
	var out Value
	next := 0
	for _, pt := range tmpl.Parts {
		if pt.Kind != PartLit {
			out = appendValue(out, Value{Parts: []Part{pt}})
			continue
		}
		s := pt.Text
		for {
			loc := fmtVerbRe.FindStringIndex(s)
			if loc == nil {
				out = appendValue(out, litValue(s))
				break
			}
			out = appendValue(out, litValue(s[:loc[0]]))
			tok := s[loc[0]:loc[1]]
			idx := next
			if strings.HasPrefix(tok, "{") && len(tok) > 2 && tok[1] >= '0' && tok[1] <= '9' {
				n := 0
				for _, ch := range tok[1:] {
					if ch < '0' || ch > '9' {
						break
					}
					n = n*10 + int(ch-'0')
				}
				idx = n
			} else {
				next++
			}
			if idx < len(vals) {
				out = appendValue(out, vals[idx])
			} else {
				out = appendValue(out, unknownValue())
			}
			s = s[loc[1]:]
		}
	}
	out.merge(tmpl)
	for _, v := range vals {
		out.merge(v)
	}
	return out
}

// index evaluates root[key]: an environment read, else a config key.
func (p *px) index(chain []string, key Value) Value {
	lx := p.r.lx()
	if _, ok := lx.DottedSuffix("env_roots", chain); ok && len(key.Parts) == 1 && key.Parts[0].Kind == PartLit {
		return Value{Parts: []Part{{Kind: PartEnv, Text: key.Parts[0].Text}}}
	}
	if v, ok := p.indexTable(chain, key); ok {
		return v
	}
	if len(key.Parts) == 1 && key.Parts[0].Kind == PartLit {
		if v, ok := p.r.configValue(p.c, strings.Join(chain, ".")+`["`+key.Parts[0].Text+`"]`); ok {
			return v
		}
	}
	return unknownValue()
}

// configValue asks the config table about a symbol written in code.
func (r *Resolver) configValue(c vctx, text string) (Value, bool) {
	if r.Cfg == nil {
		return Value{}, false
	}
	if _, _, e, ok := r.Cfg.ResolveSymbol(c.file, text); ok {
		ec := e
		return Value{Parts: []Part{{Kind: PartEntry, Text: strings.TrimRight(e.URL, "/")}}, Entry: &ec}, true
	}
	if strings.Contains(text, ".") && identChainRe.MatchString(text) {
		if e, ok := r.Cfg.propertyEntry(c.file, text[strings.LastIndex(text, ".")+1:]); ok {
			ec := e
			return Value{Parts: []Part{{Kind: PartEntry, Text: strings.TrimRight(e.URL, "/")}}, Entry: &ec}, true
		}
	}
	return Value{}, false
}

var identChainRe = regexp.MustCompile(`^(?:this\.|self\.)?[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*$`)

// readsEnvOfParam: the repository function name, defined in the file or the
// index, reads the environment with its parameter idx as the variable name.
func (r *Resolver) readsEnvOfParam(c vctx, name string, idx int) bool {
	lx := r.lx()
	var checkFile func(f *lexis.File) bool
	checkFile = func(f *lexis.File) bool {
		if f == nil {
			return false
		}
		for _, s := range f.Scopes {
			if s.Kind != lexis.ScopeFunc || s.Name != name || idx >= len(s.Params) {
				continue
			}
			param := strings.TrimLeft(s.Params[idx], "$")
			// the body as code: a commented-out read does not make a reader
			body := string(f.LineSpan(s.Line, s.EndLine))
			if body == "" {
				continue
			}
			for _, root := range lx.Values.EnvRoots {
				if strings.Contains(body, root+"["+param+"]") {
					return true
				}
			}
			for _, cl := range lx.Values.EnvCalls {
				if strings.Contains(body, cl+"("+param) || strings.Contains(body, cl+"(&"+param) {
					return true
				}
			}
		}
		return false
	}
	if checkFile(c.f) {
		return true
	}
	if r.Load != nil {
		for _, fn := range r.Index.FuncsNamed(name) {
			if fn.File != c.file && checkFile(r.Load(fn.File)) {
				return true
			}
		}
	}
	return false
}

// ConstNamed is the resolver's rule for a name that is a constant of the
// repository: `Class.NAME` or `NAME`, defined once or by every definition with
// the same value (a name bound to different values is no constant). accept
// filters the values that count (nil: all).
func (c *ConfigHosts) ConstNamed(expr string, accept func(StringConst) bool) (StringConst, bool) {
	if c == nil || len(c.StringConsts) == 0 || !constExprRe.MatchString(expr) {
		return StringConst{}, false
	}
	parts := strings.Split(expr, ".")
	name, class := parts[len(parts)-1], ""
	if len(parts) > 1 {
		class = parts[len(parts)-2]
	}
	var hit StringConst
	n := 0
	for _, k := range c.StringConsts {
		if k.Name != name || class != "" && !strings.EqualFold(k.Class, class) || accept != nil && !accept(k) {
			continue
		}
		if n > 0 && k.Value != hit.Value {
			return StringConst{}, false
		}
		hit, n = k, n+1
	}
	return hit, n > 0
}

// Placeholder reads one `${key}` or `${key:default}` of a route: the value the
// module's configuration holds, else the default written in it.
func (r *Resolver) Placeholder(file, inner string) (val string, site *PrefixSite, ok bool) {
	key, def, hasDef := strings.Cut(inner, ":")
	if r.Cfg != nil {
		if v, found := r.Cfg.routeProp(file, strings.TrimSpace(key)); found {
			s := v.Site
			return v.Value, &s, true
		}
	}
	if hasDef {
		return def, nil, true
	}
	return "", nil, false
}

// accessorField reads `this.root`, `self.root`, `@root` and `$this->root`: the field an accessor returns ("" otherwise).
// The receiver words, the separators and the leader that stands for the receiver are the family's (lexicon).
func accessorField(expr, fam string) string {
	lx := lexicon.Default()
	e := strings.TrimSuffix(strings.TrimSpace(expr), ";")
	if f, ok := lx.SelfLeaderField(fam, e); ok && !strings.ContainsAny(f, ".:>( ") {
		return f
	}
	ref, ok := lexis.ParseRef(e, fam)
	if !ok || ref.Call || len(ref.Parts) != 2 {
		return ""
	}
	if self := ref.Parts[0]; lx.IsSelfWord(self) || lx.IsSelfWord(lx.BareName(fam, self)) || isSelfBare(lx, fam, self) {
		return lx.BareName(fam, ref.Parts[1])
	}
	return ""
}

// isSelfBare says a name is a receiver word once the family's sigil is cut off both (`$this` and `this`).
func isSelfBare(lx *lexicon.Lexicon, fam, name string) bool {
	for _, w := range lx.SelfWordsAll() {
		if lx.BareName(fam, w) == name {
			return true
		}
	}
	return false
}
