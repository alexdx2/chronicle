package graph

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// srvBindings says which receivers stand for a GraphQL schema framework in one file. A call named like a
// declaration (`search.queryField('sku', fn)`) declares a field only when its receiver is a schema builder
// (a Pothos `new SchemaBuilder(..)`, an import of one from a repository file, a variable made from one) or,
// for the bare Nexus calls, when the name is imported from nexus.
type srvBindings struct {
	cfg      lexicon.GraphQLServer
	builders map[string]bool   // local names that are schema builders
	nexus    map[string]string // local name imported from a nexus package -> the name it exports
	// unknown: a receiver of a declaring call comes from an import this resolve could not name (no import
	// index); whether it is a builder is not known, so what was derived for the file earlier stands.
	unknown bool
}

// declares answers, for one call, the declaring function it is (queryField, extendType, ...), when the call's
// receiver is bound to the framework.
func (b srvBindings) declares(c lexis.Call) (string, bool) {
	if c.Chained {
		return "", false
	}
	isDecl := func(n string) bool {
		return b.cfg.Field[n] != "" || b.cfg.Fields[n] != "" || b.cfg.Type[n] != "" || b.cfg.Extend[n] != ""
	}
	name := c.Name()
	switch len(c.Callee) {
	case 1:
		// a bare call: Nexus, the name imported from the package (possibly under another local name, which
		// is why the exported name, not the local one, is what the vocabulary is asked about)
		if exp, ok := b.nexus[name]; ok && isDecl(exp) {
			return exp, true
		}
	case 2:
		if !isDecl(name) {
			return "", false
		}
		if b.builders[c.Callee[0]] && b.cfg.Extend[name] == "" {
			return name, true
		}
		if _, ok := b.nexus[c.Callee[0]]; ok { // `import * as nexus from 'nexus'`: nexus.queryField(..)
			return name, true
		}
	}
	return "", false
}

var newExprRe = regexp.MustCompile(`^new\s+([A-Za-z_$][\w$]*)`)
var firstArgRe = regexp.MustCompile(`^(?:await\s+)?([A-Za-z_$][\w$]*)\s*\(\s*([A-Za-z_$][\w$]*)\s*[,)]`)

// srvBindings reads the bindings of a file; builders imported from repository files are followed through the
// import (relative specifiers by the file system, the rest by the code index) a few files deep.
func (g *Graph) srvBindings(file string, cfg lexicon.GraphQLServer) srvBindings {
	f := g.codeFile(file)
	res := g.builderNamesIn(file, cfg, 0, map[string]bool{})
	b := srvBindings{cfg: cfg, builders: res.names, nexus: nexusNames(f, cfg)}
	b.unknown = receiverIsUnknown(f, cfg, b, res.unk)
	return b
}

// receiverIsUnknown says a receiver of a declaring call (`x.queryField(..)`) that is no builder is, or is made
// from, a name nothing could say a builder of: an import no index could answer, a file the index names but
// that cannot be read, or a wrapper behind one of them (res.unk). An answer of "no file" from an index that is
// there (a package, a deleted file) is an answer; the lack of an index is not.
func receiverIsUnknown(f *lexis.File, cfg lexicon.GraphQLServer, b srvBindings, unk map[string]bool) bool {
	if f == nil || len(unk) == 0 {
		return false
	}
	isDecl := func(n string) bool {
		return cfg.Field[n] != "" || cfg.Fields[n] != "" || cfg.Type[n] != "" || cfg.Extend[n] != ""
	}
	for _, c := range f.Calls {
		if c.Decl || c.Chained || len(c.Callee) != 2 || !isDecl(c.Name()) || b.builders[c.Callee[0]] {
			continue
		}
		if unk[c.Callee[0]] {
			return true
		}
	}
	return false
}

func nexusNames(f *lexis.File, cfg lexicon.GraphQLServer) map[string]string {
	out := map[string]string{}
	if f == nil {
		return out
	}
	for _, imp := range f.Imports {
		if !containsStr(cfg.NexusPackages, imp.Path) {
			continue
		}
		for i, local := range imp.Bound {
			out[local] = exportedName(imp, i, local)
		}
	}
	return out
}

