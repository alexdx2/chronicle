package graph

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Calls are request sinks (spec W7 B3). A call is the line of the code that
// sends a request: a call whose callee the lexicon names as a request sink
// (calls.request_sinks, calls.verbs), whose address argument reads, through the
// value resolver, as an address. Everything else that mentions an address is
// not a call: a URL built and handed to a redirect or a link, a base given to
// a client. The model states claims about calls; a claim is matched to the
// site that sends it, and a site no claim covers is added. This file reads
// the sites of one file; calls_summary.go follows wrappers, generated clients
// and declarative clients to their sends; calls_match.go matches claims.
//
// Nothing here names a language or a framework: callee names, option keys,
// base setters and link sinks are rows of scan/builtin/lexicon.yaml.

// callSiteOrigin marks the http_call facts the resolver derives from the
// sinks of the code (never from the model).
const callSiteOrigin = "call-site"

// CallSite is one place that sends a request.
type CallSite struct {
	File string
	// Line is the evidence line; Text is a text that line holds.
	Line int
	Text string
	// Kind: sink, chain (a verb call whose address is a later chained call),
	// graphql, wrapper (a call of a pass-through wrapper), summary (a call of a
	// generated or typed client method).
	Kind    string
	Method  string
	URL     Value // the address as far as the code says it, base included
	Recv    string
	Func    string // enclosing function
	Scope   int
	Params  []string // parameters of the enclosing function
	HasBase bool     // the receiver's base is part of URL
	// Cands are addresses a definition the call reads holds, when the call
	// itself does not spell one (`fetch(SENDGRID[region])`).
	Cands []string
	// BaseFile:BaseLine is where the base of the receiver was written.
	BaseFile string
	BaseLine int

	claimed bool
	// forwarding (spec W8 K4): the plain names the sink call receives whole, and whether the address ends
	// with a value read from one of them; for a call of a wrapper, the names the call passes in their place
	argIdents []string
	endsRead  bool
	readKey   string // the literal key of the read the address ends with (`c.Param("id")`: id), "" when none
	fwdDone   bool
	methodVar string // the parameter of the enclosing function that holds the verb
	collapsed bool   // a pass-through wrapper whose callers reach one service: the sink is the call
	callee    string // a direct sink: the name the call is written with
	wrapperFn string // a call of a summarized function: its name
	keyWord   string // the word a caller passed for a table the wrapper indexes, when the table's value for it is no base
	callers   bool   // a pass-through wrapper some code outside its file calls: the callers carry the facts (spec W9 K11)
	// recordBase: the base is a field of a record a wrapper was given, followed to this caller
	recordBase bool
	order      int
}

// Target writes the address in the one spelling the call classifier reads.
func (s *CallSite) Target() string {
	return strings.ReplaceAll(piecesTarget(s.URL).Canonical(), "{?}", "{_}")
}

// piecesTarget (spec W8 K6): an address whose scheme, host and port are separate config keys or
// environment variables names its target by the HOST piece; the scheme and port pieces are dropped.
func piecesTarget(v Value) Value {
	ps := v.Parts
	isCfg := func(k PartKind) bool { return k == PartEnv || k == PartKey || k == PartEntry }
	if len(ps) < 3 || !isCfg(ps[0].Kind) || ps[1].Kind != PartLit || !strings.HasPrefix(ps[1].Text, "://") || !isCfg(ps[2].Kind) {
		return v
	}
	tail := ps[3:]
	if len(tail) >= 2 && tail[0].Kind == PartLit && tail[0].Text == ":" && isCfg(tail[1].Kind) {
		tail = tail[2:]
	} else if len(tail) >= 1 && tail[0].Kind == PartLit && strings.HasPrefix(tail[0].Text, ":") {
		t := strings.TrimLeft(tail[0].Text[1:], "0123456789")
		tail = append([]Part{{Kind: PartLit, Text: t}}, tail[1:]...)
	}
	rest := append([]Part{ps[2]}, tail...)
	out := v
	out.Parts = append([]Part{}, rest...)
	return out
}

// sinkSpan is the byte range of the arguments of one sink call.
type sinkSpan struct {
	a, b int
	text string
	site *CallSite
}

type linkSite struct {
	Line int
	URL  Value
	Text string
}

// fileSites is what the code of one file says about addresses.
type fileSites struct {
	file     string
	f        *lexis.File
	sites    []*CallSite
	argSpans []sinkSpan         // the argument text of every sink, to tell which sink takes a string
	fitted   map[*CallSite]bool // the sinks some claim of the file is about (set by matchClaims)
	opaque   []*CallSite        // sinks whose address the code does not spell here: claims may be attached
	links    []linkSite
	baseLns  map[int]bool // lines that give a client its base
	sinkLns  map[int]bool
	// pass-through and generated sinks, followed by calls_summary.go
	summaries []sinkSummary
	generated bool
	// assignsByName: the indexes of the file's assignments by the name they bind, built on first use
	assignsByName map[string][]int
	memberRoots   map[string]bool    // names some assignment sets a member of (`r.url = ..`)
	dead          map[int]*DeadRange // the lines that never run (spec W8 K5)
	deadUse       map[string]bool    // names the arguments of calls in dead ranges hold
	liveUse       map[string]bool    // names the arguments of the live sinks hold
}

