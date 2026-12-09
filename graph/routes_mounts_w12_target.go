package graph

import (
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// ---- B4: the target as the model wrote it

type tpartKind int

const (
	tpLit  tpartKind = iota // literal path text
	tpWord                  // a bare word: a literal segment when the code shows it as one, else a reference
	tpRef                   // a reference: an interpolation, a dotted name
)

type tpart struct {
	kind tpartKind
	text string
}

var refShapeCache sync.Map

// refShape is the pattern of a reference in the family's spelling: an identifier, joined by the family's reference
// separators, each part with an optional sigil (all of it lexicon data).
func refShape(ts lexicon.TargetSyntax) *regexp.Regexp {
	alt := func(l []string) string {
		c := append([]string{}, l...)
		sort.Slice(c, func(i, j int) bool { return len(c[i]) > len(c[j]) })
		for i := range c {
			c[i] = regexp.QuoteMeta(c[i])
		}
		return strings.Join(c, "|")
	}
	sig, sep := alt(ts.Sigils), alt(ts.RefSeparators)
	key := sig + "\x00" + sep
	if re, ok := refShapeCache.Load(key); ok {
		return re.(*regexp.Regexp)
	}
	const ident = `[A-Za-z_][A-Za-z0-9_]*`
	part := ident
	if sig != "" {
		part = `(?:` + sig + `)?` + ident
	}
	expr := `^` + part
	if sep != "" {
		expr += `(?:(?:` + sep + `)` + part + `)*`
	}
	re := regexp.MustCompile(expr + `$`)
	refShapeCache.Store(key, re)
	return re
}

// interpolationShaped says the inside of a brace pair is a reference with a separator or a call, not a route
// parameter (`{id}`, `{rest:.+}` stay path text): it must match the reference shape of the family.
func interpolationShaped(inner string, ts lexicon.TargetSyntax) bool {
	inner = strings.TrimSpace(inner)
	if inner == "" || strings.ContainsAny(inner, " \t,\"'") {
		return false
	}
	shape := refShape(ts)
	if i := strings.IndexByte(inner, '('); i > 0 && strings.HasSuffix(inner, ")") {
		return shape.MatchString(inner[:i])
	}
	if !shape.MatchString(inner) {
		return false
	}
	for _, sp := range ts.RefSeparators {
		if sp != "" && strings.Contains(inner, sp) {
			return true
		}
	}
	return false
}

func hasByte(l []string, c byte) bool {
	for _, q := range l {
		if len(q) == 1 && q[0] == c {
			return true
		}
	}
	return false
}

// parseMountTarget splits a target into its parts: quoted string literals, bare path text, interpolations (an
// interpolation opener of the family, or a brace pair whose inside is a reference with a separator or a call: a
// plain `{name}` or `{name:.+}` is a route parameter and stays path text) and references (identifiers, dotted names,
// words joined by the family's concatenation operators or a space).
func parseMountTarget(raw string, ts lexicon.TargetSyntax) []tpart {
	s := strings.TrimSpace(raw)
	shape := refShape(ts)
	var out []tpart
	var word strings.Builder
	flush := func() {
		w := word.String()
		word.Reset()
		if w == "" {
			return
		}
		if i := strings.IndexByte(w, '/'); i >= 0 {
			if head := w[:i]; head != "" && shape.MatchString(head) {
				out = append(out, tpart{tpWord, head})
				w = w[i:]
			}
			out = append(out, tpart{tpLit, w})
			return
		}
		if shape.MatchString(w) {
			out = append(out, tpart{tpWord, w})
			return
		}
		out = append(out, tpart{tpLit, w})
	}
	closeBrace := func(src string, from int) int { // the offset of the `}` that closes the `{` at from, -1 when none
		depth := 0
		for k := from; k < len(src); k++ {
			switch src[k] {
			case '{':
				depth++
			case '}':
				if depth--; depth == 0 {
					return k
				}
			}
		}
		return -1
	}
	isDelim := func(i int) bool {
		return i < 0 || i >= len(s) || s[i] == ' ' || s[i] == '\t' || hasByte(ts.Quotes, s[i])
	}
	concatAt := func(i int) int {
		for _, op := range ts.ConcatOps {
			if op == "" || !strings.HasPrefix(s[i:], op) {
				continue
			}
			j := i + len(op)
			if (isDelim(i-1) || isDelim(j)) && (i == 0 || s[i-1] != '/') && (j >= len(s) || s[j] != '/') {
				return len(op)
			}
		}
		return 0
	}
	openerAt := func(src string, i int) int { // the offset of the `{` of an interpolation opener at i, -1 none
		for _, op := range ts.InterpOpeners {
			if len(op) >= 2 && op[len(op)-1] == '{' && strings.HasPrefix(src[i:], op) {
				return i + len(op) - 1
			}
		}
		return -1
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			flush()
			i++
		case concatAt(i) > 0:
			flush()
			i += concatAt(i)
		case hasByte(ts.Quotes, c):
			if lexicon.HasWord(ts.InterpPrefixes, word.String()) {
				word.Reset() // `s"$x/zeb"`: the interpolator word belongs to the string
			}
			flush()
			j := i + 1
			for j < len(s) && s[j] != c {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			out = append(out, parseTemplate(s[i+1:minI(j, len(s))], ts)...)
			i = j + 1
		case ts.WordInterp && c == '$' && word.Len() == 0 && i+1 < len(s) && isWordStart(s[i+1]):
			// `$base/rows` written without its quotes: the family's word interpolation, read as the quoted one is
			// (a reference and the literal after it)
			j := i + 1
			for j < len(s) && (isWordStart(s[j]) || s[j] >= '0' && s[j] <= '9') {
				j++
			}
			flush()
			out = append(out, tpart{tpRef, s[i+1 : j]})
			i = j
		case openerAt(s, i) >= 0:
			b := openerAt(s, i)
			e := closeBrace(s, b)
			if e < 0 {
				word.WriteByte(c)
				i++
				continue
			}
			flush()
			if inner := strings.TrimSpace(s[b+1 : e]); inner != "" {
				out = append(out, tpart{tpRef, inner})
			}
			i = e + 1
		case c == '{':
			e := closeBrace(s, i)
			if e > 0 && interpolationShaped(s[i+1:e], ts) {
				flush()
				out = append(out, tpart{tpRef, strings.TrimSpace(s[i+1 : e])})
				i = e + 1
				continue
			}
			if e < 0 {
				e = len(s) - 1
			}
			word.WriteString(s[i : e+1])
			i = e + 1
		default:
			word.WriteByte(c)
			i++
		}
	}
	flush()
	return mergeLits(out)
}

// parseTemplate reads the inside of a quoted string: literal text with interpolations.
func parseTemplate(in string, ts lexicon.TargetSyntax) []tpart {
	var out []tpart
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, tpart{tpLit, lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(in); {
		open := -1
		for _, op := range ts.InterpOpeners {
			if len(op) >= 2 && op[len(op)-1] == '{' && strings.HasPrefix(in[i:], op) {
				open = i + len(op) - 1
			}
		}
		if open < 0 && ts.WordInterp && in[i] == '$' && i+1 < len(in) && (isWordStart(in[i+1])) {
			j := i + 1
			for j < len(in) && (isWordStart(in[j]) || in[j] >= '0' && in[j] <= '9') {
				j++
			}
			flush()
			out = append(out, tpart{tpRef, in[i+1 : j]})
			i = j
			continue
		}
		prefixed := open >= 0
		if open < 0 && in[i] == '{' {
			open = i
		}
		if open >= 0 {
			if e := strings.IndexByte(in[open:], '}'); e > 0 {
				inner := in[open+1 : open+e]
				if prefixed || interpolationShaped(inner, ts) {
					flush()
					out = append(out, tpart{tpRef, strings.TrimSpace(inner)})
					i = open + e + 1
					continue
				}
			}
		}
		lit.WriteByte(in[i])
		i++
	}
	flush()
	return out
}

func mergeLits(in []tpart) []tpart {
	var out []tpart
	for _, p := range in {
		if p.kind == tpLit && len(out) > 0 && out[len(out)-1].kind == tpLit {
			out[len(out)-1].text += p.text
			continue
		}
		out = append(out, p)
	}
	return out
}

func hasRefParts(parts []tpart) bool {
	for _, p := range parts {
		if p.kind != tpLit {
			return true
		}
	}
	return false
}

func onlyWordsAndLits(parts []tpart) bool {
	for _, p := range parts {
		if p.kind == tpRef {
			return false
		}
	}
	return true
}

func joinLits(parts []tpart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.kind == tpLit {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// ---- 1.2: a reference written in a statement

// refPieces splits a written reference into its names: the sigils and the receiver words in front are left out.
func refPieces(ref string, ts lexicon.TargetSyntax) []string {
	seps := append([]string{}, ts.RefSeparators...)
	sort.Slice(seps, func(i, j int) bool { return len(seps[i]) > len(seps[j]) })
	text := strings.TrimSpace(ref)
	for _, sp := range seps {
		if sp != "" {
			text = strings.ReplaceAll(text, sp, "\x00")
		}
	}
	var out []string
	for _, p := range strings.Split(text, "\x00") {
		p = strings.TrimSpace(p)
		for _, sg := range ts.Sigils {
			p = strings.TrimPrefix(p, sg)
		}
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) > 1 {
		for _, sw := range ts.SelfWords {
			if strings.TrimLeft(sw, strings.Join(ts.Sigils, "")) == out[0] {
				out = out[1:]
				break
			}
		}
	}
	return out
}

// refWritten says a reference is written in the statement of the fact: all its names in order, joined by a
// separator of the family (blanks allowed); its last name alone only when the statement writes that name bare (no
// separator before it).
func (mv *mountVerifier) refWritten(cf *lexis.File, f Fact, ref string) bool {
	ts := mv.g.lex().TargetSyntax(cf.Family)
	ps := refPieces(ref, ts)
	if len(ps) == 0 {
		return false
	}
	so, eo := mv.statementSpan(cf, f.Line)
	masked := cf.MaskedBytes()
	if so < 0 || so > len(masked) {
		return false
	}
	text := masked[so:minI(eo, len(masked))]
	last := ps[len(ps)-1]
	if len(ps) == 1 {
		return mv.wordRe(last).Match(text)
	}
	var seps []string
	for _, sp := range ts.RefSeparators {
		if sp != "" {
			seps = append(seps, regexp.QuoteMeta(sp))
		}
	}
	if len(seps) > 0 {
		var b strings.Builder
		b.WriteString(`(?:^|[^A-Za-z0-9_])`)
		for i, p := range ps {
			if i > 0 {
				b.WriteString(`\s*(?:` + strings.Join(seps, "|") + `)\s*`)
			}
			b.WriteString(regexp.QuoteMeta(p))
		}
		b.WriteString(`(?:$|[^A-Za-z0-9_])`)
		if regexp.MustCompile(b.String()).Match(text) {
			return true
		}
	}
	for _, loc := range mv.wordRe(last).FindAllIndex(text, -1) {
		at := loc[0]
		if !isWordByte(text[at]) && text[at] != '$' {
			at++
		}
		before := strings.TrimRight(string(text[:at]), " \t\r\n")
		bare := true
		for _, sp := range ts.RefSeparators {
			if sp != "" && strings.HasSuffix(before, sp) {
				bare = false
			}
		}
		if bare {
			return true
		}
	}
	return false
}

// ---- 1.3: what a resolved value may be

var (
	pathShapedRe = regexp.MustCompile(`^/?[\w\-.~:{}$%*]+(?:/[\w\-.~:{}$%*]*)*/?$|^/$`)
	hostPortRe   = regexp.MustCompile(`^[\w.\-]+:\d+(?:/|$)`)
	numberRe     = regexp.MustCompile(`^[\d.,:]+$`)
	segNameRe    = regexp.MustCompile(`^[A-Za-z_][\w\-~%{}$:*]*$`)
)

// pathShaped says a value the code gives is a path: no scheme, no host, no number, no text with blanks. strict is
// for a value that came through a name: it is a path only with a leading `/`, or as one plain segment joined to the
// literal that carries the slash (`name + "/x"` is `name/x`: no dot in its first segment, which would be a host, and
// no number); a bare word with no slash is a setting, not a path.
func pathShaped(v string, strict bool) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.Contains(v, "://") || numberRe.MatchString(v) || hostPortRe.MatchString(v) || !pathShapedRe.MatchString(v) {
		return false
	}
	if strict && !strings.HasPrefix(v, "/") {
		i := strings.IndexByte(v, '/')
		return i > 0 && segNameRe.MatchString(v[:i])
	}
	return true
}

// ---- C1: the path is what the code's expression says

// run is one operand chain of a statement: string literals and names joined by the family's concatenation operators
// or reference separators (`ctx + "/zeb"`, `cfg.root`, `s"$base/zeb"`, `"/" + CONST`).
type run struct {
	text           string
	off, end, line int
	strs           []int // indices into File.Strs
	words          []string
	hasName        bool // a name or an interpolation: the value comes through the resolver
	operands       []operand
	strict         bool // judged as a value that came through a name (the model named no literal of it)
	bare           bool // one name chain with no quote and no operator
}

// operand is one side of the family's concatenation operators in a run: the resolver reads each by itself, so the
// operator of the family needs no meaning in the resolver.
type operand struct {
	text string
	line int
	bare bool // one name chain, no quote
}

// statementRuns lists the operand chains of the statement of a line, leaving out the callee names and the bodies of
// function arguments and trailing blocks (what the callback does is not the path).
func (mv *mountVerifier) statementRuns(cf *lexis.File, so, eo int) []run {
	masked := cf.MaskedBytes()
	ts := mv.g.lex().TargetSyntax(cf.Family)
	if so < 0 || so > eo || eo > len(masked) {
		return nil
	}
	var skip [][2]int
	for _, c := range cf.Calls {
		if c.Decl || c.Off < so || c.End > eo {
			continue
		}
		for _, a := range c.Args {
			if a.Fn {
				skip = append(skip, [2]int{a.Off, a.End})
			}
		}
		if c.Block >= 0 && c.Block < len(cf.Scopes) {
			skip = append(skip, [2]int{c.End, minI(cf.LineEnd(maxI(cf.Scopes[c.Block].EndLine, cf.Scopes[c.Block].Line)), eo)})
		}
	}
	skipped := func(off int) bool {
		for _, sp := range skip {
			if off >= sp[0] && off < sp[1] {
				return true
			}
		}
		return false
	}
	joiners := append(append([]string{}, ts.ConcatOps...), ts.RefSeparators...)
	var out []run
	var cur []lexis.Tok
	closeRun := func() {
		if len(cur) == 0 {
			return
		}
		first, last := cur[0], cur[len(cur)-1]
		r := run{off: first.Off, end: last.End, line: first.Line}
		for r.off > 0 && hasSigilByte(ts, masked[r.off-1]) {
			r.off--
		}
		r.text = string(cf.Src[r.off:r.end])
		ops := false
		for _, t := range cur {
			switch t.Kind {
			case lexis.Str:
				r.strs = append(r.strs, t.Str)
				if cf.Strs[t.Str].HasInterp() {
					r.hasName = true
				}
			case lexis.Ident:
				if interpPrefixAt(mv.g.lex(), cf, indexOfTok(cf, t), len(cf.Toks)) {
					continue // an interpolator word (`s"$x"`) is no name of the path
				}
				r.words = append(r.words, t.Text)
				r.hasName = true
			}
		}
		ops = len(cur) > 1 && (len(r.strs) > 0 || strings.ContainsAny(r.text, " \t"))
		r.operands = splitOperands(cf, ts, masked, cur, r.off)
		r.bare = len(r.strs) == 0 && !ops
		cur = nil
		// a name followed by an argument list is a callee, not a value
		i := r.end
		for i < len(masked) && (masked[i] == ' ' || masked[i] == '\t') {
			i++
		}
		if i < len(masked) && masked[i] == '(' && len(r.strs) == 0 {
			return
		}
		out = append(out, r)
	}
	k := sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= so })
	for ; k < len(cf.Toks) && cf.Toks[k].Off < eo; k++ {
		t := cf.Toks[k]
		if skipped(t.Off) {
			closeRun()
			continue
		}
		switch t.Kind {
		case lexis.Str, lexis.Ident, lexis.Num:
			if len(cur) > 0 {
				prev := cur[len(cur)-1]
				gap := strings.TrimSpace(string(masked[prev.End:t.Off]))
				ok := false
				for _, j := range joiners {
					ok = ok || gap == j
				}
				if !ok && !(gap == "" && prev.End == t.Off) {
					closeRun()
				}
			}
			cur = append(cur, t)
		default:
			// a punctuation byte that is a joiner or a sigil is judged by the gap of the next operand
			if len(cur) > 0 {
				gap := strings.TrimSpace(string(masked[cur[len(cur)-1].End:minI(t.End, len(masked))]))
				isJoin := false
				for _, j := range joiners {
					isJoin = isJoin || strings.HasPrefix(j, gap) && gap != ""
				}
				if !isJoin {
					closeRun()
				}
			}
		}
	}
	closeRun()
	return out
}

// splitOperands cuts the tokens of a run at the gaps that are a concatenation operator of the family (and no
// reference separator); the text of an operand is its source text.
func splitOperands(cf *lexis.File, ts lexicon.TargetSyntax, masked []byte, toks []lexis.Tok, runOff int) []operand {
	isRef := map[string]bool{}
	for _, sp := range ts.RefSeparators {
		isRef[sp] = true
	}
	isCat := map[string]bool{}
	for _, op := range ts.ConcatOps {
		if !isRef[op] {
			isCat[op] = true
		}
	}
	var out []operand
	start := 0
	flush := func(end int) {
		first, last := toks[start], toks[end]
		off := first.Off
		if start == 0 {
			off = runOff
		} else {
			for off > 0 && hasSigilByte(ts, masked[off-1]) {
				off--
			}
		}
		o := operand{text: string(cf.Src[off:last.End]), line: first.Line, bare: true}
		for _, t := range toks[start : end+1] {
			if t.Kind == lexis.Str {
				o.bare = false
			}
		}
		out = append(out, o)
	}
	for i := 1; i < len(toks); i++ {
		gap := strings.TrimSpace(string(masked[toks[i-1].End:toks[i].Off]))
		if isCat[gap] {
			flush(i - 1)
			start = i
		}
	}
	flush(len(toks) - 1)
	return out
}

func hasSigilByte(ts lexicon.TargetSyntax, c byte) bool {
	for _, s := range ts.Sigils {
		if len(s) == 1 && s[0] == c {
			return true
		}
	}
	return false
}

// runEval is what a run evaluates to.
type runEval struct {
	segs       []string // the segments of the path the code shows
	text       string
	front      []string // references nothing resolves, all in front of the path
	resolved   []string
	viaRef     bool
	drop, dwhy string
}

// evalRun evaluates one run with the value resolver, in the context of the line it stands on.
func (mv *mountVerifier) evalRun(mf mountFact, cf *lexis.File, v verifiedMount, r run) runEval {
	ev := runEval{viaRef: r.hasName}
	type piece struct {
		lit, ref string
		unres    bool
	}
	var ps []piece
	for _, op := range r.operands {
		// an operand is code: a quoted one is evaluated as code (its interpolator word and its interpolation are the
		// file's own); a bare name goes through the name reader
		var val Value
		if op.bare {
			val = mv.res.ResolveTarget(mf.file, op.text, op.line)
		} else {
			val = mv.res.Resolve(mf.file, op.text, op.line)
		}
		if op.bare && len(val.Parts) == 1 && val.Parts[0].Kind == PartLit && strings.TrimSpace(val.Parts[0].Text) == strings.TrimSpace(op.text) && len(val.Sites) == 0 {
			ps = append(ps, piece{ref: op.text, unres: true}) // the resolver gave the text back: nothing binds the name
			continue
		}
		for _, p := range val.Parts {
			switch p.Kind {
			case PartLit:
				ps = append(ps, piece{lit: p.Text})
			case PartEnv, PartKey:
				ev.viaRef = true
				vals := mv.keyValues(mf.file, v.unit, p.Text, p.Default)
				switch len(vals) {
				case 0:
					ps = append(ps, piece{ref: p.Text, unres: true})
				case 1:
					ps = append(ps, piece{lit: vals[0], ref: p.Text})
				default:
					ev.drop, ev.dwhy = CodePrefixEnvAmbig, "the expression "+shortText(r.text, 60)+" reads "+p.Text+", which has several different values; no prefix applied"
					return ev
				}
			default: // a parameter, an unknown piece, a table entry: the value is not fixed
				name := p.Text
				if name == "" {
					name = shortText(op.text, 40)
				}
				ps = append(ps, piece{ref: name, unres: true})
			}
		}
	}
	var text strings.Builder
	for _, p := range ps {
		switch {
		case p.unres && text.Len() == 0:
			ev.front = append(ev.front, p.ref)
		case p.unres:
			ev.drop, ev.dwhy = CodeMountUnverified, "path: the reference "+p.ref+" is not resolved inside the path"
			return ev
		default:
			if p.lit == "" {
				continue
			}
			if p.ref != "" {
				ev.resolved = append(ev.resolved, p.ref+" = "+p.lit)
			}
			text.WriteString(p.lit)
		}
	}
	ev.text = text.String()
	if ev.text == "" {
		if len(ev.front) > 0 {
			ev.drop, ev.dwhy = CodeMountUnverified, "path: the reference "+strings.Join(ev.front, ", ")+" resolves to no path"
		} else {
			ev.drop, ev.dwhy = CodeMountUnverified, "path: the expression "+shortText(r.text, 60)+" holds no path"
		}
		return ev
	}
	if !pathShaped(ev.text, ev.viaRef || r.strict) {
		ev.drop, ev.dwhy = CodeMountUnverified, "path: the expression "+shortText(r.text, 60)+" resolves to "+shortText(ev.text, 60)+", which is no path"
		return ev
	}
	ev.segs = splitRoute(normalizeMountTarget(ev.text))
	return ev
}

// keyValues are the values a config or env key stands for, handled as a key mount is (verifyKey): its default, and
// the values the environment files and the deploy documents give it.
func (mv *mountVerifier) keyValues(file, unit, key, def string) []string {
	vals := map[string]bool{}
	if def != "" {
		vals[def] = true
	}
	for _, x := range mv.c.EnvValuesOf(file, key) {
		vals[x] = true
	}
	for _, x := range mv.c.DeployEnvValuesOf(unit, mv.m.UnitDirs, key) {
		vals[x] = true
	}
	var out []string
	for x := range vals {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

func shortText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// pathRead is the outcome of reading the path of a fact.
type pathRead struct {
	ok      bool
	literal bool // the W11 reading of a literal path: target, raw and start are set
	target  string
	raw     []string
	start   int
	segs    []string // an expression: the segments the code shows
	code    string   // W12-MOUNT-REF-RESOLVED | W12-MOUNT-REF-PARTIAL
	why     string
	// drop: the ledger code of a drop that no other statement can cure; unshown: the code shows no such path next to
	// the line (the line may be the fault)
	drop, dwhy string
	unshown    bool
}

// readPath reads the path of a fact at its line.
func (mv *mountVerifier) readPath(mf mountFact, cf *lexis.File, v verifiedMount, parts []tpart) pathRead {
	f := mf.f
	if why := mv.commentGuard(cf, f.Line); why != "" {
		return pathRead{drop: CodeMountUnverified, dwhy: why}
	}
	unshown := pathRead{unshown: true, dwhy: "path: the code shows no such path next to line " + itoa(f.Line)}
	literal := func(target string) (pathRead, bool) {
		segs, raw := routeSegs(target), splitRoute(target)
		start, found := mv.pathStart(cf, f, segs)
		return pathRead{ok: found, literal: true, target: target, raw: raw, start: start}, found
	}
	if !hasRefParts(parts) {
		r, found := literal(normalizeMountTarget(joinLits(parts)))
		if !found {
			return unshown
		}
		return r
	}
	if onlyWordsAndLits(parts) {
		// a bare word may be the path text itself (`api/v1`): the code's strings decide before a name does
		if r, found := literal(normalizeMountTarget(mv.partsText(parts))); found && r.start == 0 {
			return r
		}
	}
	return mv.readExpr(mf, cf, v, parts)
}

// partsText writes the parts back as path text (a bare word is a segment).
func (mv *mountVerifier) partsText(parts []tpart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.text)
	}
	return b.String()
}

// readExpr reads the path from the code (C1): the argument (or assigned value) of the statement that holds a literal
// fragment of the target, else the one that names a reference of the target, else the single path-shaped one; that
// expression is evaluated, and what the model wrote must not contradict it.
func (mv *mountVerifier) readExpr(mf mountFact, cf *lexis.File, v verifiedMount, parts []tpart) pathRead {
	f := mf.f
	unshown := pathRead{unshown: true, dwhy: "path: the code shows no such path next to line " + itoa(f.Line)}
	var lits, words, refs []string // literal segments, bare words, reference names
	for _, p := range parts {
		switch p.kind {
		case tpLit:
			lits = append(lits, routeSegs(p.text)...)
		case tpWord:
			words = append(words, routeSeg(p.text))
			refs = append(refs, p.text)
		default:
			refs = append(refs, p.text)
		}
	}
	so, eo := mv.statementSpan(cf, f.Line)
	runs := mv.statementRuns(cf, so, eo)
	if len(runs) == 0 {
		return unshown
	}
	ts := mv.g.lex().TargetSyntax(cf.Family)
	var refWords []string
	for _, r := range refs {
		if ps := refPieces(r, ts); len(ps) > 0 {
			refWords = append(refWords, ps[len(ps)-1])
		}
	}
	toLast := ""
	if f.To != "" {
		toLast = refLast(mv.g, cf, f.To)
	}
	anchors := mv.anchorOffsets(cf, f)
	shown := map[string]bool{}
	for _, a := range anchors {
		sp := mv.shownText(cf, f, a)
		for sg := range sp.lits {
			shown[sg] = true
		}
	}
	segHas := func(r run, wants []string) bool {
		for _, si := range r.strs {
			for _, p := range strings.Split(cf.Strs[si].Value(), "/") {
				for _, w := range wants {
					if p != "" && routeSeg(p) == routeSeg(w) {
						return true
					}
				}
			}
		}
		return false
	}
	named := func(r run, ws []string) bool {
		for _, w := range r.words {
			for _, x := range ws {
				if w == x {
					return true
				}
			}
		}
		return false
	}
	type hit struct {
		r  run
		ev runEval
	}
	var lastDrop *runEval
	// evaluate the runs of one stage: the valid ones that agree with what the model wrote
	stage := func(sel func(run) bool, record bool) []hit {
		var hits []hit
		for _, r := range runs {
			if !sel(r) {
				continue
			}
			if !record {
				r.strict = true // the model named no literal of it: a bare word is no evidence of a path
			}
			ev := mv.evalRun(mf, cf, v, r)
			if ev.drop != "" {
				if record && lastDrop == nil {
					e := ev
					lastDrop = &e
				}
				continue
			}
			have := map[string]bool{}
			for _, s := range ev.segs {
				have[routeSeg(s)] = true
			}
			agree := true
			for _, sg := range lits {
				agree = agree && (have[routeSeg(sg)] || shown[routeSeg(sg)])
			}
			if agree {
				hits = append(hits, hit{r, ev})
			}
		}
		return hits
	}
	var picked []hit
	litWants := append(append([]string{}, lits...), words...)
	if len(litWants) > 0 {
		picked = stage(func(r run) bool { return len(r.strs) > 0 && segHas(r, litWants) }, true)
	}
	if len(picked) == 0 && len(refWords) > 0 {
		picked = stage(func(r run) bool { return r.hasName && named(r, refWords) }, true)
	}
	if len(picked) == 0 && len(lits) == 0 {
		picked = stage(func(r run) bool { return toLast == "" || !named(r, []string{toLast}) }, false)
		// the single path-shaped value
		if len(picked) != 1 {
			picked = nil
		}
	}
	if len(picked) == 0 {
		if lastDrop != nil {
			return pathRead{drop: lastDrop.drop, dwhy: lastDrop.dwhy}
		}
		return unshown
	}
	best := picked[0]
	if len(picked) > 1 {
		dist := func(r run) int {
			d := 1 << 30
			for _, a := range anchors {
				d = minI(d, absI(r.off-a))
			}
			return d
		}
		sort.SliceStable(picked, func(i, j int) bool { return dist(picked[i].r) < dist(picked[j].r) })
		if dist(picked[0].r) == dist(picked[1].r) {
			return pathRead{drop: CodeMountUnverified, dwhy: "path: several expressions of the statement show the path"}
		}
		best = picked[0]
	}
	out := pathRead{ok: true, segs: best.ev.segs}
	switch {
	case len(best.ev.front) > 0:
		out.code = CodeMountRefPartial
		out.why = "the reference " + strings.Join(best.ev.front, ", ") + " is not resolved; only the part the code shows is applied: /" + strings.Join(best.ev.segs, "/")
		if len(best.ev.resolved) > 0 {
			out.why += " (" + strings.Join(best.ev.resolved, "; ") + ")"
		}
	case best.ev.viaRef:
		out.code = CodeMountRefResolved
		out.why = strings.Join(best.ev.resolved, "; ")
		if out.why == "" {
			out.why = shortText(best.r.text, 60) + " = /" + strings.Join(best.ev.segs, "/")
		}
	}
	return out
}

func absI(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// indexOfTok is the index of a token of the file (tokens are sorted by offset).
func indexOfTok(cf *lexis.File, t lexis.Tok) int {
	return sort.Search(len(cf.Toks), func(k int) bool { return cf.Toks[k].Off >= t.Off })
}

func isWordStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
