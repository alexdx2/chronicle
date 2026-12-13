package graph

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
)

// Client GraphQL operations: a document a client sends (a `.graphql` file, or a `gql` template in code)
// is a call of the endpoint each of its root fields names. The endpoint is the one a server resolver of
// that kind produces (`QUERY /isPlatformAdmin`), so the call is a calls_endpoint fact with the verb of
// the operation and the root field as the path, and goes through the resolution every call goes through.
// Words (tags, extensions, operation keywords) are rows of calls.graphql_documents in the lexicon.

// ClientOp is one root field of an executable operation.
type ClientOp struct {
	Method string // QUERY | MUTATION | SUBSCRIPTION
	Field  string // the field as the server names it (an alias is not the field)
	Line   int    // the line of the field in the text that was read
	Name   string // the operation's name ("" for an anonymous one)
	Op     int    // which operation of the document (and, in code, of the file) the field belongs to
}

// hole stands, in a template body, for a `${...}` interpolation.
const gqlHole = '\x01'

type gqlParser struct {
	s      string
	i      int
	line   int
	ops    map[string]string
	skip   map[string]bool
	out    []ClientOp
	opName string // the name of the operation being read
	seq    int
}

// ParseClientOperations reads the executable operations of a GraphQL document: one ClientOp per root
// selection field of every query, mutation and subscription (the `{ field }` shorthand is a query).
// Schema definitions and fragment definitions give none. firstLine is the line the text starts on.
// An interpolation of a template must be written as gqlHole; a root field whose name holds one is left out.
func ParseClientOperations(src string, firstLine int, ops map[string]string, skipFields []string) []ClientOp {
	p := &gqlParser{s: src, line: firstLine, ops: ops, skip: map[string]bool{}}
	for _, f := range skipFields {
		p.skip[f] = true
	}
	p.document()
	return p.out
}

func (p *gqlParser) eof() bool { return p.i >= len(p.s) }

func (p *gqlParser) bump() {
	if p.s[p.i] == '\n' {
		p.line++
	}
	p.i++
}

func isGQLNameStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == gqlHole
}

func isGQLNameByte(c byte) bool { return isGQLNameStart(c) || c >= '0' && c <= '9' }

func (p *gqlParser) skipIgnored() {
	for !p.eof() {
		switch c := p.s[p.i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',':
			p.bump()
		case c == '#':
			for !p.eof() && p.s[p.i] != '\n' {
				p.i++
			}
		case strings.HasPrefix(p.s[p.i:], "\xef\xbb\xbf"):
			p.i += len("\xef\xbb\xbf")
		default:
			return
		}
	}
}

func (p *gqlParser) peekName() string {
	j := p.i
	if j >= len(p.s) || !isGQLNameStart(p.s[j]) {
		return ""
	}
	for j < len(p.s) && isGQLNameByte(p.s[j]) {
		j++
	}
	return p.s[p.i:j]
}

func (p *gqlParser) name() string {
	n := p.peekName()
	p.i += len(n)
	return n
}

// skipString skips a string value at the cursor ("..." or """...""").
func (p *gqlParser) skipString() {
	if strings.HasPrefix(p.s[p.i:], `"""`) {
		p.i += 3
		for !p.eof() {
			if strings.HasPrefix(p.s[p.i:], `\"""`) {
				p.i += 4
				continue
			}
			if strings.HasPrefix(p.s[p.i:], `"""`) {
				p.i += 3
				return
			}
			p.bump()
		}
		return
	}
	p.i++
	for !p.eof() {
		switch p.s[p.i] {
		case '\\':
			p.i++
			if !p.eof() {
				p.bump()
			}
		case '"':
			p.i++
			return
		case '\n':
			return // an unterminated string ends with its line
		default:
			p.i++
		}
	}
}

// skipGroup skips a balanced (...), [...] or {...} at the cursor, strings and comments inside it left out.
func (p *gqlParser) skipGroup() {
	depth := 0
	for !p.eof() {
		switch p.s[p.i] {
		case '(', '[', '{':
			depth++
			p.i++
		case ')', ']', '}':
			depth--
			p.i++
			if depth <= 0 {
				return
			}
		case '"':
			p.skipString()
		case '#':
			for !p.eof() && p.s[p.i] != '\n' {
				p.i++
			}
		default:
			p.bump()
		}
	}
}

func (p *gqlParser) document() {
	for {
		p.skipIgnored()
		if p.eof() {
			return
		}
		switch c := p.s[p.i]; {
		case c == '{':
			p.opName, p.seq = "", p.seq+1
			p.selection("QUERY")
		case isGQLNameStart(c):
			w := p.name()
			if m, ok := p.ops[w]; ok {
				p.opName, p.seq = "", p.seq+1
				p.operation(m)
			} else {
				p.definition()
			}
		case c == '"':
			p.skipString() // a description
		default:
			p.bump()
		}
	}
}