// builderAnswer is what is known of the builder names of one file: the names that are builders, the names
// nothing could say either way (unk), whether the lookup was cut short or met a file still being read
// (complete is false: such an answer is never kept), and height, the number of further files the chain below
// it was followed through. A kept answer is valid only where the chain below it fits the depth limit again.
type builderAnswer struct {
	names    map[string]bool
	unk      map[string]bool
	complete bool
	height   int
}

// maxBuilderDepth is how many files deep a builder import chain is followed.
const maxBuilderDepth = 4

// builderNames are the local names of a file that stand for a schema builder. The import chain is followed a
// few files deep. An answer is kept (for the resolve) only when it is complete: a lookup cut at the depth limit,
// or one that met a file still being read (a cycle of imports), is partial, and a partial answer left behind
// would be the answer of that file for whoever imports it directly.
func (g *Graph) builderNames(file string, cfg lexicon.GraphQLServer, depth int) map[string]bool {
	return g.builderNamesIn(file, cfg, depth, map[string]bool{}).names
}

func (g *Graph) builderNamesIn(file string, cfg lexicon.GraphQLServer, depth int, onStack map[string]bool) builderAnswer {
	if g.gqlIdx != nil {
		// a kept answer holds only where its chain fits below this depth: the answer must not depend on
		// which lookup came first
		if got, ok := g.gqlIdx.builders[file]; ok && depth+got.height <= maxBuilderDepth {
			return got
		}
	}
	res := builderAnswer{names: map[string]bool{}, unk: map[string]bool{}, complete: true}
	f := g.codeFile(file)
	if f == nil {
		return res
	}
	if depth > maxBuilderDepth || onStack[file] {
		res.complete = false
		return res
	}
	onStack[file] = true
	defer delete(onStack, file)
	names, unk := res.names, res.unk
	ctors := map[string]bool{}
	for _, imp := range f.Imports {
		if containsStr(cfg.BuilderPackages, imp.Path) {
			for _, l := range imp.Bound {
				ctors[l] = true
			}
		}
	}
	for _, a := range f.Assigns {
		if a.Kind != "decl" && a.Kind != "assign" || a.Recv != "" {
			continue
		}
		if m := newExprRe.FindStringSubmatch(strings.TrimSpace(a.Expr)); m != nil && ctors[m[1]] {
			names[a.Name] = true
		}
	}
	for _, imp := range f.Imports {
		if containsStr(cfg.BuilderPackages, imp.Path) || containsStr(cfg.NexusPackages, imp.Path) {
			continue
		}
		target, unknown := g.resolveImportedFile(file, imp.Path)
		if unknown {
			for _, l := range imp.Bound {
				unk[l] = true
			}
			continue
		}
		if target == "" || target == file {
			continue
		}
		if g.codeFile(target) == nil {
			// the index names the file and it cannot be read: nothing is known of what it exports
			for _, l := range imp.Bound {
				unk[l] = true
			}
			continue
		}
		sub := g.builderNamesIn(target, cfg, depth+1, onStack)
		res.complete = res.complete && sub.complete
		if sub.height+1 > res.height {
			res.height = sub.height + 1
		}
		for i, l := range imp.Bound {
			exp := exportedName(imp, i, l)
			if sub.names[exp] {
				names[l] = true
			} else if sub.unk[exp] {
				unk[l] = true
			}
		}
	}
	for round := 0; round < 4; round++ {
		grew := false
		for _, a := range f.Assigns {
			if a.Kind != "decl" || a.Recv != "" || names[a.Name] {
				continue
			}
			e := strings.TrimSpace(a.Expr)
			derived, maybe := false, false
			if m := firstArgRe.FindStringSubmatch(e); m != nil && (names[m[2]] || unk[m[2]]) {
				keeps, unknown := g.wrapperKeepsBuilder(file, f, m[1])
				derived = keeps && names[m[2]]
				maybe = unk[m[2]] || unknown && names[m[2]]
			} else if root, _, _ := strings.Cut(e, "."); srvFieldNameRe.MatchString(strings.TrimSpace(root)) {
				root = strings.TrimSpace(root)
				derived, maybe = names[root], unk[root]
			}
			switch {
			case derived:
				names[a.Name], grew = true, true
			case maybe && !unk[a.Name]:
				unk[a.Name], grew = true, true
			}
		}
		if !grew {
			break
		}
	}
	if res.complete && g.gqlIdx != nil {
		if g.gqlIdx.builders == nil {
			g.gqlIdx.builders = map[string]builderAnswer{}
		}
		g.gqlIdx.builders[file] = res
	}
	return res
}

