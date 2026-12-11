package graph

import (
	"fmt"
	"log"
	"path"
	"regexp"
	"strings"
	"sync"
)

// Precision (spec W4): facts the scan should not produce. Every drop and every
// rename here rests on something the files show, and says what it was in the
// log ("precision: …") and in Graph.PrecisionDrops; nothing is dropped as a
// guess. The checks run over the facts of a resolve before they become nodes
// (precisionEndpoints, precisionModel, precisionChannel).

// ClientSpec is an OpenAPI document a client generator reads
// (openapitools.json inputSpec): the repository calls that API, it does not
// serve it, so the document's paths are no endpoints of this repository.
type ClientSpec struct {
	File      string // the spec
	Generator string // generatorName, "" when not stated
	By        string // the file that names the spec as the generator's input
	Line      int
	Text      string
}

// ProtoService is one gRPC service of a .proto file. Package is the proto
// `package`, Methods the rpc names. ClientCopy says the repository holds the
// contract for calling it: a client stub is used, no server is registered.
type ProtoService struct {
	File       string
	Package    string
	Service    string
	Methods    []string
	ClientCopy bool
	Note       string // what showed the copy to be a client's
	Line       int    // 1-based line of `service X {`
	Text       string // that line, the evidence anchor
}

// ChannelRename says that the channel name From, written in Scope (a file, ""
// = anywhere), is called To: the queue a Celery task goes to, the endpoint name
// a MassTransit formatter makes of a consumer. An empty To says From is no
// channel at all (a task nothing routes). SiteFile/SiteLine cite what shows it.
type ChannelRename struct {
	From, To, Scope  string
	Reason           string
	SiteFile, SiteLn string
}

// PrecisionDrops lists what the last resolve dropped or renamed on evidence,
// one line each; tests and the debug log read it.
func (g *Graph) PrecisionDrops() []string {
	if g.precision == nil {
		return nil
	}
	g.precision.mu.Lock()
	defer g.precision.mu.Unlock()
	return append([]string(nil), g.precision.lines...)
}

type precisionSink struct {
	mu    sync.Mutex
	lines []string
}

// precisionFact is precisionNote plus a ledger row about the fact f.
func (g *Graph) precisionFact(file string, f Fact, outcome, code, what, why string) {
	g.precisionNote(file, what, why)
	g.noteFact(StagePrecision, file, f, outcome, code, why)
}

func (g *Graph) precisionNote(file, what, why string) {
	line := fmt.Sprintf("%s: %s: %s", file, what, why)
	if g.precision != nil {
		g.precision.mu.Lock()
		defer g.precision.mu.Unlock()
		for _, l := range g.precision.lines {
			if l == line {
				return // the same decision, taken again by a later pass of the resolve
			}
		}
		if len(g.precision.lines) < 5000 {
			g.precision.lines = append(g.precision.lines, line)
		}
	}
	log.Printf("precision: %s", line)
}

// notRouteSegments are directories whose files hold test doubles and sample
// data: they serve no route.
var notRouteSegments = map[string]bool{
	"fixtures": true, "fixture": true, "__fixtures__": true, "mocks": true, "mock": true, "__mocks__": true,
	"testdata": true, "test-data": true, "test_data": true, "stubs": true, "__snapshots__": true,
}

// isNonRouteSiteFile says a file serves no route: a test, a fixture, a mock or
// a stub, by the scan's own tests-layer classification, directory and naming.
// A config or document file is not one: gateway tables and OpenAPI documents
// state routes.
func isNonRouteSiteFile(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	if LayerOf(p) == LayerTests {
		return true
	}
	low := strings.ToLower(p)
	for _, seg := range strings.Split(path.Dir(low), "/") {
		if notRouteSegments[seg] {
			return true
		}
	}
	base := path.Base(p)
	stem := strings.TrimSuffix(base, path.Ext(base))
	switch strings.ToLower(path.Ext(base)) {
	case ".java", ".kt", ".kts", ".scala", ".groovy", ".cs", ".php", ".rb", ".swift":
		for _, suf := range []string{"Test", "Tests", "IT", "ITCase", "Spec", "Specs"} {
			if len(stem) > len(suf) && strings.HasSuffix(stem, suf) && stem[len(stem)-len(suf)-1] != '_' {
				return true
			}
		}
		if strings.HasSuffix(stem, "_spec") || strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "Mock") || strings.HasPrefix(stem, "Fake") {
			return true
		}
	case ".py":
		if strings.HasPrefix(stem, "test_") || strings.HasSuffix(stem, "_test") || stem == "conftest" {
			return true
		}
	case ".go":
		if strings.HasSuffix(stem, "_test") {
			return true
		}
	}
	return strings.Contains(stem, ".mock") || strings.Contains(stem, ".stub") || strings.HasSuffix(stem, "_mock")
}

