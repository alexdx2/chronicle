package lexis

import (
	"bytes"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

type lexer struct {
	f   *File
	src []byte
	n   int
	syn lexicon.Syntax
	fam string
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}
func isIdentByte(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

func (l *lexer) has(i int, s string) bool {
	return i+len(s) <= l.n && string(l.src[i:i+len(s)]) == s
}

func (l *lexer) blank(a, b int) {
	if b > l.n {
		b = l.n
	}
	for k := a; k < b; k++ {
		l.f.Mask[k] = true
	}
}

func (l *lexer) add(kind TokKind, a, b int) {
	l.f.Toks = append(l.f.Toks, Tok{Kind: kind, Off: a, End: b, Line: l.f.LineOf(a), Text: string(l.src[a:b]), Str: -1})
}

// comment returns the end offset of a comment that opens at i, or i when none does.
func (l *lexer) comment(i int) int {
	for _, b := range l.syn.Block {
		if !l.has(i, b[0]) {
			continue
		}
		if b[0] == "=begin" && !(i == 0 || l.src[i-1] == '\n') {
			continue
		}
		depth := 1
		j := i + len(b[0])
		for j < l.n {
			switch {
			case l.syn.Nested && l.has(j, b[0]):
				depth++
				j += len(b[0])
			case l.has(j, b[1]):
				depth--
				j += len(b[1])
				if depth == 0 {
					if b[1] == "=end" { // the rest of the =end line
						for j < l.n && l.src[j] != '\n' {
							j++
						}
					}
					return j
				}
			default:
				j++
			}
		}
		return l.n // unterminated: the rest of the file
	}
	for _, op := range l.syn.Line {
		if !l.has(i, op) {
			continue
		}
		if l.syn.AttrOpener != "" && op == string(l.syn.AttrOpener[0]) && l.has(i, l.syn.AttrOpener) {
			continue
		}
		if l.syn.HashNeedsSpace && i > 0 && l.src[i-1] != ' ' && l.src[i-1] != '\t' && l.src[i-1] != '\n' {
			continue
		}
		j := i
		for j < l.n && l.src[j] != '\n' {
			j++
		}
		return j
	}
	return i
}

func (l *lexer) run() {
	for i := 0; i < l.n; {
		c := l.src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
			continue
		}
		if e := l.comment(i); e > i {
			l.blank(i, e)
			i = e
			continue
		}
		if e, ok := l.str(i); ok {
			i = e
			continue
		}
		switch {
		case isIdentStart(c):
			j := i + 1
			for j < l.n && isIdentByte(l.src[j]) {
				j++
			}
			l.add(Ident, i, j)
			i = j
		case c >= '0' && c <= '9':
			j := i + 1
			for j < l.n && (isIdentByte(l.src[j]) || (l.src[j] == '.' && j+1 < l.n && l.src[j+1] >= '0' && l.src[j+1] <= '9')) {
				j++
			}
			l.add(Num, i, j)
			i = j
		default:
			if i+1 < l.n {
				switch two := string(l.src[i : i+2]); two {
				case "::", "->", "=>", ":=", "?.", "==", "!=", "<=", ">=", "&&", "||", "++":
					l.add(Op, i, i+2)
					i += 2
					continue
				}
			}
			l.add(Punct, i, i+1)
			i++
		}
	}
}

// backtickString says the family has backtick strings.
func (l *lexer) backtickString() bool {
	switch l.fam {
	case "clike", "dollar", "ruby", "php":
		return true
	}
	return false
}

// str reads a string literal that starts at i (prefix included) and appends
// its token; ok is false when none starts there.
func (l *lexer) str(i int) (end int, ok bool) {
	c := l.src[i]
	prevIdent := i > 0 && isIdentByte(l.src[i-1])
	q := i // offset of the opening quote
	raw, verbatim, interp := false, false, ""
	hashes := 0
	switch l.fam {
	case "python":
		if !prevIdent && isIdentStart(c) {
			j := i
			for j < l.n && j < i+2 && strings.IndexByte("rRbBuUfF", l.src[j]) >= 0 {
				j++
			}
			if j > i && j < l.n && (l.src[j] == '"' || l.src[j] == '\'') {
				pre := strings.ToLower(string(l.src[i:j]))
				raw = strings.Contains(pre, "r")
				if strings.Contains(pre, "f") {
					interp = "brace"
				}
				q = j
			}
		}
	case "csharp":
		j := i
		for j < l.n && j < i+2 && (l.src[j] == '$' || l.src[j] == '@') {
			j++
		}
		if j > i && j < l.n && l.src[j] == '"' && !prevIdent {
			pre := string(l.src[i:j])
			verbatim = strings.Contains(pre, "@")
			if strings.Contains(pre, "$") {
				interp = "brace"
			}
			q = j
		}
	case "rust":
		if !prevIdent && (c == 'r' || c == 'b') {
			j := i
			if l.src[j] == 'b' {
				j++
			}
			if j < l.n && l.src[j] == 'r' {
				j++
				h := j
				for h < l.n && l.src[h] == '#' {
					h++
				}
				if h < l.n && l.src[h] == '"' {
					raw, hashes, q = true, h-j, h
				}
			} else if j == i+1 && j < l.n && (l.src[j] == '"' || l.src[j] == '\'') { // b"..." b'x'
				q = j
			}
		}
	}
	if l.fam == lexicon.FallbackFamily {
		// the quotes the lexicon lists; a single quote that follows a word byte is no opener (`don't`, a prime), and
		// no string runs past its line (a quote that does not close on its line is read as a plain byte)
		listed, word := false, false
		for _, q := range l.syn.Strings {
			listed = listed || len(q) == 1 && q[0] == c
		}
		for _, q := range l.syn.WordQuotes {
			word = word || len(q) == 1 && q[0] == c
		}
		if !listed || word && prevIdent {
			return i, false
		}
	} else if q == i && !(c == '"' || c == '\'' || (c == '`' && l.backtickString())) {
		return i, false
	}
	quote := l.src[q]
	// Rust: a lifetime or a char literal.
	if l.fam == "rust" && quote == '\'' && !raw {
		if q+3 < l.n && l.src[q+1] == '\\' {
			j := q + 2
			for j < l.n && l.src[j] != '\'' && l.src[j] != '\n' {
				j++
			}
			if j < l.n && l.src[j] == '\'' {
				return l.finish(i, q, j+1, string(quote), nil), true
			}
		} else if q+2 < l.n && l.src[q+2] == '\'' {
			return l.finish(i, q, q+3, "'", nil), true
		}
		return i, false // lifetime
	}
	if l.fam == "rust" && quote == '"' && raw {
		closer := "\"" + strings.Repeat("#", hashes)
		k := bytes.Index(l.src[q+1:], []byte(closer))
		if k < 0 {
			return i, false
		}
		cs, ce := q+1, q+1+k
		return l.finish(i, q, ce+len(closer), "\"", l.parts(cs, ce, "", false, true, false)), true
	}
	// Triple-quoted.
	triple := false
	if (quote == '"' || (quote == '\'' && l.fam == "python")) && l.has(q, strings.Repeat(string(quote), 3)) {
		switch l.fam {
		case "python", "csharp", "dollar", "clike", "elixir":
			triple = true
		}
	}
	if triple {
		closer := strings.Repeat(string(quote), 3)
		k := bytes.Index(l.src[q+3:], []byte(closer))
		if k < 0 {
			return i, false
		}
		cs, ce := q+3, q+3+k
		form := interp
		if form == "" {
			form = l.syn.Interp[string(quote)]
		}
		return l.finish(i, q, ce+3, closer, l.parts(cs, ce, form, l.fam == "python" || l.fam == "csharp", raw, false)), true
	}
	// Single-quoted run.
	esc := !raw && !verbatim
	switch {
	case (l.fam == "hash" || l.fam == "sql") && quote == '\'':
		esc = false
	}
	dbl := verbatim || (l.fam == "sql") // doubled quote is an escaped quote
	multi := quote == '`' || verbatim
	switch l.fam {
	case "ruby", "php", "elixir":
		multi = true
	}
	j := q + 1
	for j < l.n {
		ch := l.src[j]
		if esc && ch == '\\' && j+1 < l.n && (multi || l.src[j+1] != '\n') {
			j += 2
			continue
		}
		if ch == quote {
			if dbl && j+1 < l.n && l.src[j+1] == quote {
				j += 2
				continue
			}
			break
		}
		if ch == '\n' && !multi {
			return i, false
		}
		j++
	}
	if j >= l.n {
		return i, false
	}
	form := interp
	if form == "" {
		form = l.syn.Interp[string(quote)]
	}
	if verbatim && interp == "" {
		form = ""
	}
	return l.finish(i, q, j+1, string(quote), l.parts(q+1, j, form, interp == "brace" && (l.fam == "python" || l.fam == "csharp"), raw, verbatim)), true
}

func (l *lexer) finish(start, q, end int, quote string, parts []StrPart) int {
	if parts == nil {
		cs := q + len(quote)
		ce := end - len(quote)
		if ce < cs {
			ce = cs
		}
		parts = []StrPart{{Lit: string(l.src[cs:ce])}}
	}
	line := l.f.LineOf(start)
	l.f.Strs = append(l.f.Strs, StrLit{Tok: len(l.f.Toks), Off: start, End: end, Line: line, Quote: quote, Parts: parts})
	l.f.Toks = append(l.f.Toks, Tok{Kind: Str, Off: start, End: end, Line: line, Text: string(l.src[start:end]), Str: len(l.f.Strs) - 1})
	return end
}

// parts splits the body src[cs:ce] into literal runs and interpolated expressions.
// form: "" none, dollar_brace, dollar_brace_word (`${x}` and `$x`), hash_brace, brace. doubled: `{{` and `}}` are literal braces.
// verbatimQuote: `""` stands for one quote. raw: no escapes.
func (l *lexer) parts(cs, ce int, form string, doubled, raw, verbatimQuote bool) []StrPart {
	var parts []StrPart
	var lit []byte
	flush := func() {
		if len(lit) > 0 {
			parts = append(parts, StrPart{Lit: string(lit)})
			lit = nil
		}
	}
	simpleDollar := form == "dollar_brace_word" && l.src[cs-1] == '"'
	for k := cs; k < ce; {
		ch := l.src[k]
		switch {
		case ch == '\\' && !raw && !verbatimQuote && k+1 < ce:
			switch l.src[k+1] {
			case 'n':
				lit = append(lit, '\n')
			case 't':
				lit = append(lit, '\t')
			case 'r':
				lit = append(lit, '\r')
			default:
				lit = append(lit, l.src[k+1])
			}
			k += 2
		case (verbatimQuote || l.fam == "sql") && ch == l.src[cs-1] && k+1 < ce && l.src[k+1] == ch:
			lit = append(lit, ch)
			k += 2
		case (form == "dollar_brace" || form == "dollar_brace_word") && ch == '$' && k+1 < ce && l.src[k+1] == '{':
			e := l.matchBrace(k+1, ce)
			if e < 0 {
				lit = append(lit, ch)
				k++
				continue
			}
			flush()
			parts = append(parts, StrPart{Expr: strings.TrimSpace(string(l.src[k+2 : e])), ExprOff: k + 2, IsExpr: true})
			k = e + 1
		case simpleDollar && ch == '$' && k+1 < ce && isIdentStart(l.src[k+1]) && l.src[k+1] != '$':
			j := k + 1
			for j < ce && isIdentByte(l.src[j]) && l.src[j] != '$' {
				j++
			}
			flush()
			parts = append(parts, StrPart{Expr: string(l.src[k+1 : j]), ExprOff: k + 1, IsExpr: true})
			k = j
		case form == "hash_brace" && ch == '#' && k+1 < ce && l.src[k+1] == '{':
			e := l.matchBrace(k+1, ce)
			if e < 0 {
				lit = append(lit, ch)
				k++
				continue
			}
			flush()
			parts = append(parts, StrPart{Expr: strings.TrimSpace(string(l.src[k+2 : e])), ExprOff: k + 2, IsExpr: true})
			k = e + 1
		case form == "brace" && l.fam == "php" && ch == '{' && k+1 < ce && l.src[k+1] == '$':
			e := l.matchBrace(k, ce)
			if e < 0 {
				lit = append(lit, ch)
				k++
				continue
			}
			flush()
			parts = append(parts, StrPart{Expr: strings.TrimSpace(string(l.src[k+1 : e])), ExprOff: k + 1, IsExpr: true})
			k = e + 1
		case form == "brace" && l.fam == "php" && ch == '$' && k+1 < ce && isIdentStart(l.src[k+1]):
			j := k + 1
			for j < ce && isIdentByte(l.src[j]) {
				j++
			}
			flush()
			parts = append(parts, StrPart{Expr: string(l.src[k:j]), ExprOff: k, IsExpr: true})
			k = j
		case form == "brace" && l.fam != "php" && ch == '{':
			if doubled && k+1 < ce && l.src[k+1] == '{' {
				lit = append(lit, '{')
				k += 2
				continue
			}
			e := l.matchBrace(k, ce)
			if e < 0 {
				lit = append(lit, ch)
				k++
				continue
			}
			flush()
			parts = append(parts, StrPart{Expr: strings.TrimSpace(string(l.src[k+1 : e])), ExprOff: k + 1, IsExpr: true})
			k = e + 1
		case form == "brace" && doubled && ch == '}' && k+1 < ce && l.src[k+1] == '}':
			lit = append(lit, '}')
			k += 2
		default:
			lit = append(lit, ch)
			k++
		}
	}
	flush()
	if len(parts) == 0 {
		return []StrPart{{Lit: ""}}
	}
	return parts
}

// matchBrace returns the offset of the `}` that closes the `{` at open, or -1.
// Nested braces and quoted strings inside the expression are skipped.
func (l *lexer) matchBrace(open, limit int) int {
	depth := 0
	for k := open; k < limit; k++ {
		switch l.src[k] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return k
			}
		case '"', '\'', '`':
			q := l.src[k]
			j := k + 1
			for j < limit && l.src[j] != q {
				if l.src[j] == '\\' {
					j++
				}
				j++
			}
			if j >= limit {
				return -1
			}
			k = j
		}
	}
	return -1
}
