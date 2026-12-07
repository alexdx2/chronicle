package graph

import (
	"sort"
	"strings"
)

// The route model (spec W7 B4). Routes are registration SITES (a place that
// says "this verb, this path, served by this handler"), SCOPES the sites live
// in (a controller class, a router object, a function that registers routes, a
// block that a mounting call opens) and MOUNTS (scope T is reachable under
// prefix P from scope S). The scan (scan/codeindex_routes.go) reads sites,
// scopes and mounts from the code with the lexical layer; this file composes
// the full path of a site once, from the unit prefixes, the mounts and the
// scope's own prefix, and routes.go matches the model's endpoint claims to the
// sites. Nothing here names a language or a framework: the words that make a
// call a site or a mount are rows of scan/builtin/lexicon.yaml.

// RoutePath is a path as the code writes it: a literal, or an expression
// (a constant, a concatenation) the value resolver reads where it is composed.
type RoutePath struct {
	Text string
	Expr bool
	// Guess: an identifier in the position of a prefix (`app.use(BASE, router)`): a prefix only when it reads as a path.
	Guess bool
	File  string
	Line  int
}

// RouteNode is a scope: something sites live in and mounts connect.
type RouteNode struct {
	File string
	Kind string // type | func | var | region | file
	Name string
	// Own is the prefix the scope itself carries (a class-level path, a
	// router created with a prefix); Site is the line that writes it.
	Own     *RoutePath
	OwnSite PrefixSite
	// Sub: the scope is a sub-router (made by a constructor that only builds a part of an
	// application): it serves its routes only where something mounts it.
	Sub bool
	// Inert: a function that serves its routes only when the code registers it (a bean-like
	// registration annotation inside a type that carries none of the holder annotations): nothing
	// registers it, so it serves nothing.
	Inert bool
}

// RouteSite is a place that registers a route.
type RouteSite struct {
	File string
	Line int
	Text string // the trimmed source line: what an evidence row asserts
	Node int
	// Verbs: none = verb-less (the registration states no verb); several =
	// a multi-verb mapping.
	Verbs []string
	// Local is the path literal at the site; nil when the site has none (a
	// class-level mapping, a method of a mounted servlet).
	Local     *RoutePath
	Registrar string // the callee or annotation name that registered it
	// NeedsMount: the site serves only when its scope is reached, by a prefix of
	// its own or a mount (a servlet's doGet).
	NeedsMount bool
	// Client: a declaration with no implementation in the repository: a call,
	// not a route.
	Client bool
	// FS: a filesystem route; Local is the whole path under the unit.
	FS bool
	// Serve is the line that serves the route when it is not the site's own
	// (an override of a generated interface method).
	Serve *PrefixSite
	// Bare: the route is served outside the unit-wide prefixes.
	Bare bool
	// Annot names the annotation that registered the site (only_annots rows of
	// the unit prefixes), "" for a call.
	Annot string
}

// RouteMount says: scope To is reachable under Prefix from scope From. From -1
// is the unit root. Replace: the prefix overrides To's own (a registration that
// repeats the prefix argument the scope was created with).
type RouteMount struct {
	From, To int
	Prefix   *RoutePath
	Replace  bool
	Site     PrefixSite
}

// RouteModel is what the scan read of the routes of a repository.
type RouteModel struct {
	Nodes  []RouteNode
	Sites  []RouteSite
	Mounts []RouteMount

	in      map[int][]int
	byFile  map[string][]int
	builtAt int
}

func (m *RouteModel) index() {
	if m == nil || m.in != nil && m.builtAt == len(m.Sites)+len(m.Mounts) {
		return
	}
	m.in = map[int][]int{}
	m.byFile = map[string][]int{}
	for i, mt := range m.Mounts {
		m.in[mt.To] = append(m.in[mt.To], i)
	}
	for i, s := range m.Sites {
		m.byFile[s.File] = append(m.byFile[s.File], i)
		if s.Serve != nil && s.Serve.File != s.File {
			m.byFile[s.Serve.File] = append(m.byFile[s.Serve.File], i)
		}
	}
	m.builtAt = len(m.Sites) + len(m.Mounts)
}

// SitesOf lists the indexes of the sites a file holds or serves.
func (m *RouteModel) SitesOf(file string) []int {
	if m == nil {
		return nil
	}
	m.index()
	return m.byFile[file]
}

// RootChain is one way a scope is reached from the root of its unit: the
// prefix segments of the mounts (outermost first), the scope's own prefix, and
// the lines that declare them.
type RootChain struct {
	Mount []string
	Own   []string
	Sites []PrefixSite
	// Reached: a mount or a prefix of the scope's own took part.
	Reached bool
	// Mounted: the scope was reached through a mount (not a root, not only its own prefix).
	Mounted bool
	// Dead: the chain starts at an inert scope.
	Dead bool
}

const maxRouteDepth = 12

