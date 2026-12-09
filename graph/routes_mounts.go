package graph

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
)

// Mount facts (spec W11 B2, B3). The model says "this file attaches that router, route list or module under that
// path" (kind mount: target, to, key, line). The fact is a claim: the code must show the path text near its line,
// the line must be reached, the child must be a declaration the repository has, and a key must give the value the
// fact states. A verified fact becomes a mount of the route model (a Claim mount, counted as a real one), a
// unit-wide prefix, or a region over a block; an unverified fact changes nothing. One ledger row per fact.
//
// Nothing here names a language or a framework: a block is a call with a trailing block or a function argument, a
// separator of a qualified name is the family's ref_separators, a path piece is a string literal of the lines that
// enclose the fact's line.

type mountFact struct {
	file string
	f    Fact
}

func (mf mountFact) id() string {
	return mf.file + "\x00" + itoa(mf.f.Line) + "\x00" + mf.f.Target + "\x00" + mf.f.To + "\x00" + mf.f.Key
}

func (mf mountFact) detail(why string) string {
	d := "target " + mf.f.Target
	if mf.f.To != "" {
		d += " to " + mf.f.To
	}
	if mf.f.Key != "" {
		d += " key " + mf.f.Key
	}
	if why != "" {
		d += ": " + why
	}
	return d
}

// childDecl is a declaration a mount fact names: a function, a type or a value, by its line span.
type childDecl struct {
	file   string
	lo, hi int
	kind   string // func | type | value
	name   string
	node   int // the node of the route model that stands for it, -1 when none
}

// verifiedMount is a fact the code showed, waiting for its composition.
type verifiedMount struct {
	mountFact
	segs    []string
	trimmed bool
	child   *childDecl // nil: a prefix of the unit or of a region
	key     bool
	region  *[2]int // block span when the line opens a block or a bracket
	holder  int     // the node of the line, -1 for the file scope
	site    PrefixSite
	unit    string
}

// applyMountFacts verifies the mount facts of the domain and applies the verified ones to the route model. It runs
// once per fact (the model is read by several resolves), before the claims are judged.
func (g *Graph) applyMountFacts(files []fileFacts, domainKey string) {
	var facts []mountFact
	inResolve := map[string]bool{}
	for i := range files {
		inResolve[files[i].filePath] = true
		for _, f := range files[i].facts {
			if f.Kind == "mount" {
				facts = append(facts, mountFact{files[i].filePath, f})
			}
		}
	}
	facts = append(facts, g.storedMountFacts(domainKey, inResolve)...)
	if len(facts) == 0 {
		return
	}
	sort.SliceStable(facts, func(i, j int) bool {
		a, b := facts[i], facts[j]
		switch {
		case a.file != b.file:
			return a.file < b.file
		case a.f.Line != b.f.Line:
			return a.f.Line < b.f.Line
		case a.f.Target != b.f.Target:
			return a.f.Target < b.f.Target
		case a.f.To != b.f.To:
			return a.f.To < b.f.To
		}
		return a.f.Key < b.f.Key
	})
	c := g.domainConfig
	var fresh *RouteModel
	row := func(mf mountFact, outcome, code, why string) {
		g.ledger.AddOnce(Disposition{File: mf.file, Line: mf.f.Line, Kind: "mount", Origin: originOf(mf.f), Stage: StagePrecision,
			Raw: rawFact(mf.f), Outcome: outcome, Code: code, Detail: mf.detail(why)})
	}
	if c != nil && c.RouteModel == nil && g.resolveRole != store.DepsExtractionRole {
		// the repository has no site and no mount in the code: the facts are verified against an empty model, which the
		// resolve keeps only when a fact adds something to it
		fresh = &RouteModel{UnitDirs: c.UnitDirs, Reach: c.RouteReach}
	}
	if c == nil || c.RouteModel == nil && fresh == nil || g.resolveRole == store.DepsExtractionRole {
		if g.resolveRole != store.DepsExtractionRole {
			for _, mf := range facts {
				row(mf, OutcomeDropped, CodeMountUnverified, "path: the repository has no route model")
			}
		}
		return
	}
	m := c.RouteModel
	if m == nil {
		m = fresh
	}
	if c.mountDone == nil {
		c.mountDone = map[string]bool{}
	}
	var todo []mountFact
	for _, mf := range facts {
		if !c.mountDone[mf.id()] {
			c.mountDone[mf.id()] = true
			todo = append(todo, mf)
		}
	}
	if len(todo) == 0 {
		return
	}
	m.index()
	mv := &mountVerifier{g: g, c: c, m: m, files: files, row: row,
		comp: &routeComposer{res: g.resolver(), notes: func(string, string) {}}}
	var ok []verifiedMount
	for _, mf := range todo {
		if v, good := mv.verify(mf); good {
			ok = append(ok, v)
		}
	}
	mv.apply(ok)
	m.in = nil // the mounts changed: the index is read again
	m.index()
	if c.RouteModel == nil && (len(m.Mounts) > 0 || len(m.Nodes) > 0) {
		c.RouteModel = m
	}
}

type mountVerifier struct {
	g     *Graph
	c     *ConfigHosts
	m     *RouteModel
	files []fileFacts
	row   func(mf mountFact, outcome, code, why string)
	comp  *routeComposer
	// words caches the whole-word pattern of a name; appRecv the objects a unit registers its routes on; siteAt the
	// lines the engine reads as route registrations
	words   map[string]*regexp.Regexp
	appRecv map[string]map[string]bool
	siteAt  map[string]bool
}

