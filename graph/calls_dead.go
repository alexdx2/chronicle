package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Dead branches (spec W8 K5): code the file's own constants rule out. A name bound at file level to
// a boolean literal is a constant; after an early exit guarded by a condition that reads true
// for it, and inside a branch whose condition reads false, nothing runs. Only literals: a flag read
// from the environment or a config is live.

// DeadRange is a span of lines that never run, with the line of the guard that says so.
type DeadRange struct {
	From, To, Guard int
	Why             string
}

var (
	// `if (!C) return`, `if C == false {`, `if not C:`, `unless C`, with an optional exit statement on the line
	guardRe = regexp.MustCompile(`^\s*(?:\}\s*)?(?:else\s+)?(if|unless|elif|elsif)\s*\(?\s*(!|not\s+)?\s*([A-Za-z_]\w*)\s*(?:(==|===|!=|!==|is)\s*(true|false|True|False))?\s*\)?\s*(.*)$`)
	// `return unless C`, `return if !C`, `raise X if not C`
	modGuardRe = regexp.MustCompile(`^\s*(return|raise|throw|exit|continue|break)\b.*?\s(if|unless)\s+(!|not\s+)?([A-Za-z_]\w*)\s*(?:(==|===|!=|!==)\s*(true|false|True|False))?\s*;?\s*$`)
	// continue and break leave a loop body, not the function: the span they would make is not read
	exitRe = regexp.MustCompile(`^(?:return|raise|throw|exit|panic|os\.Exit|process\.exit)\b`)
)

// DeadRanges reads the dead spans of a file.
func DeadRanges(f *lexis.File) []DeadRange {
	if f == nil || !f.Known() {
		return nil
	}
	consts := map[string]bool{}
	bound := map[string]int{}
	for _, a := range f.Assigns {
		if a.Recv != "" || a.Kind == "member" {
			continue
		}
		bound[a.Name]++ // an assignment in any scope counts: a flag some function sets is not a constant
		if a.Scope >= 0 && a.Scope < len(f.Scopes) && f.Scopes[a.Scope].Kind == lexis.ScopeFile {
			e := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(a.Expr), ";"))
			if lx := lexicon.Default(); lx.TrueWord(e) || lx.FalseWord(e) {
				consts[a.Name] = lx.TrueWord(e)
			}
		}
	}
	for n, c := range bound {
		if c > 1 { // bound twice: not a constant
			delete(consts, n)
		}
	}
	if len(consts) == 0 {
		return nil
	}
	masked := string(f.MaskedBytes())
	lines := strings.Split(masked, "\n")
	var out []DeadRange
	for i := 0; i < len(lines); i++ {
		ln := i + 1
		line := lines[i]
		if m := modGuardRe.FindStringSubmatch(line); m != nil {
			if v, ok := consts[m[4]]; ok {
				cond := evalCond(v, m[3] != "", m[5], m[6], m[2] == "unless")
				if cond && exitRe.MatchString(m[1]) {
					out = append(out, deadAfter(f, ln, ln, ln, m[4]))
				}
			}
			continue
		}
		m := guardRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v, ok := consts[m[3]]
		if !ok {
			continue
		}
		cond := evalCond(v, m[2] != "", m[4], m[5], m[1] == "unless")
		rest := strings.TrimSpace(m[6])
		if rest != "" && (strings.ContainsRune("&|.+-*/<>=?%^~[", rune(rest[0])) || strings.HasPrefix(rest, "and ") || strings.HasPrefix(rest, "or ")) {
			continue // the condition goes on: not a bare constant
		}
		end, blockFrom := ln, 0
		switch {
		case strings.HasPrefix(rest, "{") || strings.HasSuffix(rest, ":") || rest == "" || strings.HasPrefix(rest, "then"):
			blockFrom = ln + 1
			end = blockEnd(lines, i)
			if end < ln {
				continue
			}
			if end == ln {
				// a block opened and closed on the line: `if (C) { return x; }`
				blockFrom, rest = 0, strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(rest, "{")), "}"))
			}
		default:
			rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
		}
		body := rest
		if blockFrom > 0 {
			body = firstStatement(lines, i+1, end-1)
			if j := strings.Index(rest, "{"); j >= 0 {
				if s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest[j+1:]), "}")); s != "" {
					body = s
				}
			}
		}
		switch {
		case !cond && blockFrom > 0:
			out = append(out, DeadRange{From: blockFrom, To: end - 1, Guard: ln, Why: "the branch of `" + strings.TrimSpace(line) + "` never runs: " + m[3] + " is a constant"})
		case !cond && blockFrom == 0 && rest != "":
			out = append(out, DeadRange{From: ln, To: ln, Guard: ln, Why: "the branch of `" + strings.TrimSpace(line) + "` never runs: " + m[3] + " is a constant"})
		case cond && exitRe.MatchString(body):
			after := end
			if blockFrom > 0 && !strings.Contains(line, "{") {
				after = end - 1 // an indented block: `end` is the line after it
			}
			out = append(out, deadAfter(f, ln, after, ln, m[3]))
		}
	}
	return out
}