var (
	// a path segment that spells a constant: Class.NAME, Class.Inner.NAME or UPPER_SNAKE_WITH_UNDERSCORE
	constSegRe  = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)+$`)
	constUpper  = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
	upperMember = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	bareIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	grpcPathRe  = regexp.MustCompile(`^[A-Za-z_][\w.]*$`)
)

// isConstSegment says a path segment is written as a constant reference. An
// ordinary file-like segment ("swagger.json", "v1.0") is not: only a first part
// that starts upper-case followed by an upper-case member, or UPPER_SNAKE.
func isConstSegment(seg string) bool {
	if constUpper.MatchString(seg) {
		return true
	}
	if !constSegRe.MatchString(seg) {
		return false
	}
	parts := strings.Split(seg, ".")
	last := parts[len(parts)-1]
	return parts[0][0] >= 'A' && parts[0][0] <= 'Z' && upperMember.MatchString(last) && len(last) > 1
}

// PathConst resolves a constant reference written in a route (ApiPaths.BY_ID,
// BASE_PATH) to its path value. The constant must be defined once, or by every
// definition with the same value (the value resolver's constant rule).
func (c *ConfigHosts) PathConst(expr string) (StringConst, bool) {
	k, ok := c.ConstNamed(strings.TrimSpace(expr), nil)
	return k, ok && k.Value != ""
}

// brokenPath says why a route path is structurally broken ("" when it is not):
// an unclosed parameter brace or bracket, a quote, a space.
func brokenPath(p string) string {
	if strings.ContainsAny(p, " \t\n\"'`") {
		return "the path holds a space or a quote"
	}
	for _, pair := range [][2]rune{{'{', '}'}, {'[', ']'}, {'(', ')'}, {'<', '>'}} {
		open, depth := 0, 0
		for _, r := range p {
			switch r {
			case pair[0]:
				open++
				depth++
			case pair[1]:
				depth--
				if depth < 0 {
					return fmt.Sprintf("unbalanced %c%c in the path", pair[0], pair[1])
				}
			}
		}
		if depth != 0 || open < 0 {
			return fmt.Sprintf("unbalanced %c%c in the path", pair[0], pair[1])
		}
	}
	return ""
}

var (
	paramAccessorRe = `(?:PathValue|URLParam|PathParam|PathVariable|RouteValue|getPathVariable|route_param|Param|Vars|params|param)`
)

// routeLiteralRe finds a route declaration that spells seg in a string
// literal: an annotation, a registration call, a route DSL line.
func routeLiteralRe(seg string) *regexp.Regexp {
	q := regexp.QuoteMeta(seg)
	return regexp.MustCompile(`(?i)(?:mapping|route|handle|handlefunc|get|post|put|patch|delete|head|options|any|use|path|url|controller|resource|resources|match)\b\s*\(?\s*(?:\w+\s*=\s*)?[\{\[]?\s*["'` + "`" + `][^"'` + "`" + `\n]*\b` + q + `\b`)
}

