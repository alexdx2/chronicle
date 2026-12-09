package graph

import (
	"strings"
	"unicode"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// V4 (spec W11) and W12e E3, E4: a model fact that names a config key.
//
// The statement at the fact's line is the evidence. Two readings exist:
//   - the value flows into the object the unit registers its routes on: a service prefix of the unit (W11);
//   - the statement writes the key as a string literal and the target as the literal default that follows it: a KEY
//     READ (W12-KEY-READ-VERIFIED). The assigned name becomes known to the value resolver, nothing is applied as a
//     unit prefix; a prefix is made only when some site or mount of the code uses the name.
//
// A stated line that verifies stays. A line that shows no read of the key is searched for, like any mount fact.

// keyTry is the outcome of reading one fact at one line.
type keyTry struct {
	v      verifiedMount
	prefix bool     // verified as a prefix of the unit
	read   *KeyRead // verified as a read of the key with a literal default
	code   string
	why    string
	// retry: the line shows no read of the key (the line may be the fault)
	retry bool
}

func (mv *mountVerifier) tryKey(mf mountFact, cf *lexis.File, v verifiedMount) keyTry {
	f := mf.f
	fail := func(code, why string) keyTry { return keyTry{code: code, why: why} }
	if reached, code, why := mv.reached(mf.file, cf, f.Line); !reached {
		return fail(code, why)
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
	// a key written as a literal at the line, whatever shape the statement has (a struct-literal field has no assignment)
	kr, krCode, krWhy := mv.keyReadOf(mf, cf, as)
	if expr == "" && kr == nil && krWhy == "" {
		out := fail(CodePrefixUnverified, "the key "+f.Key+" is read nowhere on line "+itoa(f.Line))
		out.retry = true
		return out
	}
	pre := mv.keyAsPrefix(mf, cf, v, as, expr)
	if pre.prefix {
		return pre
	}
	if kr != nil {
		return keyTry{read: kr}
	}
	if krWhy != "" {
		return fail(krCode, krWhy)
	}
	return pre
}

// keyAsPrefix is the W11 reading: the value of the key is the prefix of the object the unit registers its routes on.
func (mv *mountVerifier) keyAsPrefix(mf mountFact, cf *lexis.File, v verifiedMount, as *lexis.Assign, expr string) keyTry {
	f := mf.f
	fail := func(code, why string) keyTry { return keyTry{code: code, why: why} }
	val := mv.res.Resolve(mf.file, expr, f.Line)
	read := false
	def := ""
	for _, p := range val.Parts {
		if (p.Kind == PartEnv || p.Kind == PartKey) && p.Text == f.Key {
			read = true
			def = p.Default
		}
	}
	if !read {
		out := fail(CodePrefixUnverified, "the key "+f.Key+" is not read by the code at line "+itoa(f.Line))
		out.retry = true
		return out
	}
	vals := map[string]bool{}
	for _, x := range mv.keyValues(mf.file, v.unit, f.Key, def) {
		vals[normalizeMountTarget(x)] = true
	}
	if len(vals) == 0 {
		return fail(CodePrefixUnverified, "no value: the key has no default and no environment file gives it one")
	}
	if len(vals) > 1 {
		return fail(CodePrefixEnvAmbig, f.Key+" has several different values; no prefix applied")
	}
	var code string
	for x := range vals {
		code = x
	}
	if code != normalizeMountTarget(f.Target) {
		return fail(CodePrefixUnverified, "code says "+code)
	}
	// the value must flow into the object the unit registers its routes on: a key read for a client's base or a log
	// scope is no service prefix, whatever else is written about the name
	if as != nil {
		if mv.appReceivers(v.unit)[as.Name] || mv.appReceivers(v.unit)[as.Root] {
			// the read is the assignment to the object itself
		} else if !mv.flowsIntoApp(mf.file, as, v.unit, 0) {
			return fail(CodePrefixUnverified, "unused: "+as.Name+" reaches no prefix of the object the unit registers its routes on")
		}
	} else if !mv.callHoldsPrefix(mf.file, cf, f.Line, f.Key, v.unit) {
		return fail(CodePrefixUnverified, "unused: the call that reads "+f.Key+" is no configuration of the object the unit registers its routes on")
	}
	v.segs = splitRoute(code)
	v.key = true
	return keyTry{v: v, prefix: true}
}

// finishKey writes the row of a key fact and returns what is applied: a prefix of the unit, or nothing.
func (mv *mountVerifier) finishKey(mf mountFact, out keyTry) (verifiedMount, bool) {
	switch {
	case out.prefix:
		return out.v, true
	case out.read != nil:
		d := "the statement reads " + out.read.Key + " with the default " + out.read.Default
		if out.read.Name != "" {
			d += " into " + out.read.Name + ": the resolver knows the value, no unit prefix is applied"
			mv.c.addKeyRead(*out.read)
		} else {
			d += ", assigned to no name: nothing to resolve"
		}
		mv.row(mf, OutcomeKept, CodeKeyReadVerified, d)
	default:
		mv.row(mf, OutcomeDropped, out.code, out.why)
	}
	return verifiedMount{}, false
}

// keyReadOf reads the statement that holds the key as a string literal: the target must be the literal default of the
// key in the same statement. A nil read with a reason says the statement reads the key and the default is another, a
// host address, missing or doubtful (the code names the ledger row); both nil: the line shows the key as no string
// literal.
func (mv *mountVerifier) keyReadOf(mf mountFact, cf *lexis.File, as *lexis.Assign) (*KeyRead, string, string) {
	f := mf.f
	lo, hi := f.Line, f.Line
	if as != nil {
		lo, hi = as.Line, maxI(as.EndLine, as.Line)
	}
	toks := cf.Toks
	ki := -1
	for k, t := range toks {
		if t.Kind != lexis.Str || t.Line < lo || t.Line > hi || t.Str < 0 || t.Str >= len(cf.Strs) {
			continue
		}
		if s := cf.Strs[t.Str]; !s.HasInterp() && s.Value() == f.Key {
			ki = k
			break
		}
	}
	if ki < 0 {
		return nil, "", ""
	}
	def, two, ok := mv.keyDefault(cf, ki, as)
	if len(two) == 2 {
		return nil, CodeKeyDefaultTwo, "the statement of " + f.Key + " shows two literals next to the key, " + shortText(two[0], 40) + " and " + shortText(two[1], 40) + ": no default is chosen"
	}
	if !ok {
		return nil, CodePrefixUnverified, "the statement shows no literal default next to the key " + f.Key
	}
	if strings.Contains(def, "://") || strings.ContainsAny(def, " \t") || def == "" {
		return nil, CodePrefixUnverified, "the default of " + f.Key + " is " + shortText(def, 40) + ": no path"
	}
	if normalizeMountTarget(def) != normalizeMountTarget(f.Target) {
		return nil, CodePrefixUnverified, "code says " + normalizeMountTarget(def)
	}
	name, line := mv.keyAssignedName(cf, ki, as)
	return &KeyRead{File: mf.file, Line: line, Name: name, Key: f.Key, Default: def}, "", ""
}

// keyStatement is the byte span of the statement that holds the key literal: the assignment the key is read in, else
// the statement span of the key's line (the line itself when the file shows no call or assignment around it).
func (mv *mountVerifier) keyStatement(cf *lexis.File, ki int, as *lexis.Assign) (int, int) {
	if as != nil {
		return as.ExprOff, as.ExprOff + len(as.Expr)
	}
	return mv.statementSpan(cf, cf.Toks[ki].Line)
}

// keyDefault finds the literal default of the read whose key literal is the token ki. It looks only inside the
// statement that holds the key (spec W12f F3): a literal after the key (see defaultAfter) or the one written in front of
// it that a lexicon operator (values.default_ops_before) hands the read to (`orElse "/d" <| read "KEY"`), or the
// sibling argument right before the key. Two different candidates give no default: two is returned.
func (mv *mountVerifier) keyDefault(cf *lexis.File, ki int, as *lexis.Assign) (def string, two []string, ok bool) {
	lo, hi := mv.keyStatement(cf, ki, as)
	after, hasAfter := mv.defaultAfter(cf, ki, as, hi)
	before, hasBefore := mv.defaultBefore(cf, ki, lo)
	switch {
	case hasAfter && hasBefore && after != before:
		// `read("section", "KEY", "/d")`: of two literals next to the key, the one written as a rooted path is the
		// default and the other names where the key lives; two rooted paths, or none, choose nothing
		if a, b := strings.HasPrefix(after, "/"), strings.HasPrefix(before, "/"); a != b {
			if a {
				return after, nil, true
			}
			return before, nil, true
		}
		return "", []string{before, after}, false
	case hasAfter:
		return after, nil, true
	case hasBefore:
		return before, nil, true
	}
	return "", nil, false
}

// defaultAfter finds the literal default of the read whose key literal is the token ki: the next string literal of
// the same statement (it ends at the byte hi), as a sibling argument of the key, an argument of a call chained on the
// read, or the operand of a fallback operator (lexicon values.default_ops).
func (mv *mountVerifier) defaultAfter(cf *lexis.File, ki int, as *lexis.Assign, hi int) (string, bool) {
	toks := cf.Toks
	lx := mv.g.lex()
	depth := 1 // inside the pair that holds the key
	prev := toks[ki]
	for k := ki + 1; k < len(toks); k++ {
		t := toks[k]
		if t.Off >= hi {
			return "", false
		}
		if t.Kind == lexis.Punct {
			switch t.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
				if depth < 0 {
					return "", false
				}
			case ",", ";":
				if depth == 0 {
					return "", false
				}
			}
		}
		if depth == 0 && t.Line > prev.Line && !(t.Kind == lexis.Op || t.Kind == lexis.Punct && t.Text == ".") {
			return "", false
		}
		if t.Kind == lexis.Str && t.Str >= 0 && t.Str < len(cf.Strs) {
			s := cf.Strs[t.Str]
			if s.HasInterp() {
				return "", false
			}
			switch {
			case depth >= 1:
				return s.Value(), true
			case lx.ValueWord("default_ops", prev.Text):
				return s.Value(), true
			}
			return "", false
		}
		prev = t
	}
	return "", false
}

// defaultBefore finds the literal default written in front of the key inside its statement (it starts at the byte lo):
//   - the sibling argument right before the key in the same pair: `read("/d", "KEY")`;
//   - a literal that a function takes and a lexicon operator (values.default_ops_before) hands the read to:
//     `orElse "/d" <| read "KEY"`, `fromMaybe "/d" <$> read "KEY"` (the literal sits between the function's name and
//     the operator, the read's own name and the key follow the operator).
func (mv *mountVerifier) defaultBefore(cf *lexis.File, ki int, lo int) (string, bool) {
	toks := cf.Toks
	lx := mv.g.lex()
	lit := func(k int) (string, bool) {
		if k < 0 || toks[k].Off < lo || toks[k].Kind != lexis.Str || toks[k].Str < 0 || toks[k].Str >= len(cf.Strs) {
			return "", false
		}
		s := cf.Strs[toks[k].Str]
		if s.HasInterp() {
			return "", false
		}
		return s.Value(), true
	}
	if ki >= 2 && toks[ki-1].Kind == lexis.Punct && toks[ki-1].Text == "," {
		if v, ok := lit(ki - 2); ok {
			return v, true
		}
	}
	j := ki - 1
	if j >= 0 && toks[j].Kind == lexis.Punct && toks[j].Text == "(" {
		j-- // the key is the argument of the call named in front of the pair
	}
	// the read's own name chain, then the operator, then the literal and the function that takes it
	chain := j + 1
	for j >= 0 && toks[j].Off >= lo && (isNameTok(toks[j]) || mv.chainLink(lx, cf.Family, toks[j])) {
		chain = j
		j--
	}
	if chain == j+1 && chain >= ki {
		return "", false // no name in front of the key: nothing hands a read on
	}
	opEnd := toks[chain].Off
	for j >= 0 && toks[j].Off >= lo && toks[j].Kind != lexis.Str && !isNameTok(toks[j]) {
		j--
	}
	if j < 1 || toks[j].Off < lo || toks[j].Kind != lexis.Str || !isNameTok(toks[j-1]) || toks[j-1].Off < lo {
		return "", false
	}
	op := strings.TrimSpace(string(cf.Src[toks[j].Off+len(toks[j].Text) : opEnd]))
	if !lx.ValueWord("default_ops_before", op) {
		return "", false
	}
	return lit(j)
}

// isNameTok says a token is a name: an identifier that starts with a letter or an underscore.
func isNameTok(t lexis.Tok) bool {
	if t.Kind != lexis.Ident || t.Text == "" {
		return false
	}
	r := []rune(t.Text)[0]
	return r == '_' || unicode.IsLetter(r)
}

// chainLink says a token joins the segments of a name chain: a reference separator of the file's family, or a mark the
// lexicon lists as part of a chain without being a separator (values.chain_links: `?.`, `!`).
func (mv *mountVerifier) chainLink(lx *lexicon.Lexicon, fam lexis.Family, t lexis.Tok) bool {
	if t.Kind != lexis.Punct && t.Kind != lexis.Op {
		return false
	}
	syn, _ := lx.Syntax(fam)
	for _, sep := range syn.RefSeparators {
		if t.Text == sep {
			return true
		}
	}
	return lx.ValueWord("chain_links", t.Text)
}

// keyAssignedName is the name the statement assigns the read to: the name of the assignment, else a field written
// `name: read(..)` / `name = read(..)` in front of the chain that holds the key. The links of the chain are the
// family's reference separators and the lexicon's values.chain_links.
func (mv *mountVerifier) keyAssignedName(cf *lexis.File, ki int, as *lexis.Assign) (string, int) {
	if as != nil && as.Name != "" {
		return as.Name, as.Line
	}
	toks := cf.Toks
	lx := mv.g.lex()
	// the pair that holds the key, then the chain in front of it
	open, depth := -1, 0
	for k := ki - 1; k >= 0; k-- {
		t := toks[k]
		if t.Kind != lexis.Punct {
			continue
		}
		switch t.Text {
		case ")", "]", "}":
			depth++
		case "(", "[", "{":
			if depth == 0 {
				open = k
			} else {
				depth--
			}
		}
		if open >= 0 {
			break
		}
	}
	if open < 1 {
		return "", 0
	}
	k := open - 1
	for k >= 0 {
		t := toks[k]
		if t.Kind == lexis.Ident || mv.chainLink(lx, cf.Family, t) {
			k--
			continue
		}
		break
	}
	if k >= 1 && (toks[k].Kind == lexis.Punct || toks[k].Kind == lexis.Op) && (toks[k].Text == ":" || toks[k].Text == "=") && toks[k-1].Kind == lexis.Ident {
		return toks[k-1].Text, toks[k-1].Line
	}
	return "", 0
}

// chainHead moves the start of a statement span to the head of the call chain that starts there: a key read chained on
// (`read(key).fallback(default)`) is written in the receiver, in front of the call the span begins with.
func (mv *mountVerifier) chainHead(cf *lexis.File, so int) int {
	for n := 0; n < 32; n++ {
		moved := false
		for _, c := range cf.Calls {
			if !c.Decl && c.Chained && c.Off == so && c.Recv >= 0 && c.Recv < len(cf.Calls) && cf.Calls[c.Recv].Off < so {
				so, moved = cf.Calls[c.Recv].Off, true
				break
			}
		}
		if !moved {
			break
		}
	}
	return so
}