// operation reads what stands between the keyword and the selection set: the name, the variable
// definitions, the directives.
func (p *gqlParser) operation(method string) {
	for {
		p.skipIgnored()
		if p.eof() {
			return
		}
		switch c := p.s[p.i]; {
		case c == '{':
			p.selection(method)
			return
		case c == '(':
			p.skipGroup()
		case c == '@':
			p.directive()
		case isGQLNameStart(c):
			if n := p.name(); p.opName == "" && !strings.ContainsRune(n, gqlHole) {
				p.opName = n
			}
		default:
			return
		}
	}
}

func (p *gqlParser) directive() {
	p.i++ // @
	p.skipIgnored()
	p.name()
	p.skipIgnored()
	if !p.eof() && p.s[p.i] == '(' {
		p.skipGroup()
	}
}

// definition skips a definition that is no operation (a fragment, a type, a schema, an extension...) up
// to the end of its block; one with no block ends where an operation keyword begins.
func (p *gqlParser) definition() {
	for {
		p.skipIgnored()
		if p.eof() {
			return
		}
		switch c := p.s[p.i]; {
		case c == '{':
			p.skipGroup()
			return
		case c == '(' || c == '[':
			p.skipGroup()
		case c == '"':
			p.skipString()
		case isGQLNameStart(c):
			if _, ok := p.ops[p.peekName()]; ok {
				return
			}
			p.name()
		default:
			p.bump()
		}
	}
}

// selection reads the root selection set at the cursor ({).
func (p *gqlParser) selection(method string) {
	p.i++
	for {
		p.skipIgnored()
		if p.eof() {
			return
		}
		c := p.s[p.i]
		switch {
		case c == '}':
			p.i++
			return
		case c == '.':
			for !p.eof() && p.s[p.i] == '.' {
				p.i++
			}
			p.skipIgnored()
			inline := true
			if n := p.peekName(); n == "on" {
				p.name()
				p.skipIgnored()
				p.name()
			} else if n != "" {
				p.name() // a fragment spread: no call
				inline = false
			}
			for {
				p.skipIgnored()
				if !p.eof() && p.s[p.i] == '@' {
					p.directive()
					continue
				}
				break
			}
			if inline && !p.eof() && p.s[p.i] == '{' {
				p.selection(method) // an inline fragment on the root type: its fields are root fields
			}
		case isGQLNameStart(c):
			line := p.line
			field := p.name()
			p.skipIgnored()
			if !p.eof() && p.s[p.i] == ':' {
				p.i++
				p.skipIgnored()
				line = p.line
				field = p.name()
			}
			if field != "" && !strings.ContainsRune(field, gqlHole) && !p.skip[field] {
				p.out = append(p.out, ClientOp{Method: method, Field: field, Line: line, Name: p.opName, Op: p.seq})
			}
			for {
				p.skipIgnored()
				if p.eof() {
					return
				}
				switch p.s[p.i] {
				case '(', '{':
					p.skipGroup()
					continue
				case '@':
					p.directive()
					continue
				}
				break
			}
		default:
			p.bump()
		}
	}
}

// gqlTemplate is the body of a template literal, interpolations written as gqlHole and line breaks kept.
type gqlTemplate struct {
	body string
	line int // the line the body starts on
}

// graphQLTemplates finds the documents written in the code of one file: tagged templates (gql`...`) and the
// call form (gql(`...`)), for the tags the lexicon names.
func graphQLTemplates(src string, tags []string, mask []bool) []gqlTemplate {
	if len(tags) == 0 || !strings.Contains(src, "`") {
		return nil
	}
	alt := make([]string, len(tags))
	for i, t := range tags {
		alt[i] = regexp.QuoteMeta(t)
	}
	re := regexp.MustCompile("(?:^|[\\s=(,\\[{}:;!&|?+*<>])(" + strings.Join(alt, "|") + ")\\s*(?:<[^`>()]*>)?\\s*(?:\\(\\s*)?`")
	var out []gqlTemplate
	pos := 0
	for pos < len(src) {
		from := pos - 1 // the byte before the search start can be the lead of a tag that starts at pos
		if from < 0 {
			from = 0
		}
		m := re.FindStringSubmatchIndex(src[from:])
		if m == nil {
			break
		}
		tag, end := from+m[2], from+m[1] // the tag's first byte; just past the backtick
		if tag < len(mask) && mask[tag] {
			pos = end // a comment holds the tag
			continue
		}
		ls := strings.LastIndexByte(src[:tag], '\n') + 1
		if lead := strings.TrimSpace(src[ls:tag]); strings.HasPrefix(lead, "//") || strings.HasPrefix(lead, "*") || strings.HasPrefix(lead, "/*") {
			pos = end
			continue
		}
		body, next := readTemplate(src, end)
		out = append(out, gqlTemplate{body: body, line: 1 + strings.Count(src[:end], "\n")})
		pos = next
	}
	return out
}

