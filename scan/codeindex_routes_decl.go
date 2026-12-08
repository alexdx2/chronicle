package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Decorated functions, included route tables and resources of the route
// engine. All spelled by lexicon rows (routes.verb_words, routes.include_calls,
// routes.viewsets): the engine reads that a decorator on a function is a
// registration on its receiver, that a call can hand another module's route
// table to a path, and that a type registered under a prefix serves the
// conventional methods its bases and its own method names stand for.

// decoratorSites reads `@recv.verb("/x")` and `@recv.route("/x", methods=[..])`
// as registrations made on recv, the way the call `recv.verb("/x", f)` is.
func (b *routeBuilder) decoratorSites(rf *routeFile) {
	for _, a := range rf.f.Annots {
		if a.Target >= 0 && a.Target < len(rf.f.Scopes) && !strings.Contains(a.Name, ".") {
			b.freeFuncSite(rf, a)
			continue
		}
		if !strings.Contains(a.Name, ".") || a.Target < 0 || a.Target >= len(rf.f.Scopes) {
			continue
		}
		callee := strings.Split(a.Name, ".")
		c := lexis.Call{Callee: callee, Args: a.Args, Line: a.Line, EndLine: a.Line, Off: a.Off, End: a.Off + len(a.Name), Scope: rf.f.Scopes[a.Target].Parent}
		if n := len(a.Args); n > 0 {
			c.End = a.Args[n-1].End + 1
		}
		// a decorator with arguments is also read as a call of the file (the lexical layer lists it)
		if n := b.callAt(rf, a.Off); n >= 0 {
			if b.callSiteExists(rf, n) {
				continue
			}
		} else if b.callSite(rf, c) {
			continue
		}
		// `@bp.route("/x")`: a route head with no verb is a registration with no verb
		if b.lx.RouteWord("route_head_calls", c.Name()) && len(c.Args) > 0 {
			if p := b.pathOfArg(rf, c.Args[0]); shapedPath(p, 2) || b.slashless(rf, c, p) {
				b.addSite(rf, c, nil, p, a.Line)
			}
		}
	}
}

// includeMount reads `path("api/", include("app.urls"))`: the module's route table is mounted under the path.
func (b *routeBuilder) includeMount(rf *routeFile, c lexis.Call) bool {
	if !b.lx.RouteWord("verbless_calls", c.Name()) || len(c.Args) < 2 {
		return false
	}
	for _, x := range rf.f.Calls {
		if x.Decl || !b.lx.RouteWord("include_calls", x.Name()) || x.Off != c.Args[len(c.Args)-1].Off || len(x.Args) == 0 {
			continue
		}
		spec, interp, ok := rf.strOf(x.Args[0])
		if !ok && !interp {
			// `include(router.urls)`: the route table of a router variable of the file
			if n, found := b.tableVar(rf, x); found {
				prefix := b.includePrefix(rf, c)
				b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: b.mountFrom(rf, c), To: n, Prefix: prefix, Site: rf.site(c.Line)})
				return true
			}
			continue
		}
		if !ok || interp {
			continue
		}
		var prefix *graph.RoutePath
		if p := b.pathOfArg(rf, c.Args[0]); p != nil && !p.Expr {
			prefix = p
			if strings.ContainsAny(p.Text, "^$()[]\\") {
				b.note(rf.path, "the include pattern "+p.Text+" is a regular expression; no prefix applied")
				prefix = nil
			}
		}
		from := b.mountFrom(rf, c)
		for _, f := range b.moduleFiles(rf.path, spec) {
			key := f + "#file"
			to := b.node(key, graph.RouteNode{File: f, Kind: "file"})
			b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: from, To: to, Prefix: prefix, Site: rf.site(c.Line)})
		}
		return true
	}
	return false
}

// tableVar reads the argument of an include call as the route table of a router variable: `name` or
// `name.<table attribute>` (lexicon routes.table_attrs). The variable's scope is returned.
func (b *routeBuilder) tableVar(rf *routeFile, x lexis.Call) (int, bool) {
	t := strings.TrimSpace(x.Args[0].Text)
	if i := strings.LastIndex(t, "."); i > 0 && hasKey(b.lx.Routes.TableAttrs, t[i+1:]) {
		t = t[:i]
	}
	if !identRe.MatchString(t) {
		return 0, false
	}
	return b.recvVar(rf, x.Scope, t)
}