// evalCond reads the guard: the constant, negated, compared with a boolean literal, `unless` inverts.
func evalCond(c, neg bool, op, lit string, unless bool) bool {
	v := c
	if op != "" {
		eq := lexicon.Default().TrueWord(lit) == v
		if op == "!=" || op == "!==" {
			eq = !eq
		}
		v = eq
	}
	if neg {
		v = !v
	}
	if unless {
		v = !v
	}
	return v
}

// deadAfter is the span after an early exit that always runs: to the end of the scope the guard is in.
func deadAfter(f *lexis.File, guardLine, afterLine, guard int, name string) DeadRange {
	endLine := 1 << 30
	best := 1 << 30
	for _, s := range f.Scopes {
		if s.Line < guardLine && s.EndLine >= guardLine && s.EndLine-s.Line < best && s.Kind != lexis.ScopeFile {
			best, endLine = s.EndLine-s.Line, s.EndLine
		}
	}
	return DeadRange{From: afterLine + 1, To: endLine, Guard: guard, Why: "code after an early exit that always runs: " + name + " is a constant"}
}

// blockEnd is the line (1-based) that closes the block a line opens: the matching brace, or the last
// line more indented than the opener (an indentation language).
func blockEnd(lines []string, i int) int {
	line := lines[i]
	// the brace on a line of its own: `if (!ON)` newline `{` (spec W9 K9)
	if !strings.Contains(line, "{") && !strings.HasSuffix(strings.TrimSpace(line), ":") {
		for j := i + 1; j < len(lines) && j <= i+2; j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "{") {
				return blockEnd(lines, j)
			}
			break
		}
	}
	if strings.Contains(line, "{") {
		depth := 0
		for j := i; j < len(lines); j++ {
			for _, ch := range lines[j] {
				switch ch {
				case '{':
					depth++
				case '}':
					depth--
					if depth == 0 {
						return j + 1
					}
				}
			}
		}
		return -1
	}
	if !strings.HasSuffix(strings.TrimSpace(line), ":") {
		return -1
	}
	ind := indentOf(line)
	last := i + 1
	for j := i + 1; j < len(lines); j++ {
		if strings.TrimSpace(lines[j]) == "" {
			continue
		}
		if indentOf(lines[j]) <= ind {
			break
		}
		last = j + 1
	}
	return last + 1
}

func indentOf(s string) int {
	n := 0
	for _, ch := range s {
		if ch == ' ' {
			n++
		} else if ch == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func firstStatement(lines []string, from, to int) string {
	for j := from; j <= to && j < len(lines); j++ {
		if s := strings.TrimSpace(lines[j]); s != "" && s != "{" {
			return s
		}
	}
	return ""
}

// deadLineSet is the lines of the ranges.
func deadLineSet(rs []DeadRange) map[int]*DeadRange {
	if len(rs) == 0 {
		return nil
	}
	out := map[int]*DeadRange{}
	for i := range rs {
		r := &rs[i]
		for l := r.From; l <= r.To && l-r.From < 100000; l++ {
			if out[l] == nil {
				out[l] = r
			}
		}
	}
	return out
}
