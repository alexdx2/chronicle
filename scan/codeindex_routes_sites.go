package scan

import (
	"github.com/alexdx2/chronicle-core/internal/lexicon"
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
	// a registrar with no verb takes a path AND something that handles it: a call with a path alone, or with
	// literals after it (`Client(path="/x", timeout=3)`), registers nothing
	if len(verbs) == 0 {
		handled := false
		for _, a := range c.Args[1:] {
			handled = handled || !isLiteralArg(a)
		}
		if !handled {
			return nil, nil, false
		}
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

// isLiteralArg says an argument is only a literal: a string, a number, a boolean or a null, named or not.
func isLiteralArg(a lexis.Arg) bool {
	if a.Fn || len(a.Items) > 0 || len(a.Pairs) > 0 {
		return false
	}
	if a.Str >= 0 {
		return true
	}
	t := strings.TrimSpace(a.Text)
	if a.Name != "" {
		t = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(strings.TrimPrefix(t, a.Name)), "=:"))
	}
	if lexicon.Default().LiteralWord(t) {
		return true
	}
	return t != "" && (isNumberText(t) || t[0] == '"' || t[0] == '\'' || t[0] == '`')
}

// structuralSite reads a registration from the shape of its arguments, whatever the callee and the keys are named
// (spec W9 R9):
//  1. one object argument that has a key whose value is a verb word (or a list of them), a key whose value is
//     path-shaped and a key whose value is a function or a reference;
//  2. a path literal and another argument that is a call chain with a verb word link, one of whose links takes a
//     function or a reference.
func (b *routeBuilder) structuralSite(rf *routeFile, c lexis.Call) bool {
	if len(c.Callee) >= 2 && b.lx.CallWord("non_client", c.Callee[0]) {
		return false
	}
	// 1. options object
	if len(c.Args) == 1 && len(c.Args[0].Pairs) >= 3 {
		var verbs []string
		var p *graph.RoutePath
		handler := false
		for _, pr := range c.Args[0].Pairs {
			if v, interp, ok := rf.strOf(pr.Val); ok && !interp {
				if w := b.lx.RouteVerb(v); w != "" && w != "ANY" && len(verbs) == 0 {
					verbs = []string{w}
					continue
				}
				if p == nil && strings.HasPrefix(v, "/") && !strings.ContainsAny(v, " \t") && !strings.Contains(v, "://") {
					p = &graph.RoutePath{Text: v, File: rf.path, Line: pr.Val.Line}
					continue
				}
			}
			if len(pr.Val.Items) > 0 && len(verbs) == 0 {
				var vs []string
				for _, it := range pr.Val.Items {
					if v, interp, ok := rf.strOf(it); ok && !interp {
						if w := b.lx.RouteVerb(v); w != "" && w != "ANY" {
							vs = append(vs, w)
						}
					}
				}
				if len(vs) == len(pr.Val.Items) {
					verbs = vs
					continue
				}
			}
			if pr.Val.Fn || pr.Val.Str < 0 && len(pr.Val.Pairs) == 0 && len(pr.Val.Items) == 0 && b.isHandlerArg(rf, pr.Val) || len(pr.Val.Pairs) > 0 && b.holdsHandler(rf, pr.Val, 1) {
				handler = true
			}
		}
		if len(verbs) > 0 && p != nil && handler {
			b.addSite(rf, c, verbs, p, c.Line)
			return true
		}
	}
	// 1b. keyword arguments: a path literal, a keyword whose value is a verb word or a list of them, and a function or a
	// reference (`Leaf("/", run=a, verbs=["GET"])`), whatever the keywords are named (spec W10 D4)
	if len(c.Args) >= 2 {
		var verbs []string
		var p *graph.RoutePath
		handler, named := false, 0
		for _, a := range c.Args {
			if a.Name == "" {
				if v, interp, ok := rf.strOf(a); ok && !interp && p == nil && (strings.HasPrefix(v, "/") || v == "") && !strings.Contains(v, "://") {
					p = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
				}
				continue
			}
			named++
			if ws := verbWordsOf(b, rf, valueArg(a)); len(ws) > 0 && len(verbs) == 0 {
				verbs = ws
				continue
			}
			if v, interp, ok := rf.strOf(valueArg(a)); ok && !interp && p == nil && (strings.HasPrefix(v, "/") || v == "") && !strings.Contains(v, "://") {
				p = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
				continue
			}
			if a.Fn || a.Str < 0 && len(a.Items) == 0 && len(a.Pairs) == 0 && b.isHandlerArg(rf, valueArg(a)) {
				handler = true
			}
		}
		if named >= 2 && len(verbs) > 0 && p != nil && handler {
			b.addSite(rf, c, verbs, p, c.Line)
			return true
		}
	}
	// 2. a verb in a nested argument
	if len(c.Args) >= 2 {
		var p *graph.RoutePath
		for _, a := range c.Args {
			if a.Name == "" {
				if v, interp, ok := rf.strOf(a); ok && !interp && (strings.HasPrefix(v, "/") || v == "") {
					p = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
					break
				}
			}
		}
		if p != nil {
			for _, a := range c.Args {
				if a.Str >= 0 || a.Fn {
					continue
				}
				// every verb link of the chain is a site when some link takes a function or a reference (spec W10 D6.4)
				var verbs []string
				takes := false
				for _, ci := range rf.callsIn(a.Off, a.End) {
					x := rf.f.Calls[ci]
					if x.Decl || x.End > a.End {
						continue
					}
					if w := b.lx.RouteVerb(x.Name()); w != "" && w != "ANY" {
						verbs = append(verbs, w)
					}
					for _, xa := range x.Args {
						takes = takes || xa.Fn || b.isHandlerArg(rf, xa)
					}
				}
				if !takes {
					verbs = nil
				}
				if len(verbs) > 0 {
					b.addSite(rf, c, verbs, p, c.Line)
					return true
				}
			}
		}
	}
	// 3. a path, a handler, and a trailing link of the chain that states the verbs (spec W10 D6.3)
	if vs := b.trailingVerbs(rf, c); len(vs) > 0 {
		b.addSite(rf, c, vs, b.firstPath(rf, c), c.Line)
		return true
	}
	return false
}

