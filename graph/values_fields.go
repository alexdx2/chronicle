package graph

import (
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The field of a value a factory or a constructor builds (spec W10 D3): `s = S.make()` where `make` returns
// `cls(root=env("R", "/o"))`, `S("/o")` whose initializer stores its first parameter in `root`, an accessor
// that returns the field. One mechanism, read where a path prefix, a mount prefix or a prefix key is evaluated.

const maxFieldDepth = 4

// ctorField evaluates field of the value the expression builds. file is where the expression is written.
func (r *Resolver) ctorField(file, expr string, line int, field string, depth int) (Value, bool) {
	if depth > maxFieldDepth || r.Load == nil || r.Index == nil {
		return Value{}, false
	}
	expr = strings.TrimSpace(expr)
	lf := lexis.Scan(file, []byte(expr), nil)
	if lf == nil || !lf.Known() {
		return Value{}, false
	}
	var cl *lexis.Call
	for i := range lf.Calls {
		if !lf.Calls[i].Decl && (cl == nil || lf.Calls[i].Off < cl.Off) {
			cl = &lf.Calls[i]
		}
	}
	if cl == nil {
		return Value{}, false
	}
	name := cl.Name()
	qual := ""
	if len(cl.Callee) >= 2 {
		qual = cl.Callee[len(cl.Callee)-2]
	}
	// a factory: a function (or a member of a type) whose one return builds the value
	for _, fn := range r.Index.FuncsNamed(name) {
		ff := r.Load(fn.File)
		if ff == nil || fn.Scope < 0 || fn.Scope >= len(ff.Scopes) {
			continue
		}
		s := ff.Scopes[fn.Scope]
		ts := typeScopeOf(ff, fn.Scope)
		if qual != "" && (ts < 0 || ff.Scopes[ts].Name != qual) {
			continue
		}
		if isCtorName(s.Name) {
			continue
		}
		ret, rline := returnExpr(ff, &s)
		if ret == "" {
			continue
		}
		// the class itself returned by name (`cls(...)`, `new self(...)`): the factory's own type
		rl := lexis.Scan(fn.File, []byte(ret), nil)
		self := false
		for _, c := range rl.Calls {
			// a name that is no function and no type of the repository, called in a member: the class itself (`cls(..)`)
			if !c.Decl && len(c.Callee) == 1 && ts >= 0 && (hasWord(s.Params, c.Name()) || c.Name() != ff.Scopes[ts].Name && len(r.Index.FuncsNamed(c.Name())) == 0 && !r.typeNamed(fn.File, c.Name())) {
				self = true
			}
		}
		if self && ts >= 0 {
			if v, ok := r.fieldOfType(fn.File, ff, ts, rl, field, fn.File, rline); ok {
				return v, true
			}
			continue
		}
		if v, ok := r.ctorField(fn.File, ret, rline, field, depth+1); ok {
			return v, true
		}
	}
	// a constructor call of a type of the repository
	for _, tf := range r.typeFiles(file, name) {
		ff := r.Load(tf)
		if ff == nil {
			continue
		}
		for _, s := range ff.Scopes {
			if s.Kind == lexis.ScopeType && s.Name == name {
				if v, ok := r.fieldOfType(tf, ff, s.ID, lf, field, file, line); ok {
					return v, true
				}
			}
		}
	}
	return Value{}, false
}

// typeFiles lists the files that may declare the type a name stands for: the file itself and what it imports.
func (r *Resolver) typeFiles(file, name string) []string {
	out := []string{file}
	for _, f := range r.Index.ImportedFiles(file, name) {
		out = append(out, f)
	}
	return out
}

// fieldOfType reads field of the type scope ts built by the first call of call (its arguments: the constructor's).
func (r *Resolver) fieldOfType(tfile string, tf *lexis.File, ts int, call *lexis.File, field, callFile string, callLine int) (Value, bool) {
	var cl *lexis.Call
	for i := range call.Calls {
		if !call.Calls[i].Decl && (cl == nil || call.Calls[i].Off < cl.Off) {
			cl = &call.Calls[i]
		}
	}
	var ctor *lexis.Scope
	for i := range tf.Scopes {
		s := &tf.Scopes[i]
		if s.Kind == lexis.ScopeFunc && s.Parent == ts && (isCtorName(s.Name) || s.Name == tf.Scopes[ts].Name) {
			ctor = s
		}
	}
	// an assignment of the field in the constructor: a parameter, or something the constructor fixes itself
	if ctor != nil {
		for _, a := range tf.Assigns {
			if a.Name != field || !isRecv(a.Recv) || !within(tf, a.Scope, ctor.ID) {
				continue
			}
			expr := strings.TrimSpace(a.Expr)
			params := realParams(ctor.Params, tf.Family)
			for pi, p := range params {
				if lexicon.Default().BareName(tf.Family, p) != lexicon.Default().BareName(tf.Family, expr) {
					continue
				}
				if cl != nil {
					pos := 0
					for _, ar := range cl.Args {
						if ar.Name == p || ar.Name == field {
							return r.argValue(callFile, argValueText(ar), callLine), true
						}
						if ar.Name == "" {
							if pos == pi {
								return r.argValue(callFile, argValueText(ar), callLine), true
							}
							pos++
						}
					}
				}
				return Value{}, false
			}
			return r.Resolve(tfile, expr, a.Line), true
		}
	}
	// a field the call names directly (`cls(root=...)`, `S{root: ...}`)
	if cl != nil {
		for _, ar := range cl.Args {
			if ar.Name == field {
				return r.argValue(callFile, argValueText(ar), callLine), true
			}
		}
	}
	return Value{}, false
}

func (r *Resolver) argValue(file, text string, line int) Value {
	return r.Resolve(file, strings.TrimSpace(text), line)
}

// typeNamed says the file or what it imports declares a type of the name.
func (r *Resolver) typeNamed(file, name string) bool {
	for _, tf := range r.typeFiles(file, name) {
		if ff := r.Load(tf); ff != nil {
			for _, s := range ff.Scopes {
				if s.Kind == lexis.ScopeType && s.Name == name {
					return true
				}
			}
		}
	}
	return false
}
