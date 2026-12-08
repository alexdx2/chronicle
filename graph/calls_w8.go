package graph

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Request objects and flow sinks (spec W8 K1, K2): a call is a request sink because of what flows
// into it, not because of its name.
//
//   - K1: a value built by a construction or a builder chain whose links or option keys hold an
//     address (`url_keys`) and a verb is a request object. Any call that receives it, or the call
//     a chain ends in, is the sink; the construction line is never a call.
//   - K2: a call of code that is not in the repository that takes an address with a resolved base
//     as a whole argument and whose result is used is a sink (W8-CALL-FLOW-SINK).

// w8Sinks is what the K1 pre-pass of one file found.
type w8Sinks struct {
	sinks    map[int]*CallSite // call index -> the sink it is
	skip     map[int]bool      // calls of a chain a sink ends (not sinks themselves)
	excluded []span            // byte ranges that build a request object: no call there
	baseLns  map[int]bool      // construction lines of request objects that have a sink
}

func (w *w8Sinks) isExcluded(off int) bool {
	for _, s := range w.excluded {
		if off >= s.a && off < s.b {
			return true
		}
	}
	return false
}

// reqParts is what a request object's expression says.
type reqParts struct {
	url, method string
	line        int
}

func (r reqParts) ok() bool { return r.url != "" && r.method != "" }

// requestParts reads the links and keys of one expression: a call named like an address key, a call
// named like a verb, an option object or keyword argument holding either.
func requestParts(file string, expr string, lx *lexicon.Lexicon) reqParts {
	var out reqParts
	t := strings.TrimSpace(expr)
	for _, p := range kvPairs(t) {
		if lx.CallWord("url_keys", p.Key) && out.url == "" {
			out.url = p.Val
		}
		if lx.CallWord("method_keys", p.Key) && out.method == "" {
			out.method = methodOfText(p.Val)
		}
	}
	if !strings.ContainsAny(t, "(") {
		return out
	}
	f := lexis.Scan(file, []byte(t), lx)
	if f == nil || !f.Known() {
		return out
	}
	for _, c := range f.Calls {
		if c.Decl {
			continue
		}
		name := c.Name()
		if v := lx.VerbOf(name); v != "" && out.method == "" {
			out.method = v
		}
		if lx.CallWord("method_keys", name) && len(c.Args) > 0 && out.method == "" {
			out.method = methodOfText(c.Args[0].Text)
		}
		if lx.CallWord("url_keys", name) && len(c.Args) > 0 && out.url == "" && c.Args[0].Name == "" {
			out.url = c.Args[0].Text
		}
		for _, a := range c.Args {
			if a.Name != "" {
				switch {
				case lx.CallWord("url_keys", a.Name) && out.url == "":
					out.url = argValueText(a)
				case lx.CallWord("method_keys", a.Name) && out.method == "":
					out.method = methodOfText(argValueText(a))
				}
				continue
			}
			for _, p := range kvPairs(a.Text) {
				switch {
				case lx.CallWord("url_keys", p.Key) && out.url == "":
					out.url = p.Val
				case lx.CallWord("method_keys", p.Key) && out.method == "":
					out.method = methodOfText(p.Val)
				}
			}
		}
	}
	return out
}

// plainName says a text is a name, possibly on the implicit receiver of the family (`this.base`, `self.base`, `@base`).
func plainName(lx *lexicon.Lexicon, t string) bool {
	return lx.Pattern("plain_name", func() string {
		return `^(?:` + lexicon.Alt(lx.SelfWordsAll()) + `\.|@)?[A-Za-z_$][\w$]*$`
	}).MatchString(t)
}

