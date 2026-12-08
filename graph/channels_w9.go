package graph

import (
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Channel claims need positive evidence (spec W9 H2). A produces/consumes claim of the model is dropped only on
// positive evidence that its name is no channel: the name is passed to a value the repository or the runtime
// builds and that reaches nothing outside the repository, the call stands where nothing runs it, or the name is
// no name at all. When the origin of the receiver cannot be determined the claim stays and the ledger says it is
// unsure (W9-CH-UNSURE).
//
// The origin of a name is read from what binds it:
//   - an import: outside the repository by its bound names (never by the segments of its path); inside the
//     repository it is followed to the defining file, where the exported value is judged the same way;
//   - an assignment, a declared type (generic types read with balanced brackets), a parameter;
//   - a repository function the call goes through: the parameter that carries the name is followed into the
//     function's body, to the calls that reach something outside.

var leadIdentRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// chOrigin is where a value comes from.
type chOrigin int

const (
	chUnknown chOrigin = iota // nothing the code shows
	chRepo                    // built from a type or function the repository (or the runtime) defines
	chExt                     // made from, or typed by, something imported from outside the repository
)

func joinOrigin(a, b chOrigin) chOrigin {
	if a == chExt || b == chExt {
		return chExt
	}
	if a == chRepo || b == chRepo {
		return chRepo
	}
	return chUnknown
}

type chanCtx struct {
	g        *Graph
	cfg      *ConfigHosts
	idx      *CodeIndex
	files    map[string]*chanFile
	famAmb   map[string]bool // family -> some file imports an ambient module from outside
	mentions map[string]struct {
		files []string
		n     int
	} // name -> the files that spell it as a word, and how often
}

type chanFile struct {
	path    string
	f       *lexis.File
	bound   map[string]int // local name -> index of the import that binds it
	ext     []int8         // per import: 0 not judged, 1 outside the repository, 2 inside
	params  map[string]bool
	consts  map[string]string
	selfs   map[string]bool // the family's implicit receiver names
	masked  string
	reached map[int]int8 // function scope -> 1 reached, 2 not reached
}

func (g *Graph) chanCtxOf() *chanCtx {
	if g.chCtx != nil && g.chCtx.cfg == g.domainConfig {
		return g.chCtx
	}
	c := &chanCtx{g: g, cfg: g.domainConfig, files: map[string]*chanFile{}, famAmb: map[string]bool{}, mentions: map[string]struct {
		files []string
		n     int
	}{}}
	if c.cfg != nil {
		c.idx = c.cfg.Code
	}
	g.chCtx = c
	return c
}

func (c *chanCtx) file(path string) *chanFile {
	if cf, ok := c.files[path]; ok {
		return cf
	}
	var cf *chanFile
	if f := c.g.codeFile(path); f != nil && f.Known() {
		cf = &chanFile{path: path, f: f, bound: map[string]int{}, ext: make([]int8, len(f.Imports)), params: map[string]bool{}, consts: map[string]string{}, selfs: map[string]bool{}, reached: map[int]int8{}}
		for i, im := range f.Imports {
			for _, n := range im.Bound {
				cf.bound[n] = i
			}
		}
		for _, s := range f.Scopes {
			for _, p := range s.Params {
				cf.params[p] = true
			}
		}
		for _, call := range f.Calls {
			for _, a := range call.Args {
				for _, p := range a.FnParams {
					cf.params[p] = true
				}
			}
		}
		for _, a := range f.Assigns {
			if a.Recv == "" && a.Str >= 0 && a.Str < len(f.Strs) {
				cf.consts[a.Name] = f.Strs[a.Str].Value()
			}
		}
		if syn, ok := c.g.lex().Syntax(f.Family); ok {
			for _, w := range syn.SelfWords {
				cf.selfs[w] = true
			}
		}
		cf.masked = string(f.MaskedBytes())
	}
	c.files[path] = cf
	return cf
}

// external says the import comes from outside the repository.
func (c *chanCtx) external(cf *chanFile, i int) bool {
	if cf.ext[i] == 0 {
		cf.ext[i] = 2
		im := cf.f.Imports[i]
		if !strings.HasPrefix(im.Path, ".") && (c.idx == nil || len(c.idx.ResolveImport(cf.path, im.Path)) == 0) {
			cf.ext[i] = 1
		}
	}
	return cf.ext[i] == 1
}

// ambient says names the file does not bind may come from a module imported from outside: its own ambient import,
// or, in a family whose imports are global (`require "x"` in a boot file), one anywhere in the repository.
func (c *chanCtx) ambient(cf *chanFile) bool {
	for i, im := range cf.f.Imports {
		if im.Ambient && c.external(cf, i) {
			return true
		}
	}
	syn, ok := c.g.lex().Syntax(cf.f.Family)
	if !ok || !syn.AmbientImports || c.idx == nil {
		return false
	}
	if v, done := c.famAmb[cf.f.Family]; done {
		return v
	}
	c.famAmb[cf.f.Family] = false
	for _, file := range c.idx.Files {
		of := c.file(file)
		if of == nil || of.f.Family != cf.f.Family {
			continue
		}
		for i, im := range of.f.Imports {
			if im.Ambient && c.external(of, i) {
				c.famAmb[cf.f.Family] = true
				return true
			}
		}
	}
	return false
}

// definedInRepo says the repository declares a type, function or top-level value of the name.
func (c *chanCtx) definedInRepo(cf *chanFile, name string) bool {
	for _, s := range cf.f.Scopes {
		if s.Name == name {
			return true
		}
	}
	if c.idx == nil {
		return false
	}
	return len(c.idx.TypeFiles[name]) > 0 || len(c.idx.FuncsNamed(name)) > 0 || len(c.idx.DefsNamed(name)) > 0
}

func (cf *chanFile) assigned(name string) bool {
	for _, a := range cf.f.Assigns {
		if a.Name == name {
			return true
		}
	}
	return false
}

// builtinName says nothing the code shows binds the name: it is no import, no declaration of the repository, no
// parameter and no assignment, and no ambient import could have brought it. It is something the runtime provides.
func (c *chanCtx) builtinName(cf *chanFile, name string) bool {
	if _, ok := cf.bound[name]; ok || cf.params[name] || cf.selfs[name] || cf.assigned(name) || c.definedInRepo(cf, name) {
		return false
	}
	return !c.ambient(cf)
}

// origin says where the value a name holds in a file comes from.
func (c *chanCtx) origin(file, name string, depth int, seen map[string]bool) chOrigin {
	if depth > 6 || name == "" {
		return chUnknown
	}
	key := file + "\x00" + name
	if seen[key] {
		return chUnknown
	}
	seen[key] = true
	defer delete(seen, key)
	cf := c.file(file)
	if cf == nil {
		return chUnknown
	}
	if i, ok := cf.bound[name]; ok {
		return c.importOrigin(cf, i, name, depth, seen)
	}
	res := chUnknown
	for _, a := range cf.f.Assigns {
		if a.Name == name && a.Expr != "" {
			res = joinOrigin(res, c.exprOrigin(file, a.Expr, depth+1, seen))
			if res == chExt {
				return res
			}
		}
	}
	for _, id := range c.declaredTypes(cf, name) {
		res = joinOrigin(res, c.origin(file, id, depth+1, seen))
		if res == chExt {
			return res
		}
	}
	if res != chUnknown {
		return res
	}
	for si, s := range cf.f.Scopes {
		if s.Name == name {
			return c.scopeOrigin(cf, si, depth, seen)
		}
	}
	if c.idx != nil {
		for _, tf := range c.idx.TypeFiles[name] {
			if o := c.exportOrigin(tf, name, depth+1, seen); o != chUnknown {
				return o
			}
		}
		for _, fn := range c.idx.FuncsNamed(name) {
			if o := c.exportOrigin(fn.File, name, depth+1, seen); o != chUnknown {
				return o
			}
		}
	}
	if name[0] >= 'A' && name[0] <= 'Z' && !cf.params[name] && c.ambient(cf) {
		return chExt // a type of a module the file imports whole
	}
	return chUnknown
}

func (c *chanCtx) importOrigin(cf *chanFile, i int, local string, depth int, seen map[string]bool) chOrigin {
	if c.external(cf, i) {
		return chExt
	}
	im := cf.f.Imports[i]
	orig := local
	if o, ok := im.As[local]; ok {
		orig = o
	}
	var targets []string
	if c.idx != nil {
		targets = c.idx.ResolveImport(cf.path, im.Path)
	}
	res := chUnknown
	for _, t := range targets {
		res = joinOrigin(res, c.exportOrigin(t, orig, depth+1, seen))
		if res == chExt {
			return res
		}
	}
	if res == chUnknown {
		return chRepo
	}
	return res
}

// exportOrigin judges what a repository file defines under a name: a value (its initializer), a type (its header),
// a function (what its body reaches). A name the file does not define is the module itself: it reaches outside
// when the file imports something from there.
func (c *chanCtx) exportOrigin(file, name string, depth int, seen map[string]bool) chOrigin {
	if depth > 6 {
		return chUnknown
	}
	tf := c.file(file)
	if tf == nil {
		return chRepo
	}
	if i, ok := tf.bound[name]; ok {
		return c.importOrigin(tf, i, name, depth, seen)
	}
	res, found := chUnknown, false
	for _, a := range tf.f.Assigns {
		if a.Name == name && a.Expr != "" && a.Recv == "" {
			found = true
			res = joinOrigin(res, c.exprOrigin(file, a.Expr, depth+1, seen))
		}
	}
	for si, s := range tf.f.Scopes {
		if s.Name == name && (s.Kind == lexis.ScopeType || s.Kind == lexis.ScopeFunc) {
			found = true
			res = joinOrigin(res, c.scopeOrigin(tf, si, depth, seen))
		}
	}
	if found {
		if res == chUnknown {
			return chRepo
		}
		return res
	}
	for i := range tf.f.Imports {
		if c.external(tf, i) {
			return chExt
		}
	}
	return chRepo
}

// scopeOrigin judges a type or a function the repository declares: a type that extends something from outside is
// from outside; a function whose body calls something from outside may hand it on.
func (c *chanCtx) scopeOrigin(cf *chanFile, si, depth int, seen map[string]bool) chOrigin {
	s := cf.f.Scopes[si]
	if s.Kind == lexis.ScopeType {
		if c.headExt(cf, s, depth, seen) {
			return chExt
		}
		return chRepo
	}
	for _, call := range cf.f.Calls {
		if call.Decl || len(call.Callee) == 0 || !within(cf.f, call.Scope, si) {
			continue
		}
		if c.origin(cf.path, call.Callee[0], depth+1, seen) == chExt {
			return chExt
		}
	}
	return chRepo
}

// headExt says the declaration line of a type names a supertype from outside the repository.
func (c *chanCtx) headExt(cf *chanFile, s lexis.Scope, depth int, seen map[string]bool) bool {
	for _, id := range c.supertypes(cf, s) {
		if c.origin(cf.path, id, depth+1, seen) == chExt {
			return true
		}
	}
	return false
}

// supertypes lists the names a type declaration puts after its own name, without the words that introduce them.
func (c *chanCtx) supertypes(cf *chanFile, s lexis.Scope) []string {
	line := cf.f.LineText(s.Line)
	m := regexp.MustCompile(`(?:^|[^\w$])` + regexp.QuoteMeta(s.Name) + `(?:[^\w$]|$)`).FindStringIndex(line)
	if m == nil {
		return nil
	}
	rest := line[m[1]-1:]
	if m[1] == len(line) && !strings.HasSuffix(line, s.Name) {
		rest = ""
	}
	if j := strings.Index(rest, "{"); j >= 0 {
		rest = rest[:j]
	}
	syn, _ := c.g.lex().Syntax(cf.f.Family)
	rest = strings.TrimSpace(rest)
	rest = dropBalanced(rest, '<', '>')
	if !syn.BasesInParens {
		rest = dropBalanced(rest, '(', ')') // the constructor's parameters
	}
	var out []string
	for _, id := range identTokens(rest) {
		if c.g.lex().IsTypeKeyword(id) || hasWord(syn.SupertypeWords, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func hasWord(ws []string, w string) bool {
	for _, x := range ws {
		if x == w {
			return true
		}
	}
	return false
}

// dropBalanced removes the first balanced open..close group that starts the text, possibly after spaces.
func dropBalanced(s string, open, close byte) string {
	t := strings.TrimLeft(s, " \t")
	if t == "" || t[0] != open {
		return s
	}
	depth := 0
	for i := 0; i < len(t); i++ {
		if t[i] == open {
			depth++
		} else if t[i] == close {
			depth--
			if depth == 0 {
				return t[i+1:]
			}
		}
	}
	return ""
}

// ---- expressions -------------------------------------------------------------

// leadChain reads the dotted chain an expression starts with (`new Kafka({..}).producer()`: Kafka, producer) and
// whether it is called or constructed. The construction words and the words that suspend or return a value come
// from the lexicon.
func (c *chanCtx) leadChain(cf *chanFile, expr string) (elems []string, called, construct bool) {
	lx := c.g.lex()
	syn, _ := lx.Syntax(cf.f.Family)
	e := expr
	for guard := 0; guard < 4; guard++ {
		m := leadIdentRe.FindStringIndex(e)
		if m == nil {
			return nil, false, false
		}
		w := e[m[0]:m[1]]
		if hasWord(syn.NewPrefix, w) {
			construct = true
		} else if !lx.IsControlKeyword(w) && !lx.IsAssignModifier(w) {
			break
		}
		e = e[m[1]:]
	}
	m := leadIdentRe.FindStringIndex(e)
	if m == nil {
		return nil, false, false
	}
	e = e[m[0]:]
	i := 0
	for i < len(e) {
		m := leadIdentRe.FindStringIndex(e[i:])
		if m == nil || m[0] != 0 {
			break
		}
		elems = append(elems, e[i:i+m[1]])
		i += m[1]
		// a member separator: any run of punctuation made of `.`, `:`, `-`, `>`, `?`, `!`, `\` between two names
		j := i
		for j < len(e) && strings.IndexByte(".:->?!\\", e[j]) >= 0 {
			j++
		}
		if j == i || j >= len(e) || !isIdentStartByte(e[j]) {
			break
		}
		i = j
	}
	if n := len(elems); n > 1 && hasWord(syn.NewMember, elems[n-1]) {
		elems = elems[:n-1]
		construct = true
	}
	if i < len(e) && e[i] == '(' {
		called = true
	}
	if !construct && called && len(elems) > 0 {
		if r := elems[len(elems)-1]; r != "" && r[0] >= 'A' && r[0] <= 'Z' {
			construct = true
		}
	}
	return elems, called, construct
}

func isIdentStartByte(b byte) bool {
	return b == '_' || b == '$' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// exprOrigin judges the value an initializer builds.
func (c *chanCtx) exprOrigin(file, expr string, depth int, seen map[string]bool) chOrigin {
	cf := c.file(file)
	if cf == nil || depth > 8 {
		return chUnknown
	}
	elems, called, construct := c.leadChain(cf, expr)
	if len(elems) == 0 {
		return chUnknown
	}
	res := chUnknown
	recv := elems
	if len(elems) > 1 {
		recv = elems[:len(elems)-1] // the last name is the member or method read
	}
	for _, e := range recv {
		res = joinOrigin(res, c.origin(file, e, depth+1, seen))
		if res == chExt {
			return res
		}
	}
	if res == chUnknown && len(elems) == 1 && (called || construct) && c.builtinName(cf, elems[0]) {
		return chRepo // a construction or call of something the runtime provides
	}
	return res
}

// declaredTypes lists the names a declaration of the identifier gives its type: `x: T<A, B>`, `T<A, B> x`,
// `x *pkg.T`. Generic arguments are read with balanced brackets.
func (c *chanCtx) declaredTypes(cf *chanFile, name string) []string {
	src := cf.masked
	lx := c.g.lex()
	var out []string
	for from := 0; ; {
		j := strings.Index(src[from:], name)
		if j < 0 {
			break
		}
		a := from + j
		b := a + len(name)
		from = b
		if a > 0 && (isWordByte(src[a-1]) || src[a-1] == '.') || b < len(src) && isWordByte(src[b]) {
			continue
		}
		k := b
		for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
			k++
		}
		if k < len(src) && src[k] == '?' {
			k++
			for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
				k++
			}
		}
		switch {
		case k < len(src) && src[k] == ':' && !(k+1 < len(src) && (src[k+1] == ':' || src[k+1] == '=')):
			out = append(out, identTokens(readTypeText(src, k+1))...)
		case k > b && k < len(src) && strings.IndexByte("*&[", src[k]) >= 0 || k > b && k < len(src) && isIdentStartByte(src[k]):
			// a name before its type (`nc *nats.Conn`, `ch chan Msg`)
			k2 := k
			for k2 < len(src) && strings.IndexByte("*&[]", src[k2]) >= 0 {
				k2++
			}
			if k2 < len(src) && isIdentStartByte(src[k2]) {
				t := readTypeText(src, k2)
				if ids := identTokens(t); len(ids) > 0 && !lx.IsControlKeyword(ids[0]) && ids[0] != "as" && ids[0] != "from" {
					out = append(out, ids...)
				}
			}
		}
		// a type before the name (`KafkaTemplate<String, Event> template`, `IProducer<K, V> producer`)
		out = append(out, c.typeBefore(src, a)...)
	}
	return out
}

// readTypeText reads a type from start up to the first `,` `;` `=` `)` `{` or newline outside brackets.
func readTypeText(src string, start int) string {
	depth := 0
	for i := start; i < len(src) && i < start+300; i++ {
		switch ch := src[i]; ch {
		case '<', '(', '[':
			depth++
		case '>', ']':
			if depth > 0 {
				depth--
			}
		case ')':
			if depth == 0 {
				return src[start:i]
			}
			depth--
		case ',', ';', '=', '{', '\n':
			if depth == 0 {
				return src[start:i]
			}
		}
	}
	return src[start:minInt(len(src), start+300)]
}

// typeBefore reads the type written right before a declared name.
func (c *chanCtx) typeBefore(src string, a int) []string {
	lx := c.g.lex()
	k := a
	for k > 0 && (src[k-1] == ' ' || src[k-1] == '\t') {
		k--
	}
	if k == a || k == 0 {
		return nil
	}
	end := k
	if src[k-1] == '>' {
		depth := 0
		for k > 0 {
			k--
			if src[k] == '>' {
				depth++
			} else if src[k] == '<' {
				depth--
				if depth == 0 {
					break
				}
			}
		}
		if depth != 0 {
			return nil
		}
	}
	for k > 0 && (isWordByte(src[k-1]) || src[k-1] == '.' || src[k-1] == ':') {
		k--
	}
	t := src[k:end]
	ids := identTokens(t)
	if len(ids) == 0 {
		return nil
	}
	if w := ids[0]; lx.IsAssignModifier(w) || lx.IsControlKeyword(w) || lx.IsFuncKeyword(w) || lx.IsTypeKeyword(w) {
		return nil
	}
	return ids
}

// ---- calls -------------------------------------------------------------------

// A chEvidence of a call: "ext" it reaches something outside the repository, "recv" its receiver is built from a
// repository type or a runtime builtin, "call" it calls a repository function that reaches nothing outside, "" it
// shows nothing.
func (c *chanCtx) callEvidence(file string, ci, argIdx, depth int, seen map[string]bool) string {
	cf := c.file(file)
	if cf == nil || depth > 4 {
		return ""
	}
	key := file + "\x00call\x00" + itoa(ci) + "\x00" + itoa(argIdx)
	if seen[key] {
		return ""
	}
	seen[key] = true
	defer delete(seen, key)
	call := cf.f.Calls[ci]
	head := ci
	for k := 0; k < 64 && cf.f.Calls[head].Recv >= 0; k++ {
		head = cf.f.Calls[head].Recv
	}
	hc := cf.f.Calls[head]
	res := ""
	note := func(o chOrigin, kind string) bool {
		if o == chExt {
			return true
		}
		if o == chRepo && res == "" {
			res = kind
		}
		return false
	}
	osn := func(n string) chOrigin { return c.origin(file, n, 0, seen) }
	switch {
	case len(hc.Callee) == 1:
		n := hc.Callee[0]
		if n == "" {
			return ""
		}
		o := osn(n)
		if o == chUnknown && c.builtinName(cf, n) {
			if note(chRepo, "recv") {
				return "ext"
			}
		} else if o == chUnknown && n[0] >= 'A' && n[0] <= 'Z' && !cf.params[n] && c.ambient(cf) {
			return "ext"
		} else if note(o, "call") {
			return "ext"
		}
	case len(hc.Callee) >= 2:
		for _, e := range hc.Callee[:len(hc.Callee)-1] {
			if note(osn(e), "recv") {
				return "ext"
			}
		}
		if len(hc.Callee) == 2 && c.implicitReceiver(cf, hc.Scope, hc.Callee[0]) && c.classExtendsExt(cf, hc.Scope) {
			return "ext"
		}
	}
	for _, a := range call.Args {
		for _, id := range identTokens(stringLitRe.ReplaceAllString(a.Text, `""`)) {
			if osn(id) == chExt {
				return "ext"
			}
		}
	}
	// the call goes through a function of the repository: the parameter that carries the name is followed
	if c.idx != nil && argIdx >= 0 && call.Name() != "" {
		found, ext := c.flowsOut(cf, call, argIdx, depth, seen)
		if ext {
			return "ext"
		}
		if found && res == "" {
			res = "call"
		}
	}
	return res
}

// flowsOut follows the argument at argIdx into the repository functions the call may reach (by name): the
// parameter is looked for in the calls of the function's body, and those calls are judged the same way.
func (c *chanCtx) flowsOut(cf *chanFile, call lexis.Call, argIdx, depth int, seen map[string]bool) (found, ext bool) {
	fns := c.idx.FuncsNamed(call.Name())
	if len(fns) == 0 {
		return false, false
	}
	argName := ""
	if argIdx < len(call.Args) {
		argName = call.Args[argIdx].Name
	}
	for _, fn := range fns {
		ff := c.file(fn.File)
		if ff == nil {
			continue
		}
		params := fn.Params
		if len(params) > 0 && ff.selfs[params[0]] {
			params = params[1:]
		}
		p := ""
		if argName != "" {
			for _, q := range params {
				if q == argName {
					p = q
				}
			}
		} else if argIdx < len(params) {
			p = params[argIdx]
		}
		if p == "" {
			continue
		}
		found = true
		for xi, x := range ff.f.Calls {
			if x.Decl || !within(ff.f, x.Scope, fn.Scope) {
				continue
			}
			for ai, a := range x.Args {
				if !mentionsIdent(a.Text, p) {
					continue
				}
				if c.callEvidence(fn.File, xi, ai, depth+1, seen) == "ext" {
					return true, true
				}
			}
		}
		// a value stored on the receiver and sent later (`this.topic = topic`) is not followed: the claim stays unsure
	}
	return found, false
}

func mentionsIdent(text, id string) bool {
	for _, t := range identTokens(stringLitRe.ReplaceAllString(text, `""`)) {
		if t == id {
			return true
		}
	}
	return false
}

// implicitReceiver says the name is the receiver a method gets without declaring it: one of the family's self
// words, or the first parameter of the enclosing method of a type (Python's, Go's, Rust's).
func (c *chanCtx) implicitReceiver(cf *chanFile, scope int, name string) bool {
	if cf.selfs[name] {
		return true
	}
	for _, si := range ancestors(cf.f, scope) {
		s := cf.f.Scopes[si]
		if s.Kind == lexis.ScopeFunc && s.Name != "" {
			return len(s.Params) > 0 && s.Params[0] == name && typeScopeOf(cf.f, si) >= 0
		}
	}
	return false
}

// classExtendsExt says the type around a scope extends or implements something from outside the repository.
func (c *chanCtx) classExtendsExt(cf *chanFile, scope int) bool {
	ts := typeScopeOf(cf.f, scope)
	return ts >= 0 && c.headExt(cf, cf.f.Scopes[ts], 0, map[string]bool{})
}

// passes lists the calls that pass the name, with the position of the argument that does: a literal, or a
// constant bound to it.
func (cf *chanFile) passes(name string) [][2]int {
	var out [][2]int
	for ci, call := range cf.f.Calls {
		if call.Decl {
			continue
		}
		for ai, a := range call.Args {
			hit := false
			// the literals are in source order: only the ones inside the argument are looked at
			for k := sort.Search(len(cf.f.Strs), func(i int) bool { return cf.f.Strs[i].Off >= a.Off }); k < len(cf.f.Strs) && cf.f.Strs[k].Off < a.End; k++ {
				if si := cf.f.Strs[k]; si.End <= a.End && si.Value() == name {
					hit = true
					break
				}
			}
			if !hit {
				for _, id := range identTokens(stringLitRe.ReplaceAllString(a.Text, `""`)) {
					if v, ok := cf.consts[id]; ok && v == name {
						hit = true
						break
					}
				}
			}
			if hit {
				out = append(out, [2]int{ci, ai})
				break
			}
		}
	}
	return out
}

// ---- reachability ------------------------------------------------------------

// reached says a call stands where something runs it: top-level code, a free function, or a method of a type that
// is called (through any receiver), referenced, annotated, an entry point, or may override a supertype's. The
// answer is certain when a call names the method on a value constructed from its type, or the name is unique in
// the repository; it is unsure (and the claim stays) when only a call of the same name on an unknown receiver shows.
func (c *chanCtx) reached(cf *chanFile, scope int) (reached, sure bool) {
	fs := -1
	for _, s := range ancestors(cf.f, scope) {
		if cf.f.Scopes[s].Kind == lexis.ScopeFunc && cf.f.Scopes[s].Name != "" {
			fs = s
			break
		}
	}
	if fs < 0 {
		return true, true
	}
	sc := cf.f.Scopes[fs]
	// only methods of types are judged: a free function may be what the runtime or an importer starts
	if sc.Parent <= 0 || sc.Parent >= len(cf.f.Scopes) || cf.f.Scopes[sc.Parent].Kind != lexis.ScopeType {
		return true, true
	}
	if v := cf.reached[fs]; v != 0 {
		return v == 1, true
	}
	ok, sure := c.methodReached(cf, fs)
	if ok {
		cf.reached[fs] = 1
	} else {
		cf.reached[fs] = 2
	}
	return ok, sure
}

func (c *chanCtx) methodReached(cf *chanFile, fs int) (bool, bool) {
	sc := cf.f.Scopes[fs]
	typ := cf.f.Scopes[sc.Parent]
	if c.g.lex().RouteWord("entry_funcs", sc.Name) {
		return true, true
	}
	for _, a := range cf.f.Annots {
		if a.Target == fs {
			return true, true
		}
	}
	if len(c.supertypes(cf, typ)) > 0 {
		return true, true // it may override what a framework calls
	}
	files, mentions := c.mentioning(cf.path, sc.Name)
	anyCall := false
	for _, file := range files {
		of := c.file(file)
		if of == nil {
			continue
		}
		for _, x := range of.f.Calls {
			if x.Decl || x.Name() != sc.Name || (file == cf.path && x.Scope == fs) {
				continue
			}
			anyCall = true
			// a call on a value constructed from the type (any constructor syntax of the family)
			if len(x.Callee) >= 2 && c.boundToType(of, x.Callee[len(x.Callee)-2], typ.Name) {
				return true, true
			}
		}
	}
	decls := 0
	if c.idx != nil {
		decls = len(c.idx.FuncsNamed(sc.Name))
	}
	switch {
	case anyCall:
		return true, decls <= 1 // a unique name is reached by the call; a homonym may be another type's
	case mentions > decls:
		return true, false // referenced without a call (`::name`, a callback argument)
	}
	return false, true
}

// boundToType says a variable of a file is assigned a construction of the type, or declared with it.
func (c *chanCtx) boundToType(cf *chanFile, name, typ string) bool {
	for _, a := range cf.f.Assigns {
		if a.Name != name || a.Expr == "" {
			continue
		}
		if elems, called, construct := c.leadChain(cf, a.Expr); len(elems) > 0 && (called || construct) && elems[len(elems)-1] == typ {
			return true
		}
	}
	for _, id := range c.declaredTypes(cf, name) {
		if id == typ {
			return true
		}
	}
	return false
}

// mentioning lists the files that spell the name as a word (the file of the declaration included) and how often the
// repository spells it. The source is read as text first: only a file that mentions the name is lexed.
func (c *chanCtx) mentioning(self, name string) ([]string, int) {
	type hit struct {
		files []string
		n     int
	}
	if h, ok := c.mentions[name]; ok {
		return h.files, h.n
	}
	var h hit
	files := []string{self}
	if c.idx != nil {
		files = c.idx.Files
	}
	for _, file := range files {
		src, ok := c.g.readSourceForConfig(file)
		if !ok || !strings.Contains(src, name) {
			continue
		}
		n := 0
		for from := 0; ; {
			j := strings.Index(src[from:], name)
			if j < 0 {
				break
			}
			a, b := from+j, from+j+len(name)
			from = b
			if !(a > 0 && isWordByte(src[a-1])) && !(b < len(src) && isWordByte(src[b])) {
				n++
			}
		}
		if n > 0 {
			h.files = append(h.files, file)
			h.n += n
		}
	}
	c.mentions[name] = h
	return h.files, h.n
}

// ---- the verdict -------------------------------------------------------------

// channelPositive applies H2 to a claim of a code file: it returns the code that drops it, "" when it stays, and
// CodeChUnsure when it stays without evidence of an origin.
func (g *Graph) channelPositive(filePath, name string) (code, detail string) {
	fs := g.callSites(filePath)
	if fs == nil || fs.f == nil || !fs.f.Known() || !codeFamilies[fs.f.Family] {
		return "", ""
	}
	c := g.chanCtxOf()
	cf := c.file(filePath)
	if cf == nil {
		return "", ""
	}
	// an annotation or a decorator that names the channel is the code stating it
	for _, a := range cf.f.Annots {
		for _, x := range a.Args {
			if strings.Contains(x.Text, name) {
				return "", ""
			}
		}
	}
	calls := cf.passes(name)
	if len(calls) == 0 && cf.isIdentifierFragment(name) {
		return CodeChannelExpr, "the name is a fragment of an identifier, written nowhere as a literal"
	}
	if len(calls) == 0 {
		return "", "" // not judged here: nothing in the file passes the name to a call (a constant, a config key, a declaration)
	}
	sawRecv, sawCall, sawUnreached, sawUnsure := false, false, false, false
	for _, p := range calls {
		ev := c.callEvidence(filePath, p[0], p[1], 0, map[string]bool{})
		switch ev {
		case "recv":
			sawRecv = true
			continue
		case "call":
			sawCall = true
			continue
		}
		if _, un := c.g.domainConfig.reachHolder(filePath, cf.f.Calls[p[0]].Line, true); un {
			sawUnreached = true // the function or the type that holds the call is referenced by nothing (spec W10 D5)
		} else if ok, sure := c.reached(cf, cf.f.Calls[p[0]].Scope); !ok {
			sawUnreached = true
		} else if ev == "ext" {
			return "", ""
		} else {
			sawUnsure = true
			_ = sure
		}
	}
	switch {
	case sawUnsure:
		return CodeChUnsure, "the receiver of the call that passes the name has no origin the code shows: the claim stays"
	case sawUnreached:
		return CodeChUnreached, "the call that passes the name stands in a method nothing calls, annotates or overrides"
	case sawRecv:
		return CodeChRepoReceiver, "the name is passed to a value built from a repository type or a builtin and handed to no imported call"
	case sawCall:
		return CodeChNoSite, "the name is passed to a function of the repository that hands it to no call outside"
	}
	return CodeChNoSite, "the name is passed to no call on a value from outside the repository"
}

// isIdentifierFragment says the name is written nowhere as a string literal and occurs in the file only inside
// longer identifiers (`on_order_created` for `order_created`).
func (cf *chanFile) isIdentifierFragment(name string) bool {
	if len(name) < 4 {
		return false
	}
	for _, s := range cf.f.Strs {
		if strings.Contains(s.Value(), name) {
			return false
		}
	}
	src := cf.masked
	frag := false
	for i := 0; ; {
		j := strings.Index(src[i:], name)
		if j < 0 {
			break
		}
		a, b := i+j, i+j+len(name)
		inWord := a > 0 && isWordByte(src[a-1]) || b < len(src) && isWordByte(src[b])
		if !inWord {
			return false
		}
		frag = true
		i = b
	}
	return frag
}
