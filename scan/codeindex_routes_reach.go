package scan

import (
	"sort"

	"github.com/alexdx2/chronicle-core/internal/lexis"

	"github.com/alexdx2/chronicle-core/graph"
)

// Reachability (spec W8 B6). Declarative sites (annotations, filesystem routes, tables) keep their rules.
// An imperative site, one registered on a value or on a function parameter, is served only when a root
// reaches it through mounts and calls. The repository teaches what a part is: a value made by the same
// constructor as a value that something mounts is a part, and so is a function that registers on its
// parameter; neither is a root, so neither serves anything until it is mounted or called. A unit that
// would be left with no root at all keeps everything served: a root that was not understood must not
// empty a service.

func (b *routeBuilder) ctorOf(n int, depth int) string {
	nd := b.m.Nodes[n]
	if nd.Ctor != "" {
		return nd.Ctor
	}
	if nd.Kind == "var" {
		if rf := b.files[nd.File]; rf != nil {
			scope, scoped := b.varScope[n]
			for _, a := range rf.f.Assigns {
				if a.Name != nd.Name || a.Recv != "" || a.Expr == "" || scoped && a.Scope != scope {
					continue // a name declared in another scope is another value
				}
				end := a.ExprOff + len(a.Expr)
				for _, c := range rf.f.Calls {
					if !c.Decl && c.End == end && c.Off >= a.ExprOff {
						return c.Name()
					}
				}
			}
		}
		return ""
	}
	if depth < 8 {
		for _, mt := range b.m.Mounts {
			if mt.To == n && mt.Inner {
				return b.ctorOf(mt.From, depth+1)
			}
		}
	}
	return ""
}

func (b *routeBuilder) reach(moduleDir func(string) string) {
	has := b.bearing()
	mounted := map[int]bool{}
	for _, mt := range b.m.Mounts {
		if !mt.Inner && !mt.Via {
			mounted[mt.To] = true
		}
	}
	imperative := func(i int) bool {
		k := b.m.Nodes[i].Kind
		return (k == "var" || k == "value") && has[i] && !b.m.Nodes[i].Sub
	}
	// a value that mounts another value is a root, whatever made it: the repository shows a part by what
	// mounts it, and a router that mounts a router made by the same constructor is the application
	mounts := map[int]bool{}
	for _, mt := range b.m.Mounts {
		if !mt.Inner && !mt.Via && mt.From >= 0 && mounted[mt.To] && b.reachesValue(mt.To, 0) {
			mounts[mt.From] = true
		}
	}
	mountedCtors := map[string]map[string]bool{}
	for i := range b.m.Nodes {
		if imperative(i) && mounted[i] {
			if ct := b.ctorOf(i, 0); ct != "" {
				u := moduleDir(b.m.Nodes[i].File)
				if mountedCtors[u] == nil {
					mountedCtors[u] = map[string]bool{}
				}
				mountedCtors[u][ct] = true
			}
		}
	}
	parts := map[string][]int{}
	roots := map[string]int{}
	for i := range b.m.Nodes {
		if !imperative(i) || mounted[i] {
			continue
		}
		u := moduleDir(b.m.Nodes[i].File)
		if ct := b.ctorOf(i, 0); ct != "" && mountedCtors[u][ct] && !mounts[i] {
			parts[u] = append(parts[u], i)
		} else {
			roots[u]++
		}
	}
	units := make([]string, 0, len(parts))
	for u := range parts {
		units = append(units, u)
	}
	sort.Strings(units)
	for _, u := range units {
		if roots[u] == 0 {
			first := b.m.Nodes[parts[u][0]]
			b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: first.File, Code: graph.CodeReachNoRoot,
				Detail: "the unit " + u + " has routes and no root; everything stays served"})
			continue
		}
		for _, i := range parts[u] {
			b.m.Nodes[i].Unreached = true
		}
	}
	// a value a chain builds inside a function is reached only when the function is: called, referenced, annotated,
	// an override of an external type's method, or an entry point (spec W9 R8.2)
	called := map[int]bool{}
	for _, mt := range b.m.Mounts {
		if !mt.Inner && mt.From >= 0 {
			called[mt.To] = true
		}
	}
	for i := range b.m.Nodes {
		sc, ok := b.valScope[i]
		n := b.m.Nodes[i]
		if !ok || n.Kind != "value" || !has[i] || mounted[i] || n.Sub || n.Unreached || roots[moduleDir(n.File)] == 0 {
			continue
		}
		rf := b.files[n.File]
		if rf == nil {
			continue
		}
		fs := rf.enclosing(sc, lexis.ScopeFunc)
		name := ""
		if fs >= 0 {
			if b.funcReached(rf, fs, called) {
				continue
			}
			name = rf.funcName(rf.f.Scopes[fs])
		} else {
			// an expression-bodied function has no scope of its own: its declaration is the call that precedes the chain
			dc, ok := b.exprBodyDecl(rf, sc, n)
			if !ok || b.lx.RouteWord("entry_funcs", dc.Name()) || b.callNamed(dc.Name()) || annotatedAt(rf, dc.Line) {
				continue
			}
			name = dc.Name()
		}
		b.m.Nodes[i].Unreached = true
		b.m.Nodes[i].Why = "built in " + name + ", which nothing calls"
	}
	for i, n := range b.m.Nodes {
		// a function that registers on its parameter is reached through its callers; a unit with no root
		// at all (its routes are registered on a global) keeps it served
		if n.Kind == "func" && n.ParamFn && has[i] && !mounted[i] && roots[moduleDir(n.File)] > 0 {
			if b.unresolved[n.Name] {
				// a call of this name exists and resolved to nothing: it may be the one that reaches this function (spec W9 R5.3)
				b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: n.File, Code: graph.CodeReachUnsure,
					Detail: n.Name + " registers on a parameter and no resolved call reaches it, but a call of that name did not resolve: its routes stay served, unprefixed"})
				continue
			}
			b.m.Nodes[i].Unreached = true
		}
	}
}

