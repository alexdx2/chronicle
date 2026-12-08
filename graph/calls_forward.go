package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Forwarding (spec W8 K4): a route handler that passes its incoming request or context parameter to
// a sink (directly, or through a wrapper it calls with that parameter) whose address ends with a
// value read from it (a path, wildcard or parameter read) forwards the request: the method is the
// verbs of the route (a verb-less or ANY route: ANY), the path is the literal part of the address
// plus `/*`. The fact sits at the handler's call line. No proxy vocabulary: the shape is the data
// flow from the handler's parameter into the address.

// wholeIdents are the plain names a call receives as whole arguments.
func wholeIdents(c lexis.Call) []string {
	var out []string
	for _, a := range c.Args {
		t := strings.TrimSpace(a.Text)
		if a.Name == "" && a.Str < 0 && plainName(lexicon.Default(), t) {
			out = append(out, strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(t, "this."), "self."), "@"))
		}
	}
	return out
}

// endsOnRead says the address ends with a piece read from a value: an unknown piece, or a member of
// one of the names the sink receives.
func endsOnRead(s *CallSite) bool {
	n := len(s.URL.Parts)
	if n < 2 {
		return false
	}
	last := s.URL.Parts[n-1]
	switch last.Kind {
	case PartUnknown:
		return true
	case PartParam:
		head := strings.Split(last.Text, ".")[0]
		for _, id := range s.argIdents {
			if id == head && strings.Contains(last.Text, ".") {
				return true
			}
		}
	}
	return false
}

// handlerOf finds the route a call is made in the handler of, and the parameters of that handler:
// a function literal argument of the registration, a function the registration names, or a
// function an annotation registers.
func (g *Graph) handlerOf(fs *fileSites, c lexis.Call) (*RouteSite, []string) {
	cfg := g.domainConfig
	if cfg == nil || cfg.RouteModel == nil || fs.f == nil {
		return nil, nil
	}
	m := cfg.RouteModel
	f := fs.f
	fn := -1
	for _, sc := range ancestors(f, c.Scope) {
		if f.Scopes[sc].Kind == lexis.ScopeFunc && f.Scopes[sc].Name != "" {
			fn = sc
			break
		}
	}
	for _, i := range m.SitesOf(fs.file) {
		rs := &m.Sites[i]
		if rs.Client || rs.File != fs.file {
			continue
		}
		for _, rc := range f.Calls {
			if rc.Line != rs.Line || rc.Decl {
				continue
			}
			for _, a := range rc.Args {
				if (a.Fn || a.Lambda >= 0) && c.Off >= a.BodyOff && c.Off < a.BodyEnd {
					return rs, a.FnParams
				}
				if fn >= 0 && strings.TrimSpace(a.Text) != "" && lastIdent(a.Text) == f.Scopes[fn].Name {
					return rs, f.Scopes[fn].Params
				}
			}
		}
	}
	return nil, nil
}

