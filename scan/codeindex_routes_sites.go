package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// More registration shapes of the route engine, all spelled by lexicon rows:
// a path that carries its verb ("GET /x"), a verb word wrapped around the
// handler (`route("/x", get(h))`), a verb listed in a keyword argument
// (`methods=["POST"]`), a registrar with no verb (`path("x/", view)`), a path
// written without its leading slash in the families that do so.

var verbPathRe = regexp.MustCompile(`^\s*([A-Za-z]+)\s+(/\S*)\s*$`)
var slashlessRe = regexp.MustCompile(`^[\w\-.:{}<>*]+(?:/[\w\-.:{}<>*]*)*/?$`)

// verbPath reads `mux.HandleFunc("GET /x", h)`.
func (b *routeBuilder) verbPath(rf *routeFile, c lexisCall) (string, *graph.RoutePath, bool) {
	if len(c.Args) == 0 {
		return "", nil, false
	}
	v, interp, ok := rf.strOf(c.Args[0])
	if !ok || interp {
		return "", nil, false
	}
	m := verbPathRe.FindStringSubmatch(v)
	if m == nil {
		return "", nil, false
	}
	verb := b.lx.RouteVerb(m[1])
	if verb == "" {
		verb = b.lx.RouteVerb(strings.ToUpper(m[1]))
	}
	if verb == "" {
		return "", nil, false
	}
	return verb, &graph.RoutePath{Text: m[2], File: rf.path, Line: c.Args[0].Line}, true
}

type lexisCall = lexis.Call

// slashless says a path written without its leading slash is a path here: the
// file's extension is a slashless_exts row and the call is a registrar of its
// own (no receiver, or a receiver that is a route_receivers row).
func (b *routeBuilder) slashless(rf *routeFile, c lexis.Call, p *graph.RoutePath) bool {
	if p == nil || p.Expr || p.Text == "" || !b.lx.RouteWord("slashless_exts", strings.ToLower(path.Ext(rf.path))) || len(c.Args) < 1 {
		return false
	}
	// a path with no slash is a path when a handler follows it (`Route::post('a/b', [C::class, 'm'])`, `get "up" => ..`)
	if len(c.Callee) >= 2 {
		handler := false
		for _, a := range c.Args[1:] {
			handler = handler || a.Fn || b.isCallablePair(rf, a)
		}
		if !handler {
			return false
		}
	}
	return slashlessRe.MatchString(p.Text)
}

// argVerbs lists the verbs the arguments after the path state: a call named by a
// verb word (`get(h).post(h)`), a keyword argument of verb_args.
func (b *routeBuilder) argVerbs(rf *routeFile, c lexis.Call) []string {
	var out []string
	for ai, a := range c.Args {
		if a.Name != "" && b.lx.RouteWord("verb_args", a.Name) {
			for _, w := range wordRe2.FindAllString(a.Text, -1) {
				if v := b.lx.RouteVerb(w); v != "" && v != "ANY" {
					out = append(out, v)
				} else if v := b.lx.RouteVerb(strings.ToUpper(w)); v != "" && v != "ANY" {
					out = append(out, v)
				}
			}
			continue
		}
		if ai == 0 {
			continue
		}
		for _, x := range rf.f.Calls {
			if x.Decl || x.Off < a.Off || x.End > a.End || x.Scope != c.Scope {
				continue
			}
			if v := b.lx.RouteVerb(x.Name()); v != "" && v != "ANY" {
				out = append(out, v)
			}
		}
	}
	return uniqStrings(out)
}

// registrarSite reads a call that registers a route with the verb in its
// arguments or none: `route("/x", get(h))`, `route("/x", methods=[..])`,
// `path("x/", view)`.
func (b *routeBuilder) registrarSite(rf *routeFile, c lexis.Call) (verbs []string, p *graph.RoutePath, ok bool) {
	lx := b.lx
	name := c.Name()
	route := lx.RouteWord("verb_arg_calls", name) || lx.RouteWord("route_head_calls", name)
	verbless := lx.RouteWord("verbless_calls", name)
	if !route && !verbless || len(c.Args) == 0 || verbless && !route && len(c.Args) < 2 {
		return nil, nil, false
	}
	q := b.pathOfArg(rf, c.Args[0])
	if q == nil || q.Expr && q.Text == "" {
		return nil, nil, false
	}
	if !(shapedPath(q, 2) || b.slashless(rf, c, q)) && !(verbless && q.Text == "") {
		return nil, nil, false
	}
	verbs = b.argVerbs(rf, c)
	if len(verbs) == 0 && !verbless {
		return nil, nil, false
	}
	if q.Text == "" && !verbless && len(verbs) == 0 {
		return nil, nil, false
	}
	return verbs, q, true
}

// slashlessMount: the path of a mount written without its slash: a registration of a resource, or a registrar of its own.
func (b *routeBuilder) slashlessMount(rf *routeFile, c lexis.Call, p *graph.RoutePath) bool {
	if p == nil || p.Expr || p.Text == "" || !b.lx.RouteWord("slashless_exts", strings.ToLower(path.Ext(rf.path))) {
		return false
	}
	if b.lx.RouteWord("viewset_registers", c.Name()) && len(c.Args) >= 2 {
		return true
	}
	return b.slashless(rf, c, p)
}

// decoratedEmpty: an empty path is the route of a function the call decorates (`@bp.post("")`).
func (b *routeBuilder) decoratedEmpty(rf *routeFile, c lexis.Call, p *graph.RoutePath) bool {
	if p == nil || p.Expr || p.Text != "" {
		return false
	}
	i := c.Off - 1
	for i >= 0 && (rf.raw[i] == ' ' || rf.raw[i] == '\t') {
		i--
	}
	return i >= 0 && rf.raw[i] == '@'
}

// expandTokens replaces the placeholders of an annotation path (routes.path_tokens) with the names the code gives:
// the type's, the method's, a version an annotation of the type states.
func (b *routeBuilder) expandTokens(rf *routeFile, p *graph.RoutePath, typeScope lexis.Scope, typeAnnots []lexis.Annot, method string) {
	if p == nil || p.Expr {
		return
	}
	for _, tk := range b.lx.Routes.PathTokens {
		if !strings.Contains(p.Text, tk.Token) {
			continue
		}
		val := ""
		switch tk.From {
		case "type":
			val = typeScope.Name
			for _, s := range tk.Strip {
				val = strings.TrimSuffix(val, s)
			}
		case "method":
			val = method
		case "annot":
			for _, a := range typeAnnots {
				if a.Name == tk.Annot && len(a.Args) > 0 {
					if v, _, ok := rf.strOf(a.Args[0]); ok {
						val = tk.Prefix + strings.TrimSuffix(v, tk.TrimSuffix)
					}
				}
			}
		}
		if val == "" {
			continue
		}
		if tk.Lower {
			val = strings.ToLower(val)
		}
		p.Text = strings.ReplaceAll(p.Text, tk.Token, val)
	}
}

// isCallablePair says an argument is `[Target, 'method']`: a name and the string that names its method, the
// shape of a handler written as a list (an options array has no name first and no pairs of its own).
func (b *routeBuilder) isCallablePair(rf *routeFile, a lexis.Arg) bool {
	if len(a.Items) != 2 || len(a.Items[0].Pairs) > 0 || a.Items[0].Str >= 0 || a.Items[1].Str < 0 {
		return false
	}
	_, ok := lexis.ParseRef(a.Items[0].Text, rf.f.Family)
	return ok
}
