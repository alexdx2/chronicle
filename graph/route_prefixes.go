package graph

import (
	"path"
	"sort"
	"strings"
)

// Route prefixes. A model that reads one file writes the paths that file
// shows; a prefix declared in another file (a context path in
// application.yml, app.use('/api', router) in main.ts, include_router in
// another module) is not guessed. The config pass collects such prefixes
// deterministically, each with the file and line that declares it, and the
// resolver joins them to the model's endpoint facts before node ids are made.
//
// This file is graph-side code: it never imports truth/*. The collectors that
// read the files live in scan/route_prefixes*.go.

// Route prefix layers, outermost first. A file's full prefix is one prefix of
// each layer, joined in this order.
const (
	RouteLayerContext = iota // container context path, global prefix, base path
	RouteLayerApp            // application / servlet path inside the context
	RouteLayerMount          // routers mounted from another file
	RouteLayerVersion        // API version segment of a controller
	RouteLayerClass          // class-level path of a resource class (JAX-RS @Path)
	routeLayerCount
)

// PrefixSite is the place a prefix is declared. Text is the trimmed source
// line, which is what the evidence row asserts the file contains.
type PrefixSite struct {
	File string
	Line int
	Text string
}

// RoutePrefix is one prefix with the files it applies to.
type RoutePrefix struct {
	Framework string
	Layer     int
	// Dir scopes the prefix to the files under it ("." = the whole domain);
	// Files, when set, names the exact files instead and Dir is ignored.
	Dir   string
	Files []string
	// Exts limits the scope to file extensions (".java"); Only names a
	// further file predicate ("next-routes").
	Exts []string
	Only string
	// Prefix is the normalized prefix ("/api"). Replace is an in-file prefix
	// the registration overrides (a Flask blueprint's own url_prefix): the
	// path loses it before Prefix is joined.
	Prefix  string
	Replace string
	// Exclude lists in-file paths the prefix does not apply to (NestJS
	// setGlobalPrefix exclude).
	Exclude []string
	Sites   []PrefixSite

	fileSet map[string]bool
}

// RouteRewrite substitutes a token of an in-file path that only the project
// can answer ("{version:apiVersion}" with a single [ApiVersion("1.0")]).
type RouteRewrite struct {
	File string
	Old  string
	New  string
	Site PrefixSite
}

// RouteProp is a configuration property a route mapping of File references
// (@RequestMapping("${api.base}/x")), read from the config of the module that
// owns File.
type RouteProp struct {
	File  string
	Key   string
	Value string
	Site  PrefixSite
}

// RouteNote says why a prefix was not applied: an ambiguity, an unresolvable
// variable. Nothing is guessed; the path stays as the file shows it.
type RouteNote struct {
	Framework string
	File      string
	Reason    string
}

// AddRoutePrefix records a prefix; one with no value and no override is dropped.
func (c *ConfigHosts) AddRoutePrefix(p RoutePrefix) {
	// a prefix is a literal or a constant's value: an identifier, an env or
	// settings read, a template expression or an empty parameter is none (W5)
	for _, v := range []string{p.Prefix, p.Replace} {
		if why := badPrefixValue(v); why != "" {
			file := ""
			if len(p.Files) > 0 {
				file = p.Files[0]
			} else if len(p.Sites) > 0 {
				file = p.Sites[0].File
			}
			c.NoteRoute(p.Framework, file, "the prefix "+strings.TrimSpace(v)+" is not a literal ("+why+"); no prefix applied")
			return
		}
	}
	p.Prefix = NormalizePrefix(p.Prefix)
	if p.Prefix == "" && p.Replace == "" {
		return
	}
	if p.Dir == "" {
		p.Dir = "."
	}
	if len(p.Files) > 0 {
		p.fileSet = make(map[string]bool, len(p.Files))
		for _, f := range p.Files {
			p.fileSet[f] = true
		}
	}
	c.RoutePrefixes = append(c.RoutePrefixes, p)
}

// NoteRoute records a limitation.
func (c *ConfigHosts) NoteRoute(framework, file, reason string) {
	c.RouteNotes = append(c.RouteNotes, RouteNote{Framework: framework, File: file, Reason: reason})
}

// NormalizePrefix gives a prefix its one spelling: a leading slash, no
// trailing slash, no empty segments; "" and "/" are no prefix.
func NormalizePrefix(p string) string {
	parts := splitRoute(p)
	if len(parts) == 0 {
		return ""
	}
	return "/" + strings.Join(parts, "/")
}