// wrapperKeepsBuilder says a call `wrap(builder, ..)` gives the builder back: the function it names is read
// (declared in the file, or imported from a repository file) and what it returns is its first parameter, a
// proxy of it, or a value of the parameter's own type. A function that only receives the builder
// (`makeSearchIndex(builder)`) returns something else and binds nothing. A function that is declared outside
// the repository (a package the scan does not read) cannot be read: the call stays a wrapper, as it reads.
// unknown: the function comes from an import nothing could name (no index for a repository alias), or from a
// file the index names and that cannot be read; a repository alias that names no file is a file that is gone.
func (g *Graph) wrapperKeepsBuilder(file string, f *lexis.File, callee string) (keeps, unknown bool) {
	src, name := liveText(f), callee
	if !strings.Contains(src, "function "+callee) && !declRe(callee).MatchString(src) {
		var imp *lexis.Import
		idx := 0
		for k := range f.Imports {
			for i, l := range f.Imports[k].Bound {
				if l == callee {
					imp, idx = &f.Imports[k], i
				}
			}
		}
		if imp == nil {
			return false, false
		}
		target, unk := g.resolveImportedFile(file, imp.Path)
		if target == "" {
			switch {
			case strings.HasPrefix(imp.Path, "@") && !g.isRepoAlias(file, imp.Path):
				return true, false // a scoped package (`@scope/name`) is never a path from a root: it is not read, the call stays a wrapper
			case unk:
				return false, true // no index, several files, or a file the commit has and cannot be read
			case strings.HasPrefix(imp.Path, "."):
				return false, false // a relative path no file bears: the wrapper is gone
			case g.isRepoAlias(file, imp.Path):
				return false, false // a repository alias the index names no file for: the file is gone
			}
			// a bare specifier no file answers to: a package or a path from a root of the repository; which
			// it is cannot be told, so what stood stands and nothing new is bound
			return false, true
		}
		tf := g.codeFile(target)
		if tf == nil {
			return false, true
		}
		src, name = liveText(tf), exportedName(*imp, idx, callee)
	}
	return returnsFirstParam(src, name), false
}

// isRepoAlias says a specifier starts with an alias prefix of the lexicon's import rules for the importing
// file: it names a file of the repository by an alias, never a package.
func (g *Graph) isRepoAlias(from, spec string) bool {
	rule, _, ok := lexicon.Default().ImportRuleOf(from)
	if !ok {
		return false
	}
	for _, p := range rule.AliasPrefixes {
		if strings.HasPrefix(spec, p) {
			return true
		}
	}
	return false
}

func declRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`\b(?:const|let|var)\s+` + regexp.QuoteMeta(name) + `\b\s*(?::[^=]+)?=`)
}

