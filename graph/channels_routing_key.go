package graph

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Channels named by a routing key (spec W11 B4). A model produces/consumes claim names the container a call is given
// (a named container of messages); the same call passes the key the messages are routed or bound by, and the channel is that
// key. The claim is renamed to the key when the call shows it: a keyword argument whose name holds a role word, a
// parameter of a repository function with a role word, a positional argument beside the container whose name holds
// one, or a position the lexicon gives for the client (channels.positional). Nothing here names a client or a
// broker: the role words, the wildcards and the positions are rows of the lexicon.

// keyOutcome is what one container call says about the key.
type keyOutcome struct {
	kind  string // value | wildcard | unresolved | norole
	value string
	expr  string
}

type keyCall struct {
	call lexis.Call
	// pos is the position of the container among the positional arguments, -1 when the container is the receiver
	// (a value made once from the container call) or the argument is named.
	pos   int
	idx   int // the index of the container among all arguments, -1 when the container is the receiver
	value string
	role  string // produce | consume: what the claim is
}

var (
	keyNameRe   = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*$`)
	keyNumberRe = regexp.MustCompile(`^[+-]?\d[\d_.]*$`)
)

// isNameExpr says text is a name written the way the file's family writes one: words joined by the family's reference
// separators, behind the leaders it allows (`a.b`, `a::b`, `$a->b`, `@a`). A literal word of the language is no name.
func (g *Graph) isNameExpr(cf *lexis.File, text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || g.lex().LiteralWord(text) {
		return false
	}
	if syn, ok := g.lex().Syntax(cf.Family); ok {
		for changed := true; changed; {
			changed = false
			for _, l := range syn.RefLeaders {
				if l != "" && strings.HasPrefix(text, l) && len(text) > len(l) {
					text, changed = text[len(l):], true
				}
			}
		}
		for _, sep := range syn.RefSeparators {
			if sep != "." {
				text = strings.ReplaceAll(text, sep, ".")
			}
		}
	}
	return keyNameRe.MatchString(text)
}

// callRole is what the name of a callee says it does: produce (a publish), consume (a bind), or "" for neither or both.
func callRole(name string, lx *lexicon.Lexicon) string {
	role := ""
	for _, w := range identWords(name) {
		for _, p := range lx.Channels.ProduceWords {
			if strings.EqualFold(w, p) {
				if role == "consume" {
					return ""
				}
				role = "produce"
			}
		}
		for _, c := range lx.Channels.ConsumeWords {
			if strings.EqualFold(w, c) {
				if role == "produce" {
					return ""
				}
				role = "consume"
			}
		}
	}
	return role
}

// factRole is the role a claim's kind has in a call.
func factRole(kind string) string {
	if kind == "consumes" {
		return "consume"
	}
	return "produce"
}

// transportKeyed says the claim's transport is one a routing key names the channel of.
func transportKeyed(transport string, lx *lexicon.Lexicon) bool {
	for _, t := range lx.Channels.KeyedTransports {
		if strings.EqualFold(strings.TrimSpace(transport), t) {
			return true
		}
	}
	return false
}

// routingKeyFacts renames the channel claims of the files whose call shows the routing key. It runs on the model's
// claims after the rename tables (a table row that names the claim stands) and before the channel resolution; a
// claim with several keys becomes one claim per key.
func (g *Graph) routingKeyFacts(files []fileFacts) []fileFacts {
	c := g.domainConfig
	if c == nil {
		return files
	}
	lx := g.lex()
	for i := range files {
		fp := files[i].filePath
		var cf *lexis.File
		loaded := false
		var out []Fact
		changed := false
		for _, f := range files[i].facts {
			if f.Kind != "produces" && f.Kind != "consumes" || f.Origin == configUseOrigin || f.Origin == depsOrigin ||
				strings.TrimSpace(f.To) == "" || strings.EqualFold(f.Transport, "local") || !transportKeyed(f.Transport, lx) || g.renamedByTable(fp, f.To) {
				out = append(out, f)
				continue
			}
			if !loaded {
				cf, loaded = g.codeFile(fp), true
			}
			if cf == nil || !cf.Known() {
				out = append(out, f)
				continue
			}
			repl, ok := g.routingKeyRename(fp, cf, f, lx)
			if !ok {
				out = append(out, f)
				continue
			}
			changed = true
			out = append(out, repl...)
		}
		if changed {
			files[i].facts = out
		}
	}
	return files
}

// renamedByTable says a rename table row names the claim.
func (g *Graph) renamedByTable(fp, name string) bool {
	for _, r := range g.domainConfig.ChannelRenames {
		if (r.From == name) && (r.Scope == "" || r.Scope == fp) {
			return true
		}
	}
	return false
}

// routingKeyRename finds the keys of the calls that take the claimed name; ok is false when the claim stays as it is.
func (g *Graph) routingKeyRename(fp string, cf *lexis.File, f Fact, lx *lexicon.Lexicon) ([]Fact, bool) {
	claim := strings.Trim(strings.TrimSpace(f.To), "\"'`")
	roles := lx.Channels.KeyRoleWords
	if len(roles) == 0 {
		return nil, false
	}
	var outcomes []keyOutcome
	seen := map[string]bool{}
	for ci, call := range cf.Calls {
		if call.Decl {
			continue
		}
		if r := callRole(call.Name(), lx); r != "" && r != factRole(f.Kind) {
			continue // a bind names the key of a consumed channel, a publish that of a produced one
		}
		pos, idx, val := g.containerArg(fp, cf, call, claim, f.To)
		if idx < 0 {
			continue
		}
		kc := keyCall{call: call, pos: pos, idx: idx, value: val, role: factRole(f.Kind)}
		for _, o := range g.callKeys(fp, cf, kc, lx) {
			if k := o.kind + "\x00" + o.value + "\x00" + o.expr; !seen[k] {
				seen[k] = true
				outcomes = append(outcomes, o)
			}
		}
		// calls on a value made once, in the same function, from the container call
		for _, hop := range g.hopCalls(cf, ci) {
			if r := callRole(hop.Name(), lx); r != "" && r != factRole(f.Kind) {
				continue
			}
			hk := keyCall{call: hop, pos: -1, idx: -1, value: val, role: factRole(f.Kind)}
			for _, o := range g.callKeys(fp, cf, hk, lx) {
				if k := o.kind + "\x00" + o.value + "\x00" + o.expr; !seen[k] {
					seen[k] = true
					outcomes = append(outcomes, o)
				}
			}
		}
	}
	if len(outcomes) == 0 {
		return nil, false
	}
	var keys []string
	keep := false
	done := map[string]bool{}
	row := func(outcome, code, why string) {
		g.ledger.AddOnce(Disposition{File: fp, Line: f.Line, Kind: f.Kind, Origin: originOf(f), Stage: StagePrecision,
			Raw: rawFact(f), Outcome: outcome, Code: code, Detail: claim + ": " + why})
	}
	for _, o := range outcomes {
		switch o.kind {
		case "value":
			keys = append(keys, o.value)
		case "wildcard":
			keep = true
			if !done[CodeChKeyWildcard] {
				done[CodeChKeyWildcard] = true
				row(OutcomeKept, CodeChKeyWildcard, "the key "+o.value+" matches any name; the claimed name stays")
			}
		case "unresolved":
			keep = true
			if !done[CodeChKeyUnresolved] {
				done[CodeChKeyUnresolved] = true
				row(OutcomeKept, CodeChKeyUnresolved, "the key "+o.expr+" resolves to no value; the claimed name stays")
			}
		case "norole":
			keep = true
			if !done[CodeChKeyNoRole] {
				done[CodeChKeyNoRole] = true
				row(OutcomeKept, CodeChKeyNoRole, "the call passes another name ("+o.expr+") that is no routing key; the claimed name stays")
			}
		}
	}
	if len(keys) == 0 {
		return nil, false
	}
	sort.Strings(keys)
	var uniq []string
	for _, k := range keys {
		if len(uniq) == 0 || uniq[len(uniq)-1] != k {
			uniq = append(uniq, k)
		}
	}
	row(OutcomeRewritten, CodeChRoutingKey, "is routed by "+strings.Join(uniq, ", "))
	var out []Fact
	for _, k := range uniq {
		nf := f
		nf.To = k
		out = append(out, nf)
	}
	if keep {
		out = append(out, f)
	}
	return out, true
}

