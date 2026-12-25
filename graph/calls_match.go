package graph

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
)

// Matching model claims to sites (spec W7 B3.5). The model says "this file
// calls X"; the code says where a request is sent. A claim is matched to the
// site whose address fits it (same path pieces, then the nearest line), the
// edge is written from the site (its line, its text, its method). A claim no
// site fits is kept only when its address is a live string of the file that is
// not a link and not a base; a link or a base gets a ledger code, and a
// claim about something that is no sink at all is dropped. A site no claim
// covers is added: http recall does not depend on the model.

// pathSegs reads the path of a target (a URL, a template, an env name followed
// by a path) as segments; a parameter piece is "*".
func pathSegs(target string) (host string, segs []string) {
	t := strings.TrimSpace(cleanCallTarget(target))
	if i := strings.Index(t, "://"); i >= 0 {
		t = t[i+3:]
		j := hostEnd(t)
		if j < 0 {
			return t, nil
		}
		host, t = t[:j], t[j:]
	} else if !strings.HasPrefix(t, "/") {
		j := strings.Index(t, "/")
		if j < 0 {
			return t, nil
		}
		host, t = t[:j], t[j:]
	}
	t = cutQueryFragment(t)
	for _, s := range strings.Split(strings.Trim(t, "/"), "/") {
		if s == "" {
			continue
		}
		segs = append(segs, segPattern(s))
	}
	return host, segs
}

// hostEnd is where the host of an address (the text after its scheme) ends: the first
// slash, query or fragment that is not part of a placeholder. -1 when the text is only a host.
func hostEnd(t string) int {
	depth := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case '/':
			if depth == 0 {
				return i
			}
		case '?', '#':
			if depth == 0 && !(t[i] == '#' && i+1 < len(t) && t[i+1] == '{') {
				return i
			}
		}
	}
	return -1
}

func segPattern(s string) string {
	switch {
	case strings.ContainsAny(s, "{}$") && !strings.HasPrefix(s, "{") || strings.HasPrefix(s, "{") || strings.HasPrefix(s, ":") || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "["),
		strings.Contains(s, "%s"), strings.Contains(s, "%d"), strings.Contains(s, "#{"):
		return "*"
	}
	return strings.ToLower(s)
}

func siteSegs(s *CallSite) (host string, segs []string) {
	parts := s.URL.Parts
	text := s.URL.Canonical()
	if len(parts) > 0 && parts[0].Kind != PartLit {
		// a base that is a name (an env variable, a key, a parameter): the path is what follows it
		if parts[0].Kind != PartParam && parts[0].Kind != PartUnknown {
			host = parts[0].Text
		}
		text = Value{Parts: parts[1:]}.Canonical()
		if parts[0].Kind == PartEntry {
			if h, _ := pathSegs(parts[0].Text); h != "" {
				host = h
			}
		}
		if text != "" && !strings.HasPrefix(text, "/") {
			text = "/" + text
		}
		_, segs = pathSegs(text)
		return host, segs
	}
	return pathSegs(text)
}

// wildSegs says a path has no literal piece.
func wildSegs(segs []string) bool {
	for _, s := range segs {
		if s != "*" && !strings.ContainsAny(s, "{}") {
			return false
		}
	}
	return true
}

func segEq(a, b string) bool { return a == "*" || b == "*" || a == b }

// segFit scores how well two paths describe one request.
func segFit(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		if len(a) == 0 && len(b) == 0 {
			return 40
		}
		return 0
	}
	literal := func(x []string) int {
		n := 0
		for _, s := range x {
			if s != "*" {
				n++
			}
		}
		return n
	}
	if len(a) == len(b) {
		ok := true
		for i := range a {
			if !segEq(a[i], b[i]) {
				ok = false
				break
			}
		}
		if ok {
			if literal(a) == 0 && literal(b) == 0 {
				return 30
			}
			return 100
		}
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	if literal(short) == 0 {
		return 0
	}
	// the shorter path is a run of the longer one, at its start or its end
	for _, off := range []int{0, len(long) - len(short)} {
		ok := true
		for i := range short {
			if !segEq(short[i], long[off+i]) {
				ok = false
				break
			}
		}
		if ok {
			return 70
		}
	}
	// every literal piece of the shorter one appears in order in the longer one
	j := 0
	for _, s := range short {
		if s == "*" {
			continue
		}
		for j < len(long) && long[j] != s {
			j++
		}
		if j == len(long) {
			return 0
		}
		j++
	}
	return 45
}