// requestObjectOf says an argument is a request object: the expression itself builds one, or the
// name it is holds the result of one (a construction, plus property assignments on it and the
// assignments of an initializer block).
func (g *Graph) requestObjectOf(fs *fileSites, a lexis.Arg, c lexis.Call, lx *lexicon.Lexicon) (reqParts, span, bool) {
	f := fs.f
	text := strings.TrimSpace(a.Text)
	if text == "" || a.Fn || isLambda(text) {
		return reqParts{}, span{}, false
	}
	if !plainName(lx, text) {
		if !mayBeRequest(text, lx) || holdsFunctionValue(f, text) {
			return reqParts{}, span{}, false
		}
		if p := requestParts(fs.file, text, lx); p.ok() {
			p.line = c.Line
			return p, span{a.Off, a.End}, true
		}
		return reqParts{}, span{}, false
	}
	name := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(text, "this."), "self."), "@")
	var def *lexis.Assign
	fs.indexAssigns()
	for _, i := range fs.assignsByName[name] {
		as := &f.Assigns[i]
		if as.Name != name || as.Kind == "member" && as.Recv != "" || as.Line > c.Line || as.Expr == "" {
			continue
		}
		if as.Recv == "" && !within(f, c.Scope, as.Scope) {
			continue
		}
		if def == nil || as.Line >= def.Line {
			def = as
		}
	}
	if def == nil {
		return reqParts{}, span{}, false
	}
	if !mayBeRequest(def.Expr, lx) && !fs.memberRoots[name] || holdsFunctionValue(f, def.Expr) {
		return reqParts{}, span{}, false
	}
	parts := requestParts(fs.file, def.Expr, lx)
	rng := span{def.ExprOff, def.ExprOff + len(def.Expr)}
	for i := range f.Assigns {
		as := &f.Assigns[i]
		if as == def {
			continue
		}
		inside := as.ExprOff >= rng.a && as.ExprOff < rng.b
		onObject := as.Root == name && (as.Recv != "" || as.Kind == "member") && as.Line >= def.Line && as.Line <= c.Line
		if !inside && !onObject {
			continue
		}
		switch {
		case lx.CallWord("url_keys", as.Name) && parts.url == "":
			parts.url = as.Expr
		case lx.CallWord("method_keys", as.Name) && parts.method == "":
			parts.method = methodOfText(as.Expr)
		}
	}
	if !parts.ok() {
		return reqParts{}, span{}, false
	}
	parts.line = def.Line
	return parts, rng, true
}

// requestObjects is the K1 pre-pass of a file.
func (g *Graph) requestObjects(fs *fileSites, res *Resolver) *w8Sinks {
	w := &w8Sinks{sinks: map[int]*CallSite{}, skip: map[int]bool{}, baseLns: map[int]bool{}}
	f := fs.f
	lx := g.lex()
	routeLns := g.routeSiteLines(fs.file)
	for ci, c := range f.Calls {
		if c.Decl || c.Off < 0 || c.Off >= len(f.Mask) || f.Mask[c.Off] || inTestScope(f, c.Scope, lx) {
			continue
		}
		if routeLns[c.Line] {
			continue // the route pass holds this call as a registration: its object is a route, not a request
		}
		for _, a := range c.Args {
			parts, rng, ok := g.requestObjectOf(fs, a, c, lx)
			if !ok {
				continue
			}
			// the call a chain ends in is the sink: `client.newCall(req).execute()`
			end := ci
			for {
				next := -1
				for j := range f.Calls {
					if f.Calls[j].Recv == end && !f.Calls[j].Decl {
						next = j
					}
				}
				if next < 0 {
					break
				}
				w.skip[end] = true
				end = next
			}
			ec := f.Calls[end]
			site := &CallSite{File: fs.file, Line: ec.Line, Kind: "sink", Method: parts.method, Scope: c.Scope, Text: clipText(lineText(f, ec.Line))}
			site.Func, site.Params = enclosingFunc(f, c.Scope)
			if fn := funcScopeOf(f, c.Scope); fn >= 0 {
				res.holdParams.file, res.holdParams.scope, res.holdParams.on = fs.file, fn, true
			}
			v := res.Resolve(fs.file, unwrapURL(parts.url), parts.line)
			res.holdParams.on = false
			site.URL = g.fillParamMembers(res, fs, ec, v)
			if got := g.finishSite(fs, site, ec, false, parts.url); got != nil {
				got.BaseFile, got.BaseLine = fs.file, parts.line
				w.sinks[end] = got
				w.baseLns[parts.line] = true
				w.excluded = append(w.excluded, rng)
				g.noteValueNotes(fs.file, ec.Line, got.URL)
			}
			break
		}
	}
	return w
}

// noteValueNotes writes the W8 notes of a value (a key no table has an entry for) into the ledger.
func (g *Graph) noteValueNotes(file string, line int, v Value) {
	done := map[string]bool{}
	for _, n := range v.Notes {
		if n.Code != CodeValNoEntry || done[n.Detail] {
			continue
		}
		done[n.Detail] = true
		g.note(Disposition{File: file, Line: line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeRewritten, Code: n.Code, Detail: n.Detail})
	}
}

