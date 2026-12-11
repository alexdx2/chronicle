package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The base of a receiver (spec W7 B3.2): for `client.get("/x")` the base is
// found by following `client` to where it is built: an assignment in the file,
// a function of the repository that returns it (a bean, a factory, an
// accessor), a field set from a base key. The spellings of a base (keys, calls,
// constructors) are rows of calls.base_setters; one follower serves every
// language.

type baseHit struct {
	Expr  string
	Line  int
	Scope int
}

// receiverBase returns the base address of the client a call is made on.
func (g *Graph) receiverBase(fs *fileSites, c lexis.Call) (Value, bool) {
	v, _, ok := g.receiverBaseAt(fs, c)
	return v, ok
}

// baseSrc is where a base was written.
type baseSrc struct {
	File string
	Line int
}

// receiverBaseAt is receiverBase that also says where the base was written.
func (g *Graph) receiverBaseAt(fs *fileSites, c lexis.Call) (Value, baseSrc, bool) {
	f := fs.f
	if len(c.Callee) < 2 {
		if !c.Chained {
			return Value{}, baseSrc{}, false
		}
		// the root of the chain: `c.http.R().SetX().Get()` is made on c.http,
		// `$this->client()->get()`, `client().get()` on what client() returns
		p, ok := precedingCall(f, c)
		for ok && len(p.Callee) < 2 && p.Chained {
			p, ok = precedingCall(f, p)
		}
		if !ok {
			return Value{}, baseSrc{}, false
		}
		if len(p.Callee) >= 2 {
			if isRecv(p.Callee[len(p.Callee)-2]) {
				return g.followClientAt(fs, "", p.Name(), c.Line, 0)
			}
			return g.followClientAt(fs, p.Callee[len(p.Callee)-2], "", c.Line, 0)
		}
		return g.followClientAt(fs, "", p.Name(), c.Line, 0)
	}
	name := c.Callee[len(c.Callee)-2]
	if isRecv(name) {
		// the call is made on the enclosing type itself: its own base fields
		return g.followClientAt(fs, "", "", c.Line, 0)
	}
	return g.followClientAt(fs, name, "", c.Line, 0)
}

// precedingCall finds the call a chained call continues: `a(x).b(y)` -> a.
func precedingCall(f *lexis.File, c lexis.Call) (lexis.Call, bool) {
	var best lexis.Call
	found := false
	for _, p := range f.Calls {
		if p.End > c.Off || p.End <= 0 || p.Off >= c.Off {
			continue
		}
		between := strings.TrimSpace(string(f.Src[p.End:minInt(c.Off, len(f.Src))]))
		between = strings.NewReplacer("?.", ".", "->", ".", "&.", ".", "::", ".").Replace(between)
		if between == "." || between == "" || between == "!" || between == "!." {
			if !found || p.End > best.End {
				best, found = p, true
			}
		}
	}
	return best, found
}

// followClient finds the base of the receiver named name (a variable, a
// field, an injected bean) or returned by the function fn.
func (g *Graph) followClient(fs *fileSites, name, fn string, line, depth int) (Value, bool) {
	v, _, ok := g.followClientAt(fs, name, fn, line, depth)
	return v, ok
}