func hostsDiffer(a, b string) bool {
	norm := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if i := strings.LastIndex(h, "@"); i >= 0 {
			h = h[i+1:]
		}
		return h
	}
	a, b = norm(a), norm(b)
	if a == "" || b == "" || strings.ContainsAny(a, "{$") || strings.ContainsAny(b, "{$") {
		return false
	}
	// a config name or env variable is not a host
	if !strings.ContainsAny(a, ".:") && !strings.ContainsAny(b, ".:") {
		return false
	}
	strip := func(h string) string {
		if i := strings.LastIndex(h, ":"); i > 0 {
			return h[:i]
		}
		return h
	}
	return strip(a) != strip(b) && !strings.HasPrefix(strip(a), strip(b)+".") && !strings.HasPrefix(strip(b), strip(a)+".")
}

// bestSite picks the site a claim is about, nil when none fits.
func bestSite(sites []*CallSite, fact Fact) (*CallSite, int) {
	fh, fsegs := pathSegs(fact.Target)
	var best *CallSite
	bestScore := 0
	for _, s := range sites {
		sh, ssegs := siteSegs(s)
		score := segFit(fsegs, ssegs)
		for _, cand := range s.Cands {
			if _, cs := pathSegs(cand); segFit(fsegs, cs) > score {
				score = segFit(fsegs, cs)
			}
		}
		if score == 0 && wildSegs(ssegs) && len(fsegs) > 0 {
			score = 25 // a wrapper's request: the claim's path comes from the callers
		}
		if score == 0 {
			continue
		}
		if strings.Contains(fact.Target, "://") && hostsDiffer(fh, sh) {
			continue
		}
		if fact.Method != "" && s.Method != "" && !strings.EqualFold(fact.Method, s.Method) {
			score -= 25
		}
		if s.claimed {
			score -= 15
		}
		if fact.Line > 0 {
			d := fact.Line - s.Line
			if d < 0 {
				d = -d
			}
			if d <= 3 {
				score += 5
			}
		}
		if score > bestScore {
			best, bestScore = s, score
		}
	}
	if bestScore <= 0 {
		return nil, 0
	}
	return best, bestScore
}