type sinkSummary struct {
	site      *CallSite
	fn        string
	fnScope   int
	params    []string
	methodVar string // the parameter that holds the verb, when it is one
}

var (
	methodTokenRe = regexp.MustCompile(`(?i)^(?:method)?(get|post|put|patch|delete|head|options)$`)
	lambdaHeadRe  = regexp.MustCompile(`^\s*(?:\(?\s*\w*\s*\)?\s*->|\w+\s*=>|\(\s*\w*\s*\)\s*=>)\s*`)
	lambdaDotRe   = regexp.MustCompile(`^(?:it|\w+)\.`)
	lambdaTailRe  = regexp.MustCompile(`(?:\.(?:build|toUriString|toString|encode|buildAndExpand)\(\s*\))+\s*$`)
	urlCtorRe     = regexp.MustCompile(`^(?:new\s+)?(?:URL|URI|Uri|URL\.parse|Uri\.parse|URI\.create)\s*\(`)
)

// kv is one key/value of an object literal, a dict or a keyword list.
type kv struct{ Key, Val string }

// kvPairs reads `{k: v, 'k2': v2}`, `['k' => v]`, `{"k": v}`, `(k = v)`.
func kvPairs(text string) []kv { return objectPairs(text, nil) }

func objectPairs(text string, shorthand []string) []kv {
	t := strings.TrimSpace(text)
	if len(t) < 2 || !strings.ContainsAny(t[:1], "{[(") {
		return nil
	}
	t = t[1 : len(t)-1]
	var out []kv
	for _, part := range splitTop(t, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		sep, at := "", -1
		for _, s := range []string{"=>", ":", "="} {
			if i := indexTop(part, s); i > 0 && (at < 0 || i < at) {
				sep, at = s, i
			}
		}
		if at < 0 {
			if strings.TrimSpace(text)[0] == '{' && slices.Contains(shorthand, part) {
				out = append(out, kv{part, part})
			}
			continue
		}
		key := strings.Trim(strings.TrimSpace(part[:at]), "\"'`")
		out = append(out, kv{key, strings.TrimSpace(part[at+len(sep):])})
	}
	return out
}

// splitTop splits at sep outside brackets and quotes.
func splitTop(s string, sep byte) []string {
	var out []string
	depth, start := 0, 0
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q && (i == 0 || s[i-1] != '\\') {
				q = 0
			}
		case c == '"' || c == '\'' || c == '`':
			q = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case c == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// indexTop is the first index of sep outside brackets and quotes, -1 when none.
func indexTop(s, sep string) int {
	depth := 0
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q && (i == 0 || s[i-1] != '\\') {
				q = 0
			}
		case c == '"' || c == '\'' || c == '`':
			q = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], sep):
			if sep == "=" && i+1 < len(s) && (s[i+1] == '=' || s[i+1] == '>') {
				continue
			}
			if sep == ":" && i+1 < len(s) && s[i+1] == ':' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

func isObjectLiteral(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") && strings.Contains(s, "=>")
}

// methodOfText reads an HTTP verb out of an argument: "POST", HttpMethod.POST,
// http.MethodPost, :post.
func methodOfText(s string) string {
	s = strings.Trim(strings.TrimSpace(s), "\"'`:")
	if i := strings.LastIndexAny(s, ".:>"); i >= 0 {
		s = s[i+1:]
	}
	if m := methodTokenRe.FindStringSubmatch(s); m != nil {
		return strings.ToUpper(m[1])
	}
	return ""
}

// unwrapURL strips the constructors that only wrap an address: new URL(x),
// Uri.parse(x), x.toString().
func unwrapURL(e string) string {
	e = strings.TrimSpace(e)
	for i := 0; i < 3; i++ {
		e = strings.TrimSpace(strings.TrimSuffix(e, ".toString()"))
		loc := urlCtorRe.FindStringIndex(e)
		if loc == nil || !strings.HasSuffix(e, ")") {
			break
		}
		inner := e[loc[1] : len(e)-1]
		parts := splitTop(inner, ',')
		e = strings.TrimSpace(parts[0])
	}
	return e
}

// lambdaBody reads the body of a builder lambda: `{ it.path(X).build() }`,
// `b -> b.path(X).build()`: the chain of appenders without the builder.
func lambdaBody(e string) string {
	e = strings.TrimSpace(e)
	if strings.HasPrefix(e, "{") && strings.HasSuffix(e, "}") {
		e = strings.TrimSpace(e[1 : len(e)-1])
	}
	e = lambdaHeadRe.ReplaceAllString(e, "")
	e = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(e), "return "))
	e = lambdaTailRe.ReplaceAllString(e, "")
	e = lambdaDotRe.ReplaceAllString(strings.TrimSpace(e), "")
	return strings.TrimSpace(e)
}

func isLambda(e string) bool {
	e = strings.TrimSpace(e)
	return strings.HasPrefix(e, "{") && !strings.Contains(e, ":") || strings.Contains(e, "->") || strings.Contains(e, "=>") && !strings.HasPrefix(e, "[")
}

func (g *Graph) lex() *lexicon.Lexicon { return lexicon.Default() }

// codeFamilies are the families whose files hold code a request is sent from.
var codeFamilies = map[string]bool{"clike": true, "dollar": true, "csharp": true, "rust": true, "php": true, "python": true, "ruby": true, "elixir": true}

