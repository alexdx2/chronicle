package graph

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Summaries (spec W7 B3.4): a call is followed to the request it performs.
//
//   - A sink whose address is made of the parameters of its function only (a
//     pass-through wrapper: fetch(`${base}${path}`)) is not a fact itself;
//     every call of the function in the repository is a site, with the
//     arguments put into the address.
//   - A sink in generated code never is a fact; the call of the generated
//     method in application code is (through same-file calls, depth <= 3), the
//     base read from the receiver the generated client was built with.
//   - A sink that adds something of its own (a host, a literal path, a base)
//     is usually the call. For a configured base plus a route parameter,
//     also follow callers that supply a concrete method and route.

const maxSummaryDepth = 3

// allSites are the sites a file holds as calls: its own sinks that are not
// summarized, and the sites that calls of summarized functions make.
func (g *Graph) allSites(file string) []*CallSite {
	if g.siteDone == false {
		g.buildSummarySites()
	}
	fs := g.callSites(file)
	var out []*CallSite
	if !fs.generated {
		sum := map[*CallSite]bool{}
		for _, s := range fs.summaries {
			sum[s.site] = true
		}
		// a call of a summarized function written on a receiver reads as a sink by its name;
		// the call is the one request the function sends, which the derived site states
		viaWrapper := map[int]map[string]bool{}
		for _, d := range g.derived[file] {
			if d.wrapperFn != "" {
				if viaWrapper[d.Line] == nil {
					viaWrapper[d.Line] = map[string]bool{}
				}
				viaWrapper[d.Line][d.wrapperFn] = true
			}
		}
		for _, s := range fs.sites {
			if sum[s] && !s.collapsed {
				continue
			}
			if s.callee != "" && viaWrapper[s.Line][s.callee] {
				continue
			}
			out = append(out, s)
		}
	}
	out = append(out, g.derived[file]...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	g.applyForwarding(file, out)
	return out
}

// buildSummarySites reads every code file of the repository for sinks and puts
// the derived sites in g.derived by caller file.
func (g *Graph) buildSummarySites() {
	g.siteDone = true
	g.derived = map[string][]*CallSite{}
	idx := g.resolver().Index
	if idx == nil {
		return
	}
	idx.build()
	seen := map[string]bool{}
	for _, file := range idx.Files {
		fs := g.callSites(file)
		if !fs.generated {
			for _, site := range fs.sites {
				if configuredPathWrapper(site) {
					g.followConfiguredPath(fs, site, 0, map[string]bool{})
				}
			}
		}
		for _, sm := range fs.summaries {
			before := map[string]int{}
			for f, ds := range g.derived {
				before[f] = len(ds)
			}
			g.propagate(fs, sm, sm.fn, 0, seen)
			if fs.generated {
				continue
			}
			capped := g.noteCappedCallers(sm.fn)
			// the callers of a pass-through wrapper are the calls when they are code outside
			// the wrapper's own file (each file reaches its own service); callers inside the
			// file are one helper's uses, and the sink is the call
			var made []*CallSite
			for _, f := range sortedStringKeys(g.derived) {
				made = append(made, g.derived[f][before[f]:]...)
			}
			outside := false
			for _, d := range made {
				if d.File != fs.file {
					outside = true
				}
			}
			if outside {
				sm.site.callers = true
			}
			if !outside {
				for f := range g.derived {
					g.derived[f] = g.derived[f][:before[f]]
				}
				sm.site.collapsed = true
			} else if capped {
				// the callers the index kept are not all of them: the wrapper's own sink stays a call too
				sm.site.collapsed = true
			}
		}
	}
}

// A configured base followed by one parameter leaves the entire route
// to the caller. Keep the base on the sink and recover concrete requests
// only when an argument supplies a path, including same-file callers.
func configuredPathWrapper(site *CallSite) bool {
	ps := site.URL.Parts
	if site.Func == "" || len(ps) < 2 || !slices.Contains(site.Params, ps[len(ps)-1].Text) || ps[len(ps)-1].Kind != PartParam {
		return false
	}
	if len(ps) == 2 {
		return ps[0].Kind == PartEnv || ps[0].Kind == PartKey
	}
	return len(ps) == 3 && ps[1].Kind == PartLit && ps[1].Text == "/" && (site.recordBase || recordField(site, ps[0]))
}

// recordField says the piece is a field of a record the function is given
// (`tenant.adapterUrl`): the address is data, and its name is all the code says.
func recordField(site *CallSite, p Part) bool {
	head, field, ok := strings.Cut(p.Text, ".")
	return p.Kind == PartParam && ok && field != "" && slices.Contains(site.Params, head)
}

// Only follow a visible declaration. A bare name in a different file
// needs an import, and a nearer parameter or declaration hides the wrapper.
func (g *Graph) configuredCaller(fs *fileSites, site *CallSite, cc CodeCall, cf *lexis.File) bool {
	fnScope := -1
	for _, i := range ancestors(fs.f, site.Scope) {
		if sc := fs.f.Scopes[i]; sc.Kind == lexis.ScopeFunc && sc.Name == site.Func {
			fnScope = i
			break
		}
	}
	if fnScope < 0 {
		return false
	}
	if len(cc.Recv) > 0 {
		if g.passedAsMember(cc.File, fs.file, site.Func, cf) {
			return true
		}
		if cc.File != fs.file {
			return g.reachesMethod(fs, fnScope, cc, site.Func)
		}
		owner := typeScopeOf(fs.f, fnScope)
		return owner >= 0 && owner == typeScopeOf(cf, cc.Scope) && len(cc.Recv) == 1 && (cc.Recv[0] == "this" || cc.Recv[0] == "self")
	}
	scopes := ancestors(cf, cc.Scope)
	if cc.File == fs.file {
		if !slices.Contains(scopes, fs.f.Scopes[fnScope].Parent) {
			return false
		}
	} else if !slices.Contains(g.resolver().Index.ImportedFiles(cc.File, site.Func), fs.file) {
		return false
	}
	for _, i := range scopes {
		if slices.Contains(cf.Scopes[i].Params, site.Func) {
			return false
		}
	}
	for _, sc := range cf.Scopes {
		if sc.Name == site.Func && (cc.File != fs.file || sc.ID != fnScope) && slices.Contains(scopes, sc.Parent) {
			return false
		}
	}
	for _, a := range cf.Assigns {
		if a.Name == site.Func && a.Recv == "" && slices.Contains(scopes, a.Scope) && (cc.File != fs.file || a.Line != fs.f.Scopes[fnScope].Line) {
			return false
		}
	}
	return true
}

// passedAsMember says the file puts the function fn of the file from into an
// object under the function's own name (`const deps = { send }`, `{ send: realSend }`),
// which is how it reaches a call written `deps.send(..)`. An object of the file that
// gives the name another value makes the receiver unknown.
func (g *Graph) passedAsMember(file, from, fn string, f *lexis.File) bool {
	idx := g.resolver().Index
	hit := false
	for _, a := range f.Assigns {
		if !isObjectLiteral(a.Expr) {
			continue
		}
		for _, p := range objectPairs(a.Expr, []string{fn}) {
			if p.Key != fn {
				continue
			}
			if !importsFunc(idx, file, strings.TrimSpace(p.Val), from, fn) {
				return false
			}
			hit = true
		}
	}
	return hit
}

// importsFunc says local is the name the file imports the function fn of from by.
func importsFunc(idx *CodeIndex, file, local, from, fn string) bool {
	for _, im := range idx.ImportsOf(file) {
		if im.As[local] != fn && (local != fn || !slices.Contains(im.Names, fn)) {
			continue
		}
		if slices.Contains(idx.ResolveImport(file, im.Path), from) {
			return true
		}
	}
	return false
}

func (g *Graph) followConfiguredPath(fs *fileSites, site *CallSite, depth int, seen map[string]bool) {
	if depth >= maxSummaryDepth || fs.f == nil {
		return
	}
	idx := g.resolver().Index
	for _, cc := range idx.Calls[site.Func] {
		if isNonCallSiteFile(cc.File) || !g.fileCovered(cc.File) {
			continue
		}
		cf := g.codeFile(cc.File)
		if cf == nil || !g.configuredCaller(fs, site, cc, cf) {
			continue
		}
		cfs := g.callSites(cc.File)
		if cfs.generated || cfs.dead[cc.Line] != nil {
			continue
		}
		for _, call := range cf.Calls {
			if call.Decl || call.Name() != site.Func || call.Line != cc.Line || call.Scope != cc.Scope || !slices.Equal(call.Callee[:len(call.Callee)-1], cc.Recv) {
				continue
			}
			key := cc.File + "\x00" + itoa(call.Off)
			if seen[key] {
				continue
			}
			seen[key] = true
			sep, last := "", site.URL.Parts[len(site.URL.Parts)-1]
			if len(site.URL.Parts) == 3 {
				sep = "/"
			}
			arg, ok := argFor(&call, site.Params, last.Text)
			if !ok {
				continue
			}
			next := &CallSite{File: cc.File, Line: cc.Line, Scope: cc.Scope, Method: site.Method, Kind: "summary", wrapperFn: site.Func, Text: clipText(lineText(cf, cc.Line))}
			next.Func, next.Params = enclosingFunc(cf, cc.Scope)
			if len(site.URL.Sites) == 0 && len(site.URL.Parts) == 3 {
				// the address is written in the wrapper: a caller in another file depends on it
				next.URL.Sites = []PrefixSite{{File: site.File, Line: site.Line, Text: site.Text}}
			}
			if site.methodVar != "" {
				verb, ok := argFor(&call, site.Params, site.methodVar)
				if !ok {
					continue
				}
				verb = strings.TrimSpace(verb)
				if slices.Contains(next.Params, verb) {
					next.methodVar = verb
					next.Method = ""
				} else {
					v := g.resolver().Resolve(cc.File, verb, cc.Line)
					if len(v.Parts) != 1 || v.Parts[0].Kind != PartLit {
						continue
					}
					next.Method = methodOfText(v.Parts[0].Text)
					if next.Method == "" {
						continue
					}
				}
			}
			var pathValue Value
			if name := strings.TrimSpace(arg); slices.Contains(next.Params, name) {
				pathValue = paramValue(name)
			} else {
				pathValue = g.resolver().Resolve(cc.File, unwrapURL(arg), cc.Line)
			}
			if sep != "" {
				next.recordBase, next.HasBase = true, true
				if n := len(pathValue.Parts); n > 0 && pathValue.Parts[0].Kind == PartLit {
					pathValue.Parts = append([]Part{}, pathValue.Parts...)
					pathValue.Parts[0].Text = sep + strings.TrimLeft(pathValue.Parts[0].Text, "/")
				} else {
					pathValue.Parts = append([]Part{{Kind: PartLit, Text: sep}}, pathValue.Parts...)
				}
			}
			next.URL = appendValue(Value{Parts: []Part{site.URL.Parts[0]}, Sites: append(next.URL.Sites, site.URL.Sites...), Entry: site.URL.Entry}, pathValue)
			if configuredPathWrapper(next) {
				g.followConfiguredPath(cfs, next, depth+1, seen)
			} else if next.Method != "" && len(pathValue.Parts) > 0 && pathValue.Parts[0].Kind == PartLit && strings.HasPrefix(pathValue.Parts[0].Text, "/") && pathValue.Parts[0].Text != "/" {
				g.derived[cc.File] = append(g.derived[cc.File], next)
			}
		}
	}
}

// propagate follows the calls of function fn (which holds the sink of sm) to
// application code.
func (g *Graph) propagate(fs *fileSites, sm sinkSummary, fn string, depth int, seen map[string]bool) {
	idx := g.resolver().Index
	if depth >= maxSummaryDepth || fn == "" {
		return
	}
	for _, cc := range idx.Calls[fn] {
		if cc.File == fs.file && cc.Scope == sm.fnScope {
			continue
		}
		if len(cc.Recv) == 0 && g.platformCall(g.codeFile(cc.File), cc.File, fn) {
			continue
		}
		key := cc.File + "\x00" + itoa(cc.Line) + "\x00" + sm.site.File + "\x00" + itoa(sm.site.Line) + "\x00" + fn
		if seen[key] {
			continue
		}
		seen[key] = true
		if cc.File != fs.file && !fs.generated && !g.reaches(cc.File, fs.file, fn) && !g.reachesMethod(fs, sm.fnScope, cc, fn) {
			continue
		}
		cf := g.codeFile(cc.File)
		if cf == nil {
			continue
		}
		cfs := g.callSites(cc.File)
		if cfs.generated {
			// still inside generated code: the caller's own function is the next link
			callerFn, _ := enclosingFunc(cf, cc.Scope)
			if callerFn != "" && callerFn != fn {
				g.propagate(cfs, sinkSummary{site: sm.site, fn: callerFn, fnScope: cc.Scope, params: sm.params}, callerFn, depth+1, seen)
			}
			continue
		}
		if isNonCallSiteFile(cc.File) || !g.fileCovered(cc.File) {
			continue
		}
		site := g.wrapperSite(cfs, cf, cc, sm, fn)
		if site != nil {
			g.derived[cc.File] = append(g.derived[cc.File], site)
		}
	}
}

// noteCappedCallers writes one ledger row for every caller of fn that the
// code index kept out (CodeIndex.MaxCallersPerName) and says there were any.
func (g *Graph) noteCappedCallers(fn string) bool {
	idx := g.resolver().Index
	rest := idx.CappedCalls[fn]
	if len(rest) == 0 {
		return false
	}
	if g.cappedNoted == nil {
		g.cappedNoted = map[string]bool{}
	}
	if !g.cappedNoted[fn] {
		g.cappedNoted[fn] = true
		for _, cc := range rest {
			g.note(Disposition{File: cc.File, Line: cc.Line, Kind: "call_site", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeSummaryCapped,
				Detail: fmt.Sprintf("caller of %s beyond the %d callers the index keeps: not followed", fn, MaxCallersPerName)})
		}
	}
	return true
}

// reaches says the name fn written in caller means the function of file: the
// caller imports it from there, or sits in the same directory (one package).
func (g *Graph) reaches(caller, file, fn string) bool {
	idx := g.resolver().Index
	for _, f := range idx.ImportedFiles(caller, fn) {
		if f == file {
			return true
		}
	}
	return path.Dir(caller) == path.Dir(file)
}

// reachesMethod says a call written in another file is a call of the method fn of
// a type of fs: the caller imports the type's file and calls the name on a
// receiver (the code index's own test of a method call), where reaches only sees a
// caller that imports the function by its name.
func (g *Graph) reachesMethod(fs *fileSites, fnScope int, cc CodeCall, fn string) bool {
	f := fs.f
	if f == nil || fnScope < 0 || fnScope >= len(f.Scopes) || len(cc.Recv) == 0 {
		return false
	}
	ts := typeScopeOf(f, fnScope)
	if ts < 0 || isCtorName(f.Scopes[fnScope].Name) {
		return false
	}
	return g.resolver().Index.CallReaches(cc, fs.file, f.Scopes[ts].Name, fn)
}

// wrapperSite makes the site a call of a summarized function stands for.
func (g *Graph) wrapperSite(cfs *fileSites, cf *lexis.File, cc CodeCall, sm sinkSummary, fn string) *CallSite {
	res := g.resolver()
	var call *lexis.Call
	for i := range cf.Calls {
		c := cf.Calls[i]
		if c.Name() == fn && c.Line == cc.Line && !c.Decl {
			call = &cf.Calls[i]
			break
		}
	}
	if call == nil {
		return nil
	}
	method := sm.site.Method
	if sm.methodVar != "" {
		if arg, ok := argFor(call, sm.params, sm.methodVar); ok {
			method = methodOfText(arg)
		}
	}
	site := &CallSite{File: cc.File, Line: cc.Line, Kind: "summary", Method: method, Scope: cc.Scope,
		Text: clipText(lineText(cf, cc.Line)), Func: "", Recv: "", wrapperFn: fn}
	site.Func, site.Params = enclosingFunc(cf, cc.Scope)
	// the names the call passes in place of the ones the sink received whole (K4)
	for _, id := range sm.site.argIdents {
		if arg, ok := argFor(call, sm.params, id); ok && plainName(g.lex(), strings.TrimSpace(arg)) {
			site.argIdents = append(site.argIdents, strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(arg), "this."), "self."), "@"))
		}
	}
	site.endsRead = sm.site.endsRead
	site.readKey = sm.site.readKey
	if sm.site.Kind == "wrapper" {
		site.Kind = "wrapper"
	}
	// the address: the sink's value with the function's parameters replaced by the call's arguments
	url := Value{Sites: sm.site.URL.Sites, Entry: sm.site.URL.Entry}
	generatedSink := cfs != nil && g.callSites(sm.site.File).generated
	for _, p := range sm.site.URL.Parts {
		if p.Kind == PartIndex && !generatedSink {
			// a keyed table indexed by a parameter: the caller's literal picks the entry
			if arg, ok := argFor(call, sm.params, p.Key); ok {
				kv := res.Resolve(cc.File, unwrapURL(arg), cc.Line)
				word, isWord := "", false
				if len(kv.Parts) == 1 && kv.Parts[0].Kind == PartLit {
					word, isWord = kv.Parts[0].Text, true
				} else if t := strings.TrimSpace(unwrapURL(arg)); literalWordRe.MatchString(t) {
					// a word written as a name of its own (`:alerts`, `alerts:`)
					word, isWord = strings.Trim(t, ":?!"), true
				}
				if isWord {
					ev := res.tableEntryAt(p, word)
					g.noteValueNotes(cc.File, cc.Line, ev)
					if unreadableBase(ev) && placeholderExprRe.MatchString(word) {
						// the table has an entry for the word and nothing in it reads as a base: the
						// word the caller passed is the name of the base (kind key in the record)
						ev = paramValue(word)
						site.keyWord = word
					}
					url = appendValue(url, ev)
					continue
				}
			}
			url.Parts = append(url.Parts, Part{Kind: PartUnknown})
			continue
		}
		if p.Kind != PartParam || generatedSink {
			url.Parts = append(url.Parts, p)
			continue
		}
		head := strings.Split(p.Text, ".")[0]
		arg, ok := argFor(call, sm.params, head)
		if !ok || strings.Contains(p.Text, ".") {
			url.Parts = append(url.Parts, Part{Kind: PartUnknown})
			continue
		}
		av := res.Resolve(cc.File, unwrapURL(arg), cc.Line)
		if len(url.Parts) == 0 && !av.Bound() {
			// the argument stands where the wrapper's address begins: its base
			if kv, ok := g.keyReadBase(cc.File, cc.Line, arg); ok {
				av = kv
			}
		}
		url = appendValue(url, av)
	}
	if !generatedSink && !url.Bound() {
		return nil
	}
	// a generated client takes its base from the receiver it was built with
	if generatedSink {
		if base, ok := g.receiverBase(cfs, *call); ok {
			canon := url.Canonical()
			if strings.HasPrefix(canon, "/") || !strings.Contains(canon, "://") {
				url = joinValue(base, url)
				site.HasBase = true
			}
		} else {
			return nil
		}
	}
	site.URL = url
	if !generatedSink && sm.site.HasBase {
		// the sink's receiver was built on a base the url starts with: the call is made on it
		site.HasBase = true
	}
	return site
}

