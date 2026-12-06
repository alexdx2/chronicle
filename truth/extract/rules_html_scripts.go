package extract

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/truth/extract/lex"

	"github.com/alexdx2/chronicle-core/truth"
)

// Inline <script> blocks of HTML pages. A page that calls fetch('https://…')
// from an inline script makes the same outbound call as a .js file does, so the
// JavaScript HTTP-call rules read it too. Only the text between <script> and
// </script> is read, markup is not; line numbers are the HTML file's own.

var (
	scriptOpen = regexp.MustCompile(`(?is)<script\b([^>]*)>`)
	scriptEnd  = regexp.MustCompile(`(?i)</script\s*>`)
	// src= as an attribute of its own: data-src= and ng-src= are not it
	scriptSrc  = regexp.MustCompile(`(?i)(?:^|\s)src\s*=`)
	scriptType = regexp.MustCompile(`(?i)(?:^|\s)type\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]*))`)
)

// scriptBlocks returns the [attrs start, attrs end, body start, body end] of
// every script element that stands outside an HTML comment.
func scriptBlocks(raw string) [][4]int {
	var blocks [][4]int
	for pos := 0; pos < len(raw); {
		open := scriptOpen.FindStringSubmatchIndex(raw[pos:])
		comment := strings.Index(raw[pos:], "<!--")
		if comment >= 0 && (open == nil || comment < open[0]) {
			end := strings.Index(raw[pos+comment+4:], "-->")
			if end < 0 {
				break
			}
			pos += comment + 4 + end + 3
			continue
		}
		if open == nil {
			break
		}
		bodyStart := pos + open[1]
		end := scriptEnd.FindStringIndex(raw[bodyStart:])
		if end == nil {
			break
		}
		blocks = append(blocks, [4]int{pos + open[2], pos + open[3], bodyStart, bodyStart + end[0]})
		pos = bodyStart + end[1]
	}
	return blocks
}

func isHTMLPath(p string) bool { return hasExt(p, ".html", ".htm") }

// inlineScriptTypeIsJS: no type, a JavaScript MIME type or a module. JSON data
// blocks, import maps and templates are not code.
func inlineScriptTypeIsJS(attrs string) bool {
	m := scriptType.FindStringSubmatch(attrs)
	if m == nil {
		return true
	}
	// type="text/javascript; charset=utf-8": the MIME type is what precedes the parameters
	mime, _, _ := strings.Cut(m[1]+m[2]+m[3], ";")
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "", "module", "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript", "text/babel", "text/jsx":
		return true
	}
	return false
}

// inlineScriptLines returns the lines of the inline scripts of an HTML file:
// Num and Raw are those of the HTML file, Code is the script text with its
// comments blanked and everything outside a script left empty.
func inlineScriptLines(f *FileCtx) []lex.Line {
	raw := string(f.Raw)
	lines := make([]lex.Line, len(f.Lines))
	for i, l := range f.Lines {
		lines[i] = lex.Line{Num: l.Num, Raw: l.Raw, Code: strings.Repeat(" ", len(l.Raw))}
	}
	for _, m := range scriptBlocks(raw) {
		attrs := raw[m[0]:m[1]]
		if scriptSrc.MatchString(attrs) || !inlineScriptTypeIsJS(attrs) {
			continue
		}
		bodyStart, bodyEnd := m[2], m[3]
		firstLine := strings.Count(raw[:bodyStart], "\n") // 0-based index of the line holding the first body byte
		lineStart := strings.LastIndex(raw[:bodyStart], "\n") + 1
		// the body starts mid-line: pad it so its columns stay the HTML file's
		body := strings.Repeat(" ", bodyStart-lineStart) + raw[bodyStart:bodyEnd]
		for k, bl := range lex.Scan([]byte(body), lex.CLike).Lines {
			idx := firstLine + k
			if idx >= len(lines) {
				break
			}
			// keep the script part only; on the closing line, nothing after </script>
			code := bl.Code
			if len(code) > len(lines[idx].Raw) {
				code = code[:len(lines[idx].Raw)]
			}
			// two scripts can share a line: lay this one over what is already read
			merged := []byte(code + strings.Repeat(" ", len(lines[idx].Raw)-len(code)))
			for c, b := range []byte(lines[idx].Code) {
				if c < len(merged) && b != ' ' {
					merged[c] = b
				}
			}
			lines[idx].Code = string(merged)
		}
	}
	return lines
}

// withInlineScripts makes a JavaScript rule read the inline scripts of an HTML
// file; any other file goes to the rule unchanged.
func withInlineScripts(rule func(*FileCtx) []truth.Fact) func(*FileCtx) []truth.Fact {
	return func(f *FileCtx) []truth.Fact {
		if !isHTMLPath(f.Path) {
			return rule(f)
		}
		if !strings.Contains(strings.ToLower(string(f.Raw)), "<script") {
			return nil
		}
		g := *f
		g.Lines = inlineScriptLines(f)
		return rule(&g)
	}
}