// nameAsPath is the evidence that an endpoint path is a name, not a route: every
// literal segment of path is, in this file, the argument of a path-parameter
// accessor (r.PathValue("sensorID")) or the name of a method, and no route
// declaration spells it. Returns the reason.
func nameAsPath(src, p string) string {
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s == "" || strings.HasPrefix(s, ":") || strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			continue
		}
		segs = append(segs, s)
	}
	if len(segs) == 0 {
		return ""
	}
	why := ""
	for _, s := range segs {
		if !bareIdentRe.MatchString(s) {
			return ""
		}
		q := regexp.QuoteMeta(s)
		// every pattern below spells the segment itself: they are tried on the few lines around each place the file
		// writes it, never on the whole file
		var local [3]*regexp.Regexp
		compile := func() {
			if local[0] == nil {
				local[0] = routeLiteralRe(s)
				local[1] = regexp.MustCompile(paramAccessorRe + `\s*[(\[.]\s*[("']*\s*["'` + "`" + `]` + q + `["'` + "`" + `]`)
				local[2] = regexp.MustCompile(`\b(?:function|def|fun|func|fn)\s+` + q + `\s*[(<]`)
			}
		}
		lit, acc, fn := false, false, false
		for from := 0; ; {
			i := strings.Index(src[from:], s)
			if i < 0 {
				break
			}
			i += from
			from = i + len(s)
			compile()
			win := src[lineWindowStart(src, i, 4):lineWindowEnd(src, i+len(s), 2)]
			lit = lit || local[0].MatchString(win)
			acc = acc || local[1].MatchString(win)
			fn = fn || local[2].MatchString(win)
			if lit {
				return ""
			}
		}
		switch {
		case acc:
			why = "a path parameter's name (the argument of its accessor), written as a literal route segment"
		case fn:
			why = "a method name written as a route segment; no route declaration spells it"
		default:
			return ""
		}
	}
	return why
}

// splitConstPath replaces the constant references of path (and keeps what is
// literal). ok is false when a reference cannot be resolved; refs lists the
// constants used.
func (g *Graph) substituteConsts(p string) (out string, refs []StringConst, unresolved string) {
	segs := strings.Split(p, "/")
	var res []string
	for _, s := range segs {
		if s == "" || !isConstSegment(s) {
			res = append(res, s)
			continue
		}
		k, ok := g.domainConfig.PathConst(s)
		if !ok {
			return "", nil, s
		}
		refs = append(refs, k)
		res = append(res, strings.Trim(k.Value, "/"))
	}
	out = strings.Join(res, "/")
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	return out, refs, ""
}

var (
	springClassMapRe = regexp.MustCompile(`@RequestMapping\s*\(([^)]*)\)`)
	javaTypeDeclRe   = regexp.MustCompile(`(?m)^[ \t]*(?:public\s+|open\s+|abstract\s+|final\s+|internal\s+|data\s+)*(?:class|interface|object)\s+(\w+)`)
	springArgIdentRe = regexp.MustCompile(`^(?:\w+\s*=\s*)?(?:\{\s*)?([A-Za-z_][\w.]*)\s*\}?$`)
	springArgLitRe   = regexp.MustCompile(`"([^"]*)"`)
)

// springClassBase is the class-level @RequestMapping path of the type that
// holds line, with the line that declares it. "" when there is none.
func (g *Graph) springClassBase(file, src string, line int) (base string, site PrefixSite) {
	ext := strings.ToLower(path.Ext(file))
	if ext != ".java" && ext != ".kt" && ext != ".kts" {
		return "", PrefixSite{}
	}
	lines := strings.Split(src, "\n")
	if line <= 0 || line > len(lines) {
		return "", PrefixSite{}
	}
	off := 0
	for i := 0; i < line-1; i++ {
		off += len(lines[i]) + 1
	}
	var declAt int = -1
	for _, m := range javaTypeDeclRe.FindAllStringIndex(src[:off], -1) {
		declAt = m[0]
	}
	if declAt < 0 {
		return "", PrefixSite{}
	}
	from := declAt - 600
	if from < 0 {
		from = 0
	}
	window := src[from:declAt]
	if i := strings.LastIndex(window, "}\n"); i >= 0 {
		window = window[i:]
		from += i
	}
	ms := springClassMapRe.FindAllStringSubmatchIndex(window, -1)
	if len(ms) == 0 {
		return "", PrefixSite{}
	}
	m := ms[len(ms)-1]
	arg := strings.TrimSpace(window[m[2]:m[3]])
	val := ""
	if l := springArgLitRe.FindStringSubmatch(arg); l != nil && !strings.Contains(arg, "method") {
		val = l[1]
	} else if id := springArgIdentRe.FindStringSubmatch(arg); id != nil {
		if k, ok := g.domainConfig.PathConst(id[1]); ok {
			val = k.Value
		}
	}
	if strings.TrimSpace(val) == "" {
		return "", PrefixSite{}
	}
	ln := strings.Count(src[:from+m[0]], "\n") + 1
	text := ""
	if ln-1 < len(lines) {
		text = strings.TrimSpace(lines[ln-1])
	}
	return val, PrefixSite{File: file, Line: ln, Text: text}
}