// firstPath is the path literal a call takes first (nil when none).
func (b *routeBuilder) firstPath(rf *routeFile, c lexis.Call) *graph.RoutePath {
	for _, a := range c.Args {
		if a.Name == "" {
			if v, interp, ok := rf.strOf(a); ok && !interp && (strings.HasPrefix(v, "/") || v == "") {
				return &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
			}
		}
	}
	return nil
}

// trailingVerbs reads `x("/p", h).verbs(GET)`: the call takes a path and a handler and a later link of its chain
// takes nothing but verb words. Those are the verbs of the call's site.
func (b *routeBuilder) trailingVerbs(rf *routeFile, c lexis.Call) []string {
	if len(c.Args) < 2 || b.firstPath(rf, c) == nil {
		return nil
	}
	handler := false
	for _, a := range c.Args[1:] {
		handler = handler || a.Fn || b.isHandlerArg(rf, a)
	}
	if !handler {
		return nil
	}
	if rf.nextLink == nil {
		rf.nextLink = make([]int, len(rf.f.Calls))
		for i := range rf.nextLink {
			rf.nextLink[i] = -1
		}
		for i, x := range rf.f.Calls {
			if x.Recv >= 0 {
				rf.nextLink[x.Recv] = i
			}
		}
	}
	ci := -1
	for _, i := range rf.callsAtSpan(c.Off, c.End) {
		if rf.f.Calls[i].Line == c.Line && !rf.f.Calls[i].Decl {
			ci = i
			break
		}
	}
	for k := 0; ci >= 0 && k < 8; k++ {
		ci = rf.nextLink[ci]
		if ci < 0 {
			break
		}
		x := rf.f.Calls[ci]
		if len(x.Args) == 0 {
			continue
		}
		var vs []string
		all := true
		for _, a := range x.Args {
			ws := verbWordsOf(b, rf, a)
			if len(ws) == 0 {
				all = false
				break
			}
			vs = append(vs, ws...)
		}
		if all && len(vs) > 0 {
			return uniqStrings(vs)
		}
	}
	return nil
}

// verbWordsOf reads an argument made only of verb words: a name, a string, a list of them.
func verbWordsOf(b *routeBuilder, rf *routeFile, a lexis.Arg) []string {
	one := func(t string) string {
		t = strings.Trim(strings.TrimSpace(t), "\"'`")
		if t == "" || t != strings.ToUpper(t) && t != strings.ToLower(t) {
			return ""
		}
		if v := b.lx.RouteVerb(strings.ToUpper(t)); v != "" && v != "ANY" {
			return v
		}
		return ""
	}
	if len(a.Items) > 0 {
		var out []string
		for _, it := range a.Items {
			v := one(it.Text)
			if v == "" {
				return nil
			}
			out = append(out, v)
		}
		return out
	}
	if v := one(a.Text); v != "" {
		return []string{v}
	}
	return nil
}

