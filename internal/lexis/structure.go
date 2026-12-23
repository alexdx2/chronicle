package lexis

import (
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// structure is the token-level pass: brackets, scopes, calls, annotations,
// assignments and imports. One pass per concern, all over the same tokens.
type structure struct {
	argBytes int // bytes of argument text copied so far (argText)
	f        *File
	lx       *lexicon.Lexicon
	t        []Tok
	match    []int // index of the matching bracket, -1
	hdr      []int // headerStart: where the header of a brace starts, by a token the walk back passes; -1 unknown
	tokScope []int
	fam      string

	retOf     map[int]int  // returnTypes: the `{` or `=>` that follows a return type -> the `)` before the type
	typeBrace map[int]bool // returnTypes: the `{` of an object type inside a return type
}

func newStructure(f *File, lx *lexicon.Lexicon) *structure {
	return &structure{f: f, lx: lx, t: f.Toks, fam: f.Family}
}

func (s *structure) run() {
	s.matchBrackets()
	s.tokScope = make([]int, len(s.t))
	switch s.fam {
	case "python":
		s.scopesIndent()
	case "ruby", "elixir":
		s.scopesEnd()
	case "clike", "dollar", "csharp", "rust", "php", lexicon.FallbackFamily:
		s.scopesBrace()
	}
	if s.fam == "hash" || s.fam == "sql" {
		return
	}
	s.calls()
	s.annots()
	s.assigns()
	s.imports()
}

func (s *structure) is(i int, text string) bool {
	return i >= 0 && i < len(s.t) && (s.t[i].Kind == Punct || s.t[i].Kind == Op) && s.t[i].Text == text
}
func (s *structure) ident(i int) (string, bool) {
	if i >= 0 && i < len(s.t) && s.t[i].Kind == Ident {
		return s.t[i].Text, true
	}
	return "", false
}
func (s *structure) word(i int, w string) bool {
	return i >= 0 && i < len(s.t) && s.t[i].Kind == Ident && s.t[i].Text == w
}

func (s *structure) matchBrackets() {
	s.match = make([]int, len(s.t))
	for i := range s.match {
		s.match[i] = -1
	}
	var st []int
	for i, tk := range s.t {
		if tk.Kind != Punct {
			continue
		}
		switch tk.Text {
		case "(", "[", "{":
			st = append(st, i)
		case ")", "]", "}":
			want := map[string]string{")": "(", "]": "[", "}": "{"}[tk.Text]
			// pop to the nearest opener of the same kind (tolerates stray brackets)
			for k := len(st) - 1; k >= 0; k-- {
				if s.t[st[k]].Text == want {
					s.match[st[k]], s.match[i] = i, st[k]
					st = st[:k]
					break
				}
			}
		}
	}
}

// ---- scopes -----------------------------------------------------------------

func (s *structure) addScope(sc Scope) int {
	sc.ID = len(s.f.Scopes)
	s.f.Scopes = append(s.f.Scopes, sc)
	return sc.ID
}

// paramNames reads the parameter names of the group opened at open.
func (s *structure) paramNames(open int) []string {
	cl := s.match[open]
	if cl < 0 {
		return nil
	}
	var out []string
	// the name comes before its type in these files (`r chi.Router`)
	nameFirst := nameFirst(s.f.Path)
	for _, seg := range s.splitTop(open+1, cl) {
		name := ""
		depth := 0
		for k := seg[0]; k < seg[1]; k++ {
			tk := s.t[k]
			if tk.Kind == Punct && strings.Contains("([{<", tk.Text) {
				depth++
			} else if tk.Kind == Punct && strings.Contains(")]}>", tk.Text) {
				depth--
			}
			if depth == 0 && tk.Kind == Punct && (tk.Text == ":" || tk.Text == "=") && name != "" {
				break
			}
			if depth == 0 && tk.Kind == Ident {
				if nameFirst && name != "" {
					break
				}
				name = tk.Text
			}
		}
		if name != "" && name != "self" && name != "cls" {
			out = append(out, name)
		}
	}
	return out
}

// splitTop splits the token range [a,b) at top-level commas.
func (s *structure) splitTop(a, b int) [][2]int {
	var segs [][2]int
	start := a
	for k := a; k < b; k++ {
		tk := s.t[k]
		if tk.Kind == Punct && (tk.Text == "(" || tk.Text == "[" || tk.Text == "{") && s.match[k] > k && s.match[k] < b {
			k = s.match[k]
			continue
		}
		if tk.Kind == Punct && tk.Text == "," {
			if k > start {
				segs = append(segs, [2]int{start, k})
			}
			start = k + 1
		}
	}
	if b > start {
		segs = append(segs, [2]int{start, b})
	}
	return segs
}

// scopesBrace builds scopes for brace languages in one pass.
func (s *structure) scopesBrace() {
	type frame struct{ id, closeTok int }
	stack := []frame{{0, len(s.t)}}
	paren := 0
	s.returnTypes()
	for i, tk := range s.t {
		top := stack[len(stack)-1].id
		s.tokScope[i] = top
		if tk.Kind != Punct {
			// body-less member of an interface-like scope
			if tk.Kind == Ident && s.f.Scopes[top].Interface && paren == 0 && s.is(i+1, "(") && s.t[i+1].Line == tk.Line {
				s.bodyless(i, top)
			}
			continue
		}
		switch tk.Text {
		case "(", "[":
			paren++
		case ")", "]":
			if paren > 0 {
				paren--
			}
		case "{":
			sc := s.classifyBrace(i)
			sc.Parent = top
			cl := s.match[i]
			if cl < 0 {
				cl = len(s.t) - 1
			}
			sc.EndLine = s.t[cl].Line
			id := s.addScope(sc)
			stack = append(stack, frame{id, cl})
			s.tokScope[i] = id
			paren = 0
		case "}":
			if len(stack) > 1 && stack[len(stack)-1].closeTok == i {
				s.tokScope[i] = stack[len(stack)-1].id
				stack = stack[:len(stack)-1]
				paren = 0
			}
		}
	}
}

// bodyless records a method declaration without a body inside an interface-like scope.
func (s *structure) bodyless(i, parent int) {
	if i > 0 && (s.is(i-1, "@") || s.is(i-1, ".") || s.word(i-1, "new") || s.is(i-1, "=")) {
		return
	}
	if s.lx.IsControlKeyword(s.t[i].Text) {
		return
	}
	cl := s.match[i+1]
	if cl < 0 {
		return
	}
	// skip the return type on the closing line
	k := cl + 1
	for k < len(s.t) && s.t[k].Line == s.t[cl].Line {
		tk := s.t[k]
		if tk.Kind == Punct && (tk.Text == "{" || tk.Text == "=" || tk.Text == ";") || tk.Kind == Op && tk.Text == "=>" {
			if tk.Text == ";" {
				break
			}
			return // has a body
		}
		k++
	}
	if k < len(s.t) && s.t[k].Line == s.t[cl].Line && s.is(k, "{") {
		return
	}
	// the next line may open the body with `{` (Allman)
	if k < len(s.t) && s.is(k, "{") {
		return
	}
	s.addScope(Scope{Parent: parent, Kind: ScopeFunc, Name: s.t[i].Text, Params: s.paramNames(i + 1), Line: s.t[i].Line, EndLine: s.t[cl].Line, BodyLess: true, nameTok: i})
}

// classifyBrace says what the `{` at i opens.
// headerStart walks back from the brace at i to the previous statement boundary (`;`, `{`, `}`), stepping over
// bracket groups, and returns the first token of the header. Where a walk ends depends only on a token it passes,
// so the end is remembered per token: without it a file whose statements end at the line (no `;`) is walked back
// to its start from every brace, which is quadratic in a dense file.
func (s *structure) headerStart(i int) int {
	if s.hdr == nil {
		s.hdr = make([]int, len(s.t))
		for k := range s.hdr {
			s.hdr[k] = -1
		}
	}
	h := i
	var passed []int // the tokens this walk is the first to pass
	for j := i - 1; j >= 0; j-- {
		tk := s.t[j]
		if tk.Kind == Punct {
			if m := s.match[j]; m >= 0 && (tk.Text == ")" || tk.Text == "]" || tk.Text == "}" && s.typeBrace[m]) {
				j = m
			} else if tk.Text == ";" || tk.Text == "{" || tk.Text == "}" {
				break
			}
		}
		h = j
		if s.hdr[j] >= 0 {
			h = s.hdr[j]
			break
		}
		passed = append(passed, j)
	}
	for _, j := range passed {
		s.hdr[j] = h
	}
	return h
}

func (s *structure) classifyBrace(i int) Scope {
	if s.typeBrace[i] {
		return Scope{Kind: ScopeBlock, Line: s.t[i].Line, nameTok: -1}
	}
	// header = tokens back to the previous statement boundary
	h := s.headerStart(i)
	// a brace inside an unclosed parenthesis is an argument (a destructuring pattern, an object, a lambda
	// body): its header starts after the last top-level comma, so the declaration the parenthesis belongs
	// to (`function f(a, { b }) {`) is not the header of the pattern
	for j := i - 1; j >= h; j-- {
		if s.is(j, ")") || s.is(j, "]") {
			if m := s.match[j]; m >= h && m < j {
				j = m
			}
			continue
		}
		if s.is(j, "(") && s.match[j] > i {
			h = j + 1
			for q := i - 1; q >= h; q-- {
				if s.is(q, ")") || s.is(q, "]") {
					if m := s.match[q]; m >= h && m < q {
						q = m
					}
					continue
				}
				if s.is(q, ",") {
					h = q + 1
					break
				}
			}
			break
		}
	}
	// 1. a type declaration. A type word inside parentheses, or where a type is written
	// (`body: object`, `Promise<object>`), names a type and declares none.
	for k := h; k < i; k++ {
		if (s.is(k, "(") || s.typeBrace[k]) && s.match[k] > k {
			k = s.match[k]
			continue
		}
		tk := s.t[k]
		if tk.Kind != Ident || !s.lx.IsTypeKeyword(tk.Text) {
			continue
		}
		if k > h && (s.is(k-1, ".") || s.is(k-1, "::") || s.is(k-1, ":") || s.is(k-1, "<") || s.is(k-1, "|") || s.is(k-1, "&")) {
			continue
		}
		name := ""
		nameTok := -1
		n := k + 1
		if s.is(n, "<") { // impl<T> Foo
			depth := 0
			for ; n < i; n++ {
				if s.is(n, "<") {
					depth++
				} else if s.is(n, ">") {
					depth--
					if depth == 0 {
						n++
						break
					}
				}
			}
		}
		if nm, ok := s.ident(n); ok && n < i {
			name, nameTok = nm, n
		}
		iface := tk.Text == "interface" || tk.Text == "protocol" || tk.Text == "trait"
		for m := h; m < k; m++ {
			if s.word(m, "abstract") {
				iface = true
			}
		}
		line := tk.Line
		if nameTok >= 0 {
			line = s.t[nameTok].Line
		}
		sc := Scope{Kind: ScopeType, Name: name, Line: line, Interface: iface, nameTok: nameTok}
		if nameTok >= 0 {
			o := nameTok + 1
			if s.is(o, "<") { // type parameters: class A<T>(val x: T)
				for depth := 0; o < i; o++ {
					if s.is(o, "<") {
						depth++
					} else if s.is(o, ">") {
						if depth--; depth == 0 {
							o++
							break
						}
					}
				}
			}
			if s.is(o, "(") && s.match[o] > o && s.match[o] < i {
				sc.Ctor = s.paramNames(o) // a primary constructor: Kotlin, Scala, C#, a Java record
			}
		}
		return sc
	}
	// 2. a function by keyword: the last one outside parentheses (an expression-bodied
	// function before it, `fun a() = x`, is not the one this brace opens)
	startK := h
	for k := h; k < i; k++ {
		if (s.is(k, "(") || s.typeBrace[k]) && s.match[k] > k {
			k = s.match[k]
			continue
		}
		if tk := s.t[k]; tk.Kind == Ident && s.lx.IsFuncKeyword(tk.Text) && !(k > h && (s.is(k-1, ".") || s.is(k-1, "::"))) {
			startK = k
		}
	}
	for k := startK; k < i; k++ {
		tk := s.t[k]
		if tk.Kind != Ident || !s.lx.IsFuncKeyword(tk.Text) || (k > h && (s.is(k-1, ".") || s.is(k-1, "::"))) {
			continue
		}
		n := k + 1
		if s.is(n, "*") {
			n++
		}
		open := -1
		name := ""
		nameTok := -1
		if nameFirst(s.f.Path) && s.is(n, "(") && s.match[n] > 0 && s.match[n]+1 < i { // Go receiver: func (r *T) Name(
			if nm, ok := s.ident(s.match[n] + 1); ok && s.is(s.match[n]+2, "(") {
				name, nameTok, open = nm, s.match[n]+1, s.match[n]+2
			}
		}
		if open < 0 {
			if nm, ok := s.ident(n); ok && n < i {
				name, nameTok = nm, n
				for m := n + 1; m < i; m++ {
					if s.is(m, "(") {
						open = m
						break
					}
				}
			} else if s.is(n, "(") {
				open = n
			}
		}
		sc := Scope{Kind: ScopeFunc, Name: name, Line: tk.Line, nameTok: nameTok}
		if nameTok >= 0 {
			sc.Line = s.t[nameTok].Line
		}
		if open >= 0 {
			sc.Params = s.paramNames(open)
		}
		return sc
	}
	// 3. arrow function: `(a, b) => {` or `a => {`
	if i > 0 && s.is(i-1, "=>") {
		sc := Scope{Kind: ScopeFunc, Line: s.t[i].Line, nameTok: -1}
		if cl, ok := s.retOf[i-1]; ok { // (a): T => {
			sc.Params = s.paramNames(s.match[cl])
		} else if s.is(i-2, ")") && s.match[i-2] >= 0 {
			sc.Params = s.paramNames(s.match[i-2])
		} else if nm, ok := s.ident(i - 2); ok {
			sc.Params = []string{nm}
		}
		return sc
	}
	// 3b. a call that is only a trailing block (`name {`, `"text".name {`): the scope is the call's lambda
	if syn, ok := s.lx.Syntax(s.fam); ok && syn.BlockCalls && i >= 1 && s.t[i-1].Kind == Ident {
		nm := s.t[i-1].Text
		if !s.lx.IsControlKeyword(nm) && !s.lx.IsTypeKeyword(nm) && !s.lx.IsFuncKeyword(nm) && !s.lx.IsBlockNonCall(nm) &&
			(i == 1 || s.is(i-2, ".") || s.t[i-2].Line != s.t[i-1].Line || s.is(i-2, "{") || s.is(i-2, "}") || s.is(i-2, ";")) {
			return Scope{Kind: ScopeFunc, Name: nm, Line: s.t[i-1].Line, nameTok: i - 1}
		}
	}
	// 4. method shorthand: `name(...) {` or `name(...): T {` / `-> T {` / `throws X {`
	for k := h; k < i; k++ {
		if !s.is(k, "(") || s.match[k] < 0 || s.match[k] >= i || k == h {
			continue
		}
		nm, ok := s.ident(k - 1)
		if !ok || s.lx.IsControlKeyword(nm) || s.lx.IsFuncKeyword(nm) {
			continue
		}
		if k-2 >= h && (s.is(k-2, ".") || s.is(k-2, "::") && !s.qualifiedDefinition(h, k-2) || s.is(k-2, "=") || s.is(k-2, "->") || s.word(k-2, "new")) {
			continue
		}
		okTail := true
		cl, typed := s.retOf[i]
		for m := s.match[k] + 1; m < i && !(typed && cl == s.match[k]); m++ {
			tk := s.t[m]
			if tk.Kind == Punct && strings.Contains("{};=(", tk.Text) || tk.Kind == Op && tk.Text != "->" {
				okTail = false
			}
		}
		if okTail {
			return Scope{Kind: ScopeFunc, Name: nm, Params: s.paramNames(k), Line: s.t[k-1].Line, nameTok: k - 1}
		}
	}
	// 5. an object literal / initializer
	if i > 0 {
		p := s.t[i-1]
		if p.Kind == Punct && strings.Contains("=(,:[?", p.Text) || p.Kind == Ident && (p.Text == "return" || p.Text == "yield") || (p.Kind == Op && p.Text == "=>") {
			return Scope{Kind: ScopeObject, Line: s.t[i].Line, nameTok: -1}
		}
	}
	return Scope{Kind: ScopeBlock, Line: s.t[i].Line, nameTok: -1}
}

// qualifiedDefinition: the `::` at index q is the one of `Result Type::name(..) {`, a member defined outside its type:
// a name before the type, and in front of it nothing but the words and signs of a type (no control keyword, no
// call, no assignment). A call written `if (Type::name(x)) {` or `x = Type::name(y) {` is no definition.
func (s *structure) qualifiedDefinition(h, q int) bool {
	if q-2 < h || q+1 >= len(s.t) {
		return false
	}
	if _, ok := s.ident(q - 1); !ok {
		return false
	}
	for m := h; m < q-1; m++ {
		tk := s.t[m]
		switch {
		case tk.Kind == Ident:
			if s.lx.IsControlKeyword(tk.Text) {
				return false
			}
		case (tk.Kind == Punct || tk.Kind == Op) && strings.Contains("::<>*&,", tk.Text) && len(tk.Text) <= 2:
		default:
			return false
		}
	}
	return true
}

// scopesIndent builds scopes for indentation languages (Python).
func (s *structure) scopesIndent() {
	type frame struct{ id, indent int }
	stack := []frame{{0, -1}}
	depth := 0
	lastLine := 0
	col := func(tk Tok) int {
		ls := s.f.lineStart[tk.Line-1]
		c := 0
		for k := ls; k < tk.Off; k++ {
			if s.f.Src[k] == '\t' {
				c += 8
			} else {
				c++
			}
		}
		return c
	}
	for i, tk := range s.t {
		first := i == 0 || s.t[i-1].Line < tk.Line
		if first && depth == 0 {
			c := col(tk)
			for len(stack) > 1 && stack[len(stack)-1].indent >= c {
				s.f.Scopes[stack[len(stack)-1].id].EndLine = lastLine
				stack = stack[:len(stack)-1]
			}
			w := tk.Text
			if tk.Kind == Ident && w == "async" && s.word(i+1, "def") {
				w, i = "def", i+1
			}
			if tk.Kind == Ident && (s.lx.IsFuncKeyword(w) || s.lx.IsTypeKeyword(w)) {
				if nm, ok := s.ident(i + 1); ok {
					sc := Scope{Parent: stack[len(stack)-1].id, Name: nm, Line: s.t[i+1].Line, nameTok: i + 1}
					if s.lx.IsTypeKeyword(w) {
						sc.Kind = ScopeType
					} else {
						sc.Kind = ScopeFunc
						if s.is(i+2, "(") {
							sc.Params = s.paramNames(i + 2)
						}
					}
					// body of "..." only
					k := i + 2
					if s.is(k, "(") && s.match[k] > 0 {
						k = s.match[k] + 1
					}
					for k < len(s.t) && !s.is(k, ":") && s.t[k].Line == s.t[i].Line {
						k++
					}
					if s.is(k, ":") && s.is(k+1, ".") && s.is(k+2, ".") && s.is(k+3, ".") {
						sc.BodyLess = true
					}
					id := s.addScope(sc)
					stack = append(stack, frame{id, c})
					s.f.Scopes[id].EndLine = tk.Line
				}
			}
		}
		s.tokScope[i] = stack[len(stack)-1].id
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth > 0 {
					depth--
				}
			}
		}
		lastLine = tk.Line
	}
	for len(stack) > 1 {
		s.f.Scopes[stack[len(stack)-1].id].EndLine = lastLine
		stack = stack[:len(stack)-1]
	}
}