// callSites reads the sites of one file once per resolve.
func (g *Graph) callSites(file string) *fileSites {
	if fs, ok := g.siteCache[file]; ok {
		return fs
	}
	fs := g.readSites(file)
	if g.siteCache == nil {
		g.siteCache = map[string]*fileSites{}
	}
	g.siteCache[file] = fs
	return fs
}

func (g *Graph) readSites(file string) *fileSites {
	fs := &fileSites{file: file, baseLns: map[int]bool{}, sinkLns: map[int]bool{}}
	f := g.codeFile(file)
	if f == nil || !f.Known() || !codeFamilies[f.Family] {
		return fs
	}
	fs.f = f
	lx := g.lex()
	fs.generated = lx.IsGenerated(file, string(f.Src[:minInt(len(f.Src), 2048)]))
	res := g.resolver()
	masked := f.Masked()

	// every call range, to tell an address passed to a sink from one that stands alone
	type span struct{ a, b int }
	var sinkArgs []span

	w8 := g.requestObjects(fs, res)
	dead := deadLineSet(DeadRanges(f))
	fs.dead = dead
	deadNoted := map[*DeadRange]bool{}
	for ci, c := range f.Calls {
		if c.Decl || c.Off < 0 || c.Off >= len(f.Mask) || f.Mask[c.Off] {
			continue
		}
		if r := dead[c.Line]; r != nil {
			// what a dead call would have sent: the names its arguments hold (spec W9 K9: an address only dead code uses is dead)
			if fs.deadUse == nil {
				fs.deadUse = map[string]bool{}
			}
			for _, a := range c.Args {
				for _, id := range identTokens(a.Text) {
					fs.deadUse[id] = true
				}
			}
			if !deadNoted[r] {
				deadNoted[r] = true
				g.note(Disposition{File: file, Line: r.Guard, Kind: "call_site", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeDeadBranch,
					Detail: r.Why + " (lines " + itoa(r.From) + "-" + itoa(r.To) + ")"})
			}
			continue
		}
		if why, un := g.domainConfig.reachHolder(file, c.Line, false); un {
			// a call inside a function or a type nothing references sends nothing (spec W10 D5): positive evidence only
			if !g.unreachedNoted[file+"\x00"+why] {
				if g.unreachedNoted == nil {
					g.unreachedNoted = map[string]bool{}
				}
				g.unreachedNoted[file+"\x00"+why] = true
				g.note(Disposition{File: file, Line: c.Line, Kind: "call_site", Origin: OriginAST, Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeCallUnreached, Detail: why})
			}
			continue
		}
		if w8.isExcluded(c.Off) || w8.skip[ci] {
			continue // the construction of a request object, or a link of the chain its sink ends
		}
		name := c.Name()
		site := w8.sinks[ci]
		if site == nil && !fs.generated && !c.Decl {
			// a handler that hands its request parameter and an address to a call: a forwarded request, whatever the call is named
			site = g.optionForward(fs, c, res)
		}
		if site == nil {
			site = g.sinkOf(fs, ci, c, masked, res)
		}
		if site == nil {
			site = g.flowSink(fs, ci, c, res)
		}
		if site != nil {
			site.argIdents = wholeIdents(c)
			site.endsRead = endsOnRead(site)
			if site.endsRead {
				site.readKey = readKeyOf(f, c)
			}
		}
		if site != nil {
			if site.Kind == "opaque" {
				fs.opaque = append(fs.opaque, site)
			} else {
				fs.sites = append(fs.sites, site)
			}
			fs.sinkLns[site.Line] = true
			if len(c.Args) > 0 {
				a0, b0 := c.Args[0].Off, c.Args[len(c.Args)-1].End
				fs.argSpans = append(fs.argSpans, sinkSpan{a0, b0, string(f.Src[a0:b0]), site})
			}
			for _, a := range c.Args {
				sinkArgs = append(sinkArgs, span{a.Off, a.End})
			}
			continue
		}
		// base setters: the line gives a client its base
		if g.isBaseCall(c, lx) {
			for _, ln := range baseLines(c, lx) {
				fs.baseLns[ln] = true
			}
		}
		// links: an address that is only built and handed on
		if lx.CallWord("link_calls", name) && len(c.Args) > 0 && !(c.Chained) {
			fs.links = append(fs.links, linkSite{Line: c.Line, URL: res.Resolve(file, unwrapURL(c.Args[0].Text), c.Line), Text: lineText(f, c.Line)})
		}
	}
	for _, a := range f.Assigns {
		if lx.CallWord("link_assigns", a.Name) || lx.CallWord("link_assigns", a.Recv+"."+a.Name) {
			fs.links = append(fs.links, linkSite{Line: a.Line, URL: res.Resolve(file, unwrapURL(a.Expr), a.Line), Text: lineText(f, a.Line)})
		}
		if lx.CallWord("base_keys", a.Name) && (isRecv(a.Recv) || a.Recv == "") && a.Kind != "decl" {
			fs.baseLns[a.Line] = true
		}
	}
	// an address kept in a variable that a sink takes is not a stand-alone link
	var kept []linkSite
	for _, l := range fs.links {
		consumed := false
		for _, sp := range sinkArgs {
			if sp.a >= 0 && sp.b <= len(f.Src) && lineOfOff(f, sp.a) == l.Line {
				consumed = true
			}
		}
		if !consumed {
			kept = append(kept, l)
		}
	}
	fs.links = kept
	sort.SliceStable(fs.sites, func(i, j int) bool { return fs.sites[i].Line < fs.sites[j].Line })
	for i, s := range fs.sites {
		s.order = i
	}
	fs.liveUse = map[string]bool{}
	for _, sp := range fs.argSpans {
		for _, id := range identTokens(sp.text) {
			fs.liveUse[id] = true
		}
	}
	return fs
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func lineOfOff(f *lexis.File, off int) int { return f.LineOf(off) }

// isBaseCall says a call gives a client its base: a base-setting call, a
// constructor with a base key, or any call with a base key in its arguments.
func (g *Graph) isBaseCall(c lexis.Call, lx *lexicon.Lexicon) bool {
	name := c.Name()
	if lx.CallWord("base_calls", name) || lx.CallWord("base_calls", strings.Join(c.Callee, ".")) {
		return true
	}
	for _, a := range c.Args {
		if a.Name != "" && lx.CallWord("base_keys", a.Name) {
			return true
		}
		for _, p := range kvPairs(a.Text) {
			if lx.CallWord("base_keys", p.Key) {
				return true
			}
		}
	}
	return false
}

func baseLines(c lexis.Call, lx *lexicon.Lexicon) []int {
	var out []int
	name := c.Name()
	if lx.CallWord("base_calls", name) || lx.CallWord("base_calls", strings.Join(c.Callee, ".")) {
		out = append(out, c.Line)
	}
	for _, a := range c.Args {
		hit := a.Name != "" && lx.CallWord("base_keys", a.Name)
		for _, p := range kvPairs(a.Text) {
			if lx.CallWord("base_keys", p.Key) {
				hit = true
			}
		}
		if hit {
			ln := a.Line
			if ln == 0 {
				ln = c.Line
			}
			out = append(out, ln)
			// a key written on a later line of an object literal
			for _, p := range kvPairs(a.Text) {
				if lx.CallWord("base_keys", p.Key) {
					if i := strings.Index(a.Text, p.Key); i >= 0 {
						out = append(out, a.Line+strings.Count(a.Text[:i], "\n"))
					}
				}
			}
		}
	}
	return out
}

// sinkOf reads one call as a request sink; nil when it is none.
func (g *Graph) sinkOf(fs *fileSites, ci int, c lexis.Call, masked []byte, res *Resolver) *CallSite {
	lx := g.lex()
	f := fs.f
	name := c.Name()
	if c.Decl {
		return nil
	}
	if _, ok := lx.DottedSuffix("env_calls", c.Callee); ok {
		return nil // ENV.fetch("X"), os.getenv("X") read the environment
	}
	recv := c.Callee[:len(c.Callee)-1]
	// a function of the repository that wraps a sink is not a sink itself: its own
	// request is the call, and its callers are followed by the summaries
	if !fs.generated && (len(recv) == 0 || isRecv(recv[len(recv)-1])) && len(g.resolver().Index.FuncsNamed(name)) > 0 &&
		!(len(recv) == 0 && g.platformCall(f, fs.file, name)) {
		return nil
	}
	if len(recv) == 0 || isRecv(recv[len(recv)-1]) {
		name = g.sinkAlias(fs, name)
	} else if len(recv) == 1 {
		name = g.injectedSink(fs, name)
	}
	verb := lx.VerbOf(name)
	rows := lx.SinkOf(name)
	if verb == "" && len(rows) == 0 {
		return nil
	}
	recvName := ""
	if len(recv) > 0 {
		recvName = recv[len(recv)-1]
	}
	if verb != "" && len(recv) > 0 && g.nonClientReceiver(recv) {
		return nil
	}
	// a type's own member named like a verb is a declaration, not a call
	if c.Decl {
		return nil
	}
	site := &CallSite{File: fs.file, Line: c.Line, Kind: "sink", Method: verb, Recv: recvName, Scope: c.Scope, callee: c.Name()}
	site.Func, site.Params = enclosingFunc(f, c.Scope)
	text := lineText(f, c.Line)
	site.Text = clipText(text)

	graphql := false
	var row *lexicon.SinkRow
	for i := range rows {
		if rows[i].GraphQL {
			graphql = true
		}
		if rows[i].Default != "" || row == nil {
			row = &rows[i]
		}
	}
	if verb == "" && graphql && !g.graphqlReceiver(fs, c, rows) {
		// not a GraphQL client: the other rows of the name (request, send...) still apply
		graphql = false
		var rest []lexicon.SinkRow
		for _, r := range rows {
			if !r.GraphQL {
				rest = append(rest, r)
			}
		}
		if len(rest) == 0 {
			return nil
		}
		row = &rest[0]
	}
	if row != nil && site.Method == "" {
		site.Method = row.Default
	}

	// the address: a keyed argument, a key of an options object, else the first plain argument
	var urlExpr, methodExpr string
	urlIdx := -1
	var plain []int
	for i, a := range c.Args {
		if a.Name != "" {
			switch {
			case lx.CallWord("url_keys", a.Name):
				urlExpr = argValueText(a)
			case lx.CallWord("method_keys", a.Name):
				methodExpr = argValueText(a)
			}
			continue
		}
		if isObjectLiteral(a.Text) {
			// A shorthand property forwards the parameter. Later properties override it.
			var objectMethod string
			for _, p := range objectPairs(a.Text, site.Params) {
				switch {
				case lx.CallWord("url_keys", p.Key) && urlExpr == "":
					urlExpr = p.Val
				case lx.CallWord("method_keys", p.Key):
					objectMethod = p.Val
				}
			}
			if methodExpr == "" {
				methodExpr = objectMethod
			}
			continue
		}
		if m := methodOfText(a.Text); m != "" && verb == "" && !strings.Contains(a.Text, "/") {
			if methodExpr == "" {
				methodExpr = a.Text
			}
			continue
		}
		if isMethodName(a.Text, lx) && verb == "" {
			if methodExpr == "" {
				methodExpr = a.Text
			}
			continue
		}
		if urlExpr == "" && !isCtxArg(a.Text) && !isLambda(a.Text) {
			plain = append(plain, i)
		}
	}
	if urlExpr == "" {
		// the first plain argument that reads as an address, else the first
		for _, i := range plain {
			v := res.Resolve(fs.file, unwrapURL(c.Args[i].Text), c.Line)
			if cn := v.Canonical(); strings.Contains(cn, "/") || strings.Contains(cn, "://") || len(v.Parts) > 0 && (v.Parts[0].Kind == PartEnv || v.Parts[0].Kind == PartKey || v.Parts[0].Kind == PartEntry) {
				urlExpr, urlIdx = c.Args[i].Text, i
				break
			}
		}
		if urlExpr == "" && len(plain) > 0 {
			urlExpr, urlIdx = c.Args[plain[0]].Text, plain[0]
		}
	}
	if methodExpr != "" && site.Method == "" || verb == "" && methodExpr != "" {
		if m := methodOfText(methodExpr); m != "" {
			site.Method = m
		} else {
			for _, p := range site.Params {
				if p == strings.TrimSpace(methodExpr) {
					site.methodVar = p
				}
			}
		}
	}

	if graphql {
		return g.graphqlSite(fs, site, c, res)
	}
	if urlExpr == "" {
		// a verb call with no address of its own: the address is the next chained call
		if verb != "" && len(c.Args) == 0 {
			return g.chainSite(fs, site, c, masked, res)
		}
		return nil
	}
	urlExpr = unwrapURL(urlExpr)
	// the parameters of the function the sink is in stay parameters: what the sink
	// states is the wrapper's address, and its callers fill the rest
	if fn := funcScopeOf(f, c.Scope); fn >= 0 {
		res.holdParams.file, res.holdParams.scope, res.holdParams.on = fs.file, fn, true
	}
	v := res.Resolve(fs.file, urlExpr, c.Line)
	res.holdParams.on = false
	site.URL = g.fillParamMembers(res, fs, c, v)
	if base, ok := g.argBaseOfRepoFunc(fs, c, urlIdx); ok && strings.HasPrefix(site.URL.Canonical(), "/") {
		// a call of a function of the repository that takes the base address as an
		// argument: the request goes to that base and the path (W13b K2)
		site.URL = joinValue(base, site.URL)
		site.HasBase = true
	}
	return g.finishSite(fs, site, c, verb != "", urlExpr)
}

// sinkAlias follows a name bound to a sink (`const doFetch = opts.fetchImpl ?? fetch`,
// `this.send = fetch`): the sink name it stands for, else the name itself.
func (g *Graph) sinkAlias(fs *fileSites, name string) string {
	f := fs.f
	fs.indexAssigns()
	lx := g.lex()
	if lx.VerbOf(name) != "" || len(lx.SinkOf(name)) > 0 {
		return name
	}
	for _, i := range fs.assignsByName[name] {
		a := &f.Assigns[i]
		if a.Expr == "" {
			continue
		}
		for _, w := range identRe.FindAllString(a.Expr, -1) {
			if len(lx.SinkOf(w)) > 0 && lx.VerbOf(w) == "" {
				return w
			}
		}
	}
	return name
}

// injectedSink reads `deps.fetchFn(url)`: a member the file itself fills with a sink, in the defaults of
// what it is given (`const defaults = { fetchFn: fetch }`), is that sink. Every value the file writes
// there must be the same one, bare: a member bound to anything else keeps its name.
func (g *Graph) injectedSink(fs *fileSites, name string) string {
	lx := g.lex()
	if lx.VerbOf(name) != "" || len(lx.SinkOf(name)) > 0 {
		return name
	}
	fs.indexAssigns()
	sink := ""
	for _, i := range fs.assignsByName[name] {
		a := &fs.f.Assigns[i]
		if a.Kind != "member" || a.Recv != "" {
			continue
		}
		w := strings.TrimPrefix(strings.TrimSpace(a.Expr), "globalThis.")
		if len(lx.SinkOf(w)) == 0 || lx.VerbOf(w) != "" || sink != "" && sink != w {
			return name
		}
		sink = w
	}
	if sink == "" {
		return name
	}
	return sink
}

var identRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// isMethodName says an argument is the request's verb held in a variable (method, verb).
func isMethodName(s string, lx *lexicon.Lexicon) bool {
	s = strings.TrimSpace(s)
	return lx.CallWord("method_keys", s) || lx.CallWord("method_keys", strings.TrimPrefix(s, "this."))
}

func isCtxArg(s string) bool {
	s = strings.TrimSpace(s)
	return s == "ctx" || s == "context" || s == "nil" || s == "null" || s == "None" || strings.HasPrefix(s, "context.") || strings.HasPrefix(s, "ctx.")
}

func clipText(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// funcScopeOf is the nearest enclosing function scope of a scope, -1 when none.
func funcScopeOf(f *lexis.File, scope int) int {
	for _, s := range ancestors(f, scope) {
		if f.Scopes[s].Kind == lexis.ScopeFunc && f.Scopes[s].Name != "" {
			return s
		}
	}
	return -1
}

// enclosingFunc names the function a scope is in and its parameters.
func enclosingFunc(f *lexis.File, scope int) (string, []string) {
	for _, s := range ancestors(f, scope) {
		if f.Scopes[s].Kind == lexis.ScopeFunc && f.Scopes[s].Name != "" {
			return f.Scopes[s].Name, f.Scopes[s].Params
		}
	}
	return "", nil
}

// nonClientReceiver says the receiver of a verb call is a collection.
func (g *Graph) nonClientReceiver(recv []string) bool {
	lx := g.lex()
	last := recv[len(recv)-1]
	if lx.CallWord("non_client", last) || lx.CallWord("non_client", strings.Join(recv, ".")) {
		return true
	}
	toks := nameTokens(last)
	if len(toks) == 0 {
		return false
	}
	for _, t := range toks {
		if t == "client" {
			return false
		}
	}
	// the last word of the name (userMap, sessionCache) names a collection
	return lx.CallWord("non_client_lower", toks[len(toks)-1])
}

// finishSite decides whether a call is a sink: its address must read as an
// address, a relative path of a client that has a base, or the parameters of
// the enclosing function (a wrapper, followed by calls_summary.go).
func (g *Graph) finishSite(fs *fileSites, site *CallSite, c lexis.Call, verbCall bool, urlExpr string) *CallSite {
	v := site.URL
	if v.Empty() {
		return nil
	}
	canon := v.Canonical()
	first := v.Parts[0].Kind
	rel := first == PartLit && !strings.Contains(canon, "://") && !strings.HasPrefix(canon, "/")
	var base Value
	baseOK := false
	var bsrc baseSrc
	if len(c.Callee) > 1 || c.Chained {
		base, bsrc, baseOK = g.receiverBaseAt(fs, c)
	}
	hasSlash := strings.Contains(canon, "/")
	paramOnly := !v.Bound() && g.paramsOfFunc(site, v)
	if g.registersRoute(fs, c, verbCall, v, baseOK) {
		return nil
	}
	clientish := !verbCall || baseOK || g.clientReceiver(c) || site.Kind == "chain"
	ok := false
	switch {
	case strings.Contains(canon, "://"), strings.HasPrefix(canon, "/"):
		ok = clientish
	case first == PartEnv || first == PartKey || first == PartEntry:
		ok = clientish
	case rel && baseOK:
		ok = true
	case rel && hasSlash && !verbCall:
		ok = true
	case paramOnly:
		ok = clientish
	case v.Bound() && hasSlash:
		ok = clientish
	case first == PartParam && isRecvHead(v.Parts[0].Text):
		// the base is a field of the object that sends (this.options.baseUrl): the sink adds it
		ok = clientish
	case !v.Known() && !verbCall:
		// an address the code does not spell here (SENDGRID[region]): claims may name a definition
		site.Cands = g.candidateAddresses(fs, urlExpr)
		ok = len(site.Cands) > 0
	}
	if !ok {
		if clientish && !verbCall || verbCall && g.clientReceiver(c) {
			site.Kind = "opaque"
			return site
		}
		return nil
	}
	if baseOK && (rel || strings.HasPrefix(canon, "/")) {
		site.URL = joinValue(base, v)
		site.HasBase = true
	} else if baseOK && paramOnly && first == PartParam && g.paramsOfFunc(site, base) {
		// a wrapper whose receiver is built on an element of a table its own parameter
		// selects (W13b K1): the address is the element and the path the wrapper is given,
		// and each caller's word picks the entry
		site.URL = appendValue(base, v)
		site.HasBase = true
	}
	if baseOK {
		site.BaseFile, site.BaseLine = bsrc.File, bsrc.Line
	}
	g.noteSummary(fs, site, c)
	return site
}

// paramsOfFunc says the value is made of the parameters of the function the
// site is in (and pieces the code does not fix): at least one piece is a
// parameter. A caller fills them.
func (g *Graph) paramsOfFunc(site *CallSite, v Value) bool {
	n := 0
	for _, p := range v.Parts {
		if p.Kind == PartIndex {
			for _, fp := range site.Params {
				if fp == p.Key {
					n++
				}
			}
			continue
		}
		if p.Kind != PartParam {
			continue
		}
		head := strings.Split(p.Text, ".")[0]
		for _, fp := range site.Params {
			if fp == head {
				n++
			}
		}
	}
	return n > 0
}

// clientReceiver says the receiver of a call is named like an HTTP client: a
// word of the lexicon's client_words is a whole word of the receiver's name
// (client, httpClient, rest_template, okHttp), not a part of another word.
func (g *Graph) clientReceiver(c lexis.Call) bool {
	if len(c.Callee) < 2 {
		return c.Chained
	}
	words := g.lex().Calls.ClientWords
	for _, tok := range nameTokens(strings.Join(c.Callee[:len(c.Callee)-1], ".")) {
		for _, w := range words {
			if tok == w || len(w) >= 4 && strings.HasSuffix(tok, w) {
				return true
			}
		}
	}
	return false
}

// nameTokens splits an identifier path into lower-case words at dots, underscores,
// dashes and camel-case humps (apiRouter -> api, router; HTTPClient -> http, client).
func nameTokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && len(cur) > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(rs[i-1])):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return out
}

