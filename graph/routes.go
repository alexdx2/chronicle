package graph

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/manifest"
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
	// addr is the record of the endpoint of each chain (address contract v1, role "endpoint")
	addr []EndpointAddr
}

// composeSite composes every full path of a site.
func composeSite(c *ConfigHosts, m *RouteModel, comp *routeComposer, si int) routeCand {
	s := m.Sites[si]
	cand := routeCand{site: si}
	local, lsites, ok := comp.resolve(s.Local, PrefixSite{})
	if !ok {
		if comp.row != nil && s.Local != nil {
			// an unresolvable part stops the path; it never yields "/" (spec W10 D3)
			comp.row(s.File, s.Line, CodePathUnresolved, "the path "+s.Local.Text+" has a part nothing fixes: no route")
		}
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
		open := append([]openPiece{}, ch.Open...)
		if !s.Bare {
			var note string
			var uopen []openPiece
			pre, post, sites, note, uopen = c.unitChainOpen(s.File, inFile, comp)
			if note != "" {
				comp.note(s.File, note)
			}
			for _, u := range uopen {
				if comp.row != nil {
					comp.row(s.File, s.Line, u.Code, "the unit prefix "+u.Text+" ("+u.File+openLine(u.Line)+") is not settled by the repository's values: the endpoint's front part is incomplete")
				}
				open = append(open, u)
			}
		}
		all := append(append(append(append([]string{}, pre...), ch.Mount...), post...), own...)
		base := append(append(append(append([]string{}, pre...), ch.Mount...), post...), ch.Own...)
		if s.FS || ch.Reached || len(pre)+len(post) > 0 || len(open) > 0 {
			cand.addr = append(cand.addr, newEndpointAddr(local, base, uniqueOpen(open)))
		} else {
			// no mount, no prefix of the scope, no unit prefix: the engine read no layer in front of the site
			cand.addr = append(cand.addr, unseenLayersAddr(local))
		}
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
func (c *ConfigHosts) unitChain(file, inFile string, comp *routeComposer) (pre, post []string, sites []PrefixSite, note string) {
	pre, post, sites, note, _ = c.unitChainOpen(file, inFile, comp)
	return
}

func openLine(l int) string {
	if l <= 0 {
		return ""
	}
	return ":" + itoa(l)
}

// unitChainOpen is unitChain with the prefixes nobody could settle: a prefix that is an expression the
// repository's values do not give, and two different prefixes of one layer (none applies, as before). The path
// holds what is known; the pieces say what is not (W13b part 3).
func (c *ConfigHosts) unitChainOpen(file, inFile string, comp *routeComposer) (pre, post []string, sites []PrefixSite, note string, open []openPiece) {
	if c == nil || len(c.RoutePrefixes) == 0 {
		return
	}
	table := c.RoutePrefixes
	if comp != nil {
		table = comp.unitPrefixes(c)
	}
	chosen, shadowed, n := choosePrefixesIn(table, file)
	if n != "" {
		return nil, nil, nil, n, []openPiece{{Code: CodeBaseUnitAmbiguous, Text: n, File: file}}
	}
	for _, rp := range shadowed {
		if skipByExclude(rp, inFile) {
			continue
		}
		p := openPiece{Code: CodeBaseUnitOpen, Text: rp.Expr}
		if len(rp.Sites) > 0 {
			p.File, p.Line = rp.Sites[0].File, rp.Sites[0].Line
		}
		open = append(open, p)
	}
	for _, rp := range chosen {
		if skipByExclude(rp, inFile) {
			continue
		}
		if rp.Expr != "" {
			p := openPiece{Code: CodeBaseUnitOpen, Text: rp.Expr}
			if len(rp.Sites) > 0 {
				p.File, p.Line = rp.Sites[0].File, rp.Sites[0].Line
			}
			open = append(open, p)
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
	anchored := map[claimKey2]bool{}
	var argEv map[int]bool
	weakHit := map[int]bool{}
	// weak: an argument-style site whose router nothing shows to be one serves only when the model claims an endpoint
	// on its statement (spec W12f F1)
	weak := func(si int) bool {
		s := m.Sites[si]
		if !s.Arg {
			return false
		}
		if argEv == nil {
			argEv = m.ArgEvidence()
		}
		return !argEv[s.Node]
	}
	var served map[string]map[string]bool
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
		serverSites := 0
		for _, si := range sidx {
			if st := m.Sites[si]; !st.Client && (len(st.Verbs) > 0 || st.FS) {
				serverSites++
			}
		}
		var out []Fact
		for _, f := range files[i].facts {
			if f.Kind != "endpoint" || f.Origin == configUseOrigin || !httpPrefixable(f.Method) {
				out = append(out, f)
				continue
			}
			path := endpointFactPath(f)
			if why := g.deadClaimLine(fp, f.Line); why != "" {
				// a claim in a range the file's own constants rule out is dropped, whether or not a site matched (spec W10 D5)
				g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeDeadBranch, why)
				continue
			}
			sawUnmounted := false
			sawUnreached := ""
			best, bestD := -1, 1<<30
			for _, si := range sidx {
				s := m.Sites[si]
				if s.Client || !siteVerbOK(s.Verbs, f.Method) {
					continue
				}
				if weak(si) && !g.weakSiteClaimed(s) {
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
			if best < 0 && serverSites == 0 {
				// no site of the file backs the claim: its anchor is checked in the text (spec W10 D1). The engine's own
				// sites stay first: a claim that is the tail of a route the engine composes in its unit is that route
				if served == nil {
					served = servedSuffixes(m, cand)
				}
				if served[m.UnitOf(fp)][strings.Join(routeSegs(path), "/")] {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteNoSite, "no registration site of the file backs the endpoint; the engine composes the route from a site of its unit")
					continue
				}
				if line, why, ok := g.claimAnchor(fp, f, path, c, comp); !ok {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeRouteNoSite, "no registration site of the file backs the endpoint; "+why)
					continue
				} else if routeSeg(lastSeg(path)) != ":" && mountLine(m, fp, line) {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpPrefixAsRoute, "the anchor line mounts a part of the application: the claim names a mount, not a route")
					continue
				} else if reached, rwhy := c.RouteReach.At(fp, line); !reached {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpUnreached, rwhy)
					continue
				} else {
					targets, tsites, taddrs, unreached := g.anchoredTargets(fp, path, line, m, comp, c)
					if unreached != "" {
						g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpUnreached, unreached)
						continue
					}
					for ti, target := range targets {
						nf := f
						nf.Addr = addrAt(taddrs, ti)
						if target != path || len(tsites[ti]) > 0 {
							nf.InFilePath = path
							nf.Target = target
							if nf.To != "" && f.Target == "" {
								nf.To = target
							}
							nf.PrefixSites = append(append([]PrefixSite{}, f.PrefixSites...), dedupSites(tsites[ti])...)
							if target != path {
								g.noteFact(StagePrecision, fp, f, OutcomeRewritten, CodeRouteComposed, path+" -> "+target)
							}
						}
						g.note(Disposition{File: fp, Line: f.Line, Kind: "endpoint", Origin: OriginModelAnchored, Stage: StagePrecision, Raw: rawFact(f), Outcome: OutcomeKept, Code: CodeEpAnchored,
							Detail: "no site in the file; the anchor is written at line " + itoa(line) + " and the holder is reached"})
						out = append(out, nf)
						anchored[claimKey2{fp, strings.ToUpper(strings.TrimSpace(nf.Method)), endpointFactPath(nf)}] = true
					}
					continue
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
			if weak(best) {
				weakHit[best] = true
			}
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
					if target == path && ci < len(cd.chains) && cd.chains[ci].Claim {
						if chain := append(append([]string{}, cd.chains[ci].Mount...), cd.chains[ci].Own...); len(chain) > 0 && len(stripLead(routeSegs(path), routeSegsOf(chain))) < len(routeSegs(path)) {
							g.noteContained(fp, path, strings.Join(chain, "/"))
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
					if ci < len(cd.addr) {
						a := cd.addr[ci]
						if kept {
							// the claim says more in front of the route than the composition put there: the chain was not followed to its end
							a = a.incomplete()
						}
						nf.Addr = &a
					}
					out = append(out, nf)
				}
			}
		}
		files[i].facts = out
	}

	g.dropPrefixAsRoute(files, anchored, m, cand)

	// sites no claim covers
	byFile := map[string]int{}
	// the domain's manifest scan scope, read once and only when a site needs it
	var scopeCfg *manifest.ScanConfig
	scopeRead := false
	inDomainScope := func(file string) bool {
		if g.generatedScope {
			// the manifest is the profile's own scope, not the repository's: a file it dropped is added
			return true
		}
		if !scopeRead {
			scopeCfg, scopeRead = domainScanScope(ProjectRoot(), domainKey), true
		}
		return InScope(file, scopeCfg)
	}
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
		if weak(si) {
			if !weakHit[si] {
				// the engine never adds it: a model claim on the statement is what makes it a site
				g.note(Disposition{File: s.File, Line: s.Line, Kind: "endpoint", Origin: OriginConfig, Stage: StageInject,
					Raw: rawText(s.Text), Outcome: OutcomeDropped, Code: CodeArgSiteUnevidenced,
					Detail: "the first argument is not shown to be a router and no endpoint claim of the model agrees with the statement"})
			}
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
						} else if !inDomainScope(s.File) {
							// the manifest's scan scope excludes the file: its routes are not the domain's, however
							// the engine reached them (a retirement of the file stays retired, and a fresh scan under
							// the same manifest agrees, spec W9 R4)
							continue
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
					Addr: addrAt(cd.addr, ci),
				})
			}
		}
	}
	return files
}