// scopesEnd builds scopes for `do/def/class ... end` languages (Ruby, Elixir).
func (s *structure) scopesEnd() {
	type frame struct{ id int }
	stack := []int{0}
	loopLine := 0
	for i, tk := range s.t {
		s.tokScope[i] = stack[len(stack)-1]
		if tk.Kind != Ident {
			continue
		}
		first := i == 0 || s.t[i-1].Line < tk.Line
		afterDot := s.is(i-1, ".")
		open := ""
		switch {
		case afterDot:
		case s.lx.IsFuncKeyword(tk.Text) && tk.Text != "fn":
			open = "func"
		case s.lx.IsTypeKeyword(tk.Text):
			open = "type"
		case tk.Text == "do":
			if loopLine == tk.Line {
				loopLine = 0
			} else {
				open = "block"
			}
		case tk.Text == "begin" || tk.Text == "case" || (s.fam == "elixir" && tk.Text == "fn"):
			open = "block"
		case tk.Text == "if" || tk.Text == "unless" || tk.Text == "while" || tk.Text == "until" || tk.Text == "for":
			if first || s.is(i-1, "=") {
				open = "block"
				if tk.Text == "while" || tk.Text == "until" || tk.Text == "for" {
					loopLine = tk.Line
				}
			}
		case tk.Text == "end":
			if len(stack) > 1 {
				s.f.Scopes[stack[len(stack)-1]].EndLine = tk.Line
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if open == "" {
			continue
		}
		sc := Scope{Parent: stack[len(stack)-1], Line: tk.Line, nameTok: -1}
		switch open {
		case "func", "type":
			sc.Kind = ScopeFunc
			if open == "type" {
				sc.Kind = ScopeType
			}
			n := i + 1
			if s.word(n, "self") && s.is(n+1, ".") { // def self.name
				n += 2
			}
			if nm, ok := s.ident(n); ok {
				sc.Name, sc.nameTok, sc.Line = nm, n, s.t[n].Line
				for n+1 < len(s.t) && s.is(n+1, ".") { // module A.B
					if nn, ok := s.ident(n + 2); ok {
						sc.Name += "." + nn
						n += 2
					} else {
						break
					}
				}
				if sc.Kind == ScopeFunc {
					if s.is(n+1, "(") {
						sc.Params = s.paramNames(n + 1)
					} else {
						for k := n + 1; k < len(s.t) && s.t[k].Line == s.t[n].Line; k++ {
							if nm, ok := s.ident(k); ok && nm != "do" {
								sc.Params = append(sc.Params, nm)
							}
						}
					}
				}
			}
		default:
			sc.Kind = ScopeBlock
		}
		id := s.addScope(sc)
		stack = append(stack, id)
		s.tokScope[i] = id
	}
	for _, id := range stack[1:] {
		s.f.Scopes[id].EndLine = len(s.f.lineStart)
	}
}

// ---- calls ------------------------------------------------------------------

var notReceiver = map[string]bool{"new": true, "return": true, "else": true, "do": true, "await": true, "yield": true,
	"delete": true, "typeof": true, "throw": true, "in": true, "not": true, "and": true, "or": true, "void": false}

func (s *structure) calls() {
	for i, tk := range s.t {
		if tk.Kind != Ident {
			continue
		}
		op := i + 1
		if s.is(op, "<") && s.fam != "python" && s.fam != "ruby" && s.fam != "elixir" {
			// a call with type arguments: name<A, B>(args)
			if e := s.genericEnd(op); e > 0 {
				op = e
			}
		}
		if !s.is(op, "(") || s.t[op].Line != s.t[op-1].Line && op == i+1 {
			continue
		}
		cl := s.match[op]
		if cl < 0 || s.lx.IsControlKeyword(tk.Text) || s.lx.IsTypeKeyword(tk.Text) {
			continue
		}
		if i > 0 && s.is(i-1, "@") { // an annotation, read by annots()
			continue
		}
		c := Call{Line: tk.Line, EndLine: s.t[cl].Line, Off: tk.Off, End: s.t[cl].End, Scope: s.tokScope[i], Recv: -1, Block: -1}
		// receiver chain
		chain := []string{tk.Text}
		j := i
		for j >= 2 && (s.is(j-1, ".") || s.is(j-1, "::") || (s.is(j-1, "->") && s.memberArrow()) || s.is(j-1, "?.")) {
			if nm, ok := s.ident(j - 2); ok {
				chain = append([]string{nm}, chain...)
				j -= 2
				c.Off = s.t[j].Off
				c.Line = s.t[j].Line
				continue
			}
			if s.is(j-2, ")") || s.is(j-2, "]") {
				c.Chained = true
			}
			break
		}
		c.Callee = chain
		// declaration shapes
		if j >= 1 {
			prev := s.t[j-1]
			switch {
			case prev.Kind == Ident && s.lx.IsFuncKeyword(prev.Text):
				c.Decl = true
			case len(chain) == 1 && s.is(j-1, ")") && s.match[j-1] >= 1 && s.t[s.match[j-1]-1].Kind == Ident && s.lx.IsFuncKeyword(s.t[s.match[j-1]-1].Text): // Go receiver
				c.Decl = true
			case len(chain) == 1 && prev.Kind == Ident && !s.lx.IsControlKeyword(prev.Text) && !notReceiver[prev.Text] &&
				s.fam != "ruby" && s.fam != "python" && s.fam != "elixir":
				if cl+1 < len(s.t) && (s.is(cl+1, "{") || s.word(cl+1, "throws")) {
					c.Decl = true
				} else if s.f.Scopes[c.Scope].Interface {
					c.Decl = true
				}
			}
		}
		c.Args = s.args(op, cl)
		c.Block = s.blockOf(cl+1, c)
		if c.Block >= 0 {
			s.blockParams(cl+1, c.Block)
		}
		s.f.Calls = append(s.f.Calls, c)
	}
	if syn, ok := s.lx.Syntax(s.fam); ok && syn.CommandCalls {
		s.commandCalls()
	}
	if syn, ok := s.lx.Syntax(s.fam); ok && syn.BlockCalls {
		s.blockCalls()
	}
	sort.SliceStable(s.f.Calls, func(a, b int) bool { return s.f.Calls[a].Off < s.f.Calls[b].Off })
	s.chainLinks()
}

// blockCalls reads the calls that are only a trailing block: `name { }`, `recv.name { }`,
// `"text".name { }` (the literal receiver stands as the first argument, like `name("text") { }`).
// The call starts a statement or follows a `.`; a declaration head (`class A {`, `object : B {`) does not.
func (s *structure) blockCalls() {
	for i := 1; i+1 < len(s.t); i++ {
		tk := s.t[i]
		if tk.Kind != Ident || !s.is(i+1, "{") || s.t[i+1].Line != tk.Line || s.match[i+1] < 0 {
			continue
		}
		if s.lx.IsControlKeyword(tk.Text) || s.lx.IsTypeKeyword(tk.Text) || s.lx.IsFuncKeyword(tk.Text) || s.lx.IsBlockNonCall(tk.Text) {
			continue
		}
		chain := []string{tk.Text}
		j := i
		recv, chained := -1, false
		for j >= 2 && s.is(j-1, ".") {
			if nm, ok := s.ident(j - 2); ok {
				chain = append([]string{nm}, chain...)
				j -= 2
				continue
			}
			if s.t[j-2].Kind == Str {
				recv = j - 2
				j -= 2
			} else if s.is(j-2, ")") || s.is(j-2, "]") {
				chained = true
			}
			break
		}
		if recv < 0 && !chained && j >= 1 && !s.is(j-1, ".") {
			p := s.t[j-1]
			if p.Line == s.t[j].Line && !(p.Kind == Punct && (p.Text == "{" || p.Text == "}" || p.Text == ";")) {
				continue // `class Foo {`, `object : Bar {`: the word is part of a declaration head
			}
		}
		c := Call{Callee: []string{tk.Text}, Chained: chained, Line: tk.Line, EndLine: s.t[s.match[i+1]].Line, Off: tk.Off, End: s.t[i+1].End, Scope: s.tokScope[i], Recv: -1, Block: -1}
		c.Block = s.blockScopeAt(i + 1)
		s.blockParams(i+1, c.Block)
		if len(chain) > 1 {
			c.Callee = chain
			c.Off, c.Line = s.t[j].Off, s.t[j].Line
		}
		if recv >= 0 {
			rt := s.t[recv]
			c.Off, c.Line = rt.Off, rt.Line
			c.Args = []Arg{{Off: rt.Off, End: rt.End, Line: rt.Line, Text: string(s.f.Src[rt.Off:rt.End]), Str: rt.Str, Lambda: -1}}
		}
		s.f.Calls = append(s.f.Calls, c)
	}
}

// commandCalls reads the calls of a family that may leave out the parentheses:
// `get "/x", to: y`, `scope "/api", Web do`, `member do`, `Rails.application.routes.draw do`.
// A call starts a statement, is a chain of identifiers, and is followed on its own line by an
// argument (a literal, a name, a symbol, a list) or by `do`. It ends where the statement ends.
func (s *structure) commandCalls() {
	for i := 0; i < len(s.t); i++ {
		tk := s.t[i]
		if tk.Kind != Ident || !s.stmtStart(i) || s.lx.IsControlKeyword(tk.Text) || s.lx.IsFuncKeyword(tk.Text) || s.lx.IsTypeKeyword(tk.Text) || tk.Text == "end" || tk.Text == "do" {
			continue
		}
		chain := []string{tk.Text}
		j := i
		for s.is(j+1, ".") && j+2 < len(s.t) && s.t[j+2].Kind == Ident {
			chain = append(chain, s.t[j+2].Text)
			j += 2
		}
		n := j + 1
		if n >= len(s.t) || s.t[n].Line != s.t[j].Line {
			continue
		}
		nt := s.t[n]
		startsArg := nt.Kind == Str || nt.Kind == Num || nt.Kind == Ident ||
			(nt.Kind == Punct && (nt.Text == ":" && n+1 < len(s.t) && s.t[n+1].Kind == Ident && s.t[n+1].Off == nt.End || nt.Text == "["))
		if !startsArg {
			continue
		}
		if nt.Kind == Ident && (nt.Text == "if" || nt.Text == "unless" || nt.Text == "and" || nt.Text == "or" || nt.Text == "in" || nt.Text == "then" || nt.Text == "else") {
			continue
		}
		// the argument list ends at `do`, or where the statement ends
		end := n
		depth := 0
		for k := n; k < len(s.t); k++ {
			t := s.t[k]
			if depth == 0 && (k > n && s.t[k].Line > s.t[k-1].Line && s.stmtStart(k) || t.Kind == Ident && t.Text == "do") {
				break
			}
			if t.Kind == Punct && strings.Contains("([{", t.Text) {
				depth++
			} else if t.Kind == Punct && strings.Contains(")]}", t.Text) && depth > 0 {
				depth--
			}
			end = k + 1
		}
		c := Call{Callee: chain, Line: tk.Line, Off: tk.Off, Scope: s.tokScope[i], Recv: -1, Block: -1}
		if nt.Kind == Ident && nt.Text == "do" {
			c.EndLine, c.End = nt.Line, s.t[j].End
			c.Block = s.blockOf(n, c)
			s.blockParams(n, c.Block)
		} else {
			if end <= n {
				continue
			}
			c.Args = s.args(j, end)
			c.EndLine, c.End = s.t[end-1].Line, s.t[end-1].End
			if end < len(s.t) && s.t[end].Kind == Ident && s.t[end].Text == "do" {
				c.Block = s.blockOf(end, c)
				s.blockParams(end, c.Block)
			}
		}
		s.f.Calls = append(s.f.Calls, c)
	}
}

// genericEnd returns the index of the `(` that follows the type arguments
// opened at lt, 0 when the `<` is no type-argument list.
func (s *structure) genericEnd(lt int) int {
	depth := 0
	for k := lt; k < len(s.t) && k < lt+120; k++ {
		t := s.t[k]
		switch {
		case t.Kind == Punct && t.Text == "<":
			depth++
		case t.Kind == Punct && t.Text == ">":
			depth--
			if depth == 0 {
				if s.is(k+1, "(") && s.t[k+1].Line == t.Line {
					return k + 1
				}
				return 0
			}
		case t.Kind == Ident, t.Kind == Num:
		case t.Kind == Punct && strings.Contains(",.?[]&|:", t.Text), t.Kind == Op && (t.Text == "?." || t.Text == "::"):
		case t.Kind == Punct && s.fam == "clike" && strings.Contains("{};", t.Text): // an object type argument: get<{ Params: {id: string} }>(
		default:
			return 0
		}
	}
	return 0
}

// Limits that keep the text a file's calls copy proportional to the file: an
// argument's text is cut at maxArgText, and once the arguments of one file have
// copied argBudget bytes the rest keep only argStubText (their Off/End stay
// exact, so a reader can still slice the source). Nested calls otherwise copy
// their span once per level of nesting.
const (
	maxArgText  = 8192
	argBudget   = 4 << 20
	argStubText = 256
	maxCallArgs = 256
)

func (s *structure) argText(off, end int) string {
	n := end - off
	limit := maxArgText
	if s.argBytes > argBudget {
		limit = argStubText
	}
	if n > limit {
		n = limit
	}
	s.argBytes += n
	return strings.TrimSpace(string(s.f.Src[off : off+n]))
}

// args reads the arguments of the group opened at open (closing at cl).
func (s *structure) args(open, cl int) []Arg {
	var out []Arg
	for i, seg := range s.splitTop(open+1, cl) {
		if i >= maxCallArgs {
			break
		}
		a, b := seg[0], seg[1]
		arg := Arg{Off: s.t[a].Off, End: s.t[b-1].End, Line: s.t[a].Line, Str: -1, Lambda: -1}
		arg.Text = s.argText(arg.Off, arg.End)
		v := a
		if nm, ok := s.ident(a); ok && b-a > 1 && (s.is(a+1, "=") || (s.is(a+1, ":") && !s.is(a+1, "::"))) {
			arg.Name = nm
			v = a + 2
		}
		if v < b && b-v == 1 && s.t[v].Kind == Str {
			arg.Str = s.t[v].Str
		}
		s.decorate(&arg, a, b, 0)
		out = append(out, arg)
	}
	return out
}

// ---- annotations ------------------------------------------------------------

func (s *structure) annots() {
	add := func(nameStart, endTok int) {
		// dotted name
		name := ""
		k := nameStart
		for {
			nm, ok := s.ident(k)
			if !ok {
				break
			}
			name += nm
			if s.is(k+1, ".") && s.t[k+2].Kind == Ident {
				name += "."
				k += 2
				continue
			}
			break
		}
		if name == "" || name == "interface" {
			return
		}
		a := Annot{Name: name, Line: s.t[nameStart].Line, Off: s.t[nameStart].Off, Target: -1}
		if s.is(k+1, "(") && s.match[k+1] > 0 && s.t[k+1].Line == s.t[k].Line {
			a.Args = s.args(k+1, s.match[k+1])
			endTok = s.match[k+1]
		} else {
			endTok = k
		}
		a.Target = s.annotTarget(endTok)
		s.f.Annots = append(s.f.Annots, a)
	}
	switch s.fam {
	case "clike", "dollar", "csharp", "python", "php", "rust":
	default:
		return
	}
	for i := range s.t {
		switch {
		case s.is(i, "@") && s.fam != "csharp" && s.fam != "php" && s.fam != "rust" && s.t[i].Kind == Punct:
			if s.t[i+0].Kind == Punct && i+1 < len(s.t) && s.t[i+1].Kind == Ident && s.t[i+1].Off == s.t[i].End {
				add(i+1, i+1)
			}
		case (s.fam == "rust" || s.fam == "php") && s.is(i, "#") && s.is(i+1, "[") && s.match[i+1] > 0:
			cl := s.match[i+1]
			for _, seg := range s.splitTop(i+2, cl) {
				add(seg[0], seg[0])
			}
		case s.fam == "csharp" && s.is(i, "[") && s.match[i] > 0 && (i == 0 || s.t[i-1].Line < s.t[i].Line || s.is(i-1, ";") || s.is(i-1, "{") || s.is(i-1, "}") || s.is(i-1, "]")):
			cl := s.match[i]
			if _, ok := s.ident(i + 1); !ok || (cl+1 < len(s.t) && s.t[cl+1].Line == s.t[cl].Line && !s.attrFollower(cl+1)) {
				continue
			}
			for _, seg := range s.splitTop(i+1, cl) {
				if seg[0] < cl {
					add(seg[0], seg[0])
				}
			}
		}
	}
}

// attrFollower says the token after a C# `]` can follow an attribute list.
func (s *structure) attrFollower(k int) bool {
	tk := s.t[k]
	return tk.Kind == Ident || s.is(k, "[") || s.is(k, "(")
}

// annotTarget finds the scope the annotation that ends at token endTok decorates.
func (s *structure) annotTarget(endTok int) int {
	for id := 1; id < len(s.f.Scopes); id++ {
		sc := s.f.Scopes[id]
		if sc.nameTok <= endTok || sc.Kind == ScopeBlock || sc.Kind == ScopeObject {
			continue
		}
		ok := true
		for k := endTok + 1; k < sc.nameTok; k++ {
			tk := s.t[k]
			if tk.Kind == Punct && strings.Contains(";{}=", tk.Text) {
				ok = false
				break
			}
		}
		if ok {
			if best := id; best > 0 {
				// the nearest declaration, not a later one
				return s.nearest(endTok, id)
			}
		}
	}
	return -1
}

func (s *structure) nearest(endTok, first int) int {
	best, bestTok := first, s.f.Scopes[first].nameTok
	for id := 1; id < len(s.f.Scopes); id++ {
		sc := s.f.Scopes[id]
		if sc.nameTok > endTok && sc.nameTok < bestTok && sc.Kind != ScopeBlock && sc.Kind != ScopeObject {
			ok := true
			for k := endTok + 1; k < sc.nameTok; k++ {
				if tk := s.t[k]; tk.Kind == Punct && strings.Contains(";{}=", tk.Text) {
					ok = false
					break
				}
			}
			if ok {
				best, bestTok = id, sc.nameTok
			}
		}
	}
	return best
}

// ---- assignments ------------------------------------------------------------

var contOps = map[string]bool{",": true, "(": true, "[": true, "+": true, "-": true, "*": true, "/": true, ".": true, "=": true, "?": true, ":": true,
	"&": true, "|": true, "<": true, ">": true, "%": true, "!": true, "=>": true, "->": true, "&&": true, "||": true, "::": true, "?.": true}

func (s *structure) stmtStart(i int) bool {
	if i == 0 {
		return true
	}
	p := s.t[i-1]
	if p.Kind == Punct && (p.Text == ";" || p.Text == "{" || p.Text == "}") {
		return true
	}
	if p.Kind == Op && p.Text == "->" && p.Line < s.t[i].Line && s.lambdaHeader(i-1) {
		return true
	}
	if p.Line < s.t[i].Line && (p.Kind == Punct && p.Text == ":" || !((p.Kind == Punct || p.Kind == Op) && contOps[p.Text])) {
		return true
	}
	if p.Kind == Punct && p.Text == "," && s.f.Scopes[s.tokScope[i]].Kind == ScopeObject {
		return true
	}
	return false
}

// lambdaHeader says the arrow at token k closes a block header: `{ a, b ->` on one line.
func (s *structure) lambdaHeader(k int) bool {
	for m := k - 1; m >= 0 && s.t[m].Line == s.t[k].Line; m-- {
		switch {
		case s.t[m].Kind == Ident || s.is(m, ","):
		case s.is(m, "{"):
			return true
		default:
			return false
		}
	}
	return false
}

func (s *structure) assigns() {
	paren := 0
	for i, tk := range s.t {
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[":
				paren++
			case ")", "]":
				if paren > 0 {
					paren--
				}
			case "{":
				paren = 0
			}
		}
		if paren != 0 || !s.stmtStart(i) {
			continue
		}
		scope := s.tokScope[i]
		// object member `key: value`
		if s.f.Scopes[scope].Kind == ScopeObject && (tk.Kind == Ident || tk.Kind == Str) && s.is(i+1, ":") {
			name := tk.Text
			if tk.Kind == Str {
				name = s.f.Strs[tk.Str].Value()
			}
			s.addAssign(Assign{Name: name, Kind: "member", Scope: scope}, i+2)
			continue
		}
		k := i
		mods := false
		for k < len(s.t) && s.t[k].Kind == Ident && s.lx.IsAssignModifier(s.t[k].Text) {
			k++
			mods = true
		}
		if mods && k < len(s.t) && (s.is(k, "{") || s.is(k, "[")) && s.match[k] > k && s.is(s.match[k]+1, "=") {
			// destructuring: `const { a, b: c } = x`, `const [p, q] = x`
			for _, nm := range s.patternNames(k) {
				s.addAssign(Assign{Name: nm, Kind: "decl", Scope: scope}, s.match[k]+2)
			}
			continue
		}
		if k >= len(s.t) || s.t[k].Kind != Ident || s.lx.IsControlKeyword(s.t[k].Text) || s.lx.IsFuncKeyword(s.t[k].Text) || s.lx.IsTypeKeyword(s.t[k].Text) {
			continue
		}
		// run up to `=` / `:=`
		e := k
		okRun := true
		hasColon := false
		for e < len(s.t) && e < k+24 && s.t[e].Line == s.t[k].Line {
			t2 := s.t[e]
			if (t2.Kind == Punct && t2.Text == "=") || (t2.Kind == Op && t2.Text == ":=") {
				break
			}
			if t2.Kind == Punct && t2.Text == ":" {
				hasColon = true
			}
			switch {
			case t2.Kind == Ident:
			case t2.Kind == Punct && strings.ContainsAny(t2.Text, ".<>[]:,?*&|"):
			case t2.Kind == Op && (t2.Text == "->" || t2.Text == "::" || t2.Text == "?."):
			case t2.Kind == Num && !hasColon:
			default:
				okRun = false
			}
			if !okRun {
				break
			}
			e++
		}
		if !okRun || e >= len(s.t) || !((s.t[e].Kind == Punct && s.t[e].Text == "=") || (s.t[e].Kind == Op && s.t[e].Text == ":=")) || e == k {
			continue
		}
		// name and receiver
		a := Assign{Kind: "assign", Scope: scope}
		if mods {
			a.Kind = "decl"
		}
		var idents []string
		nameIdx := -1
		for m := k; m < e; m++ {
			if s.t[m].Kind == Ident {
				idents = append(idents, s.t[m].Text)
				nameIdx = m
			}
			if s.is(m, ":") {
				break
			}
		}
		if hasColon || len(idents) == 0 {
			// name = the identifier right before the first ':'
			for m := k; m < e; m++ {
				if s.is(m, ":") {
					break
				}
				if s.t[m].Kind == Ident {
					nameIdx = m
				}
			}
		}
		if nameIdx < 0 {
			continue
		}
		a.Name = s.t[nameIdx].Text
		if names, multi := s.targetNames(k, e); multi && len(names) > 0 && !hasColon {
			// a multi-assign binds every name on its left: `nc, err := f()`, `a, b = g()`
			for _, nm := range names {
				b := a
				b.Name = nm
				s.addAssign(b, e+1)
			}
			continue
		}
		if len(idents) > 1 && !hasColon {
			a.Root = idents[0]
		}
		if nameIdx-2 >= k && (s.is(nameIdx-1, ".") || s.is(nameIdx-1, "->") || s.is(nameIdx-1, "::") || s.is(nameIdx-1, "?.")) {
			if rc, ok := s.ident(nameIdx - 2); ok {
				a.Recv = rc
			}
		}
		s.addAssign(a, e+1)
	}
}

// addAssign reads the right-hand side from token index v and appends the Assign.
func (s *structure) addAssign(a Assign, v int) {
	if v >= len(s.t) {
		return
	}
	end := v
	depth := 0
	for end < len(s.t) {
		tk := s.t[end]
		if tk.Kind == Punct {
			if strings.Contains("([{", tk.Text) {
				if s.match[end] > end {
					end = s.match[end] + 1
					continue
				}
			}
			if depth == 0 && (tk.Text == ";" || tk.Text == "," && a.Kind == "member" || tk.Text == "}" || tk.Text == ")" || tk.Text == "]") {
				break
			}
		}
		if end > v && s.t[end].Line > s.t[end-1].Line {
			p := s.t[end-1]
			if !((p.Kind == Punct || p.Kind == Op) && contOps[p.Text]) && !((s.t[end].Kind == Punct || s.t[end].Kind == Op) && (s.t[end].Text == "." || s.t[end].Text == "+" || s.t[end].Text == "?." || s.t[end].Text == "||" || s.t[end].Text == "&&")) {
				break
			}
		}
		end++
	}
	if end == v {
		return
	}
	last := s.t[end-1]
	a.ExprOff = s.t[v].Off
	text := string(s.f.Src[a.ExprOff:last.End])
	if len(text) > 2000 {
		text = text[:2000]
	}
	a.Expr = strings.TrimSpace(text)
	a.Line, a.EndLine = s.t[v].Line, last.Line
	a.Str = -1
	if end-v == 1 && s.t[v].Kind == Str {
		a.Str = s.t[v].Str
	}
	s.f.Assigns = append(s.f.Assigns, a)
}

// ---- imports ----------------------------------------------------------------

func (s *structure) imports() {
	for i, tk := range s.t {
		if tk.Kind != Ident || !s.stmtStart(i) {
			continue
		}
		switch tk.Text {
		case "import":
			s.importStmt(i)
		case "export":
			// export ... from 'x'
			for k := i + 1; k < len(s.t) && k < i+60 && s.t[k].Line <= tk.Line+40; k++ {
				if s.word(k, "from") && k+1 < len(s.t) && s.t[k+1].Kind == Str {
					s.f.Imports = append(s.f.Imports, Import{Path: s.f.Strs[s.t[k+1].Str].Value(), Line: tk.Line, Off: tk.Off})
					break
				}
				if s.is(k, ";") {
					break
				}
			}
		case "from":
			if s.fam == "python" {
				if p, k := s.dotted(i + 1); p != "" && s.word(k, "import") {
					im := Import{Path: p, Line: tk.Line, Off: tk.Off}
					for m := k + 1; m < len(s.t) && s.t[m].Line == s.t[k].Line || (m < len(s.t) && s.is(k+1, "(")); m++ {
						if s.is(m, "*") {
							im.Ambient = true
						}
						if nm, ok := s.ident(m); ok && nm != "as" && !s.word(m+1, "as") {
							im.Bound = append(im.Bound, nm)
						}
						if nm, ok := s.ident(m); ok && nm != "as" && !(m > 0 && s.word(m-1, "as")) {
							im.Names = append(im.Names, nm)
						} else if ok && m >= 2 && s.word(m-1, "as") {
							if orig, ok2 := s.ident(m - 2); ok2 {
								if im.As == nil {
									im.As = map[string]string{}
								}
								im.As[nm] = orig
							}
						}
						if m > k+1 && s.is(m, ")") {
							break
						}
						if m >= len(s.t)-1 {
							break
						}
					}
					s.f.Imports = append(s.f.Imports, im)
				}
			}
		case "use", "using", "extern":
			if (tk.Text == "use" && s.fam != "rust" && s.fam != "php") || (tk.Text == "using" && s.fam != "csharp") || (tk.Text == "extern" && s.fam != "rust") {
				continue
			}
			s.useStmt(i)
		default:
			if s.lx.IsImportCall(tk.Text) && tk.Text != "import" && i+1 < len(s.t) && s.t[i+1].Kind == Str && s.t[i+1].Line == tk.Line {
				s.f.Imports = append(s.f.Imports, s.pathImport(s.f.Strs[s.t[i+1].Str].Value(), -1, tk.Line, tk.Off))
			}
		}
	}
	// require('x') / import('x') in expression position
	for _, c := range s.f.Calls {
		if len(c.Callee) == 1 && s.lx.IsImportCall(c.Callee[0]) && len(c.Args) > 0 && c.Args[0].Str >= 0 && !c.Decl {
			p := s.f.Strs[c.Args[0].Str].Value()
			dup := false
			for _, im := range s.f.Imports {
				if im.Off == c.Off {
					dup = true
				}
			}
			if !dup {
				im := s.pathImport(p, -1, c.Line, c.Off)
				im.Bound = s.boundBefore(c.Off)
				im.Ambient = len(im.Bound) == 0 && im.Ambient
				s.f.Imports = append(s.f.Imports, im)
			}
		}
	}
	sort.SliceStable(s.f.Imports, func(a, b int) bool { return s.f.Imports[a].Off < s.f.Imports[b].Off })
}

// dotted reads `a.b.c` (or `a::b`, `a\b`, with a leading `.` allowed) from token k.
func (s *structure) dotted(k int) (string, int) {
	var b strings.Builder
	prevIdent := false
	for k < len(s.t) {
		tk := s.t[k]
		if tk.Kind == Ident && (prevIdent || tk.Text == "import") {
			return b.String(), k
		}
		prevIdent = tk.Kind == Ident
		switch {
		case tk.Kind == Ident:
			b.WriteString(tk.Text)
		case tk.Kind == Punct && (tk.Text == "." || tk.Text == "\\" || tk.Text == "*"):
			b.WriteString(tk.Text)
		case tk.Kind == Op && tk.Text == "::":
			b.WriteString("::")
		default:
			return b.String(), k
		}
		k++
	}
	return b.String(), k
}

func (s *structure) importStmt(i int) {
	tk := s.t[i]
	n := i + 1
	if s.word(n, "static") || s.word(n, "type") && s.fam != "python" && n+1 < len(s.t) && !s.is(n+1, ",") && !s.word(n+1, "from") {
		n++
	}
	switch {
	case n < len(s.t) && s.t[n].Kind == Str: // import 'x'  /  import "x"
		s.f.Imports = append(s.f.Imports, s.pathImport(s.f.Strs[s.t[n].Str].Value(), -1, tk.Line, tk.Off))
	case n+1 < len(s.t) && s.t[n].Kind == Ident && s.t[n+1].Kind == Str && s.t[n+1].Line == s.t[n].Line && nameFirst(s.f.Path): // import alias "x" (Go)
		s.f.Imports = append(s.f.Imports, s.pathImport(s.f.Strs[s.t[n+1].Str].Value(), n, tk.Line, tk.Off))
	case s.is(n, "(") && s.match[n] > 0 && s.fam == "clike": // Go import ( ... )
		for k := n + 1; k < s.match[n]; k++ {
			if s.t[k].Kind == Str {
				alias := -1
				if k > n+1 && (s.t[k-1].Kind == Ident || s.is(k-1, ".")) && s.t[k-1].Line == s.t[k].Line {
					alias = k - 1
				}
				s.f.Imports = append(s.f.Imports, s.pathImport(s.f.Strs[s.t[k].Str].Value(), alias, s.t[k].Line, s.t[k].Off))
			}
		}
	default:
		// import a, {b} from 'x'   |   import a.b.C   |   import x, y (python)
		for k := n; k < len(s.t) && k < i+80; k++ {
			if s.is(k, ";") {
				break
			}
			if s.word(k, "from") && k+1 < len(s.t) && s.t[k+1].Kind == Str {
				im := Import{Path: s.f.Strs[s.t[k+1].Str].Value(), Line: tk.Line, Off: tk.Off}
				for m := n; m < k; m++ {
					if nm, ok := s.ident(m); ok && nm != "as" && nm != "type" && !(m > 0 && s.word(m-1, "as")) {
						im.Names = append(im.Names, nm)
					}
					if nm, ok := s.ident(m); ok && nm != "as" && nm != "type" && !s.word(m+1, "as") {
						im.Bound = append(im.Bound, nm)
						if orig, ok := s.ident(m - 2); ok && m-2 >= n && s.word(m-1, "as") { // { a as b }; `* as b` renames nothing
							if im.As == nil {
								im.As = map[string]string{}
							}
							im.As[nm] = orig
						}
					}
				}
				s.f.Imports = append(s.f.Imports, im)
				return
			}
			if s.t[k].Line > tk.Line+30 {
				break
			}
		}
		if s.f.Family == "clike" && s.t[min(n, len(s.t)-1)].Kind == Ident && s.hasFrom(n, i) {
			return
		}
		p, k := s.dotted(n)
		if p == "" {
			return
		}
		if s.fam == "python" {
			for {
				im := Import{Path: p, Line: tk.Line, Off: tk.Off, Bound: []string{firstSegment(p)}}
				if s.word(k, "as") {
					if nm, ok := s.ident(k + 1); ok {
						im.Bound = []string{nm}
					}
					k += 2
				}
				s.f.Imports = append(s.f.Imports, im)
				if !s.is(k, ",") {
					break
				}
				p, k = s.dotted(k + 1)
				if p == "" {
					break
				}
			}
			return
		}
		im := Import{Path: p, Line: tk.Line, Off: tk.Off}
		if strings.HasSuffix(p, "*") {
			im.Ambient = true
		} else if last := lastSegment(p); last != "" {
			im.Bound = []string{last}
		}
		s.f.Imports = append(s.f.Imports, im)
	}
}

func (s *structure) hasFrom(n, i int) bool {
	for k := n; k < len(s.t) && k < i+80 && !s.is(k, ";"); k++ {
		if s.word(k, "from") {
			return true
		}
	}
	return false
}

// useStmt reads `use a::b::{C, D};`, `use A\B\C;`, `using static A.B;`, `using K = A.B;`, `extern crate x;`.
func (s *structure) useStmt(i int) {
	tk := s.t[i]
	n := i + 1
	if tk.Text == "extern" {
		if !s.word(n, "crate") {
			return
		}
		n++
	}
	if s.word(n, "static") || s.word(n, "function") || s.word(n, "const") {
		n++
	}
	// using K = A.B;  |  using var x = ...;  |  using (…)
	if tk.Text == "using" {
		if s.is(n, "(") || s.word(n, "var") {
			return
		}
		if _, ok := s.ident(n); ok && s.is(n+1, "=") {
			n += 2
		}
	}
	alias := ""
	if tk.Text == "using" {
		if nm, ok := s.ident(i + 1); ok && s.is(i+2, "=") {
			alias = nm
		}
	}
	p, k := s.dotted(n)
	if p == "" {
		return
	}
	im := Import{Path: strings.TrimSuffix(strings.TrimSuffix(p, "::"), "\\"), Line: tk.Line, Off: tk.Off}
	switch {
	case s.is(k, "{") && s.match[k] > 0:
		for m := k + 1; m < s.match[k]; m++ {
			if nm, ok := s.ident(m); ok && nm != "self" && nm != "as" && !(m > 0 && s.word(m-1, "as")) {
				im.Names = append(im.Names, nm)
			}
			if nm, ok := s.ident(m); ok && nm != "self" && nm != "as" && !s.word(m+1, "as") {
				im.Bound = append(im.Bound, nm)
			}
		}
	case strings.HasSuffix(p, "*"):
		im.Ambient = true
	case s.word(k, "as"):
		if nm, ok := s.ident(k + 1); ok {
			im.Bound = []string{nm}
		}
	case alias != "":
		im.Bound = []string{alias}
	case tk.Text == "using":
		// a namespace import binds no name
	default:
		if last := lastSegment(im.Path); last != "" {
			im.Bound = []string{last}
		}
	}
	if len(im.Bound) == 0 {
		if syn, ok := s.lx.Syntax(s.fam); ok && syn.AmbientImports {
			im.Ambient = true
		}
	}
	s.f.Imports = append(s.f.Imports, im)
}

// nameFirst: the file writes a parameter's name before its type and has receivers (Go).
func nameFirst(path string) bool { return strings.HasSuffix(path, ".go") }

// memberArrow says `->` selects a member in the family (PHP `$a->b`); elsewhere it opens a lambda body.
func (s *structure) memberArrow() bool {
	syn, ok := s.lx.Syntax(s.fam)
	return ok && syn.MemberArrow
}

// BracketPair is an open bracket and its close, by byte offset.
type BracketPair struct{ Open, Close int }

// Enclosing lists the bracket pairs ( ), [ ] and { } that enclose the offset off (a closing bracket is inside its own pair), outermost first. Brackets inside
// comments and string literals are not tokens, so they never pair. An unclosed bracket encloses to the end of the file.
// The pairs nest properly, so the answer is the innermost pair that holds off and its parents: a binary search and a walk
// up, not a scan of every pair of the file.
func (f *File) Enclosing(off int) []BracketPair {
	i := f.InnermostPair(off)
	var out []BracketPair
	for ; i >= 0; i = f.parent[i] {
		out = append(out, f.pairs[i])
	}
	for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
		out[l], out[r] = out[r], out[l]
	}
	return out
}