// flowSink is K2: a call of code outside the repository that takes an address with a resolved base
// as a whole argument and whose result is used.
func (g *Graph) flowSink(fs *fileSites, ci int, c lexis.Call, res *Resolver) *CallSite {
	f := fs.f
	lx := g.lex()
	name := c.Name()
	if c.Decl || name == "" || len(c.Args) == 0 || fs.generated || inTestScope(f, c.Scope, lx) {
		return nil
	}
	if lx.VerbOf(name) != "" || len(lx.SinkOf(name)) > 0 || g.isBaseCall(c, lx) || lx.CallWord("link_calls", name) {
		return nil
	}
	if lx.ValueWord("transparent_calls", name) || lx.ValueWord("transparent_methods", name) || lx.ValueWord("replace_methods", name) ||
		lx.ValueWord("format_calls", name) || lx.ValueWord("path_appenders", name) || lx.ValueWord("env_calls", name) {
		return nil
	}
	if _, ok := lx.DottedSuffix("env_calls", c.Callee); ok {
		return nil
	}
	if _, ok := lx.DottedSuffix("format_calls", c.Callee); ok {
		return nil
	}
	idx := g.resolver().Index
	if len(idx.FuncsNamed(name)) > 0 || !g.externalCallee(fs, c) {
		return nil
	}
	if site := g.optionForward(fs, c, res); site != nil {
		return site
	}
	if !resultUsed(f, ci, c) {
		return nil
	}
	if g.resultFlowsOn(fs, c) {
		return nil
	}
	for ai, a := range c.Args {
		if a.Name != "" || a.Fn || isLambda(a.Text) || isObjectLiteral(a.Text) || a.Str >= 0 && len(a.Text) < 2 {
			continue
		}
		if ai > 0 && keyLiteralArg(f, c.Args[ai-1]) && methodOfText(c.Args[ai-1].Text) == "" {
			continue // a name and its value (a setter), not an address sent somewhere
		}
		if a.Str >= 0 && !strings.Contains(a.Text, "/") && methodOfText(a.Text) != "" {
			// a string that is a verb word is the method of the call, never its address (spec W10 C)
			g.note(Disposition{File: fs.file, Line: c.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeKept, Code: CodeCallVerbArg,
				Detail: name + " takes " + a.Text + " as its method: not the address"})
			continue
		}
		site := &CallSite{File: fs.file, Line: c.Line, Kind: "sink", Scope: c.Scope, Text: clipText(lineText(f, c.Line))}
		site.Func, site.Params = enclosingFunc(f, c.Scope)
		if fn := funcScopeOf(f, c.Scope); fn >= 0 {
			res.holdParams.file, res.holdParams.scope, res.holdParams.on = fs.file, fn, true
		}
		v := res.Resolve(fs.file, unwrapURL(a.Text), c.Line)
		res.holdParams.on = false
		if !flowAddress(v, site, g) {
			if v.Bound() {
				g.note(Disposition{File: fs.file, Line: c.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeCallFlowNotHTTP,
					Detail: name + " receives " + v.Canonical() + ", which no http(s) address of the repository backs: not a request"})
			}
			continue
		}
		site.URL = g.fillParamMembers(res, fs, c, v)
		got := g.finishSite(fs, site, c, false, a.Text)
		if got == nil || got.Kind == "opaque" {
			continue
		}
		g.note(Disposition{File: fs.file, Line: c.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeAdded, Code: CodeCallFlowSink,
			Detail: name + " is not defined in the repository, takes the address " + got.Target() + " and its result is used"})
		return got
	}
	return nil
}

// flowAddress says a value is an address a call outside the repository sends a request to: an
// http(s) literal, or an environment variable, config key or entry whose value the repository
// binds to an http(s) address (or a host). A connection string, a broker URL or a name nothing binds
// is not an address: such a call is no request.
func flowAddress(v Value, site *CallSite, g *Graph) bool {
	if v.Empty() || !v.Bound() && !hasIndex(v) {
		return false
	}
	for _, p := range v.Parts {
		if p.Kind == PartIndex && g.paramsOfFunc(site, Value{Parts: []Part{p}}) {
			return true // a keyed table the function's own parameter indexes: its callers pick the entry
		}
	}
	p := v.Parts[0]
	switch p.Kind {
	case PartEntry:
		return httpScheme(p.Text)
	case PartEnv, PartKey:
		if httpScheme(p.Default) {
			return true
		}
		cfg := g.domainConfig
		if cfg == nil {
			return false
		}
		if e, ok := cfg.lookup(site.File, p.Text); ok && httpScheme(e.URL) {
			return true
		}
		_, ok := cfg.hostValue(site.File, p.Text)
		return ok
	case PartLit:
		return httpScheme(v.Canonical())
	}
	return false
}