// coveredPaths are the files the scan has read (coverage rows and files with facts) and their sorted paths.
func (g *Graph) coveredPaths(files []fileFacts, domainKey string) (map[string]bool, []string) {
	covered := map[string]bool{}
	for p := range g.coveredFiles(domainKey) {
		covered[p] = true
	}
	for _, ff := range files {
		covered[ff.filePath] = true // a file the scan has facts of was read
	}
	g.coveredSet = covered
	lx := g.lex()
	paths := make([]string, 0, len(covered))
	for p := range covered {
		if lx.InSkippedDir(p) {
			continue // a skipped directory is outside the scan: its standing coverage is no source to read
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return covered, paths
}

// declaredPasses runs the passes that read a file's own text and need no config table: the client GraphQL
// operations, the code-first GraphQL server fields and the SDK hosts. They run wherever resolution runs, so a
// structural-only scan or a refresh (which resolve before the config pass has installed its table) states the
// same endpoints and calls as a full one.
func (g *Graph) declaredPasses(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	if g.resolveRole == store.DepsExtractionRole {
		return files
	}
	covered, paths := g.coveredPaths(files, domainKey)
	gqlIdx := g.buildGQLIndex(paths)
	g.gqlIdx = gqlIdx
	for _, p := range paths {
		if isNonCallSiteFile(p) {
			continue
		}
		files = g.clientOperationFacts(p, covered, files, idx, seen, gqlIdx)
		files = g.serverGraphQLFacts(p, covered, files, idx, seen)
		files = g.sdkCallFacts(p, covered, files, idx, seen)
	}
	return files
}

func isCallFact(f Fact) bool { return f.Kind == "http_call" || f.Kind == "calls_endpoint" }

// matchCallSites is the claim/site pass over every covered file. It runs after
// the declarative clients are injected and before route endpoints are.
func (g *Graph) matchCallSites(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	// the manifest pass reads manifests; the calls of the code belong to the resolves that read
	// the files. It still learns which client bases the sinks use.
	depsOnly := g.resolveRole == store.DepsExtractionRole
	if g.domainConfig == nil || g.resolver().Index == nil {
		// no config table (a structural-only run, a refresh): the declared passes still read the files
		return g.declaredPasses(files, idx, seen, domainKey)
	}
	covered, paths := g.coveredPaths(files, domainKey)
	var gqlIdx *gqlIndex
	if !depsOnly {
		gqlIdx = g.buildGQLIndex(paths)
		g.gqlIdx = gqlIdx
	}
	for _, p := range paths {
		if isNonCallSiteFile(p) {
			continue
		}
		if !depsOnly {
			files = g.clientOperationFacts(p, covered, files, idx, seen, gqlIdx)
			files = g.serverGraphQLFacts(p, covered, files, idx, seen)
			files = g.sdkCallFacts(p, covered, files, idx, seen)
		}
		fs := g.callSites(p)
		if fs.f == nil {
			continue
		}
		sites := g.allSites(p)
		for _, st := range sites {
			if st.BaseFile != "" {
				if g.baseServed == nil {
					g.baseServed = map[string]bool{}
				}
				g.baseServed[st.BaseFile+":"+itoa(st.BaseLine)] = true
			}
		}
		if depsOnly {
			continue
		}
		i, hasFacts := idx[p]
		if hasFacts {
			files[i].facts = g.matchClaims(p, fs, sites, files[i].facts)
		}
		if fs.generated {
			continue
		}
		for _, s := range sites {
			if s.claimed || !g.addable(s) {
				continue
			}
			if g.detOn() && dependsOnOtherFiles(s) {
				// the structural reading of a file is kept while the file is unchanged; an
				// address that reads another file's value would go stale when that file changes
				continue
			}
			key := fmt.Sprintf("%s\x00site\x00%d\x00%s", p, s.Line, s.Method)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !hasFacts {
				if !covered[p] {
					continue
				}
				files = append(files, fileFacts{filePath: p})
				i = len(files) - 1
				idx[p] = i
				hasFacts = true
			}
			s.claimed = true
			from := ""
			if ts := typeScopeOf(fs.f, s.Scope); ts >= 0 {
				from = fs.f.Scopes[ts].Name
			}
			files[i].facts = append(files[i].facts, Fact{
				Kind: "http_call", From: from, FromType: "provider", Method: s.Method, Target: s.Target(),
				Origin: callSiteOrigin, Line: s.Line, EvidenceText: s.Text, Confidence: 1.0, site: s,
				Note: "request sink (" + s.Kind + ")",
			})
		}
	}
	return files
}

// dependsOnOtherFiles says the address of a site was read from a definition
// in another file or from the config table.
func dependsOnOtherFiles(s *CallSite) bool {
	if s.URL.Entry != nil || s.BaseFile != "" && s.BaseFile != s.File {
		return true
	}
	for _, d := range s.URL.Sites {
		if d.File != "" && d.File != s.File {
			return true
		}
	}
	return false
}

// strongSite says a site's address names where the request goes: a literal
// host, an environment variable, a config key or entry.
func strongSite(s *CallSite) bool {
	if len(s.URL.Parts) == 0 {
		return false
	}
	switch s.URL.Parts[0].Kind {
	case PartEnv, PartKey, PartEntry:
		return true
	case PartParam:
		return namedBaseSite(s) || keyedBaseSite(s)
	}
	return strings.Contains(s.URL.Canonical(), "://")
}

// valueNamesBase says an address begins with something that names where the request goes:
// an environment variable, a config key or entry, or a literal host.
func valueNamesBase(v Value) bool {
	if len(v.Parts) == 0 {
		return false
	}
	switch v.Parts[0].Kind {
	case PartEnv, PartKey, PartEntry:
		return true
	}
	return strings.Contains(v.Canonical(), "://")
}

// namedBaseSite says the address of a site starts with the base the client's
// type was given when it was built, a name the code writes (a member of a
// settings object): the name says where the request goes.
func namedBaseSite(s *CallSite) bool {
	return len(s.URL.Parts) > 0 && s.URL.Parts[0].Kind == PartParam && s.HasBase && placeholderExprRe.MatchString(s.URL.Parts[0].Text)
}

// keyedBaseSite says the address of a site starts with the word a caller passed
// for a table its wrapper indexes (W13b K1): the word names the base.
func keyedBaseSite(s *CallSite) bool {
	return s.keyWord != "" && len(s.URL.Parts) > 0 && s.URL.Parts[0].Kind == PartParam && s.URL.Parts[0].Text == s.keyWord
}

// addable says a site no claim covers is worth a fact: it says something of
// its own (a literal host or path piece, a base, an env read).
func (g *Graph) addable(s *CallSite) bool {
	if keyedBaseSite(s) {
		return strings.Contains(s.URL.Canonical(), "/")
	}
	if namedBaseSite(s) {
		// a request on a client whose base is a name: it has a path the code writes and the
		// name of its base, which is what the reference states (W13)
		return strings.Contains(s.URL.Canonical(), "/")
	}
	if len(s.URL.Parts) == 0 || !s.URL.Bound() || s.URL.Parts[0].Kind == PartParam || s.URL.Parts[0].Kind == PartUnknown {
		return false
	}
	canon := s.URL.Canonical()
	if s.Method == "" && s.Kind == "sink" && !strings.Contains(canon, "/") {
		return false
	}
	return true
}

// matchClaims matches the call facts of one file to its sites.
func (g *Graph) matchClaims(file string, fs *fileSites, sites []*CallSite, facts []Fact) []Fact {
	out := make([]Fact, 0, len(facts))
	// the sinks a claim of the file is about: a claim no sink fits is judged against the
	// others (a sink that another claim stands on is not a sink the first claim missed)
	fs.fitted = map[*CallSite]bool{}
	for _, fact := range facts {
		if isCallFact(fact) && fact.Origin != configUseOrigin && fact.Origin != callSiteOrigin {
			if s, _ := bestSite(sites, fact); s != nil {
				fs.fitted[s] = true
			}
		}
	}
	for _, fact := range facts {
		if !isCallFact(fact) || fact.Origin == configUseOrigin || fact.Origin == callSiteOrigin {
			out = append(out, fact)
			continue
		}
		// a claim anchored inside a dead range is dropped, whether or not it matches a site (spec W9 K9)
		if r := fs.dead[fact.Line]; r != nil {
			g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeDeadBranch, r.Why+" (lines "+itoa(r.From)+"-"+itoa(r.To)+")")
			continue
		}
		// a claim anchored in a function or a type nothing references is dropped on that evidence (spec W10 D5)
		if why, un := g.domainConfig.reachHolder(file, fact.Line, false); un {
			g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallUnreached, why)
			continue
		}
		// a claim at a wrapper's own sink line, naming a parameter, a table or an environment name, when the wrapper has
		// callers that carry the facts: dropped (spec W9 K11)
		if g.wrapperLineClaim(fs, fact) {
			g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallWrapperLine,
				"the line is a pass-through wrapper's own sink; its callers carry the calls")
			continue
		}
		s, _ := bestSite(sites, fact)
		if s != nil {
			s.claimed = true
			if fact.Kind == "http_call" {
				fact.site = s
				fact.Line = s.Line
				if fact.Method == "" {
					fact.Method = s.Method
				}
				// a claim that names a path only goes where the sink's client goes (a literal
				// host, an env variable, a config entry)
				if t := strings.TrimSpace(fact.Target); !strings.Contains(t, "://") && strings.HasPrefix(t, "/") && strongSite(s) {
					fact.Target = s.Target()
				}
			} else if t := strings.TrimSpace(fact.Target); fact.Kind == "calls_endpoint" && !strings.Contains(t, "://") && strings.HasPrefix(t, "/") && strongSite(s) {
				// a claim of an internal call that names a path only, where the sink's client goes
				// somewhere the code names (a literal host, an env variable, a config key or entry),
				// is a request to that address: it takes the sink's address as an http_call claim
				// does (W13b 1e). A sink with no such base leaves the claim as it was.
				fact.Kind, fact.site, fact.Line = "http_call", s, s.Line
				if fact.Method == "" {
					fact.Method = s.Method
				}
				fact.Target = s.Target()
			}
			out = append(out, fact)
			continue
		}
		// no sink fits the claim
		out = g.unmatchedClaim(file, fs, fact, out)
	}
	return out
}