// valueArg is a keyword argument as the value alone: `run=a` reads as `a`.
func valueArg(a lexis.Arg) lexis.Arg {
	if a.Name == "" {
		return a
	}
	t := strings.TrimSpace(a.Text)
	t = strings.TrimSpace(strings.TrimPrefix(t, a.Name))
	t = strings.TrimSpace(strings.TrimLeft(t, "=:"))
	a.Text, a.Name = t, ""
	return a
}

// keywordVerbs reads the verb words a keyword argument of a call states, under any keyword name.
func (b *routeBuilder) keywordVerbs(rf *routeFile, c lexis.Call) []string {
	for _, a := range c.Args {
		if a.Name == "" {
			continue
		}
		if ws := verbWordsOf(b, rf, valueArg(a)); len(ws) > 0 {
			return uniqStrings(ws)
		}
	}
	return nil
}

// ---- the router is an ARGUMENT (spec W12c D1)

// argRouterSite reads a registration whose router is the first argument, not the receiver:
//
//	verb(router, "/path", handler)         a verb word as the callee's last name
//	register(router, { verb.., path.. }, handler)   an object (or keywords) that states a verb and a path
//
// The first argument must be a value of the file that can be a router: a variable declared from an expression that is
// no literal, a parameter of the function or of a function literal around the call, or a variable of an imported
// module. A string, a number, a call or a member of something else is none. The path is the next path-shaped
// argument (an empty string is the router's own path) and a FUNCTION must follow: a function literal, a trailing
// block, or a name the repository declares as a function or a method (an address-of expression, a plain variable or
// a literal is none: `client.Get(ctx, "/x", &out)` registers nothing). The site belongs to the router's scope for
// composition, exactly like `router.verb(path, h)`. Whether the first argument is a router at all is decided where
// the model is applied (RouteSite.Arg, graph.RouteModel.ArgEvidence): without evidence the statement is a site only
// when the model claims an endpoint on it (spec W12f F1).
func (b *routeBuilder) argRouterSite(rf *routeFile, c lexis.Call) bool {
	if len(c.Args) < 2 || len(c.Callee) == 0 {
		return false
	}
	recv := c.Args[0]
	if recv.Name != "" || recv.Fn || recv.Str >= 0 || len(recv.Items) > 0 || len(recv.Pairs) > 0 {
		return false
	}
	name := strings.TrimSpace(recv.Text)
	if !identRe.MatchString(name) || b.lx.IsControlKeyword(name) || lexicon.Default().LiteralWord(name) {
		return false
	}
	if !b.routerValue(rf, c, name) {
		return false
	}
	verbs, p, ok := b.argRouterShape(rf, c)
	if !ok {
		return false
	}
	if rf.argSite == nil {
		rf.argSite = map[int]bool{}
	}
	rf.argSite[c.Off] = true
	if b.dry {
		return true
	}
	rc := c
	rc.Callee = []string{name, c.Name()} // the receiver the registration acts on is the argument
	node := b.ctx(rf, rc)
	end := c.Line
	if c.End > c.Off {
		end = max(end, rf.f.LineOf(c.End-1))
	}
	b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Node: node,
		Verbs: uniqStrings(verbs), Local: p, Registrar: c.Name(), Arg: true, EndLine: end})
	return true
}

// isFuncHandler says an argument of an argument-style registration is a function (spec W12f F1 (a)): a function
// literal, or a plain name path whose last name the repository declares as a function or a method. An address-of
// expression, a variable nothing declares as a function, a call result and a literal are no handler.
func (b *routeBuilder) isFuncHandler(rf *routeFile, a lexis.Arg) bool {
	if a.Fn {
		return true
	}
	if a.Name != "" || a.Str >= 0 || len(a.Pairs) > 0 || len(a.Items) > 0 {
		return false
	}
	r, ok := lexis.ParseRef(a.Text, rf.f.Family)
	if !ok || r.New || r.Call || len(r.Parts) == 0 || isNumberText(a.Text) {
		return false
	}
	name := r.Parts[len(r.Parts)-1]
	if len(b.funcDecls[name]) > 0 {
		return true
	}
	return b.code != nil && len(b.code.FuncsNamed(name)) > 0
}