// applyForwarding rewrites the sites of a file that forward the request of their route handler.
func (g *Graph) applyForwarding(file string, sites []*CallSite) {
	fs := g.callSites(file)
	if fs.f == nil {
		return
	}
	for _, s := range sites {
		if s.fwdDone || !s.endsRead || len(s.argIdents) == 0 {
			continue
		}
		var call *lexis.Call
		for i := range fs.f.Calls {
			c := &fs.f.Calls[i]
			if c.Line == s.Line && !c.Decl && c.Scope == s.Scope {
				call = c
				break
			}
		}
		if call == nil {
			continue
		}
		rs, params := g.handlerOf(fs, *call)
		if rs == nil {
			continue
		}
		hit := false
		for _, id := range s.argIdents {
			for _, p := range params {
				if id == strings.TrimLeft(p, "$") {
					hit = true
				}
			}
		}
		if !hit {
			continue
		}
		if s.readKey != "" && (rs.Local == nil || routeNamesParam(rs.Local.Text, s.readKey)) {
			// the address ends with the read of a named parameter of the route (`/users/:id`), or of a key the
			// route does not show to be its wildcard: the handler calls out with a value of its request, it
			// does not pass the request on
			s.fwdDone = true
			g.note(Disposition{File: file, Line: s.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallForwardNamed,
				Detail: "the address ends with the read of the named parameter " + s.readKey + " of the route at line " + itoa(rs.Line) + ": an ordinary call, not a forwarded request"})
			continue
		}
		s.fwdDone = true
		method := "ANY"
		if len(rs.Verbs) == 1 && !strings.EqualFold(rs.Verbs[0], "ANY") {
			method = strings.ToUpper(rs.Verbs[0])
		}
		parts := append([]Part{}, s.URL.Parts[:len(s.URL.Parts)-1]...)
		if n := len(parts); n > 0 && parts[n-1].Kind == PartLit {
			parts[n-1].Text = strings.TrimRight(parts[n-1].Text, "/")
		}
		parts = append(parts, Part{Kind: PartLit, Text: "/*"})
		was := s.Target()
		s.URL.Parts = parts
		s.Method = method
		g.note(Disposition{File: file, Line: s.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeRewritten, Code: CodeCallForward,
			Detail: "the handler of the route at line " + itoa(rs.Line) + " forwards its request: " + was + " -> " + method + " " + s.Target()})
	}
}

var (
	readCallKeyRe = regexp.MustCompile(`\(\s*["'` + "`" + `]([^"'` + "`" + `]+)["'` + "`" + `]\s*\)[\s)]*$`)
	readIndexRe   = regexp.MustCompile(`\[\s*["'` + "`" + `]([^"'` + "`" + `]+)["'` + "`" + `]\s*\][\s)]*$`)
	readMemberRe  = regexp.MustCompile(`\.\s*([A-Za-z_$][\w$]*)[\s)]*$`)
	pathWordRe    = regexp.MustCompile(`[A-Za-z_]\w*`)
)

// readKeyOf is the literal key of the read an address ends with: `base + c.Param("id")` -> id,
// `base + req.params["id"]` -> id, `base + req.params.id` -> id. The address is the argument of the
// sink, or the expression a plain name argument was assigned. "" when it ends with no keyed read.
func readKeyOf(f *lexis.File, c lexis.Call) string {
	for _, a := range c.Args {
		t := strings.TrimSpace(a.Text)
		if a.Name != "" || a.Str >= 0 && len(a.Text) < 2 {
			continue
		}
		if plainName(lexicon.Default(), t) {
			name := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(t, "this."), "self."), "@")
			var def *lexis.Assign
			for i := range f.Assigns {
				as := &f.Assigns[i]
				if as.Name == name && as.Recv == "" && as.Line <= c.Line && as.Expr != "" && (def == nil || as.Line >= def.Line) {
					def = as
				}
			}
			if def == nil {
				continue
			}
			t = strings.TrimSpace(def.Expr)
		}
		for _, re := range []*regexp.Regexp{readCallKeyRe, readIndexRe} {
			if m := re.FindStringSubmatch(t); m != nil && strings.ContainsAny(t, "+.") {
				return m[1]
			}
		}
		if m := readMemberRe.FindStringSubmatch(t); m != nil && strings.Contains(t, "+") {
			return m[1]
		}
	}
	return ""
}

// routeNamesParam says the route path declares key as a named parameter (`:id`, `{id}`, `<id>`,
// `[id]`, `$id`, `{id:[0-9]+}`); a catch-all segment (`*`, `*rest`, `{rest:.*}`) is a wildcard, not a named parameter.
func routeNamesParam(routePath, key string) bool {
	for _, seg := range strings.Split(routePath, "/") {
		if !strings.ContainsAny(seg, ":{<[$") || strings.ContainsAny(seg, "*+") || strings.Contains(seg, "...") {
			continue
		}
		for _, w := range pathWordRe.FindAllString(seg, -1) {
			if w == key {
				return true
			}
		}
	}
	return false
}
