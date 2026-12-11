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
	// Expr is the expression the prefix is configured by when the scan read no value for it (a settings
	// field, an environment read, a property that refers to another property, `${KEY:}`): Prefix is empty
	// and the route composer settles the expression with the repository's value resolver. When nothing
	// gives a value the prefix is unknown, not empty (W13b part 3). The file and line it is written at are
	// Sites[0]. Refs are the properties of the module's configuration the expression names.
	Expr string
	Refs []RouteProp

	fileSet map[string]bool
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
	// settings read, a template expression or an empty parameter is none (W5);
	// one that is an expression stays as an expression the composer settles (W13b part 3)
	if p.Expr == "" {
		if why := badPrefixValue(p.Prefix); why != "" && isExprPrefix(p.Prefix) {
			p.Expr, p.Prefix = strings.TrimSpace(p.Prefix), ""
			c.NoteRoute(p.Framework, prefixFile(p), "the prefix "+p.Expr+" is not a literal ("+why+"); it is settled with the repository's values")
		}
	} else {
		p.Prefix = ""
	}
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
	if p.Prefix == "" && p.Replace == "" && p.Expr == "" {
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

// isExprPrefix says a value that is no literal path is an expression (an environment or settings read, a
// constant's name, a template): something a value can be read for. An empty parameter name is a malformed
// literal, not an expression.
func isExprPrefix(v string) bool {
	return !strings.Contains(badPrefixValue(v), "empty")
}

// prefixFile is the file a prefix is declared in, for notes.
func prefixFile(p RoutePrefix) string {
	if len(p.Files) > 0 {
		return p.Files[0]
	}
	if len(p.Sites) > 0 {
		return p.Sites[0].File
	}
	return ""
}

// SkippedSource is a source file the scan did not read: Code is the ledger
// code (CodeSkipOversize, CodeSkipMinified), Detail the sentence.
type SkippedSource struct {
	File, Code, Detail string
}

// NoteSkip records a skipped source file once.
func (c *ConfigHosts) NoteSkip(file, code, detail string) {
	for _, s := range c.Skipped {
		if s.File == file && s.Code == code {
			return
		}
	}
	c.Skipped = append(c.Skipped, SkippedSource{File: file, Code: code, Detail: detail})
}

// DeclaredModel is a model a file declares by shape (lexicon declarations.models).
type DeclaredModel struct {
	File string
	Line int
	Name string
	Text string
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
	chosen, _, note := choosePrefixesIn(c.RoutePrefixes, file)
	// a prefix nothing has settled is no prefix the engine composes: the readers of this table (the model's mount
	// facts, a claim's evidence) see only the ones with a value
	var out []RoutePrefix
	for _, rp := range chosen {
		if rp.Expr == "" {
			out = append(out, rp)
		}
	}
	return out, note
}

// choosePrefixesIn is choosePrefixes over a given table (the composer's, with its expressions settled). A
// prefix that is an expression nothing settled never competes with a literal one of the same rank: the literal
// stands, as it did before such prefixes were kept, and the expression is returned as shadowed, so the record
// of the endpoint can say the layer is not fully known (W13b part 3).
func choosePrefixesIn(table []RoutePrefix, file string) (out, shadowed []RoutePrefix, note string) {
	for layer := 0; layer < routeLayerCount; layer++ {
		// the literal prefixes decide as they always did; the expressions nothing settled are the second set
		var lits, exprs []RoutePrefix
		litRank, exprRank := -1, -1
		for _, rp := range table {
			if rp.Layer != layer {
				continue
			}
			rank := prefixRank(rp, file)
			if rank < 0 {
				continue
			}
			if rp.Expr != "" {
				switch {
				case rank > exprRank:
					exprRank, exprs = rank, []RoutePrefix{rp}
				case rank == exprRank:
					exprs = append(exprs, rp)
				}
				continue
			}
			switch {
			case rank > litRank:
				litRank, lits = rank, []RoutePrefix{rp}
			case rank == litRank:
				lits = append(lits, rp)
			}
		}
		cands := lits
		if len(lits) == 0 {
			cands = exprs
		} else if len(exprs) > 0 && exprRank >= litRank {
			shadowed = append(shadowed, exprs...)
		}
		if len(cands) == 0 {
			continue
		}
		first := cands[0]
		differ := false
		for _, o := range cands[1:] {
			if o.Prefix != first.Prefix || o.Replace != first.Replace || o.Expr != first.Expr {
				if len(lits) > 0 {
					return nil, nil, "two different " + first.Framework + " prefixes (" + first.Prefix + " and " + o.Prefix + ") apply to the file"
				}
				differ = true
			}
		}
		if differ {
			// several different expressions of one rank and no literal: the layer is unknown, the other layers stand
			shadowed = append(shadowed, cands...)
			continue
		}
		out = append(out, first)
	}
	return out, shadowed, ""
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