func splitRoute(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// RouteResult is what ApplyRoutePrefix decided for one endpoint path.
type RouteResult struct {
	Path  string // the path the node is made from
	Sites []PrefixSite
	// Note is set when a prefix was due but could not be chosen.
	Note string
}

// ApplyRoutePrefix joins the prefixes that apply to file onto the in-file path.
// It is idempotent: a path that already starts with the prefix is unchanged,
// and a part of the prefix the path already starts with is not doubled.
func (c *ConfigHosts) ApplyRoutePrefix(file, inFile string) RouteResult {
	return c.applyRoutePrefix(file, inFile, true)
}

// ApplyRoutePrefixExact is ApplyRoutePrefix for a path the scan composed itself
// from declarations: it states exactly what the file shows, so a segment that
// merely equals one of the prefix is no sign the prefix was already joined.
func (c *ConfigHosts) ApplyRoutePrefixExact(file, inFile string) RouteResult {
	return c.applyRoutePrefix(file, inFile, false)
}

func (c *ConfigHosts) applyRoutePrefix(file, inFile string, idempotent bool) RouteResult {
	res := RouteResult{Path: inFile}
	if c == nil || (len(c.RoutePrefixes) == 0 && len(c.RouteRewrites) == 0 && len(c.RouteProps) == 0) {
		return res
	}
	p := inFile
	p, res.Sites = c.rewriteRoute(file, p)
	chosen, note := c.choosePrefixes(file)
	if note != "" {
		res.Note = note
		res.Path = p
		return res
	}
	var chain []string
	for _, rp := range chosen {
		if skipByExclude(rp, p) {
			continue
		}
		if rp.Replace != "" {
			p = stripLeading(p, rp.Replace)
		}
		chain = append(chain, splitRoute(rp.Prefix)...)
		res.Sites = append(res.Sites, rp.Sites...)
	}
	if idempotent {
		res.Path = joinChain(chain, p)
	} else if len(chain) > 0 {
		res.Path = "/" + strings.Join(append(append([]string{}, chain...), splitRoute(p)...), "/")
	}
	if res.Path == inFile {
		res.Sites = nil
	}
	return res
}

// rewriteRoute substitutes placeholders and version tokens in the path.
func (c *ConfigHosts) rewriteRoute(file, p string) (string, []PrefixSite) {
	var sites []PrefixSite
	for _, rw := range c.RouteRewrites {
		if rw.File == file && strings.Contains(p, rw.Old) {
			p = strings.ReplaceAll(p, rw.Old, rw.New)
			sites = append(sites, rw.Site)
		}
	}
	if strings.Contains(p, "${") {
		p, sites = c.resolvePlaceholders(file, p, sites)
	}
	if len(sites) > 0 {
		p = "/" + strings.Join(splitRoute(p), "/") // a substituted value may bring or lack slashes
	}
	return p, sites
}

// resolvePlaceholders replaces ${key} and ${key:default} with the value the
// module's configuration holds; a key it does not hold falls back to the
// default written in the placeholder, else the path keeps it.
func (c *ConfigHosts) resolvePlaceholders(file, p string, sites []PrefixSite) (string, []PrefixSite) {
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
		inner := p[i+2 : i+j]
		key, def, hasDef := strings.Cut(inner, ":")
		if v, ok := c.routeProp(file, strings.TrimSpace(key)); ok {
			b.WriteString(v.Value)
			sites = append(sites, v.Site)
		} else if hasDef {
			b.WriteString(def)
		} else {
			b.WriteString(p[i : i+j+1])
		}
		p = p[i+j+1:]
	}
	return b.String(), sites
}

// routeProp finds the property the module of file resolved for it.
func (c *ConfigHosts) routeProp(file, key string) (RouteProp, bool) {
	for _, rp := range c.RouteProps {
		if rp.Key == key && rp.File == file {
			return rp, true
		}
	}
	return RouteProp{}, false
}

// choosePrefixes picks, per layer, the one prefix that applies to file: an
// exact-file prefix beats a directory one, a deeper directory beats a shallower
// one. Two different prefixes of one layer at the same rank are an ambiguity,
// and then none applies: nothing is guessed.
func (c *ConfigHosts) choosePrefixes(file string) ([]RoutePrefix, string) {
	var out []RoutePrefix
	for layer := 0; layer < routeLayerCount; layer++ {
		var cands []RoutePrefix
		bestRank := -1
		for _, rp := range c.RoutePrefixes {
			if rp.Layer != layer {
				continue
			}
			rank := prefixRank(rp, file)
			if rank < 0 {
				continue
			}
			switch {
			case rank > bestRank:
				bestRank, cands = rank, []RoutePrefix{rp}
			case rank == bestRank:
				cands = append(cands, rp)
			}
		}
		if len(cands) == 0 {
			continue
		}
		first := cands[0]
		for _, o := range cands[1:] {
			if o.Prefix != first.Prefix || o.Replace != first.Replace {
				return nil, "two different " + first.Framework + " prefixes (" + first.Prefix + " and " + o.Prefix + ") apply to the file"
			}
		}
		out = append(out, first)
	}
	return out, ""
}

