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
}

// declares answers, for one call, the declaring function it is (queryField, extendType, ...), when the call's
// receiver is bound to the framework.
func (b srvBindings) declares(c lexis.Call) (string, bool) {
	all := func(m map[string]string) bool { return len(m) > 0 }
	_ = all
	name := c.Name()
	known := b.cfg.Field[name] != "" || b.cfg.Fields[name] != "" || b.cfg.Type[name] != "" || b.cfg.Extend[name] != ""
	if !known || c.Chained {
		return "", false
	}
	switch len(c.Callee) {
	case 1:
		// a bare call: Nexus, the name imported from the package (possibly under another local name)
		if exp, ok := b.nexus[name]; ok {
			return exp, true
		}
	case 2:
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
var firstArgRe = regexp.MustCompile(`^(?:await\s+)?[A-Za-z_$][\w$.]*\s*\(\s*([A-Za-z_$][\w$]*)\s*[,)]`)

// srvBindings reads the bindings of a file; builders imported from repository files are followed through the
// import (relative specifiers by the file system, the rest by the code index) a few files deep.
func (g *Graph) srvBindings(file string, cfg lexicon.GraphQLServer) srvBindings {
	f := g.codeFile(file)
	return srvBindings{cfg: cfg, builders: g.builderNames(file, cfg, 0), nexus: nexusNames(f, cfg)}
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

// builderNames are the local names of a file that stand for a schema builder.
func (g *Graph) builderNames(file string, cfg lexicon.GraphQLServer, depth int) map[string]bool {
	if g.gqlIdx != nil {
		if got, ok := g.gqlIdx.builders[file]; ok {
			return got
		}
	}
	names := map[string]bool{}
	f := g.codeFile(file)
	if f == nil || depth > 4 {
		return names
	}
	if g.gqlIdx != nil {
		if g.gqlIdx.builders == nil {
			g.gqlIdx.builders = map[string]map[string]bool{}
		}
		g.gqlIdx.builders[file] = names // a cycle of imports sees the names found so far
	}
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
		exported := g.builderNames(target, cfg, depth+1)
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
			if m := firstArgRe.FindStringSubmatch(e); m != nil && names[m[1]] {
				derived = true // agentSurfaceBuilder(builder, 'flows')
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
// code index of the resolve; "" when it names no file of the repository.
func (g *Graph) importedFile(from, spec string) string {
	if spec == "" {
		return ""
	}
	if strings.HasPrefix(spec, ".") {
		base := path.Join(path.Dir(from), spec)
		for _, ext := range []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts", "/index.ts", "/index.tsx", "/index.js"} {
			cand := base + ext
			if src, ok := g.readSourceForConfig(cand); ok && src != "" && path.Ext(cand) != "" {
				return cand
			}
		}
		return ""
	}
	if g.domainConfig != nil && g.domainConfig.Code != nil {
		if r := g.domainConfig.Code.ResolveImport(from, spec); len(r) == 1 {
			return r[0]
		}
	}
	return ""
}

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
	return func(off int) bool {
		for _, s := range spans {
			if off >= s.a && off < s.z {
				return true
			}
		}
		return false
	}
}
