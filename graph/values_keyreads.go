package graph

import (
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Config reads with a default (spec W12e E3). A model key fact is verified against the statement that reads the
// key: the statement writes the key as a string literal and the target as the literal default that follows it. The
// statement is recorded here, with the name it assigns (a local, `x.f = ...`, a struct-literal field `f: ...`), and the
// value resolver gives that name the key and its default. Nothing in this file names a config API: the statement's own
// text is the evidence.

// KeyRead is one verified read.
type KeyRead struct {
	File    string
	Line    int // the first line of the statement
	Name    string
	Key     string
	Default string
}

func (c *ConfigHosts) addKeyRead(k KeyRead) {
	if c == nil {
		return
	}
	for _, o := range c.KeyReads {
		if o == k {
			return
		}
	}
	c.KeyReads = append(c.KeyReads, k)
}

func keyReadValue(k KeyRead, text string) Value {
	return Value{Parts: []Part{{Kind: PartKey, Text: k.Key, Default: k.Default}},
		Sites: []PrefixSite{{File: k.File, Line: k.Line, Text: text}}}
}

// bareMember is the last name of a dotted name (`this.root` -> root).
func bareMember(name string) string {
	if i := strings.LastIndexAny(name, ".:>"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// keyReadAt is the read the statement at file:line makes into the name.
func (r *Resolver) keyReadAt(file string, line int, name string) (KeyRead, bool) {
	if r.Cfg == nil {
		return KeyRead{}, false
	}
	n := bareMember(name)
	for _, k := range r.Cfg.KeyReads {
		if k.File == file && k.Line == line && k.Name == n {
			return k, true
		}
	}
	return KeyRead{}, false
}

// keyField is the value of a field or a local a key read assigns, found by its name when the code does not bind the
// name where the resolver looks (a field of a settings object written in another function, a struct-literal field).
// A read is visible only where the code links to it (spec W12f F2): in its own file, and from another file of the SAME
// unit through an import of the name or of its holder (`holders`: the names the member is read from). A name nothing
// links, and a read of another unit, is no one's value: the bare name alone proves nothing. The reads of the name
// must agree on key and default: two different ones leave the name unknown.
func (r *Resolver) keyField(c vctx, name string, holders ...string) (Value, bool) {
	if r.Cfg == nil || len(r.Cfg.KeyReads) == 0 {
		return Value{}, false
	}
	n := bareMember(name)
	var first *KeyRead
	for i := range r.Cfg.KeyReads {
		k := &r.Cfg.KeyReads[i]
		if k.Name != n || !r.keyReadLinked(c.file, *k, n, holders) {
			continue
		}
		if first == nil {
			first = k
		} else if first.Key != k.Key || first.Default != k.Default {
			r.note(CodeValAmbiguous, n+" is read from different keys or defaults")
			return Value{}, false
		}
	}
	if first == nil {
		return Value{}, false
	}
	text := ""
	if f := r.loadForKey(first.File); f != nil {
		text = lineText(f, first.Line)
	}
	return keyReadValue(*first, text), true
}

// keyReadLinked says the code of file links to the read: it is written in the file itself, or the file imports the
// read's file (by the name, by its holder or by any name) and both belong to one unit.
func (r *Resolver) keyReadLinked(file string, k KeyRead, name string, holders []string) bool {
	if k.File == file {
		return true
	}
	if r.Index == nil || r.Cfg == nil || unitOfDirs(r.Cfg.UnitDirs, k.File) != unitOfDirs(r.Cfg.UnitDirs, file) {
		return false
	}
	for _, h := range append([]string{name}, holders...) {
		for _, f := range r.Index.ImportedFiles(file, h) {
			if f == k.File {
				return true
			}
		}
	}
	// the file imports the read's file (by any name: `settings = load()` links the field `settings.root` to the file that
	// holds `load`)
	for _, im := range r.Index.ImportsOf(file) {
		for _, f := range r.Index.ResolveImport(file, im.Path) {
			if f == k.File {
				return true
			}
		}
	}
	// a file the code index does not hold (one read with the fallback syntax) is linked by the relative path the import
	// writes: the read's file, with or without its extension
	lf := r.loadForKey(file)
	if lf == nil {
		return false
	}
	for _, im := range lf.Imports {
		if !strings.HasPrefix(im.Path, ".") {
			continue
		}
		to := path.Join(path.Dir(file), im.Path)
		if to != k.File && to != strings.TrimSuffix(k.File, path.Ext(k.File)) {
			continue
		}
		for _, n := range append(append([]string{name}, holders...), "") {
			if n == "" && im.Ambient || hasWord(im.Names, n) || hasWord(im.Bound, n) {
				return true
			}
		}
	}
	return false
}

func (r *Resolver) loadForKey(file string) *lexis.File {
	if r.Load == nil {
		return nil
	}
	return r.Load(file)
}

// hasKeyDefault says the value holds a config key that carries a default.
func (v Value) hasKeyDefault() bool {
	for _, p := range v.Parts {
		if p.Kind == PartKey && p.Default != "" {
			return true
		}
	}
	return false
}

// accessorValue evaluates `x.name()` / `name()` / `self.name()`: a function of the repository with no parameter and
// one result expression (a `return`, an expression body, or the one statement of the body without a terminator). Only
// a value that holds a key read with a default is taken: what this adds is the reading of config values, nothing else
// of the repository's functions changes meaning.
func (r *Resolver) accessorValue(c vctx, callee []string) (Value, bool) {
	if r.Index == nil || r.Load == nil || len(callee) == 0 || len(callee) > 2 || r.Cfg == nil || len(r.Cfg.KeyReads) == 0 {
		return Value{}, false
	}
	name := callee[len(callee)-1]
	var found *CodeFunc
	for _, fn := range r.Index.FuncsNamed(name) {
		fn := fn
		ff := r.Load(fn.File)
		if ff == nil || fn.Scope < 0 || fn.Scope >= len(ff.Scopes) || len(realParams(ff.Scopes[fn.Scope].Params, ff.Family)) != 0 {
			continue
		}
		if found != nil {
			return Value{}, false // two functions of the name: ambiguous
		}
		found = &fn
	}
	if found == nil {
		return Value{}, false
	}
	ff := r.Load(found.File)
	s := ff.Scopes[found.Scope]
	expr, line := returnExpr(ff, &s)
	if expr == "" {
		expr, line = singleExpr(ff, &s)
	}
	if expr == "" {
		return Value{}, false
	}
	key := r.defKey(found.File, line, "()"+name)
	if r.visiting == nil {
		r.visiting = map[string]bool{}
	}
	if r.visiting[key] {
		return Value{}, false
	}
	r.visiting[key] = true
	dc := r.ctxAt(found.File, 0)
	dc.scope, dc.line, dc.depth = s.ID, line, c.depth+1
	v := r.evalText(dc, expr, found.File)
	delete(r.visiting, key)
	if !v.Known() || !v.hasKeyDefault() {
		return Value{}, false
	}
	v.Sites = append([]PrefixSite{{File: found.File, Line: line, Text: lineText(ff, line)}}, v.Sites...)
	return v, true
}

// singleExpr is the one statement of a body that has no terminator: the expression a body written without a return
// word gives back. "" when the body has several statements or the one statement ends with a terminator.
func singleExpr(f *lexis.File, fn *lexis.Scope) (string, int) {
	masked := strings.Split(string(f.MaskedBytes()), "\n")
	expr, line, n := "", 0, 0
	for l := fn.Line + 1; l < fn.EndLine && l-1 < len(masked); l++ {
		t := strings.TrimSpace(masked[l-1])
		if t == "" || t == "{" || t == "}" {
			continue
		}
		expr, line = t, l
		n++
	}
	if n != 1 || strings.HasSuffix(expr, ";") {
		return "", 0
	}
	return expr, line
}
