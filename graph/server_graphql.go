package graph

import (
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A code-first GraphQL server (Pothos, Nexus) declares its root fields in code:
//
//	b.queryField('shopFlows', (t) => ...)
//	b.mutationFields((t) => ({ setShopModule: t.field(...) }))
//	b.queryType({ fields: (t) => ({ me: t.field(...) }) })
//	extendType({ type: 'Query', definition(t) { t.nonNull.field('x', ...) } })
//
// Each field is the endpoint a resolver of that kind produces: QUERY /shopFlows, the key the NestJS
// resolver path writes. The declarations are read from the lexer (comments and strings are no code), the
// vocabulary is the lexicon's graphql_server section. The evidence is the line of the field name.

// srvField is one root field a file declares.
type srvField struct {
	Method string // QUERY | MUTATION | SUBSCRIPTION
	Name   string
	Line   int
}

var srvFieldNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// serverGraphQLFields lists the root fields one lexed file declares, in source order.
func serverGraphQLFields(f *lexis.File, cfg lexicon.GraphQLServer, bind srvBindings) []srvField {
	if f == nil || len(f.Calls) == 0 {
		return nil
	}
	var out []srvField
	seen := map[string]bool{}
	add := func(method, name string, line int) {
		if method == "" || !srvFieldNameRe.MatchString(name) {
			return
		}
		k := method + "\x00" + name + "\x00" + itoa(line)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, srvField{Method: method, Name: name, Line: line})
	}
	for _, c := range f.Calls {
		if c.Decl || len(c.Callee) == 0 {
			continue
		}
		name := c.Name()
		fn, ok := bind.declares(c)
		if !ok {
			continue
		}
		name = fn
		switch {
		case cfg.Field[name] != "":
			if len(c.Args) >= 2 && c.Args[0].Str >= 0 {
				st := f.Strs[c.Args[0].Str]
				if !st.HasInterp() {
					add(cfg.Field[name], st.Value(), st.Line)
				}
			}
		case cfg.Fields[name] != "":
			if len(c.Args) >= 1 && c.Args[0].Fn {
				for _, k := range objectKeys(f, c.Args[0].BodyOff, c.Args[0].BodyEnd) {
					add(cfg.Fields[name], k.name, k.line)
				}
			}
		case cfg.Type[name] != "":
			if len(c.Args) >= 1 {
				a := c.Args[0]
				if lo, hi, ok := optionValue(f, a.Off, a.End, []string{cfg.FieldsKey}); ok {
					for _, k := range objectKeys(f, lo, hi) {
						add(cfg.Type[name], k.name, k.line)
					}
				}
			}
		case cfg.Extend[name] != "":
			if len(c.Args) < 1 {
				continue
			}
			a := c.Args[0]
			method := ""
			for _, p := range a.Pairs {
				if p.Key.Text == cfg.Extend[name] || strings.Trim(p.Key.Text, "'\"`") == cfg.Extend[name] {
					if p.Val.Str >= 0 {
						method = cfg.RootTypes[f.Strs[p.Val.Str].Value()]
					}
				}
			}
			if method == "" {
				continue
			}
			lo, hi, ok := optionValue(f, a.Off, a.End, cfg.DefinitionKeys)
			if !ok {
				continue
			}
			param := firstParam(f, lo, hi)
			if param == "" {
				continue
			}
			shadowed := shadowRegions(f, lo, hi, param)
			for _, fc := range f.Calls {
				if fc.Off < lo || fc.Off >= hi || fc.Decl || len(fc.Callee) < 2 || fc.Callee[0] != param || !containsStr(cfg.FieldMethods, fc.Name()) || shadowed(fc.Off) {
					continue
				}
				if len(fc.Args) >= 1 && fc.Args[0].Str >= 0 {
					st := f.Strs[fc.Args[0].Str]
					if !st.HasInterp() {
						add(method, st.Value(), st.Line)
					}
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Name < out[j].Name
	})
	return out
}

type srvKey struct {
	name string
	line int
}

// tokenRange gives the tokens whose offsets fall in [lo, hi).
func tokenRange(f *lexis.File, lo, hi int) (int, int) {
	a := sort.Search(len(f.Toks), func(i int) bool { return f.Toks[i].Off >= lo })
	z := sort.Search(len(f.Toks), func(i int) bool { return f.Toks[i].Off >= hi })
	return a, z
}

func isPunct(t lexis.Tok, s string) bool {
	return (t.Kind == lexis.Punct || t.Kind == lexis.Op) && t.Text == s
}

// matching returns the index of the token that closes the bracket at toks[i] (or len(toks) when unclosed).
func matching(toks []lexis.Tok, i int) int {
	depth := 0
	for k := i; k < len(toks); k++ {
		switch {
		case isPunct(toks[k], "{"), isPunct(toks[k], "("), isPunct(toks[k], "["):
			depth++
		case isPunct(toks[k], "}"), isPunct(toks[k], ")"), isPunct(toks[k], "]"):
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return len(toks)
}

// objectKeys lists the top-level keys of the object literal a function body in [lo, hi) returns:
// `(t) => ({ a: .., b: .. })` and `(t) => { return { a: .. } }`.
func objectKeys(f *lexis.File, lo, hi int) []srvKey {
	a, z := tokenRange(f, lo, hi)
	toks := f.Toks
	open := -1
	for i := a; i < z; i++ {
		if !isPunct(toks[i], "{") {
			continue
		}
		prev := ""
		if i > 0 {
			prev = toks[i-1].Text
		}
		if i == a || prev == "(" || prev == "return" {
			if i == a && prev != "(" && prev != "return" && prev != "" {
				// a block body: its object is the one returned
				open = returnedObject(toks, i, z)
				break
			}
			open = i
			break
		}
		open = returnedObject(toks, i, z)
		break
	}
	if open < 0 {
		return nil
	}
	end := matching(toks, open)
	var out []srvKey
	depth := 0
	for i := open; i < end && i < len(toks); i++ {
		t := toks[i]
		switch {
		case isPunct(t, "{"), isPunct(t, "("), isPunct(t, "["):
			depth++
			continue
		case isPunct(t, "}"), isPunct(t, ")"), isPunct(t, "]"):
			depth--
			continue
		}
		if depth != 1 || i+1 >= len(toks) || !isPunct(toks[i+1], ":") {
			continue
		}
		if p := toks[i-1]; !isPunct(p, "{") && !isPunct(p, ",") {
			continue
		}
		switch t.Kind {
		case lexis.Ident:
			out = append(out, srvKey{t.Text, t.Line})
		case lexis.Str:
			if t.Str >= 0 && !f.Strs[t.Str].HasInterp() {
				out = append(out, srvKey{f.Strs[t.Str].Value(), t.Line})
			}
		}
	}
	return out
}

// returnedObject is, for a block body opening at toks[i], the `{` of the object its `return` gives
// (-1 when it returns none).
func returnedObject(toks []lexis.Tok, i, z int) int {
	end := matching(toks, i)
	if end > z {
		end = z
	}
	depth := 0
	for k := i; k < end; k++ {
		switch {
		case isPunct(toks[k], "{"), isPunct(toks[k], "("), isPunct(toks[k], "["):
			depth++
		case isPunct(toks[k], "}"), isPunct(toks[k], ")"), isPunct(toks[k], "]"):
			depth--
		case depth == 1 && toks[k].Kind == lexis.Ident && toks[k].Text == "return":
			for j := k + 1; j < end; j++ {
				if isPunct(toks[j], "(") {
					continue
				}
				if isPunct(toks[j], "{") {
					return j
				}
				break
			}
		}
	}
	return -1
}

// optionValue finds, among the top-level options of the object literal at [lo, hi), the first of keys and
// returns the byte span of its value (`fields: (t) => ({..})`) or of its method (`definition(t) {..}`).
func optionValue(f *lexis.File, lo, hi int, keys []string) (int, int, bool) {
	a, z := tokenRange(f, lo, hi)
	toks := f.Toks
	depth := 0
	for i := a; i < z; i++ {
		t := toks[i]
		switch {
		case isPunct(t, "{"), isPunct(t, "("), isPunct(t, "["):
			depth++
			continue
		case isPunct(t, "}"), isPunct(t, ")"), isPunct(t, "]"):
			depth--
			continue
		}
		if depth != 1 || t.Kind != lexis.Ident || !containsStr(keys, t.Text) || i+1 >= z {
			continue
		}
		if p := toks[i-1]; !isPunct(p, "{") && !isPunct(p, ",") {
			continue
		}
		n := toks[i+1]
		if !isPunct(n, ":") && !isPunct(n, "(") {
			continue
		}
		// the value runs to the next `,` or the closing brace at this depth
		d := 0
		k := i + 1
		for ; k < z; k++ {
			switch {
			case isPunct(toks[k], "{"), isPunct(toks[k], "("), isPunct(toks[k], "["):
				d++
			case isPunct(toks[k], "}"), isPunct(toks[k], ")"), isPunct(toks[k], "]"):
				d--
			}
			if d < 0 || d == 0 && isPunct(toks[k], ",") {
				break
			}
		}
		endOff := hi
		if k < z {
			endOff = toks[k].Off
		}
		return toks[i].Off, endOff, true
	}
	return 0, 0, false
}

// firstParam is the first parameter name of the function that starts in [lo, hi): `definition(t) {`,
// `fields: (t) =>`, `function (t)`.
func firstParam(f *lexis.File, lo, hi int) string {
	a, z := tokenRange(f, lo, hi)
	for i := a; i+1 < z; i++ {
		if isPunct(f.Toks[i], "(") {
			if f.Toks[i+1].Kind == lexis.Ident {
				return f.Toks[i+1].Text
			}
			return ""
		}
		if f.Toks[i].Kind == lexis.Ident && i+1 < z && isPunct(f.Toks[i+1], "=>") && i > a {
			return f.Toks[i].Text
		}
	}
	return ""
}

// serverGraphQLFacts adds, to a file that declares code-first GraphQL root fields, one endpoint fact for
// each: `QUERY /field`, read from the file's own text. A model claim of the same endpoint in the same
// file is the same fact stated twice: it is withdrawn here, so the field is one endpoint with one row.
func (g *Graph) serverGraphQLFacts(file string, covered map[string]bool, files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	cfg := g.lex().Calls.GraphQLServer
	if len(cfg.Field)+len(cfg.Fields)+len(cfg.Type)+len(cfg.Extend) == 0 || !containsStr(cfg.Exts, strings.ToLower(pathExt(file))) {
		return files
	}
	src, ok := g.readSourceForConfig(file)
	if !ok || !serverGraphQLHint(cfg, src) {
		return files
	}
	// the fields of this file depend on files it does not hold (the builder it imports): whatever an earlier
	// resolve derived for it is judged again here, whether or not the file itself was read again
	g.gqlUsePass = true
	if g.gqlExamined == nil {
		g.gqlExamined = map[string]bool{}
	}
	g.gqlExamined[file] = true
	bind := g.srvBindings(file, cfg)
	if bind.unknown {
		if g.gqlKeep == nil {
			g.gqlKeep = map[string]bool{}
		}
		g.gqlKeep[file] = true
	}
	fields := serverGraphQLFields(g.codeFile(file), cfg, bind)
	if len(fields) == 0 {
		return files
	}
	i, hasFacts := idx[file]
	if !hasFacts {
		if !covered[file] {
			return files
		}
		files = append(files, fileFacts{filePath: file})
		i = len(files) - 1
		idx[file] = i
	}
	lines := strings.Split(src, "\n")
	claimKey := func(method, p string) string {
		return strings.ToUpper(strings.TrimSpace(method)) + " " + strings.ToLower(strings.Trim(strings.TrimSpace(p), "/"))
	}
	for _, fld := range fields {
		key := file + "\x00gqlfield\x00" + itoa(fld.Line) + "\x00" + fld.Method + "\x00" + fld.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		want := claimKey(fld.Method, fld.Name)
		kept := files[i].facts[:0:0]
		for _, f := range files[i].facts {
			if f.Kind == "endpoint" && f.Origin != configUseOrigin && claimKey(f.Method, endpointFactPath(f)) == want {
				g.noteFact(StageInject, file, f, OutcomeDropped, CodeEpGQLField, "the file declares this root field itself; the declaration is the endpoint")
				continue
			}
			kept = append(kept, f)
		}
		files[i].facts = kept
		text := ""
		if fld.Line >= 1 && fld.Line <= len(lines) {
			text = clipText(strings.TrimSpace(lines[fld.Line-1]))
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "endpoint", Method: fld.Method, Target: "/" + fld.Name, FromType: "controller", Origin: configUseOrigin,
			Line: fld.Line, Text: text, EvidenceText: text, Confidence: 1.0,
			Reason: gqlFieldReason + fld.Method + " /" + fld.Name,
		})
	}
	return files
}

// serverGraphQLHint says the source names one of the declaring calls (a cheap test before the file is lexed).
func serverGraphQLHint(cfg lexicon.GraphQLServer, src string) bool {
	for _, m := range []map[string]string{cfg.Field, cfg.Fields, cfg.Type, cfg.Extend} {
		for name := range m {
			if strings.Contains(src, name) {
				return true
			}
		}
	}
	return false
}

func pathExt(p string) string {
	if i := strings.LastIndexByte(p, '.'); i >= 0 && !strings.ContainsRune(p[i:], '/') {
		return p[i:]
	}
	return ""
}