// argFor finds the argument a call passes for parameter name.
func argFor(c *lexis.Call, params []string, name string) (string, bool) {
	for _, a := range c.Args {
		if a.Name == name {
			return a.Text, true
		}
	}
	for i, p := range params {
		if p == name {
			pos := 0
			for _, a := range c.Args {
				if a.Name != "" {
					continue
				}
				if pos == i {
					return a.Text, true
				}
				pos++
			}
		}
	}
	return "", false
}

// fileCovered says the scan has a reading of the file.
func (g *Graph) fileCovered(file string) bool {
	if g.coveredSet == nil {
		g.coveredSet = g.coveredFiles(g.currentDomain)
	}
	return g.coveredSet[file]
}

// Client declarations (B3.4): a type with no implementation in the repository whose
// bodyless methods carry request annotations. scan/codeindex_calls.go reads them
// with lexis; the resolver turns each method into a call at its annotation line.

// DeclaredCall is one method of a declarative HTTP client: an OpenFeign
// interface, a Spring @HttpExchange interface, a Retrofit interface, a Refit
// interface. The route annotation is the call; the scan reads it from the
// source (scan/codeindex_calls.go) and the resolver turns it into an http_call
// fact at the annotation line (injectDeclaredCalls).
type DeclaredCall struct {
	File   string
	Line   int    // 1-based line of the route annotation
	Class  string // the interface, the caller
	Style  string // feign, http_exchange, retrofit, refit
	Method string // GET, POST, ...
	Path   string // class-level prefix + method path, as written
	// Base is the address the annotation names: `${claims.url}`, a literal
	// URL, or a discovery name (OpenFeign name=). Empty when a registration
	// elsewhere binds the client (a ClientBinding of Class).
	Base string
	Text string // the annotation text on Line, the evidence anchor
}

