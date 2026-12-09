package graph

import (
	"bytes"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Mount facts, round W12 (spec W12 B2-B4, review fixes, W12b C1-C6). Three generic gaps of the W11 verifier:
//   - a file no family lists is read with the fallback syntax (lexicon families_fallback) instead of being unknown;
//   - a fact with no line, or a line off its statement, is placed on the one statement of the file that shows the
//     child and the path text;
//   - the model's target is a hint for WHICH argument of the statement is the path, never the text of the path:
//     the path is what the code's own expression evaluates to.
//
// Nothing here names a language or a framework: the words are the lexicon's.

// ---- B2: the file a fact is read in

// mountFileBudget bounds the estimated bytes of fallback-read models kept for one resolve (like codeCacheBudget).
const mountFileBudget = codeCacheBudget / 4

// mountFile is the lexical model of a file for the mount verifier: the file as every other reader sees it, and for a
// file no family lists, the fallback reading. Nil when the file is missing, refused by the source limits or binary.
func (g *Graph) mountFile(p string) *lexis.File {
	if f := g.codeFile(p); f != nil && f.Known() {
		return f
	} else if f == nil {
		return nil
	}
	if f, ok := g.mountFB[p]; ok {
		return f
	}
	var f *lexis.File
	if src, ok := g.readSourceForConfig(p); ok {
		if lf := lexis.ScanFallback(p, []byte(src), nil); lf.Known() {
			f = lf
		}
	}
	if g.mountFB == nil {
		g.mountFB = map[string]*lexis.File{}
	}
	g.mountFB[p] = f
	if f != nil {
		g.mountFBOrder = append(g.mountFBOrder, p)
		g.mountFBBytes += len(f.Src) * codeCacheCostFactor
		for g.mountFBBytes > mountFileBudget && len(g.mountFBOrder) > 1 {
			old := g.mountFBOrder[0]
			g.mountFBOrder = g.mountFBOrder[1:]
			if of := g.mountFB[old]; of != nil {
				g.mountFBBytes -= len(of.Src) * codeCacheCostFactor
			}
			delete(g.mountFB, old)
		}
	}
	return f
}

// syntaxNote is the ledger text that says a file was read with the fallback syntax, and which comment opener its
// own text chose (`none` when it chose none); empty for a file of a family.
func (g *Graph) syntaxNote(file string) string {
	if f := g.mountFile(file); f != nil && f.Family == lexicon.FallbackFamily {
		op := f.Inferred
		if op == "" {
			op = "none"
		}
		return "syntax=fallback(" + op + ")"
	}
	return ""
}

// commentGuard: a file read with the fallback syntax in which no line comment opener was inferred may hide comments
// from the reader; a fact line that starts with any candidate opener, or lies between both ends of a candidate block
// pair, may be a comment and is not verified. It returns the reason, "" when the line stands.
func (mv *mountVerifier) commentGuard(cf *lexis.File, line int) string {
	if cf == nil || cf.Family != lexicon.FallbackFamily || cf.Inferred != "" {
		return ""
	}
	a := cf.LineStartOffset(line)
	if a < 0 || cf.CommentLine(line) {
		return "" // a line the reader masks is no code: the path is simply not shown
	}
	end := minI(cf.LineEnd(line), len(cf.Src))
	text := bytes.TrimLeft(cf.Src[a:end], " \t")
	fb := mv.g.lex().FamiliesFallback
	quote := map[byte]bool{}
	for _, q := range fb.Strings {
		if len(q) == 1 {
			quote[q[0]] = true
		}
	}
	const why = "syntax=fallback(none): the line may be a comment"
	for _, c := range fb.LineCandidates {
		if c != "" && !quote[c[0]] && bytes.HasPrefix(text, []byte(c)) {
			return why
		}
	}
	for _, b := range fb.BlockCandidates {
		p := bytes.LastIndex(cf.Src[:end], []byte(b[0]))
		if p < 0 {
			continue
		}
		if q := bytes.Index(cf.Src[p+len(b[0]):], []byte(b[1])); q >= 0 && p+len(b[0])+q >= a {
			return why
		}
	}
	return ""
}

// ---- B3/C2: the statement of a fact that has no usable line

// maxLocateStatements bounds the statements the search tests against a fact (the cheap prefilter runs on each).
const maxLocateStatements = 4000

// locate finds the one statement of the file that shows what the fact states: the child written as a word, the
// literal fragments of the target shown or a reference written, the key read. line is the line of that statement
// (where the child is written); n counts the statements that fit, capped at two; tooMany is the number of candidate
// statements when the search was cut off (nothing is then decided).
func (mv *mountVerifier) locate(cf *lexis.File, f Fact, parts []tpart) (line, n, tooMany int) {
	masked := cf.MaskedBytes()
	nlines := cf.LineOf(len(cf.Src))
	var litSegs, refs []string
	for _, p := range parts {
		switch p.kind {
		case tpLit:
			litSegs = append(litSegs, routeSegs(p.text)...)
		default:
			refs = append(refs, p.text)
		}
	}
	// the lines worth a look: the cheap test of the one thing the fact names first
	var lines []int
	byWord := func(word string) {
		re := mv.wordRe(word)
		for l := 1; l <= nlines; l++ {
			if a, b := cf.LineStartOffset(l), cf.LineEnd(l); a >= 0 && re.Match(masked[a:minI(b, len(masked))]) {
				lines = append(lines, l)
			}
		}
	}
	switch {
	case f.Key != "":
		byWord(f.Key)
	case f.To != "":
		byWord(refLast(mv.g, cf, f.To))
	case len(litSegs) > 0:
		tok := litSegs[0]
		for _, s := range litSegs {
			if len(s) > len(tok) {
				tok = s
			}
		}
		seen := map[int]bool{}
		for _, s := range cf.Strs {
			if !seen[s.Line] && strings.Contains(s.Value(), tok) {
				seen[s.Line] = true
				lines = append(lines, s.Line)
			}
		}
		sort.Ints(lines)
	case len(refs) > 0:
		byWord(refLast(mv.g, cf, refs[0]))
	default:
		return 0, 0, 0
	}
	seen := map[int]bool{}
	tested := 0
	var fitted []fit
	for _, l := range lines {
		so, eo := mv.statementSpan(cf, l)
		if f.Key != "" {
			so = mv.chainHead(cf, so)
		}
		if seen[so] {
			continue
		}
		seen[so] = true
		if tested++; tested > maxLocateStatements {
			return 0, 0, len(lines)
		}
		if !mv.cheapFit(masked, so, eo, litSegs, f) {
			continue
		}
		fl := f
		fl.Line = l
		if !mv.statementFits(cf, fl, so, eo, parts, litSegs, refs) {
			continue
		}
		decl := f.To != "" && mv.declaresName(cf, so, eo, refLast(mv.g, cf, f.To))
		if n == 0 {
			line = l
		}
		n++
		if fitted = append(fitted, fit{l, decl}); len(fitted) >= maxFitted {
			break
		}
	}
	if n <= 1 {
		return line, n, 0
	}
	// D5: a statement that DECLARES the child (assigns the name) is the one the fact is about; the statements that only
	// use the name do not compete with it. Ambiguity is left among equally good candidates.
	var declared []fit
	for _, ft := range fitted {
		if ft.decl {
			declared = append(declared, ft)
		}
	}
	if len(declared) == 1 {
		return declared[0].line, 1, 0
	}
	return fitted[0].line, 2, 0
}

// fit is a statement that shows what a fact states; decl: it also declares the child the fact names.
type fit struct {
	line int
	decl bool
}

const maxFitted = 16

// declaresName says the statement span assigns a plain name (a declaration or an assignment of the child).
func (mv *mountVerifier) declaresName(cf *lexis.File, so, eo int, name string) bool {
	if name == "" {
		return false
	}
	lo, hi := cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	for _, a := range cf.Assigns {
		if a.Name == name && a.Recv == "" && a.Kind != "member" && a.Expr != "" &&
			(a.ExprOff >= so && a.ExprOff < eo || a.Line >= lo && maxI(a.EndLine, a.Line) <= hi && a.Line <= hi) {
			return true
		}
	}
	return false
}

// cheapFit is a byte test every candidate statement must pass before the real one: the raw text of the literal
// fragments (a seg is a substring of the written path) is on the statement.
func (mv *mountVerifier) cheapFit(masked []byte, so, eo int, litSegs []string, f Fact) bool {
	if so < 0 || so > eo || eo > len(masked) {
		return false
	}
	text := masked[so:eo]
	if f.Key != "" {
		return mv.wordRe(f.Key).Match(text)
	}
	return true
}

// statementFits is the test of one candidate statement. A literal target needs every literal fragment shown (the W11
// reading); a target written as an expression needs a literal fragment shown OR a reference written (C2): the
// path is read from the code afterwards.
func (mv *mountVerifier) statementFits(cf *lexis.File, f Fact, so, eo int, parts []tpart, litSegs, refs []string) bool {
	if f.Key != "" {
		masked := cf.MaskedBytes()
		return so >= 0 && so <= eo && eo <= len(masked) && mv.wordRe(f.Key).Match(masked[so:eo])
	}
	if f.To != "" && !mv.writtenInStatement(cf, f) {
		return false
	}
	if !hasRefParts(parts) {
		// the rule readPath applies at a stated line: the tail of the path is shown at the statement, the front may be
		// unshown (spec W12f F6)
		if len(litSegs) == 0 {
			return true
		}
		_, ok := mv.pathStart(cf, f, litSegs)
		return ok
	}
	lits := litSegs
	for _, p := range parts {
		if p.kind == tpWord {
			lits = append(lits, routeSegs("/"+p.text)...)
		}
	}
	if len(lits) > 0 && mv.litInStatement(cf, so, eo, lits) {
		return true
	}
	for _, r := range refs {
		if mv.refWritten(cf, f, r) {
			return true
		}
	}
	return false
}

// litInStatement says every segment is a segment of some string literal of the statement.
func (mv *mountVerifier) litInStatement(cf *lexis.File, so, eo int, segs []string) bool {
	have := map[string]bool{}
	k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= so })
	for ; k < len(cf.Toks) && cf.Toks[k].Off < eo; k++ {
		if t := cf.Toks[k]; t.Kind == lexis.Str {
			for _, p := range strings.Split(cf.Strs[t.Str].Value(), "/") {
				if p != "" {
					have[routeSeg(p)] = true
				}
			}
		}
	}
	for _, sg := range segs {
		if !have[routeSeg(sg)] {
			return false
		}
	}
	return len(segs) > 0
}

