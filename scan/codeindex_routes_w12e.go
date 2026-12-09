package scan

import (
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Group constructors that take their parent router as an argument (spec W12e E2):
//
//	v1   := make(api, BASE)       // a call whose first argument is a router value
//	zebs := make(v1, "/zebs")     // ... and whose result is used as a router
//	reg(zebs, "", h)              // a site registered on the result
//
// The call makes a child router of the router it is handed, under the path argument (a literal, or a name or an
// expression the value resolver reads where the route is composed). The chain composes like a receiver-style
// group (`zebs := v1.group("/zebs")`). It is the structure that decides: the call's own name is no word of any
// lexicon row.

type argGroup struct {
	parent string // the router the call is handed
	assign int    // index of the assignment that holds the result
	path   int    // index of the path argument
}

// argGroups finds the calls of the file that make a child router of their first argument and whose result is used as
// a router: the receiver of a registration site, the router of an argument-style site, or the parent of another such
// call. site is the dry-run set of registration calls (by call index).
func (b *routeBuilder) argGroups(rf *routeFile, site map[int]bool) {
	f := rf.f
	type cand struct {
		ci   int
		ag   argGroup
		name string
	}
	var cands []cand
	// a name the scope binds twice stands for no one router: nothing is guessed
	bound := map[[2]interface{}]int{}
	for _, a := range f.Assigns {
		if a.Recv == "" && (a.Kind == "decl" || a.Kind == "assign") && a.Name != "" {
			bound[[2]interface{}{a.Scope, a.Name}]++
		}
	}
	for ai, a := range f.Assigns {
		if bound[[2]interface{}{a.Scope, a.Name}] > 1 {
			continue
		}
		if a.Recv != "" || (a.Kind != "decl" && a.Kind != "assign") || a.Expr == "" || a.Name == "" {
			continue
		}
		end := a.ExprOff + len(a.Expr)
		best := -1
		for _, ci := range rf.callsIn(a.ExprOff, end) {
			c := f.Calls[ci]
			if c.Decl || c.Chained || c.Recv >= 0 || c.Off < a.ExprOff || c.End > end {
				continue
			}
			if best < 0 || c.End-c.Off > f.Calls[best].End-f.Calls[best].Off {
				best = ci
			}
		}
		if best < 0 {
			continue
		}
		c := f.Calls[best]
		// the call is the whole value: nothing of the expression is left of it but a prefix word and nothing follows it
		if strings.TrimSpace(string(f.Src[c.End:minInt(end, len(f.Src))])) != "" || site[best] || rf.argSite[c.Off] || b.declaresFunc(rf, c) {
			continue
		}
		if rf.f.Calls[best].Block >= 0 {
			continue
		}
		ag, ok := b.argGroupShape(rf, c)
		if !ok {
			continue
		}
		ag.assign = ai
		cands = append(cands, cand{ci: best, ag: ag, name: a.Name})
	}
	if len(cands) == 0 {
		return
	}
	// a name is a router when a registration site is made on it, or a call of the same kind takes it as its parent
	used := map[string]bool{}
	for i, c := range f.Calls {
		switch {
		case rf.argSite[c.Off] && len(c.Args) > 0:
			used[strings.TrimSpace(c.Args[0].Text)] = true
		case site[i] && len(c.Callee) >= 2:
			used[c.Callee[0]] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, cd := range cands {
			if used[cd.name] && !used[cd.ag.parent] {
				used[cd.ag.parent], changed = true, true
			}
		}
	}
	for _, cd := range cands {
		if !used[cd.name] {
			continue
		}
		if rf.argGroup == nil {
			rf.argGroup = map[int]argGroup{}
		}
		rf.argGroup[f.Calls[cd.ci].Off] = cd.ag
	}
}

// argGroupShape reads the call: a router value first, then exactly one path (a literal, or a name or an expression).
func (b *routeBuilder) argGroupShape(rf *routeFile, c lexis.Call) (argGroup, bool) {
	var none argGroup
	if len(c.Args) < 2 || len(c.Callee) == 0 {
		return none, false
	}
	first := c.Args[0]
	if first.Name != "" || first.Fn || first.Str >= 0 || len(first.Items) > 0 || len(first.Pairs) > 0 {
		return none, false
	}
	name := strings.TrimSpace(first.Text)
	if !identRe.MatchString(name) || b.lx.IsControlKeyword(name) || isLiteralText(name) || !b.routerValue(rf, c, name) {
		return none, false
	}
	lit, ref := -1, -1
	nlit, nref := 0, 0
	for i, a := range c.Args[1:] {
		if a.Name != "" || a.Fn || len(a.Items) > 0 || len(a.Pairs) > 0 {
			return none, false
		}
		if v, interp, ok := rf.strOf(a); ok {
			if !interp && isPathLiteral(v, len(c.Args)) {
				lit, nlit = i+1, nlit+1
				continue
			}
			return none, false
		}
		t := strings.TrimSpace(a.Text)
		if concatPathRe.MatchString(t) || identRe.MatchString(t) && !isLiteralText(t) && !b.lx.IsControlKeyword(t) {
			ref, nref = i+1, nref+1
			continue
		}
		return none, false
	}
	switch {
	case nlit == 1:
		return argGroup{parent: name, path: lit}, true
	case nlit == 0 && nref == 1:
		return argGroup{parent: name, path: ref}, true
	}
	return none, false
}

// argGroupPath is the path the call states, in the shape of the route model.
func (b *routeBuilder) argGroupPath(rf *routeFile, c lexis.Call, ag argGroup) *graph.RoutePath {
	a := c.Args[ag.path]
	if v, interp, ok := rf.strOf(a); ok && !interp {
		return &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
	}
	t := strings.TrimSpace(a.Text)
	return &graph.RoutePath{Text: t, Expr: true, Guess: !concatPathRe.MatchString(t), File: rf.path, Line: a.Line}
}

// makeArgGroup makes the value node of a group call under the router it is handed.
func (b *routeBuilder) makeArgGroup(rf *routeFile, c lexis.Call, ag argGroup) int {
	rc := c
	rc.Callee = []string{ag.parent, c.Name()} // the call acts on the router it is handed
	parent := b.ctx(rf, rc)
	id := b.node(rf.path+"#value#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "value", Name: c.Name(), Ctor: c.Name(), Gen: true})
	if _, ok := b.valScope[id]; !ok {
		b.valScope[id] = c.Scope
	}
	b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: parent, To: id, Prefix: b.argGroupPath(rf, c, ag), Site: rf.site(c.Line), Gen: true})
	b.placeValue(rf, c, id)
	b.bindVar(rf, rf.f.Assigns[ag.assign], id)
	rf.made = true
	return id
}
