package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// String constants. A route prefix or a topic name is often a constant defined
// in another file (a constants class or module). They are the constant part of
// the code index (codeindex.go): every definition whose value is one plain
// string literal that looks like a channel name or a path, read by internal/lexis
// in the languages' own declaration forms (Java static final, Kotlin const val,
// C# const, TS/JS const and object members and enums, Python module and class
// attributes, Go const blocks). A name defined twice with different values
// resolves to nothing (graph.ConfigHosts.ConstNamed).

var constNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-/:+#*>]{1,119}$`)

// constWanted keeps a value that is a plain channel name or a path.
func constWanted(v string) bool {
	if v == "" || len(v) > 120 {
		return false
	}
	return strings.HasPrefix(v, "/") || constNameRe.MatchString(v)
}

var constLocalNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)

// constsFromIndex lists the string constants of the code index. A definition
// inside a function counts only when its name is an UPPER_CASE constant name.
func constsFromIndex(x *graph.CodeIndex) []graph.StringConst {
	var out []graph.StringConst
	for _, d := range x.Defs {
		if !d.HasValue || !constWanted(d.Value) || d.Recv != "" {
			continue
		}
		if d.Local && !constLocalNameRe.MatchString(d.Name) {
			continue
		}
		out = append(out, graph.StringConst{Name: d.Name, Class: d.Class, Value: d.Value, File: d.File, Line: d.Line, Text: d.Text})
	}
	return out
}

// constsNamed lists the constants called name.
func (c *routeCtx) constsNamed(name string) []graph.StringConst {
	if c.constIdx == nil {
		c.constIdx = map[string][]graph.StringConst{}
		for _, k := range c.consts {
			c.constIdx[k.Name] = append(c.constIdx[k.Name], k)
		}
	}
	return c.constIdx[name]
}
