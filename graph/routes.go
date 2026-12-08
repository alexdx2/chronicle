package graph

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// Routes from sites (spec W7 B4.3-B4.6): the model's endpoint facts are claims
// matched to the registration sites of their file; the path of a matched claim
// is the one this pass composes (unit prefixes + mounts + the scope's own
// prefix + the site's path), whatever the model wrote; a claim no site backs is
// dropped; a site no claim covers is added when it names its verb and path.

// engineFile says the route engine owns the endpoints of the file.
func (g *Graph) engineFile(file string) bool {
	c := g.domainConfig
	return c != nil && c.RouteModel != nil && lexicon.Default().EngineFile(file)
}

type routeCand struct {
	why    string // set when a chain was dropped because it starts at a scope nothing reaches
	site   int
	chains []RootChain
	// full paths, one per chain
	paths []string
	in    []string // path with the scope's own prefix and the local path only
	sites [][]PrefixSite
}

// composeSite composes every full path of a site.
func composeSite(c *ConfigHosts, m *RouteModel, comp *routeComposer, si int) routeCand {
	s := m.Sites[si]
	cand := routeCand{site: si}
	local, lsites, ok := comp.resolve(s.Local, PrefixSite{})
	if !ok {
		return cand
	}
	var chains []RootChain
	if s.FS {
		chains = []RootChain{{}}
	} else {
		chains = m.chains(s.Node, comp, 0, map[int]bool{})
	}
	if len(chains) == 0 {
		chains = []RootChain{{}}
	}
	for _, ch := range chains {
		if s.NeedsMount && !ch.Reached || ch.Dead {
			continue
		}
		// what hangs on a scope nothing reaches serves nothing (spec W9 R8)
		if ch.Unserved > 0 && ch.Unserved-1 != s.Node {
			cand.why = unreachedWhy(m.Nodes[ch.Unserved-1])
			continue
		}
		// a sub-router nothing mounts serves nothing
		if !s.FS && s.Node >= 0 && s.Node < len(m.Nodes) && (m.Nodes[s.Node].Sub || m.Nodes[s.Node].Unreached) && !ch.Mounted {
			continue
		}
		own := append(append([]string{}, ch.Own...), local...)
		inFile := "/" + strings.Join(own, "/")
		var pre, post []string
		var sites []PrefixSite
		if !s.Bare {
			var note string
			pre, post, sites, note = c.unitChain(s.File, inFile)
			if note != "" {
				comp.note(s.File, note)
			}
		}
		all := append(append(append(append([]string{}, pre...), ch.Mount...), post...), own...)
		full := "/" + strings.Join(all, "/")
		sts := append(append(append([]PrefixSite{}, sites...), ch.Sites...), lsites...)
		cand.chains = append(cand.chains, ch)
		cand.paths = append(cand.paths, full)
		cand.in = append(cand.in, inFile)
		cand.sites = append(cand.sites, sts)
	}
	return cand
}

// unitChain gives the unit-wide prefixes of a file, before and after the mounts.
func (c *ConfigHosts) unitChain(file, inFile string) (pre, post []string, sites []PrefixSite, note string) {
	if c == nil || len(c.RoutePrefixes) == 0 {
		return
	}
	chosen, n := c.choosePrefixes(file)
	if n != "" {
		return nil, nil, nil, n
	}
	for _, rp := range chosen {
		if skipByExclude(rp, inFile) {
			continue
		}
		if rp.Layer < RouteLayerVersion {
			pre = append(pre, splitRoute(rp.Prefix)...)
		} else {
			post = append(post, splitRoute(rp.Prefix)...)
		}
		sites = append(sites, rp.Sites...)
	}
	return
}

func siteVerbOK(verbs []string, method string) bool {
	method = strings.ToUpper(strings.TrimSpace(method))
	if len(verbs) == 0 || method == "" || method == "ANY" || method == "ALL" {
		return true
	}
	for _, v := range verbs {
		if v == method || v == "ANY" {
			return true
		}
	}
	return false
}

