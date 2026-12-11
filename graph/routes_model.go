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
	// Ctor is the callee that created a value node (`new Crate(..)`: Crate); Gen: made by the
	// data-flow reader (spec W8), dropped from the model when it ends up holding nothing.
	Ctor string
	Gen  bool
	// Unreached: an imperative scope no root reaches through mounts and calls (spec W8 B6): a value that
	// the repository shows to be a part (its constructor also makes values that are mounted) or a function
	// that registers on its parameter and nothing calls. It serves nothing until something mounts it.
	Unreached bool
	Why       string // why the scope is unreached, when the reader says
	// ParamFn: a function whose routes are registered on one of its parameters; ParamIdx is that parameter's
	// position + 1 (spec W9 R5: the mount follows the argument at that position).
	ParamFn  bool
	ParamIdx int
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
	// CatchAll: the site serves everything under its scope's prefix (spec W10 D6.2); a reference the same call hands
	// to a declaration that holds routes withdraws it.
	CatchAll bool
	// Annot names the annotation that registered the site (only_annots rows of
	// the unit prefixes), "" for a call.
	Annot string
	// Arg: the router is the first ARGUMENT of the call, not its receiver (spec W12c D1). Such a statement has the
	// shape of a request a client sends, so it is a site only with evidence that its router is one (spec W12f F1):
	// see RouteModel.ArgEvidence. EndLine is the last line of the statement.
	Arg     bool
	EndLine int
}

// RouteMount says: scope To is reachable under Prefix from scope From. From -1
// is the unit root. Replace: the prefix overrides To's own (a registration that
// repeats the prefix argument the scope was created with).
type RouteMount struct {
	From, To int
	Prefix   *RoutePath
	Replace  bool
	Site     PrefixSite
	// Inner: the mount joins two parts of one value (a prefix link of a chain), not a mount by the
	// code of another scope: it never makes a scope "mounted". Gen: made by the data-flow reader.
	Inner bool
	Gen   bool
	// Via: the scope is reached by the place it is declared in (a router built inside a function, a router of
	// a module that is mounted), not by a mount in the code: it does not make a scope "mounted" for the roots.
	Via bool
	// Claim: the mount is a model mount fact the code showed (spec W11 B2); it counts as a real mount.
	Claim bool
}

// RouteLedger is a decision of the route reader that no model claim carries: it reaches the ledger
// when the model is applied (spec W8).
type RouteLedger struct {
	File   string
	Line   int
	Text   string
	Code   string
	Detail string
	// Outcome is what the decision did (Kept when empty).
	Outcome string
}