// returnsFirstParam finds the function `name` in the text and says its result is its first parameter: a
// `return <param>` (or a proxy of it) that belongs to the function itself, an expression body that is the
// parameter, or a result typed as the parameter is. Functions nested in its body have returns of their own.
func returnsFirstParam(src, name string) bool {
	q := regexp.QuoteMeta(name)
	// function name(..)   |   const name = [async] [function] (..)   |   const name = [async] param =>
	loc := regexp.MustCompile(`\bfunction\s*\*?\s*` + q + `\b\s*(?:<[^>(]*>)?\s*\(|\b(?:const|let|var)\s+` + q + `\b\s*(?::[^=]+)?=\s*(?:async\s*)?(?:function\s*[\w$]*\s*)?(?:<[^>(]*>)?\s*\(|\b(?:const|let|var)\s+` + q + `\b\s*(?::[^=]+)?=\s*(?:async\s+)?([A-Za-z_$][\w$]*)\s*=>`).FindStringSubmatchIndex(src)
	if loc == nil {
		return false
	}
	var pname, ptype, rest, ret string
	if loc[2] >= 0 { // `param =>`
		pname = src[loc[2]:loc[3]]
		rest = src[loc[1]:]
	} else {
		open := loc[1] - 1
		close := bracketEnd(src, open, '(', ')')
		if close < 0 {
			return false
		}
		params := splitParams(src[open+1 : close])
		if len(params) == 0 {
			return false
		}
		pname = params[0]
		if i := strings.IndexAny(pname, ":="); i >= 0 {
			if pname[i] == ':' {
				ptype = strings.TrimSpace(strings.SplitN(pname[i+1:], "=", 2)[0])
			}
			pname = pname[:i]
		}
		rest = src[close+1:]
		trim := strings.TrimLeft(rest, " \t\r\n")
		if strings.HasPrefix(trim, ":") {
			end := strings.IndexAny(trim, "{=")
			if end < 0 {
				return false
			}
			ret = strings.TrimSpace(trim[1:end])
			rest = trim[end:]
			if strings.HasPrefix(rest, "=") && !strings.HasPrefix(rest, "=>") {
				return false
			}
		}
	}
	pname = strings.TrimSuffix(strings.TrimSpace(pname), "?")
	if pname == "" {
		return false
	}
	if ret != "" && ptype != "" && ret == ptype {
		return true
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	rest = strings.TrimPrefix(rest, "=>")
	rest = strings.TrimLeft(rest, " \t\r\n")
	own := regexp.MustCompile(`^(?:await\s+)?(?:new\s+Proxy\s*\(\s*)?` + regexp.QuoteMeta(pname) + `(?:[^\w$]|$)`)
	isOwn := func(expr string) bool { return own.MatchString(unwrapParens(strings.TrimSpace(expr))) }
	if strings.HasPrefix(rest, "{") {
		end := bracketEnd(rest, 0, '{', '}')
		if end < 0 {
			end = len(rest)
		}
		// the returns of the body itself: each runs to the end of its own expression
		body := blankNestedFunctions(rest[1:end])
		for _, end := range returnStatementEnds(body) {
			expr := body[end:]
			if isOwn(expr[:exprEnd(expr)]) {
				return true
			}
		}
		return false
	}
	return isOwn(rest[:exprEnd(rest)])
}

// returnStatementEnds lists, for each `return` statement of a body (live text), the offset just after the
// keyword. It reads lexer tokens: a `return` that follows `.` or `?.` is a property name (`it.return(x)`),
// not a statement.
func returnStatementEnds(body string) []int {
	toks := lexis.ScanLex("body.ts", []byte(body), nil).Toks
	var out []int
	for i, t := range toks {
		if t.Kind != lexis.Ident || t.Text != "return" {
			continue
		}
		if i > 0 && (toks[i-1].Kind == lexis.Punct && toks[i-1].Text == "." || toks[i-1].Kind == lexis.Op && toks[i-1].Text == "?.") {
			continue
		}
		out = append(out, t.End)
	}
	return out
}

// exprEnd is the offset where the expression that starts at the beginning of s ends: at a `,` or `;` or a line
// break outside every bracket, or at the bracket that closes what the expression sits in. s is live text
// (strings and comments blanked), so a bracket is always code.
func exprEnd(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return i
			}
			depth--
		case '<':
			// the type arguments of a call (`pass<A, B>(x)`) are no list of their own
			if e := typeArgsEnd(s, i); e > 0 {
				i = e
			}
		case ',', ';', '\n':
			if depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

// typeArgsEnd is the offset of the `>` that closes the type arguments opened by the `<` at i, or 0 when the
// `<` is no such opening: it must follow an identifier (blanks allowed), and its angle brackets must balance
// before a `;` or a closing bracket of the enclosing code, across blanks, line breaks, nested brackets and
// `=>`, and the closing `>` must be followed by the `(` of the call it types. Where that cannot be told the
// span goes on to the end of the argument, never short of it.
func typeArgsEnd(s string, i int) int {
	if i+1 < len(s) && (s[i+1] == '=' || s[i+1] == '<') {
		return 0
	}
	p := i
	for p > 0 && (s[p-1] == ' ' || s[p-1] == '\t') {
		p--
	}
	if p == 0 || !isIdentChar(s[p-1]) {
		return 0
	}
	angle, nest := 0, 0
	for k := i; k < len(s); k++ {
		switch s[k] {
		case '<':
			angle++
		case '>':
			if k > 0 && s[k-1] == '=' {
				continue // the arrow of a function type
			}
			angle--
			if angle == 0 {
				if rest := strings.TrimLeft(s[k+1:], " \t\r\n"); strings.HasPrefix(rest, "(") {
					return k
				}
				return 0
			}
		case '(', '[', '{':
			nest++
		case ')', ']', '}':
			nest--
			if nest < 0 {
				return 0
			}
		case ';':
			return 0
		}
	}
	return 0
}

// unwrapParens removes the parentheses that wrap the whole of an expression: `((builder))` is `builder`.
func unwrapParens(e string) string {
	for strings.HasPrefix(e, "(") {
		if bracketEnd(e, 0, '(', ')') != len(e)-1 {
			break
		}
		e = strings.TrimSpace(e[1 : len(e)-1])
	}
	return e
}

// blankNestedFunctions blanks the bodies of the functions declared inside a body (declarations, arrows, methods
// of an object literal), so what is left holds only the returns of the function itself. Heads are read with
// balanced parentheses, so a default value that calls (`init(x = fn()) {`) does not hide a method.
func blankNestedFunctions(body string) string {
	b := []byte(body)
	blankBody := func(at int) {
		rest := body[at:]
		start := len(body) - len(strings.TrimLeft(rest, " \t\r\n"))
		end := len(body)
		if start < len(body) && body[start] == '{' {
			if e := bracketEnd(body[start:], 0, '{', '}'); e >= 0 {
				end = start + e + 1
			}
		} else if start < len(body) {
			end = start + exprEnd(body[start:])
		}
		for k := start; k < end && k < len(b); k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
	}
	// `x => ..`, `async x => ..`
	for _, loc := range blankFnRe.FindAllStringIndex(body, -1) {
		blankBody(loc[1])
	}
	// a parenthesised head: `function f(..) {`, `(..) =>`, a method `name(..) {`
	for p := 0; p < len(body); p++ {
		if body[p] != '(' {
			continue
		}
		cl := bracketEnd(body, p, '(', ')')
		if cl < 0 {
			continue
		}
		after := strings.TrimLeft(body[cl+1:], " \t\r\n")
		at := len(body) - len(after)
		if strings.HasPrefix(after, ":") { // a return type
			if i := strings.IndexAny(after[1:], "{=;()"); i >= 0 {
				at += 1 + i
				after = body[at:]
			}
		}
		if strings.HasPrefix(after, "=>") {
			blankBody(at + 2)
			continue
		}
		if !strings.HasPrefix(after, "{") {
			continue
		}
		word, wordStart := identBefore(body, genericsStart(body, p))
		if word == "" {
			continue
		}
		if word == "function" {
			blankBody(at)
			continue
		}
		if controlKeywords[word] && (word != "await" || wordBefore(body, wordStart) == "for") {
			continue // `if (x) {`, `while (y) {`: control flow, its returns are the function's
		}
		blankBody(at) // the method of an object literal or class
	}
	return string(b)
}

// genericsStart is p, or, when the head has generic parameters before its `(` (`helper<T>(x)`), the offset of
// the `<` that opens them: `<` and `>` are balanced across blanks, nested brackets and `=>`.
func genericsStart(s string, p int) int {
	e := p
	for e > 0 && (s[e-1] == ' ' || s[e-1] == '\t' || s[e-1] == '\r' || s[e-1] == '\n') {
		e--
	}
	if e == 0 || s[e-1] != '>' || e >= 2 && s[e-2] == '=' {
		return p
	}
	depth := 0
	for k := e - 1; k >= 0; k-- {
		switch s[k] {
		case '>':
			if k > 0 && s[k-1] == '=' {
				continue
			}
			depth++
		case '<':
			depth--
			if depth == 0 {
				return k
			}
		case ';', '{', '}':
			return p
		}
	}
	return p
}

// identBefore is the identifier that ends right before offset p (blanks allowed between), with its start.
func identBefore(s string, p int) (string, int) {
	e := p
	for e > 0 && (s[e-1] == ' ' || s[e-1] == '\t' || s[e-1] == '\r' || s[e-1] == '\n') {
		e--
	}
	st := e
	for st > 0 && isIdentChar(s[st-1]) {
		st--
	}
	if st == e || s[st] >= '0' && s[st] <= '9' {
		return "", st
	}
	return s[st:e], st
}

func wordBefore(s string, p int) string {
	w, _ := identBefore(s, p)
	return w
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// controlKeywords head a parenthesised condition whose block is not a function. `await` is control flow only
// in `for await (..) {`; an object method may be called `await`.
var controlKeywords = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "catch": true, "with": true, "await": true}

// blankFnRe: the single-parameter arrow, `param =>` and `async param =>`.
var blankFnRe = regexp.MustCompile(`(?:^|[^\w$.])[A-Za-z_$][\w$]*\s*=>`)

// bracketEnd returns the offset of the bracket closing the one at open, -1 when there is none.
func bracketEnd(s string, open int, o, c byte) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case o:
			depth++
		case c:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitParams splits a parameter list at its top-level commas.
func splitParams(s string) []string {
	var out []string
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{', '<':
			depth++
		case ')', ']', '}', '>':
			if s[i] == '>' && i > 0 && s[i-1] == '=' {
				continue
			}
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[from:i]))
				from = i + 1
			}
		}
	}
	if t := strings.TrimSpace(s[from:]); t != "" {
		out = append(out, t)
	}
	return out
}

