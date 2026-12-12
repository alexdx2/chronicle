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
	b := srvBindings{cfg: cfg, builders: g.builderNames(file, cfg, 0), nexus: nexusNames(f, cfg)}
	b.unknown = g.receiverFromUnknownImport(file, f, cfg, b)
	return b
}

// receiverFromUnknownImport says a receiver of a declaring call (`x.queryField(..)`) that is no builder is, or
// is made from, a name an import binds whose specifier no index could answer. An answer of "no file" from an
// index that is there (a package, a deleted file) is an answer; the lack of an index is not.
func (g *Graph) receiverFromUnknownImport(file string, f *lexis.File, cfg lexicon.GraphQLServer, b srvBindings) bool {
	if f == nil {
		return false
	}
	isDecl := func(n string) bool {
		return cfg.Field[n] != "" || cfg.Fields[n] != "" || cfg.Type[n] != "" || cfg.Extend[n] != ""
	}
	unknownImport := map[string]bool{}
	for _, imp := range f.Imports {
		if containsStr(cfg.BuilderPackages, imp.Path) || containsStr(cfg.NexusPackages, imp.Path) {
			continue
		}
		if _, unknown := g.resolveImportedFile(file, imp.Path); unknown {
			for _, l := range imp.Bound {
				unknownImport[l] = true
			}
		}
	}
	if len(unknownImport) == 0 {
		return false
	}
	exprs := map[string]string{}
	for _, a := range f.Assigns {
		if a.Kind == "decl" && a.Recv == "" {
			exprs[a.Name] = strings.TrimSpace(a.Expr)
		}
	}
	var from func(name string, depth int) bool
	from = func(name string, depth int) bool {
		if unknownImport[name] {
			return true
		}
		e, ok := exprs[name]
		if !ok || depth > 4 {
			return false
		}
		if m := firstArgRe.FindStringSubmatch(e); m != nil && from(m[2], depth+1) {
			return true
		}
		root, _, _ := strings.Cut(e, ".")
		root = strings.TrimSpace(root)
		return srvFieldNameRe.MatchString(root) && root != name && from(root, depth+1)
	}
	for _, c := range f.Calls {
		if c.Decl || c.Chained || len(c.Callee) != 2 || !isDecl(c.Name()) || b.builders[c.Callee[0]] {
			continue
		}
		if from(c.Callee[0], 0) {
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

// builderNames are the local names of a file that stand for a schema builder. Only the answer for a file asked
// directly is kept: what a nested lookup finds can be cut short (the import chain is followed a few files
// deep, a cycle sees what was found so far), and a cut answer kept would stay the answer of that file.
func (g *Graph) builderNames(file string, cfg lexicon.GraphQLServer, depth int) map[string]bool {
	if g.gqlIdx != nil {
		if got, ok := g.gqlIdx.builders[file]; ok {
			return got
		}
	}
	cut := false
	names := g.builderNamesIn(file, cfg, 0, map[string]map[string]bool{}, &cut)
	if g.gqlIdx != nil && !cut {
		if g.gqlIdx.builders == nil {
			g.gqlIdx.builders = map[string]map[string]bool{}
		}
		g.gqlIdx.builders[file] = names
	}
	return names
}

func (g *Graph) builderNamesIn(file string, cfg lexicon.GraphQLServer, depth int, visiting map[string]map[string]bool, cut *bool) map[string]bool {
	if got, ok := visiting[file]; ok {
		return got // a cycle of imports sees the names found so far
	}
	names := map[string]bool{}
	f := g.codeFile(file)
	if f == nil {
		return names
	}
	if depth > 4 {
		*cut = true
		return names
	}
	visiting[file] = names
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
		target := g.importedFile(file, imp.Path)
		if target == "" || target == file {
			continue
		}
		exported := g.builderNamesIn(target, cfg, depth+1, visiting, cut)
		if len(exported) == 0 {
			continue
		}
		for i, l := range imp.Bound {
			if exported[exportedName(imp, i, l)] {
				names[l] = true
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
			derived := false
			if m := firstArgRe.FindStringSubmatch(e); m != nil && names[m[2]] {
				derived = g.wrapperKeepsBuilder(file, f, m[1])
			} else if root, _, _ := strings.Cut(e, "."); names[strings.TrimSpace(root)] && srvFieldNameRe.MatchString(strings.TrimSpace(root)) {
				derived = true // const b = builder  /  builder.withScope(..)
			}
			if derived {
				names[a.Name], grew = true, true
			}
		}
		if !grew {
			break
		}
	}
	return names
}

// wrapperKeepsBuilder says a call `wrap(builder, ..)` gives the builder back: the function it names is read
// (declared in the file, or imported from a repository file) and what it returns is its first parameter, a
// proxy of it, or a value of the parameter's own type. A function that only receives the builder
// (`makeSearchIndex(builder)`) returns something else and binds nothing. A function that is declared outside
// the repository (a package the scan does not read) cannot be read: the call stays a wrapper, as it reads.
func (g *Graph) wrapperKeepsBuilder(file string, f *lexis.File, callee string) bool {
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
			return false
		}
		target := g.importedFile(file, imp.Path)
		if target == "" {
			return !strings.HasPrefix(imp.Path, ".") && g.packageSpecifierIsExternal(file, imp.Path)
		}
		tf := g.codeFile(target)
		if tf == nil {
			return false
		}
		src, name = liveText(tf), exportedName(*imp, idx, callee)
	}
	return returnsFirstParam(src, name)
}

// packageSpecifierIsExternal says a non-relative specifier names no file of the repository.
func (g *Graph) packageSpecifierIsExternal(from, spec string) bool {
	return g.importedFile(from, spec) == ""
}

func declRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`\b(?:const|let|var)\s+` + regexp.QuoteMeta(name) + `\b\s*(?::[^=]+)?=`)
}