// funcReached says something reaches a function: a call or a reference mounted it, an annotation or decorator
// names it, it overrides a method of a type from outside the repository, or the runtime starts it.
func (b *routeBuilder) funcReached(rf *routeFile, fs int, called map[int]bool) bool {
	s := rf.f.Scopes[fs]
	if b.lx.RouteWord("entry_funcs", rf.funcName(s)) {
		return true
	}
	if called[b.funcNode(rf, fs)] {
		return true
	}
	for _, a := range rf.f.Annots {
		if a.Target == fs {
			return true
		}
	}
	// a method of a type that has a supertype: it may override what the supertype's framework calls
	if s.Parent > 0 && s.Parent < len(rf.f.Scopes) && rf.f.Scopes[s.Parent].Kind == lexis.ScopeType && len(supertypes(rf.f, rf.f.Scopes[s.Parent])) > 0 {
		return true
	}
	// a function nested in another one is reached with it
	if p := rf.enclosing(s.Parent, lexis.ScopeFunc); p >= 0 {
		return b.funcReached(rf, p, called)
	}
	return false
}

// exprBodyDecl finds the function declaration an expression body (`fun f(): T = build().get(..)`) belongs to: the
// declaration call of the scope that stands on the line of the chain's head, before it.
func (b *routeBuilder) exprBodyDecl(rf *routeFile, scope int, n graph.RouteNode) (lexis.Call, bool) {
	var best lexis.Call
	found := false
	headOff := -1
	for _, c := range rf.f.Calls {
		if !c.Decl && c.Scope == scope && c.Name() == n.Ctor && (headOff < 0 || c.Off < headOff) {
			headOff = c.Off
		}
	}
	if headOff < 0 {
		return best, false
	}
	for _, c := range rf.f.Calls {
		if c.Decl && c.Scope == scope && c.Off < headOff && c.Line >= rf.f.LineOf(headOff)-1 && (!found || c.Off > best.Off) {
			best, found = c, true
		}
	}
	return best, found
}

// callNamed says some call of the repository (not a declaration) has the name as its last callee segment.
func (b *routeBuilder) callNamed(name string) bool {
	if b.calledNames == nil {
		b.calledNames = map[string]bool{}
		for _, rf := range b.files {
			for _, c := range rf.f.Calls {
				if !c.Decl {
					b.calledNames[c.Name()] = true
				}
			}
			for _, a := range rf.f.Assigns {
				_ = a
			}
		}
	}
	return b.calledNames[name]
}

func annotatedAt(rf *routeFile, line int) bool {
	for _, a := range rf.f.Annots {
		if a.Line == line || a.Line == line-1 {
			return true
		}
	}
	return false
}

// reachesValue says a mounted scope is a value (a variable or a chain's value), or a region that mounts one: a value
// that mounts a function or a type is no application of its own (spec W9 R8).
func (b *routeBuilder) reachesValue(n, depth int) bool {
	switch b.m.Nodes[n].Kind {
	case "var", "value":
		return true
	case "region":
		if depth < 4 {
			for _, mt := range b.m.Mounts {
				if mt.From == n && b.reachesValue(mt.To, depth+1) {
					return true
				}
			}
		}
	}
	return false
}