// httpScheme says an address starts with an http(s) or websocket scheme.
func httpScheme(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, sc := range []string{"http://", "https://", "ws://", "wss://"} {
		if strings.HasPrefix(s, sc) {
			return true
		}
	}
	return false
}

// externalCallee says the callee is code of another package: an imported name, a member of an
// import, or a method of a value built by one.
func (g *Graph) externalCallee(fs *fileSites, c lexis.Call) bool {
	f := fs.f
	head := c.Callee[0]
	if g.importedFromOutside(fs.file, f, head) {
		return true
	}
	if len(c.Callee) < 2 {
		return false
	}
	member := c.Callee[0]
	if isRecv(head) && len(c.Callee) >= 3 {
		member = c.Callee[1]
	}
	for _, a := range f.Assigns {
		if a.Name != member {
			continue
		}
		for _, w := range identRe.FindAllString(a.Expr, 3) {
			if g.constructWord(f, w) {
				continue
			}
			return g.importedFromOutside(fs.file, f, w)
		}
	}
	return false
}

// importedFromOutside says name is brought into the file by an import that names no file of the repository.
func (g *Graph) importedFromOutside(file string, f *lexis.File, name string) bool {
	idx := g.resolver().Index
	for _, im := range f.Imports {
		hit := false
		for _, n := range im.Names {
			if n == name {
				hit = true
			}
		}
		for alias := range im.As {
			if alias == name {
				hit = true
			}
		}
		if !hit {
			stem := path.Base(strings.TrimRight(im.Path, "/"))
			stem = strings.TrimSuffix(stem, path.Ext(stem))
			if i := strings.LastIndexAny(stem, ".:"); i >= 0 {
				stem = stem[i+1:]
			}
			hit = stem == name
		}
		if hit && len(idx.ResolveImport(file, im.Path)) == 0 {
			return true
		}
	}
	return false
}

// resultUsed says the call's value is used: returned, assigned, awaited, an arrow body, or chained on.
func resultUsed(f *lexis.File, ci int, c lexis.Call) bool {
	for j := range f.Calls {
		if f.Calls[j].Recv == ci && !f.Calls[j].Decl {
			return true
		}
	}
	src := f.MaskedBytes()
	i := c.Off - 1
	for i >= 0 && (src[i] == ' ' || src[i] == '\t') {
		i--
	}
	if i < 0 {
		return false
	}
	switch src[i] {
	case '=':
		return i == 0 || !strings.ContainsRune("=!<>", rune(src[i-1])) || src[i-1] == ':'
	case '>':
		return i > 0 && (src[i-1] == '=' || src[i-1] == '-')
	case '-':
		return false
	}
	j := i
	for j >= 0 && (src[j] == '_' || src[j] >= 'a' && src[j] <= 'z' || src[j] >= 'A' && src[j] <= 'Z') {
		j--
	}
	switch string(src[j+1 : i+1]) {
	case "return", "await", "yield":
		return true
	}
	return false
}

// resultFlowsOn says the call's result is assigned to a name that is later passed whole to another
// call: that call is where the address goes.
func (g *Graph) resultFlowsOn(fs *fileSites, c lexis.Call) bool {
	f := fs.f
	for _, a := range f.Assigns {
		if a.Line != c.Line || a.ExprOff > c.Off || a.ExprOff+len(a.Expr) < c.End || a.Name == "" {
			continue
		}
		re := regexp.MustCompile(`(^|[^\w$.])` + regexp.QuoteMeta(a.Name) + `([^\w$]|$)`)
		for oi := range f.Calls {
			o := &f.Calls[oi]
			if o.Off <= c.Off || o.Decl {
				continue
			}
			for _, oa := range o.Args {
				if re.MatchString(oa.Text) {
					return true
				}
			}
		}
	}
	return false
}

func hasIndex(v Value) bool {
	for _, p := range v.Parts {
		if p.Kind == PartIndex {
			return true
		}
	}
	return false
}