func lineDist(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

// tailCompatible says the model's path can be the path of the site: it ends with
// the site's own path, or it is a tail of what the scope's chain says.
func tailCompatible(model string, cand routeCand, ci int, local *RoutePath, localSegs []string) bool {
	ms := routeSegs(model)
	if len(localSegs) > 0 {
		return segsHaveSuffix(ms, localSegs)
	}
	inSegs := routeSegs(cand.in[ci])
	full := routeSegs(cand.paths[ci])
	if len(ms) == 0 {
		return true
	}
	return segsHaveSuffix(full, ms) || segsHaveSuffix(inSegs, ms) || segsHaveSuffix(ms, inSegs) && len(inSegs) > 0
}

// applyRouteModel is the engine's resolver step: it replaces dropRouteEndpoints,
// injectRouteEndpoints and applyRoutePrefixes for the files it reads.
func (g *Graph) applyRouteModel(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || c.RouteModel == nil {
		return files
	}
	if g.resolveRole == store.DepsExtractionRole {
		return files // the manifest pass reads manifests; the routes of the code belong to the resolves that read the files
	}
	m := c.RouteModel
	m.index()
	comp := &routeComposer{res: g.resolver(), notes: func(file, reason string) {
		log.Printf("route: %s: %s; the path is left as the file shows it", file, reason)
	}}
	comp.row = func(file string, line int, code, detail string) {
		g.ledger.AddOnce(Disposition{File: file, Line: line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject, Outcome: OutcomeKept, Code: code, Detail: detail})
	}
	// the decisions of the route reader belong to the files this resolve reads; one row each, however
	// many resolves (domains) read the same model
	inResolve := map[string]bool{}
	for i := range files {
		inResolve[files[i].filePath] = true
	}
	for _, l := range m.Ledger {
		if !inResolve[l.File] {
			continue
		}
		outcome := l.Outcome
		if outcome == "" {
			outcome = OutcomeKept
		}
		if g != nil && g.ledger != nil {
			g.ledger.AddOnce(Disposition{File: l.File, Line: l.Line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject,
				Raw: rawText(l.Text), Outcome: outcome, Code: l.Code, Detail: l.Detail})
		}
	}
	candCache := map[int]routeCand{}
	cand := func(si int) routeCand {
		if cd, ok := candCache[si]; ok {
			return cd
		}
		cd := composeSite(c, m, comp, si)
		candCache[si] = cd
		return cd
	}
	type claimKey struct {
		site, chain int
		verb        string
	}
	claimed := map[claimKey]bool{}
	var scanned map[string]bool
	outOfScope := map[string]bool{}

	for i := range files {
		fp := files[i].filePath
		files[i].facts = g.dropOperationClaims(fp, files[i].facts)
		if !g.engineFile(fp) {
			files[i].facts = g.dropDocumentedRoutes(fp, files[i].facts, m, cand)
			continue
		}
		sidx := m.SitesOf(fp)
		var out []Fact
		for _, f := range files[i].facts {
			if f.Kind != "endpoint" || f.Origin == configUseOrigin || !httpPrefixable(f.Method) {
				out = append(out, f)
				continue
			}
			path := endpointFactPath(f)
			sawUnmounted := false
			sawUnreached := ""
			best, bestD := -1, 1<<30
			for _, si := range sidx {
				s := m.Sites[si]
				if s.Client || !siteVerbOK(s.Verbs, f.Method) {
					continue
				}
				cd := cand(si)
				if len(cd.paths) == 0 {
					if m.Nodes[s.Node].Sub {
						sawUnmounted = true
					} else if m.Nodes[s.Node].Unreached {
						sawUnreached = unreachedWhy(m.Nodes[s.Node])
					} else if cd.why != "" {
						sawUnreached = cd.why
					}
					continue
				}
				ls, _, ok := comp.resolve(s.Local, PrefixSite{})
				if !ok {
					continue
				}
				for k := range ls {
					ls[k] = routeSeg(ls[k])
				}
				okAny := false
				for ci := range cd.paths {
					if tailCompatible(path, cd, ci, s.Local, ls) {
						okAny = true
					}
				}
				if !okAny {
					continue
				}
				d := lineDist(s.Line, f.Line)
				if s.Serve != nil && s.Serve.File == fp {
					d = lineDist(s.Serve.Line, f.Line)
				}
				if d < bestD {
					best, bestD = si, d
				}
			}
			if best < 0 {
				if sawUnreached != "" && !sawUnmounted {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpUnreached, sawUnreached)
					continue
				}
				if sawUnmounted {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteUnmounted, "the only site that backs the endpoint lives in a sub-router nothing mounts")
					continue
				}
				g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteNoSite, "no registration site of the file backs the endpoint")
				continue
			}
			s := m.Sites[best]
			cd := cand(best)
			verbs := s.Verbs
			method := strings.ToUpper(strings.TrimSpace(f.Method))
			if len(verbs) == 0 || (method != "" && method != "ANY" && method != "ALL") {
				verbs = []string{f.Method}
			}
			first := true
			for ci := range cd.paths {
				for _, v := range verbs {
					nf := f
					nf.Method = v
					if v == "ANY" && len(s.Verbs) == 0 {
						nf.Method = f.Method
					}
					claimed[claimKey{best, ci, strings.ToUpper(nf.Method)}] = true
					if !first {
						nf.Reason = ""
					}
					first = false
					target, evid, kept := cd.paths[ci], cd.sites[ci], false
					if target != path {
						if ev, ok := g.claimExtends(comp, fp, path, target, evid); ok {
							// the claim says more than the composition and the code shows the extra segments: its path stands
							g.noteFact(StagePrecision, fp, f, OutcomeKept, CodeEpClaimPrefix, path+" over the composed "+target)
							target, evid, kept = path, append(append([]PrefixSite{}, ev...), evid...), true
						}
					}
					if target != path || len(evid) > 0 {
						// what the file itself shows: the model's path when it is the site's own, else the site's
						nf.InFilePath = path
						// the model's own spelling stands when it has the shape of the in-file path (a version token the
						// file writes as a placeholder); else the path this pass composed from the file's own pieces
						if ms, is := routeSegs(path), routeSegs(cd.in[ci]); strings.Join(ms, "/") != strings.Join(is, "/") && len(ms) != len(is) {
							nf.InFilePath = cd.in[ci]
						}
						nf.Target = target
						if nf.To != "" && !strings.HasPrefix(f.Target, "/") && f.Target == "" {
							nf.To = target
						}
						nf.PrefixSites = append(append([]PrefixSite{}, f.PrefixSites...), dedupSites(evid)...)
						if len(nf.PrefixSites) == 0 || target == path && !kept {
							nf.PrefixSites = nil
							nf.InFilePath = ""
						}
						if target != path {
							g.noteFact(StagePrecision, fp, f, OutcomeRewritten, CodeRouteComposed, path+" -> "+target)
						}
					}
					out = append(out, nf)
				}
			}
		}
		files[i].facts = out
	}

	// sites no claim covers
	byFile := map[string]int{}
	for si := range m.Sites {
		s := m.Sites[si]
		if s.Client || len(s.Verbs) == 0 && !s.FS {
			if !s.Client && len(s.Verbs) == 0 && !s.NeedsMount {
				g.note(Disposition{File: s.File, Line: s.Line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject,
					Raw: rawText(s.Text), Outcome: OutcomeKept, Code: CodeRouteVerbless, Detail: "a registration with no verb"})
			}
			continue
		}
		if !g.engineFile(s.File) || s.Local == nil && !s.NeedsMount && s.Registrar == "" {
			continue
		}
		cd := cand(si)
		for ci, full := range cd.paths {
			for _, v := range s.Verbs {
				if claimed[claimKey{si, ci, v}] {
					continue
				}
				if v == "ANY" {
					continue
				}
				if g.siteFileClient(s.File, s.Line) {
					continue
				}
				anchor := PrefixSite{File: s.File, Line: s.Line, Text: s.Text}
				if s.Serve != nil {
					anchor = *s.Serve
				}
				pi := idx[anchor.File]
				_, have := idx[anchor.File]
				if !have {
					if scanned == nil {
						scanned = g.coveredFiles(domainKey)
					}
					if !scanned[anchor.File] {
						if scanned[s.File] {
							anchor = PrefixSite{File: s.File, Line: s.Line, Text: s.Text}
						} else if !outOfScope[s.File] {
							// a site the engine composed and reached is a fact of the code, also in a file the profile
							// scope dropped or whose extraction failed (spec W9 R4): added, with one row per file
							outOfScope[s.File] = true
							g.note(Disposition{File: s.File, Line: s.Line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject,
								Raw: rawText(s.Text), Outcome: OutcomeKept, Code: CodeAddOutOfScope, Detail: "the scan has no coverage row for the file; the composed route is added"})
						}
					}
					if _, ok := idx[anchor.File]; !ok {
						files = append(files, fileFacts{filePath: anchor.File})
						idx[anchor.File] = len(files) - 1
					}
					pi = idx[anchor.File]
				}
				key := anchor.File + "\x00routesite\x00" + itoa(anchor.Line) + "\x00" + v + "\x00" + full
				if seen[key] || byFile[key] > 0 {
					continue
				}
				seen[key] = true
				ev := cd.sites[ci]
				if s.Serve != nil {
					ev = append([]PrefixSite{{File: s.File, Line: s.Line, Text: s.Text}}, ev...)
				}
				files[pi].facts = append(files[pi].facts, Fact{
					Kind: "endpoint", Method: v, Target: full, FromType: "controller", Origin: configUseOrigin,
					Line: anchor.Line, Text: anchor.Text, EvidenceText: anchor.Text,
					PrefixSites: dedupSites(ev), InFilePath: cd.in[ci], ComposedRoute: true, Confidence: 1.0,
				})
			}
		}
	}
	return files
}