func (g *Graph) followClientAt(fs *fileSites, name, fn string, line, depth int) (Value, baseSrc, bool) {
	if depth > 3 {
		return Value{}, baseSrc{}, false
	}
	f := fs.f
	lx := g.lex()
	try := func(file string, lf *lexis.File, a, b int) (Value, baseSrc, bool) {
		for _, h := range g.baseHits(lf, a, b, lx) {
			v := g.baseValue(file, lf, h)
			if baseUsable(v) {
				return v, baseSrc{file, h.Line}, true
			}
		}
		return Value{}, baseSrc{}, false
	}
	var cands []span
	if name != "" {
		for _, a := range f.Assigns {
			if a.Name == name && a.ExprOff > 0 {
				cands = append(cands, span{a.ExprOff, a.ExprOff + len(a.Expr)})
			}
		}
		for _, c := range cands {
			if v, src, ok := try(fs.file, f, c.a, c.b); ok {
				return v, src, true
			}
		}
		// a client the type is given when it is built: the base is written where the type is constructed
		if v, src, ok, decided := g.ctorBase(fs, name, line, depth); ok {
			return v, src, true
		} else if decided {
			return Value{}, baseSrc{}, false
		}
		// the field is set from another name (`http: rc`, `this.http = rc`): follow it
		for _, a := range f.Assigns {
			if a.Name == name && identOnlyRe.MatchString(strings.TrimSpace(a.Expr)) && strings.TrimSpace(a.Expr) != name {
				if v, src, ok := g.followClientAt(fs, strings.TrimSpace(a.Expr), "", line, depth+1); ok {
					return v, src, true
				}
			}
		}
		// the expression builds the client by calling a function of the repository
		for _, c := range cands {
			for _, cc := range f.Calls {
				if cc.Off >= c.a && cc.Off < c.b {
					if v, src, ok := g.followClientAt(fs, "", cc.Name(), line, depth+1); ok {
						return v, src, true
					}
				}
			}
		}
		// a client built in another file and imported (`export const http = axios.create(...)`)
		if len(cands) == 0 {
			idx := g.resolver().Index
			for _, d := range idx.DefsNamed(name) {
				if d.File == fs.file || d.Local || d.Expr == "" {
					continue
				}
				lf := g.codeFile(d.File)
				if lf == nil {
					continue
				}
				for _, a := range lf.Assigns {
					if a.Name == name && a.Line == d.Line && a.ExprOff > 0 {
						if v, src, ok := try(d.File, lf, a.ExprOff, a.ExprOff+len(a.Expr)); ok {
							return v, src, true
						}
					}
				}
			}
		}
	}
	if name != "" && depth == 0 {
		// a file that sets exactly one base gives it to the clients it uses. Every base
		// expression the file writes counts, whether it evaluates or not: a file that
		// writes several different ones gives none of them to a client nothing led to.
		exprs := map[string]bool{}
		var vals []Value
		var srcs []baseSrc
		hits := g.baseHits(f, 0, len(f.Src), lx)
		for _, h := range hits {
			exprs[strings.TrimSpace(h.Expr)] = true
			if v := g.baseValue(fs.file, f, h); baseUsable(v) || keyedByParam(f, h.Scope, v) {
				vals = append(vals, v)
				srcs = append(srcs, baseSrc{fs.file, h.Line})
			}
		}
		same := len(vals) == len(hits)
		for _, v := range vals {
			if same && v.Canonical() != vals[0].Canonical() {
				same = false
			}
		}
		if len(exprs) > 1 && !same {
			if len(vals) > 0 {
				g.note(Disposition{File: fs.file, Line: line, Kind: "call", Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallBaseSeveral,
					Detail: itoa(len(exprs)) + " base expressions in the file; " + name + " was not followed to one of them"})
			}
		} else if len(vals) > 0 {
			return vals[0], srcs[0], true
		}
	}
	if name == "" && fn == "" {
		// fields of the enclosing type that carry a base: this.baseUrl = X
		for _, a := range f.Assigns {
			if (isRecv(a.Recv) || a.Kind == "member" || fieldOfTypeAt(f, a, line)) && lx.CallWord("base_keys", a.Name) {
				v := g.baseValue(fs.file, f, baseHit{a.Expr, a.Line, a.Scope})
				return v, baseSrc{fs.file, a.Line}, true
			}
		}
		return Value{}, baseSrc{}, false
	}
	// a function of the repository that returns the client: a bean named like the
	// injected field, a factory, an accessor
	target := fn
	if target == "" {
		target = name
	}
	idx := g.resolver().Index
	tried := 0
	for _, fd := range idx.FuncsNamed(target) {
		tried++
		if tried > 3 {
			break
		}
		lf := g.codeFile(fd.File)
		if lf == nil || fd.Scope >= len(lf.Scopes) {
			continue
		}
		sc := lf.Scopes[fd.Scope]
		a := lineOffset(lf, sc.Line)
		b := lineOffset(lf, sc.EndLine+1)
		if v, src, ok := try(fd.File, lf, a, b); ok {
			return v, src, true
		}
	}
	return Value{}, baseSrc{}, false
}

// fieldOfTypeAt says the assignment is a field declared directly in a type whose body holds the line
// (`override baseURL = ...` in a class body), whatever the language spells before the name.
func fieldOfTypeAt(f *lexis.File, a lexis.Assign, line int) bool {
	if a.Scope < 0 || a.Scope >= len(f.Scopes) {
		return false
	}
	s := f.Scopes[a.Scope]
	return s.Kind == lexis.ScopeType && s.Line <= line && line <= s.EndLine
}

var identOnlyRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

type span struct{ a, b int }

func lineOffset(f *lexis.File, line int) int {
	if line <= 1 {
		return 0
	}
	n := 0
	for i := range f.Src {
		if f.Src[i] == '\n' {
			n++
			if n == line-1 {
				return i + 1
			}
		}
	}
	return len(f.Src)
}

func baseUsable(v Value) bool {
	for _, p := range v.Parts {
		switch p.Kind {
		case PartLit, PartEnv, PartKey, PartEntry:
			return true
		}
	}
	return false
}

// keyedByParam says a base is an element of a keyed table selected by a
// parameter of the function the base is written in: its caller's word picks the
// entry (W13b K1), so the base is not unknown, it is not known here.
func keyedByParam(f *lexis.File, scope int, v Value) bool {
	if f == nil || len(v.Parts) != 1 || v.Parts[0].Kind != PartIndex {
		return false
	}
	for _, s := range ancestors(f, scope) {
		if f.Scopes[s].Kind != lexis.ScopeFunc {
			continue
		}
		for _, p := range f.Scopes[s].Params {
			if strings.TrimLeft(p, "$") == v.Parts[0].Key {
				return true
			}
		}
		return false
	}
	return false
}