// reanchorClientClaim is K7: a model http_call claim that matches no site and is anchored on the
// declaration or construction of a value whose type is imported from outside the repository moves to
// the calls made on that value (in the same type or function) whose result is used; with no such call
// it is dropped. Never added without a claim.
func (g *Graph) reanchorClientClaim(file string, fs *fileSites, fact Fact, out []Fact) ([]Fact, bool) {
	f := fs.f
	if f == nil || fact.Kind != "http_call" || fact.Line <= 0 {
		return out, false
	}
	var decl *lexis.Assign
	for i := range f.Assigns {
		if f.Assigns[i].Line == fact.Line && f.Assigns[i].Name != "" && f.Assigns[i].Kind != "member" || f.Assigns[i].Line == fact.Line && f.Assigns[i].Kind == "member" && isRecv(f.Assigns[i].Recv) {
			decl = &f.Assigns[i]
			break
		}
	}
	if decl == nil {
		return out, false
	}
	imp := ""
	words := identRe.FindAllString(decl.Expr+" "+lineText(f, fact.Line), 12)
	for _, w := range words {
		if g.constructWord(f, w) || w == decl.Name {
			continue
		}
		if p := g.importPathOf(fs.file, f, w); p != "" {
			imp = p
			break
		}
	}
	if imp == "" {
		return out, false
	}
	target := strings.TrimSpace(fact.Target)
	if target == "" {
		target = packageNameOf(imp)
	}
	ts := typeScopeOf(f, decl.Scope)
	fn := funcScopeOf(f, decl.Scope)
	var made []Fact
	for ci, c := range f.Calls {
		if c.Decl || c.Line == decl.Line || len(c.Callee) < 2 || c.Callee[len(c.Callee)-2] != decl.Name {
			continue
		}
		if ts >= 0 && typeScopeOf(f, c.Scope) != ts || ts < 0 && fn >= 0 && !within(f, c.Scope, fn) {
			continue
		}
		if !resultUsed(f, ci, c) {
			continue
		}
		nf := fact
		nf.Line, nf.Target = c.Line, target
		nf.EvidenceText = clipText(lineText(f, c.Line))
		made = append(made, nf)
		if len(made) >= 5 {
			break
		}
	}
	if len(made) == 0 {
		g.noteFact(StageResolve, file, fact, OutcomeDropped, CodeCallDeclOnly, "the claim sits on the declaration of "+decl.Name+" (a value of "+imp+"), which no call with a used result uses")
		return out, true
	}
	for _, nf := range made {
		g.noteFact(StageResolve, file, fact, OutcomeRewritten, CodeCallReanchor, "moved from the declaration of "+decl.Name+" to the call at line "+itoa(nf.Line))
	}
	return append(out, made...), true
}

// importPathOf is the import path that brings name in from outside the repository, "" when none.
func (g *Graph) importPathOf(file string, f *lexis.File, name string) string {
	idx := g.resolver().Index
	for _, im := range f.Imports {
		hit := false
		for _, n := range im.Names {
			hit = hit || n == name
		}
		for alias := range im.As {
			hit = hit || alias == name
		}
		if !hit {
			stem := path.Base(strings.TrimRight(im.Path, "/"))
			stem = strings.TrimSuffix(stem, path.Ext(stem))
			if i := strings.LastIndexAny(stem, ".:"); i >= 0 {
				stem = stem[i+1:]
			}
			hit = stem == name
		}
		if hit && len(idx.ResolveImport(file, im.Path)) == 0 {
			return im.Path
		}
	}
	return ""
}