// returnsFirstParam finds the function `name` in the text and says its result is its first parameter.
func returnsFirstParam(src, name string) bool {
	q := regexp.QuoteMeta(name)
	loc := regexp.MustCompile(`(?:\bfunction\s*\*?\s*` + q + `\b\s*(?:<[^>(]*>)?\s*\(|\b(?:const|let|var)\s+` + q + `\b\s*(?::[^=]+)?=\s*(?:async\s*)?(?:function\s*[\w$]*\s*)?(?:<[^>(]*>)?\s*\()`).FindStringIndex(src)
	if loc == nil {
		return false
	}
	open := loc[1] - 1
	close := bracketEnd(src, open, '(', ')')
	if close < 0 {
		return false
	}
	params := splitParams(src[open+1 : close])
	if len(params) == 0 {
		return false
	}
	pname, ptype := params[0], ""
	if i := strings.IndexAny(pname, ":="); i >= 0 {
		if pname[i] == ':' {
			ptype = strings.TrimSpace(strings.SplitN(pname[i+1:], "=", 2)[0])
		}
		pname = pname[:i]
	}
	pname = strings.TrimSuffix(strings.TrimSpace(pname), "?")
	if pname == "" {
		return false
	}
	rest := src[close+1:]
	ret := ""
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
	if ret != "" && ptype != "" && ret == ptype {
		return true
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	rest = strings.TrimPrefix(rest, "=>")
	rest = strings.TrimLeft(rest, " \t\r\n")
	p := regexp.QuoteMeta(pname)
	own := `(?:await\s+)?(?:new\s+Proxy\s*\(\s*)?` + p + `(?:[^\w$]|$)`
	if strings.HasPrefix(rest, "{") {
		end := bracketEnd(rest, 0, '{', '}')
		if end < 0 {
			end = len(rest)
		}
		return regexp.MustCompile(`\breturn\s+` + own).MatchString(rest[:end])
	}
	return regexp.MustCompile(`^` + own).MatchString(rest)
}

// matchClose returns the offset of the bracket closing the one at open, -1 when there is none.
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

// splitTop splits a parameter list at its top-level commas.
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

// importIndexOf is the index imports are resolved by: the config table's, else the one the structural phase
// built from the commit's file list.
func (g *Graph) importIndexOf() *CodeIndex {
	if g.domainConfig != nil && g.domainConfig.Code != nil {
		return g.domainConfig.Code
	}
	return g.importIndex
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
	// a function declared or bound inside the callback is not a call argument; its parameters shadow too
	if src := liveText(f); lo >= 0 && hi <= len(src) && lo <= hi {
		for _, loc := range nestedFnRe.FindAllStringSubmatchIndex(src[lo:hi], -1) {
			params := ""
			var bodyFrom int
			switch {
			case loc[2] >= 0: // function (params)
				params = src[lo+loc[2] : lo+loc[3]]
				bodyFrom = lo + loc[1]
			case loc[4] >= 0: // (params) =>
				params = src[lo+loc[4] : lo+loc[5]]
				bodyFrom = lo + loc[1]
			default: // param =>
				params = src[lo+loc[6] : lo+loc[7]]
				bodyFrom = lo + loc[1]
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
			rest := strings.TrimLeft(src[bodyFrom:hi], " \t\r\n")
			start := hi - len(rest)
			end := len(rest)
			if strings.HasPrefix(rest, "{") {
				if e := bracketEnd(rest, 0, '{', '}'); e >= 0 {
					end = e + 1
				}
			} else if e := strings.IndexAny(rest, ";\n"); e >= 0 {
				end = e
			}
			if start+end >= hi-1 {
				continue // the callback itself, not a function inside it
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
