package graph

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/truth/extract/lex"
)

// moduleImports returns the MODULE PATHS a code file imports, per language
// family. It reads the source through the repository's stateful lexer
// (comments blanked; strings, template literals and docstrings are lexed as
// such), then matches statements of the file's own language only: a comment,
// a docstring, a template literal, an object key (`from: 'x'`) or a line of
// prose never names a module. Relative modules, and imported NAMES
// (`from app import events` yields `app`), are never returned except that the
// JS/TS family keeps relative specifiers as written (the classifier ignores
// them). A file of any other extension imports nothing.
func moduleImports(path string, src []byte) []string {
	ext := strings.ToLower(filepath.Ext(path))
	if isJSFamily(path) {
		// The JS token scan strips comments itself: it knows a regex literal
		// from a division, which the generic lexer does not (a backtick in a
		// regex would open a template to the end of the file).
		return jsModuleImports(string(src))
	}
	var lines []string
	res := lex.Scan(src, lex.FamilyFor(path))
	for _, l := range res.Lines {
		lines = append(lines, l.Code)
	}
	switch ext {
	case ".py":
		return pyModuleImports(lines)
	case ".go":
		return goModuleImports(strings.Join(lines, "\n"))
	case ".java", ".kt", ".kts", ".scala":
		return jvmModuleImports(maskLines(lines, false, false))
	case ".cs":
		return csModuleImports(maskLines(lines, true, false))
	case ".rs":
		src := maskLines(lines, false, true)
		return rsModuleImports(src)
	}
	return nil
}