// containerArg finds the argument of a call that holds the claimed name: its position among the positional
// arguments (-1 for a named one), its index among all, and the value it has.
func (g *Graph) containerArg(fp string, cf *lexis.File, call lexis.Call, claim, written string) (pos, idx int, val string) {
	k := 0
	for i, a := range call.Args {
		p := -1
		if a.Name == "" {
			p = k
			k++
		}
		if v, ok := g.argName(fp, cf, call, a); ok && v == claim {
			return p, i, v
		}
		if argText(a) == strings.TrimSpace(written) {
			return p, i, claim
		}
	}
	return -1, -1, ""
}

// argText is the value of an argument as written, without the keyword that names it.
func argText(a lexis.Arg) string {
	t := strings.TrimSpace(a.Text)
	if a.Name != "" {
		t = strings.TrimSpace(strings.TrimPrefix(t, a.Name))
		t = strings.TrimSpace(strings.TrimLeft(t, "=:"))
	}
	return t
}

// argName reads an argument as a name: a string literal, or a name the value resolver gives a string literal or a
// configuration key. An object, a list, a number or a boolean is no name.
func (g *Graph) argName(fp string, cf *lexis.File, call lexis.Call, a lexis.Arg) (string, bool) {
	if a.Str >= 0 && a.Str < len(cf.Strs) && !cf.Strs[a.Str].HasInterp() {
		return cf.Strs[a.Str].Value(), true
	}
	t := argText(a)
	if !g.isNameExpr(cf, t) || keyNumberRe.MatchString(t) {
		return "", false
	}
	v, kind := g.valueOfName(fp, t, call.Line)
	if kind == "value" {
		return v, true
	}
	return "", false
}