// includePrefix is the path an including call states (`path("api/", include(..))`), nil when none or
// a pattern the engine does not read as a path.
func (b *routeBuilder) includePrefix(rf *routeFile, c lexis.Call) *graph.RoutePath {
	p := b.pathOfArg(rf, c.Args[0])
	if p == nil || p.Expr {
		return nil
	}
	if strings.ContainsAny(p.Text, "^$()[]\\") {
		b.note(rf.path, "the include pattern "+p.Text+" is a regular expression; no prefix applied")
		return nil
	}
	return p
}

// moduleRouters makes a module reach the routers it declares that nothing else mounts: a mounted file serves them.
func (b *routeBuilder) moduleRouters() {
	for ni, n := range b.m.Nodes {
		if n.Kind != "file" || len(b.incoming(ni)) == 0 {
			continue
		}
		for _, v := range b.varsOf[n.File] {
			if _, inFunc := b.varFunc[v]; !inFunc && b.nodeUsed(v) && len(b.incoming(v)) == 0 {
				b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: ni, To: v, Via: true})
			}
		}
	}
}

var rootOffRe = regexp.MustCompile(`=\s*False`)

// rootRoute: a router created by a root_routers constructor serves a route of its own at its root.
func (b *routeBuilder) rootRoute(rf *routeFile, a lexis.Assign) {
	vs := b.lx.Routes.ResourceTypes
	for _, ci := range rf.callsIn(a.ExprOff, a.ExprOff+len(a.Expr)) {
		c := &rf.f.Calls[ci]
		if c.Decl || !b.lx.RouteWord("root_routers", c.Name()) {
			continue
		}
		off := false
		for _, arg := range c.Args {
			if vs.RootOff != "" && arg.Name == vs.RootOff && rootOffRe.MatchString("="+strings.TrimPrefix(arg.Text, arg.Name)) {
				off = true
			}
		}
		if off {
			return
		}
		n := b.varNode(rf, a.Scope, a.Name)
		b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: a.Line, Text: rf.lineText(a.Line), Node: n, Verbs: []string{"GET"},
			Local: &graph.RoutePath{Text: "", File: rf.path, Line: a.Line}, Registrar: "root"})
		return
	}
}

// resourceSites gives a type the routes of its conventional methods: the ones its bases provide, the
// ones it defines, the ones its action decorator adds. They serve only where the type is mounted.
func (b *routeBuilder) resourceSites(rf *routeFile, s lexis.Scope, node int, annotsOf map[int][]lexis.Annot) {
	if len(b.lx.Routes.ResourceTypes.Actions) == 0 {
		return
	}
	// only a type some call registers on a router is a resource: decided when the references are joined
	b.resources[node] = func() { b.resourceSitesOf(rf, s, node, annotsOf) }
}

func (b *routeBuilder) resourceSitesOf(rf *routeFile, s lexis.Scope, node int, annotsOf map[int][]lexis.Annot) {
	vs := b.lx.Routes.ResourceTypes
	if len(vs.Actions) == 0 {
		return
	}
	have := map[string]bool{}
	bases := false
	for _, sup := range declHeadWords(rf, s) {
		if acts, ok := vs.Bases[sup]; ok {
			bases = true
			for _, a := range acts {
				have[a] = true
			}
		}
	}
	param := vs.DetailParam
	var methods []lexis.Scope
	for _, ms := range rf.f.Scopes {
		if ms.Kind == lexis.ScopeFunc && ms.Parent == s.ID && ms.Name != "" {
			methods = append(methods, ms)
			if _, ok := vs.Actions[ms.Name]; ok {
				have[ms.Name] = true
			}
		}
	}
	for _, a := range rf.f.Assigns {
		if a.Scope == s.ID && a.Str >= 0 && a.Str < len(rf.f.Strs) {
			for _, k := range vs.LookupKeys {
				if a.Name == k {
					param = rf.f.Strs[a.Str].Value()
				}
			}
		}
	}
	if !bases && len(have) == 0 {
		return
	}
	for _, name := range sortedMapKeys(have) {
		act := vs.Actions[name]
		local := ""
		if act.Detail {
			local = "/{" + param + "}"
		}
		line := s.Line
		for _, ms := range methods {
			if ms.Name == name {
				line = ms.Line
			}
		}
		b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: line, Text: rf.lineText(line), Node: node, Verbs: []string{act.Verb},
			Local: &graph.RoutePath{Text: local, File: rf.path, Line: line}, NeedsMount: true, Registrar: name})
	}
	for _, ms := range methods {
		for _, a := range annotsOf[ms.ID] {
			if a.Name != vs.ActionDecorator {
				continue
			}
			detail := false
			var verbs []string
			urlPath := ms.Name
			for _, arg := range a.Args {
				switch arg.Name {
				case vs.ActionArgs.Detail:
					detail = isTrueLiteral(arg.Text, vs.ActionArgs.DetailTrue)
				case vs.ActionArgs.Verbs:
					for _, w := range wordRe2.FindAllString(arg.Text, -1) {
						if v := b.lx.RouteVerb(w); v != "" && v != "ANY" {
							verbs = append(verbs, v)
						}
					}
				case vs.ActionArgs.Path:
					if v, _, ok := rf.strOf(arg); ok {
						urlPath = v
					} else if m := quotedRe.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(arg.Text, vs.ActionArgs.Path+"="))); m != nil {
						urlPath = m[2]
					}
				}
			}
			if len(verbs) == 0 {
				verbs = []string{"GET"}
			}
			local := "/" + urlPath
			if detail {
				local = "/{" + param + "}/" + urlPath
			}
			b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: a.Line, Text: rf.lineText(a.Line), Node: node, Verbs: uniqStrings(verbs),
				Local: &graph.RoutePath{Text: local, File: rf.path, Line: a.Line}, NeedsMount: true, Registrar: a.Name})
		}
	}
}