// dropOperationClaims removes the endpoint claims whose method names an operation of a single endpoint
// (lexicon routes.operation_methods): the endpoint is the route, its operations are not routes. It
// applies to every file, a schema document included.
func (g *Graph) dropOperationClaims(fp string, facts []Fact) []Fact {
	var out []Fact
	dropped := false
	for _, f := range facts {
		if f.Kind == "endpoint" && f.Origin != configUseOrigin && g.lex().OperationMethod(f.Method) {
			g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteOperation, "an operation of a single endpoint ("+f.Method+") is no route of its own")
			dropped = true
			continue
		}
		out = append(out, f)
	}
	if !dropped {
		return facts
	}
	return out
}

// dropDocumentedRoutes drops the endpoint claims of a file that registers nothing (a spec, a
// document) when the code serves the same route under a longer path: the document states the
// path without the prefixes the code adds, and the served route is the endpoint.
func (g *Graph) dropDocumentedRoutes(fp string, facts []Fact, m *RouteModel, cand func(int) routeCand) []Fact {
	var served map[string][][]string // verb -> segments of every composed route
	var out []Fact
	dropped := false
	isDoc, unitCode := g.documentFile(fp, m), false
	if isDoc {
		unitCode = m.UnitHasSites(m.UnitOf(fp))
	}
	confirmed := func(f Fact) bool {
		claim := routeSegs(endpointFactPath(f))
		for _, all := range served[strings.ToUpper(strings.TrimSpace(f.Method))] {
			if segsMatch(claim, all) {
				return true
			}
		}
		return false
	}
	for _, f := range facts {
		if f.Kind != "endpoint" || f.Origin == configUseOrigin || !httpPrefixable(f.Method) {
			out = append(out, f)
			continue
		}
		if served == nil {
			served = map[string][][]string{}
			for si, s := range m.Sites {
				if s.Client {
					continue
				}
				for _, p := range cand(si).paths {
					for _, v := range s.Verbs {
						served[strings.ToUpper(v)] = append(served[strings.ToUpper(v)], routeSegs(p))
					}
				}
			}
		}
		claim := routeSegs(endpointFactPath(f))
		hit := false
		if len(claim) > 0 {
			for _, all := range served[strings.ToUpper(strings.TrimSpace(f.Method))] {
				if len(claim) < len(all) && segsHaveSuffix(all, claim) {
					hit = true
					break
				}
			}
		}
		if hit {
			g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteDocumented, "the code serves this route under a longer path; the document states it without its prefixes")
			dropped = true
			continue
		}
		// a document of a unit whose code registers routes only confirms a route the code serves (spec W8 C3)
		if isDoc && unitCode && !confirmed(f) {
			g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpDocOnly, "the unit's code registers routes and none of them is this one")
			dropped = true
			continue
		}
		out = append(out, f)
	}
	if !dropped {
		return facts
	}
	return out
}