// weakSiteClaimed says a model endpoint claim may be served by an argument-style site whose router is unevidenced: the
// call sink pass does not read the statement as a request sent (spec W12f F1 (c)). The agreement of verb and path is
// the caller's own test of every site; the claim's line is not asked for, since the model often states none and the
// path it claims is what ties it to the statement.
func (g *Graph) weakSiteClaimed(s RouteSite) bool {
	end := s.EndLine
	if end < s.Line {
		end = s.Line
	}
	for l := s.Line; l <= end; l++ {
		if g.siteFileClient(s.File, l) {
			return false
		}
	}
	return true
}

// ArgEvidence lists the scopes the code shows to be routers, for the statements that register a route on a router
// they are handed as an argument (spec W12f F1 (b)). It is the evidence the engine asks of the receiver of a
// receiver-style site, read from the model: a scope that has a receiver-style site, a scope that mounts something
// (not a function call), the child or the parent of a verified model mount, the child of a mount fact the engine's own reading confirms, and what a router hands down: a scope
// mounted under a router, a function under a call that passes one (a parameter whose callers pass such a value).
// A function is never evidence of itself: its own receiver-style sites say nothing of its parameter.
func (m *RouteModel) ArgEvidence() map[int]bool {
	ev := map[int]bool{}
	routerKind := func(n int) bool {
		if n < 0 || n >= len(m.Nodes) {
			return false
		}
		k := m.Nodes[n].Kind
		return k == "var" || k == "value" || k == "region"
	}
	for _, s := range m.Sites {
		if !s.Arg && !s.Client && routerKind(s.Node) {
			ev[s.Node] = true
		}
	}
	for n := range m.ClaimRouters {
		ev[n] = true
	}
	for _, mt := range m.Mounts {
		if mt.Claim {
			if mt.From >= 0 {
				ev[mt.From] = true
			}
			ev[mt.To] = true
			continue
		}
		if !mt.Gen && !mt.Inner && routerKind(mt.From) && mt.To >= 0 && mt.To < len(m.Nodes) && m.Nodes[mt.To].Kind != "func" {
			ev[mt.From] = true
		}
	}
	for changed, rounds := true, 0; changed && rounds < 16; rounds++ {
		changed = false
		for _, mt := range m.Mounts {
			if mt.From >= 0 && ev[mt.From] && !ev[mt.To] {
				ev[mt.To], changed = true, true
			}
		}
	}
	return ev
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
	// Addr is the record of the endpoint (address contract v1, role "endpoint")
	Addr EndpointAddr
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
				out = append(out, ComposedRoute{File: s.File, Line: s.Line, Method: v, Path: p, InFile: cd.in[ci], Addr: cd.addr[ci]})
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
func (g *Graph) routePrefixEvidence(edgeKey string, fact Fact, extractorID string, revisionID int64, record map[string]any) int {
	n := 0
	seen := map[PrefixSite]bool{}
	for _, s := range fact.PrefixSites {
		if s.File == "" || s.Text == "" || seen[s] {
			continue
		}
		seen[s] = true
		body := map[string]any{"substring": s.Text, "route_prefix": fact.Target, "in_file": fact.InFilePath}
		// the row of a prefix declaration can end up the only row of the edge (it shares file and line with the row of
		// the route when the claim is anchored there, and a later re-anchoring merges them): it carries the record too
		body["addr"] = record
		assertion, _ := json.Marshal(body)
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

type claimKey2 struct{ file, method, path string }

// dropPrefixAsRoute drops an ANY claim that was anchored and whose path is a strict prefix of another endpoint of
// its unit: it names a mount, not a route (spec W10 D1.3).
func (g *Graph) dropPrefixAsRoute(files []fileFacts, anchored map[claimKey2]bool, m *RouteModel, cand func(int) routeCand) {
	if len(anchored) == 0 {
		return
	}
	byUnit := map[string][][]string{}
	for i := range files {
		u := m.UnitOf(files[i].filePath)
		for _, f := range files[i].facts {
			if f.Kind == "endpoint" {
				byUnit[u] = append(byUnit[u], routeSegs(endpointFactPath(f)))
			}
		}
	}
	for si, s := range m.Sites {
		if s.Client {
			continue
		}
		u := m.UnitOf(s.File)
		for _, p := range cand(si).paths {
			byUnit[u] = append(byUnit[u], routeSegs(p))
		}
	}
	for i := range files {
		fp := files[i].filePath
		var kept []Fact
		changed := false
		for _, f := range files[i].facts {
			k := claimKey2{fp, strings.ToUpper(strings.TrimSpace(f.Method)), endpointFactPath(f)}
			if f.Kind == "endpoint" && anchored[k] && (k.method == "ANY" || k.method == "ALL") {
				mine := routeSegs(k.path)
				prefix := false
				for _, other := range byUnit[m.UnitOf(fp)] {
					if len(other) > len(mine) && strings.Join(other[:len(mine)], "/") == strings.Join(mine, "/") {
						prefix = true
						break
					}
				}
				if prefix {
					g.noteFact(StagePrecision, fp, f, OutcomeDropped, CodeEpPrefixAsRoute, "an ANY claim whose path is a strict prefix of another endpoint of the unit names a mount")
					changed = true
					continue
				}
			}
			kept = append(kept, f)
		}
		if changed {
			files[i].facts = kept
		}
	}
}

func lastSeg(path string) string {
	segs := splitRoute(path)
	if len(segs) == 0 {
		return ""
	}
	return segs[len(segs)-1]
}

// mountLine says a line of a file writes a mount of the route model: it names a prefix, whatever verb a claim gives it.
func mountLine(m *RouteModel, file string, line int) bool {
	for _, mt := range m.Mounts {
		if mt.Site.File == file && mt.Site.Line == line && !mt.Inner {
			return true
		}
	}
	return false
}

// servedSuffixes lists, per unit, every tail of every route the engine composes (segments joined by "/").
func servedSuffixes(m *RouteModel, cand func(int) routeCand) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for si, s := range m.Sites {
		if s.Client || len(s.Verbs) == 0 && !s.FS {
			continue
		}
		u := m.UnitOf(s.File)
		if out[u] == nil {
			out[u] = map[string]bool{}
		}
		for _, p := range cand(si).paths {
			segs := routeSegs(p)
			for i := range segs {
				out[u][strings.Join(segs[i:], "/")] = true
			}
		}
	}
	return out
}

// deadClaimLine says a line of a file lies in a dead range (code after an early exit or in a branch a constant rules out).
func (g *Graph) deadClaimLine(fp string, line int) string {
	if line <= 0 {
		return ""
	}
	cf := g.codeFile(fp)
	if cf == nil {
		return ""
	}
	if g.deadCache == nil {
		g.deadCache = map[string][]DeadRange{}
	}
	rs, ok := g.deadCache[fp]
	if !ok {
		rs = DeadRanges(cf)
		g.deadCache[fp] = rs
	}
	for _, r := range rs {
		if line >= r.From && line <= r.To {
			return r.Why
		}
	}
	return ""
}