// exportedName is the name a module exports for the i-th local an import binds: As states it, else the
// Names row beside Bound (`import { builder as base }`: Bound base, Names builder).
func exportedName(imp lexis.Import, i int, local string) string {
	if as, ok := imp.As[local]; ok {
		return as
	}
	if len(imp.Names) == len(imp.Bound) {
		return imp.Names[i]
	}
	return local
}

// importedFile is the repository file a specifier names: a relative one by the file system, any other by the
// import index of the resolve; "" when it names no file of the repository.
func (g *Graph) importedFile(from, spec string) string {
	f, _ := g.resolveImportedFile(from, spec)
	return f
}

// resolveImportedFile is importedFile that also says whether the answer is unknown: a specifier that is no
// relative path, with no import index to ask (or one that names several files). "No file" from an index that
// is there is an answer, and so is a relative path no file of the tree bears.
func (g *Graph) resolveImportedFile(from, spec string) (file string, unknown bool) {
	if spec == "" {
		return "", false
	}
	if strings.HasPrefix(spec, ".") {
		base := path.Join(path.Dir(from), spec)
		for _, ext := range []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts", "/index.ts", "/index.tsx", "/index.js"} {
			cand := base + ext
			if src, ok := g.readSourceForConfig(cand); ok && src != "" && path.Ext(cand) != "" {
				return cand, false
			} else if !ok && path.Ext(cand) != "" && g.inCommit(cand) {
				// the commit has the file and it cannot be read: nothing is known of what it exports
				return "", true
			}
		}
		return "", false
	}
	idx := g.importIndexOf()
	if idx == nil {
		return "", true
	}
	switch r := idx.ResolveImport(from, spec); len(r) {
	case 0:
		return "", false
	case 1:
		return r[0], false
	}
	return "", true
}

