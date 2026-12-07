package scan

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Declarative clients (spec W7 B3.4): a type with no implementation in the
// repository whose bodyless methods carry request annotations is a client; each
// such method is a call, anchored at its annotation. One rule serves every
// framework: the annotation names, the marker annotations and the argument
// names are rows of calls.client_decl in scan/builtin/lexicon.yaml. A type that
// something in the repository implements is a server contract, never a client.
// Generated code is out of scope: the call site is the application code that
// uses it.

const maxDeclClientBytes = 262144

var declVerbs = []string{"Get", "Post", "Put", "Delete", "Patch", "Head", "Options"}

// declAnnotVerb reads an annotation name against the rows of client_decl: the
// verb it states (or "" when the verb is in a method argument), the row, ok.
func declAnnotVerb(name, ext string, rows []lexicon.DeclAnnot) (string, lexicon.DeclAnnot, bool) {
	for _, r := range rows {
		if len(r.Langs) > 0 {
			ok := false
			for _, l := range r.Langs {
				if l == ext {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		switch {
		case r.Pattern == "{VERB}":
			for _, v := range declVerbs {
				if name == strings.ToUpper(v) {
					return strings.ToUpper(v), r, true
				}
			}
		case r.Pattern == "{Verb}":
			for _, v := range declVerbs {
				if name == v {
					return strings.ToUpper(v), r, true
				}
			}
		case strings.HasPrefix(r.Pattern, "{verb}"):
			suffix := strings.TrimPrefix(r.Pattern, "{verb}")
			for _, v := range declVerbs {
				if name == v+suffix {
					return strings.ToUpper(v), r, true
				}
			}
		case r.Pattern == name:
			return "", r, true
		}
	}
	return "", lexicon.DeclAnnot{}, false
}

// annotString reads the string an argument of an annotation holds: a literal,
// a one-element list `{"x"}` / `["x"]`, or a bare member (RequestMethod.DELETE).
func annotArgText(f *lexis.File, a lexis.Arg) string {
	if a.Str >= 0 && a.Str < len(f.Strs) {
		return f.Strs[a.Str].Value()
	}
	t := strings.TrimSpace(a.Text)
	t = strings.Trim(t, "{}[]")
	t = strings.TrimSpace(t)
	if len(t) >= 2 && (t[0] == '"' || t[0] == '\'') && t[len(t)-1] == t[0] {
		return t[1 : len(t)-1]
	}
	return t
}

// annotNamed finds the value of the first argument named like one of keys.
func annotNamed(f *lexis.File, args []lexis.Arg, keys []string) (string, bool) {
	for _, k := range keys {
		for _, a := range args {
			if a.Name == k {
				return annotArgText(f, a), true
			}
		}
	}
	return "", false
}

// annotPositional is the first argument with no name.
func annotPositional(f *lexis.File, args []lexis.Arg) (string, bool) {
	for _, a := range args {
		if a.Name == "" {
			return annotArgText(f, a), true
		}
	}
	return "", false
}

func declMethodWord(s string) string {
	s = strings.TrimSpace(strings.Trim(s, "\"'"))
	if i := strings.LastIndexAny(s, ".:"); i >= 0 {
		s = s[i+1:]
	}
	for _, v := range declVerbs {
		if strings.EqualFold(s, v) {
			return strings.ToUpper(v)
		}
	}
	return ""
}

func joinRoute(prefix, p string) string {
	if prefix == "" {
		return p
	}
	if p == "" {
		return prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(p, "/")
}

// collectDeclaredModels reads the files whose language states a stored model by a statement of its own
// (lexicon declarations.models): one declared model per match, with the line it stands on.
func collectDeclaredModels(t *graph.ConfigHosts, ss *sourceStore, files []string) (read []string) {
	lx := lexicon.Default()
	for _, p := range files {
		if lx.IsTestPath(p) || lx.InSkippedDir(p) || graph.IsNonCallSiteFile(p) {
			continue
		}
		if len(lx.Declarations.Models) == 0 {
			return nil
		}
		raw, ok := ss.read(p)
		if !ok {
			continue
		}
		seen := map[string]bool{}
		decls := lx.ModelDecls(p, raw)
		if len(decls) > 0 {
			read = append(read, p) // the config pass read it: the file is covered
		}
		for _, m := range decls {
			if seen[m.Name] {
				continue
			}
			seen[m.Name] = true
			t.DeclaredModels = append(t.DeclaredModels, graph.DeclaredModel{File: p, Line: m.Line, Name: m.Name, Text: lineAt(raw, m.Line)})
		}
	}
	return read
}

// lineAt is the trimmed text of a 1-based line, cut at 200 bytes.
func lineAt(src []byte, line int) string {
	for i := 1; i < line; i++ {
		j := bytes.IndexByte(src, '\n')
		if j < 0 {
			return ""
		}
		src = src[j+1:]
	}
	if j := bytes.IndexByte(src, '\n'); j >= 0 {
		src = src[:j]
	}
	if len(src) > 200 {
		src = src[:200]
	}
	return strings.TrimSpace(string(src))
}

// collectDeclaredClients reads the sources among files for declarative clients
// and for the registrations that give them a base.
func collectDeclaredClients(t *graph.ConfigHosts, ss *sourceStore, files []string) {
	lx := lexicon.Default()
	cd := lx.Calls.ClientDecl
	type decl struct {
		file string
		f    *lexis.File
	}
	var lexed []decl
	implemented := map[string]bool{}
	for _, p := range files {
		if graph.IsNonCallSiteFile(p) {
			continue
		}
		ext := strings.ToLower(path.Ext(p))
		if len(cd.Exts) > 0 && !containsWord(cd.Exts, ext) {
			continue
		}
		f, raw, ok := ss.lex(p)
		if !ok || len(raw) > maxDeclClientBytes {
			continue
		}
		lexed = append(lexed, decl{p, f})
		for _, s := range f.Scopes {
			if s.Kind == lexis.ScopeType && !s.Interface {
				for _, n := range supertypes(f, s) {
					implemented[n] = true
				}
			}
		}
	}
	for _, d := range lexed {
		declInterfaces(t, d.file, d.f, cd, implemented)
		declRegistrations(t, d.file, d.f, lx)
	}
}

var wordRe = regexp.MustCompile(`[A-Za-z_]\w*`)

// supertypes names the types a type declaration extends or implements: the
// identifiers of its header after the name, up to the opening brace.
func supertypes(f *lexis.File, s lexis.Scope) []string {
	line := lineOfFile(f, s.Line)
	i := strings.Index(line, s.Name)
	if i < 0 {
		return nil
	}
	rest := line[i+len(s.Name):]
	if j := strings.Index(rest, "{"); j >= 0 {
		rest = rest[:j]
	}
	// a primary constructor (`class X(IApi api) : Base`) lists parameters, not supertypes
	if f.Family != "python" {
		if t := strings.TrimSpace(rest); strings.HasPrefix(t, "(") {
			depth := 0
			for k := 0; k < len(t); k++ {
				if t[k] == '(' {
					depth++
				} else if t[k] == ')' {
					depth--
					if depth == 0 {
						rest = t[k+1:]
						break
					}
				}
			}
		}
	}
	var out []string
	for _, w := range wordRe.FindAllString(rest, -1) {
		if w != "extends" && w != "implements" && w != "where" && w != "class" {
			out = append(out, w)
		}
	}
	return out
}

func lineOfFile(f *lexis.File, line int) string {
	ls := strings.Split(string(f.Masked()), "\n")
	if line < 1 || line > len(ls) {
		return ""
	}
	return ls[line-1]
}

// declInterfaces records the methods of one file's client interfaces.
func declInterfaces(t *graph.ConfigHosts, file string, f *lexis.File, cd lexicon.ClientDecl, implemented map[string]bool) {
	ext := strings.ToLower(path.Ext(file))
	annotsOf := map[int][]lexis.Annot{}
	for _, a := range f.Annots {
		if a.Target >= 0 {
			annotsOf[a.Target] = append(annotsOf[a.Target], a)
		}
	}
	for _, ts := range f.Scopes {
		if ts.Kind != lexis.ScopeType || !ts.Interface || ts.Name == "" || implemented[ts.Name] {
			continue
		}
		// the type's own annotations: marker, prefix
		marker := false
		var base, prefix string
		for _, a := range annotsOf[ts.ID] {
			switch {
			case containsWord(cd.Markers, a.Name):
				marker = true
				if u, ok := annotNamed(f, a.Args, cd.BaseArgs); ok && u != "" {
					base = u
				} else if n, ok := annotNamed(f, a.Args, cd.NameArgs); ok && n != "" {
					base = discoveryBase(n)
				} else if n, ok := annotPositional(f, a.Args); ok && n != "" {
					base = discoveryBase(n)
				}
				if p, ok := annotNamed(f, a.Args, cd.PathArgs); ok {
					prefix = joinRoute(prefix, p)
				}
			case containsWord(cd.PrefixAnnot, a.Name):
				if _, row, ok := declAnnotVerb(a.Name, ext, annotRows(cd)); ok {
					p, _ := annotNamed(f, a.Args, row.PathArgs)
					if p == "" {
						p, _ = annotPositional(f, a.Args)
					}
					prefix = joinRoute(prefix, p)
				}
			}
		}
		style := "decl"
		if marker {
			style = "marker"
		}
		for _, ms := range f.Scopes {
			if ms.Kind != lexis.ScopeFunc || ms.Parent != ts.ID || !ms.BodyLess {
				continue
			}
			for _, a := range annotsOf[ms.ID] {
				verb, row, ok := declAnnotVerb(a.Name, ext, annotRows(cd))
				if !ok {
					continue
				}
				if row.Kind == "ambiguous" && !marker {
					continue
				}
				if row.MethodArg != "" {
					if m, ok := annotNamed(f, a.Args, []string{row.MethodArg}); ok {
						verb = declMethodWord(m)
					}
				}
				if verb == "" {
					continue
				}
				p := ""
				keys := row.PathArgs
				if len(keys) == 0 {
					keys = []string{"value", "path", "url"}
				}
				p, _ = annotNamed(f, a.Args, keys)
				if p == "" {
					if q, ok := annotPositional(f, a.Args); ok && !strings.ContainsAny(q, "=") && declMethodWord(q) == "" {
						p = q
					}
				}
				if row.NamedPathOnly {
					p, _ = annotNamed(f, a.Args, row.PathArgs)
				}
				t.AddDeclaredCall(graph.DeclaredCall{
					File: file, Line: a.Line, Class: ts.Name, Style: style, Method: verb,
					Path: joinRoute(prefix, p), Base: base, Text: annotText(f, a),
				})
			}
		}
	}
}

func annotRows(cd lexicon.ClientDecl) []lexicon.DeclAnnot { return cd.Annots }

func containsWord(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// discoveryBase turns a service name into an address; a placeholder stays one.
func discoveryBase(name string) string {
	if strings.Contains(name, "${") {
		return name
	}
	return "http://" + name
}

// annotText is the annotation as written on its line.
func annotText(f *lexis.File, a lexis.Annot) string {
	l := f.LineText(a.Line)
	if l == "" {
		return ""
	}
	if i := strings.Index(l, "@"+a.Name); i >= 0 {
		return l[i:]
	}
	if i := strings.Index(l, "["+a.Name); i >= 0 {
		return l[i:]
	}
	return l
}

var (
	classRefRe  = regexp.MustCompile(`^\s*(\w+)\s*(?:::\s*class(?:\.java)?|\.class)\s*$`)
	genericRefR = regexp.MustCompile(`<\s*(\w+)\s*>\s*$`)
)

// declRegistrations binds the interface a registration creates to the base
// address written before it in the same file: `….baseUrl(X)….create(Api::class.java)`,
// `factory.createClient(Api.class)`, `create<Api>()`. An address read through a
// value-annotated field is that field's placeholder.
func declRegistrations(t *graph.ConfigHosts, file string, f *lexis.File, lx *lexicon.Lexicon) {
	cd := lx.Calls.ClientDecl
	masked := string(f.Masked())
	values := map[string]string{}
	for _, an := range cd.ValueAnnots {
		re := regexp.MustCompile(`@` + regexp.QuoteMeta(an) + `\s*\(\s*"(\$\{[^}"]+\})"\s*\)\s*(?:(?:private|final|val|var|lateinit)\s+)*(?:String\s+(\w+)|(\w+)\s*:\s*String)`)
		for _, m := range re.FindAllStringSubmatch(masked, -1) {
			id := m[2]
			if id == "" {
				id = m[3]
			}
			if id != "" {
				values[id] = m[1]
			}
		}
	}
	var bases []lexis.Call
	for _, c := range f.Calls {
		if lx.CallWord("base_calls", c.Name()) && len(c.Args) > 0 && !c.Decl {
			bases = append(bases, c)
		}
	}
	if len(bases) == 0 {
		return
	}
	for _, c := range f.Calls {
		if c.Decl || !containsWord(cd.CreateCalls, c.Name()) {
			continue
		}
		class := ""
		if len(c.Args) > 0 {
			if m := classRefRe.FindStringSubmatch(c.Args[0].Text); m != nil {
				class = m[1]
			}
		}
		if class == "" {
			// create<Api>(): the type argument stands between the name and the parenthesis
			end := c.Off
			for end < len(f.Src) && f.Src[end] != '(' {
				end++
			}
			if m := genericRefR.FindStringSubmatch(string(f.Src[c.Off:end])); m != nil {
				class = m[1]
			}
		}
		if class == "" {
			continue
		}
		at := -1
		for i, b := range bases {
			if b.Off < c.Off {
				at = i
			}
		}
		if at < 0 {
			continue
		}
		expr := strings.TrimSpace(bases[at].Args[0].Text)
		if expr == "" {
			continue
		}
		bind := graph.ClientBinding{Class: class, File: file}
		switch {
		case len(expr) > 1 && expr[0] == '"':
			if e := strings.IndexByte(expr[1:], '"'); e >= 0 {
				lit := expr[1 : 1+e]
				if strings.HasPrefix(lit, "${") {
					bind.Expr = lit
				} else {
					bind.URL = lit
				}
			}
		case values[expr] != "":
			bind.Expr = values[expr]
		default:
			if kind, k := graph.ClassifyCallBase(expr); (kind == graph.SymEnv || kind == graph.SymConfig) && k != "" {
				bind.Key = k
			}
			bind.Expr = expr
		}
		t.AddClient(bind)
	}
}

// lineOfOffset is the 1-based line of a byte offset of src.
func lineOfOffset(src string, off int) int { return strings.Count(src[:off], "\n") + 1 }
