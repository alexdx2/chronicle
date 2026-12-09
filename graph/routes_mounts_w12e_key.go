package graph

import (
	"strings"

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
	kr, krWhy := mv.keyReadOf(mf, cf, as)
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
		return fail(CodePrefixUnverified, krWhy)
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

// keyReadOf reads the statement that holds the key as a string literal: the target must be the literal default that
// follows the key in the same statement. A nil read with a reason says the statement reads the key and the default is
// another, a host address, or missing; both nil: the line shows the key as no string literal.
func (mv *mountVerifier) keyReadOf(mf mountFact, cf *lexis.File, as *lexis.Assign) (*KeyRead, string) {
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
		return nil, ""
	}
	def, ok := mv.defaultAfter(cf, ki, as)
	if !ok {
		return nil, "the statement shows no literal default after the key " + f.Key
	}
	if strings.Contains(def, "://") || strings.ContainsAny(def, " \t") || def == "" {
		return nil, "the default of " + f.Key + " is " + shortText(def, 40) + ": no path"
	}
	if normalizeMountTarget(def) != normalizeMountTarget(f.Target) {
		return nil, "code says " + normalizeMountTarget(def)
	}
	name, line := keyAssignedName(cf, ki, as)
	return &KeyRead{File: mf.file, Line: line, Name: name, Key: f.Key, Default: def}, ""
}

// defaultAfter finds the literal default of the read whose key literal is the token ki: the next string literal of
// the same statement, as a sibling argument of the key, an argument of a call chained on the read, or the operand of a
// fallback operator (lexicon values.default_ops).
func (mv *mountVerifier) defaultAfter(cf *lexis.File, ki int, as *lexis.Assign) (string, bool) {
	toks := cf.Toks
	lx := mv.g.lex()
	depth := 1 // inside the pair that holds the key
	prev := toks[ki]
	for k := ki + 1; k < len(toks); k++ {
		t := toks[k]
		if as != nil && t.Off >= as.ExprOff+len(as.Expr) {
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

// keyAssignedName is the name the statement assigns the read to: the name of the assignment, else a field written
// `name: read(..)` / `name = read(..)` in front of the chain that holds the key.
func keyAssignedName(cf *lexis.File, ki int, as *lexis.Assign) (string, int) {
	if as != nil && as.Name != "" {
		return as.Name, as.Line
	}
	toks := cf.Toks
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
		if t.Kind == lexis.Ident || t.Kind == lexis.Punct && (t.Text == "." || t.Text == "!") || t.Kind == lexis.Op && (t.Text == "::" || t.Text == "->" || t.Text == "?.") {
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