// ---- C4, C6: the child a statement declares, the callback a statement hands

// declStatementSpan is the statement of a line widened to the declaration it initialises (`Type child = make(..)`,
// `child := make(..)`): the declared name is written in the statement.
func (mv *mountVerifier) declStatementSpan(cf *lexis.File, line int) (int, int) {
	so, eo := mv.statementSpan(cf, line)
	for _, a := range cf.Assigns {
		if a.Expr == "" || a.Line > line || maxI(a.EndLine, a.Line) < line || so < a.ExprOff || so >= a.ExprOff+len(a.Expr) {
			continue
		}
		if ls := cf.LineStartOffset(a.Line); ls >= 0 && ls < so {
			so = ls
		}
		eo = maxI(eo, minI(a.ExprOff+len(a.Expr), len(cf.Src)))
	}
	return so, eo
}

// localDecl finds the local the statement at a line declares under a name: the child spans from that statement to the
// end of the scope that holds it, and the routes registered on the name are its routes.
func (mv *mountVerifier) localDecl(file string, cf *lexis.File, name string, line int) (childDecl, bool) {
	for _, a := range cf.Assigns {
		if a.Name != name || a.Recv != "" || a.Kind == "member" || a.Line > line || maxI(a.EndLine, a.Line) < line {
			continue
		}
		hi := maxI(a.EndLine, a.Line)
		if a.Scope > 0 && a.Scope < len(cf.Scopes) {
			sc := cf.Scopes[a.Scope]
			hi = maxI(hi, maxI(sc.EndLine, sc.Line))
		} else {
			hi = maxI(hi, bytes.Count(cf.Src, []byte("\n"))+1) // a declaration outside every function lasts to the end of the file
		}
		return childDecl{file: file, lo: a.Line, hi: hi, kind: "local", name: name, node: -1, recv: name}, true
	}
	return childDecl{}, false
}