// unmatchedClaim decides what becomes of a claim no sink's address fits: a
// string of the code that spells the address and flows into a sink (directly,
// through a constant or a function that returns it, or through a wrapper)
// attaches the claim to that sink; an address that is only built and handed on
// (a link, a callback URL, a client base) is dropped with its reason; so is a
// claim nothing in the file sends.
func (g *Graph) unmatchedClaim(file string, fs *fileSites, fact Fact, out []Fact) []Fact {
	pathLit := extractPathFromURL(fact.Target)
	if l := g.matchingLink(fs, fact); l != nil {
		g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallLink,
			fmt.Sprintf("the address is built at line %d and handed on as a link, never requested: %s", l.Line, l.Text))
		return out
	}
	if strings.EqualFold(fact.Method, "GRPC") || strings.HasPrefix(strings.ToLower(fact.Target), "grpc") {
		// an RPC claim names a method of a generated stub: the call of that method is the call
		name := fact.Target
		if i := strings.LastIndexAny(name, "/."); i >= 0 {
			name = name[i+1:]
		}
		for _, c := range fs.f.Calls {
			if !c.Decl && c.Name() == name && len(c.Callee) > 1 {
				fact.Line = c.Line
				fact.EvidenceText = clipText(lineText(fs.f, c.Line))
				return append(out, fact)
			}
		}
	}
	lits := g.literalStrings(fs, fact, pathLit)
	if len(lits) > 0 && len(fs.deadUse) > 0 {
		// the address is built here and held by a name; every use of that name sits in a dead range (spec W9 K9)
		// the name the address is assigned to; an address held by no name is judged by the names of its line
		line := lineText(fs.f, lits[0].Line)
		names := []string{g.heldName(fs, lits[0].Line)}
		if names[0] == "" {
			names = identTokens(line)
		}
		for _, id := range names {
			if id != "" && fs.deadUse[id] && !g.liveName(file, fs, id) && !g.isLiteralWordOf(line, id) {
				g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallDeadUse,
					fmt.Sprintf("the address is held by %s, which only code that never runs sends (line %d)", id, lits[0].Line))
				return out
			}
		}
	}
	for _, lit := range lits {
		if sink := g.consumer(fs, lit); sink != nil {
			sink.claimed = true
			if fact.Kind == "http_call" {
				fact.site = sink
				fact.Line = sink.Line
				if t := strings.TrimSpace(fact.Target); !strings.Contains(t, "://") && strings.HasPrefix(t, "/") {
					if v, ok := g.addressAround(fs, lit); ok {
						fact.Target = strings.ReplaceAll(v.Canonical(), "{?}", "{_}")
					}
				}
			} else if t := strings.TrimSpace(fact.Target); fact.Kind == "calls_endpoint" && !strings.Contains(t, "://") && strings.HasPrefix(t, "/") {
				// the same for a claim of an internal call: when the address around the string
				// names where the request goes it is an http_call to that address (W13b 1e)
				if v, ok := g.addressAround(fs, lit); ok && valueNamesBase(v) {
					fact.Kind, fact.site, fact.Line = "http_call", sink, sink.Line
					fact.Target = strings.ReplaceAll(v.Canonical(), "{?}", "{_}")
				}
			}
			return append(out, fact)
		}
	}
	if out2, ok := g.reanchorClientClaim(file, fs, fact, out); ok {
		return out2
	}
	if len(lits) > 0 && fs.baseLns[lits[0].Line] {
		g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallBaseOnly,
			fmt.Sprintf("line %d gives a client its base; no sink of the file sends to it", lits[0].Line))
		return out
	}
	sinks := len(fs.opaque)
	for _, st := range fs.sites {
		if !fs.fitted[st] {
			sinks++
		}
	}
	if sinks == 0 && len(lits) > 0 && strings.Contains(fact.Target, "://") {
		// the file has no sink of a kind the lexicon names: a literal URL stands where it is written
		fact.Line = lits[0].Line
		fact.EvidenceText = lits[0].Text
		return append(out, fact)
	}
	if sinks == 0 {
		// no sink the lexicon names: a call of something else that takes the address as
		// an argument (an imported client function) is where it is sent
		for _, lit := range lits {
			if c := argOfCall(fs.f, lit); c != nil {
				fact.Line = c.Line
				fact.EvidenceText = lit.Text
				return append(out, fact)
			}
		}
	}
	g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallNoSink,
		"no request sink of the file sends to this address; a string that spells it is only mentioned")
	return out
}