// constSiteOf cites the declaration of a constant.
func constSiteOf(k StringConst) PrefixSite {
	return PrefixSite{File: k.File, Line: k.Line, Text: k.Text}
}

// lineHolding finds the 1-based line of src that holds needle, preferring want.
func lineHolding(src, needle string, want int) (int, string) {
	lines := strings.Split(src, "\n")
	if want > 0 && want <= len(lines) && strings.Contains(lines[want-1], needle) {
		return want, strings.TrimSpace(lines[want-1])
	}
	for i, l := range lines {
		if strings.Contains(l, needle) {
			return i + 1, strings.TrimSpace(l)
		}
	}
	return 0, ""
}

// endpointPathField points at the field an endpoint fact states its path in.
func endpointPathField(f *Fact) *string {
	if f.Target != "" {
		return &f.Target
	}
	return &f.To
}

// grpcMethod reports a gRPC endpoint fact.
func isGRPCFact(f Fact) bool { return strings.EqualFold(strings.TrimSpace(f.Method), "GRPC") }

// grpcRPCKey reads a gRPC route written as "[/]pkg.Service/Method".
func grpcRPCKey(p string) (svc, method string, hasMethod bool) {
	p = strings.Trim(strings.TrimSpace(p), "/")
	svc, method, hasMethod = strings.Cut(p, "/")
	return svc, method, hasMethod && method != ""
}

// protoFor finds the proto service named by a gRPC route's service part (its
// last dotted segment): one proto service of that name, or none.
func (c *ConfigHosts) protoFor(svc string) (ProtoService, bool) {
	if c == nil {
		return ProtoService{}, false
	}
	short := svc
	if i := strings.LastIndex(svc, "."); i >= 0 {
		short = svc[i+1:]
	}
	var hit ProtoService
	n := 0
	for _, p := range c.ProtoServices {
		if p.Service == short {
			if n > 0 && (p.Package != hit.Package) {
				return ProtoService{}, false
			}
			hit, n = p, n+1
		}
	}
	return hit, n > 0
}

// fixGRPC settles the key of a gRPC endpoint fact: `package.Service/Method`
// as the .proto declares it. Returns the key, "" with why when the fact is no
// endpoint (a service with no method, the contract copy of a client).
func (g *Graph) fixGRPC(file string, f Fact) (key string, site PrefixSite, drop string) {
	p := endpointFactPath(f)
	svc, method, hasMethod := grpcRPCKey(p)
	if !grpcPathRe.MatchString(svc) {
		return "", site, "the gRPC route is no package.Service name"
	}
	proto, known := g.domainConfig.protoFor(svc)
	if known && proto.ClientCopy {
		return "", site, fmt.Sprintf("%s is a client copy of the contract: %s", proto.Service, proto.Note)
	}
	if !hasMethod {
		return "", site, "a gRPC endpoint is package.Service/Method; this one has no method"
	}
	if known {
		for _, m := range proto.Methods {
			if m == method {
				svc = proto.Package + "." + proto.Service
				if proto.Package == "" {
					svc = proto.Service
				}
				if proto.Line > 0 && proto.Text != "" {
					site = PrefixSite{File: proto.File, Line: proto.Line, Text: proto.Text}
				}
				break
			}
		}
	}
	return svc + "/" + method, site, ""
}