// registeredOn says a call on the line is made on the receiver (`child.get(..)`).
func (mv *mountVerifier) registeredOn(cf *lexis.File, line int, recv string) bool {
	for _, c := range cf.Calls {
		if !c.Decl && c.Line == line && (rootRecv(cf, c) == recv || argRouterOf(c, recv)) {
			return true
		}
	}
	return false
}

// reassignSitesOn moves the sites registered on a receiver inside a span to the node that stands for it.
func (mv *mountVerifier) reassignSitesOn(file string, lo, hi, node int, recv string) {
	cf := mv.g.mountFile(file)
	if cf == nil {
		return
	}
	m := mv.m
	for si := range m.Sites {
		s := &m.Sites[si]
		if s.File == file && s.Line >= lo && s.Line <= hi && mv.registeredOn(cf, s.Line, recv) {
			s.Node = node
		}
	}
	m.byFile = nil
	m.in = nil
}

// callbackRegion: the statement at the fact's line hands a function (a function argument or a trailing block) that
// holds route sites, and the child the fact names is written outside that function and is none of its parameters:
// the fact names the receiver the call hangs the group on, and the function's region is the child (C6).
func (mv *mountVerifier) callbackRegion(file string, cf *lexis.File, f Fact) (lo, hi int, ok bool) {
	c, found := mv.callAt(cf, f.Line)
	if !found {
		// the line is inside a call written over several lines (`group(\n  root,\n  "/zeb",\n  (g) => {..})`)
		c, found = mv.stmtCall(cf, f.Line)
	}
	if !found {
		return 0, 0, false
	}
	first := minI(f.Line, c.Line)
	var params []string
	off0, off1 := 0, 0
	switch {
	case c.Block >= 0 && c.Block < len(cf.Scopes):
		sc := cf.Scopes[c.Block]
		lo, hi, params = first, maxI(sc.EndLine, f.Line), sc.Params
		off0, off1 = c.End, cf.LineEnd(maxI(sc.EndLine, sc.Line))
	default:
		for _, a := range c.Args {
			if a.Fn {
				lo, hi, params = first, maxI(cf.LineOf(maxI(a.BodyEnd-1, a.Off)), f.Line), a.FnParams
				off0, off1 = a.Off, a.End
			}
		}
	}
	if hi == 0 {
		return 0, 0, false
	}
	to := refLast(mv.g, cf, f.To)
	for _, p := range params {
		if p == to {
			return 0, 0, false
		}
	}
	// the child is written outside the callback
	anchors := mv.anchorOffsets(cf, f)
	if len(anchors) == 0 || anchors[0] >= off0 && anchors[0] < off1 {
		return 0, 0, false
	}
	for _, s := range mv.m.Sites {
		if !s.Client && s.File == file && s.Line >= lo && s.Line <= hi {
			return lo, hi, true
		}
	}
	return 0, 0, false
}

