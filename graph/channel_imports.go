package graph

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/alexdx2/chronicle-core/extract/ast"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// moduleImports returns the MODULE PATHS a code file imports. How each
// language family is read:
//
//   - JavaScript / TypeScript (.ts .tsx .js .jsx .mjs .cjs .mts .cts): from the
//     tree-sitter parse (ast.ModuleSpecifiers) — the source of every import
//     statement and export-from, and the string argument of every require(…)
//     and dynamic import(…) call. TSX grammar for .tsx/.jsx and plain
//     JavaScript, TypeScript grammar for .ts/.mts/.cts. Specifiers are kept as
//     written, relative ones included (the classifier ignores them).
//   - Go: the import declarations of the Go parser (go/parser, imports only).
//   - Python: the repository lexer blanks comments and docstrings, then
//     `import a, b as c` and `from a.b import …` are matched at line start;
//     relative modules and imported NAMES (`from app import events` yields
//     `app`) are never returned.
//   - Java, Kotlin, Scala: lexer (comments blanked), string contents masked
//     (text blocks, raw strings), then `import [static] a.b.C` lines.
//   - C#: the same, with verbatim strings (@"…", $@"…", @$"…") masked, then
//     `using [static] A.B;` and the right side of `using K = A.B;`.
//   - Rust: the same, with raw and multi-line strings masked, then `use` and
//     `extern crate`; crate/self/super and modules of the same crate excluded.
//
// In every family a comment, a string, a template literal, an object key
// (`from: 'x'`), JSX text or a line of prose never names a module. A file of
// any other extension imports nothing.
func moduleImports(path string, src []byte) []string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".tsx", ".jsx", ".js", ".mjs", ".cjs":
		return ast.ModuleSpecifiers(src, true)
	case ".ts", ".mts", ".cts":
		return ast.ModuleSpecifiers(src, false)
	case ".go":
		return goModuleImports(src)
	}
	if lexicon.Default().IsRazorFile(path) {
		return razorModuleImports(src)
	}
	lines := commentFreeLines(path, src)
	switch ext {
	case ".py":
		return pyModuleImports(lines)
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
// can never look like a statement. verbatim: C# @"…", $@"…" and @$"…" (""
// escapes); rust: r#"…"#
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
		case verbatim && (has(i, `@"`) || has(i, `@$"`)):
			open := i + 2
			if b[i+1] == '$' {
				open++
			}
			j := open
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
			blank(open, j)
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

// goModuleImports reads the import declarations with the Go parser (imports
// only: they precede every other declaration), so a path that is only a string
// elsewhere in the file (a variable, a raw string) is not one.
func goModuleImports(src []byte) []string {
	f, _ := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	if f == nil {
		return nil
	}
	var out []string
	for _, imp := range f.Imports {
		if imp.Path == nil {
			continue
		}
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p != "" {
			out = append(out, p)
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

var (
	razorCommentRe = regexp.MustCompile(`(?s)@\*.*?\*@`)
	razorUsingRe   = regexp.MustCompile(`^\s*@using\s+(?:static\s+)?(?:\w+\s*=\s*)?([A-Za-z_][\w.]*)\s*;?\s*$`)
)

// razorModuleImports reads the `@using X` lines of a Razor file (a Blazor component, a Razor view) outside its
// @* comments *@: they are the imports a C# file states with `using X;`.
func razorModuleImports(src []byte) []string {
	var out []string
	for _, ln := range strings.Split(razorCommentRe.ReplaceAllString(string(src), ""), "\n") {
		if m := razorUsingRe.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil {
			out = append(out, m[1])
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

// commentFreeLines returns the lines of src with every comment byte blanked
// (same length, '\r' kept). In a Python file a triple-quoted string is a
// docstring and is blanked too: an `import x` in it is prose.
func commentFreeLines(path string, src []byte) []string {
	f := lexis.ScanLex(path, src, nil)
	code := f.Masked()
	if f.Family == "python" {
		for _, s := range f.Strs {
			if s.Quote == `"""` || s.Quote == `'''` {
				for k := s.Off; k < s.End && k < len(code); k++ {
					if code[k] != '\n' && code[k] != '\r' {
						code[k] = ' '
					}
				}
			}
		}
	}
	if len(code) == 0 {
		return nil
	}
	lines := strings.Split(string(code), "\n")
	if code[len(code)-1] == '\n' {
		lines = lines[:len(lines)-1]
	}
	return lines
}