// precisionEndpoints removes the endpoint facts that serve no route, settles
// the spelling of the ones that do, and resolves constants written in paths.
// Facts the config pass made (Origin config-use) are the files' own text and
// stay.
func (g *Graph) precisionEndpoints(files []fileFacts) {
	c := g.domainConfig
	declFiles := map[string]string{}
	var specs map[string]ClientSpec
	if c != nil {
		for _, d := range c.DeclaredCalls {
			declFiles[d.File] = d.Style
		}
		for _, s := range c.ClientSpecs {
			if specs == nil {
				specs = map[string]ClientSpec{}
			}
			specs[s.File] = s
		}
	}
	for i := range files {
		fp := files[i].filePath
		hasEndpoint := false
		for _, f := range files[i].facts {
			if f.Kind == "endpoint" && f.Origin != configUseOrigin {
				hasEndpoint = true
				break
			}
		}
		if !hasEndpoint {
			continue
		}
		fileWhy := ""
		switch {
		case isNonRouteSiteFile(fp):
			fileWhy = "a test, fixture or mock file serves no endpoint"
		case specs[fp].File != "":
			s := specs[fp]
			fileWhy = fmt.Sprintf("an API description a client generator reads (%s:%d, generator %q): the repository calls it, it does not serve it", s.By, s.Line, s.Generator)
		case declFiles[fp] != "":
			fileWhy = "a declarative " + declFiles[fp] + " client interface: its routes are calls, not endpoints"
		}
		var src string
		srcOK, srcRead := false, false
		readSrc := func() (string, bool) {
			if !srcRead {
				src, srcOK = g.readSourceForConfig(fp)
				srcRead = true
			}
			return src, srcOK
		}
		verdict, verdictWhy, verdictSet := ServerUnknown, "", false
		kept := files[i].facts[:0]
		for _, f := range files[i].facts {
			if f.Kind != "endpoint" || f.Origin == configUseOrigin {
				kept = append(kept, f)
				continue
			}
			label := strings.TrimSpace(f.Method + " " + endpointFactPath(f))
			if fileWhy != "" {
				g.precisionFact(fp, f, OutcomeDropped, CodeEpFileNotServer, "endpoint "+label, fileWhy)
				continue
			}
			if isGRPCFact(f) {
				if s, ok := readSrc(); ok && len(s) < maxConfigSourceRead && !GRPCServerEvidence(fp, s) {
					g.precisionFact(fp, f, OutcomeDropped, CodeEpGRPCNoServer, "endpoint "+label, "a gRPC endpoint comes from a gRPC server registration (Register*Server, @GrpcService, MapGrpcService, add_*Servicer_to_server, @GrpcMethod); this file has none")
					continue
				}
				key, site, why := g.fixGRPC(fp, f)
				if why != "" {
					g.precisionFact(fp, f, OutcomeDropped, CodeEpGRPCKey, "endpoint "+label, why)
					continue
				}
				written := endpointFactPath(f)
				if strings.Trim(written, "/") != key && site.Line > 0 {
					// the file shows the route as it wrote it; the .proto line
					// vouches for the spelling
					g.precisionFact(fp, f, OutcomeRewritten, CodeEpGRPCRespelled, "endpoint "+label, "gRPC key spelled "+key+" as the .proto declares it")
					f.InFilePath = written
					f.PrefixSites = append(f.PrefixSites, site)
				}
				*endpointPathField(&f) = "/" + key // the node name drops the slash (normalizeEndpointKey)
				kept = append(kept, f)
				continue
			}
			if verdict == ServerUnknown && !verdictSet {
				// a file the route engine reads is judged by its registration sites (W7-EP-NO-SITE);
				// the text rules here decide only for the files of families the engine does not read
				// a file read only in part (the registration may lie past what was read) is unknown
				if s, ok := readSrc(); ok && len(s) < maxConfigSourceRead && !g.engineFile(fp) {
					verdict, verdictWhy = FileServerEvidence(fp, s)
				}
				verdictSet = true
			}
			anchoredOK := false
			if verdict == ServerNo && c != nil && g.lex().EngineFile(fp) {
				// the text rules no longer decide alone for a file of a family the engine reads (spec W10 D1.4): a claim
				// whose anchor the file writes, beside a registration, in code the entry points reach, stands as a site of
				// its own. A file of any other family stays judged by the text rules: nothing there says what is served.
				if line, _, ok := g.claimAnchor(fp, f, endpointFactPath(f), c, nil); ok {
					if reached, _ := c.RouteReach.At(fp, line); reached {
						g.note(Disposition{File: fp, Line: f.Line, Kind: "endpoint", Origin: OriginModelAnchored, Stage: StagePrecision, Raw: rawFact(f), Outcome: OutcomeKept, Code: CodeEpAnchored,
							Detail: "the file shows no server evidence (" + verdictWhy + ") but writes the route's anchor at line " + itoa(line)})
						anchoredOK = true
					}
				}
			}
			if verdict == ServerNo && !anchoredOK {
				g.precisionFact(fp, f, OutcomeDropped, CodeEpNoServerEvidence, "endpoint "+label, "no server route evidence in the file ("+verdictWhy+"): a client, script or page router calls or names routes, it serves none")
				continue
			}
			p := endpointFactPath(f)
			if np, note, why := endpointPathHygiene(fp, p); why != "" {
				g.precisionFact(fp, f, OutcomeDropped, CodeEpPathHygiene, "endpoint "+label, why)
				continue
			} else if np != p {
				g.precisionFact(fp, f, OutcomeRewritten, CodeEpPathRespelled, "endpoint "+label, note+": "+np)
				*endpointPathField(&f) = np
				p = np
			}
			if why := brokenPath(p); why != "" {
				g.precisionFact(fp, f, OutcomeDropped, CodeEpBrokenPath, "endpoint "+label, why)
				continue
			}
			if s, ok := readSrc(); ok {
				if why := nameAsPath(s, p); why != "" {
					g.precisionFact(fp, f, OutcomeDropped, CodeEpNameAsPath, "endpoint "+label, why)
					continue
				}
			}
			if c != nil && hasConstSegment(p) {
				nf, why := g.resolveConstEndpoint(fp, f, p, readSrc)
				if why != "" {
					g.precisionFact(fp, f, OutcomeDropped, CodeEpConstUnresolved, "endpoint "+label, why)
					continue
				}
				f = nf
			}
			kept = append(kept, f)
		}
		files[i].facts = kept
	}
}