// packageNameOf names the package an import path stands for; a reverse-DNS path (com.acme.sdk) by its
// second label, any other by its last element without a scope.
func packageNameOf(p string) string {
	p = strings.Trim(p, "\"' ")
	if !strings.ContainsAny(p, "/@") && strings.Count(p, ".") >= 2 {
		labels := strings.Split(p, ".")
		if len(labels[0]) <= 3 {
			return labels[1]
		}
	}
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexAny(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return p
}

// keyLiteralArg says an argument is a string literal that is a bare name (`"API_BASE"`, `"db.host"`):
// the key of a key/value pair.
func keyLiteralArg(f *lexis.File, a lexis.Arg) bool {
	if a.Str < 0 || a.Str >= len(f.Strs) {
		return false
	}
	ps := f.Strs[a.Str].Parts
	if len(ps) != 1 || ps[0].IsExpr {
		return false
	}
	return bareKeyRe.MatchString(ps[0].Lit)
}

var bareKeyRe = regexp.MustCompile(`^[A-Za-z_][\w.\-]*$`)

// inTestScope says a scope is test code: it, or a scope around it, is named with a test word or
// carries an annotation named with one (`#[tokio::test]`, `@Test`, `#[cfg(test)]`).
func inTestScope(f *lexis.File, scope int, lx *lexicon.Lexicon) bool {
	words := func(name string) bool {
		for _, part := range strings.Split(name, ":") {
			for _, t := range lexicon.NameTokens(part) {
				if lx.TestName(t) {
					return true
				}
			}
		}
		return false
	}
	for _, sc := range ancestors(f, scope) {
		if words(f.Scopes[sc].Name) {
			return true
		}
		// the lines just above the declaration hold its attributes
		for l := f.Scopes[sc].Line - 3; l <= f.Scopes[sc].Line && sc > 0; l++ {
			if l >= 1 && (strings.HasPrefix(strings.TrimSpace(lineText(f, l)), "#[") || strings.HasPrefix(strings.TrimSpace(lineText(f, l)), "@")) && wordsIn(lineText(f, l), words) {
				return true
			}
		}
		for _, an := range f.Annots {
			if an.Target != sc {
				continue
			}
			if words(an.Name) {
				return true
			}
			for _, a := range an.Args {
				if words(a.Text) {
					return true
				}
			}
		}
	}
	return false
}

func wordsIn(text string, words func(string) bool) bool {
	for _, w := range identRe.FindAllString(text, -1) {
		if words(w) {
			return true
		}
	}
	return false
}

// routeSiteLines are the lines of the calls the route pass holds as registrations in a file.
func (g *Graph) routeSiteLines(file string) map[int]bool {
	cfg := g.domainConfig
	if cfg == nil || cfg.RouteModel == nil {
		return nil
	}
	var out map[int]bool
	for _, i := range cfg.RouteModel.SitesOf(file) {
		rs := cfg.RouteModel.Sites[i]
		if rs.File != file || rs.Client || rs.Annot != "" {
			continue
		}
		if out == nil {
			out = map[int]bool{}
		}
		out[rs.Line] = true
	}
	return out
}

// fnValueRe matches the start of a function value; shorthandRe a method written in an object literal. The words
// that open a function and the modifiers that may precede it are the lexicon's.
func fnValueRe(lx *lexicon.Lexicon) *regexp.Regexp {
	return lx.Pattern("fn_value", func() string {
		return `^(?:` + lexicon.Alt(lx.LambdaModifiers) + `\s+)?(?:` + lexicon.Alt(lx.FuncLiteralWords()) + `\b|\|)|^\(?[\w\s,:$*&<>\[\]]*\)?\s*(?:=>|->)`
	})
}

func shorthandRe(lx *lexicon.Lexicon) *regexp.Regexp {
	return lx.Pattern("shorthand", func() string {
		return `^(?:` + lexicon.Alt(lx.LambdaModifiers) + `\s+)?[A-Za-z_$][\w$]*\s*\([^)]*\)\s*(?::\s*[\w<>\[\]]+\s*)?\{`
	})
}

// holdsFunctionValue says an object literal (or an expression holding one) carries a function: a lambda,
// a function literal, or a method written in the literal. An object with a handler is a definition of
// something that is served, not a request that is sent.
func holdsFunctionValue(f *lexis.File, text string) bool {
	t := strings.TrimSpace(text)
	i := strings.Index(t, "{")
	if i < 0 {
		return false
	}
	end := strings.LastIndex(t, "}")
	if end <= i {
		return false
	}
	for _, part := range splitTop(t[i+1:end], ',') {
		part = strings.TrimSpace(part)
		if shorthandRe(lexicon.Default()).MatchString(part) {
			return true
		}
		for _, p := range kvPairs("{" + part + "}") {
			v := strings.TrimSpace(p.Val)
			if fnValueRe(lexicon.Default()).MatchString(v) {
				return true
			}
			if plainName(lexicon.Default(), v) && f != nil {
				for _, sc := range f.Scopes {
					if sc.Kind == lexis.ScopeFunc && sc.Name == v {
						return true
					}
				}
			}
		}
	}
	return false
}

// constructWord says w is the word that builds a value in the family of the file (`new`).
func (g *Graph) constructWord(f *lexis.File, w string) bool {
	syn, _ := g.lex().Syntax(f.Family)
	return lexicon.HasWord(syn.NewPrefix, w)
}

// mayBeRequest is the cheap test before an expression is read as a request: its text holds a word of the
// address keys and a word of the verbs or the method keys (a request object states both).
func mayBeRequest(text string, lx *lexicon.Lexicon) bool {
	low := strings.ToLower(text)
	url, verb := false, false
	for _, k := range lx.Calls.URLKeys {
		if strings.Contains(low, strings.ToLower(k)) {
			url = true
			break
		}
	}
	if !url {
		return false
	}
	for _, k := range lx.Calls.MethodKeys {
		if strings.Contains(low, strings.ToLower(k)) {
			return true
		}
	}
	for _, names := range lx.Calls.Verbs {
		for _, n := range names {
			if strings.Contains(low, strings.ToLower(n)) {
				verb = true
			}
		}
	}
	return verb
}

// indexAssigns builds the per-name index of the file's assignments, once.
func (fs *fileSites) indexAssigns() {
	if fs.assignsByName != nil || fs.f == nil {
		return
	}
	fs.assignsByName, fs.memberRoots = map[string][]int{}, map[string]bool{}
	for i := range fs.f.Assigns {
		fs.assignsByName[fs.f.Assigns[i].Name] = append(fs.assignsByName[fs.f.Assigns[i].Name], i)
		if as := &fs.f.Assigns[i]; as.Root != "" && (as.Recv != "" || as.Kind == "member") {
			fs.memberRoots[as.Root] = true
		}
	}
}

// optionForward (spec W10 C): a route handler hands its request parameter to a call of code outside the repository
// together with an address, in an argument or under any key of an options object (`relay.web(req, res, { target: x })`):
// the request is forwarded there. The method is the route's verbs (ANY for none or several), the path is the address
// plus `/*`. The shape is the data flow of the handler's parameter into a call that also receives an address.
func (g *Graph) optionForward(fs *fileSites, c lexis.Call, res *Resolver) *CallSite {
	rs, params := g.handlerOf(fs, c)
	if rs == nil || len(params) == 0 {
		return nil
	}
	passes := false
	for _, a := range c.Args {
		t := strings.TrimSpace(a.Text)
		for _, p := range params {
			if a.Name == "" && t == strings.TrimLeft(p, "$") {
				passes = true
			}
		}
	}
	if !passes {
		return nil
	}
	f := fs.f
	var addr []string
	for _, a := range c.Args {
		if a.Name == "" && a.Str < 0 && isObjectLiteral(a.Text) {
			for _, kv := range kvPairs(a.Text) {
				addr = append(addr, kv.Val)
			}
		} else if a.Str >= 0 && len(a.Text) >= 2 {
			addr = append(addr, a.Text)
		}
	}
	for _, expr := range addr {
		site := &CallSite{File: fs.file, Line: c.Line, Kind: "sink", Scope: c.Scope, Text: clipText(lineText(f, c.Line))}
		site.Func, site.Params = enclosingFunc(f, c.Scope)
		if fn := funcScopeOf(f, c.Scope); fn >= 0 {
			res.holdParams.file, res.holdParams.scope, res.holdParams.on = fs.file, fn, true
		}
		v := res.Resolve(fs.file, unwrapURL(expr), c.Line)
		res.holdParams.on = false
		if !flowAddress(v, site, g) {
			continue
		}
		site.URL = g.fillParamMembers(res, fs, c, v)
		site.URL.Parts = append(append([]Part{}, site.URL.Parts...), Part{Kind: PartLit, Text: "/*"})
		method := "ANY"
		if len(rs.Verbs) == 1 && !strings.EqualFold(rs.Verbs[0], "ANY") {
			method = strings.ToUpper(rs.Verbs[0])
		}
		site.Method = method
		site.fwdDone = true
		got := g.finishSite(fs, site, c, false, expr)
		if got == nil || got.Kind == "opaque" {
			continue
		}
		g.note(Disposition{File: fs.file, Line: c.Line, Kind: "http_call", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeAdded, Code: CodeCallForward,
			Detail: "the handler of the route at line " + itoa(rs.Line) + " hands its request and the address " + got.Target() + " to " + c.Name() + ": a forwarded request"})
		return got
	}
	return nil
}