// RouteModel is what the scan read of the routes of a repository.
type RouteModel struct {
	Nodes  []RouteNode
	Sites  []RouteSite
	Mounts []RouteMount
	Ledger []RouteLedger
	// Reach: what the entry points of the units reach (spec W10 D5); nil = unknown, everything reached.
	Reach *RouteReach
	// Holders: the scopes that have a node, by file and line span, for the claims no site backs (spec W10 D1).
	Holders map[string][]RouteHolder
	// UnitDirs are the directories of the repository's units (modules); a file belongs to the deepest one above it.
	UnitDirs []string

	in      map[int][]int
	byFile  map[string][]int
	builtAt int
	// ClaimRouters are the scopes a mount fact of the model names as its child where the engine's own reading composes
	// the same prefix (W11-MOUNT-CONFIRMED): nothing is applied, but model and code agree that the scope is a router
	// (spec W12f F1 (b), RouteModel.ArgEvidence).
	ClaimRouters map[int]bool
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
	// Claim: a mount of the chain is a model mount fact.
	Claim bool
	// Unserved: the chain starts at a scope nothing reaches (a sub-router nothing mounts, an imperative scope no
	// root reaches), by node index + 1 (spec W9 R8): what hangs on it serves nothing.
	Unserved int
	// Open: the pieces of the chain nobody resolved (a mount or scope prefix that is an expression no value
	// settles, a chain that could not be followed to a root): the path above holds the resolved pieces only (W13b part 3).
	Open []openPiece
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
	realMount := false
	for _, mi := range m.in[node] {
		if mt := m.Mounts[mi]; !mt.Via && mt.From != node {
			realMount = true
		}
	}
	for _, mi := range m.in[node] {
		mt := m.Mounts[mi]
		if mt.Via && realMount {
			continue // a scope that code mounts is served where it is mounted, not also where it is declared
		}
		if mt.From == node || mt.From >= 0 && visiting[mt.From] {
			continue // a cycle serves nothing new
		}
		preSegs, preSites, preOK := c.resolve(mt.Prefix, mt.Site)
		var open []openPiece
		if !preOK {
			if !mt.Prefix.Guess {
				c.note(mt.Site.File, "the prefix of a mount ("+mt.Prefix.Text+") is not a literal; no prefix applied")
			}
			if c.row != nil {
				// a prefix the value resolver reads as no path (an identifier in the position of a prefix, a
				// parameter, an unknown call): never guessed, the mount applies none
				c.row(mt.Site.File, mt.Site.Line, CodeMountAmbiguous, "the prefix "+mt.Prefix.Text+" reads as no path; no prefix applied")
			}
			preSegs, preSites = nil, nil
			open = append(open, c.openAt(CodeBaseMountOpen, mt.Prefix.Text, mt.Site.File, mt.Site.Line, "the prefix of a mount"))
		}
		bases := []RootChain{{}}
		if mt.From >= 0 {
			bases = m.chains(mt.From, c, depth+1, visiting)
			if len(bases) == 0 {
				bases = []RootChain{{}}
				name := ""
				if mt.From < len(m.Nodes) {
					name = m.Nodes[mt.From].Name
				}
				open = append(open, c.openAt(CodeBaseChainOpen, name, mt.Site.File, mt.Site.Line, "the chain above a mount"))
			}
		}
		for _, b := range bases {
			ch := RootChain{Mount: append(append(append([]string{}, b.Mount...), b.Own...), preSegs...), Reached: true, Mounted: b.Mounted || !mt.Inner, Dead: b.Dead, Unserved: b.Unserved, Claim: b.Claim || mt.Claim}
			ch.Sites = append(append([]PrefixSite{}, b.Sites...), preSites...)
			ch.Open = append(append([]openPiece{}, b.Open...), open...)
			if !mt.Replace {
				if ownOK {
					ch.Own = ownSegs
					ch.Sites = append(ch.Sites, ownSites...)
				} else if n.Own != nil {
					ch.Open = append(ch.Open, c.openAt(CodeBaseScopeOpen, n.Own.Text, n.OwnSite.File, n.OwnSite.Line, "the own prefix of a scope"))
				}
			}
			out = append(out, ch)
		}
	}
	if len(out) == 0 {
		ch := RootChain{Dead: n.Inert}
		if n.Sub || n.Unreached {
			ch.Unserved = node + 1
		}
		if ownOK {
			ch.Own, ch.Sites, ch.Reached = ownSegs, ownSites, len(ownSegs) > 0
		} else if n.Own != nil {
			c.note(n.OwnSite.File, "the prefix of a scope ("+n.Own.Text+") is not a literal; no prefix applied")
			ch.Open = append(ch.Open, c.openAt(CodeBaseScopeOpen, n.Own.Text, n.OwnSite.File, n.OwnSite.Line, "the own prefix of a scope"))
		}
		out = []RootChain{ch}
	}
	return dedupChains(out)
}

// openAt makes the piece of a path nobody resolved and, when the composer writes a ledger, its row.
func (c *routeComposer) openAt(code, text, file string, line int, what string) openPiece {
	if c.row != nil {
		c.row(file, line, code, what+" ("+strings.TrimSpace(text)+") is not settled by the code or the repository's values: the endpoint's front part is incomplete")
	}
	return openPiece{Code: code, Text: strings.TrimSpace(text), File: file, Line: line}
}