// readTemplate reads a template literal whose body starts at i: the body with each interpolation as one
// gqlHole (its line breaks kept), and the index after the closing backtick.
func readTemplate(s string, i int) (string, int) {
	var b strings.Builder
	for i < len(s) {
		switch c := s[i]; c {
		case '`':
			return b.String(), i + 1
		case '\\':
			b.WriteByte(' ')
			i++
			if i < len(s) {
				if s[i] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
				i++
			}
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				j := skipInterpolation(s, i+2)
				b.WriteByte(gqlHole)
				b.WriteString(strings.Repeat("\n", strings.Count(s[i:j], "\n")))
				i = j
				continue
			}
			b.WriteByte(c)
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), i
}

// skipInterpolation returns the index after the } that closes an interpolation whose body starts at i.
func skipInterpolation(s string, i int) int {
	depth := 1
	for i < len(s) {
		switch s[i] {
		case '{':
			depth++
			i++
		case '}':
			depth--
			i++
			if depth == 0 {
				return i
			}
		case '\'', '"':
			q := s[i]
			i++
			for i < len(s) && s[i] != q && s[i] != '\n' {
				if s[i] == '\\' {
					i++
				}
				i++
			}
			i++
		case '`':
			_, i = readTemplate(s, i+1)
		default:
			i++
		}
	}
	return len(s)
}

// clientOperations lists the operations of one file, by its extension: a document file is one document,
// a code file holds documents in templates.
func clientOperations(lx *lexicon.Lexicon, file, src string, mask []bool) []ClientOp {
	cfg := lx.Calls.GraphQLDocuments
	if len(cfg.Operations) == 0 {
		return nil
	}
	ext := strings.ToLower(path.Ext(file))
	switch {
	case containsStr(cfg.DocExts, ext):
		return ParseClientOperations(src, 1, cfg.Operations, cfg.SkipFields)
	case containsStr(cfg.CodeExts, ext):
		var out []ClientOp
		for ti, t := range graphQLTemplates(src, cfg.Tags, mask) {
			for _, op := range ParseClientOperations(t.body, t.line, cfg.Operations, cfg.SkipFields) {
				op.Op += (ti + 1) << 20
				out = append(out, op)
			}
		}
		return out
	}
	return nil
}

// gqlDef is one operation of a document: its method and root fields.
type gqlDef struct {
	file, method, sig string
	fields            []string
	doc               bool // defined in a .graphql/.gql file, not in a template of code
}

// gqlIndex is what the repository's operation documents say: the operations of each file, and the
// root fields of every operation by its name.
type gqlIndex struct {
	byName map[string][]gqlDef
	ops    map[string][]ClientOp
	docRe  *regexp.Regexp
	hookRe *regexp.Regexp
	kinds  map[string]string
	// builders: per file, the names that stand for a code-first GraphQL schema builder (server_graphql.go)
	builders map[string]builderAnswer
}

var (
	declBeforeRe = regexp.MustCompile(`\b(?:const|let|var|function|class|type|interface|enum)\s+$`)
)

// gqlSource reads a file that may hold operations: not a test, a fixture or generated code.
func (g *Graph) gqlSource(file string) (string, bool) {
	lx := g.lex()
	cfg := lx.Calls.GraphQLDocuments
	ext := strings.ToLower(path.Ext(file))
	if !containsStr(cfg.DocExts, ext) && !containsStr(cfg.CodeExts, ext) || isNonCallSiteFile(file) {
		return "", false
	}
	src, ok := g.readSourceForConfig(file)
	if !ok {
		return "", false
	}
	if code, _ := lx.SourceSkip([]byte(src)); code != "" || lx.IsGenerated(file, src[:minInt(len(src), 2048)]) || gqlCodegenOutput(cfg, file, src) {
		return "", false
	}
	return src, true
}

var gqlPatternCache sync.Map // pattern -> *regexp.Regexp