// maskLines blanks the CONTENTS of string literals (quotes and line structure
// stay) in comment-free code, so a multi-line string — a Java text block, a
// Kotlin raw string, a C# verbatim string, a Rust raw or multi-line string —
// can never look like a statement. verbatim: C# @"…" ("" escapes); rust: r#"…"#
// and strings that span lines.
func maskLines(lines []string, verbatim, rust bool) []string {
	code := strings.Join(lines, "\n")
	b := []byte(code)
	n := len(b)
	blank := func(from, to int) {
		for k := from; k < to && k < n; k++ {
			if b[k] != '\n' && b[k] != '\r' {
				b[k] = ' '
			}
		}
	}
	has := func(i int, p string) bool { return strings.HasPrefix(code[i:], p) }
	for i := 0; i < n; {
		c := b[i]
		switch {
		case rust && c == 'r' && (i == 0 || !isIdentByte(b[i-1])):
			j := i + 1
			for j < n && b[j] == '#' {
				j++
			}
			if j < n && b[j] == '"' {
				hashes := j - (i + 1)
				end := strings.Index(code[j+1:], "\""+strings.Repeat("#", hashes))
				if end < 0 {
					blank(j+1, n)
					return strings.Split(string(b), "\n")
				}
				blank(j+1, j+1+end)
				i = j + 1 + end + 1 + hashes
				continue
			}
			i++
		case has(i, `"""`):
			end := strings.Index(code[i+3:], `"""`)
			if end < 0 {
				blank(i+3, n)
				return strings.Split(string(b), "\n")
			}
			blank(i+3, i+3+end)
			i += 3 + end + 3
		case verbatim && has(i, `@"`):
			j := i + 2
			for j < n {
				if b[j] == '"' {
					if j+1 < n && b[j+1] == '"' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			blank(i+2, j)
			i = j + 1
		case c == '"':
			j := i + 1
			for j < n && b[j] != '"' {
				if b[j] == '\\' {
					j++
				} else if b[j] == '\n' && !rust {
					break
				}
				j++
			}
			if j >= n || b[j] != '"' {
				i++ // unterminated: a stray quote, not a string
				continue
			}
			blank(i+1, j)
			i = j + 1
		case c == '\'':
			// a char literal; in Rust also a lifetime ('a), which is no string
			switch {
			case i+2 < n && b[i+1] == '\\':
				j := i + 2
				for j < n && j < i+12 && b[j] != '\'' && b[j] != '\n' {
					j++
				}
				if j < n && b[j] == '\'' {
					blank(i+1, j)
					i = j + 1
					continue
				}
				i++
			case i+2 < n && b[i+2] == '\'':
				blank(i+1, i+2)
				i += 3
			default:
				i++
			}
		default:
			i++
		}
	}
	return strings.Split(string(b), "\n")
}

func isIdentByte(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// isJSFamily says the file is JavaScript or TypeScript (the local-event set
// applies to it only).
func isJSFamily(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return true
	}
	return false
}

type jsTok struct {
	kind byte // 'i' identifier, 's' string, 't' template / raw string, 'p' punctuation
	val  string
	nl   bool // a newline separates this token from the previous one
}

// regexPrecedingIdents are keywords after which a "/" starts a regex literal.
var regexPrecedingIdents = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true,
	"new": true, "delete": true, "void": true, "throw": true, "case": true, "else": true, "do": true, "yield": true, "await": true}

// regexAllowedAfter says a "/" after the previous token starts a regex literal.
func regexAllowedAfter(prev *jsTok) bool {
	if prev == nil {
		return true
	}
	switch prev.kind {
	case 'p':
		return strings.Contains("(,=:[!&|?{};+-*%~^", prev.val) && prev.val != ""
	case 'i':
		return regexPrecedingIdents[prev.val]
	}
	return false
}

func jsTokens(code string) []jsTok {
	var out []jsTok
	n := len(code)
	nl := false
	add := func(t jsTok) {
		t.nl = nl
		nl = false
		out = append(out, t)
	}
	for i := 0; i < n; {
		c := code[i]
		switch {
		case c == '\n':
			nl = true
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '/' && i+1 < n && code[i+1] == '/':
			for i < n && code[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && code[i+1] == '*':
			end := strings.Index(code[i+2:], "*/")
			if end < 0 {
				i = n
				continue
			}
			if strings.Contains(code[i:i+2+end], "\n") {
				nl = true
			}
			i += 2 + end + 2
		case c == '/' && func() bool {
			var prev *jsTok
			if len(out) > 0 {
				prev = &out[len(out)-1]
			}
			return regexAllowedAfter(prev)
		}():
			// regex literal: up to the closing unescaped "/" outside a class
			j, inClass, ok := i+1, false, false
			for ; j < n && code[j] != '\n'; j++ {
				if code[j] == '\\' {
					j++
					continue
				}
				if code[j] == '[' {
					inClass = true
				} else if code[j] == ']' {
					inClass = false
				} else if code[j] == '/' && !inClass {
					ok = true
					break
				}
			}
			if ok {
				add(jsTok{kind: 'r'})
				i = j + 1
			} else {
				add(jsTok{kind: 'p', val: "/"})
				i++
			}
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for j < n && code[j] != c {
				if code[j] == '\\' {
					j++
				} else if code[j] == '\n' && c != '`' {
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			switch {
			case j < n && code[j] == c && c == '`':
				add(jsTok{kind: 't', val: code[i+1 : j]})
			case j < n && code[j] == c:
				add(jsTok{kind: 's', val: code[i+1 : j]})
			default:
				add(jsTok{kind: 'p', val: string(c)}) // an apostrophe, not a string
				j = i
			}
			i = j + 1
		case c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= '0' && c <= '9':
			j := i
			for j < n && (code[j] == '_' || code[j] == '$' || (code[j] >= 'a' && code[j] <= 'z') || (code[j] >= 'A' && code[j] <= 'Z') || (code[j] >= '0' && code[j] <= '9')) {
				j++
			}
			add(jsTok{kind: 'i', val: code[i:j]})
			i = j
		default:
			add(jsTok{kind: 'p', val: string(c)})
			i++
		}
	}
	return out
}

func jsModuleImports(code string) []string {
	toks := jsTokens(code)
	var out []string
	at := func(i int) jsTok {
		if i < 0 || i >= len(toks) {
			return jsTok{}
		}
		return toks[i]
	}
	// clauseFrom scans an import/export clause (names, braces, commas, *) for
	// `from '<spec>'`.
	clauseFrom := func(i int) (string, bool) {
		for j := i; j < len(toks); j++ {
			t := toks[j]
			switch {
			case t.kind == 'i' && t.val == "from" && at(j+1).kind == 's':
				return at(j + 1).val, true
			case t.kind == 'i', t.kind == 'p' && (t.val == "{" || t.val == "}" || t.val == "," || t.val == "*"):
			default:
				return "", false
			}
		}
		return "", false
	}
	// A static import/export-from is a statement of the module: at brace
	// depth 0, at the start of the file, after ";" or "}", or on a new line
	// after a finished statement. Text inside a JSX element is never one.
	depth := 0
	statementStart := func(i int) bool {
		if depth != 0 {
			return false
		}
		if i == 0 {
			return true
		}
		p := toks[i-1]
		if p.kind == 'p' && (p.val == ";" || p.val == "}") {
			return true
		}
		return toks[i].nl && (p.kind == 's' || p.kind == 'i' || (p.kind == 'p' && p.val == ")"))
	}
	for i, t := range toks {
		if t.kind == 'p' && t.val == "{" {
			depth++
		} else if t.kind == 'p' && t.val == "}" && depth > 0 {
			depth--
		}
		if t.kind != 'i' || (at(i-1).kind == 'p' && at(i-1).val == ".") {
			continue
		}
		switch t.val {
		case "import":
			switch n := at(i + 1); {
			case n.kind == 'p' && n.val == "(" && at(i+2).kind == 's':
				out = append(out, at(i+2).val)
			case !statementStart(i):
			case n.kind == 's':
				out = append(out, n.val)
			default:
				if s, ok := clauseFrom(i + 1); ok {
					out = append(out, s)
				}
			}
		case "export":
			if n := at(i + 1); statementStart(i) && n.kind == 'p' && (n.val == "{" || n.val == "*") {
				if s, ok := clauseFrom(i + 1); ok {
					out = append(out, s)
				}
			}
		case "require":
			if at(i+1).kind == 'p' && at(i+1).val == "(" && at(i+2).kind == 's' {
				out = append(out, at(i+2).val)
			}
		}
	}
	return out
}

var (
	pyImportRe = regexp.MustCompile(`^\s*import\s+([A-Za-z_][\w.]*(?:\s+as\s+\w+)?(?:\s*,\s*[A-Za-z_][\w.]*(?:\s+as\s+\w+)?)*)\s*$`)
	pyFromRe   = regexp.MustCompile(`^\s*from\s+([A-Za-z_][\w.]*)\s+import\b`)
	jvmRe      = regexp.MustCompile(`^\s*import\s+(?:static\s+)?([A-Za-z_][\w.]*)`)
	csUsingRe  = regexp.MustCompile(`^\s*(?:global\s+)?using\s+(?:static\s+)?([A-Za-z_][\w.]*)\s*;`)
	csAliasRe  = regexp.MustCompile(`^\s*(?:global\s+)?using\s+\w+\s*=\s*([A-Za-z_][\w.]*)[^;]*;`)
	rsUseRe    = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?use\s+(?:::)?([A-Za-z_][\w]*(?:::[A-Za-z_]\w*)*)`)
	rsExternRe = regexp.MustCompile(`^\s*extern\s+crate\s+([A-Za-z_]\w*)`)
	rsModRe    = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_]\w*)`)
)

func pyModuleImports(lines []string) []string {
	var out []string
	for _, ln := range lines {
		if m := pyFromRe.FindStringSubmatch(ln); m != nil {
			out = append(out, m[1])
			continue
		}
		if m := pyImportRe.FindStringSubmatch(ln); m != nil {
			for _, part := range strings.Split(m[1], ",") {
				if f := strings.Fields(part); len(f) > 0 {
					out = append(out, f[0])
				}
			}
		}
	}
	return out
}

// goModuleImports reads the import statements as tokens, so a path that is
// only a string elsewhere in the file (a variable, a raw string) is not one.
func goModuleImports(code string) []string {
	toks := jsTokens(code)
	var out []string
	isPath := func(t jsTok) bool { return t.kind == 's' || t.kind == 't' }
	for i := 0; i < len(toks); i++ {
		if toks[i].kind != 'i' || toks[i].val != "import" {
			continue
		}
		j := i + 1
		if j < len(toks) && toks[j].kind == 'p' && toks[j].val == "(" {
			for j++; j < len(toks) && !(toks[j].kind == 'p' && toks[j].val == ")"); j++ {
				if isPath(toks[j]) {
					out = append(out, toks[j].val)
				}
			}
			i = j
			continue
		}
		if j < len(toks) && !isPath(toks[j]) { // an alias: n, _ or .
			j++
		}
		if j < len(toks) && isPath(toks[j]) {
			out = append(out, toks[j].val)
			i = j
		}
	}
	return out
}

func jvmModuleImports(lines []string) []string {
	var out []string
	for _, ln := range lines {
		if m := jvmRe.FindStringSubmatch(ln); m != nil {
			out = append(out, strings.TrimRight(m[1], "."))
		}
	}
	return out
}

func csModuleImports(lines []string) []string {
	var out []string
	for _, ln := range lines {
		if m := csUsingRe.FindStringSubmatch(ln); m != nil {
			out = append(out, m[1])
		} else if m := csAliasRe.FindStringSubmatch(ln); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

func rsModuleImports(lines []string) []string {
	mods := map[string]bool{} // a module of this crate shadows a crate of the same name
	for _, ln := range lines {
		if m := rsModRe.FindStringSubmatch(ln); m != nil {
			mods[m[1]] = true
		}
	}
	var out []string
	for _, ln := range lines {
		if m := rsExternRe.FindStringSubmatch(ln); m != nil {
			out = append(out, m[1])
			continue
		}
		if m := rsUseRe.FindStringSubmatch(ln); m != nil {
			p := m[1]
			first := strings.SplitN(p, "::", 2)[0]
			switch first {
			case "crate", "self", "super":
				continue
			}
			if mods[first] {
				continue
			}
			out = append(out, strings.ReplaceAll(p, "::", "."))
		}
	}
	return out
}
