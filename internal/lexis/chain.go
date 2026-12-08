package lexis

import (
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// This file adds the structure the route and call passes read data flow from
// (spec W8 B0): which call a call is chained on, the trailing block of a call,
// and for each argument whether it is a lambda, a list or a map. It names no
// word of any framework: the shapes are the syntax of a family.

const maxLiteralDepth = 3

const maxLiteralItems = 64

// chainLinks fills Call.Recv: the call whose result a chained call is called on.
func (s *structure) chainLinks() {
	byEnd := map[int]int{} // end offset of a call -> its index
	for i, c := range s.f.Calls {
		if c.End > 0 {
			byEnd[c.End] = i
		}
	}
	// token index by start offset
	for i := range s.f.Calls {
		c := &s.f.Calls[i]
		c.Recv = -1
		if !c.Chained {
			continue
		}
		k := s.tokAt(c.Off)
		if k < 2 || !(s.is(k-1, ".") || s.is(k-1, "::") || s.is(k-1, "->") || s.is(k-1, "?.")) {
			continue
		}
		if j, ok := byEnd[s.t[k-2].End]; ok && j != i {
			c.Recv = j
		}
	}
}

// tokAt returns the index of the token that starts at a byte offset, -1 when none does.
func (s *structure) tokAt(off int) int {
	lo, hi := 0, len(s.t)
	for lo < hi {
		m := (lo + hi) / 2
		if s.t[m].Off < off {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < len(s.t) && s.t[lo].Off == off {
		return lo
	}
	return -1
}

// blockOf returns the scope of a trailing block that opens at token k (a `{` or a `do`), -1 when it opens none.
func (s *structure) blockOf(k int, c Call) int {
	if k < 0 || k >= len(s.t) || c.Decl {
		return -1
	}
	tk := s.t[k]
	id := s.tokScope[k]
	if id <= 0 || id >= len(s.f.Scopes) || k == 0 || s.tokScope[k-1] == id { // no scope opens here
		return -1
	}
	switch {
	case tk.Kind == Punct && tk.Text == "{" && tk.Line == c.EndLine:
		// `name(args) { }` is a call with a trailing block only where the family has such blocks
		// (Kotlin, Groovy, Scala); elsewhere it is a method declaration
		if syn, ok := s.lx.Syntax(s.fam); !ok || !syn.BlockCalls || s.f.Scopes[id].Kind == ScopeType {
			return -1
		}
		return id
	case tk.Kind == Ident && tk.Line == c.EndLine:
		if syn, ok := s.lx.Syntax(s.fam); ok && lexicon.HasWord(syn.BlockWords, tk.Text) {
			return id
		}
	}
	return -1
}

// blockScopeAt returns the scope a `{` at token k opens, -1 when it opens none (the block of a name-only call).
func (s *structure) blockScopeAt(k int) int {
	if k <= 0 || k >= len(s.t) || !s.is(k, "{") {
		return -1
	}
	id := s.tokScope[k]
	if id <= 0 || id >= len(s.f.Scopes) || s.tokScope[k-1] == id {
		return -1
	}
	return id
}

// ---- argument decoration -----------------------------------------------------

// decorate fills the lambda, list and map views of the argument made from tokens [a, b).
func (s *structure) decorate(arg *Arg, a, b, depth int) {
	arg.Lambda = -1
	if a >= b {
		return
	}
	syn, _ := s.lx.Syntax(s.fam)
	// a keyword or named argument: the value is what follows the name
	v := a
	if arg.Name != "" && b-a > 1 {
		v = a + 2
	}
	if v >= b {
		return
	}
	if s.lambda(arg, v, b, syn.PairArrow, syn.LambdaWords) {
		return
	}
	if depth >= maxLiteralDepth {
		return
	}
	// `"k" => v` at the top of an argument
	if syn.PairArrow {
		if k := s.topOp(v, b, "=>"); k > v {
			key, val := s.mkArg(v, k, depth+1), s.mkArg(k+1, b, depth+1)
			arg.Pairs = []Pair{{key, val}}
			return
		}
	}
	t0 := s.t[v]
	switch {
	case t0.Kind == Punct && t0.Text == "[" && s.match[v] == b-1:
		arg.Items = s.items(v+1, b-1, depth+1)
	case t0.Kind == Punct && t0.Text == "(" && s.match[v] == b-1 && len(s.splitTop(v+1, b-1)) > 1:
		arg.Items = s.items(v+1, b-1, depth+1)
	case t0.Kind == Punct && t0.Text == "{" && s.match[v] == b-1:
		arg.Pairs = s.pairs(v+1, b-1, depth+1, syn.PairArrow)
	case t0.Kind == Ident && s.is(v+1, "[") && s.t[v+1].Off == t0.End && s.match[v+1] == b-1 && !s.lx.IsControlKeyword(t0.Text): // `%w[..]`, `vec![..]` forms
		arg.Items = s.items(v+2, b-1, depth+1)
	case t0.Kind == Punct && t0.Text == "%" && v+2 < b && s.is(v+2, "[") && s.match[v+2] == b-1:
		arg.Items = s.items(v+3, b-1, depth+1)
	}
}

func (s *structure) mkArg(a, b, depth int) Arg {
	arg := Arg{Off: s.t[a].Off, End: s.t[b-1].End, Line: s.t[a].Line, Str: -1}
	arg.Text = s.argText(arg.Off, arg.End)
	if nm, ok := s.ident(a); ok && b-a > 1 && (s.is(a+1, "=") || (s.is(a+1, ":") && !s.is(a+1, "::"))) {
		arg.Name = nm
	}
	v := a
	if arg.Name != "" {
		v = a + 2
	}
	if v < b && b-v == 1 && s.t[v].Kind == Str {
		arg.Str = s.t[v].Str
	}
	s.decorate(&arg, a, b, depth)
	return arg
}

func (s *structure) items(a, b, depth int) []Arg {
	var out []Arg
	for i, seg := range s.splitTop(a, b) {
		if i >= maxLiteralItems {
			break
		}
		out = append(out, s.mkArg(seg[0], seg[1], depth))
	}
	return out
}

// pairs reads the entries of a map literal: `k: v`, `"k": v`, `k => v`, `[k]: v`.
func (s *structure) pairs(a, b, depth int, arrow bool) []Pair {
	var out []Pair
	for i, seg := range s.splitTop(a, b) {
		if i >= maxLiteralItems {
			break
		}
		x, y := seg[0], seg[1]
		k := -1
		if arrow {
			k = s.topOp(x, y, "=>")
		}
		if k < 0 {
			k = s.topPunct(x, y, ":")
		}
		if k <= x || k+1 >= y {
			continue // a shorthand entry or a spread names no value
		}
		out = append(out, Pair{Key: s.mkArg(x, k, depth), Val: s.mkArg(k+1, y, depth)})
	}
	return out
}

// topOp finds an operator token at the top level of [a, b).
func (s *structure) topOp(a, b int, op string) int {
	for k := a; k < b; k++ {
		tk := s.t[k]
		if tk.Kind == Punct && (tk.Text == "(" || tk.Text == "[" || tk.Text == "{") && s.match[k] > k && s.match[k] < b {
			k = s.match[k]
			continue
		}
		if tk.Kind == Op && tk.Text == op {
			return k
		}
	}
	return -1
}

func (s *structure) topPunct(a, b int, p string) int {
	for k := a; k < b; k++ {
		tk := s.t[k]
		if tk.Kind == Punct && (tk.Text == "(" || tk.Text == "[" || tk.Text == "{") && s.match[k] > k && s.match[k] < b {
			k = s.match[k]
			continue
		}
		if tk.Kind == Punct && tk.Text == p {
			return k
		}
	}
	return -1
}

// lambda reads tokens [a, b) as a function literal.
func (s *structure) lambda(arg *Arg, a, b int, pairArrow bool, words []string) bool {
	t0 := s.t[a]
	k := a
	for k < b-1 && s.t[k].Kind == Ident && (s.t[k].Text == "async" || s.t[k].Text == "move" || s.t[k].Text == "static") {
		k++
	}
	t0 = s.t[k]
	set := func(scope int, params []string, bodyA, bodyB int) bool {
		arg.Fn, arg.Lambda, arg.FnParams, arg.BodyOff, arg.BodyEnd = true, scope, params, bodyA, bodyB
		return true
	}
	body := func(from int) (int, int, int) { // scope, body span of what follows token index from
		if from >= b {
			return -1, 0, 0
		}
		if s.is(from, "{") && s.match[from] > 0 && s.match[from] < b {
			id := s.tokScope[from]
			if id > 0 && id < len(s.f.Scopes) {
				return id, s.t[from].Off, s.t[s.match[from]].End
			}
		}
		return -1, s.t[from].Off, s.t[b-1].End
	}
	// a function literal by keyword: `function (x) { }`, `func(c *C) { }`, `fn(x) => e`, `lambda x: e`
	if t0.Kind == Ident && (s.lx.IsFuncKeyword(t0.Text) || containsStr(words, t0.Text)) {
		n := k + 1
		if nm, ok := s.ident(n); ok && !s.is(n+1, "(") && containsStr(words, t0.Text) { // lambda x, y: e
			var params []string
			for m := n; m < b && !s.is(m, ":"); m++ {
				if nm, ok = s.ident(m); ok {
					params = append(params, nm)
				}
			}
			if c := s.topPunct(n, b, ":"); c >= 0 && c+1 < b {
				return set(-1, params, s.t[c+1].Off, s.t[b-1].End)
			}
			return false
		}
		if s.is(n, "(") && s.match[n] > 0 && s.match[n] < b {
			params := s.paramNames(n)
			rest := s.match[n] + 1
			// `use (..)`, a return type, then `{` or `=>`
			for m := rest; m < b; m++ {
				if s.is(m, "{") {
					sc, off, end := body(m)
					return set(sc, params, off, end)
				}
				if tk := s.t[m]; tk.Kind == Op && (tk.Text == "=>" || tk.Text == "->") && m+1 < b {
					sc, off, end := body(m + 1)
					return set(sc, params, off, end)
				}
				if s.is(m, "(") && s.match[m] > m {
					m = s.match[m]
				}
			}
			if containsStr(words, t0.Text) {
				if c := s.topPunct(rest, b, ":"); c >= 0 && c+1 < b {
					return set(-1, params, s.t[c+1].Off, s.t[b-1].End)
				}
			}
		}
		return false
	}
	// an arrow: `(a, b) => e`, `a -> e`, `->(a) { }`
	if !pairArrow {
		if m := s.topOp(a, b, "=>"); m >= a && m+1 < b {
			sc, off, end := body(m + 1)
			return set(sc, s.paramsBefore(a, m), off, end)
		}
	}
	if m := s.topOp(a, b, "->"); m >= a && m+1 < b {
		if m == a { // a stabby lambda: `->(v) { }`
			if s.is(m+1, "(") && s.match[m+1] > 0 && s.match[m+1]+1 < b {
				sc, off, end := body(s.match[m+1] + 1)
				return set(sc, s.paramNames(m+1), off, end)
			}
			sc, off, end := body(m + 1)
			return set(sc, nil, off, end)
		}
		sc, off, end := body(m + 1)
		return set(sc, s.paramsBefore(a, m), off, end)
	}
	// a block that starts with its parameters: `{ v -> .. }`, `{ v in .. }`
	if t0.Kind == Punct && t0.Text == "{" && s.match[k] > 0 && s.match[k] < b {
		if m := s.topOp(k+1, s.match[k], "->"); m > k+1 {
			if id := s.tokScope[k]; id > 0 && id < len(s.f.Scopes) {
				params := s.paramsBefore(k+1, m)
				if len(s.f.Scopes[id].Params) == 0 {
					s.f.Scopes[id].Params = params
				}
				return set(id, params, s.t[k].Off, s.t[s.match[k]].End)
			}
		}
	}
	// a closure: `|v| e`, `move |v| { }`
	if (t0.Kind == Punct && t0.Text == "|") || (t0.Kind == Op && t0.Text == "||") {
		var params []string
		m := k + 1
		if t0.Text == "|" {
			for ; m < b && !s.is(m, "|"); m++ {
				if nm, ok := s.ident(m); ok && !s.is(m+1, "::") && !s.is(m-1, ":") && !s.is(m-1, "::") {
					params = append(params, nm)
				}
			}
			m++
		}
		if m < b {
			sc, off, end := body(m)
			return set(sc, params, off, end)
		}
	}
	return false
}

// paramsBefore reads the parameter names written before an arrow at m: `(a, b)`, `a`, `a, b`.
func (s *structure) paramsBefore(a, m int) []string {
	if s.is(m-1, ")") && s.match[m-1] >= a {
		return s.paramNames(s.match[m-1])
	}
	var out []string
	for k := a; k < m; k++ {
		if nm, ok := s.ident(k); ok {
			out = append(out, nm)
		}
	}
	return out
}

func containsStr(l []string, w string) bool {
	for _, x := range l {
		if x == w {
			return true
		}
	}
	return false
}

// blockParams reads the parameters of a trailing block: `do |a, b|` (Ruby) or `{ a, b -> ..` (Kotlin)
// that follow the opener at token k.
func (s *structure) blockParams(k, scope int) {
	if scope <= 0 || scope >= len(s.f.Scopes) || len(s.f.Scopes[scope].Params) > 0 {
		return
	}
	var out []string
	switch {
	case s.is(k+1, "|") && s.t[k+1].Line == s.t[k].Line:
		for m := k + 2; m < len(s.t) && !s.is(m, "|"); m++ {
			if nm, ok := s.ident(m); ok {
				out = append(out, nm)
			}
		}
	case s.is(k, "{"):
		for m := k + 1; m < len(s.t) && s.t[m].Line == s.t[k].Line; m++ {
			if nm, ok := s.ident(m); ok {
				out = append(out, nm)
				continue
			}
			if s.is(m, ",") {
				continue
			}
			if tk := s.t[m]; tk.Kind == Op && tk.Text == "->" && len(out) > 0 {
				s.f.Scopes[scope].Params = out
			}
			return
		}
		return
	}
	s.f.Scopes[scope].Params = out
}

// ---- references ---------------------------------------------------------------

// Family names a syntax family (the lexicon's `families` values).
type Family = string

// Ref is an argument that only names something: `a::b::c`, `A.b`, `$a->b`, `pkg.Func`.
type Ref struct {
	Parts []string // the segments, separators dropped
	New   bool     // `new A(..)`, `A.new`, `A::new`
	Call  bool     // `a.b()`: the result of a call
}

// ParseRef reads the text of an argument as a reference. It says false for anything
// that is not a plain name path (literals, operators, lambdas, spaces inside).
func ParseRef(text string, fam Family) (Ref, bool) {
	syn, _ := lexicon.Default().Syntax(fam)
	seps := syn.RefSeparators
	if len(seps) == 0 {
		seps = []string{"."}
	}
	t := strings.TrimSpace(text)
	var r Ref
	for _, w := range syn.NewPrefix {
		if strings.HasPrefix(t, w+" ") {
			r.New = true
			t = strings.TrimSpace(t[len(w)+1:])
			break
		}
	}
	for trimmed := true; trimmed; {
		trimmed = false
		for _, l := range syn.RefLeaders {
			if strings.HasPrefix(t, l) {
				t = t[len(l):]
				trimmed = true
			}
		}
	}
	if strings.HasSuffix(t, "()") {
		r.Call = true
		t = strings.TrimSpace(strings.TrimSuffix(t, "()"))
	} else if i := strings.IndexByte(t, '('); i > 0 && strings.HasSuffix(t, ")") { // a construction with arguments: `A(..)`, `new A(..)`
		t = strings.TrimSpace(t[:i])
		r.Call = true
	}
	if t == "" {
		return Ref{}, false
	}
	var parts []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if sep := refSeparatorAt(t, i, seps); sep != "" {
			flush()
			i += len(sep) - 1
			continue
		}
		if c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80 {
			cur.WriteByte(c)
			continue
		}
		return Ref{}, false
	}
	flush()
	if len(parts) == 0 {
		return Ref{}, false
	}
	if n := len(parts); n > 1 && lexicon.HasWord(syn.NewMember, parts[n-1]) {
		r.New = true
		parts = parts[:n-1]
	}
	r.Parts = parts
	return r, true
}

// refSeparatorAt is the separator of the family that starts at t[i], "" when none does (the longest one wins).
func refSeparatorAt(t string, i int, seps []string) string {
	best := ""
	for _, s := range seps {
		if strings.HasPrefix(t[i:], s) && len(s) > len(best) {
			best = s
		}
	}
	return best
}
