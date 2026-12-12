package graph

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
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
	// moved: the line the model stated was unusable and the verifier found the statement (spec W12 B3); stated is
	// the line the model gave, which the ledger keeps in its raw text
	moved  bool
	stated int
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
	kind   string // func | type | value | local
	name   string
	node   int    // the node of the route model that stands for it, -1 when none
	recv   string // a local the statement declares (C4): the routes registered on it are the child's
}

// verifiedMount is a fact the code showed, waiting for its composition.
type verifiedMount struct {
	mountFact
	segs    []string
	trimmed bool
	child   *childDecl // nil: a prefix of the unit or of a region
	key     bool
	// refCode and refWhy: the target was written as an expression and its references were read (spec W12 B4); the
	// code stands for the verified one in the ledger
	refCode, refWhy string
	// claimSpans: statements of endpoint claims that hand the child over as a call argument (spec W12c D2)
	claimSpans [][2]int
	// flow: the child is a value that carries the unit's prefix, and where it flows (spec W12c D3)
	flow   string
	region *[2]int // block span when the line opens a block or a bracket
	holder int     // the node of the line, -1 for the file scope
	site   PrefixSite
	unit   string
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
				facts = append(facts, mountFact{file: files[i].filePath, f: f})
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
		raw := mf.f
		if mf.moved {
			raw.Line = mf.stated
		}
		d := mf.detail(why)
		if note := g.syntaxNote(mf.file); note != "" {
			d += " [" + note + "]"
		}
		g.ledger.AddOnce(Disposition{File: mf.file, Line: mf.f.Line, Kind: "mount", Origin: originOf(mf.f), Stage: StagePrecision,
			Raw: rawFact(raw), Outcome: outcome, Code: code, Detail: d})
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
	// the verifier's own resolver reads the files of the fallback syntax too (spec W12 B2)
	vres := &Resolver{Load: g.mountFile, Cfg: g.domainConfig}
	if g.domainConfig != nil {
		vres.Index = g.domainConfig.Code
	}
	mv := &mountVerifier{g: g, c: c, m: m, files: files, row: row, res: vres,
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
	// res reads the references of a target; textFiles is the list of the repository's text files (spec W12)
	res       *Resolver
	textFiles []string
	// the reach of a fallback file (routes_mounts_w12_reach.go): the files named, the raw files read, the calls of a name
	fbReach  map[string]bool
	raw      map[string][]byte
	rawBytes int
	callers  map[string][]callRef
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
	cf := g.mountFile(mf.file)
	if cf == nil || !cf.Known() {
		return drop(CodeMountUnverified, "path: the file or the line is not code the reader knows")
	}
	// the target as the code writes it (spec W12 B4)
	parts := parseMountTarget(f.Target, g.lex().TargetSyntax(cf.Family))
	// B3: a fact with no line, or one outside the file, is placed on the one statement that shows it; a stated line
	// that verifies is never moved (below, after the path check)
	move := func(why string) (mountFact, string, string) {
		line, n, tooMany := mv.locate(cf, f, parts)
		switch {
		case tooMany > 0:
			return mf, CodeMountLineTooMany, "too many candidate lines: " + itoa(tooMany) + " (" + why + ")"
		case n > 1:
			return mf, CodeMountLineAmbiguous, "more than one statement of the file fits (" + why + ")"
		case n == 0:
			return mf, "", ""
		}
		moved := mf
		moved.moved, moved.stated, moved.f.Line = true, f.Line, line
		g.ledger.AddOnce(Disposition{File: mf.file, Line: line, Kind: "mount", Origin: originOf(mf.f), Stage: StagePrecision,
			Raw: rawFact(mf.f), Outcome: OutcomeRewritten, Code: CodeMountLineFound,
			Detail: mf.detail("line " + itoa(f.Line) + " -> " + itoa(line))})
		return moved, "", ""
	}
	if f.Line <= 0 || cf.LineStartOffset(f.Line) < 0 {
		moved, code, why := move("the fact has no line in the file")
		if code != "" {
			return drop(code, why)
		}
		if !moved.moved {
			// the file is code the reader knows (checked above): nothing in it shows what the fact names
			return drop(CodeMountLineNotFound, "the fact has no line and no statement of the file shows "+mountSearchWhat(mv.g, cf, f, parts))
		}
		mf, f = moved, moved.f
	}
	unit := m.UnitOf(mf.file)
	newV := func() verifiedMount {
		v := verifiedMount{mountFact: mf, unit: unit, holder: -1,
			site: PrefixSite{File: mf.file, Line: f.Line, Text: cf.LineText(f.Line)}}
		if node, ok := m.HolderAt(mf.file, f.Line); ok {
			v.holder = node
		}
		return v
	}
	v := newV()
	// V4: a key
	if f.Key != "" {
		// E4: a stated line that verifies stays; a line that shows no read of the key is searched for (the key is the
		// search word)
		out := mv.tryKey(mf, cf, v)
		if out.retry && !mf.moved {
			if moved, code, why := move("the stated line shows no read of the key"); code != "" {
				return drop(code, why)
			} else if moved.moved {
				mf, f = moved, moved.f
				v = newV()
				out = mv.tryKey(mf, cf, v)
			}
		}
		return mv.finishKey(mf, out)
	}
	if joinLits(parts) == "" && !hasRefParts(parts) {
		return drop(CodeMountUnverified, "path: the fact states no path")
	}
	// V1: the path, read from the code at the line; C2: when the line shows neither the path nor what the model
	// named, the statement that does is searched for
	pr := mv.readPath(mf, cf, v, parts)
	if pr.unshown && !mf.moved {
		if moved, code, why := move("the stated line shows no such path"); code != "" {
			return drop(code, why)
		} else if moved.moved {
			mf, f = moved, moved.f
			v = newV()
			pr = mv.readPath(mf, cf, v, parts)
		}
	}
	switch {
	case pr.drop != "":
		return drop(pr.drop, pr.dwhy)
	case !pr.ok:
		return drop(CodeMountUnverified, pr.dwhy)
	}
	// V2: reach
	if reached, code, why := mv.reached(mf.file, cf, f.Line); !reached {
		return drop(code, why)
	}
	if pr.literal {
		v.segs = pr.raw[pr.start:]
		if pr.start > 0 {
			if mv.frontIsComposed(mf.file, v.holder, pr.target, pr.raw[:pr.start]) {
				// the engine composes the front part itself
			} else {
				v.trimmed = true
			}
		}
	} else {
		v.segs, v.refCode, v.refWhy = pr.segs, pr.code, pr.why
	}
	// V3: the child
	if f.To != "" {
		if !mv.writtenInStatement(cf, f) {
			return drop(CodeMountUnverified, "child: "+f.To+" is not written in the statement")
		}
		if lo, hi, ok := mv.callbackRegion(mf.file, cf, f); ok {
			// C6: the call that mounts a path and hands the routes to a callback: `to` names the receiver the group
			// hangs on, the callback's region is the child
			v.region = &[2]int{lo, hi}
			return v, true
		}
		d, code, why := mv.resolveChild(mf.file, cf, f.To, f.Line)
		if code != "" {
			return drop(code, why)
		}
		if mv.emptyChild(cf, d) {
			// D3: a value (no router) that flows into the object the unit registers its routes on carries the prefix
			flow, wcode, wwhy, ok := mv.valueCarriesPrefix(mf.file, cf, d, v.unit, v.segs)
			if ok {
				v.flow = flow
				return v, true
			}
			if wcode != "" {
				return drop(wcode, wwhy)
			}
			return drop(CodeMountUnverified, "empty child: "+d.name+" holds no route, no claim and no mount")
		}
		v.child = &d
		if d.kind == "value" || d.kind == "local" {
			n := d.name
			if d.recv != "" {
				n = d.recv
			}
			v.claimSpans = mv.claimSpans(d.file, cf, n)
		}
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

// pathStart is the V1 check of a literal path at the line of a fact: the first segment of the path the code shows
// (the front part may be unshown), found false when the code shows no such tail or shows a gap.
func (mv *mountVerifier) pathStart(cf *lexis.File, f Fact, segs []string) (int, bool) {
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
	return start, found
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
	so, eo := mv.statementSpan(cf, f.Line)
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
		if c.Decl || hok && c.Line < hlo {
			continue
		}
		if c.Off >= so {
			// the statement's own call hands a function (a callback group): its literal arguments, whichever side of
			// the receiver they stand, are path text (`group(root, "/zeb", (g) => { .. })`)
			if c.Off < eo && c.Off <= anchor && anchor < c.End {
				group := c.Block >= 0
				for _, a := range c.Args {
					group = group || a.Fn
				}
				for _, a := range c.Args {
					if group && a.Str >= 0 && a.Str < len(cf.Strs) && a.Off >= anchor {
						s.add(cf.Strs[a.Str].Value())
					}
					// a name written there (`group(root, PREFIX, (g) => ..)`) stands for the path it evaluates to
					if group && a.Str < 0 && !a.Fn && a.Name == "" && a.Off >= anchor && len(a.Items) == 0 && len(a.Pairs) == 0 {
						if r, ok := lexis.ParseRef(a.Text, cf.Family); ok && !r.Call && !r.New && len(r.Parts) > 0 {
							idents = append(idents, lexis.Tok{Kind: lexis.Ident, Text: strings.TrimSpace(a.Text), Line: a.Line})
						}
					}
				}
			}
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
	// the value of an assignment that spans the line, when the anchor stands in its target part (`x = make("/zeb")`,
	// `obj.path = "/zeb"`, `Type child = make(ctx + "/zeb")`): the strings and the names of the value are path text
	for _, a := range cf.Assigns {
		if a.Expr == "" || a.Line > f.Line || maxI(a.EndLine, a.Line) < f.Line || anchor >= a.ExprOff {
			continue
		}
		k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= a.ExprOff })
		for ; k < len(cf.Toks) && cf.Toks[k].Off < a.ExprOff+len(a.Expr); k++ {
			switch t := cf.Toks[k]; t.Kind {
			case lexis.Str:
				s.add(cf.Strs[t.Str].Value())
			case lexis.Ident:
				if !mv.followedByCall(cf, t) {
					idents = append(idents, t)
				}
			}
		}
	}
	// the strings of the statement outside every bracket pair of it (`"zeb" :> Api`, `x + "/zeb"`)
	if eo > so {
		k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= so })
		for ; k < len(cf.Toks) && cf.Toks[k].Off < eo; k++ {
			if t := cf.Toks[k]; t.Kind == lexis.Str {
				if ip := cf.InnermostPair(t.Off); ip < 0 || cf.Pair(ip).Open < so {
					s.add(cf.Strs[t.Str].Value())
				}
			}
		}
	}
	// names the evaluator resolves to a path
	res := mv.res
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
	pre, post, _, _ := mv.c.unitChain(file, target, mv.comp)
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
	so, eo := mv.declStatementSpan(cf, f.Line)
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
func (mv *mountVerifier) resolveChild(file string, cf *lexis.File, to string, line int) (childDecl, string, string) {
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
			if f2 := g.mountFile(f); f2 != nil {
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
		// C4: the statement declares the child itself (`Type child = make(..)`, `child := make(..)`)
		if d, ok := mv.localDecl(file, cf, last, line); ok {
			return mv.attachLocal(d), "", ""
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
	// a value the reader made a scope of (`group = make(parent, "/zeb")`, routes registered through it): its own node (D2)
	if d.kind == "value" {
		found := -1
		for i, n := range mv.m.Nodes {
			if n.File == d.file && n.Name == d.name && (n.Kind == "var" || n.Kind == "value") {
				if found >= 0 {
					return d // two scopes of that name in the file: none is the child
				}
				found = i
			}
		}
		d.node = found
	}
	return d
}

// emptyChild says the engine reads no route in the child: no site in it, and no mount of the code from it to a scope
// that holds one. The model's own claims are no evidence: a claim and a mount fact would vouch for each other.
func (mv *mountVerifier) emptyChild(cf *lexis.File, d childDecl) bool {
	if d.recv != "" {
		// a local the statement declares: the child holds the routes registered on it, after the declaration
		for _, s := range mv.m.Sites {
			if !s.Client && s.File == d.file && s.Line >= d.lo && s.Line <= d.hi && mv.registeredOn(cf, s.Line, d.recv) {
				return false
			}
		}
		for _, sp := range mv.claimSpans(d.file, cf, d.recv) {
			if sp[0] >= d.lo && sp[1] <= d.hi {
				return false
			}
		}
		return true
	}
	for _, s := range mv.m.Sites {
		if !s.Client && s.File == d.file && s.Line >= d.lo && s.Line <= d.hi {
			return false
		}
	}
	if d.node >= 0 && mv.holdsRoutes(d.node, 0, map[int]bool{}) {
		return false
	}
	// D2: a site that registers on the child through an argument (`verb(child, "/x", h)`), and a claim anchored on a
	// statement that hands the child over as a call argument
	if d.kind == "value" {
		for _, s := range mv.m.Sites {
			if !s.Client && s.File == d.file && mv.registeredOnArg(cf, s.Line, d.name) {
				return false
			}
		}
		if len(mv.claimSpans(d.file, cf, d.name)) > 0 {
			return false
		}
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
		cf := mv.g.mountFile(s.File)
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
		cf := mv.g.mountFile(f)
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
	var encl []*lexis.Call // the calls the offset is an argument of, innermost first
	for i := range cf.Calls {
		c := &cf.Calls[i]
		if c.Decl || off < c.Off || off >= c.End {
			continue
		}
		for _, a := range c.Args {
			if a.Off <= off && off < a.End {
				encl = append(encl, c)
				break
			}
		}
	}
	sort.SliceStable(encl, func(x, y int) bool { return encl[x].End-encl[x].Off < encl[y].End-encl[y].Off })
	if len(encl) > 0 {
		// `app.configure(wrap(base))`: a value handed to a call that configures nothing goes on with that call's own
		// place in the enclosing one (W12c D3)
		for _, c := range encl {
			if mv.prefixCall(file, cf, *c, unit) {
				return true
			}
		}
		return false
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
		cf := mv.g.mountFile(v.file)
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
		refNote := ""
		if v.refCode != "" {
			code, why, refNote = v.refCode, v.refWhy, "; "+v.refWhy
		}
		if v.trimmed {
			code, why = CodeMountTrimmed, "the code shows only "+prefix.Text
		}
		switch {
		case v.child != nil:
			cnode, existing := mv.childMounts(v)
			// a fact the engine's own reading confirms applies nothing, but it shows the child to be a router (W12f F1)
			confirmed := func(why string) {
				if cnode >= 0 {
					if m.ClaimRouters == nil {
						m.ClaimRouters = map[int]bool{}
					}
					m.ClaimRouters[cnode] = true
				}
				mv.row(v.mountFact, OutcomeKept, CodeMountConfirmed, why)
			}
			segs := routeSegsOf(v.segs)
			same, fillAt, other := false, -1, false
			for _, mi := range existing {
				mt := m.Mounts[mi]
				rs, _, ok := mv.comp.resolve(mt.Prefix, mt.Site)
				switch {
				case ok && strings.Join(routeSegsOf(rs), "/") == strings.Join(segs, "/"):
					same = true
				case (!ok || mt.Prefix == nil) && mt.Site.File == v.file && mv.sameStatement(v.file, mt.Site.Line, v.f.Line) && mv.engineComposesAbove(mt, v):
					// the mount of the code sits in a group the engine composes (a group call's prefix, a callback region):
					// the segments the model states are already on the child's way, filling them would apply them twice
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
				confirmed("the engine composes the same prefix")
			case mv.statesOwnPrefix(v):
				// W12e E1: the fact states the child's own prefix on its own declaration: applying it would double it
				confirmed(ownPrefixWhy(v))
			case fillAt >= 0:
				m.Mounts[fillAt].Prefix = prefix
				fillWhy := ""
				if v.trimmed {
					fillWhy = "; the code shows only " + prefix.Text
				}
				mv.row(v.mountFact, OutcomeKept, CodeMountPrefixFilled, "the prefix the code did not resolve is "+prefix.Text+fillWhy+refNote)
			case other && mv.engineComposesChild(v):
				confirmed("the engine composes the same prefix on the child's way")
			case other:
				mv.row(v.mountFact, OutcomeDropped, CodeMountConflict, "a mount of the code gives the child another prefix; the engine wins")
			default:
				child := mv.ensureNode(*v.child)
				for _, sp := range v.claimSpans {
					if sp[0] < v.child.lo || sp[1] > v.child.hi {
						m.Holders[v.child.file] = append(m.Holders[v.child.file], RouteHolder{Lo: sp[0], Hi: sp[1], Node: child})
					}
				}
				if v.child.recv != "" {
					mv.reassignSitesOn(v.file, v.child.lo, v.child.hi, child, v.child.recv)
				}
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
			if v.flow != "" {
				refNote += "; " + v.flow
			}
			mv.applyUnitPrefix(v, unitPrefixes[v.unit], prefix.Text, refNote)
		}
	}
}

// engineComposesAbove says the segments a verified mount states are what the engine already composes ABOVE the
// unresolved mount of the code: the chain of the mount's holder (the scopes, group calls and callback regions it sits
// in), with the unit's own prefix, ends with them. The mount itself then adds nothing, and filling its prefix with the
// same segments would apply them a second time.
func (mv *mountVerifier) engineComposesAbove(mt RouteMount, v verifiedMount) bool {
	want := routeSegsOf(v.segs)
	if len(want) == 0 || mt.From < 0 {
		return false
	}
	pre, post, _, _ := mv.c.unitChain(v.file, v.f.Target, mv.comp)
	for _, ch := range mv.m.chains(mt.From, mv.comp, 0, map[int]bool{}) {
		chain := append(append([]string{}, ch.Mount...), ch.Own...)
		for _, seq := range [][]string{chain, append(append([]string{}, pre...), chain...), append(append(append([]string{}, pre...), ch.Mount...), append(append([]string{}, post...), ch.Own...)...)} {
			rs := routeSegsOf(seq)
			if len(rs) >= len(want) && strings.Join(rs[len(rs)-len(want):], "/") == strings.Join(want, "/") {
				return true
			}
		}
	}
	return false
}

// engineComposesChild says the segments a verified mount states are on the child's own way as the engine composed it
// (its own prefix, the group calls and mounts above it): the fact states what the code already does.
func (mv *mountVerifier) engineComposesChild(v verifiedMount) bool {
	want := routeSegsOf(v.segs)
	node, _ := mv.childMounts(v)
	if len(want) == 0 || node < 0 {
		return false
	}
	for _, ch := range mv.m.chains(node, mv.comp, 0, map[int]bool{}) {
		if containsRun(append(routeSegsOf(ch.Mount), routeSegsOf(ch.Own)...), want) {
			return true
		}
	}
	return false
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
	kind := d.kind
	if kind == "local" {
		kind = "value"
	}
	m.Nodes = append(m.Nodes, RouteNode{File: d.file, Kind: kind, Name: d.name, Gen: true})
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
func (mv *mountVerifier) applyUnitPrefix(v verifiedMount, candidates map[string]bool, text, refNote string) {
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
	mv.row(v.mountFact, OutcomeKept, CodePrefixVerified, "the code shows "+norm+refNote)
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
				out = append(out, mountFact{file: p, f: f})
			}
		}
	}
	return out
}

// engineHolds says the statement or block of a model prefix already holds routes under that very prefix as the
// engine composed them: a route head, a region, a scope or a mount of the code. Applying it again would double it.
func (mv *mountVerifier) engineHolds(v verifiedMount) bool {
	cf := mv.g.mountFile(v.file)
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
	cf := mv.g.mountFile(file)
	if cf == nil {
		return false
	}
	so, eo := mv.statementSpan(cf, b)
	lo, hi := cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	return a >= lo && a <= hi
}

// mountSearchWhat names the thing locate searched for, in the order it searches: the key, the child's word, the path text.
func mountSearchWhat(g *Graph, cf *lexis.File, f Fact, parts []tpart) string {
	switch {
	case f.Key != "":
		return "the key " + strconv.Quote(f.Key)
	case f.To != "":
		return "the child word " + strconv.Quote(refLast(g, cf, f.To))
	}
	if t := joinLits(parts); t != "" {
		return "the path text " + strconv.Quote(t)
	}
	return "the path"
}
