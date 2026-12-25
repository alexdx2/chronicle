package graph

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// platformCall says a bare call of name in the file is the request function the
// platform provides (lexicon request_sinks, global_exts): no import and no
// declaration of the file binds the name. A method that has the name, of an
// object or a type, binds nothing: only a receiver reaches it. Without this one
// worker (`export default { async fetch(request) {..} }`) took every fetch of
// its repository for a call of that handler.
func (g *Graph) platformCall(f *lexis.File, file, name string) bool {
	if f == nil {
		return false
	}
	global := false
	for _, r := range g.lex().SinkOf(name) {
		global = global || slices.Contains(r.GlobalExts, strings.ToLower(path.Ext(file)))
	}
	if !global {
		return false
	}
	for _, im := range f.Imports { // `{ fetch as other }` binds other
		if slices.Contains(im.Bound, name) {
			return false
		}
	}
	for _, a := range f.Assigns { // a field of a class is reached through its receiver only
		if a.Name == name && a.Recv == "" && a.Kind == "decl" && f.Scopes[a.Scope].Kind != lexis.ScopeType {
			return false
		}
	}
	for _, sc := range f.Scopes {
		if sc.Kind == lexis.ScopeFunc && sc.Name == name && declaredFuncRe(name).MatchString(lineText(f, sc.Line)) {
			return false
		}
	}
	return true
}

func declaredFuncRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`\bfunction\s*\*?\s*` + regexp.QuoteMeta(name) + `\b`)
}