func dedupSites(in []PrefixSite) []PrefixSite {
	seen := map[PrefixSite]bool{}
	var out []PrefixSite
	for _, s := range in {
		if s.File == "" || s.Text == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// siteFileClient says the call sink pass reads the line as a request sent, not a route served.
func (g *Graph) siteFileClient(file string, line int) bool {
	if isNonCallSiteFile(file) {
		return false
	}
	fs := g.callSites(file)
	if fs == nil || fs.f == nil {
		return false
	}
	return fs.sinkLns[line]
}

// ComposedRoute is one full route the model composes.
type ComposedRoute struct {
	File   string
	Line   int
	Method string
	Path   string
	InFile string
}

// ComposedRoutes composes every server site of the model (tests and tools).
func (c *ConfigHosts) ComposedRoutes(load func(string) *lexis.File) []ComposedRoute {
	m := c.RouteModel
	if m == nil {
		return nil
	}
	m.index()
	comp := &routeComposer{res: &Resolver{Load: load, Cfg: c, Index: c.Code}}
	var out []ComposedRoute
	for si, s := range m.Sites {
		if s.Client {
			continue
		}
		cd := composeSite(c, m, comp, si)
		for ci, p := range cd.paths {
			verbs := s.Verbs
			if len(verbs) == 0 {
				verbs = []string{""}
			}
			for _, v := range verbs {
				out = append(out, ComposedRoute{File: s.File, Line: s.Line, Method: v, Path: p, InFile: cd.in[ci]})
			}
		}
	}
	return out
}

func rawText(t string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"text": t})
	return b
}