// registersRoute says a verb call is the registration of a handler, not a
// request: it is written as an annotation, or its address is a path (no scheme,
// no host, no environment) and a later argument is a function value (a lambda,
// a function literal, or a reference to a function the repository declares), or
// its receiver is a variable the code index shows built by a router/app
// constructor of the lexicon. A client with a known base is never a router.
func (g *Graph) registersRoute(fs *fileSites, c lexis.Call, verbCall bool, v Value, baseOK bool) bool {
	if !verbCall || baseOK || len(v.Parts) == 0 {
		return false
	}
	if f := fs.f; f != nil && strings.HasPrefix(f.LineText(c.Line), "@") {
		return true // a decorator or annotation line
	}
	canon := v.Canonical()
	if v.Parts[0].Kind != PartLit || strings.Contains(canon, "://") {
		return false
	}
	idx := g.resolver().Index
	for i, a := range c.Args {
		if i == 0 {
			continue
		}
		if isFuncValue(a.Text) {
			return true
		}
		if ref := lastIdent(a.Text); ref != "" && len(idx.FuncsNamed(ref)) > 0 {
			return true
		}
	}
	if len(c.Callee) >= 2 && g.routerVariable(fs.file, c.Callee[0]) {
		return strings.HasPrefix(canon, "/") || !hasScheme(canon)
	}
	return false
}