// chains lists every way node is reached from a root. A scope with no incoming
// mount is a root itself; one mounted twice is served twice.
func (m *RouteModel) chains(node int, c *routeComposer, depth int, visiting map[int]bool) []RootChain {
	if node < 0 || node >= len(m.Nodes) || depth > maxRouteDepth || visiting[node] {
		return nil
	}
	visiting[node] = true
	defer delete(visiting, node)
	n := m.Nodes[node]
	ownSegs, ownSites, ownOK := c.resolve(n.Own, n.OwnSite)
	var out []RootChain
	for _, mi := range m.in[node] {
		mt := m.Mounts[mi]
		if mt.From == node || mt.From >= 0 && visiting[mt.From] {
			continue // a cycle serves nothing new
		}
		preSegs, preSites, preOK := c.resolve(mt.Prefix, mt.Site)
		if !preOK {
			if !mt.Prefix.Guess {
				c.note(mt.Site.File, "the prefix of a mount ("+mt.Prefix.Text+") is not a literal; no prefix applied")
			}
			preSegs, preSites = nil, nil
		}
		bases := []RootChain{{}}
		if mt.From >= 0 {
			bases = m.chains(mt.From, c, depth+1, visiting)
			if len(bases) == 0 {
				bases = []RootChain{{}}
			}
		}
		for _, b := range bases {
			ch := RootChain{Mount: append(append(append([]string{}, b.Mount...), b.Own...), preSegs...), Reached: true, Mounted: true, Dead: b.Dead}
			ch.Sites = append(append([]PrefixSite{}, b.Sites...), preSites...)
			if !mt.Replace && ownOK {
				ch.Own = ownSegs
				ch.Sites = append(ch.Sites, ownSites...)
			}
			out = append(out, ch)
		}
	}
	if len(out) == 0 {
		ch := RootChain{Dead: n.Inert}
		if ownOK {
			ch.Own, ch.Sites, ch.Reached = ownSegs, ownSites, len(ownSegs) > 0
		} else if n.Own != nil {
			c.note(n.OwnSite.File, "the prefix of a scope ("+n.Own.Text+") is not a literal; no prefix applied")
		}
		out = []RootChain{ch}
	}
	return dedupChains(out)
}

func dedupChains(in []RootChain) []RootChain {
	seen := map[string]bool{}
	var out []RootChain
	for _, c := range in {
		k := strings.Join(c.Mount, "/") + "|" + strings.Join(c.Own, "/")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.Join(out[i].Mount, "/")+"|"+strings.Join(out[i].Own, "/") < strings.Join(out[j].Mount, "/")+"|"+strings.Join(out[j].Own, "/")
	})
	return out
}

// routeComposer resolves the paths of a model with the value resolver.
type routeComposer struct {
	res   *Resolver
	notes func(file, reason string)
	cache map[RoutePath][]string
}

func (c *routeComposer) note(file, reason string) {
	if c.notes != nil {
		c.notes(file, reason)
	}
}

// resolve reads a path as segments. ok is false when the path has a piece the
// code or the configuration does not fix.
func (c *routeComposer) resolve(p *RoutePath, site PrefixSite) (segs []string, sites []PrefixSite, ok bool) {
	if p == nil {
		return nil, nil, true
	}
	text := p.Text
	if p.Expr && c.res != nil {
		v := c.res.Resolve(p.File, p.Text, p.Line)
		if !v.Known() || len(v.Parts) == 0 {
			return nil, nil, false
		}
		for _, pt := range v.Parts {
			if pt.Kind != PartLit {
				return nil, nil, false
			}
		}
		text = v.Canonical()
		if p.Guess && !strings.HasPrefix(text, "/") {
			return nil, nil, false
		}
		sites = append(sites, v.Sites...)
	}
	if strings.Contains(text, "${") && c.res != nil {
		text, sites = (&ConfigHosts{}).resolvePlaceholdersWith(c.res, p.File, text, sites)
		if strings.Contains(text, "${") {
			return nil, nil, false
		}
	}
	if why := badPrefixValue(text); why != "" && p.Expr {
		return nil, nil, false
	}
	if site.File != "" {
		sites = append([]PrefixSite{site}, sites...)
	}
	return splitRoute(text), sites, true
}

// resolvePlaceholdersWith is resolvePlaceholders with an explicit resolver.
func (c *ConfigHosts) resolvePlaceholdersWith(r *Resolver, file, p string, sites []PrefixSite) (string, []PrefixSite) {
	var b strings.Builder
	for {
		i := strings.Index(p, "${")
		if i < 0 {
			b.WriteString(p)
			break
		}
		j := strings.Index(p[i:], "}")
		if j < 0 {
			b.WriteString(p)
			break
		}
		b.WriteString(p[:i])
		if val, site, ok := r.Placeholder(file, p[i+2:i+j]); ok {
			b.WriteString(val)
			if site != nil {
				sites = append(sites, *site)
			}
		} else {
			b.WriteString(p[i : i+j+1])
		}
		p = p[i+j+1:]
	}
	return b.String(), sites
}

// routeSeg is the shape of one path segment for comparison: every spelling of
// a path parameter is one.
func routeSeg(s string) string {
	switch {
	case strings.HasPrefix(s, ":"),
		strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}"),
		strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">"),
		strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		return ":"
	}
	return s
}

func routeSegs(p string) []string {
	segs := splitRoute(p)
	for i, s := range segs {
		segs[i] = routeSeg(s)
	}
	return segs
}

func segsHaveSuffix(all, suf []string) bool {
	if len(suf) > len(all) {
		return false
	}
	for i := range suf {
		if all[len(all)-len(suf)+i] != suf[i] {
			return false
		}
	}
	return true
}
