package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The base a type receives through its constructor (spec W13b part 1c, C2b): a
// client, or an address, that a type is given when it is built has its base
// written where the type is constructed. The receiver is followed to the
// constructor parameter it is assigned from, the parameter to the construction
// sites of the type, the site to the argument in that position.

// ctorParam is a constructor parameter a name stands for.
type ctorParam struct {
	Type string      // the type the constructor builds
	Fn   lexis.Scope // the constructor
	Idx  int         // the parameter's position
	Name string      // the parameter's name
	File *lexis.File // the file that declares the type
}

// ctorParamOf says whether name, used in f at line inside a type, is a
// constructor parameter of that type: the parameter itself (a primary
// constructor's property, a promoted field), or a field the constructor assigns
// from one.
func ctorParamOf(f *lexis.File, name string, line int) (ctorParam, bool) {
	if f == nil || name == "" {
		return ctorParam{}, false
	}
	ts := -1
	for _, sc := range f.Scopes {
		if sc.Kind == lexis.ScopeType && sc.Line <= line && line <= sc.EndLine && (ts < 0 || sc.Line >= f.Scopes[ts].Line) {
			ts = sc.ID
		}
	}
	if ts < 0 {
		return ctorParam{}, false
	}
	typ := f.Scopes[ts]
	bare := func(s string) string { return strings.TrimLeft(strings.TrimSpace(s), "$") }
	// a primary constructor is part of the type's header (Kotlin, Scala, C#, a Java record): its
	// parameters are the type's own; the construction site's argument is read by position
	if len(typ.Ctor) > 0 {
		primary := lexis.Scope{ID: typ.ID, Kind: lexis.ScopeFunc, Name: typ.Name, Parent: typ.Parent, Params: typ.Ctor, Line: typ.Line}
		for i, p := range typ.Ctor {
			if bare(p) == bare(name) {
				return ctorParam{Type: typ.Name, Fn: primary, Idx: i, Name: bare(p), File: f}, true
			}
		}
		for _, a := range f.Assigns {
			if a.Name != bare(name) || a.Scope != ts || a.Kind == "member" && !isRecv(a.Recv) {
				continue
			}
			src := bare(a.Expr)
			for i, p := range typ.Ctor {
				if ctorIdentRe.MatchString(src) && bare(p) == src {
					return ctorParam{Type: typ.Name, Fn: primary, Idx: i, Name: src, File: f}, true
				}
			}
		}
	}
	for _, sc := range f.Scopes {
		if sc.Kind != lexis.ScopeFunc || sc.Parent != ts || !(isCtorName(sc.Name) || sc.Name == typ.Name) {
			continue
		}
		for i, p := range sc.Params {
			if bare(p) == bare(name) && !isRecv(bare(p)) {
				return ctorParam{Type: typ.Name, Fn: sc, Idx: i, Name: bare(p), File: f}, true
			}
		}
		for _, a := range f.Assigns {
			if a.Name != bare(name) || !within(f, a.Scope, sc.ID) || !(isRecv(a.Recv) || a.Kind == "member" || a.Recv == "") {
				continue
			}
			src := bare(a.Expr)
			if !ctorIdentRe.MatchString(src) {
				continue
			}
			for i, p := range sc.Params {
				if bare(p) == src && !isRecv(src) {
					return ctorParam{Type: typ.Name, Fn: sc, Idx: i, Name: src, File: f}, true
				}
			}
		}
	}
	return ctorParam{}, false
}

// ctorArg is the argument a construction site passes in the position of a
// constructor parameter.
type ctorArg struct {
	File  string
	Line  int
	Scope int
	Text  string
}

// ctorArgs lists the arguments the non-test construction sites of the type pass
// for the parameter, with the number of sites it found (a site that passes
// nothing in that position counts as a site and has no argument). Sites in the
// same file come first, then the repository's (the code index and its imports).
func (g *Graph) ctorArgs(file string, cp ctorParam) (args []ctorArg, sites int) {
	idx := g.resolver().Index
	if idx == nil || cp.Type == "" {
		return nil, 0
	}
	skip := 0
	for skip < len(cp.Fn.Params) && isRecv(strings.TrimLeft(cp.Fn.Params[skip], "$")) {
		skip++
	}
	var all []CodeCall
	for _, s := range idx.Calls[cp.Type] {
		if isNonCallSiteFile(s.File) {
			continue // a test builds the type with a stand-in
		}
		if s.File == file && s.Scope == cp.Fn.ID {
			continue
		}
		if s.File != file && !idx.CallReaches(s, file, "", cp.Type) {
			continue
		}
		all = append(all, s)
	}
	// the same file first, then the others in the index's order
	ordered := make([]CodeCall, 0, len(all))
	for _, s := range all {
		if s.File == file {
			ordered = append(ordered, s)
		}
	}
	for _, s := range all {
		if s.File != file {
			ordered = append(ordered, s)
		}
	}
	for _, s := range ordered {
		sites++
		var arg *CodeArg
		for i := range s.Args {
			if s.Args[i].Name != "" && s.Args[i].Name == cp.Name {
				arg = &s.Args[i]
			}
		}
		if arg == nil && cp.Idx-skip >= 0 && cp.Idx-skip < len(s.Args) && s.Args[cp.Idx-skip].Name == "" {
			arg = &s.Args[cp.Idx-skip]
		}
		if arg == nil {
			continue
		}
		args = append(args, ctorArg{File: s.File, Line: s.Line, Scope: s.Scope, Text: strings.TrimSpace(arg.Text)})
	}
	return args, sites
}

var ctorIdentRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

var spaceRunRe = regexp.MustCompile(`\s+`)

// theCtorArg is the one argument every construction site of the type passes:
// one site, or several that write the same expression. Several that differ, or
// a site whose argument is absent, answer nothing. found says the type has
// non-test construction sites at all.
func (g *Graph) theCtorArg(file string, cp ctorParam) (arg ctorArg, found, ok bool) {
	args, sites := g.ctorArgs(file, cp)
	if sites == 0 {
		return ctorArg{}, false, false
	}
	if len(args) != sites {
		g.note(Disposition{File: file, Line: cp.Fn.Line, Kind: "call", Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallCtorAmbiguous,
			Detail: cp.Type + ": a construction site passes no argument for " + cp.Name})
		return ctorArg{}, true, false
	}
	norm := func(s string) string { return spaceRunRe.ReplaceAllString(s, " ") }
	for _, a := range args[1:] {
		if norm(a.Text) != norm(args[0].Text) {
			g.note(Disposition{File: file, Line: cp.Fn.Line, Kind: "call", Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallCtorAmbiguous,
				Detail: cp.Type + " is built with different expressions for " + cp.Name + ": " + clipText(args[0].Text) + " | " + clipText(a.Text)})
			return ctorArg{}, true, false
		}
	}
	return args[0], true, true
}

// ctorBase is the base of the client a type receives through its constructor
// (name is the receiver as the call writes it). decided says the name is a
// constructor parameter of a type that is built somewhere: whatever the answer,
// no other rule may stand in for it.
func (g *Graph) ctorBase(fs *fileSites, name string, line, depth int) (v Value, src baseSrc, ok, decided bool) {
	cp, isParam := ctorParamOf(fs.f, name, line)
	if !isParam {
		return Value{}, baseSrc{}, false, false
	}
	arg, found, one := g.theCtorArg(fs.file, cp)
	if !found {
		return Value{}, baseSrc{}, false, false
	}
	if !one {
		return Value{}, baseSrc{}, false, true
	}
	lx := g.lex()
	sf := g.codeFile(arg.File)
	if sf == nil {
		return Value{}, baseSrc{}, false, true
	}
	// the client built inline at the site: its base is written in the argument
	mini := lexis.Scan(arg.File, []byte(arg.Text), nil)
	var hits []baseHit
	for _, h := range g.baseHits(mini, 0, len(mini.Src), lx) {
		hits = append(hits, baseHit{Expr: h.Expr, Line: arg.Line, Scope: arg.Scope})
	}
	distinct := map[string]bool{}
	for _, h := range hits {
		distinct[strings.TrimSpace(h.Expr)] = true
	}
	switch {
	case len(distinct) == 1:
		h := hits[0]
		val := g.baseValue(arg.File, sf, h)
		if !baseUsable(val) {
			val = g.writtenName(strings.TrimSpace(h.Expr))
		}
		if len(val.Parts) > 0 {
			g.noteCtor(fs.file, cp, arg)
			return val, baseSrc{arg.File, arg.Line}, true, true
		}
	case len(distinct) == 0 && ctorIdentRe.MatchString(arg.Text) && depth < 3:
		// the client is a variable of the site: follow it there
		if v, s, ok := g.followClientAt(&fileSites{file: arg.File, f: sf}, arg.Text, "", arg.Line, depth+1); ok {
			g.noteCtor(fs.file, cp, arg)
			return v, s, true, true
		}
	}
	return Value{}, baseSrc{}, false, true
}

// writtenName is a base the code writes as a name nothing evaluates: a param
// part that carries the name as written (the record's via item).
func (g *Graph) writtenName(expr string) Value {
	if !placeholderExprRe.MatchString(expr) {
		return Value{}
	}
	return Value{Parts: []Part{{Kind: PartParam, Text: expr}}}
}

func (g *Graph) noteCtor(file string, cp ctorParam, arg ctorArg) {
	g.note(Disposition{File: file, Line: cp.Fn.Line, Kind: "call", Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallCtorBase,
		Detail: cp.Type + "(" + cp.Name + ") is built at " + arg.File + ":" + itoa(arg.Line) + " with " + clipText(arg.Text)})
}
