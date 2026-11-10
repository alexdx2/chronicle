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
	var lines []string
	res := lex.Scan(src, lex.FamilyFor(path))
	for _, l := range res.Lines {
		lines = append(lines, l.Code)
	}
	switch ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return jsModuleImports(strings.Join(lines, "\n"))
	case ".py":
		return pyModuleImports(lines)
	case ".go":
		return goModuleImports(lines)
	case ".java", ".kt", ".kts", ".scala":
		return jvmModuleImports(lines)
	case ".cs":
		return csModuleImports(lines)
	case ".rs":
		return rsModuleImports(lines)
	}
	return nil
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
	kind byte // 'i' identifier, 's' string, 't' template, 'p' punctuation
	val  string
}

func jsTokens(code string) []jsTok {
	var out []jsTok
	n := len(code)
	for i := 0; i < n; {
		c := code[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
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
			if c == '`' {
				out = append(out, jsTok{'t', ""})
			} else if j < n && code[j] == c {
				out = append(out, jsTok{'s', code[i+1 : j]})
			} else {
				out = append(out, jsTok{'p', string(c)}) // an apostrophe, not a string
				j = i
			}
			i = j + 1
		case c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= '0' && c <= '9':
			j := i
			for j < n && (code[j] == '_' || code[j] == '$' || (code[j] >= 'a' && code[j] <= 'z') || (code[j] >= 'A' && code[j] <= 'Z') || (code[j] >= '0' && code[j] <= '9')) {
				j++
			}
			out = append(out, jsTok{'i', code[i:j]})
			i = j
		default:
			out = append(out, jsTok{'p', string(c)})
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
	for i, t := range toks {
		if t.kind != 'i' || (at(i-1).kind == 'p' && at(i-1).val == ".") {
			continue
		}
		switch t.val {
		case "import":
			switch n := at(i + 1); {
			case n.kind == 's':
				out = append(out, n.val)
			case n.kind == 'p' && n.val == "(" && at(i+2).kind == 's':
				out = append(out, at(i+2).val)
			default:
				if s, ok := clauseFrom(i + 1); ok {
					out = append(out, s)
				}
			}
		case "export":
			if n := at(i + 1); n.kind == 'p' && (n.val == "{" || n.val == "*") {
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
	csAliasRe  = regexp.MustCompile(`^\s*(?:global\s+)?using\s+\w+\s*=\s*([A-Za-z_][\w.]*)\s*;`)
	rsUseRe    = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?use\s+([A-Za-z_][\w]*(?:::[A-Za-z_]\w*)*)`)
	rsExternRe = regexp.MustCompile(`^\s*extern\s+crate\s+([A-Za-z_]\w*)`)
	goPathRe   = regexp.MustCompile("[\"`]([^\"`]+)[\"`]")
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

func goModuleImports(lines []string) []string {
	var out []string
	inBlock := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		switch {
		case inBlock:
			if strings.HasPrefix(t, ")") {
				inBlock = false
				continue
			}
			if m := goPathRe.FindStringSubmatch(t); m != nil {
				out = append(out, m[1])
			}
		case strings.HasPrefix(t, "import ("), t == "import(":
			inBlock = true
			if m := goPathRe.FindStringSubmatch(strings.TrimPrefix(t, "import")); m != nil {
				out = append(out, m[1])
			}
		case strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "import\t"):
			if m := goPathRe.FindStringSubmatch(t); m != nil {
				out = append(out, m[1])
			}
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
	var out []string
	for _, ln := range lines {
		if m := rsExternRe.FindStringSubmatch(ln); m != nil {
			out = append(out, m[1])
			continue
		}
		if m := rsUseRe.FindStringSubmatch(ln); m != nil {
			p := m[1]
			switch strings.SplitN(p, "::", 2)[0] {
			case "crate", "self", "super":
				continue
			}
			out = append(out, strings.ReplaceAll(p, "::", "."))
		}
	}
	return out
}