// argValueText is the value of a keyword argument without its `name=` / `name:`.
func argValueText(a lexis.Arg) string {
	t := strings.TrimSpace(a.Text)
	if a.Name == "" || !strings.HasPrefix(t, a.Name) {
		return t
	}
	t = strings.TrimSpace(strings.TrimPrefix(t, a.Name))
	if len(t) > 0 && (t[0] == '=' || t[0] == ':') {
		t = strings.TrimSpace(t[1:])
	}
	return strings.TrimSpace(strings.TrimPrefix(t, ">"))
}

// baseHits lists the base expressions written between byte offsets a and b of
// a file: the first argument of a base-setting call, a base key of an object
// literal or keyword argument, the first argument of a client constructor.
func (g *Graph) baseHits(f *lexis.File, a, b int, lx *lexicon.Lexicon) []baseHit {
	var out []baseHit
	for _, c := range f.Calls {
		if c.Off < a || c.Off >= b || c.Decl {
			continue
		}
		name := c.Name()
		dotted := strings.Join(c.Callee, ".")
		isSetter := lx.CallWord("base_calls", name) || lx.CallWord("base_calls", dotted)
		isCtor := lx.CallWord("base_ctors", name) || lx.CallWord("base_ctors", dotted)
		if isSetter && len(c.Args) > 0 && !isObjectLiteral(c.Args[0].Text) {
			out = append(out, baseHit{argValueText(c.Args[0]), c.Line, c.Scope})
			continue
		}
		for i, arg := range c.Args {
			if arg.Name != "" && (lx.CallWord("base_keys", arg.Name) || isCtor && lx.CallWord("ctor_keys", arg.Name)) {
				out = append(out, baseHit{argValueText(arg), c.Line, c.Scope})
				continue
			}
			for _, p := range kvPairs(arg.Text) {
				if lx.CallWord("base_keys", p.Key) || isCtor && lx.CallWord("ctor_keys", p.Key) {
					out = append(out, baseHit{p.Val, c.Line, c.Scope})
				}
			}
			if isCtor && i == 0 && arg.Name == "" && !isObjectLiteral(arg.Text) && !isLambda(arg.Text) && len(c.Args) > 0 {
				out = append(out, baseHit{arg.Text, c.Line, c.Scope})
			}
		}
	}
	// a field set from a base key: this.baseUrl = X
	for _, as := range f.Assigns {
		if as.ExprOff >= a && as.ExprOff < b && lx.CallWord("base_keys", as.Name) {
			out = append(out, baseHit{as.Expr, as.Line, as.Scope})
		}
	}
	return out
}

var valueKeyRe = regexp.MustCompile(`\$\{([^}:]+)(?::[^}]*)?\}`)

// baseValue evaluates a base expression. A parameter that an annotation binds
// to a configuration key (`@Value("${telemetry.base-url}") baseUrl: String`)
// is that key.
func (g *Graph) baseValue(file string, f *lexis.File, h baseHit) Value {
	expr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(h.Expr), "!"))
	v := g.resolver().Resolve(file, expr, h.Line)
	if !baseUsable(v) {
		if kv, ok := g.keyReadBase(file, h.Line, expr); ok {
			return kv
		}
	}
	if len(v.Parts) == 1 && v.Parts[0].Kind == PartParam {
		if key, ok := g.annotatedParamKey(f, h.Scope, v.Parts[0].Text); ok {
			return Value{Parts: []Part{{Kind: PartKey, Text: key}}, Sites: v.Sites}
		}
	}
	return v
}

// annotatedParamKey finds the configuration key an annotation binds to the
// parameter or field `name` of the function around scope.
func (g *Graph) annotatedParamKey(f *lexis.File, scope int, name string) (string, bool) {
	if f == nil {
		return "", false
	}
	lx := g.lex()
	fn := -1
	for _, s := range ancestors(f, scope) {
		if f.Scopes[s].Kind == lexis.ScopeFunc {
			fn = s
			break
		}
	}
	if fn < 0 {
		return "", false
	}
	sc := f.Scopes[fn]
	lo, hi := lineOffset(f, maxInt(1, sc.Line-1)), lineOffset(f, sc.Line+2)
	declRe := regexp.MustCompile(`^\s*(?:(?:private|final|val|var|public|lateinit|protected)\s+)*(?:[\w<>\[\]?.,]+\s+)?` + regexp.QuoteMeta(name) + `\b`)
	for _, an := range f.Annots {
		if !containsStr(lx.Calls.ClientDecl.ValueAnnots, an.Name) || an.Off < lo || an.Off > hi || len(an.Args) == 0 {
			continue
		}
		m := valueKeyRe.FindStringSubmatch(an.Args[0].Text)
		if m == nil {
			continue
		}
		// the declaration the annotation decorates starts after its closing parenthesis
		end := an.Args[0].End + 1
		if end < len(f.Src) && declRe.MatchString(string(f.Src[end:minInt(end+160, len(f.Src))])) {
			return m[1], true
		}
	}
	return "", false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