// argOfCall finds the call that takes a string directly as an argument (not
// inside an object literal): `get(base, "/x")`, `send("/x" + id)`.
func argOfCall(f *lexis.File, lit litRef) *lexis.Call {
	var best *lexis.Call
	for i := range f.Calls {
		c := f.Calls[i]
		if c.Decl || c.Off > lit.Off || lit.Off >= c.End {
			continue
		}
		for _, a := range c.Args {
			if a.Off <= lit.Off && lit.Off < a.End && !isObjectLiteral(a.Text) && !isLambda(a.Text) {
				if best == nil || c.Off > best.Off {
					cc := c
					best = &cc
				}
			}
		}
	}
	return best
}

// litRef is a live string that spells a claim's address.
type litRef struct {
	Line int
	Text string
	Off  int
}

// literalStrings lists the live strings of the file that spell the claim's
// path (or its URL), nearest the claim's line first. Import specifiers and
// comments are not strings of the program.
func (g *Graph) literalStrings(fs *fileSites, fact Fact, pathLit string) []litRef {
	f := fs.f
	if f == nil {
		return nil
	}
	var needles []string
	if pathLit != "" {
		needles = append(needles, pathLit)
		for _, r := range pathRunsOf(pathLit) {
			needles = append(needles, r)
			if strings.Count(r, "/") >= 2 {
				needles = append(needles, strings.TrimPrefix(r, "/")) // a join spells its segments without the slash
			}
		}
	} else if t := strings.TrimSpace(fact.Target); strings.Contains(t, "://") {
		needles = append(needles, t)
	}
	importLine := map[int]bool{}
	for _, im := range f.Imports {
		importLine[im.Line] = true
	}
	var out []litRef
	for _, n := range needles {
		if len(n) < 4 {
			continue
		}
		for _, s := range f.Strs {
			if s.Off < len(f.Mask) && f.Mask[s.Off] || importLine[s.Line] {
				continue
			}
			if strings.Contains(string(f.Src[s.Off:s.End]), n) {
				out = append(out, litRef{s.Line, n, s.Off})
			}
		}
		if len(out) > 0 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := out[i].Line-fact.Line, out[j].Line-fact.Line
		if di < 0 {
			di = -di
		}
		if dj < 0 {
			dj = -dj
		}
		return di < dj
	})
	return out
}

var lhsRe = regexp.MustCompile(`^\s*(?:(?:var|let|const|val)\s+)?([\w$]+(?:\s*,\s*[\w$]+)*)\s*(?::=|=)[^=]`)