// valueOfName: value (a literal the evaluator reads, or a configuration entry that holds a channel), or unresolved.
func (g *Graph) valueOfName(fp, text string, line int) (string, string) {
	val := g.resolver().Resolve(fp, text, line)
	if val.Known() {
		lit := true
		for _, p := range val.Parts {
			lit = lit && p.Kind == PartLit
		}
		if lit {
			return val.Canonical(), "value"
		}
	}
	if g.domainConfig != nil {
		if name, e := g.channelNameAndSource(fp, text); e != nil && name != "" && name != text {
			return name, "value"
		}
	}
	return "", "unresolved"
}

// hopCalls lists the calls made on a value that was made once, in the same function, from the call ci.
func (g *Graph) hopCalls(cf *lexis.File, ci int) []lexis.Call {
	src := cf.Calls[ci]
	var out []lexis.Call
	for _, a := range cf.Assigns {
		if a.Recv != "" || a.Name == "" || a.ExprOff < src.Off || a.ExprOff >= src.End {
			continue
		}
		n := 0
		for _, b := range cf.Assigns {
			if b.Name == a.Name && b.Recv == "" && b.Scope == a.Scope {
				n++
			}
		}
		if n != 1 {
			continue
		}
		for _, c := range cf.Calls {
			if !c.Decl && len(c.Callee) >= 2 && c.Callee[0] == a.Name && scopeWithin(cf, c.Scope, a.Scope) && c.Off != src.Off {
				out = append(out, c)
			}
		}
	}
	return out
}

func scopeWithin(cf *lexis.File, inner, outer int) bool {
	for s := inner; s >= 0 && s < len(cf.Scopes); s = cf.Scopes[s].Parent {
		if s == outer {
			return true
		}
		if s == 0 {
			break
		}
	}
	return false
}

// callKeys says what a call shows about the key: by the first rule that applies.
func (g *Graph) callKeys(fp string, cf *lexis.File, kc keyCall, lx *lexicon.Lexicon) []keyOutcome {
	call := kc.call
	roles := lx.Channels.KeyRoleWords
	// R1: a keyword argument whose name holds a role word
	for i, a := range call.Args {
		if a.Name != "" && i != kc.idx && hasRoleWord(a.Name, roles) {
			if o, ok := g.classifyKey(fp, cf, call, a, kc.value, lx); ok {
				return o
			}
			return nil
		}
	}
	var positional []int
	for i, a := range call.Args {
		if a.Name == "" {
			positional = append(positional, i)
		}
	}
	// R2: a parameter, at that position, of a function the repository declares and this call binds to
	if g.domainConfig != nil && g.domainConfig.Code != nil {
		for _, d := range g.domainConfig.Code.FuncsNamed(call.Name()) {
			if !g.calleeBoundTo(fp, cf, call, d) {
				continue
			}
			params := d.Params
			if len(params) > 0 && lx.IsSelfWord(params[0]) {
				params = params[1:]
			}
			for k, ai := range positional {
				if ai != kc.idx && k < len(params) && hasRoleWord(params[k], roles) {
					if o, ok := g.classifyKey(fp, cf, call, call.Args[ai], kc.value, lx); ok {
						return o
					}
					return nil
				}
			}
		}
	}
	// R3: a positional argument beside the container whose name holds a role word
	if kc.pos >= 0 {
		for _, k := range []int{kc.pos - 1, kc.pos + 1} {
			if k < 0 || k >= len(positional) {
				continue
			}
			a := call.Args[positional[k]]
			if t := argText(a); g.isNameExpr(cf, t) && hasRoleWord(t, roles) {
				if o, ok := g.classifyKey(fp, cf, call, a, kc.value, lx); ok {
					return o
				}
				return nil
			}
		}
	}
	// R4: the position the lexicon gives for the client
	for _, row := range lx.Channels.Positional {
		if row.Callee != call.Name() || !g.rowImports(cf, row) || len(call.Args) < row.MinArgs {
			continue
		}
		if row.Role != "" && kc.role != "" && row.Role != kc.role {
			continue
		}
		if row.Container != nil && *row.Container != kc.pos {
			continue
		}
		k := -1
		if row.Key == "next" {
			if kc.pos >= 0 {
				k = kc.pos + 1
			}
		} else if n, err := strconv.Atoi(row.Key); err == nil {
			k = n
		}
		if k < 0 || k >= len(positional) {
			continue
		}
		a := call.Args[positional[k]]
		if v, ok := g.argName(fp, cf, call, a); ok {
			if v == kc.value {
				return nil
			}
			return keyOfValue(v, a, lx)
		}
		return nil
	}
	// another name the call passes, and no role for it
	for i, a := range call.Args {
		if i == kc.idx {
			continue
		}
		if v, ok := g.argName(fp, cf, call, a); ok && v != "" && v != kc.value {
			return []keyOutcome{{kind: "norole", expr: argText(a)}}
		}
	}
	return nil
}