// routerValue says a name written as an argument is a value the file holds: a parameter of the function or of a
// function literal the call stands in, a variable declared from an expression that is no literal, or a variable of an
// imported module.
func (b *routeBuilder) routerValue(rf *routeFile, c lexis.Call, name string) bool {
	for _, sc := range rf.chain(c.Scope) {
		for _, p := range rf.f.Scopes[sc].Params {
			if p == name {
				return true
			}
		}
	}
	for _, o := range rf.f.Calls {
		for _, a := range o.Args {
			if a.Fn && a.BodyEnd > a.BodyOff && c.Off >= a.BodyOff && c.Off < a.BodyEnd {
				for _, p := range a.FnParams {
					if p == name {
						return true
					}
				}
			}
		}
	}
	if ds, ok := rf.findDecl(c.Scope, name); ok {
		for _, a := range rf.f.Assigns {
			if a.Name == name && a.Recv == "" && a.Scope == ds && (a.Kind == "decl" || a.Kind == "assign") {
				e := strings.TrimSpace(a.Expr)
				return e != "" && !isLiteralText(e)
			}
		}
		return false
	}
	if b.dry {
		return false
	}
	_, ok := b.importedVar(rf.path, name, 0)
	return ok
}

// isLiteralText says an expression is only a literal: a string, a number or a literal word (true, null, ..).
func isLiteralText(e string) bool {
	e = strings.TrimSpace(e)
	if e == "" {
		return true
	}
	if e[0] == '"' || e[0] == '\'' || e[0] == '`' || isNumberText(e) {
		return true
	}
	return lexicon.Default().LiteralWord(e)
}

// argRouterShape reads the verbs and the path of a call that has a router for its first argument.
func (b *routeBuilder) argRouterShape(rf *routeFile, c lexis.Call) ([]string, *graph.RoutePath, bool) {
	rest := c.Args[1:]
	handled := c.Block >= 0
	isHandler := func(a lexis.Arg) bool { return b.isFuncHandler(rf, a) }
	// 1. a verb word names the call: the next path-shaped argument is the path
	if v := b.lx.RouteVerb(c.Name()); v != "" {
		for i, a := range rest {
			if a.Name != "" {
				continue
			}
			p := b.pathOfArg(rf, a)
			if !(shapedPath(p, len(c.Args)) || p != nil && p.Expr && concatPathRe.MatchString(p.Text)) {
				continue
			}
			for _, h := range rest[i+1:] {
				handled = handled || isHandler(h)
			}
			if handled {
				return []string{v}, p, true
			}
			return nil, nil, false
		}
		return nil, nil, false
	}
	// 2. an object (or keywords) that states a verb and a path, and something that handles them
	var verbs []string
	var p *graph.RoutePath
	words := func(a lexis.Arg) []string {
		if ws := verbWordsOf(b, rf, a); len(ws) > 0 {
			return ws
		}
		t := strings.TrimSpace(a.Text)
		if i := strings.LastIndexAny(t, ".:"); i >= 0 && identRe.MatchString(t[i+1:]) && !strings.ContainsAny(t, "\"'`( ") {
			t = t[i+1:]
		}
		if w := b.lx.RouteVerb(strings.ToUpper(t)); w != "" && w != "ANY" && identRe.MatchString(t) {
			return []string{w}
		}
		return nil
	}
	read := func(val lexis.Arg) {
		if v, interp, ok := rf.strOf(val); ok && !interp {
			if p == nil && (strings.HasPrefix(v, "/") || v == "") && !strings.Contains(v, "://") && !strings.ContainsAny(v, " \t") {
				p = &graph.RoutePath{Text: v, File: rf.path, Line: val.Line}
				return
			}
		}
		if ws := words(val); len(ws) > 0 && len(verbs) == 0 {
			verbs = ws
		}
	}
	for _, a := range rest {
		switch {
		case len(a.Pairs) >= 2:
			for _, pr := range a.Pairs {
				read(pr.Val)
				handled = handled || len(words(pr.Val)) == 0 && pr.Val.Str < 0 && isHandler(pr.Val)
			}
		case a.Name != "" && a.Str < 0 && !a.Fn:
			read(valueArg(a))
		case a.Name != "" && a.Str >= 0:
			read(valueArg(a))
		default:
			handled = handled || isHandler(a)
		}
		handled = handled || a.Name != "" && isHandler(valueArg(a))
	}
	if len(verbs) == 0 || p == nil || !handled {
		return nil, nil, false
	}
	return verbs, p, true
}