// gqlCodegenOutput says a file is GraphQL codegen output: by its path, or by what it defines (a Document
// constant or a typed hook) beside the client library import the generated code needs.
func gqlCodegenOutput(cfg lexicon.GraphQLDocuments, file, src string) bool {
	p := strings.ReplaceAll(file, "\\", "/")
	for _, m := range cfg.GeneratedPaths {
		if strings.Contains(p, m) {
			return true
		}
	}
	imports := false
	for _, m := range cfg.GeneratedImports {
		if strings.Contains(src, m) {
			imports = true
			break
		}
	}
	if !imports {
		return false
	}
	for _, pat := range cfg.GeneratedPatterns {
		re, ok := gqlPatternCache.Load(pat)
		if !ok {
			c, err := regexp.Compile(pat)
			if err != nil {
				continue
			}
			re, _ = gqlPatternCache.LoadOrStore(pat, c)
		}
		if re.(*regexp.Regexp).MatchString(src) {
			return true
		}
	}
	return false
}

// buildGQLIndex reads every operation document of the files (the paths are sorted by the caller).
func (g *Graph) buildGQLIndex(paths []string) *gqlIndex {
	lx := g.lex()
	cfg := lx.Calls.GraphQLDocuments
	gi := &gqlIndex{byName: map[string][]gqlDef{}, ops: map[string][]ClientOp{}, kinds: cfg.KindSuffixes}
	if len(cfg.Operations) == 0 {
		return gi
	}
	if cfg.DocumentSuffix != "" {
		gi.docRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*?)` + regexp.QuoteMeta(cfg.DocumentSuffix) + `\b`)
	}
	if cfg.HookPrefix != "" && len(cfg.KindSuffixes) > 0 {
		var kinds []string
		for k := range cfg.KindSuffixes {
			kinds = append(kinds, regexp.QuoteMeta(k))
		}
		sort.Strings(kinds)
		var mods []string
		for _, m := range cfg.HookModifiers {
			mods = append(mods, regexp.QuoteMeta(m))
		}
		mod := ""
		if len(mods) > 0 {
			mod = "(?:" + strings.Join(mods, "|") + ")?"
		}
		gi.hookRe = regexp.MustCompile(`\b` + regexp.QuoteMeta(cfg.HookPrefix) + `([A-Za-z][A-Za-z0-9_]*?)` + mod + `(` + strings.Join(kinds, "|") + `)\b`)
	}
	for _, p := range paths {
		src, ok := g.gqlSource(p)
		if !ok {
			continue
		}
		var mask []bool
		if f := g.codeFile(p); f != nil && containsStr(cfg.CodeExts, strings.ToLower(path.Ext(p))) {
			mask = f.Mask
		}
		ops := clientOperations(lx, p, src, mask)
		if len(ops) == 0 {
			continue
		}
		gi.ops[p] = ops
		type grp struct {
			name, method string
			fields       map[string]bool
		}
		var order []int
		groups := map[int]*grp{}
		for _, op := range ops {
			gr := groups[op.Op]
			if gr == nil {
				gr = &grp{name: op.Name, method: op.Method, fields: map[string]bool{}}
				groups[op.Op] = gr
				order = append(order, op.Op)
			}
			gr.fields[op.Field] = true
		}
		for _, k := range order {
			gr := groups[k]
			if gr.name == "" {
				continue
			}
			var fs []string
			for f := range gr.fields {
				fs = append(fs, f)
			}
			sort.Strings(fs)
			gi.byName[gr.name] = append(gi.byName[gr.name], gqlDef{file: p, method: gr.method, fields: fs, sig: gr.method + ":" + strings.Join(fs, ","), doc: containsStr(cfg.DocExts, strings.ToLower(path.Ext(p)))})
		}
	}
	return gi
}

// resolve names the root fields an operation name stands for: nothing when no document defines it,
// and nothing (ambiguous) when documents define it with different root fields. kind "" matches any kind.
func (gi *gqlIndex) resolve(name, kind string) (def *gqlDef, ambiguous bool) {
	var defs []gqlDef
	names := []string{name}
	if lower := strings.ToLower(name[:1]) + name[1:]; lower != name {
		names = append(names, lower)
	}
	for _, n := range names {
		for _, d := range gi.byName[n] {
			if kind == "" || d.method == kind {
				defs = append(defs, d)
			}
		}
	}
	if len(defs) == 0 {
		return nil, false
	}
	// a document file is the definition of an operation; a template in code that repeats its name does
	// not make the name ambiguous
	var docs []gqlDef
	for _, d := range defs {
		if d.doc {
			docs = append(docs, d)
		}
	}
	if len(docs) > 0 {
		defs = docs
	}
	for _, d := range defs[1:] {
		if d.sig != defs[0].sig {
			return nil, true
		}
	}
	return &defs[0], false
}

// gqlUse is a use, in a caller file, of an operation defined in a document.
type gqlUse struct {
	line int
	name string
	def  *gqlDef
}

// liveText is the source of a file with every comment and every string literal blanked (line breaks kept):
// what is left is code the program runs.
func liveText(f *lexis.File) string {
	b := append([]byte(nil), f.Src...)
	blank := func(a, z int) {
		for k := a; k < z && k < len(b); k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
	}
	for k := range b {
		if k < len(f.Mask) && f.Mask[k] && b[k] != '\n' {
			b[k] = ' '
		}
	}
	// an import binds names, it uses none
	for _, m := range bindingStmtRe.FindAllIndex(f.Src, -1) {
		blank(m[0], m[1])
	}
	for _, st := range f.Strs {
		blank(st.Off, st.End)
	}
	return string(b)
}

// typePosRe: what stands before a name in a type position (`x: T`, `Model<T`, `A | T`, `as T`).
var typePosRe = regexp.MustCompile(`(?:[:<|&]|\b(?:as|extends|implements|satisfies|keyof))\s*$`)

var bindingStmtRe = regexp.MustCompile(`(?s)\b(?:import|export)\b[^;'"]*?\bfrom\s*['"][^'"\n]*['"]|\b(?:const|let|var)\s+\{[^}]*\}\s*=\s*(?:await\s+)?require\(`)

// importedNames are the local names a file imports as values (not by `import type`, not as `{ type X }`).
func importedNames(f *lexis.File) map[string]bool {
	out := map[string]bool{}
	for _, imp := range f.Imports {
		whole, typeOnly := importTypeOnly(f, imp)
		if whole {
			continue
		}
		for _, n := range imp.Bound {
			if !typeOnly[n] {
				out[n] = true
			}
		}
	}
	return out
}

// importTypeOnly reads the import statement from the file's tokens (comments are no tokens, any whitespace
// separates them): whole says `import type ..`, typeOnly the local names a specifier binds as types only
// (`import { type X, Y as Z }`). Neither carries a value, so nothing the file does with them is a use of the
// operation's document or hook.
func importTypeOnly(f *lexis.File, imp lexis.Import) (whole bool, typeOnly map[string]bool) {
	typeOnly = map[string]bool{}
	if imp.Off < 0 || imp.Off >= len(f.Src) {
		return false, typeOnly
	}
	a, _ := tokenRange(f, imp.Off, imp.Off+1)
	toks := f.Toks
	if a >= len(toks) || toks[a].Kind != lexis.Ident || toks[a].Text != "import" {
		return false, typeOnly
	}
	i := a + 1
	if i+1 < len(toks) && toks[i].Kind == lexis.Ident && toks[i].Text == "type" {
		next := toks[i+1]
		switch {
		case isPunct(next, "{"), isPunct(next, "*"):
			return true, typeOnly
		case next.Kind == lexis.Ident && next.Text != "from":
			return true, typeOnly
		case next.Kind == lexis.Ident && i+2 < len(toks) && toks[i+2].Kind == lexis.Ident && toks[i+2].Text == "from":
			return true, typeOnly // `import type from from 'x'`: a type named from
		}
	}
	for ; i < len(toks) && !isPunct(toks[i], "{"); i++ {
		if toks[i].Kind == lexis.Str || isPunct(toks[i], ";") {
			return false, typeOnly // no braces: a default or namespace import
		}
	}
	if i >= len(toks) {
		return false, typeOnly
	}
	end := matching(toks, i)
	var spec []lexis.Tok
	flush := func() {
		if name, ok := typeSpecifier(spec); ok {
			typeOnly[name] = true
		}
		spec = spec[:0]
	}
	for k := i + 1; k < end && k < len(toks); k++ {
		if isPunct(toks[k], ",") {
			flush()
			continue
		}
		spec = append(spec, toks[k])
	}
	flush()
	return false, typeOnly
}

// typeSpecifier reads one specifier of an import's braces: `type X`, `type X as Y` (a type, bound as the last
// name), against `X`, `X as Y`, a value named `type` (`type`, `type as Y`) and `type as as Y`.
func typeSpecifier(spec []lexis.Tok) (name string, ok bool) {
	if len(spec) < 2 || spec[0].Kind != lexis.Ident || spec[0].Text != "type" {
		return "", false
	}
	word := func(k int) string {
		if k < len(spec) && spec[k].Kind == lexis.Ident {
			return spec[k].Text
		}
		return ""
	}
	if word(1) == "as" {
		switch {
		case len(spec) == 2:
			return "as", true // `type as`: a type named as
		case len(spec) == 3:
			return "", false // `type as Y`: the value `type`, bound as Y
		case word(2) == "as":
			return word(3), word(3) != "" // `type as as Y`
		}
		return "", false
	}
	if len(spec) >= 4 && word(2) == "as" {
		return word(3), word(3) != ""
	}
	return word(1), word(1) != ""
}

// gqlTypeAliasHeadRe: a line that starts a type alias or an interface, so a name after it is in type position.
var gqlTypeAliasHeadRe = regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:type\s+[\w$]+[^=]*=|interface\s)\s*`)

// valueReference says the name stands in value position somewhere in the code: not in the head of a type
// alias or interface, and not after a type-only operator (`as`, `extends`, `<`, `|`, `&`). An object key
// (`{ mutation: X }`) is a value: a document constant or a hook is never a type.
func valueReference(body, name string) bool {
	for _, line := range strings.Split(body, "\n") {
		for from := 0; ; {
			i := strings.Index(line[from:], name)
			if i < 0 {
				break
			}
			i += from
			end := i + len(name)
			from = end
			if i > 0 && isWordByte(line[i-1]) || end < len(line) && isWordByte(line[end]) {
				continue
			}
			prefix := line[:i]
			if gqlTypeAliasHeadRe.MatchString(prefix) {
				continue
			}
			trim := strings.TrimRight(prefix, " \t")
			if strings.HasSuffix(trim, ":") {
				return true
			}
			if typePosRe.MatchString(trim) || declBeforeRe.MatchString(prefix) {
				continue
			}
			return true
		}
	}
	return false
}

// uses finds, in the code of one file, the identifiers that stand for an operation of the index:
// `<Name>Document` and the hooks `use<Name>[Lazy|Suspense]<Kind>`. The identifier must be imported by name,
// stand in code (not a comment or a string) and in a value position: a type (`Model<ProductDocument>`), a
// declaration, an import and a construction (`new CreateDocument()`) are no use. The ambiguous ones are
// returned apart.
func (gi *gqlIndex) uses(f *lexis.File, file string) (found []gqlUse, ambiguous []gqlUse) {
	if len(gi.byName) == 0 || gi.docRe == nil && gi.hookRe == nil || f == nil {
		return nil, nil
	}
	imported := importedNames(f)
	if len(imported) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	for li, line := range strings.Split(liveText(f), "\n") {
		try := func(re *regexp.Regexp, isHook bool) {
			if re == nil {
				return
			}
			for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
				ident := line[m[0]:m[1]]
				if !imported[ident] || declBeforeRe.MatchString(line[:m[0]]) {
					continue
				}
				prefix := strings.TrimRight(line[:m[0]], " \t")
				if typePosRe.MatchString(prefix) || strings.HasSuffix(prefix, "new") || gqlTypeAliasHeadRe.MatchString(prefix) {
					continue
				}
				name, kind := line[m[2]:m[3]], ""
				if isHook {
					kind = gi.kinds[line[m[4]:m[5]]]
				} else if strings.HasPrefix(strings.TrimLeft(line[m[1]:], " \t"), "(") {
					continue // a document constant is passed, never called
				}
				key := ident + "\x00" + strconv.Itoa(li)
				if seen[key] {
					continue
				}
				seen[key] = true
				def, amb := gi.resolve(name, kind)
				switch {
				case amb:
					ambiguous = append(ambiguous, gqlUse{line: li + 1, name: name})
				case def != nil && !(def.file == file && allDefsIn(gi, name, file)):
					found = append(found, gqlUse{line: li + 1, name: name, def: def})
				}
			}
		}
		try(gi.docRe, false)
		try(gi.hookRe, true)
	}
	return found, ambiguous
}

// allDefsIn says every document that defines the name is the file itself (its own calls are stated there).
func allDefsIn(gi *gqlIndex, name, file string) bool {
	for _, d := range gi.byName[name] {
		if d.file != file {
			return false
		}
	}
	return true
}

// clientOperationFacts adds, to a file that holds client GraphQL operations, one calls_endpoint fact for
// each root field: QUERY /field, the endpoint a resolver of that name produces. The fact is a call of the
// file, resolved like any other call (linked to the endpoint something serves; an endpoint nothing serves
// is what every unmatched call is). A caller file that uses an operation defined elsewhere (its Document
// constant, its codegen hook) gets the calls of that operation, at the line of the use.
func (g *Graph) clientOperationFacts(file string, covered map[string]bool, files []fileFacts, idx map[string]int, seen map[string]bool, gi *gqlIndex) []fileFacts {
	lx := g.lex()
	ext := strings.ToLower(path.Ext(file))
	if gi == nil || len(lx.Calls.GraphQLDocuments.Operations) == 0 {
		return files
	}
	var lines []string
	add := func(key, method, field string, line int, note, reason string) {
		if seen[key] {
			return
		}
		seen[key] = true
		i, hasFacts := idx[file]
		if !hasFacts {
			if !covered[file] {
				return
			}
			files = append(files, fileFacts{filePath: file})
			i = len(files) - 1
			idx[file] = i
		}
		text := ""
		if line >= 1 && line <= len(lines) {
			text = clipText(strings.TrimSpace(lines[line-1]))
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "calls_endpoint", FromType: "provider", Method: method, Target: "/" + field,
			Origin: callSiteOrigin, Line: line, EvidenceText: text, Confidence: 1.0, Note: note, Reason: reason,
		})
	}
	if ops := gi.ops[file]; len(ops) > 0 {
		src, _ := g.readSourceForConfig(file)
		lines = strings.Split(src, "\n")
		for _, op := range ops {
			add(file+"\x00gql\x00"+itoa(op.Line)+"\x00"+op.Method+"\x00"+op.Field, op.Method, op.Field, op.Line, "client GraphQL operation", "")
		}
	}
	if !containsStr(lx.Calls.GraphQLDocuments.CodeExts, ext) {
		return files
	}
	src, ok := g.gqlSource(file)
	if !ok || (!strings.Contains(src, lx.Calls.GraphQLDocuments.DocumentSuffix) && !strings.Contains(src, lx.Calls.GraphQLDocuments.HookPrefix)) {
		return files
	}
	g.gqlUsePass = true
	if g.gqlExamined == nil {
		g.gqlExamined = map[string]bool{}
	}
	g.gqlExamined[file] = true
	found, ambiguous := gi.uses(g.codeFile(file), file)
	lines = strings.Split(src, "\n")
	for _, u := range found {
		for _, f := range u.def.fields {
			add(file+"\x00gqluse\x00"+itoa(u.line)+"\x00"+u.def.method+"\x00"+f, u.def.method, f, u.line, "client GraphQL operation "+u.name+" (defined in "+u.def.file+")", gqlUseReason+u.def.method+" /"+f)
		}
	}
	for _, u := range ambiguous {
		g.note(Disposition{File: file, Line: u.line, Kind: "calls_endpoint", Origin: OriginConfig, Stage: StageInject,
			Outcome: OutcomeDropped, Code: CodeAddGQLAmbiguous,
			Detail: "the operation " + u.name + " is defined by several documents with different root fields"})
	}
	return files
}

// gqlUseReason marks the calls derived from the use of an operation defined elsewhere (a Document constant,
// a codegen hook); the rest of the reason says which call.
const gqlUseReason = "gql-use:"

// gqlFieldReason marks the endpoint rows of a code-first server field: the field is declared by this file
// but only a builder the file imports makes it one, so the row is judged again whenever the pass runs.
const gqlFieldReason = "gql-field:"

// withdrawStaleClientOpUses withdraws what an earlier resolve derived from the use of an operation and this
// one no longer does: the document changed its root field, became ambiguous or is gone, and the caller file
// (which is not read again for it) still holds the old row. Only files this resolve examined are judged,
// and only when the pass ran at all.
func (g *Graph) withdrawStaleClientOpUses(domainKey string, revisionID int64, files []fileFacts) error {
	ran, examined, keep := g.gqlUsePass, g.gqlExamined, g.gqlKeep
	g.gqlUsePass, g.gqlExamined, g.gqlKeep = false, nil, nil
	if !ran || len(examined) == 0 || g.resolveRole == store.DepsExtractionRole {
		return nil
	}
	current := map[string]bool{}
	for _, ff := range files {
		for _, f := range ff.facts {
			if f.Kind == "calls_endpoint" && f.Origin == callSiteOrigin && strings.HasPrefix(f.Reason, gqlUseReason) ||
				f.Kind == "endpoint" && f.Origin == configUseOrigin && strings.HasPrefix(f.Reason, gqlFieldReason) {
				current[ff.filePath+"\x00"+itoa(f.Line)+"\x00"+f.Reason] = true
			}
		}
	}
	var rows []store.EvidenceRow
	for _, marker := range []string{gqlUseReason, gqlFieldReason} {
		got, err := g.store.ListLiveEdgeEvidenceMarked(`"derived":"`+marker, ":"+domainKey+":")
		if err != nil {
			return err
		}
		rows = append(rows, got...)
	}
	var stale []int64
	touched := map[string]bool{}
	for _, r := range rows {
		if !examined[r.FilePath] {
			continue
		}
		var a struct {
			Derived string `json:"derived"`
		}
		if json.Unmarshal([]byte(r.Assertion), &a) != nil {
			continue
		}
		if keep[r.FilePath] && strings.HasPrefix(a.Derived, gqlFieldReason) {
			// a file whose fields hang on an import this resolve could not name keeps those field rows, also
			// through the replacement a structural run makes of what the file asserts; the rows derived from
			// the use of a client operation are still judged
			if g.det != nil {
				g.det.evidenceByFile[r.FilePath] = append(g.det.evidenceByFile[r.FilePath], r.EvidenceID)
			}
			continue
		}
		if current[r.FilePath+"\x00"+itoa(r.LineStart)+"\x00"+a.Derived] {
			continue
		}
		stale = append(stale, r.EvidenceID)
		touched[r.FilePath] = true
	}
	if len(stale) == 0 {
		return nil
	}
	if _, err := g.store.SupersedeEvidenceByIDs(stale, revisionID, "what this row was derived from changed"); err != nil {
		return err
	}
	var fs []string
	for f := range touched {
		fs = append(fs, f)
	}
	sort.Strings(fs)
	_, _, err := g.store.RetireUnbackedByFiles(domainKey, fs, revisionID)
	return err
}