func (b *routeBuilder) callAt(rf *routeFile, off int) int {
	for i, c := range rf.f.Calls {
		if c.Off == off {
			return i
		}
	}
	return -1
}

// callSiteExists: the call at index i is a registration the call pass will make.
func (b *routeBuilder) callSiteExists(rf *routeFile, i int) bool {
	c := rf.f.Calls[i]
	if b.lx.RouteVerb(c.Name()) != "" || b.lx.RouteWord("verb_arg_calls", c.Name()) {
		if _, _, ok := b.registrarSite(rf, c); ok {
			return true
		}
		for _, arg := range c.Args[:min(len(c.Args), 1)] {
			if p := b.pathOfArg(rf, arg); shapedPath(p, len(c.Args)) || b.slashless(rf, c, p) {
				return b.lx.RouteVerb(c.Name()) != ""
			}
		}
	}
	return false
}

// declHeadWords are the words of a type declaration's head up to the end of its base list, which may
// span lines (`class V(\n  mixins.A,\n  viewsets.B,\n):`).
func declHeadWords(rf *routeFile, s lexis.Scope) []string {
	var out []string
	depth := 0
	for ln := s.Line; ln <= s.EndLine && ln < s.Line+16 && ln <= rf.f.Scopes[0].EndLine; ln++ {
		line := rf.f.LineText(ln)
		if ln == s.Line {
			if i := strings.Index(line, s.Name); i >= 0 {
				line = line[i+len(s.Name):]
			}
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		out = append(out, wordRe2.FindAllString(line, -1)...)
		depth += strings.Count(line, "(") - strings.Count(line, ")")
		if depth <= 0 {
			break
		}
	}
	return out
}

// isTrueLiteral says an argument's text is one of the spellings of true (`True`, `detail=True`).
func isTrueLiteral(text string, spellings []string) bool {
	t := strings.TrimSpace(text)
	if i := strings.LastIndex(t, "="); i >= 0 {
		t = strings.TrimSpace(t[i+1:])
	}
	return hasKey(spellings, t)
}

// freeFuncSite reads a verb decorator on a function that lives outside any type (`@get("/ping")`): the function
// is the scope of its own route, served where it stands and under whatever mounts the function (spec W8 B6).
func (b *routeBuilder) freeFuncSite(rf *routeFile, a lexis.Annot) {
	sc := rf.f.Scopes[a.Target]
	verb := b.lx.RouteVerbOfAnnot(a.Name)
	if sc.Kind != lexis.ScopeFunc || verb == "" || rf.enclosing(sc.Parent, lexis.ScopeType) >= 0 || len(a.Args) == 0 {
		return
	}
	p := b.annotPath(rf, a)
	if p == nil {
		return
	}
	b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: a.Line, Text: rf.lineText(a.Line), Node: b.funcNode(rf, a.Target),
		Verbs: []string{verb}, Local: p, Registrar: a.Name, Annot: a.Name})
}