// InnermostPair is the index of the innermost bracket pair that encloses off (see Enclosing), -1 when none does.
func (f *File) InnermostPair(off int) int {
	// the last pair that opens before off
	i := sort.Search(len(f.pairs), func(k int) bool { return f.pairs[k].Open >= off }) - 1
	for i >= 0 && off > f.pairs[i].Close {
		i = f.parent[i]
	}
	return i
}

// ParentPair is the index of the pair that holds pair i, -1 at the top.
func (f *File) ParentPair(i int) int { return f.parent[i] }

// Pair is the bracket pair of an index InnermostPair gave.
func (f *File) Pair(i int) BracketPair { return f.pairs[i] }

// buildPairs pairs the brackets of the token stream once.
func (f *File) buildPairs() {
	var stack []int
	for _, t := range f.Toks {
		if t.Kind != Punct {
			continue
		}
		switch t.Text {
		case "(", "[", "{":
			stack = append(stack, t.Off)
		case ")", "]", "}":
			if n := len(stack); n > 0 {
				f.pairs = append(f.pairs, BracketPair{Open: stack[n-1], Close: t.Off})
				stack = stack[:n-1]
			}
		}
	}
	for _, o := range stack {
		f.pairs = append(f.pairs, BracketPair{Open: o, Close: len(f.Src)})
	}
	sort.Slice(f.pairs, func(i, j int) bool { return f.pairs[i].Open < f.pairs[j].Open })
	f.parent = make([]int, len(f.pairs))
	var open []int
	for i, p := range f.pairs {
		for len(open) > 0 && f.pairs[open[len(open)-1]].Close < p.Open {
			open = open[:len(open)-1]
		}
		f.parent[i] = -1
		if len(open) > 0 {
			f.parent[i] = open[len(open)-1]
		}
		open = append(open, i)
	}
}