// prefixRank is -1 when the prefix does not apply to file. Exact files rank
// above any directory; a deeper directory ranks above a shallower one.
func prefixRank(rp RoutePrefix, file string) int {
	if len(rp.Exts) > 0 && !hasExt(file, rp.Exts) {
		return -1
	}
	if rp.Only != "" && !routeOnly(rp.Only, file) {
		return -1
	}
	if len(rp.Files) > 0 {
		if rp.fileSet[file] {
			return 1 << 20
		}
		return -1
	}
	if !isUnder(rp.Dir, file) {
		return -1
	}
	return dirDepth(rp.Dir)
}

func hasExt(file string, exts []string) bool {
	e := strings.ToLower(path.Ext(file))
	for _, x := range exts {
		if e == x {
			return true
		}
	}
	return false
}

// routeOnly implements the named file predicates of RoutePrefix.Only.
func routeOnly(name, file string) bool {
	switch name {
	case "next-routes": // Next.js route handlers and API routes
		slashed := "/" + file
		base := path.Base(file)
		stem := strings.TrimSuffix(base, path.Ext(base))
		return (strings.Contains(slashed, "/app/") && stem == "route") || strings.Contains(slashed, "/pages/api/")
	}
	return true
}

func dirDepth(dir string) int {
	if dir == "" || dir == "." {
		return 0
	}
	return strings.Count(dir, "/") + 1
}

func skipByExclude(rp RoutePrefix, p string) bool {
	for _, e := range rp.Exclude {
		if routeMatches(e, p) {
			return true
		}
	}
	return false
}

// routeMatches compares an exclusion pattern with a path: equal segments, with
// `*` / `(.*)` / `:param` standing for one or more trailing or inner segments.
func routeMatches(pattern, p string) bool {
	ps, ss := splitRoute(pattern), splitRoute(p)
	for i, seg := range ps {
		if seg == "*" || seg == "(.*)" || seg == "**" {
			return i <= len(ss)
		}
		if i >= len(ss) {
			return false
		}
		if seg != ss[i] && !strings.HasPrefix(seg, ":") && !strings.HasPrefix(ss[i], ":") && !strings.HasPrefix(ss[i], "{") {
			return false
		}
	}
	return len(ps) == len(ss)
}

// stripLeading removes prefix (segment-wise) from the start of p.
func stripLeading(p, prefix string) string {
	ps, pre := splitRoute(p), splitRoute(prefix)
	if len(pre) == 0 || len(pre) > len(ps) {
		return p
	}
	for i := range pre {
		if ps[i] != pre[i] {
			return p
		}
	}
	return "/" + strings.Join(ps[len(pre):], "/")
}

// joinChain puts the chain before p. Segments of the chain that p already
// carries, in chain order, are not doubled: the model wrote them, or the join was
// done. The match is a subsequence from the start of p, so a path that holds the
// version but not the global prefix ("/v1/orders" under [api v1]) still gives
// "/api/v1/orders".
func joinChain(chain []string, p string) string {
	if len(chain) == 0 {
		return p
	}
	ps := splitRoute(p)
	k := 0
	for _, seg := range chain {
		if k < len(ps) && seg == ps[k] {
			k++
		}
	}
	all := append(append([]string{}, chain...), ps[k:]...)
	return "/" + strings.Join(all, "/")
}

// RouteFrameworks returns the sorted, distinct frameworks that have a prefix in
// the table (for tests and notes).
func (c *ConfigHosts) RouteFrameworks() []string {
	seen := map[string]bool{}
	for _, rp := range c.RoutePrefixes {
		seen[rp.Framework] = true
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// StringConst is a named string constant (Java `static final String`, Kotlin
// `const val`, TS/JS `export const`, a Python module constant, Go `const`, C#
// `const string`). Class is the enclosing class or object when the language
// qualifies the name (Topics.ORDER_CREATED). Text is the declaring line.
type StringConst struct {
	Name  string
	Class string
	Value string
	File  string
	Line  int
	Text  string
}