// inCommit says the commit being scanned holds the file (only a structural run knows its commit's tree).
func (g *Graph) inCommit(file string) bool {
	if g.commitBlobs == nil {
		return false
	}
	_, ok := g.commitBlobs(file)
	return ok
}

// importIndexOf is the index imports are resolved by: the config table's, else the one the structural phase
// built from the commit's file list.
func (g *Graph) importIndexOf() *CodeIndex {
	if g.domainConfig != nil && g.domainConfig.Code != nil {
		return g.domainConfig.Code
	}
	return g.importIndex
}

// rootBodyStart is the offset in the text of an option value (`definition(t) {..}`, `fields: (t) => ({..})`,
// `definition: function (t) {..}`) where the callback's body begins: after its parameter list and arrow.
func rootBodyStart(v string) int {
	p := strings.IndexByte(v, '(')
	arrow := strings.Index(v, "=>")
	if p < 0 || arrow >= 0 && arrow < p { // `key: t => ...`
		if arrow >= 0 {
			return arrow + 2
		}
		return 0
	}
	close := bracketEnd(v, p, '(', ')')
	if close < 0 {
		return len(v)
	}
	at := close + 1
	if a := strings.Index(v[at:], "=>"); a >= 0 && strings.TrimSpace(v[at:at+a]) == "" {
		at += a + 2
	}
	return at
}