// addressAround reads the address a string is a piece of: the innermost call
// that joins path segments (JoinPath, urljoin, a builder) holding it, evaluated
// whole. ok only when it says where the request goes.
func (g *Graph) addressAround(fs *fileSites, lit litRef) (Value, bool) {
	f := fs.f
	lx := g.lex()
	var best *lexis.Call
	for i := range f.Calls {
		c := f.Calls[i]
		if c.Decl || c.Off > lit.Off || lit.Off >= c.End || !lx.ValueWord("path_appenders", c.Name()) {
			continue
		}
		if best == nil || c.Off >= best.Off {
			cc := c
			best = &cc
		}
	}
	if best == nil {
		return Value{}, false
	}
	v := g.resolver().Resolve(fs.file, string(f.Src[best.Off:best.End]), best.Line)
	if len(v.Parts) == 0 {
		return Value{}, false
	}
	s := &CallSite{URL: v}
	return v, strongSite(s)
}

// consumer finds the sink a string flows into: the sink whose arguments hold
// it, the sink that takes the constant, property or function it is the value
// of, or the sink a wrapper called with it reaches.
func (g *Graph) consumer(fs *fileSites, lit litRef) *CallSite {
	f := fs.f
	for _, sp := range fs.argSpans {
		if sp.a <= lit.Off && lit.Off < sp.b {
			return sp.site
		}
	}
	names := map[string]bool{}
	result := map[string]bool{} // a name that holds what a call returned when it was given the string
	for _, a := range f.Assigns {
		if a.ExprOff > 0 && a.ExprOff <= lit.Off && lit.Off < a.ExprOff+len(a.Expr) {
			names[a.Name] = true
			for _, c := range f.Calls {
				if !c.Decl && a.ExprOff <= c.Off && c.End <= a.ExprOff+len(a.Expr) && c.Off < lit.Off && lit.Off < c.End {
					result[a.Name] = true
				}
			}
		}
	}
	if m := lhsRe.FindStringSubmatch(lineText(f, lit.Line)); m != nil {
		for _, n := range strings.Split(m[1], ",") {
			if n = strings.TrimSpace(n); n != "" && n != "_" && n != "err" {
				names[n] = true
			}
		}
	}
	sc := scopeAtLine(f, lit.Line)
	for _, id := range ancestors(f, sc) {
		if f.Scopes[id].Kind == lexis.ScopeFunc && f.Scopes[id].Name != "" {
			names[f.Scopes[id].Name] = true
		}
	}
	var best *CallSite
	bestD := 1 << 30
	for _, sp := range fs.argSpans {
		ids := map[string]bool{}
		for _, m := range identRe.FindAllStringIndex(sp.text, -1) {
			w := sp.text[m[0]:m[1]]
			if result[w] && strings.HasPrefix(sp.text[m[1]:], "[") {
				continue // a part read from a call's result (`invoice["id"]`) is not the address the string went into
			}
			ids[w] = true
		}
		for n := range names {
			if ids[n] {
				d := sp.site.Line - lit.Line
				if d < 0 {
					d = -d + 500
				}
				if d < bestD {
					best, bestD = sp.site, d
				}
			}
		}
	}
	if best != nil {
		return best
	}
	// a call of a function of the repository that holds the string in its arguments
	for _, c := range f.Calls {
		if c.Decl || c.Off > lit.Off || lit.Off >= c.End {
			continue
		}
		if len(c.Callee) == 1 && g.platformCall(f, fs.file, c.Name()) {
			continue
		}
		if w := g.wrapperSink(c.Name()); w != nil {
			return w
		}
	}
	return nil
}

// wrapperSink follows a function of the repository (depth <= 3 through the
// calls of its body) to a pass-through wrapper whose sink is the call.
func (g *Graph) wrapperSink(name string) *CallSite {
	idx := g.resolver().Index
	seen := map[string]bool{}
	var walk func(n string, depth int) *CallSite
	walk = func(n string, depth int) *CallSite {
		if depth > 3 || seen[n] {
			return nil
		}
		seen[n] = true
		for _, fd := range idx.FuncsNamed(n) {
			fs := g.callSites(fd.File)
			for _, sm := range fs.summaries {
				if sm.site.collapsed && sm.fn == n {
					return sm.site
				}
			}
			lf := g.codeFile(fd.File)
			if lf == nil || fd.Scope >= len(lf.Scopes) {
				continue
			}
			sc := lf.Scopes[fd.Scope]
			for _, c := range lf.Calls {
				if c.Line >= sc.Line && c.Line <= sc.EndLine && !c.Decl && !(len(c.Callee) == 1 && g.platformCall(lf, fd.File, c.Name())) {
					if w := walk(c.Name(), depth+1); w != nil {
						return w
					}
				}
			}
		}
		return nil
	}
	return walk(name, 0)
}

