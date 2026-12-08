package scan

import (
	"sort"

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
		if !mt.Inner && !mt.Via && mt.From >= 0 && mounted[mt.To] {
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
	for i, n := range b.m.Nodes {
		// a function that registers on its parameter is reached through its callers; a unit with no root
		// at all (its routes are registered on a global) keeps it served
		if n.Kind == "func" && n.ParamFn && has[i] && !mounted[i] && roots[moduleDir(n.File)] > 0 {
			b.m.Nodes[i].Unreached = true
		}
	}
}