// nestedFnRe finds a function head: `function name(params) {`, `(params) =>`, `param =>`, with an optional
// return type; its body starts where the match ends.
var nestedFnRe = regexp.MustCompile(`\bfunction\s*\*?\s*[\w$]*\s*(?:<[^>(]*>)?\s*\(([^()]*)\)\s*(?::[^{=;]*)?|\(([^()]*)\)\s*(?::[^{=;()]*)?=>|(?:^|[^\w$.])([A-Za-z_$][\w$]*)\s*=>`)

// shadowRegions answers whether an offset lies inside a nested function that binds the parameter name again
// (`rows.forEach((t) => { t.field('x') })`): its `t` is not the root callback's.
func shadowRegions(f *lexis.File, lo, hi int, param string) func(int) bool {
	type span struct{ a, z int }
	var spans []span
	for _, c := range f.Calls {
		if c.Off < lo || c.Off >= hi {
			continue
		}
		for _, a := range c.Args {
			if !a.Fn {
				continue
			}
			for _, p := range a.FnParams {
				if p == param {
					spans = append(spans, span{a.BodyOff, a.BodyEnd})
				}
			}
		}
	}
	// a function declared or bound inside the callback is not a call argument; its parameters shadow too. The
	// callback's own head (`definition(t) {`, `fields: (t) =>`) ends where its body starts: only what comes after
	// is nested, and a nested function's extent comes from its own brackets, wherever it ends.
	if src := liveText(f); lo >= 0 && hi <= len(src) && lo <= hi {
		from := rootBodyStart(src[lo:hi])
		for _, loc := range nestedFnRe.FindAllStringSubmatchIndex(src[lo+from:hi], -1) {
			params, headEnd := "", lo+from+loc[1]
			switch {
			case loc[2] >= 0:
				params = src[lo+from+loc[2] : lo+from+loc[3]]
			case loc[4] >= 0:
				params = src[lo+from+loc[4] : lo+from+loc[5]]
			default:
				params = src[lo+from+loc[6] : lo+from+loc[7]]
			}
			found := false
			for _, p := range splitParams(params) {
				n := p
				if i := strings.IndexAny(n, ":=?"); i >= 0 {
					n = n[:i]
				}
				if strings.TrimSpace(n) == param {
					found = true
				}
			}
			if !found {
				continue
			}
			rest := strings.TrimLeft(src[headEnd:hi], " \t\r\n")
			start := hi - len(rest)
			end := len(rest)
			if strings.HasPrefix(rest, "{") {
				if e := bracketEnd(rest, 0, '{', '}'); e >= 0 {
					end = e + 1
				}
			} else {
				end = exprEnd(rest) // an expression body stops at its own argument, not at the end of the line
			}
			spans = append(spans, span{start, start + end})
		}
	}
	return func(off int) bool {
		for _, s := range spans {
			if off >= s.a && off < s.z {
				return true
			}
		}
		return false
	}
}
