package graph

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// SDK integrations: a file that imports a vendor's client package and uses what it imported calls the
// vendor's API host. The call is an http_call fact with the literal https address of the host, so the
// resolver mints the host the way it does for any literal address. Packages and hosts are rows of
// calls.sdk_hosts in the lexicon.

var sdkTypeImportRe = regexp.MustCompile(`^import\s+type\s`)

// sdkHostsOf returns the hosts of the package a specifier names (the longest key that equals it or is
// the head of its path).
func sdkHostsOf(hosts map[string][]string, spec string) []string {
	best := ""
	for k := range hosts {
		if (spec == k || strings.HasPrefix(spec, k+"/")) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return nil
	}
	return hosts[best]
}

type sdkBinding struct {
	name string
	spec string
}

// sdkBindings reads the names a file binds from the SDK packages, from the lexer's view of its imports
// (comments and strings hold none): default, namespace and named imports, and `require`. A type-only
// import (`import type`) binds nothing a call can use.
func sdkBindings(f *lexis.File, hosts map[string][]string) []sdkBinding {
	var out []sdkBinding
	for _, imp := range f.Imports {
		if sdkHostsOf(hosts, imp.Path) == nil {
			continue
		}
		if imp.Off >= 0 && imp.Off < len(f.Src) && sdkTypeImportRe.Match(f.Src[imp.Off:minInt(len(f.Src), imp.Off+16)]) {
			continue
		}
		for _, n := range imp.Bound {
			out = append(out, sdkBinding{n, imp.Path})
		}
	}
	return out
}

// sdkUse is what a file does with an SDK package: the line of the first call that goes through a binding
// (or through an instance built from it), and whether any such call passes an override of the host.
type sdkUse struct {
	line       int
	overridden bool
}

// sdkUses finds the calls that use the bindings: `new X(`, `X(`, `X.a.b(`, and the same on an instance
// (`const s = new X(..)`; `s.a.b(`, `this.s.a.b(`). A name in a type position, a string or a comment is
// no call for the lexer, so it is none here. overrideKeys name the options that move a client to another
// host.
func sdkUses(f *lexis.File, binds []sdkBinding, overrideKeys []string) map[string]*sdkUse {
	byName := map[string]string{}
	for _, b := range binds {
		byName[b.name] = b.spec
	}
	inst := map[string]string{} // instance name -> package
	for _, a := range f.Assigns {
		expr := strings.TrimSpace(a.Expr)
		expr = strings.TrimSpace(strings.TrimPrefix(expr, "await "))
		expr = strings.TrimSpace(strings.TrimPrefix(expr, "new "))
		for name, spec := range byName {
			if strings.HasPrefix(expr, name+"(") || strings.HasPrefix(expr, name+".") && strings.Contains(expr, "(") {
				inst[a.Name] = spec
			}
		}
	}
	var over *regexp.Regexp
	if len(overrideKeys) > 0 {
		q := make([]string, len(overrideKeys))
		for i, k := range overrideKeys {
			q[i] = regexp.QuoteMeta(k)
		}
		over = regexp.MustCompile(`(?:^|[^\w$.])(?:` + strings.Join(q, "|") + `)\s*(?::|,|\})`)
	}
	out := map[string]*sdkUse{}
	for _, c := range f.Calls {
		if c.Decl || len(c.Callee) == 0 || c.Off < len(f.Mask) && f.Mask[c.Off] {
			continue
		}
		head := c.Callee[0]
		if head == "this" && len(c.Callee) > 1 {
			head = c.Callee[1]
		}
		spec, ok := byName[head]
		if !ok {
			spec, ok = inst[head]
		}
		if !ok {
			continue
		}
		u := out[spec]
		if u == nil {
			u = &sdkUse{line: c.Line}
			out[spec] = u
		}
		if c.Line < u.line {
			u.line = c.Line
		}
		for _, a := range c.Args {
			if over != nil && over.MatchString(a.Text) {
				u.overridden = true
			}
		}
	}
	return out
}

// sdkCallFacts adds, to a code file that imports a vendor SDK and uses it, one http_call fact per host of
// the package, at the line of the first use.
func (g *Graph) sdkCallFacts(file string, covered map[string]bool, files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	lx := g.lex()
	c := lx.Calls
	if len(c.SDKHosts) == 0 || !containsStr(c.SDKExts, strings.ToLower(path.Ext(file))) || isNonCallSiteFile(file) {
		return files
	}
	f := g.codeFile(file)
	if f == nil || !f.Known() || lx.IsGenerated(file, string(f.Src[:minInt(len(f.Src), 2048)])) {
		return files
	}
	binds := sdkBindings(f, c.SDKHosts)
	if len(binds) == 0 {
		return files
	}
	uses := sdkUses(f, binds, c.SDKOverrideKeys)
	type hit struct {
		host, spec string
		line       int
	}
	var hits []hit
	for spec, u := range uses {
		if u.overridden {
			continue
		}
		for _, h := range sdkHostsOf(c.SDKHosts, spec) {
			hits = append(hits, hit{h, spec, u.line})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].line != hits[j].line {
			return hits[i].line < hits[j].line
		}
		if hits[i].host != hits[j].host {
			return hits[i].host < hits[j].host
		}
		return hits[i].spec < hits[j].spec
	})
	for _, h := range hits {
		key := file + "\x00sdk\x00" + h.host
		if seen[key] {
			continue
		}
		seen[key] = true
		i, hasFacts := idx[file]
		if !hasFacts {
			if !covered[file] {
				continue
			}
			files = append(files, fileFacts{filePath: file})
			i = len(files) - 1
			idx[file] = i
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", FromType: "provider", Target: "https://" + h.host,
			Origin: callSiteOrigin, Line: h.line, EvidenceText: f.LineText(h.line), Confidence: 1.0,
			Note: "SDK client of " + h.spec,
		})
	}
	return files
}