// nearestOpaque picks the sink of the file whose address the code does not
// spell, nearest to the line a claim names (or to the string that spells it).
func nearestOpaque(fs *fileSites, fact Fact, litLine int) *CallSite {
	var best *CallSite
	bestD := 1 << 30
	ref := fact.Line
	if ref == 0 {
		ref = litLine
	}
	for _, o := range fs.opaque {
		d := o.Line - ref
		if d < 0 {
			d = -d + 1000 // a sink after the definition is the likelier user
		}
		if o.claimed {
			d += 10000
		}
		if d < bestD {
			best, bestD = o, d
		}
	}
	return best
}

// matchingLink finds the link site (an address built and handed on) a claim describes.
func (g *Graph) matchingLink(fs *fileSites, fact Fact) *linkSite {
	_, fsegs := pathSegs(fact.Target)
	for i := range fs.links {
		l := &fs.links[i]
		s := &CallSite{URL: l.URL}
		_, ssegs := siteSegs(s)
		if segFit(fsegs, ssegs) >= 45 {
			return l
		}
	}
	return nil
}

// liveLineHolding is the line of the live code that holds text (the cited line
// when it does, else the nearest one); 0 when none does.
func (g *Graph) liveLineHolding(fs *fileSites, text string, near int) int {
	if fs.f == nil {
		return 0
	}
	best, bestD := 0, 1<<30
	for i, l := range strings.Split(string(fs.f.Masked()), "\n") {
		if !verify.ContainsToken(l, text) {
			continue
		}
		d := i + 1 - near
		if near == 0 {
			d = i
		}
		if d < 0 {
			d = -d
		}
		if d < bestD {
			best, bestD = i+1, d
		}
	}
	return best
}

// pathRunsOf are the leading runs of a path's segments, longest first, for
// finding the literal a caller spells when the rest is composed.
func pathRunsOf(p string) []string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	var out []string
	for n := len(segs) - 1; n >= 1; n-- {
		run := "/" + strings.Join(segs[:n], "/")
		if len(run) >= 4 && !strings.ContainsAny(run, "{:[$") {
			out = append(out, run)
		}
	}
	return out
}

// siteAnchor gives the evidence of a call fact: the text and the line of the
// request it describes. A fact matched to a site cites the site; otherwise
// the live string that spells its path; otherwise what the fact brought.
func (g *Graph) siteAnchor(filePath string, fact Fact, method, pathLit, sub, ctx string) (string, string, int) {
	if fact.Kind == "calls_endpoint" && fact.Origin == callSiteOrigin && fact.Line > 0 && fact.EvidenceText != "" {
		// a client GraphQL operation: the line of its root field, which the file holds as written (the
		// endpoint's path is not a text of the file)
		return fact.EvidenceText, "", fact.Line
	}
	fs := g.callSites(filePath)
	if fs.f == nil {
		// a language the call engine does not read: no site, but the claim may still say which line it is about
		if l := g.claimLine(filePath, fact, sub, pathLit); l > 0 {
			return sub, ctx, l
		}
		return sub, ctx, fact.Line
	}
	site := fact.site
	if site == nil && isCallFact(fact) && fact.EvidenceText == "" {
		site, _ = bestSite(g.allSites(filePath), fact)
	}
	text, c, line := sub, ctx, fact.Line
	both := 0
	if site == nil {
		both = g.claimLine(filePath, fact, sub, pathLit)
	}
	switch {
	case both > 0:
		// no site answers for the claim, and one line holds both the name it reads its address from and
		// the path it states: that line, not the first that holds one of the two
		line = both
	case site != nil:
		// a text the sink's line holds and the claim names (the path, the config
		// symbol the address came from) vouches for the call better than the
		// whole statement
		text, c, line = site.Text, "", site.Line
		if sub != "" && g.lineHoldsLive(fs, site.Line, sub) {
			text = sub
			if ctx != "" && g.lineHoldsLive(fs, site.Line, ctx) {
				c = ctx
			}
		}
	case sub != "" && fact.EvidenceText == "" && g.liveLineHolding(fs, sub, fact.Line) > 0:
		// the text the claim names (a config symbol, the path) where the live code holds it
		line = g.liveLineHolding(fs, sub, fact.Line)
	case fact.Line > 0 && fact.EvidenceText != "" && !fs.f.CommentLine(fact.Line):
		text, c = fact.EvidenceText, ""
	default:
		for _, lit := range g.literalStrings(fs, fact, pathLit) {
			text, c, line = lit.Text, "", lit.Line
			break
		}
	}
	// the evidence line is the code that sends, never a comment
	if fact.Line > 0 && fs.f.CommentLine(fact.Line) {
		if line == fact.Line {
			g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeAnchorComment,
				"the cited line is a comment and no live line anchors the call; the line is cleared")
			return text, "", 0
		}
		g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeAnchorComment,
			fmt.Sprintf("the cited line %d is a comment; the anchor moved to line %d", fact.Line, line))
	}
	return text, c, line
}