// graphQLOperationName says a calls_service target is the name of a GraphQL operation the call-site file
// itself deals with, not a service. A name the graph knows as a service, alias or configured host is a
// service whatever a document says (resolves). Otherwise the operation (the target, or the target without
// its codegen form: `<Name>Document`, `use<Name>[Lazy|Suspense]<Kind>`) must be defined in a document of the
// index of this resolve, and either the target is itself a codegen form or the file defines the operation,
// imports it by name or uses a name derived from it. A name that only some other file's document defines is
// no evidence about this file.
func (g *Graph) graphQLOperationName(file, name string, resolves func(string) bool) (reason string, ok bool) {
	gi := g.gqlIdx
	if gi == nil || name == "" || !peerPascalRe.MatchString(name) && !gqlHookShaped(g.lex().Calls.GraphQLDocuments, name) {
		return "", false
	}
	if resolves != nil && resolves(name) {
		return "", false
	}
	cfg := g.lex().Calls.GraphQLDocuments
	base, derived := gqlBaseName(cfg, name)
	if len(gi.byName[base]) == 0 {
		return "", false
	}
	for _, d := range gi.byName[base] {
		if d.file == file {
			return "the file defines the GraphQL operation " + base, true
		}
	}
	f := g.codeFile(file)
	if f == nil {
		return "", false
	}
	imported := importedNames(f)
	body := bindingStmtRe.ReplaceAllString(liveText(f), "")
	if derived {
		// the target is a generated name: the file must import it as a value and use it as one
		if imported[name] && valueReference(body, name) {
			return "the file imports and uses " + name + ", the code generated for the GraphQL operation " + base, true
		}
	} else if imported[base] {
		return "the file imports the GraphQL operation " + base, true
	}
	// a value use of the generated document or hook (a Document constant or a hook is never a type, so an
	// object key `{ mutation: XDocument }` counts); a type that merely shares the name (`type R = XQuery`)
	// is no use
	names := make([]string, 0, len(imported))
	for n := range imported {
		names = append(names, n)
	}
	sort.Strings(names) // the name the ledger states is the first, not whichever the map gave
	for _, n := range names {
		if b, d := gqlBaseName(cfg, n); d && b == base && (gqlHookShaped(cfg, n) || cfg.DocumentSuffix != "" && strings.HasSuffix(n, cfg.DocumentSuffix)) && valueReference(body, n) {
			return "the file uses " + n + ", the code generated for the GraphQL operation " + base, true
		}
	}
	found, ambiguous := gi.uses(f, file)
	for _, u := range append(found, ambiguous...) {
		if u.name == base {
			return "the file uses the code generated for the GraphQL operation " + base, true
		}
	}
	return "", false
}

