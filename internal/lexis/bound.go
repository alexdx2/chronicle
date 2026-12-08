package lexis

import (
	"regexp"
	"strings"
)

// The names an import binds in the importing file (Import.Bound): what lets a reader tell that a name in the file
// comes from outside the repository without guessing from the module's path.

var goVersionSegRe = regexp.MustCompile(`^v\d+$`)

// pathImport builds the import of a module named by a string literal. alias is the token index of the name written
// before the path (`alias "x"`, `. "x"`, `_ "x"`), -1 when there is none. A file that writes its parameter names
// before their types (Go) binds the package name the path implies.
func (s *structure) pathImport(p string, alias, line, off int) Import {
	im := Import{Path: p, Line: line, Off: off}
	if alias >= 0 {
		switch nm := s.t[alias].Text; nm {
		case ".":
			im.Ambient = true
		case "_":
		default:
			im.Bound = []string{nm}
		}
		return im
	}
	if nameFirst(s.f.Path) {
		if nm := packageNameOf(p); nm != "" {
			im.Bound = []string{nm}
		}
		return im
	}
	if syn, ok := s.lx.Syntax(s.fam); ok && syn.AmbientImports {
		im.Ambient = true
	}
	return im
}

// packageNameOf is the name a path-imported package is used by: the last segment that is no version suffix, cut at
// its first dot (`nats.go`, `yaml.v3`) and without the `go-` / `-go` decoration of a module's name.
func packageNameOf(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for len(segs) > 1 && goVersionSegRe.MatchString(segs[len(segs)-1]) {
		segs = segs[:len(segs)-1]
	}
	nm := segs[len(segs)-1]
	if i := strings.IndexByte(nm, '.'); i > 0 {
		nm = nm[:i]
	}
	nm = strings.TrimPrefix(strings.TrimSuffix(nm, "-go"), "go-")
	return strings.ReplaceAll(nm, "-", "_")
}

// boundBefore reads what `x = require('m')`, `const { a, b } = require('m')` bind: the names written before the `=`
// that precedes the call at offset off.
func (s *structure) boundBefore(off int) []string {
	k := s.tokAt(off)
	if k < 2 || !s.is(k-1, "=") {
		return nil
	}
	if nm, ok := s.ident(k - 2); ok {
		return []string{nm}
	}
	if s.is(k-2, "}") || s.is(k-2, "]") {
		open := -1
		for j := k - 3; j >= 0; j-- {
			if s.match[j] == k-2 {
				open = j
				break
			}
		}
		var out []string
		for j := open + 1; open >= 0 && j < k-2; j++ {
			if nm, ok := s.ident(j); ok && !s.is(j+1, ":") {
				out = append(out, nm)
			}
		}
		return out
	}
	return nil
}

func firstSegment(p string) string {
	if i := strings.IndexAny(p, "./\\:"); i > 0 {
		return p[:i]
	}
	return p
}

func lastSegment(p string) string {
	p = strings.TrimRight(p, ".:\\")
	if i := strings.LastIndexAny(p, ".:\\"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// targetNames lists the names a run of tokens [k, e) before an `=` binds when it is a comma list at the top level
// (`a, b`, `nc, _`): the last identifier of each element; commas inside <> or [] belong to a type.
func (s *structure) targetNames(k, e int) (names []string, multi bool) {
	depth := 0
	last := ""
	flush := func() {
		if last != "" && last != "_" {
			names = append(names, last)
		}
		last = ""
	}
	for m := k; m < e; m++ {
		tk := s.t[m]
		switch {
		case tk.Kind == Punct && (tk.Text == "<" || tk.Text == "["):
			depth++
		case tk.Kind == Punct && (tk.Text == ">" || tk.Text == "]"):
			if depth > 0 {
				depth--
			}
		case tk.Kind == Punct && tk.Text == "," && depth == 0:
			multi = true
			flush()
		case tk.Kind == Ident && depth == 0:
			last = tk.Text
		}
	}
	flush()
	return names, multi
}

// patternNames lists the names a destructuring pattern `{ a, b: c, ...rest }` or `[p, q]` that opens at token k binds.
func (s *structure) patternNames(k int) []string {
	var out []string
	end := s.match[k]
	for m := k + 1; m < end; m++ {
		nm, ok := s.ident(m)
		if !ok {
			continue
		}
		if s.is(m+1, ":") {
			continue // a key: the local name follows the colon
		}
		if m > k+1 && s.is(m-1, "=") {
			continue // a default value
		}
		out = append(out, nm)
	}
	return out
}