func hasConstSegment(p string) bool {
	for _, s := range strings.Split(p, "/") {
		if s != "" && isConstSegment(s) {
			return true
		}
	}
	return false
}

// resolveConstEndpoint replaces a constant written in an endpoint's path with
// its value and anchors the fact to the line that writes the constant (the
// declaration of the constant is a second evidence row). A constant nothing
// defines drops the fact: a path never keeps an identifier.
func (g *Graph) resolveConstEndpoint(fp string, f Fact, p string, readSrc func() (string, bool)) (Fact, string) {
	out, refs, bad := g.substituteConsts(p)
	if bad != "" {
		if !upperMember.MatchString(bad[strings.LastIndex(bad, ".")+1:]) && !constUpper.MatchString(bad) {
			return f, "" // a file-like segment (Index.html), not a constant
		}
		return f, fmt.Sprintf("the constant %s in the path is defined nowhere in the repository", bad)
	}
	src, ok := readSrc()
	if !ok {
		return f, "the constant is resolvable but the file cannot be read to anchor the path"
	}
	expr := ""
	for _, s := range strings.Split(p, "/") {
		if s != "" && isConstSegment(s) {
			expr = s
			break
		}
	}
	line, text := lineHolding(src, expr, f.Line)
	if line == 0 {
		return f, fmt.Sprintf("the constant %s is not written in the file", expr)
	}
	sites := []PrefixSite{}
	for _, k := range refs {
		if k.File != "" && k.Line > 0 && k.Text != "" {
			sites = append(sites, constSiteOf(k))
		}
	}
	// the class-level mapping the method path hangs under, unless the path
	// already carries it
	if base, site := g.springClassBase(fp, src, line); base != "" {
		b := "/" + strings.Trim(base, "/")
		if out != b && !strings.HasPrefix(out, b+"/") {
			out = joinRoutePath(b, out)
			if site.Line > 0 && site.Text != "" {
				sites = append(sites, site)
			}
		}
	}
	g.precisionFact(fp, f, OutcomeRewritten, CodeEpConstResolved, "endpoint "+strings.TrimSpace(f.Method+" "+p), "constant resolved: "+out)
	*endpointPathField(&f) = out
	f.Origin, f.Line, f.Text, f.EvidenceText = configUseOrigin, line, text, text
	f.ComposedRoute = true
	f.PrefixSites = append(f.PrefixSites, sites...)
	return f, ""
}

// lineWindowStart is the offset of the start of the line n lines above the one holding off.
func lineWindowStart(src string, off, n int) int {
	for ; n >= 0 && off > 0; n-- {
		j := strings.LastIndexByte(src[:off], '\n')
		if j < 0 {
			return 0
		}
		if n == 0 {
			return j + 1
		}
		off = j
	}
	return off
}

// lineWindowEnd is the offset of the end of the line n lines below the one holding off.
func lineWindowEnd(src string, off, n int) int {
	for ; n >= 0 && off < len(src); n-- {
		j := strings.IndexByte(src[off:], '\n')
		if j < 0 {
			return len(src)
		}
		off += j + 1
	}
	return minI(off, len(src))
}
