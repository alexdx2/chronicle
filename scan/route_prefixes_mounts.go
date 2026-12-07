package scan

import (
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// Mounted routers. Express, FastAPI, Flask, Django, chi, gin and ASP.NET all
// let one file hand a router that another file defines to a parent under a
// prefix. The collectors find the mount calls (an edge: parent file, receiver,
// prefix, target file); this resolver computes the prefix of every target file
// through chains of mounts.
//
// A file's routes sit under  above + reg  where reg is the prefix of the mount
// that registers it and above is everything over the mounting file. A mount
// made on a router the parent itself defines also passes that router's own
// prefix down (Rules.Own), because the model, reading the child, cannot see it.
// What cannot be decided leaves the file alone and says why.

// mountEdge is one mount call.
type mountEdge struct {
	from   string // file with the mount call
	recv   string // receiver variable ("" when unknown)
	target string // file of the mounted router
	prefix string // the mount's own prefix, including any in-file group prefix
	// expr is a prefix written as a name (a constant defined in another file);
	// explicit says the call has a prefix argument, so a name nothing defines is
	// a limitation, not a middleware.
	expr     string
	explicit bool
	site     graph.PrefixSite
	// extra are further lines the prefix is composed of (the enclosing route
	// blocks of a Ktor call).
	extra []graph.PrefixSite
}

// mountRules says how a framework reads mounts.
type mountRules struct {
	framework string
	layer     int
	// override: an explicit registration prefix replaces the router's own
	// (Flask url_prefix) instead of adding to it (FastAPI, Express).
	override bool
	// own is the in-file prefix of the receiver router in file ("" if none).
	own func(file, recv string) string
	// replace is the in-file prefix of the target a registration overrides.
	replace func(target string) (string, bool)
	// root says a file with no incoming mount is the application itself.
	root func(file string) bool
	// several says a file declares more than one router, so a prefix cannot be
	// pinned to its routes.
	several func(file string) bool
}

type mountResult struct {
	above, reg string
	replace    string
	sites      []graph.PrefixSite
	ok         bool
}

// resolveMountChains computes the prefix of every target file and records it.
func (c *routeCtx) resolveMountChains(r mountRules, edges []mountEdge) {
	byTarget := map[string][]mountEdge{}
	for _, e := range edges {
		if e.expr != "" {
			v, ok := c.constPath(e.expr)
			if !ok || !strings.HasPrefix(v, "/") && e.explicit == false {
				if e.explicit {
					c.note(r.framework, e.from, "the mount prefix "+e.expr+" is not a literal and no constant defines it; no prefix applied")
				}
				continue
			}
			e.prefix = v
		}
		if e.target != "" && e.target != e.from {
			byTarget[e.target] = append(byTarget[e.target], e)
		}
	}
	memo := map[string]*mountResult{}
	var resolve func(file string, depth int) *mountResult
	resolve = func(file string, depth int) *mountResult {
		if m, ok := memo[file]; ok {
			return m
		}
		res := &mountResult{}
		memo[file] = res // a cycle resolves to nothing
		es := byTarget[file]
		if len(es) == 0 || depth > 8 {
			return res
		}
		if r.several != nil && r.several(file) {
			c.note(r.framework, file, "the file declares several routers; the mounted prefix cannot be pinned to its routes")
			return res
		}
		var full []string
		var results []mountResult
		for _, e := range es {
			above := ""
			var sites []graph.PrefixSite
			if len(byTarget[e.from]) > 0 {
				p := resolve(e.from, depth+1)
				if !p.ok {
					c.note(r.framework, file, "the router that mounts it ("+e.from+") has no resolvable prefix; no prefix applied")
					return res
				}
				if r.several != nil && r.several(e.from) {
					c.note(r.framework, file, "the mounting file declares several routers; no prefix applied")
					return res
				}
				own := ""
				if r.own != nil {
					own = r.own(e.from, e.recv)
				}
				if r.override && p.reg != "" {
					own = ""
				}
				above = p.above + "/" + p.reg + "/" + own
				sites = append(sites, p.sites...)
			} else if r.root != nil && !r.root(e.from) {
				c.note(r.framework, file, "the file that mounts it ("+e.from+") is neither an application nor mounted itself; no prefix applied")
				return res
			} else if r.own != nil {
				// the application file mounts on a router it defines itself
				// (Koa new Router({prefix}), Hono basePath, APIRouter(prefix=)):
				// that router's own prefix is part of the path
				above = "/" + r.own(e.from, e.recv)
			}
			one := mountResult{above: graph.NormalizePrefix(above), reg: graph.NormalizePrefix(e.prefix), sites: append(append(sites, e.extra...), e.site), ok: true}
			if r.override && one.reg != "" && r.replace != nil {
				rep, ok := r.replace(file)
				if !ok {
					c.note(r.framework, file, "the file declares several blueprints; the registration prefix cannot override the right one")
					return res
				}
				one.replace = rep
			}
			full = append(full, graph.NormalizePrefix(one.above+"/"+one.reg)+"|"+one.replace)
			results = append(results, one)
		}
		for _, f := range full[1:] {
			if f != full[0] {
				c.note(r.framework, file, "the router is mounted under two different prefixes ("+strings.Split(full[0], "|")[0]+" and "+strings.Split(f, "|")[0]+"); no prefix applied")
				return res
			}
		}
		*res = results[0]
		for _, o := range results[1:] {
			res.sites = append(res.sites, o.sites...)
		}
		return res
	}
	for _, target := range sortedMapKeys(byTarget) {
		res := resolve(target, 0)
		if !res.ok {
			continue
		}
		prefix := graph.NormalizePrefix(res.above + "/" + res.reg)
		if prefix == "" && res.replace == "" {
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: r.framework, Layer: r.layer, Files: []string{target},
			Prefix: prefix, Replace: res.replace, Sites: res.sites})
	}
}