// rowImports: a row with imports counts only in a file with an import path that holds one of them.
func (g *Graph) rowImports(cf *lexis.File, row lexicon.PositionalRow) bool {
	if len(row.Imports) == 0 {
		return true
	}
	for _, im := range cf.Imports {
		for _, w := range row.Imports {
			if strings.Contains(im.Path, w) {
				return true
			}
		}
	}
	return false
}

// classifyKey reads the argument the call gives as the key.
func (g *Graph) classifyKey(fp string, cf *lexis.File, call lexis.Call, a lexis.Arg, container string, lx *lexicon.Lexicon) ([]keyOutcome, bool) {
	t := argText(a)
	switch {
	case t == "", strings.HasPrefix(t, "{"), strings.HasPrefix(t, "["), keyNumberRe.MatchString(t), lx.LiteralWord(t):
		return nil, false // an object, a list, a number or a boolean is no key
	}
	if v, ok := g.argName(fp, cf, call, a); ok {
		if v == container {
			return nil, true
		}
		return keyOfValue(v, a, lx), true
	}
	return []keyOutcome{{kind: "unresolved", expr: t}}, true
}

func keyOfValue(v string, a lexis.Arg, lx *lexicon.Lexicon) []keyOutcome {
	if strings.TrimSpace(v) == "" {
		return nil // empty or absent: the container is addressed without a key
	}
	wild := map[string]bool{}
	for _, w := range lx.Channels.KeyWildcards {
		wild[w] = true
	}
	only := true
	for _, seg := range strings.Split(v, ".") {
		if !wild[seg] {
			only = false
		}
	}
	if only {
		return []keyOutcome{{kind: "wildcard", value: v}}
	}
	return []keyOutcome{{kind: "value", value: v}}
}

// hasRoleWord says an identifier (snake_case, camelCase, dotted) holds one of the role words as a word.
func hasRoleWord(ident string, roles []string) bool {
	for _, w := range identWords(ident) {
		for _, r := range roles {
			if strings.EqualFold(w, r) {
				return true
			}
		}
	}
	return false
}

func identWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && len(cur) > 0 && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

// calleeBoundTo says a call reaches the declaration d and not another function of the same name: the declaration is in
// the file of the call (a bare call, or a method called through the receiver word of the family), or the name the call
// starts with is bound by an import of the file d stands in.
func (g *Graph) calleeBoundTo(fp string, cf *lexis.File, call lexis.Call, d CodeFunc) bool {
	if len(call.Callee) == 0 {
		return false
	}
	root := call.Callee[0]
	if d.File == fp {
		return len(call.Callee) == 1 || d.Class != "" && g.lex().IsSelfWord(root)
	}
	if g.domainConfig == nil || g.domainConfig.Code == nil {
		return false
	}
	for _, im := range cf.Imports {
		bound := false
		for _, b := range im.Bound {
			bound = bound || b == root
		}
		if !bound {
			continue
		}
		for _, f := range g.domainConfig.Code.ResolveImport(fp, im.Path) {
			if f == d.File {
				return true
			}
		}
	}
	return false
}