// claimLine is the line of a call claim that cites none and that no call site answers for (a language the call
// engine does not read, or a call it did not see): the first live line that holds both the name the claim reads
// its address from and the path it states. Several calls of a file go through one name, and several names
// request one path; only the two together say which call the claim is about. 0 when the claim is not such a
// pair or no line holds it.
func (g *Graph) claimLine(filePath string, fact Fact, sub, pathLit string) int {
	if fact.Line > 0 || fact.EvidenceText != "" || len(pathLit) < 2 || !strings.HasPrefix(pathLit, "/") {
		return 0
	}
	// the name: the text the caller cites when it is not the path itself, else what the stated target writes
	// in front of the path
	name := sub
	if name == "" || name == pathLit || strings.Contains(name, "/") {
		t := strings.TrimSpace(fact.Target)
		if strings.Contains(t, "://") || !strings.HasSuffix(t, pathLit) {
			return 0
		}
		name = strings.TrimSuffix(t, pathLit)
	}
	names := identTokens(name)
	if len(names) == 0 {
		return 0
	}
	f := g.codeFile(filePath)
	if f == nil || !f.Known() {
		src, ok := g.readSourceForConfig(filePath)
		if !ok {
			return 0
		}
		if code, _ := lexicon.Default().SourceSkip([]byte(src)); code != "" {
			return 0
		}
		if f = lexis.ScanFallback(filePath, []byte(src), nil); f == nil || !f.Known() {
			return 0
		}
	}
	for i, l := range strings.Split(string(f.MaskedBytes()), "\n") {
		if !verify.ContainsToken(l, pathLit) {
			continue
		}
		all := true
		for _, n := range names {
			if !verify.ContainsToken(l, n) {
				all = false
				break
			}
		}
		if all {
			return i + 1
		}
	}
	return 0
}

// isLiteralWordOf says the identifier only occurs inside a string literal of the line.
func (g *Graph) isLiteralWordOf(line, id string) bool {
	masked := lineStringLitRe.ReplaceAllString(line, `""`)
	return !strings.Contains(masked, id)
}

var lineStringLitRe = regexp.MustCompile("\"[^\"]*\"|'[^']*'|`[^`]*`")

var nameOnlyTargetRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:\[[^\]]*\])?$`)

// wrapperLineClaim: the claim stands at the line of a pass-through wrapper's sink whose callers are code outside its
// file, and its target is a bare name (a parameter, a table, an environment variable), not an address.
func (g *Graph) wrapperLineClaim(fs *fileSites, fact Fact) bool {
	t := strings.TrimSpace(fact.Target)
	if t == "" || !nameOnlyTargetRe.MatchString(t) || strings.Contains(t, "://") {
		return false
	}
	for _, sm := range fs.summaries {
		if sm.site.Line == fact.Line && sm.site.callers && !sm.site.collapsed {
			return true
		}
	}
	return false
}

// heldName is the name the assignment that builds the address at a line binds (`self.base_url = "https://.."`:
// base_url), "" when the literal is bound to no name.
func (g *Graph) heldName(fs *fileSites, line int) string {
	for _, a := range fs.f.Assigns {
		if a.Line <= line && line <= a.EndLine && a.Name != "" {
			return a.Name
		}
	}
	return ""
}

// liveName says the name is used where code runs: a live sink takes it, or something derived from it (a local
// whose initializer reads it, followed to a fixpoint), or a file that imports this one spells it. An address
// whose every use is dead is dead; one that anything live may read is not.
func (g *Graph) liveName(file string, fs *fileSites, name string) bool {
	live := map[string]bool{}
	for id := range fs.liveUse {
		live[id] = true
	}
	for changed := true; changed; {
		changed = false
		for _, a := range fs.f.Assigns {
			if !live[a.Name] {
				continue
			}
			for _, id := range identTokens(a.Expr) {
				if !live[id] {
					live[id] = true
					changed = true
				}
			}
		}
	}
	if live[name] {
		return true
	}
	idx := g.resolver().Index
	if idx == nil {
		return false
	}
	for _, other := range idx.Files {
		if other == file || !g.importsFile(other, file) {
			continue
		}
		if src, ok := g.readSourceForConfig(other); ok && strings.Contains(src, name) {
			for _, id := range identTokens(src) {
				if id == name {
					return true
				}
			}
		}
	}
	return false
}

// importsFile says a file of the repository imports another one.
func (g *Graph) importsFile(from, to string) bool {
	idx := g.resolver().Index
	for _, im := range idx.ImportsOf(from) {
		for _, f := range idx.ResolveImport(from, im.Path) {
			if f == to {
				return true
			}
		}
	}
	return false
}