func hasScheme(s string) bool { return strings.Contains(s, "://") }

var funcLiteralRe = regexp.MustCompile(`^\s*(?:async\s+)?(?:function\b|func\s*\(|def\s|lambda\b|fn\s*\(|\|[^|]*\|)`)

// isFuncValue says an argument's text is a function value: an arrow or block
// lambda, or a function literal.
func isFuncValue(e string) bool { return isLambda(e) || funcLiteralRe.MatchString(e) }

// lastIdent returns the identifier an argument is made of when it is a plain
// (dotted, `::`, `this.`) name, "" otherwise.
func lastIdent(e string) string {
	e = strings.TrimSpace(e)
	if e == "" || !plainRefRe.MatchString(e) {
		return ""
	}
	if i := strings.LastIndexAny(e, ".:"); i >= 0 {
		e = e[i+1:]
	}
	return e
}

var plainRefRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:(?:\.|::)[A-Za-z_$][\w$]*)*$`)

// routerVariable says name is, in file, a value the route model registers routes on and mounts or is mounted
// by: a router the code builds, whatever constructor made it (spec W8).
func (g *Graph) routerVariable(file, name string) bool {
	c := g.domainConfig
	if c == nil || c.RouteModel == nil {
		return false
	}
	m := c.RouteModel
	for n, nd := range m.Nodes {
		if nd.File != file || nd.Name != name || nd.Kind != "var" && nd.Kind != "value" {
			continue
		}
		hasSite, touched := false, nd.Own != nil || nd.Sub
		for _, s := range m.Sites {
			if s.Node == n {
				hasSite = true
				break
			}
		}
		for _, mt := range m.Mounts {
			touched = touched || mt.From == n || mt.To == n
		}
		if hasSite && touched {
			return true
		}
	}
	return false
}

var calleeNameRe = regexp.MustCompile(`([A-Za-z_$][\w$]*(?:(?:\.|::)[A-Za-z_$][\w$]*)*)\s*\(`)

// noteSummary records a sink whose address is made of the enclosing function's
// parameters only (a pass-through wrapper), or that sits in generated code.
func (g *Graph) noteSummary(fs *fileSites, site *CallSite, c lexis.Call) {
	if site.Func == "" {
		return
	}
	paramOnly := !site.URL.Bound() && g.paramsOfFunc(site, site.URL)
	if !paramOnly && !fs.generated {
		return
	}
	fs.summaries = append(fs.summaries, sinkSummary{site: site, fn: site.Func, fnScope: site.Scope, params: site.Params, methodVar: site.methodVar})
}

// chainSite reads `recv.get().uri(x)`: the verb call carries the verb, a later
// chained call of the same statement carries the address.
func (g *Graph) chainSite(fs *fileSites, site *CallSite, c lexis.Call, masked []byte, res *Resolver) *CallSite {
	lx := g.lex()
	rest := masked[minInt(c.End, len(masked)):]
	limit := minInt(len(rest), 1200)
	rest = rest[:limit]
	// the statement ends at a blank line or a `;`
	text := string(rest)
	for i := 0; i < len(text); {
		// skip whitespace and the argument lists of chained calls up to the next `.name`
		j := i
		for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '\n' || text[j] == '\r') {
			j++
		}
		if j >= len(text) {
			break
		}
		if strings.HasPrefix(text[j:], "?.") || text[j] == '.' || strings.HasPrefix(text[j:], "->") {
			k := j + 1
			if strings.HasPrefix(text[j:], "?.") || strings.HasPrefix(text[j:], "->") {
				k = j + 2
			}
			for k < len(text) && (text[k] == ' ' || text[k] == '\n' || text[k] == '\t' || text[k] == '\r') {
				k++
			}
			e := k
			for e < len(text) && (text[e] == '_' || text[e] == '$' || text[e] >= '0' && text[e] <= '9' || text[e] >= 'a' && text[e] <= 'z' || text[e] >= 'A' && text[e] <= 'Z') {
				e++
			}
			nm := text[k:e]
			// the opener of the argument list or lambda
			o := e
			for o < len(text) && (text[o] == ' ' || text[o] == '\t') {
				o++
			}
			if o >= len(text) {
				break
			}
			if text[o] != '(' && text[o] != '{' {
				i = e
				continue
			}
			closeAt := matchClose(text, o)
			if closeAt < 0 {
				break
			}
			inner := text[o+1 : closeAt]
			if lx.CallWord("chain_urls", nm) {
				args := splitTop(inner, ',')
				first := strings.TrimSpace(args[0])
				if isLambda(first) || text[o] == '{' {
					first = lambdaBody(first)
				}
				first = unwrapURL(first)
				if first == "" {
					return nil
				}
				// a template argument (`uri("/x/{id}", id)`) is a path with parameters
				// the evidence line is where the address is spelled when the chain spells it
				// with a literal, else the statement's first line (the verb call)
				if ln := fs.f.LineOf(c.End + o); ln > 0 && strings.ContainsAny(first, "\"'`") {
					site.Line = ln
					site.Text = clipText(lineText(fs.f, ln))
				}
				v := res.Resolve(fs.file, first, site.Line)
				site.URL = v
				site.Kind = "chain"
				return g.finishSite(fs, site, c, true, first)
			}
			i = closeAt + 1
			continue
		}
		break
	}
	return nil
}

