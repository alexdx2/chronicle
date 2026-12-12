package graph

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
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
}

// hole stands, in a template body, for a `${...}` interpolation.
const gqlHole = '\x01'

type gqlParser struct {
	s    string
	i    int
	line int
	ops  map[string]string
	skip map[string]bool
	out  []ClientOp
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
			p.selection("QUERY")
		case isGQLNameStart(c):
			w := p.name()
			if m, ok := p.ops[w]; ok {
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
			p.name()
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
				p.out = append(p.out, ClientOp{Method: method, Field: field, Line: line})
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
func graphQLTemplates(src string, tags []string) []gqlTemplate {
	if len(tags) == 0 || !strings.Contains(src, "`") {
		return nil
	}
	alt := make([]string, len(tags))
	for i, t := range tags {
		alt[i] = regexp.QuoteMeta(t)
	}
	re := regexp.MustCompile("(?:^|[\\s=(,\\[{}:;!&|?+*<>])(?:" + strings.Join(alt, "|") + ")\\s*(?:<[^`>()]*>)?\\s*(?:\\(\\s*)?`")
	var out []gqlTemplate
	pos := 0
	for pos < len(src) {
		m := re.FindStringIndex(src[pos:])
		if m == nil {
			break
		}
		start, end := pos+m[0], pos+m[1] // end is just past the backtick
		ls := strings.LastIndexByte(src[:start+1], '\n') + 1
		if lead := strings.TrimSpace(src[ls:start]); strings.HasPrefix(lead, "//") || strings.HasPrefix(lead, "*") || strings.HasPrefix(lead, "/*") {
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
func clientOperations(lx *lexicon.Lexicon, file, src string) []ClientOp {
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
		for _, t := range graphQLTemplates(src, cfg.Tags) {
			out = append(out, ParseClientOperations(t.body, t.line, cfg.Operations, cfg.SkipFields)...)
		}
		return out
	}
	return nil
}

// clientOperationFacts adds, to a file that holds client GraphQL operations, one calls_endpoint fact for
// each root field: QUERY /field, the endpoint a resolver of that name produces. The fact is a call of the
// file, resolved like any other call (linked to the endpoint something serves; an endpoint nothing serves
// is what every unmatched call is).
func (g *Graph) clientOperationFacts(file string, covered map[string]bool, files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	lx := g.lex()
	cfg := lx.Calls.GraphQLDocuments
	ext := strings.ToLower(path.Ext(file))
	if !containsStr(cfg.DocExts, ext) && !containsStr(cfg.CodeExts, ext) {
		return files
	}
	src, ok := g.readSourceForConfig(file)
	if !ok {
		return files
	}
	if code, _ := lx.SourceSkip([]byte(src)); code != "" || lx.IsGenerated(file, src[:minInt(len(src), 2048)]) {
		return files
	}
	ops := clientOperations(lx, file, src)
	if len(ops) == 0 {
		return files
	}
	lines := strings.Split(src, "\n")
	for _, op := range ops {
		key := file + "\x00gql\x00" + itoa(op.Line) + "\x00" + op.Method + "\x00" + op.Field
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
		text := ""
		if op.Line >= 1 && op.Line <= len(lines) {
			text = clipText(strings.TrimSpace(lines[op.Line-1]))
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "calls_endpoint", FromType: "provider", Method: op.Method, Target: "/" + op.Field,
			Origin: callSiteOrigin, Line: op.Line, EvidenceText: text, Confidence: 1.0,
			Note: "client GraphQL operation",
		})
	}
	return files
}
