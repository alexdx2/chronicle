package graph

import (
	"fmt"
	"path"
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
//     is the call; its callers are not added.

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
		for _, s := range fs.sites {
			if !sum[s] || s.collapsed {
				out = append(out, s)
			}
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
		key := cc.File + "\x00" + itoa(cc.Line) + "\x00" + sm.site.File + "\x00" + itoa(sm.site.Line) + "\x00" + fn
		if seen[key] {
			continue
		}
		seen[key] = true
		if cc.File != fs.file && !fs.generated && !g.reaches(cc.File, fs.file, fn) {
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
		Text: clipText(lineText(cf, cc.Line)), Func: "", Recv: ""}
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
				if kv := res.Resolve(cc.File, unwrapURL(arg), cc.Line); len(kv.Parts) == 1 && kv.Parts[0].Kind == PartLit {
					ev := res.tableEntryAt(p, kv.Parts[0].Text)
					url = appendValue(url, ev)
					g.noteValueNotes(cc.File, cc.Line, ev)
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