// matchClose returns the index of the bracket closing the one at s[o].
func matchClose(s string, o int) int {
	depth := 0
	var q byte
	for i := o; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q && s[i-1] != '\\' {
				q = 0
			}
		case c == '"' || c == '\'' || c == '`':
			q = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// graphqlReceiver says the receiver of a call was built by one of the row's
// constructors.
func (g *Graph) graphqlReceiver(fs *fileSites, c lexis.Call, rows []lexicon.SinkRow) bool {
	if len(c.Callee) < 2 {
		return false
	}
	name := c.Callee[len(c.Callee)-2]
	f := fs.f
	for _, a := range f.Assigns {
		if a.Name != name {
			continue
		}
		for _, r := range rows {
			for _, ctor := range r.ReceiverCtors {
				if strings.Contains(a.Expr, ctor+"(") || strings.Contains(a.Expr, ctor+"<") {
					return true
				}
			}
		}
	}
	return false
}

// graphqlSite is a GraphQL request: always a POST to the endpoint the client
// was built with.
func (g *Graph) graphqlSite(fs *fileSites, site *CallSite, c lexis.Call, res *Resolver) *CallSite {
	base, ok := g.receiverBase(fs, c)
	if !ok {
		return nil
	}
	site.Method = "POST"
	site.Kind = "graphql"
	site.URL = base
	site.HasBase = true
	if a := base.Address(); len(a.Path) == 0 {
		site.URL = joinValue(base, litValue("/graphql"))
	}
	return site
}

func (g *Graph) lineHoldsLive(fs *fileSites, line int, text string) bool {
	if fs.f == nil || line < 1 {
		return false
	}
	ls := strings.Split(string(fs.f.Masked()), "\n")
	return line-1 < len(ls) && strings.Contains(ls[line-1], text)
}

func isRecvHead(name string) bool {
	return isRecv(strings.Split(name, ".")[0])
}

var quotedRe = regexp.MustCompile("'([^'\\n]*)'|\"([^\"\\n]*)\"|`([^`\\n]*)`")

// candidateAddresses lists the address-shaped strings of the definitions the
// identifiers of an expression name.
func (g *Graph) candidateAddresses(fs *fileSites, expr string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(def string) {
		for _, m := range quotedRe.FindAllStringSubmatch(def, -1) {
			v := m[1] + m[2] + m[3]
			if len(v) >= 4 && (strings.Contains(v, "://") || strings.HasPrefix(v, "/")) && !seen[v] && len(out) < 8 {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	idx := g.resolver().Index
	for _, w := range identRe.FindAllString(expr, -1) {
		for _, a := range fs.f.Assigns {
			if a.Name == w {
				add(a.Expr)
			}
		}
		for _, d := range idx.DefsNamed(w) {
			add(d.Expr)
		}
	}
	return out
}

var identTokenRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// identTokens lists the identifiers of a piece of code (string literals and numbers left out by the callers' masks
// where they matter; a name is a name wherever it is).
func identTokens(s string) []string {
	var out []string
	for _, m := range identTokenRe.FindAllString(s, -1) {
		out = append(out, m)
	}
	return out
}

// reachHolder asks the route reach (spec W10 D5) whether a line lies in a holder nothing references.
func (c *ConfigHosts) reachHolder(file string, line int, functions bool) (string, bool) {
	if c == nil {
		return "", false
	}
	return c.RouteReach.HolderAt(file, line, functions)
}