// wordRe is the pattern of a name written as a whole word (compiled once per name).
func (mv *mountVerifier) wordRe(name string) *regexp.Regexp {
	if re, ok := mv.words[name]; ok {
		return re
	}
	if mv.words == nil {
		mv.words = map[string]*regexp.Regexp{}
	}
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])` + regexp.QuoteMeta(name) + `(?:$|[^A-Za-z0-9_$])`)
	mv.words[name] = re
	return re
}

// verify checks one fact; it writes the row of a dropped one and returns the verified rest.
func (mv *mountVerifier) verify(mf mountFact) (verifiedMount, bool) {
	g, c, m := mv.g, mv.c, mv.m
	f := mf.f
	drop := func(code, why string) (verifiedMount, bool) {
		mv.row(mf, OutcomeDropped, code, why)
		return verifiedMount{}, false
	}
	// V5: the file class
	switch {
	case isNonRouteSiteFile(mf.file):
		return drop(CodeMountFileClass, "a test, fixture or mock file")
	case g.documentFile(mf.file, m):
		return drop(CodeMountFileClass, "a document")
	}
	for _, d := range c.DeclaredCalls {
		if d.File == mf.file {
			return drop(CodeMountFileClass, "a declarative "+d.Style+" client interface")
		}
	}
	for _, sp := range c.ClientSpecs {
		if sp.File == mf.file {
			return drop(CodeMountFileClass, "an API description a client generator reads")
		}
	}
	cf := g.codeFile(mf.file)
	if cf == nil || !cf.Known() || f.Line <= 0 || cf.LineStartOffset(f.Line) < 0 {
		return drop(CodeMountUnverified, "path: the file or the line is not code the reader knows")
	}
	unit := m.UnitOf(mf.file)
	v := verifiedMount{mountFact: mf, unit: unit, holder: -1,
		site: PrefixSite{File: mf.file, Line: f.Line, Text: cf.LineText(f.Line)}}
	if node, ok := m.HolderAt(mf.file, f.Line); ok {
		v.holder = node
	}
	// V4: a key
	if f.Key != "" {
		return mv.verifyKey(mf, cf, v)
	}
	target := normalizeMountTarget(f.Target)
	if target == "" {
		return drop(CodeMountUnverified, "path: the fact states no path")
	}
	// V1: the path text: the child's name may be written more than once on the lines (two lists of one statement);
	// the occurrence that shows the most of the path stands for the fact
	segs := routeSegs(target)
	raw := splitRoute(target)
	start, found := len(segs), false
	for _, anchor := range mv.anchorOffsets(cf, f) {
		shown := mv.shownText(cf, f, anchor)
		st, gap := len(segs), false
		for i := len(segs) - 1; i >= 0; i-- {
			if !shown.has(segs[i]) {
				break
			}
			st = i
		}
		for i := 0; i < st; i++ {
			if shown.has(segs[i]) {
				gap = true
			}
		}
		if st < len(segs) && !gap && (!found || st < start) {
			start, found = st, true
		}
	}
	if !found {
		return drop(CodeMountUnverified, "path: the code shows no such path next to line "+itoa(f.Line))
	}
	// V2: reach
	if reached, why := c.RouteReach.At(mf.file, f.Line); !reached {
		return drop(CodeMountUnreached, why)
	}
	v.segs = raw[start:]
	if start > 0 {
		if mv.frontIsComposed(mf.file, v.holder, target, raw[:start]) {
			// the engine composes the front part itself
		} else {
			v.trimmed = true
		}
	}
	// V3: the child
	if f.To != "" {
		if !mv.writtenInStatement(cf, f) {
			return drop(CodeMountUnverified, "child: "+f.To+" is not written in the statement")
		}
		d, code, why := mv.resolveChild(mf.file, cf, f.To)
		if code != "" {
			return drop(code, why)
		}
		if mv.emptyChild(d) {
			return drop(CodeMountUnverified, "empty child: "+d.name+" holds no route, no claim and no mount")
		}
		v.child = &d
		return v, true
	}
	// no child: a block or bracket makes a region, else the prefix is the unit's
	if lo, hi, ok := mv.blockSpan(cf, f.Line); ok {
		v.region = &[2]int{lo, hi}
		return v, true
	}
	// a service prefix is a configuration of the app: the line must show it flowing into the object the unit registers its routes on
	if !mv.configuresApp(mf.file, cf, f.Line, v.unit) {
		return drop(CodePrefixUnverified, "the line is no configuration of the object the unit registers its routes on")
	}
	return v, true
}

func normalizeMountTarget(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return ""
	}
	if !strings.HasPrefix(t, "/") {
		t = "/" + t
	}
	return t
}

// ---- V1: the text near the fact

type shownPaths struct{ lits map[string]bool }

func (s *shownPaths) add(text string) {
	if text == "" || strings.ContainsAny(text, " \t\r\n") || strings.Contains(text, "://") {
		return
	}
	if s.lits == nil {
		s.lits = map[string]bool{}
	}
	for _, p := range strings.Split(text, "/") {
		if p != "" {
			s.lits[routeSeg(p)] = true
		}
	}
}

func (s *shownPaths) has(seg string) bool { return s.lits[routeSeg(seg)] }

// anchorOffsets are the offsets the enclosing text is read from: the places the child's name is written in the
// statement that holds the fact's line, the ones nearest to that line first (a table has one row per fact: a row
// cited by another row's fact shows nothing for it), else the end of the call at the line.
func (mv *mountVerifier) anchorOffsets(cf *lexis.File, f Fact) []int {
	so, eo := mv.statementSpan(cf, f.Line)
	lo, hi := cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	masked := cf.MaskedBytes()
	if f.To != "" {
		re := mv.wordRe(refLast(mv.g, cf, f.To))
		last := refLast(mv.g, cf, f.To)
		on := func(line int) []int {
			a, b := cf.LineStartOffset(line), cf.LineEnd(line)
			if a < 0 {
				return nil
			}
			if b > len(masked) {
				b = len(masked)
			}
			var out []int
			for _, loc := range re.FindAllIndex(masked[a:b], -1) {
				off := a + loc[0]
				if masked[off] != last[0] {
					off++
				}
				out = append(out, off)
			}
			return out
		}
		for d := 0; d <= maxI(f.Line-lo, hi-f.Line); d++ {
			var out []int
			if f.Line-d >= lo {
				out = append(out, on(f.Line-d)...)
			}
			if d > 0 && f.Line+d <= hi {
				out = append(out, on(f.Line+d)...)
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	// a literal mount: the inside of the call that opens at the line
	if c, ok := mv.callAt(cf, f.Line); ok {
		return []int{maxI(c.Off, c.End-1)}
	}
	end := cf.LineEnd(f.Line)
	if end > len(masked) {
		end = len(masked)
	}
	return []int{end}
}

// callAt finds the call that starts at a line and spans the most.
func (mv *mountVerifier) callAt(cf *lexis.File, line int) (lexis.Call, bool) {
	var best lexis.Call
	found := false
	for _, c := range cf.Calls {
		if c.Decl || c.Line != line {
			continue
		}
		if !found || c.End > best.End {
			best, found = c, true
		}
	}
	return best, found
}

// statementSpan is the byte span of the statement that holds a line: the outermost call that spans it inside the same
// holder, with the calls chained on it; with no such call the assignment that spans it; else the line.
func (mv *mountVerifier) statementSpan(cf *lexis.File, line int) (int, int) {
	hlo, hhi, hok := holderSpan(cf, line)
	so, eo, best, bi := 0, 0, -1, -1
	for i, c := range cf.Calls {
		if c.Decl || c.Line > line || c.EndLine < line {
			continue
		}
		if hok && (c.Line < hlo || c.EndLine > hhi) {
			continue
		}
		if c.End-c.Off > best {
			so, eo, best, bi = c.Off, c.End, c.End-c.Off, i
		}
	}
	if bi >= 0 {
		in := map[int]bool{bi: true}
		for changed := true; changed; {
			changed = false
			for i, c := range cf.Calls {
				if !in[i] && !c.Decl && c.Chained && in[c.Recv] {
					in[i], changed = true, true
					eo = maxI(eo, c.End)
				}
			}
		}
		return so, eo
	}
	for _, a := range cf.Assigns {
		if a.Recv != "" || a.Expr == "" || a.Line > line || maxI(a.EndLine, a.Line) < line {
			continue
		}
		if n := len(a.Expr); n > best {
			so, eo, best = a.ExprOff, a.ExprOff+n, n
		}
	}
	if best >= 0 {
		return so, eo
	}
	return cf.LineStartOffset(line), cf.LineEnd(line)
}

// shownText gathers the path text that stands for the fact, and nothing else: the string literals that sit directly in
// a bracket pair that encloses the anchor inside the fact's own statement, the literal arguments of the calls whose
// block or arguments enclose the statement (`group("/v1") { .. }`), and the values the path evaluator gives to names
// written in those pairs. A string of another statement of the same function, or of a condition around the
// statement, is no part of the fact's path.
func (mv *mountVerifier) shownText(cf *lexis.File, f Fact, anchor int) *shownPaths {
	s := &shownPaths{}
	so, _ := mv.statementSpan(cf, f.Line)
	hlo, _, hok := holderSpan(cf, f.Line)
	in := map[int]bool{} // the pairs that count, by index
	from := anchor
	for i := cf.InnermostPair(anchor); i >= 0; i = cf.ParentPair(i) {
		p := cf.Pair(i)
		if p.Open < so || hok && cf.LineOf(p.Open) < hlo {
			continue
		}
		in[i] = true
		from = minI(from, p.Open)
	}
	var idents []lexis.Tok
	if len(in) > 0 {
		k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= from })
		for ; k < len(cf.Toks) && cf.Toks[k].Off < anchor; k++ {
			t := cf.Toks[k]
			switch t.Kind {
			case lexis.Str:
				if in[cf.InnermostPair(t.Off)] {
					s.add(cf.Strs[t.Str].Value())
				}
			case lexis.Ident:
				if in[cf.InnermostPair(t.Off)] && !mv.followedByCall(cf, t) {
					idents = append(idents, t)
				}
			}
		}
	}
	// the calls that hold the statement in a block or an argument: their own literal arguments are path text
	for _, c := range cf.Calls {
		if c.Decl || c.Off >= so || hok && c.Line < hlo {
			continue
		}
		enc := c.Off <= anchor && anchor < c.End
		if !enc && c.Block >= 0 && c.Block < len(cf.Scopes) && c.Line < f.Line {
			sc := cf.Scopes[c.Block]
			enc = sc.Line <= f.Line && f.Line <= maxI(sc.EndLine, sc.Line)
		}
		if !enc {
			continue
		}
		for _, a := range c.Args {
			if a.Str >= 0 && a.Str < len(cf.Strs) && a.Off < anchor {
				s.add(cf.Strs[a.Str].Value())
			}
		}
	}
	// names the evaluator resolves to a path
	res := mv.g.resolver()
	seen := map[string]bool{}
	for _, t := range idents {
		if seen[t.Text] {
			continue
		}
		seen[t.Text] = true
		val := res.Resolve(cf.Path, t.Text, t.Line)
		if !val.Known() {
			continue
		}
		lit := true
		for _, p := range val.Parts {
			lit = lit && p.Kind == PartLit
		}
		if lit {
			s.add(val.Canonical())
		}
	}
	return s
}

// followedByCall says a name is called or selected from (`f(`, `a.b`, `a::b`): it is not a value standing alone.
func (mv *mountVerifier) followedByCall(cf *lexis.File, t lexis.Tok) bool {
	masked := cf.MaskedBytes()
	i := t.End
	for i < len(masked) && (masked[i] == ' ' || masked[i] == '\t') {
		i++
	}
	if i >= len(masked) {
		return false
	}
	if masked[i] == '(' || masked[i] == '.' {
		return true
	}
	if syn, ok := mv.g.lex().Syntax(cf.Family); ok {
		for _, sep := range syn.RefSeparators {
			if sep != "" && strings.HasPrefix(string(masked[i:]), sep) {
				return true
			}
		}
	}
	return false
}

// frontIsComposed says the unshown front part is what the engine composes itself: the holder's chain or the unit's prefix.
func (mv *mountVerifier) frontIsComposed(file string, holder int, target string, front []string) bool {
	want := strings.Join(routeSegsOf(front), "/")
	var cands []string
	pre, post, _, _ := mv.c.unitChain(file, target)
	cands = append(cands, strings.Join(routeSegsOf(pre), "/"), strings.Join(routeSegsOf(post), "/"),
		strings.Join(routeSegsOf(append(append([]string{}, pre...), post...)), "/"))
	if holder >= 0 {
		for _, ch := range mv.m.chains(holder, mv.comp, 0, map[int]bool{}) {
			chain := append(append([]string{}, ch.Mount...), ch.Own...)
			cands = append(cands, strings.Join(routeSegsOf(chain), "/"),
				strings.Join(routeSegsOf(append(append([]string{}, pre...), chain...)), "/"),
				strings.Join(routeSegsOf(append(append(append([]string{}, pre...), ch.Mount...), append(post, ch.Own...)...)), "/"))
		}
	}
	for _, c := range cands {
		if c != "" && c == want {
			return true
		}
	}
	return false
}

func routeSegsOf(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = routeSeg(s)
	}
	return out
}

// blockSpan: the line opens a block (a trailing block or a function argument) or a multi-line bracket.
func (mv *mountVerifier) blockSpan(cf *lexis.File, line int) (int, int, bool) {
	c, ok := mv.callAt(cf, line)
	if !ok {
		return 0, 0, false
	}
	if c.Block >= 0 && c.Block < len(cf.Scopes) {
		sc := cf.Scopes[c.Block]
		return line, maxI(sc.EndLine, line), true
	}
	for _, a := range c.Args {
		if a.Fn || literalFunction(a.Text) {
			hi := cf.LineOf(maxI(a.BodyEnd-1, a.Off))
			return line, maxI(hi, line), true
		}
	}
	if c.EndLine > c.Line {
		return line, c.EndLine, true
	}
	return 0, 0, false
}

// ---- V3: the child

// refParts splits a written reference by the separators of the file's family.
func refParts(g *Graph, cf *lexis.File, text string) []string {
	seps := []string{"/", "\\"}
	if syn, ok := g.lex().Syntax(cf.Family); ok {
		seps = append(seps, syn.RefSeparators...)
	}
	for _, s := range seps {
		text = strings.ReplaceAll(text, s, "\x00")
	}
	var out []string
	for _, p := range strings.Split(text, "\x00") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func refLast(g *Graph, cf *lexis.File, text string) string {
	ps := refParts(g, cf, text)
	if len(ps) == 0 {
		return text
	}
	return ps[len(ps)-1]
}

// writtenInStatement says the child's last name, and its qualifier when it has one, are written in the statement.
func (mv *mountVerifier) writtenInStatement(cf *lexis.File, f Fact) bool {
	parts := refParts(mv.g, cf, f.To)
	if len(parts) == 0 {
		return false
	}
	so, eo := mv.statementSpan(cf, f.Line)
	masked := cf.MaskedBytes()
	if so < 0 || so > len(masked) {
		return false
	}
	if eo > len(masked) {
		eo = len(masked)
	}
	text := masked[so:eo]
	word := func(w string) bool { return mv.wordRe(w).Match(text) }
	if !word(parts[len(parts)-1]) {
		return false
	}
	return len(parts) == 1 || word(parts[len(parts)-2]) || word(parts[0])
}

// declsIn lists the declarations of a name in a file: functions and types by scope, values by assignment.
func declsIn(file string, cf *lexis.File, name string) []childDecl {
	var out []childDecl
	for i, s := range cf.Scopes {
		if i == 0 || s.Name != name {
			continue
		}
		switch s.Kind {
		case lexis.ScopeFunc:
			out = append(out, childDecl{file: file, lo: s.Line, hi: maxI(s.EndLine, s.Line), kind: "func", name: name, node: -1})
		case lexis.ScopeType, lexis.ScopeObject:
			out = append(out, childDecl{file: file, lo: s.Line, hi: maxI(s.EndLine, s.Line), kind: "type", name: name, node: -1})
		}
	}
	for _, a := range cf.Assigns {
		if a.Name == name && a.Recv == "" && a.Kind != "member" && (a.Scope == 0 || a.Scope < len(cf.Scopes) && cf.Scopes[a.Scope].Kind == lexis.ScopeFile) {
			out = append(out, childDecl{file: file, lo: a.Line, hi: maxI(a.EndLine, a.Line), kind: "value", name: name, node: -1})
		}
	}
	return out
}

// resolveChild finds the declaration a mount fact names; code is a ledger code when it finds none or several.
func (mv *mountVerifier) resolveChild(file string, cf *lexis.File, to string) (childDecl, string, string) {
	g, c := mv.g, mv.c
	parts := refParts(g, cf, to)
	if len(parts) == 0 {
		return childDecl{}, CodeMountUnverified, "child: no name"
	}
	last := parts[len(parts)-1]
	one := func(ds []childDecl, ambigCode string) (childDecl, string, string) {
		switch len(ds) {
		case 0:
			return childDecl{}, CodeMountUnverified, "child: " + to + " resolves to no declaration"
		case 1:
			return mv.attach(ds[0]), "", ""
		}
		return childDecl{}, ambigCode, "child: " + to + " is declared in " + itoa(len(ds)) + " places"
	}
	loadDecls := func(fs []string, name string) []childDecl {
		var ds []childDecl
		seen := map[string]bool{}
		for _, f := range fs {
			if seen[f] {
				continue
			}
			seen[f] = true
			if f2 := g.codeFile(f); f2 != nil {
				ds = append(ds, declsIn(f, f2, name)...)
			}
		}
		return ds
	}
	bound := func(local string) (files []string, exported string, ok bool) {
		for _, im := range cf.Imports {
			hit := false
			for _, b := range im.Bound {
				hit = hit || b == local
			}
			if !hit {
				continue
			}
			exported = local
			if e, alias := im.As[local]; alias {
				exported = e
			}
			if c.Code != nil {
				files = append(files, c.Code.ResolveImport(file, im.Path)...)
			}
			named := false
			for _, n := range im.Names {
				named = named || n == local || n == exported
			}
			return files, exported, true
		}
		return nil, "", false
	}
	if len(parts) == 1 {
		if ds := declsIn(file, cf, last); len(ds) > 0 {
			return one(ds, CodeMountChildAmbig)
		}
		if fs, exp, ok := bound(last); ok {
			return one(loadDecls(fs, exp), CodeMountChildAmbig)
		}
		// a bare name: the one declaration of the unit
		unit := mv.m.UnitOf(file)
		var inUnit, anywhere []childDecl
		if c.Code != nil {
			for _, f := range candidateFiles(c.Code, last) {
				for _, d := range loadDecls([]string{f}, last) {
					anywhere = append(anywhere, d)
					if mv.m.UnitOf(f) == unit {
						inUnit = append(inUnit, d)
					}
				}
			}
		}
		if len(inUnit) > 0 {
			return one(inUnit, CodeMountChildAmbig)
		}
		if len(anywhere) > 1 {
			return childDecl{}, CodeMountChildAmbig, "child: " + to + " is declared in several units"
		}
		return childDecl{}, CodeMountUnverified, "child: " + to + " resolves to no declaration of the unit"
	}
	qual := parts[len(parts)-2]
	if fs, _, ok := bound(parts[0]); ok {
		return one(loadDecls(fs, last), CodeMountChildAmbig)
	}
	if fs, _, ok := bound(qual); ok {
		return one(loadDecls(fs, last), CodeMountChildAmbig)
	}
	// a type or module of the repository named by the qualifier
	if ds := declsIn(file, cf, qual); len(ds) > 0 {
		if ms := declsIn(file, cf, last); len(ms) > 0 {
			return one(ms, CodeMountChildAmbig)
		}
		return childDecl{}, CodeMountUnverified, "child: " + qual + " is a name of this file with no member " + last
	}
	for _, a := range cf.Assigns {
		if a.Name == qual && a.Recv == "" {
			return childDecl{}, CodeMountUnverified, "child: " + qual + " is a local value, not a module or a type"
		}
	}
	// only the unit of the fact is searched: a file of another unit that happens to be named alike is not the child
	unit := mv.m.UnitOf(file)
	var fs []string
	if c.Code != nil {
		for _, f := range c.Code.TypeFiles[qual] {
			if mv.m.UnitOf(f) == unit {
				fs = append(fs, f)
			}
		}
		for _, f := range c.Code.Files {
			if moduleStem(g.lex(), f) == qual && mv.m.UnitOf(f) == unit {
				fs = append(fs, f)
			}
		}
	}
	return one(loadDecls(fs, last), CodeMountChildAmbig)
}

// moduleStem is the name a file stands for as a module: its base without extension, or its directory for an index file.
func moduleStem(lx *lexicon.Lexicon, file string) string {
	base := file[strings.LastIndex(file, "/")+1:]
	stem := base
	if i := strings.Index(base, "."); i > 0 {
		stem = base[:i]
	}
	if lexicon.HasWord(lx.Concepts.ModuleIndexStems, stem) {
		dir := file[:strings.LastIndex(file, "/")+1]
		dir = strings.TrimSuffix(dir, "/")
		return dir[strings.LastIndex(dir, "/")+1:]
	}
	return stem
}

// candidateFiles lists the files that may declare a name, from the code index.
func candidateFiles(ix *CodeIndex, name string) []string {
	set := map[string]bool{}
	for _, d := range ix.DefsNamed(name) {
		set[d.File] = true
	}
	for _, fn := range ix.FuncsNamed(name) {
		set[fn.File] = true
	}
	for _, f := range ix.TypeFiles[name] {
		set[f] = true
	}
	var out []string
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// attach finds the node of the route model that stands for a declaration.
func (mv *mountVerifier) attach(d childDecl) childDecl {
	for _, h := range mv.m.Holders[d.file] {
		if h.Lo == d.lo && h.Hi == d.hi {
			d.node = h.Node
			return d
		}
	}
	return d
}

// emptyChild says the engine reads no route in the child: no site in it, and no mount of the code from it to a scope
// that holds one. The model's own claims are no evidence: a claim and a mount fact would vouch for each other.
func (mv *mountVerifier) emptyChild(d childDecl) bool {
	for _, s := range mv.m.Sites {
		if !s.Client && s.File == d.file && s.Line >= d.lo && s.Line <= d.hi {
			return false
		}
	}
	if d.node >= 0 && mv.holdsRoutes(d.node, 0, map[int]bool{}) {
		return false
	}
	for _, mt := range mv.m.Mounts {
		if !mt.Claim && mt.Site.File == d.file && mt.Site.Line >= d.lo && mt.Site.Line <= d.hi && mv.holdsRoutes(mt.To, 0, map[int]bool{}) {
			return false
		}
	}
	return true
}

// holdsRoutes: the scope has a site of its own, or the code mounts a scope that has.
func (mv *mountVerifier) holdsRoutes(node, depth int, seen map[int]bool) bool {
	if node < 0 || depth > 8 || seen[node] {
		return false
	}
	seen[node] = true
	for _, s := range mv.m.Sites {
		if !s.Client && s.Node == node {
			return true
		}
	}
	for _, mt := range mv.m.Mounts {
		if !mt.Claim && !mt.Inner && mt.From == node && mv.holdsRoutes(mt.To, depth+1, seen) {
			return true
		}
	}
	return false
}

// ---- V4: a key

func (mv *mountVerifier) verifyKey(mf mountFact, cf *lexis.File, v verifiedMount) (verifiedMount, bool) {
	g, c := mv.g, mv.c
	f := mf.f
	drop := func(code, why string) (verifiedMount, bool) {
		mv.row(mf, OutcomeDropped, code, why)
		return verifiedMount{}, false
	}
	if reached, why := c.RouteReach.At(mf.file, f.Line); !reached {
		return drop(CodeMountUnreached, why)
	}
	// the read: the assignment that spans the line and holds the key
	var as *lexis.Assign
	for i := range cf.Assigns {
		a := &cf.Assigns[i]
		if a.Line <= f.Line && f.Line <= maxI(a.EndLine, a.Line) && strings.Contains(a.Expr, f.Key) {
			if as == nil || a.EndLine-a.Line < as.EndLine-as.Line {
				as = a
			}
		}
	}
	expr := ""
	if as != nil {
		expr = as.Expr
	}
	if expr == "" {
		for _, c := range cf.Calls {
			if !c.Decl && c.Line <= f.Line && f.Line <= c.EndLine && strings.Contains(string(cf.Src[c.Off:c.End]), f.Key) {
				expr = string(cf.Src[c.Off:c.End])
			}
		}
	}
	if expr == "" {
		return drop(CodePrefixUnverified, "the key "+f.Key+" is read nowhere on line "+itoa(f.Line))
	}
	val := g.resolver().Resolve(mf.file, expr, f.Line)
	vals := map[string]bool{}
	read := false
	for _, p := range val.Parts {
		if (p.Kind == PartEnv || p.Kind == PartKey) && p.Text == f.Key {
			read = true
			if p.Default != "" {
				vals[normalizeMountTarget(p.Default)] = true
			}
		}
	}
	if !read {
		return drop(CodePrefixUnverified, "the key "+f.Key+" is not read by the code at line "+itoa(f.Line))
	}
	for _, x := range c.EnvValuesOf(mf.file, f.Key) {
		vals[normalizeMountTarget(x)] = true
	}
	for _, x := range c.DeployEnvValuesOf(v.unit, mv.m.UnitDirs, f.Key) {
		vals[normalizeMountTarget(x)] = true
	}
	if len(vals) == 0 {
		return drop(CodePrefixUnverified, "no value: the key has no default and no environment file gives it one")
	}
	if len(vals) > 1 {
		return drop(CodePrefixEnvAmbig, f.Key+" has several different values; no prefix applied")
	}
	var code string
	for x := range vals {
		code = x
	}
	if code != normalizeMountTarget(f.Target) {
		return drop(CodePrefixUnverified, "code says "+code)
	}
	// the value must flow into the object the unit registers its routes on: a key read for a client's base or a log
	// scope is no service prefix, whatever else is written about the name
	if as != nil {
		if mv.appReceivers(v.unit)[as.Name] || mv.appReceivers(v.unit)[as.Root] {
			// the read is the assignment to the object itself
		} else if !mv.flowsIntoApp(mf.file, as, v.unit, 0) {
			return drop(CodePrefixUnverified, "unused: "+as.Name+" reaches no prefix of the object the unit registers its routes on")
		}
	} else if !mv.callHoldsPrefix(mf.file, cf, f.Line, f.Key, v.unit) {
		return drop(CodePrefixUnverified, "unused: the call that reads "+f.Key+" is no configuration of the object the unit registers its routes on")
	}
	v.segs = splitRoute(code)
	v.key = true
	return v, true
}

// ---- positive evidence for a prefix of the unit: the value flows into the object the unit registers its routes on

// appReceivers are the names the route registrations of a unit are called on (`app.get(..)`: app), also at the head
// of a chain. The engine's own sites say it: a name is the app of the unit when a site of the unit is a call on it.
func (mv *mountVerifier) appReceivers(unit string) map[string]bool {
	if r, ok := mv.appRecv[unit]; ok {
		return r
	}
	if mv.appRecv == nil {
		mv.appRecv = map[string]map[string]bool{}
	}
	out := map[string]bool{}
	mv.appRecv[unit] = out
	for _, s := range mv.m.Sites {
		if mv.m.UnitOf(s.File) != unit {
			continue
		}
		cf := mv.g.codeFile(s.File)
		if cf == nil || !cf.Known() {
			continue
		}
		for _, c := range cf.Calls {
			if !c.Decl && c.Line == s.Line {
				if r := rootRecv(cf, c); r != "" {
					out[r] = true
				}
			}
		}
	}
	return out
}

// rootRecv is the first name of the receiver of a call, through the calls chained on it.
func rootRecv(cf *lexis.File, c lexis.Call) string {
	for d := 0; c.Chained && c.Recv >= 0 && c.Recv < len(cf.Calls) && d < 32; d++ {
		c = cf.Calls[c.Recv]
	}
	if len(c.Callee) >= 2 {
		return c.Callee[0]
	}
	return ""
}

// siteLine says the engine reads a route registration on the line.
func (mv *mountVerifier) siteLine(file string, line int) bool {
	if mv.siteAt == nil {
		mv.siteAt = map[string]bool{}
		for _, s := range mv.m.Sites {
			mv.siteAt[s.File+"\x00"+itoa(s.Line)] = true
		}
	}
	return mv.siteAt[file+"\x00"+itoa(line)]
}

// prefixCall says a call configures the app of the unit: made on the object the unit registers routes on (and not a
// registration itself), or a call the lexicon names as a unit prefix setter.
func (mv *mountVerifier) prefixCall(file string, cf *lexis.File, c lexis.Call, unit string) bool {
	for _, uc := range mv.g.lex().Routes.UnitPrefix.Calls {
		if uc.Name == c.Name() {
			return true
		}
	}
	if mv.siteLine(file, c.Line) {
		return false
	}
	r := rootRecv(cf, c)
	return r != "" && mv.appReceivers(unit)[r]
}

// configuresApp: the line of a literal service prefix is a call on the app of the unit, or an assignment to it.
func (mv *mountVerifier) configuresApp(file string, cf *lexis.File, line int, unit string) bool {
	if c, ok := mv.callAt(cf, line); ok && mv.prefixCall(file, cf, c, unit) {
		return true
	}
	app := mv.appReceivers(unit)
	for _, a := range cf.Assigns {
		if a.Line <= line && line <= maxI(a.EndLine, a.Line) && (app[a.Name] && a.Recv == "" || app[a.Root] || app[a.Recv]) {
			return true
		}
	}
	return false
}

// callHoldsPrefix: the key is read inside a call of the line; that call must configure the app.
func (mv *mountVerifier) callHoldsPrefix(file string, cf *lexis.File, line int, key, unit string) bool {
	for _, c := range cf.Calls {
		if c.Decl || c.Line > line || line > c.EndLine || !strings.Contains(string(cf.Src[c.Off:c.End]), key) {
			continue
		}
		if mv.prefixCall(file, cf, c, unit) {
			return true
		}
	}
	return false
}

// flowsIntoApp says the name an assignment holds is written, on a reached line of the unit, where it becomes a prefix
// of the app: an argument of a call on the object the unit registers routes on, or a value assigned to it. A name
// that another plain name takes over is followed (two steps); the value of a call that is no such configuration
// (a client, a logger) stays where it went.
func (mv *mountVerifier) flowsIntoApp(file string, as *lexis.Assign, unit string, depth int) bool {
	name := as.Name
	if as.Recv != "" {
		name = as.Recv + "." + as.Name
	}
	re := mv.wordRe(name)
	var files []string
	if mv.c.Code != nil {
		for _, f := range mv.c.Code.Files {
			if unit == "" || mv.m.UnitOf(f) == unit {
				files = append(files, f)
			}
		}
	}
	files = append(files, file)
	sort.Strings(files)
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f] {
			continue
		}
		seen[f] = true
		cf := mv.g.codeFile(f)
		if cf == nil || !cf.Known() {
			continue
		}
		masked := cf.MaskedBytes()
		for _, loc := range re.FindAllIndex(masked, -1) {
			off := loc[0]
			if masked[off] != name[0] {
				off++
			}
			line := cf.LineOf(off)
			if f == file && line >= as.Line && line <= maxI(as.EndLine, as.Line) {
				continue
			}
			if ok, _ := mv.c.RouteReach.At(f, line); ok && mv.prefixUse(f, cf, off, unit, depth) {
				return true
			}
		}
	}
	return false
}

// prefixUse says the value written at an offset becomes a prefix of the app.
func (mv *mountVerifier) prefixUse(file string, cf *lexis.File, off int, unit string, depth int) bool {
	var best *lexis.Call
	for i := range cf.Calls {
		c := &cf.Calls[i]
		if c.Decl || off < c.Off || off >= c.End {
			continue
		}
		for _, a := range c.Args {
			if a.Off <= off && off < a.End {
				if best == nil || c.End-c.Off < best.End-best.Off {
					best = c
				}
				break
			}
		}
	}
	if best != nil {
		return mv.prefixCall(file, cf, *best, unit)
	}
	app := mv.appReceivers(unit)
	for i := range cf.Assigns {
		a := &cf.Assigns[i]
		if a.Expr == "" || off < a.ExprOff || off >= a.ExprOff+len(a.Expr) {
			continue
		}
		if app[a.Name] && a.Recv == "" || app[a.Root] || app[a.Recv] {
			return true
		}
		if depth < 2 && a.Recv == "" && a.Name != "" && mv.flowsIntoApp(file, a, unit, depth+1) {
			return true
		}
	}
	return false
}

// ---- B3: composition

func (mv *mountVerifier) apply(vs []verifiedMount) {
	m := mv.m
	// two prefixes on one line for one child: apply neither
	type lineKey struct {
		file  string
		line  int
		child string
	}
	byLine := map[lineKey][]int{}
	for i, v := range vs {
		if v.child != nil {
			k := lineKey{v.file, v.f.Line, v.child.file + ":" + itoa(v.child.lo)}
			byLine[k] = append(byLine[k], i)
		}
	}
	// facts that name one child in one statement: a table lists the same child in many rows, and the engine's unresolved
	// mounts of those rows cannot be told apart, so none of them is filled
	perStatement := map[string]int{}
	stmtKey := func(v verifiedMount) string {
		if v.child == nil {
			return ""
		}
		cf := mv.g.codeFile(v.file)
		if cf == nil {
			return ""
		}
		so, _ := mv.statementSpan(cf, v.f.Line)
		return v.file + ":" + itoa(cf.LineOf(so)) + ":" + v.child.file + ":" + itoa(v.child.lo)
	}
	keys := make([]string, len(vs))
	for i, v := range vs {
		if keys[i] = stmtKey(v); keys[i] != "" {
			perStatement[keys[i]]++
		}
	}
	skip := map[int]bool{}
	for _, idx := range byLine {
		set := map[string]bool{}
		for _, i := range idx {
			set["/"+strings.Join(vs[i].segs, "/")] = true
		}
		if len(set) > 1 {
			for _, i := range idx {
				skip[i] = true
				mv.row(vs[i].mountFact, OutcomeDropped, CodeMountAmbiguous, "two prefixes on one line for one child")
			}
		}
	}
	// the prefixes of a unit: two different ones from the model apply none
	unitPrefixes := map[string]map[string]bool{}
	for i, v := range vs {
		if v.child == nil && v.region == nil && !skip[i] {
			if unitPrefixes[v.unit] == nil {
				unitPrefixes[v.unit] = map[string]bool{}
			}
			unitPrefixes[v.unit]["/"+strings.Join(v.segs, "/")] = true
		}
	}
	for i, v := range vs {
		if skip[i] {
			continue
		}
		prefix := &RoutePath{Text: "/" + strings.Join(v.segs, "/"), File: v.file, Line: v.f.Line}
		why := ""
		code := CodeMountVerified
		outcome := OutcomeKept
		if v.trimmed {
			code, why = CodeMountTrimmed, "the code shows only "+prefix.Text
		}
		switch {
		case v.child != nil:
			_, existing := mv.childMounts(v)
			segs := routeSegsOf(v.segs)
			same, fillAt, other := false, -1, false
			for _, mi := range existing {
				mt := m.Mounts[mi]
				rs, _, ok := mv.comp.resolve(mt.Prefix, mt.Site)
				switch {
				case ok && strings.Join(routeSegsOf(rs), "/") == strings.Join(segs, "/"):
					same = true
				case (!ok || mt.Prefix == nil) && mt.Site.File == v.file && (mt.Site.Line == v.f.Line || perStatement[keys[i]] == 1 && mv.sameStatement(v.file, mt.Site.Line, v.f.Line)):
					fillAt = mi
				case (!ok || mt.Prefix == nil) && mt.Site.File == v.file && mv.sameStatement(v.file, mt.Site.Line, v.f.Line):
					// an unresolved mount of the code the fact cannot be paired with: it states no prefix of its own
				case ok:
					other = true
				}
			}
			switch {
			case same:
				mv.row(v.mountFact, OutcomeKept, CodeMountConfirmed, "the engine composes the same prefix")
			case fillAt >= 0:
				m.Mounts[fillAt].Prefix = prefix
				if v.trimmed {
					why = "; the code shows only " + prefix.Text
				}
				mv.row(v.mountFact, OutcomeKept, CodeMountPrefixFilled, "the prefix the code did not resolve is "+prefix.Text+why)
			case other:
				mv.row(v.mountFact, OutcomeDropped, CodeMountConflict, "a mount of the code gives the child another prefix; the engine wins")
			default:
				child := mv.ensureNode(*v.child)
				m.Mounts = append(m.Mounts, RouteMount{From: v.holder, To: child, Prefix: prefix, Site: v.site, Claim: true})
				mv.markReached(*v.child)
				mv.row(v.mountFact, outcome, code, why)
			}
		case v.child == nil && mv.engineHolds(v):
			mv.row(v.mountFact, OutcomeKept, CodeMountConfirmed, "the engine already composes "+prefix.Text+" at this line")
		case v.region != nil:
			node := len(m.Nodes)
			m.Nodes = append(m.Nodes, RouteNode{File: v.file, Kind: "region", Name: "mount@" + itoa(v.f.Line), Gen: true})
			if m.Holders == nil {
				m.Holders = map[string][]RouteHolder{}
			}
			m.Holders[v.file] = append(m.Holders[v.file], RouteHolder{Lo: v.region[0], Hi: v.region[1], Node: node})
			m.Mounts = append(m.Mounts, RouteMount{From: v.holder, To: node, Prefix: prefix, Site: v.site, Claim: true})
			mv.reassignSites(v.file, v.region[0], v.region[1], node)
			mv.row(v.mountFact, outcome, code, why)
		default:
			mv.applyUnitPrefix(v, unitPrefixes[v.unit], prefix.Text)
		}
	}
}

// childMounts lists the mounts of the code into the child (not by declaration, not a join inside a chain) and the
// model mounts already applied for it.
func (mv *mountVerifier) childMounts(v verifiedMount) (int, []int) {
	var out []int
	node := -1
	if v.child.node >= 0 {
		node = v.child.node
	} else {
		for _, h := range mv.m.Holders[v.child.file] {
			if h.Lo == v.child.lo && h.Hi == v.child.hi {
				node = h.Node
			}
		}
	}
	if node < 0 {
		return -1, nil
	}
	for i, mt := range mv.m.Mounts {
		if mt.To == node && !mt.Via && !mt.Inner && !mt.Claim && mt.From != node {
			out = append(out, i)
		}
	}
	return node, out
}

// ensureNode gives a declaration a node and a holder span when it has none.
func (mv *mountVerifier) ensureNode(d childDecl) int {
	m := mv.m
	if d.node >= 0 {
		return d.node
	}
	for _, h := range m.Holders[d.file] {
		if h.Lo == d.lo && h.Hi == d.hi {
			return h.Node
		}
	}
	node := len(m.Nodes)
	m.Nodes = append(m.Nodes, RouteNode{File: d.file, Kind: d.kind, Name: d.name, Gen: true})
	if m.Holders == nil {
		m.Holders = map[string][]RouteHolder{}
	}
	m.Holders[d.file] = append(m.Holders[d.file], RouteHolder{Lo: d.lo, Hi: d.hi, Node: node})
	return node
}

// markReached: the child is named by a reached line, so the entry points reach it.
func (mv *mountVerifier) markReached(d childDecl) {
	r := mv.m.Reach
	if r == nil {
		return
	}
	if ok, known := r.Files[d.file]; known && !ok {
		r.Files[d.file] = true
	}
	spans := r.Spans[d.file]
	var keep []ReachSpan
	for _, sp := range spans {
		if sp.Lo == d.lo && sp.Hi == d.hi {
			continue
		}
		keep = append(keep, sp)
	}
	r.Spans[d.file] = keep
	for _, h := range mv.m.Holders[d.file] {
		if h.Lo == d.lo && h.Hi == d.hi {
			mv.m.Nodes[h.Node].Unreached = false
		}
	}
}

// reassignSites moves the sites of a block into the region that mounts it, unless a scope nested in the block holds them.
func (mv *mountVerifier) reassignSites(file string, lo, hi, node int) {
	m := mv.m
	for si := range m.Sites {
		s := &m.Sites[si]
		if s.File != file || s.Line < lo || s.Line > hi || s.Node == node {
			continue
		}
		nested := false
		for _, h := range m.Holders[file] {
			if h.Node == s.Node && h.Lo >= lo && h.Hi <= hi && !(h.Lo == lo && h.Hi == hi) {
				nested = true
			}
		}
		if !nested {
			s.Node = node
		}
	}
	m.byFile = nil
	m.in = nil
}

// applyUnitPrefix applies a service prefix to its unit, against the prefixes the engine composes.
func (mv *mountVerifier) applyUnitPrefix(v verifiedMount, candidates map[string]bool, text string) {
	c := mv.c
	norm := NormalizePrefix(text)
	dir := v.unit
	if dir == "" {
		dir = "."
	}
	chosen, _ := c.choosePrefixes(v.file)
	var ctx *RoutePrefix
	for i := range chosen {
		if chosen[i].Layer == RouteLayerContext {
			ctx = &chosen[i]
		}
	}
	if ctx != nil {
		if ctx.Prefix == norm {
			mv.row(v.mountFact, OutcomeKept, CodeMountConfirmed, "the engine composes the same prefix of the unit")
			return
		}
		mv.row(v.mountFact, OutcomeDropped, CodePrefixConflict, "the engine composes the prefix "+ctx.Prefix+" for the unit")
		return
	}
	if len(candidates) > 1 {
		mv.row(v.mountFact, OutcomeDropped, CodePrefixConflict, "the model states several different prefixes for the unit")
		return
	}
	c.AddRoutePrefix(RoutePrefix{Framework: "model", Layer: RouteLayerContext, Dir: dir, Prefix: norm, Sites: []PrefixSite{v.site}})
	if v.key {
		mv.row(v.mountFact, OutcomeKept, CodePrefixVerified, "the key "+v.f.Key+" gives "+norm)
		return
	}
	mv.row(v.mountFact, OutcomeKept, CodePrefixVerified, "the code shows "+norm)
}

// storedMountFacts reads the mount facts of the files this resolve does not read: the newest reading of each file
// made from the content now in the tree (an unchanged file is not read again, and its mounts still hold).
func (g *Graph) storedMountFacts(domainKey string, inResolve map[string]bool) []mountFact {
	if g.store == nil {
		return nil
	}
	rows, err := g.store.MountExtractions(domainKey)
	if err != nil || len(rows) == 0 {
		return nil
	}
	newest := map[string]store.ExtractionRow{}
	for _, r := range rows {
		if inResolve[r.FilePath] || r.BlobSHA == "" {
			continue
		}
		newest[r.FilePath] = r // oldest first: the last row stays
	}
	var paths []string
	for p := range newest {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out []mountFact
	for _, p := range paths {
		r := newest[p]
		if blob, err := gitutil.FileBlobSHA(ProjectRoot(), p); err != nil || blob != r.BlobSHA {
			continue
		}
		var facts []Fact
		if json.Unmarshal([]byte(normalizeFacts(r.FactsJSON)), &facts) != nil {
			continue
		}
		for _, f := range facts {
			if f.Kind == "mount" {
				out = append(out, mountFact{p, f})
			}
		}
	}
	return out
}

// engineHolds says the statement or block of a model prefix already holds routes under that very prefix as the
// engine composed them: a route head, a region, a scope or a mount of the code. Applying it again would double it.
func (mv *mountVerifier) engineHolds(v verifiedMount) bool {
	cf := mv.g.codeFile(v.file)
	if cf == nil {
		return false
	}
	lo, hi := v.f.Line, v.f.Line
	if v.region != nil {
		lo, hi = v.region[0], v.region[1]
	} else {
		so, eo := mv.statementSpan(cf, v.f.Line)
		lo, hi = cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	}
	want := routeSegsOf(v.segs)
	if len(want) == 0 {
		return false
	}
	m := mv.m
	for _, s := range m.Sites {
		if s.File != v.file || s.Line < lo || s.Line > hi || s.Client {
			continue
		}
		var local []string
		if s.Local != nil {
			local = routeSegsOf(splitRoute(s.Local.Text))
		}
		if containsRun(local, want) {
			return true
		}
		if s.Node < 0 {
			continue
		}
		for _, ch := range m.chains(s.Node, mv.comp, 0, map[int]bool{}) {
			seq := append(append(routeSegsOf(ch.Mount), routeSegsOf(ch.Own)...), local...)
			if containsRun(seq, want) {
				return true
			}
		}
	}
	for _, mt := range m.Mounts {
		if mt.Claim || mt.Site.File != v.file || mt.Site.Line < lo || mt.Site.Line > hi || !mv.holdsRoutes(mt.To, 0, map[int]bool{}) {
			continue
		}
		if rs, _, ok := mv.comp.resolve(mt.Prefix, mt.Site); ok && containsRun(routeSegsOf(rs), want) {
			return true
		}
	}
	// a scope whose own prefix is written in these lines, when the engine composes that prefix into its routes
	for i, n := range m.Nodes {
		if n.File != v.file || n.Own == nil || n.OwnSite.File != v.file || n.OwnSite.Line < lo || n.OwnSite.Line > hi {
			continue
		}
		for _, s := range m.Sites {
			if s.Node != i || s.Client {
				continue
			}
			for _, ch := range m.chains(i, mv.comp, 0, map[int]bool{}) {
				if containsRun(append(routeSegsOf(ch.Mount), routeSegsOf(ch.Own)...), want) {
					return true
				}
			}
			break
		}
	}
	return false
}

// containsRun says want is a contiguous run of seq.
func containsRun(seq, want []string) bool {
	for i := 0; i+len(want) <= len(seq); i++ {
		ok := true
		for j := range want {
			if seq[i+j] != want[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// sameStatement says two lines are in one statement of the file (the mount the code reads at one of them is the
// statement the fact cites).
func (mv *mountVerifier) sameStatement(file string, a, b int) bool {
	if a == b {
		return true
	}
	cf := mv.g.codeFile(file)
	if cf == nil {
		return false
	}
	so, eo := mv.statementSpan(cf, b)
	lo, hi := cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	return a >= lo && a <= hi
}