// AddDeclaredCall records one declarative client method.
func (c *ConfigHosts) AddDeclaredCall(d DeclaredCall) {
	if d.File == "" || d.Line <= 0 || d.Class == "" || d.Method == "" || d.Text == "" {
		return
	}
	c.DeclaredCalls = append(c.DeclaredCalls, d)
}

// joinCallBase puts a base address and a route path together without doubling
// the slash.
func joinCallBase(base, p string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	p = strings.TrimSpace(p)
	if p == "" {
		return base
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return base + p
}

// injectDeclaredCalls turns the methods of declarative clients into http_call
// facts of the file that declares them. The target keeps the path as the file
// writes it (class prefix + method path); the base is the annotation's address
// (resolved through the config table like any other symbolic base), a
// discovery name, or, when the interface names none, nothing: a client
// registration binds it (ConfigHosts.ClientBase by the interface name).
func (g *Graph) injectDeclaredCalls(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || len(c.DeclaredCalls) == 0 {
		return files
	}
	var scanned map[string]bool
	for _, d := range c.DeclaredCalls {
		if isNonCallSiteFile(d.File) {
			g.note(Disposition{File: d.File, Line: d.Line, Kind: "http_call", Origin: OriginConfig, Stage: StageInject,
				Outcome: OutcomeDropped, Code: CodeCallNotCallSite, Detail: "declared client method in a test, fixture, mock or config file: " + d.Text})
			continue
		}
		i, ok := idx[d.File]
		if !ok {
			if scanned == nil {
				scanned = g.coveredFiles(domainKey)
			}
			if !scanned[d.File] {
				g.note(Disposition{File: d.File, Line: d.Line, Kind: "http_call", Origin: OriginConfig, Stage: StageInject,
					Outcome: OutcomeDropped, Code: CodeAddFileNotScanned,
					Detail: "the scan has no coverage row for the file: " + d.Text})
				continue
			}
			files = append(files, fileFacts{filePath: d.File})
			i = len(files) - 1
			idx[d.File] = i
		}
		key := fmt.Sprintf("%s\x00decl\x00%d\x00%s", d.File, d.Line, d.Method)
		if seen[key] {
			continue
		}
		seen[key] = true
		target := d.Path
		if d.Base != "" {
			target = joinCallBase(d.Base, d.Path)
		} else if !strings.HasPrefix(target, "/") {
			target = "/" + target // a declared path with no base is a route ("booking/x"), not a host
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", From: d.Class, FromType: "provider", Method: d.Method, Target: target,
			Origin: configUseOrigin, Line: d.Line, EvidenceText: d.Text, Confidence: 1.0,
			Note: d.Style + " client method",
		})
	}
	return files
}