// stmtCall is the call that opens the statement holding a line (the outermost call that spans it inside its holder):
// the line may stand in a later row of a call written over several lines.
func (mv *mountVerifier) stmtCall(cf *lexis.File, line int) (lexis.Call, bool) {
	so, _ := mv.statementSpan(cf, line)
	var best lexis.Call
	found := false
	for _, c := range cf.Calls {
		if c.Decl || c.Off != so || c.Line > line || c.EndLine < line {
			continue
		}
		if !found || c.End > best.End {
			best, found = c, true
		}
	}
	return best, found
}

// valueCarriesPrefix (D3): the child the fact names is a value, not a router, that the code builds from the path
// (`settings = make("/svc", "v1")`); when that value flows into the object the unit registers its routes on (an
// argument of a call on it, a value assigned to it, possibly through another plain name), the fact is the prefix of
// the unit. The reason names the flow.
func (mv *mountVerifier) valueCarriesPrefix(file string, cf *lexis.File, d childDecl, unit string, segs []string) (flow, code, why string, ok bool) {
	if d.kind != "value" && d.kind != "local" || d.name == "" {
		return "", "", "", false
	}
	for i := range cf.Assigns {
		a := &cf.Assigns[i]
		if a.Name != d.name || a.Recv != "" || a.Kind == "member" || a.Expr == "" || a.Line < d.lo || a.Line > d.hi {
			continue
		}
		if mv.flowsIntoApp(file, a, unit, 0) {
			// the engine cannot tell a path setting from a static directory or a log file: the shapes are the same. The
			// flow alone is not enough; the repository must hold a second witness of a route of the unit under the prefix
			if w, found := mv.prefixWitness(file, unit, segs); found {
				return "the value " + d.name + " flows into the object the unit registers its routes on; " + w, "", "", true
			}
			return "", CodePrefixUnwitnessed, "the value " + d.name + " flows into the object the unit registers its routes on, but nothing else shows a route of the unit under /" +
				strings.Join(segs, "/") + ": no endpoint claim written with it and no path literal of the code made of it and a first segment of a route; nothing is applied", false
		}
	}
	return "", "", "", false
}

