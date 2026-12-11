package graph

import (
	"bytes"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Claim-anchored sites (spec W10 D1). A model endpoint claim in a file where the engine recognised no site is
// checked textually: the last literal segment of its path (minus the prefix the engine composes for the file) is
// written in the file, no request is sent there, and the entry points reach the holder of the line. The claim
// then stands as a site of its own, composed under the innermost holder that has a mount.

// claimAnchor finds the line a claim is anchored on; ok is false with the reason when there is none.
func (g *Graph) claimAnchor(fp string, f Fact, path string, c *ConfigHosts, comp *routeComposer) (line int, why string, ok bool) {
	cf := g.codeFile(fp)
	if cf == nil || !cf.Known() {
		return 0, "the file is no code the reader knows", false
	}
	segs := splitRoute(path)
	if c != nil {
		pre, post, _, _ := c.unitChain(fp, path, comp)
		segs = stripLead(segs, pre)
		segs = stripLead(segs, post)
	}
	var lits []string
	for _, s := range segs {
		if routeSeg(s) != ":" && !strings.ContainsAny(s, "*") {
			lits = append(lits, s)
		}
	}
	for _, s := range segs {
		if !cleanSegment(s) {
			return 0, "the path has a segment that is no path segment (" + s + ")", false
		}
	}
	var lines []int
	if len(segs) == 0 {
		// a root path: a line that registers by a verb word counts as the anchor: its first argument is a path or
		// empty, or the call takes a function
		for _, call := range cf.Calls {
			if call.Decl || g.lex().VerbOf(call.Name()) == "" || f.Line > 0 && lineDist(call.Line, f.Line) > 3 {
				continue
			}
			ok := false
			for i, a := range call.Args {
				v := strings.Trim(strings.TrimSpace(a.Text), "\"'`")
				if i == 0 && (v == "" || strings.HasPrefix(v, "/")) || literalFunction(a.Text) {
					ok = true
				}
			}
			if ok {
				lines = append(lines, call.Line)
			}
		}
	} else if len(lits) == 0 {
		// a path of parameters only: the anchor is a literal that writes the same shape, in a holder a verified mount names
		if l := g.paramOnlyAnchor(cf, f.Line, segs); l > 0 {
			lines = append(lines, l)
		} else {
			return 0, "the path has no literal segment to look for", false
		}
	} else {
		masked := cf.MaskedBytes()
		lit := []byte(lits[len(lits)-1])
		for from := 0; ; {
			i := bytes.Index(masked[from:], lit)
			if i < 0 {
				break
			}
			a := from + i
			b := a + len(lit)
			from = a + 1
			if a > 0 && anchorWordByte(masked[a-1]) || b < len(masked) && anchorWordByte(masked[b]) {
				continue
			}
			if g.anchorIndexOf(cf).written(cf, masked, a, b) {
				lines = append(lines, cf.LineOf(a))
			}
		}
	}
	best, bestD := 0, 1<<30
	sawClient, sawNoEvidence, sawFar := false, false, false
	for _, l := range lines {
		if g.siteFileClient(fp, l) && !callTakesFunction(cf, l) {
			sawClient = true
			continue // a request sent there names the route, it serves none
		}
		if !registrationEvidence(g, cf, l) {
			sawNoEvidence = true
			continue // nothing near the anchor registers a handler: a name, a page, a description
		}
		d := 0
		if f.Line > 0 {
			d = lineDist(l, f.Line)
			if d > 3 && !sameHolder(cf, l, f.Line) {
				sawFar = true
				continue // the claim names a line of another holder than the one that writes the anchor
			}
		}
		if d < bestD {
			best, bestD = l, d
		}
	}
	if best == 0 {
		switch {
		case sawFar:
			return 0, "the anchor is written in another function or value than the line the claim names", false
		case sawNoEvidence:
			return 0, "the anchor is written, but no verb word, handler or function-valued field registers anything there", false
		case sawClient || len(lines) > 0:
			return 0, "the only lines that name the route send a request", false
		}
		return 0, "no line of the file writes the last literal segment of the path", false
	}
	line = best
	// a claim that states no verb needs a verb word written near its anchor: a route the file serves names its verb
	if m := strings.ToUpper(strings.TrimSpace(f.Method)); m == "" || m == "ANY" || m == "ALL" {
		if !verbNear(g, cf, line) {
			return 0, "the claim states no verb and none is written near its anchor", false
		}
	}
	return line, "", true
}

// holderSpan is the line span of the innermost function or initialised value that holds a line; ok is false
// when only the file does.
func holderSpan(cf *lexis.File, line int) (lo, hi int, ok bool) {
	best := 1 << 30
	for i, s := range cf.Scopes {
		if i == 0 || s.Kind != lexis.ScopeFunc {
			continue
		}
		end := s.EndLine
		if end < s.Line {
			end = s.Line
		}
		if line >= s.Line && line <= end && end-s.Line < best {
			lo, hi, best, ok = s.Line, end, end-s.Line, true
		}
	}
	for _, a := range cf.Assigns {
		if a.Recv != "" || a.Expr == "" || a.Kind == "member" {
			continue
		}
		end := a.EndLine
		if end < a.Line {
			end = a.Line
		}
		if line >= a.Line && line <= end && end-a.Line < best {
			lo, hi, best, ok = a.Line, end, end-a.Line, true
		}
	}
	return
}

func sameHolder(cf *lexis.File, a, b int) bool {
	alo, ahi, aok := holderSpan(cf, a)
	blo, bhi, bok := holderSpan(cf, b)
	return aok == bok && alo == blo && ahi == bhi
}

// registrationEvidence says the holder of the anchor line registers something: near the anchor lies a call that
// takes a function or a block, a verb word written as a value (a string in a table) or as a function name, or a
// function written in place. A page table, a constants map, a description or a request wrapper has none of these.
func registrationEvidence(g *Graph, cf *lexis.File, line int) bool {
	return windowEvidence(g, cf, line) || flowEvidence(g, cf, line)
}

// flowEvidence says the value that holds the anchor flows into a registration: a call with the value's name in an
// argument takes a function, a block, or a handler beside a verb-named callee.
func flowEvidence(g *Graph, cf *lexis.File, line int) bool {
	name := ""
	best := 1 << 30
	for _, a := range cf.Assigns {
		if a.Recv != "" || a.Expr == "" || a.Kind == "member" || a.Scope != 0 && cf.Scopes[a.Scope].Kind != lexis.ScopeFile {
			continue
		}
		if end := maxI(a.EndLine, a.Line); line >= a.Line && line <= end && end-a.Line < best {
			name, best = a.Name, end-a.Line
		}
	}
	if name == "" {
		return false
	}
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9_$.])` + regexp.QuoteMeta(name) + `(?:$|[^A-Za-z0-9_$])`)
	lx := g.lex()
	for _, c := range cf.Calls {
		if c.Decl {
			continue
		}
		for i, a := range c.Args {
			if !re.MatchString(a.Text) {
				continue
			}
			if callHasFunction(c) {
				return true
			}
			if n := len(c.Args); n >= 2 && lx.VerbOf(c.Name()) != "" && i == 0 {
				last := c.Args[n-1]
				if last.Str < 0 && len(last.Pairs) == 0 && len(last.Items) == 0 && anchorPlainRefRe.MatchString(strings.TrimSpace(last.Text)) {
					return true
				}
			}
		}
	}
	return false
}

func windowEvidence(g *Graph, cf *lexis.File, line int) bool {
	lo, hi := line-8, line+8
	hlo, hhi, hok := holderSpan(cf, line)
	if hok {
		lo, hi = maxI(lo, hlo), minI(hi, hhi)
	}
	lx := g.lex()
	ix := g.anchorIndexOf(cf)
	directArg := map[int]bool{} // literal offsets that are an argument of a call with no function
	for _, c := range ix.callsIn(cf, lo, hi) {
		fn := callHasFunction(c)
		if fn {
			return true
		}
		for _, a := range c.Args {
			directArg[a.Off] = true
		}
		// a verb-named callee with a path and a handler: `hub.get(path, handler)`
		if n := len(c.Args); n >= 2 && lx.VerbOf(c.Name()) != "" && c.Line >= lo && c.Line <= hi {
			last := c.Args[n-1]
			if last.Str < 0 && len(last.Pairs) == 0 && len(last.Items) == 0 && anchorPlainRefRe.MatchString(strings.TrimSpace(last.Text)) {
				return true
			}
		}
	}
	for i, s := range cf.Scopes {
		if i == 0 || s.Kind != lexis.ScopeFunc || s.Line < lo || s.Line > hi {
			continue
		}
		if s.Name == "" || lx.VerbOf(strings.ToLower(s.Name)) != "" {
			if hok && s.Line == hlo && s.EndLine == hhi {
				continue // the holder itself
			}
			return true
		}
	}
	for k := sort.Search(len(ix.strs), func(k int) bool { return ix.strs[k].Line >= lo }); k < len(ix.strs) && ix.strs[k].Line <= hi; k++ {
		sl := ix.strs[k]
		if directArg[sl.Off] {
			continue
		}
		if lx.VerbOf(strings.ToLower(strings.TrimSpace(sl.Value()))) != "" {
			return true
		}
	}
	// a verb written as a bare word (`Method.GET`, `GET`): not a call (handled above), not a key that maps to a value
	masked := cf.MaskedBytes()
	for k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Line >= lo }); k < len(cf.Toks) && cf.Toks[k].Line <= hi; k++ {
		tk := cf.Toks[k]
		if tk.Kind != lexis.Ident || lx.VerbOf(strings.ToLower(tk.Text)) == "" {
			continue
		}
		i := tk.End
		for i < len(masked) && (masked[i] == ' ' || masked[i] == '\t') {
			i++
		}
		if i < len(masked) && (masked[i] == '(' || masked[i] == '=') {
			continue
		}
		if i < len(masked) && masked[i] == ':' && (i+1 >= len(masked) || masked[i+1] != ':') && !keyHoldsRoutes(cf, masked, i+1) {
			continue
		}
		return true
	}
	return false
}

func maxI(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// stripLead removes lead from the front of segs when segs begin with it.
func stripLead(segs, lead []string) []string {
	if len(lead) == 0 || len(segs) < len(lead) {
		return segs
	}
	for i := range lead {
		if routeSeg(segs[i]) != routeSeg(lead[i]) {
			return segs
		}
	}
	return segs[len(lead):]
}

// anchoredTargets composes a claim under the holder of its line: every way the holder is reached with the
// prefixes its mounts and the unit give. With no mount the claim's own path stands.
func (g *Graph) anchoredTargets(fp string, path string, line int, m *RouteModel, comp *routeComposer, c *ConfigHosts) (targets []string, sites [][]PrefixSite, addrs []EndpointAddr, unreached string) {
	own := []string{path}
	ownSites := [][]PrefixSite{nil}
	node, ok := m.HolderAt(fp, line)
	if !ok {
		return own, ownSites, nil, ""
	}
	nd := m.Nodes[node]
	chains := m.chains(node, comp, 0, map[int]bool{})
	mounted := false
	for _, ch := range chains {
		if ch.Mounted && !ch.Dead && ch.Unserved == 0 {
			mounted = true
		}
	}
	if !mounted {
		if nd.Sub || nd.Unreached {
			return nil, nil, nil, unreachedWhy(nd)
		}
		return own, ownSites, nil, ""
	}
	claim := splitRoute(path)
	targets, sites = nil, nil
	for _, ch := range chains {
		if !ch.Mounted || ch.Dead || ch.Unserved > 0 {
			continue
		}
		pre, post, usites, _, uopen := c.unitChainOpen(fp, path, comp)
		open := append([]openPiece{}, ch.Open...)
		for _, u := range uopen {
			if comp != nil && comp.row != nil {
				comp.row(fp, line, u.Code, "the unit prefix "+u.Text+" ("+u.File+openLine(u.Line)+") is not settled by the repository's values: the endpoint's front part is incomplete")
			}
			open = append(open, u)
		}
		prefix := append(append(append(append([]string{}, pre...), ch.Mount...), post...), ch.Own...)
		tail := stripLead(stripLead(claim, pre), post)
		var all, base, local []string
		chain := append(append([]string{}, ch.Mount...), ch.Own...)
		switch {
		case len(stripLead(claim, prefix)) < len(claim) || len(prefix) == 0:
			all = claim // the claim already carries the composed prefix
			base, local = prefix, stripLead(claim, prefix)
			if ch.Claim && len(chain) > 0 && len(stripLead(claim, chain)) < len(claim) {
				g.noteContained(fp, path, strings.Join(chain, "/"))
			}
		case ch.Claim && len(chain) > 0 && len(stripLead(tail, chain)) < len(tail):
			// the claim holds the whole chain of its holder and not the unit prefix: it keeps its path, the unit prefix goes in front
			all = append(append([]string{}, pre...), tail...)
			base, local = append(append([]string{}, pre...), chain...), stripLead(tail, chain)
			g.noteContained(fp, path, strings.Join(chain, "/"))
		default:
			all = append(append([]string{}, prefix...), tail...)
			base, local = prefix, tail
		}
		t := "/" + strings.Join(all, "/")
		dup := false
		for _, x := range targets {
			dup = dup || x == t
		}
		if dup {
			continue
		}
		targets = append(targets, t)
		sites = append(sites, append(append([]PrefixSite{}, usites...), ch.Sites...))
		addrs = append(addrs, newEndpointAddr(local, base, uniqueOpen(open)))
	}
	if len(targets) == 0 {
		return own, ownSites, nil, ""
	}
	return targets, sites, addrs, ""
}

// callTakesFunction says a call on the line takes a function value: a registration or a scope, not a request.
func callTakesFunction(cf *lexis.File, line int) bool {
	for _, c := range cf.Calls {
		if c.Line != line || c.Decl {
			continue
		}
		for _, a := range c.Args {
			if literalFunction(a.Text) {
				return true
			}
		}
		if c.Block >= 0 {
			return true
		}
	}
	return false
}

func callHasFunction(c lexis.Call) bool {
	for _, a := range c.Args {
		if literalFunction(a.Text) || a.Fn {
			return true
		}
	}
	return c.Block >= 0
}

// cleanSegment says a segment can be a path segment: a name, a parameter, a wildcard.
func cleanSegment(s string) bool {
	if routeSeg(s) == ":" || s == "*" || s == "**" {
		return true
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~', c == '*', c == '{', c == '}', c == ':', c == '@', c == '%', c == '+':
		default:
			return false
		}
	}
	return s != ""
}

// addressLiteral says the offset lies in a string literal that is an address: it starts with an interpolated
// part (a base), holds a scheme, or has a query after the offset.
func addressLiteral(cf *lexis.File, sl lexis.StrLit, off int) bool {
	if len(sl.Parts) > 0 && sl.Parts[0].IsExpr {
		return true
	}
	v := sl.Value()
	if strings.Contains(v, "://") {
		return true
	}
	return bytes.IndexByte(cf.Src[off:minI(len(cf.Src), sl.End)], (byte)(63)) >= 0
}

func minI(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// verbNear says a verb word is written within a few lines of the anchor: as a callee, a string or a key.
func verbNear(g *Graph, cf *lexis.File, line int) bool {
	lx := g.lex()
	for _, c := range cf.Calls {
		if !c.Decl && c.Line >= line-3 && c.Line <= line+3 && lx.VerbOf(c.Name()) != "" {
			return true
		}
	}
	for _, sl := range cf.Strs {
		if sl.Line >= line-3 && sl.Line <= line+3 && lx.VerbOf(strings.ToLower(sl.Value())) != "" {
			return true
		}
	}
	return false
}

// anchorWritten says the segment at [a, b) is written as a route piece: inside a string literal that is no address,
// as a key (`seg:`, `seg =>`) or as a symbol (`:seg`). A bare identifier is a variable, a function or a type: it
// says nothing about a path.
func (ix *anchorIndex) written(cf *lexis.File, masked []byte, a, b int) bool {
	if sl, ok := ix.strAt(a); ok {
		{
			// a path-shaped literal: no blank in it, and the segment is one of its slash-separated pieces
			v := sl.Value()
			if strings.ContainsAny(v, " \t\n") || addressLiteral(cf, sl, a) {
				return false
			}
			seg := string(masked[a:b])
			found := false
			for _, piece := range strings.Split(v, "/") {
				found = found || piece == seg
			}
			if !found {
				return false
			}
			if strings.Contains(v, "/") {
				return true
			}
			// a bare word names a route piece when it is an argument of a call (`r.seg("a", ..)`), not a key or a value of a literal
			// and only when that call takes a function or a block: a registration or a scope, not a lookup
			if ci, ok := ix.argCall[sl.Off]; ok {
				return callHasFunction(cf.Calls[ci])
			}
			return false
		}
	}
	i := b
	for i < len(masked) && (masked[i] == ' ' || masked[i] == '\t') {
		i++
	}
	// a key names a route piece when it holds a function or a list of rows; a word that maps to text is a label
	if i < len(masked) && masked[i] == ':' && (i+1 >= len(masked) || masked[i+1] != ':') {
		return keyHoldsRoutes(cf, masked, i+1)
	}
	if i+1 < len(masked) && masked[i] == '=' && masked[i+1] == '>' {
		return keyHoldsRoutes(cf, masked, i+2)
	}
	if a > 0 && masked[a-1] == ':' && (a < 2 || masked[a-2] != ':' && !isIdentByteG(masked[a-2]) && masked[a-2] != ')' && masked[a-2] != ']') {
		return true
	}
	return false
}

// keyHoldsRoutes says the value after a key (from offset i) is a list or a function.
func keyHoldsRoutes(cf *lexis.File, masked []byte, i int) bool {
	for i < len(masked) && (masked[i] == ' ' || masked[i] == '\t' || masked[i] == '\n' || masked[i] == '\r') {
		i++
	}
	if i >= len(masked) {
		return false
	}
	if masked[i] == '[' {
		return true
	}
	end := i
	for end < len(masked) && end-i < 200 && masked[end] != '\n' {
		end++
	}
	return isFuncValue(strings.TrimSpace(string(cf.Src[i:end])))
}

func isIdentByteG(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var anchorPlainRefRe = regexp.MustCompile(`^[$@\w.:>\-]+$`)

// literalFunction says an argument is a function written in place, not a plain name or member access.
func literalFunction(text string) bool {
	return isFuncValue(text) && !anchorPlainRefRe.MatchString(strings.TrimSpace(text))
}

// anchorWordByte says a byte continues a word of a route segment (a letter, a digit, an underscore, a hyphen).
func anchorWordByte(c byte) bool { return isIdentByteG(c) || c == '-' }

// anchorIndex is what the anchor search asks of a file again and again, read once: the string literals by offset and
// the calls by the offset of an argument.
type anchorIndex struct {
	strs    []lexis.StrLit // by offset
	argCall map[int]int    // offset of an argument -> index of a call that has it
	long    []int          // the calls that span many lines
	callsAt []int          // the calls by line (stable order of the file)
}

func (g *Graph) anchorIndexOf(cf *lexis.File) *anchorIndex {
	if g.anchorIdx == nil {
		g.anchorIdx = map[*lexis.File]*anchorIndex{}
	}
	if ix := g.anchorIdx[cf]; ix != nil {
		return ix
	}
	ix := &anchorIndex{strs: append([]lexis.StrLit{}, cf.Strs...), argCall: map[int]int{}}
	sort.Slice(ix.strs, func(i, j int) bool { return ix.strs[i].Off < ix.strs[j].Off })
	for i, c := range cf.Calls {
		if c.Decl {
			continue
		}
		for _, a := range c.Args {
			if _, ok := ix.argCall[a.Off]; !ok {
				ix.argCall[a.Off] = i
			}
		}
		if c.EndLine-c.Line > 16 {
			ix.long = append(ix.long, i)
		}
		ix.callsAt = append(ix.callsAt, i)
	}
	sort.SliceStable(ix.callsAt, func(a, b int) bool { return cf.Calls[ix.callsAt[a]].Line < cf.Calls[ix.callsAt[b]].Line })
	g.anchorIdx[cf] = ix
	return ix
}

// strAt finds the string literal that holds an offset.
func (ix *anchorIndex) strAt(off int) (lexis.StrLit, bool) {
	i := sort.Search(len(ix.strs), func(k int) bool { return ix.strs[k].Off > off }) - 1
	if i >= 0 && off >= ix.strs[i].Off && off < ix.strs[i].End {
		return ix.strs[i], true
	}
	return lexis.StrLit{}, false
}

// callsIn lists the calls that start in [lo, hi] or span it, in file order.
func (ix *anchorIndex) callsIn(cf *lexis.File, lo, hi int) []lexis.Call {
	var out []lexis.Call
	seen := map[int]bool{}
	start := sort.Search(len(ix.callsAt), func(k int) bool { return cf.Calls[ix.callsAt[k]].Line >= lo-16 })
	for k := start; k < len(ix.callsAt) && cf.Calls[ix.callsAt[k]].Line <= hi; k++ {
		if c := cf.Calls[ix.callsAt[k]]; c.EndLine >= lo {
			seen[ix.callsAt[k]] = true
			out = append(out, c)
		}
	}
	for _, i := range ix.long {
		if !seen[i] && cf.Calls[i].Line < lo && cf.Calls[i].EndLine >= lo {
			out = append(out, cf.Calls[i])
		}
	}
	return out
}

// mountedHolderAt says a line lies in a holder that a verified mount fact names (spec W11 B3): the mount stands
// for the registration evidence the file itself may not show.
func (g *Graph) mountedHolderAt(file string, line int) bool {
	c := g.domainConfig
	if c == nil || c.RouteModel == nil {
		return false
	}
	m := c.RouteModel
	node, ok := m.HolderAt(file, line)
	if !ok {
		return false
	}
	for _, mt := range m.Mounts {
		if mt.Claim && mt.To == node {
			return true
		}
	}
	return false
}

// paramOnlyAnchor finds, near a line, a string literal that writes the claim's shape (its segments, parameters in
// any spelling) inside a holder a verified mount names.
func (g *Graph) paramOnlyAnchor(cf *lexis.File, line int, segs []string) int {
	if line <= 0 || len(segs) == 0 || !g.mountedHolderAt(cf.Path, line) {
		return 0
	}
	want := strings.Join(routeSegsOf(segs), "/")
	for l := line - 2; l <= line+2; l++ {
		for _, sl := range cf.StrsOnLine(l) {
			if strings.Join(routeSegs(sl.Value()), "/") == want {
				return l
			}
		}
	}
	return 0
}

// noteContained says a claim that holds the whole chain of its holder keeps its path (spec W11 B3).
func (g *Graph) noteContained(file, path, chain string) {
	g.ledger.AddOnce(Disposition{File: file, Kind: "endpoint", Origin: OriginModel, Stage: StagePrecision, Outcome: OutcomeRewritten,
		Code: CodeJoinContained, Detail: path + " already holds the chain /" + chain + " of its holder"})
}