func dedupChains(in []RootChain) []RootChain {
	seen := map[string]int{}
	var out []RootChain
	for _, c := range in {
		k := strings.Join(c.Mount, "/") + "|" + strings.Join(c.Own, "/")
		if i, dup := seen[k]; dup {
			// the same path by two ways: the one with every piece resolved says more
			if len(out[i].Open) > 0 && len(c.Open) == 0 {
				out[i] = c
			}
			continue
		}
		seen[k] = len(out)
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
	// row writes a decision of the composer into the ledger (spec W8); nil in tools that read no ledger
	row   func(file string, line int, code, detail string)
	cache map[RoutePath][]string
	// unitTable is the table of unit prefixes of unitFor with its expressions settled (unitPrefixes)
	unitFor   *ConfigHosts
	unitTable []RoutePrefix
	// withDeploy: an environment read also takes the values the deploy documents give the unit (unit-wide prefixes)
	withDeploy bool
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
		open := false
		for _, pt := range v.Parts {
			open = open || pt.Kind != PartLit
		}
		if open {
			// environment reads and parameters take the values the repository gives them (spec W10 D3)
			sv, why, ok := c.settle(p.File, p.Line, v, 0)
			if !ok {
				if c.row != nil {
					c.row(p.File, p.Line, CodePathUnresolved, p.Text+": "+why)
				}
				return nil, nil, false
			}
			v = sv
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

// UnitOf names the unit a file belongs to: the deepest unit directory above it ("" when none).
func (m *RouteModel) UnitOf(file string) string { return unitOfDirs(m.UnitDirs, file) }

// unitOfDirs is the deepest of the unit directories that holds the file ("" when none).
func unitOfDirs(dirs []string, file string) string {
	best := ""
	for _, d := range dirs {
		if d == "." || d == "" {
			continue
		}
		if (file == d || strings.HasPrefix(file, d+"/")) && len(d) > len(best) {
			best = d
		}
	}
	return best
}

// UnitHasSites says some code route site (a server one) belongs to the unit.
func (m *RouteModel) UnitHasSites(unit string) bool {
	for _, s := range m.Sites {
		if !s.Client && s.File != "" && m.UnitOf(s.File) == unit {
			return true
		}
	}
	return false
}

// RouteReach is the reachability of files and holders from the entry points (spec W10 D5).
type RouteReach struct {
	// Files: an engine file and whether the entry points reach it.
	Files map[string]bool
	// Spans: the holders (function, type, value) of a reached file that nothing references, by line span.
	Spans map[string][]ReachSpan
}

// ReachSpan is a holder nothing references.
type ReachSpan struct {
	Lo, Hi     int
	Name, Kind string
}

// RouteHolder is a scope with a node and the lines it covers.
type RouteHolder struct {
	Lo, Hi int
	Node   int
}

// At says whether a line of a file lies in code the entry points reach; why names what is not reached.
func (r *RouteReach) At(file string, line int) (bool, string) {
	if r == nil {
		return true, ""
	}
	if ok, known := r.Files[file]; known && !ok {
		return false, "no entry point reaches the file"
	}
	if line > 0 {
		for _, sp := range r.Spans[file] {
			if line >= sp.Lo && line <= sp.Hi {
				return false, "the " + sp.Kind + " " + sp.Name + " is referenced by nothing"
			}
		}
	}
	return true, ""
}

// HolderAt finds the innermost holder with a node that covers a line.
func (m *RouteModel) HolderAt(file string, line int) (int, bool) {
	best, bestSpan := -1, 1<<30
	for _, h := range m.Holders[file] {
		if line >= h.Lo && line <= h.Hi && h.Hi-h.Lo < bestSpan {
			best, bestSpan = h.Node, h.Hi-h.Lo
		}
	}
	return best, best >= 0
}

// HolderAt says a line lies in a type of a reached file that nothing references (the constructor of nothing, the
// type no code names); the file's own reachability is not judged here (a script nothing imports may still send
// requests), and a free function may be called from outside the repository, so only a type is evidence for a call; a channel site also counts a function.
func (r *RouteReach) HolderAt(file string, line int, functions bool) (string, bool) {
	if r == nil || line <= 0 {
		return "", false
	}
	for _, sp := range r.Spans[file] {
		if (sp.Kind == "type" || functions && sp.Kind == "func") && line >= sp.Lo && line <= sp.Hi {
			return "the " + sp.Kind + " " + sp.Name + " is referenced by nothing", true
		}
	}
	return "", false
}