// endpointFactPath is the path an endpoint fact states: the route when it
// starts with "/", else the route joined to the controller base path in From.
//
// "When the LLM emits the class name ("TomController") instead of the route
// prefix ("tom"), normalizeControllerBase recovers the conventional NestJS
// base path. When the route already starts with "/" it is absolute and the
// base is not a meaningful prefix.
func endpointFactPath(fact Fact) string {
	route := fact.Target
	if route == "" {
		route = fact.To
	}
	if strings.HasPrefix(route, "/") {
		return route
	}
	return joinRoutePath(normalizeControllerBase(fact.From), route)
}

// httpPrefixable says whether a context path or global prefix can apply to an
// endpoint of this method. Only HTTP routes carry one: gRPC services, GraphQL
// operations and WebSocket events are not served under a Nest global prefix or a
// Spring context path. An empty method is a GET.
func httpPrefixable(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "", "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE", "CONNECT", "ALL", "ANY":
		return true
	}
	return false
}

// routePrefixEvidence adds the second claim of an endpoint whose path got a
// prefix from another file: the declaring line. Like the config row of a
// channel it only vouches (store.ConfigValueRule): when the declaration is
// gone the endpoint retires with it. Returns the number of rows written.
func (g *Graph) routePrefixEvidence(edgeKey string, fact Fact, extractorID string, revisionID int64) int {
	n := 0
	seen := map[PrefixSite]bool{}
	for _, s := range fact.PrefixSites {
		if s.File == "" || s.Text == "" || seen[s] {
			continue
		}
		seen[s] = true
		assertion, _ := json.Marshal(map[string]any{"substring": s.Text, "route_prefix": fact.Target, "in_file": fact.InFilePath})
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: s.File,
			LineStart: s.Line, LineEnd: s.Line,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			ASTRule:    store.ConfigValueRule,
			Confidence: 0.9, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		})
		n++
	}
	return n
}

// unreachedWhy says why no root reaches a scope.
func unreachedWhy(n RouteNode) string {
	if n.Why != "" {
		return "the value " + n.Name + " is " + n.Why
	}
	if n.ParamFn {
		return "the routes are registered on a parameter of " + n.Name + " and nothing calls it"
	}
	return "the value " + n.Name + " is made by " + n.Ctor + ", which also makes values that are mounted, and nothing mounts this one"
}

// documentFile says a file is a document (a specification, a README), not code and not a gateway's route table.
func (g *Graph) documentFile(fp string, m *RouteModel) bool {
	switch strings.ToLower(fp[strings.LastIndex(fp, ".")+1:]) {
	case "yaml", "yml", "json", "md", "mdx", "rst", "adoc", "txt":
	default:
		return false
	}
	if c := g.domainConfig; c != nil {
		for _, r := range c.Routes {
			if r.File == fp {
				return false
			}
		}
	}
	return true
}

// segsMatch says a documented route is a served one: the same segments, or under a served wildcard (`/x/*`).
func segsMatch(claim, served []string) bool {
	if n := len(served); n > 0 && (served[n-1] == "*" || served[n-1] == "**") {
		return len(claim) >= n-1 && strings.Join(claim[:n-1], "/") == strings.Join(served[:n-1], "/")
	}
	return strings.Join(claim, "/") == strings.Join(served, "/")
}