// prefixWitness looks for the second witness of a prefix a value flow states (spec W12f F4): a model endpoint claim of
// the unit written with the prefix, or a string literal of the repository's code that is a path made of the prefix and
// the first segment of a route of the unit. It answers how it found one. Tests, documents and deploy files are not in
// the code index: a literal there is not searched.
func (mv *mountVerifier) prefixWitness(file, unit string, segs []string) (string, bool) {
	if len(segs) == 0 {
		return "", false
	}
	under := func(all []string) (string, bool) { // the first segment after the prefix, when the path starts with it
		if len(all) <= len(segs) {
			return "", false
		}
		for i, sg := range segs {
			if routeSeg(all[i]) != routeSeg(sg) {
				return "", false
			}
		}
		return routeSeg(all[len(segs)]), true
	}
	firsts := map[string]bool{}
	for i := range mv.files {
		fp := mv.files[i].filePath
		if mv.m.UnitOf(fp) != unit {
			continue
		}
		for _, f := range mv.files[i].facts {
			if f.Kind != "endpoint" || !httpPrefixable(f.Method) {
				continue
			}
			all := routeSegs(endpointFactPath(f))
			if _, ok := under(all); ok {
				return "an endpoint claim of the unit (" + fp + ":" + itoa(f.Line) + ") is written with the prefix", true
			}
			if len(all) > 0 {
				firsts[routeSeg(all[0])] = true
			}
		}
	}
	for _, st := range mv.m.Sites {
		if !st.Client && st.Local != nil && !st.Local.Expr && mv.m.UnitOf(st.File) == unit {
			if all := routeSegs(st.Local.Text); len(all) > 0 {
				firsts[routeSeg(all[0])] = true
			}
		}
	}
	if len(firsts) == 0 || mv.c.Code == nil {
		return "", false
	}
	for _, fl := range mv.c.Code.Files {
		cf := mv.g.mountFile(fl)
		if cf == nil || !cf.Known() {
			continue
		}
		for _, sl := range cf.Strs {
			if sl.HasInterp() || !strings.HasPrefix(sl.Value(), "/") {
				continue
			}
			if first, ok := under(routeSegs(sl.Value())); ok && firsts[first] {
				return "the path " + shortText(sl.Value(), 60) + " is written in " + fl, true
			}
		}
	}
	return "", false
}

// argRouterOf: the first argument of a call is the plain name (`verb(child, "/x", h)`, spec W12c D1/D2).
func argRouterOf(c lexis.Call, name string) bool {
	return len(c.Args) >= 2 && c.Args[0].Name == "" && !c.Args[0].Fn && c.Args[0].Str < 0 && strings.TrimSpace(c.Args[0].Text) == name
}

// registeredOnArg says a call at the line hands the name over as its first argument.
func (mv *mountVerifier) registeredOnArg(cf *lexis.File, line int, name string) bool {
	for _, c := range cf.Calls {
		if !c.Decl && c.Line == line && argRouterOf(c, name) {
			return true
		}
	}
	return false
}

// claimSpans (D2) lists the statements of the model's endpoint claims in the file that hand the child over as the
// first argument of a call; the claim is the registration the engine may not read, the child the router it is on.
func (mv *mountVerifier) claimSpans(file string, cf *lexis.File, name string) [][2]int {
	var out [][2]int
	for _, f := range mv.endpointClaims(file) {
		if f.Line <= 0 {
			continue
		}
		so, eo := mv.statementSpan(cf, f.Line)
		for _, c := range cf.Calls {
			if c.Decl || c.Off < so || c.Off >= eo || !argRouterOf(c, name) {
				continue
			}
			// the call registers: a verb word names it, or an argument object states the verb
			registers := mv.g.lex().RouteVerb(c.Name()) != ""
			for _, a := range c.Args[1:] {
				registers = registers || len(a.Pairs) > 0
			}
			if !registers {
				continue
			}
			out = append(out, [2]int{cf.LineOf(so), cf.LineOf(maxI(eo-1, so))})
			break
		}
	}
	return out
}

// endpointClaims: the endpoint facts the model stated for a file of this resolve.
func (mv *mountVerifier) endpointClaims(file string) []Fact {
	var out []Fact
	for i := range mv.files {
		if mv.files[i].filePath != file {
			continue
		}
		for _, f := range mv.files[i].facts {
			if f.Kind == "endpoint" {
				out = append(out, f)
			}
		}
	}
	return out
}