// injectDeclaredModels writes the models files declare by shape (a CREATE TABLE) as model facts of
// those files. A file the scan has no coverage row for is not a source of facts.
func (g *Graph) injectDeclaredModels(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || len(c.DeclaredModels) == 0 {
		return files
	}
	var scanned map[string]bool
	for _, d := range c.DeclaredModels {
		i, ok := idx[d.File]
		if !ok {
			if scanned == nil {
				scanned = g.coveredFiles(domainKey)
			}
			if !scanned[d.File] {
				g.note(Disposition{File: d.File, Line: d.Line, Kind: "model", Origin: OriginConfig, Stage: StageInject,
					Outcome: OutcomeDropped, Code: CodeAddFileNotScanned, Detail: "the scan has no coverage row for the file: " + d.Text})
				continue
			}
			files = append(files, fileFacts{filePath: d.File})
			i = len(files) - 1
			idx[d.File] = i
		}
		key := fmt.Sprintf("%s\x00model\x00%s", d.File, strings.ToLower(d.Name))
		if seen[key] {
			continue
		}
		seen[key] = true
		files[i].facts = append(files[i].facts, Fact{
			Kind: "model", To: d.Name, Origin: configUseOrigin, Line: d.Line, EvidenceText: d.Text, Confidence: 1.0,
			Note: "declared by a schema statement",
		})
	}
	return files
}

// sortedStringKeys is a stable iteration order over a string-keyed map.
func sortedStringKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unreadableBase says a table entry's value holds nothing a base can be read
// from: every piece is unknown.
func unreadableBase(v Value) bool {
	if len(v.Parts) == 0 {
		return true
	}
	for _, p := range v.Parts {
		if p.Kind != PartUnknown {
			return false
		}
	}
	return true
}
