package graph

import (
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Channel claims attached to sites (spec W8 H). A produces/consumes claim of the model is a name the code
// passes to a call. When the only calls of the file that pass it are made on the request or response object
// of a route handler (`reply.emit("a")` in `get("/x", (req, reply) => ..)`) the name is a message of that
// request, not a channel of the service; a name written as a call expression is no name at all.

// handlerParams lists the parameter names of the function literals handed to the registration sites of a file.
func handlerParams(f *lexis.File, sites []RouteSite) map[string]bool {
	out := map[string]bool{}
	lines := map[int]bool{}
	for _, s := range sites {
		lines[s.Line] = true
	}
	for _, c := range f.Calls {
		if c.Decl || !lines[c.Line] {
			continue
		}
		for _, a := range c.Args {
			if a.Fn {
				for _, p := range a.FnParams {
					out[p] = true
				}
			}
		}
	}
	return out
}

// channelOnlyOnHandlers says every call of the file that passes name as a literal is made on a parameter of a
// route handler, and at least one call does. A literal anywhere else (a constant, an annotation, a call on
// another object) keeps the claim.
func channelOnlyOnHandlers(f *lexis.File, sites []RouteSite, name string) bool {
	if f == nil || name == "" {
		return false
	}
	h := handlerParams(f, sites)
	if len(h) == 0 {
		return false
	}
	onHandler, elsewhere := 0, 0
	inCall := map[int]bool{}
	for _, c := range f.Calls {
		if c.Decl {
			continue
		}
		for _, a := range c.Args {
			if a.Str < 0 || a.Str >= len(f.Strs) || f.Strs[a.Str].Value() != name {
				continue
			}
			inCall[a.Str] = true
			if len(c.Callee) >= 2 && h[c.Callee[0]] {
				onHandler++
			} else {
				elsewhere++
			}
		}
	}
	for i, s := range f.Strs {
		if !inCall[i] && s.Value() == name && !f.Mask[s.Off] {
			elsewhere++
		}
	}
	for _, a := range f.Annots {
		for _, x := range a.Args {
			if strings.Contains(x.Text, name) {
				elsewhere++
			}
		}
	}
	return onHandler > 0 && elsewhere == 0
}

// channelIsExpression says a claimed channel name is a call expression.
func channelIsExpression(name string) bool {
	n := strings.TrimSpace(name)
	return strings.Contains(n, "(") && strings.HasSuffix(n, ")")
}

// precisionChannelSite applies the W8 rules to a claim; it returns true when the claim is dropped.
func (g *Graph) precisionChannelSite(filePath, raw, name string) bool {
	if (channelIsExpression(raw) || channelIsExpression(name)) && !g.channelExprResolves(filePath, raw) {
		g.precisionResolve(filePath, OutcomeDropped, CodeChannelExpr, "channel "+name, "the name is a call expression, not a name")
		return true
	}
	if code, why := g.channelPositive(filePath, name); code == CodeChUnsure {
		if g.rc != nil {
			g.noteFact(StageResolve, g.rc.file, g.rc.fact, OutcomeKept, code, why)
		}
	} else if code != "" {
		g.precisionResolve(filePath, OutcomeDropped, code, "channel "+name, why)
		return true
	}
	c := g.domainConfig
	if c == nil || c.RouteModel == nil {
		return false
	}
	sites := c.RouteModel.SitesOf(filePath)
	if len(sites) == 0 {
		return false
	}
	var ss []RouteSite
	for _, i := range sites {
		ss = append(ss, c.RouteModel.Sites[i])
	}
	fs := g.callSites(filePath)
	if fs == nil || fs.f == nil {
		return false
	}
	if channelOnlyOnHandlers(fs.f, ss, name) {
		g.precisionResolve(filePath, OutcomeDropped, CodeChannelNoSite, "channel "+name, "the name is passed only to calls on the request or response of a route handler")
		return true
	}
	return false
}

// channelExprResolves says the value resolver reads a call expression as a name: a configuration entry that
// holds a channel, or a value made of literals. Only an expression nothing resolves is dropped.
func (g *Graph) channelExprResolves(filePath, expr string) bool {
	c := g.domainConfig
	if c == nil {
		return false
	}
	if _, ok := c.ChannelEntry(filePath, expr); ok {
		return true
	}
	v := g.resolver().Resolve(filePath, expr, 0)
	if v.Empty() {
		return false
	}
	if p := v.Parts[0]; len(v.Parts) == 1 && (p.Kind == PartKey || p.Kind == PartEnv) {
		_, ok := c.lookupChannel(filePath, p.Text)
		return ok
	}
	return v.Known() && v.Parts[0].Kind == PartLit
}