// gqlHookShaped says a name is a codegen hook (`use<Name>Query`): it starts with a lower-case prefix, so the
// PascalCase test alone would pass it by.
func gqlHookShaped(cfg lexicon.GraphQLDocuments, name string) bool {
	return cfg.HookPrefix != "" && strings.HasPrefix(name, cfg.HookPrefix) && len(name) > len(cfg.HookPrefix)
}

// gqlBaseName strips the codegen form from a name: `ListWidgetsDocument` and `useListWidgetsLazyQuery` are
// ListWidgets. derived says something was stripped.
func gqlBaseName(cfg lexicon.GraphQLDocuments, name string) (string, bool) {
	if cfg.DocumentSuffix != "" && strings.HasSuffix(name, cfg.DocumentSuffix) && len(name) > len(cfg.DocumentSuffix) {
		return strings.TrimSuffix(name, cfg.DocumentSuffix), true
	}
	if gqlHookShaped(cfg, name) {
		rest := strings.TrimPrefix(name, cfg.HookPrefix)
		for k := range cfg.KindSuffixes {
			if strings.HasSuffix(rest, k) && len(rest) > len(k) {
				rest = strings.TrimSuffix(rest, k)
				for _, m := range cfg.HookModifiers {
					if strings.HasSuffix(rest, m) && len(rest) > len(m) {
						rest = strings.TrimSuffix(rest, m)
						break
					}
				}
				return rest, true
			}
		}
	}
	return name, false
}
