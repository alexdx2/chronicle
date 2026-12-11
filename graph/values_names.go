package graph

import (
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Name resolution of the value resolver (values.go): where a name written in
// code is defined, in which order the places are asked, and how a function
// parameter is followed to the call sites that fill it.

// defRef is one definition a name may stand for.
type defRef struct {
	file  string
	expr  string
	scope int
	line  int
}

func lineText(f *lexis.File, line int) string {
	return f.LineText(line)
}

// ancestors lists the scope and its parents, innermost first.
func ancestors(f *lexis.File, scope int) []int {
	var out []int
	for s := scope; s >= 0 && s < len(f.Scopes) && len(out) < 64; s = f.Scopes[s].Parent {
		out = append(out, s)
		if f.Scopes[s].Parent == s {
			break
		}
	}
	return out
}

func within(f *lexis.File, scope, ancestor int) bool {
	for _, s := range ancestors(f, scope) {
		if s == ancestor {
			return true
		}
	}
	return false
}

// typeScopeOf is the nearest enclosing type scope of a scope, -1 when none.
func typeScopeOf(f *lexis.File, scope int) int {
	for _, s := range ancestors(f, scope) {
		if f.Scopes[s].Kind == lexis.ScopeType {
			return s
		}
	}
	return -1
}

func isRecv(s string) bool { return lexicon.Default().IsSelfWord(s) }

func (r *Resolver) defKey(file string, line int, name string) string {
	return file + "|" + name + "|" + itoa(line)
}

// evalDefs evaluates every definition of a name. They must agree: a name
// bound to different values is unknown (W7-VAL-AMBIGUOUS), never guessed.
func (r *Resolver) evalDefs(c vctx, name string, defs []defRef) Value {
	var vals []Value
	for _, d := range defs {
		key := r.defKey(d.file, d.line, name)
		if r.visiting == nil {
			r.visiting = map[string]bool{}
		}
		if r.visiting[key] {
			r.note(CodeValCycle, name+" is defined in terms of itself ("+d.file+":"+itoa(d.line)+")")
			vals = append(vals, unknownValue())
			continue
		}
		r.visiting[key] = true
		dc := r.ctxAt(d.file, 0)
		dc.scope, dc.line, dc.depth = d.scope, d.line, c.depth+1
		var v Value
		if kr, ok := r.keyReadAt(d.file, d.line, name); ok {
			// the statement is a verified read of a config key with a default (spec W12e E3)
			v = keyReadValue(kr, "")
		} else {
			v = r.evalText(dc, d.expr, d.file)
		}
		delete(r.visiting, key)
		v.Sites = append([]PrefixSite{{File: d.file, Line: d.line, Text: lineText(dc.f, d.line)}}, v.Sites...)
		vals = append(vals, v)
	}
	if len(vals) == 0 {
		return unknownValue()
	}
	first := vals[0]
	for _, v := range vals[1:] {
		if v.Canonical() != first.Canonical() {
			r.note(CodeValAmbiguous, name+" is bound to different values")
			return unknownValue()
		}
	}
	return first
}

// nameDefs finds the definitions of an unqualified name, asking the places in
// order: the scopes of the file from the innermost out (a function's local
// before its parameters before the class before the file), then the files the
// name is imported from. param is set when the name is a parameter.
func (r *Resolver) nameDefs(c vctx, name string) (defs []defRef, fn *lexis.Scope, pidx int) {
	f := c.f
	if f != nil {
		for _, sid := range ancestors(f, c.scope) {
			sc := f.Scopes[sid]
			var cands []lexis.Assign
			for _, a := range f.Assigns {
				if a.Name == name && a.Recv == "" && a.Scope == sid && a.Kind != "member" {
					cands = append(cands, a)
				}
			}
			if (sc.Kind == lexis.ScopeFunc || sc.Kind == lexis.ScopeBlock) && c.line > 0 && len(cands) > 0 {
				var before []lexis.Assign
				for _, a := range cands {
					if a.Line <= c.line {
						before = append(before, a)
					}
				}
				if len(before) > 0 {
					cands = before[len(before)-1:]
				} else {
					cands = nil
				}
			}
			for _, a := range cands {
				defs = append(defs, defRef{c.file, a.Expr, a.Scope, a.Line})
			}
			if len(defs) > 0 {
				return defs, nil, 0
			}
			if sc.Kind == lexis.ScopeFunc {
				for i, p := range sc.Params {
					if strings.TrimLeft(p, "$") == strings.TrimLeft(name, "$") {
						s := sc
						return nil, &s, i
					}
				}
			}
		}
	}
	if r.Index != nil {
		files := map[string]bool{}
		for _, fl := range r.Index.ImportedFiles(c.file, name) {
			files[fl] = true
		}
		if len(files) > 0 {
			for _, d := range r.Index.DefsNamed(name) {
				if files[d.File] && d.Class == "" {
					defs = append(defs, defRef{d.File, d.Expr, d.Scope, d.Line})
				}
			}
		}
	}
	if len(defs) == 0 && r.Index != nil {
		// a constant of the same package (Kotlin, Java, Go, C# need no import for it):
		// the one value every definition of the name in the directory agrees on
		var same []CodeDef
		dir := path.Dir(c.file)
		for _, d := range r.Index.DefsNamed(name) {
			if d.Class == "" && !d.Local && d.HasValue && path.Dir(d.File) == dir {
				same = append(same, d)
			}
		}
		if len(same) > 0 {
			agree := true
			for _, d := range same[1:] {
				if d.Value != same[0].Value {
					agree = false
				}
			}
			if agree {
				d := same[0]
				defs = append(defs, defRef{d.File, d.Expr, d.Scope, d.Line})
			}
		}
	}
	return defs, nil, 0
}

// lookupName resolves an unqualified name.
func (r *Resolver) lookupName(c vctx, name string) Value {
	if name == "" {
		return unknownValue()
	}
	defs, fn, pidx := r.nameDefs(c, name)
	switch {
	case fn != nil:
		return r.paramValue(c, *fn, pidx, name)
	case len(defs) > 0:
		return r.evalDefs(c, name, defs)
	}
	// the repository-wide constant of that name
	if k, ok := r.Cfg.ConstNamed(name, nil); ok {
		v := litValue(k.Value)
		v.Sites = []PrefixSite{constSiteOf(k)}
		return v
	}
	if v, ok := r.configValue(c, name); ok {
		return v
	}
	if v, ok := r.keyField(c, name); ok {
		return v
	}
	r.note(CodeValUnknownName, name+" is defined nowhere the resolver reads")
	return paramValue(paramName(name)) // a free variable: the code fills it in
}

// lookupChain resolves a dotted name: an environment read, a member of the
// receiver, a member of a constant object or class, a member of what a
// function returns, or a config property.
func (r *Resolver) lookupChain(c vctx, names []string) Value {
	if len(names) == 0 {
		return unknownValue()
	}
	lx := r.lx()
	if len(names) >= 2 && lx.ValueWord("env_roots", strings.Join(names[:len(names)-1], ".")) {
		return Value{Parts: []Part{{Kind: PartEnv, Text: names[len(names)-1]}}}
	}
	if isRecv(names[0]) || names[0] == "@" {
		if len(names) == 2 {
			return r.thisMember(c, names[1])
		}
		if len(names) > 2 {
			if v, ok := r.configValue(c, strings.Join(names[1:], ".")); ok {
				return v
			}
			// this.options.baseUrl: a member of a constructor parameter kept as a field
			if v, ok := r.thisParamMember(c, names[1:]); ok {
				return v
			}
			// self.s.root: the field of the value a factory or a constructor built into `s` (spec W10 D3)
			if len(names) == 3 && c.f != nil {
				ts := typeScopeOf(c.f, c.scope)
				for _, a := range c.f.Assigns {
					if a.Name == names[1] && isRecv(a.Recv) && a.Expr != "" && (ts < 0 || within(c.f, a.Scope, ts)) {
						if v, ok := r.ctorField(c.file, a.Expr, a.Line, names[2], 0); ok {
							return v
						}
					}
				}
			}
		}
		return unknownValue()
	}
	if len(names) == 1 {
		return r.lookupName(c, names[0])
	}
	owner, member := names[len(names)-2], names[len(names)-1]
	if defs := r.memberDefs(c, names[0], owner, member); len(defs) > 0 {
		return r.evalDefs(c, owner+"."+member, defs)
	}
	if defs := r.callMemberDefs(c, names, owner, member); len(defs) > 0 {
		return r.evalDefs(c, owner+"."+member, defs)
	}
	// a field of the value a factory or a constructor built (spec W10 D3)
	if len(names) == 2 {
		ods, _, _ := r.nameDefs(c, owner)
		for _, od := range ods {
			if v, ok := r.ctorField(od.file, od.expr, od.line, member, 0); ok {
				return v
			}
		}
	}
	if _, fn, _ := r.nameDefs(c, names[0]); fn != nil {
		// a member of a parameter (opts.baseUrl): the caller supplies it, no
		// config key is "the" value of it
		return r.paramMember(c, *fn, pidxOf(r, c, names[0]), names)
	}
	if v, ok := r.configValue(c, strings.Join(names, ".")); ok {
		return v
	}
	if v, ok := r.keyField(c, member, names[:len(names)-1]...); ok {
		return v
	}
	r.note(CodeValUnknownName, strings.Join(names, ".")+" is defined nowhere the resolver reads")
	return paramValue(strings.Join(names, "."))
}

// thisMember resolves this.name: an assignment through the receiver, or an
// attribute of the enclosing type.
func (r *Resolver) thisMember(c vctx, name string) Value {
	f := c.f
	if f == nil {
		return unknownValue()
	}
	ts := typeScopeOf(f, c.scope)
	var defs []defRef
	for _, a := range f.Assigns {
		if a.Name != name || a.Kind == "member" && a.Recv == "" {
			continue
		}
		if ts >= 0 && !within(f, a.Scope, ts) {
			continue
		}
		if isRecv(a.Recv) || a.Recv == "" && a.Scope == ts {
			defs = append(defs, defRef{c.file, a.Expr, a.Scope, a.Line})
		}
	}
	if len(defs) == 0 {
		// a constructor parameter promoted to a field: Kotlin/TS `private val baseUrl: String`
		for _, s := range f.Scopes {
			if s.Kind == lexis.ScopeFunc && ts >= 0 && s.Parent == ts {
				for i, p := range s.Params {
					if strings.TrimLeft(p, "$") == name {
						return r.paramValue(c, s, i, name)
					}
				}
			}
		}
		if v, ok := r.configValue(c, "this."+name); ok {
			return v
		}
		if v, ok := r.keyField(c, name); ok {
			return v
		}
		r.note(CodeValUnknownName, "this."+name+" is assigned nowhere in the type")
		return unknownValue()
	}
	return r.evalDefs(c, "this."+name, defs)
}

// ownerOf names the constant whose object literal holds the member assignment.
func ownerOf(f *lexis.File, a lexis.Assign) string {
	if a.Scope < 0 || a.Scope >= len(f.Scopes) {
		return ""
	}
	sc := f.Scopes[a.Scope]
	if sc.Kind == lexis.ScopeType {
		return sc.Name
	}
	for _, o := range f.Assigns {
		if o.Kind != "member" && o.Scope == sc.Parent && o.Line <= sc.Line && o.EndLine >= sc.EndLine {
			return o.Name
		}
	}
	return ""
}

// memberDefs finds owner.member: an attribute of a type, or a member of a
// constant object literal, in the file, in the files head is imported from,
// and, when nothing there, anywhere in the repository (all must agree).
func (r *Resolver) memberDefs(c vctx, head, owner, member string) []defRef {
	var defs []defRef
	if c.f != nil {
		for _, a := range c.f.Assigns {
			if a.Name == member && a.Recv == "" && ownerOf(c.f, a) == owner {
				defs = append(defs, defRef{c.file, a.Expr, a.Scope, a.Line})
			}
		}
	}
	if len(defs) > 0 || r.Index == nil {
		return defs
	}
	imp := map[string]bool{}
	for _, fl := range r.Index.ImportedFiles(c.file, head) {
		imp[fl] = true
	}
	var all []CodeDef
	for _, d := range r.Index.DefsNamed(member) {
		if strings.EqualFold(d.Class, owner) {
			all = append(all, d)
		}
	}
	for _, d := range all {
		if imp[d.File] {
			defs = append(defs, defRef{d.File, d.Expr, d.Scope, d.Line})
		}
	}
	if len(defs) == 0 {
		for _, d := range all {
			defs = append(defs, defRef{d.File, d.Expr, d.Scope, d.Line})
		}
	}
	return defs
}

// calleeOfExpr is the name of the function an expression calls first
// (`loadConfig()`, `new Client(x)`, `await build(a)`).
func (r *Resolver) calleeOfExpr(file, expr string) string {
	lf := lexis.ScanLex(file, []byte(expr), r.Lex)
	last := ""
	for i := 0; i < len(lf.Toks); i++ {
		t := lf.Toks[i]
		switch {
		case t.Kind == lexis.Ident && (t.Text == "new" || t.Text == "await"):
		case t.Kind == lexis.Ident:
			last = t.Text
		case t.Text == "." || t.Text == "::" || t.Text == "->" || t.Text == "?.":
		case t.Text == "(":
			return last
		default:
			return ""
		}
	}
	return ""
}

// callMemberDefs finds member of the value a function returns: `config =
// loadConfig()` then `config.damageUrl` is the member assigned in loadConfig.
func (r *Resolver) callMemberDefs(c vctx, names []string, owner, member string) []defRef {
	ods, _, _ := r.nameDefs(c, owner)
	var defs []defRef
	for _, od := range ods {
		fnName := r.calleeOfExpr(od.file, od.expr)
		if fnName == "" {
			continue
		}
		var cand []CodeFunc
		if c.f != nil {
			for _, s := range c.f.Scopes {
				if s.Kind == lexis.ScopeFunc && s.Name == fnName {
					cand = append(cand, CodeFunc{File: c.file, Name: fnName, Scope: s.ID})
				}
			}
		}
		if len(cand) == 0 {
			files := map[string]bool{}
			if r.Index != nil {
				for _, fl := range r.Index.ImportedFiles(od.file, fnName) {
					files[fl] = true
				}
				for _, fn := range r.Index.FuncsNamed(fnName) {
					if files[fn.File] {
						cand = append(cand, fn)
					}
				}
			}
		}
		for _, fn := range cand {
			ff := c.f
			if fn.File != c.file && r.Load != nil {
				ff = r.Load(fn.File)
			}
			if ff == nil {
				continue
			}
			retVar := ""
			if fn.Scope >= 0 && fn.Scope < len(ff.Scopes) {
				sc := ff.Scopes[fn.Scope]
				retVar, _ = returnExpr(ff, &sc)
				retVar = strings.TrimSpace(retVar)
			}
			for _, a := range ff.Assigns {
				// `c.root = ..` on the local the function returns is a member of the value it builds (spec W10 D3)
				if a.Name == member && (a.Kind == "member" || isRecv(a.Recv) || a.Recv != "" && a.Recv == retVar) && within(ff, a.Scope, fn.Scope) {
					defs = append(defs, defRef{fn.File, a.Expr, a.Scope, a.Line})
				}
			}
		}
	}
	return defs
}

// isCtorName says a function name is one a constructor is declared under (lexicon values.constructor_names);
// a call site names the class.
func isCtorName(n string) bool { return lexicon.Default().ValueWord("constructor_names", n) }

// paramValue follows a parameter to the call sites of its function. The sites
// that resolve must agree; with none, the parameter stays a parameter.
func (r *Resolver) paramValue(c vctx, fn lexis.Scope, idx int, name string) Value {
	pv := paramValue(strings.TrimLeft(name, "$"))
	if r.Index == nil || c.depth >= maxValueDepth {
		return pv
	}
	if r.holdParams.on && r.holdParams.file == c.file && r.holdParams.scope == fn.ID {
		return pv
	}
	callee, class := fn.Name, ""
	if f := c.f; f != nil {
		if ts := typeScopeOf(f, fn.ID); ts >= 0 {
			if isCtorName(fn.Name) || f.Scopes[ts].Name == fn.Name {
				callee = f.Scopes[ts].Name
			} else {
				class = f.Scopes[ts].Name
			}
		}
	}
	params := fn.Params
	skip := 0
	for skip < len(params) && isRecv(params[skip]) {
		skip++
	}
	var vals []Value
	var sites []CodeCall
	for _, s := range r.Index.Calls[callee] {
		// a call of the same name on an unrelated receiver, or in a file that does not reach the function, passes nothing to it
		// a call inside the function itself is a recursion only when it goes through no receiver, its own or its
		// type's; another variable's method of the same name passes nothing to this function
		if s.File == c.file && s.Scope == fn.ID {
			if len(s.Recv) == 0 || len(s.Recv) == 1 && (isRecv(s.Recv[0]) || s.Recv[0] == class) {
				sites = append(sites, s)
			}
			continue
		}
		if r.Index.CallReaches(s, c.file, class, callee) {
			sites = append(sites, s)
		}
		if len(sites) == 8 {
			break
		}
	}
	for _, s := range sites {
		var arg *CodeArg
		for i := range s.Args {
			if s.Args[i].Name != "" && s.Args[i].Name == params[idx] {
				arg = &s.Args[i]
			}
		}
		if arg == nil && idx-skip >= 0 && idx-skip < len(s.Args) && s.Args[idx-skip].Name == "" {
			arg = &s.Args[idx-skip]
		}
		if arg == nil {
			continue
		}
		key := r.defKey(s.File, s.Line, "param:"+callee+":"+name)
		if r.visiting == nil {
			r.visiting = map[string]bool{}
		}
		if r.visiting[key] {
			continue
		}
		r.visiting[key] = true
		sc := r.ctxAt(s.File, 0)
		sc.scope, sc.line, sc.depth = s.Scope, s.Line, c.depth+1
		r.quiet++
		v := r.evalText(sc, arg.Text, s.File)
		r.quiet--
		delete(r.visiting, key)
		if v.Known() && !(len(v.Parts) == 1 && v.Parts[0].Kind == PartParam) {
			v.Sites = append([]PrefixSite{{File: s.File, Line: s.Line, Text: lineText(sc.f, s.Line)}}, v.Sites...)
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return pv
	}
	for _, v := range vals[1:] {
		if v.Canonical() != vals[0].Canonical() {
			r.note(CodeValAmbiguous, "parameter "+name+" of "+callee+" is passed different values")
			return pv
		}
	}
	return vals[0]
}
