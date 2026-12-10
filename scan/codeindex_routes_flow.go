package scan

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Routes from data flow (spec W8 B1-B3). The lexicon-driven readers of the engine decide that a
// call mounts, scopes or prefixes by the callee's NAME. This pass decides it from structure:
//
//   - a chain `h(..).l1(..).l2(..)` produces one value; every link acts on it, and a link that
//     carries a path and no handler (a PREFIX LINK) gives the links after it that path;
//   - a call with a lambda or a trailing block opens a REGION when the lambda holds route sites or
//     mounts; the region's prefix is the path the call carries;
//   - an argument that names a declaration (a reference, a list item, a map value, a construction)
//     is mounted where the call is, under the one path the call carries or the path of its map pair.
//
// What a call "carries" is the path rule: a literal positional path, or an option whose name has a
// token of concepts.prefix_words (or `path`). A call the lexicon already knows as a mounting call
// keeps its lexicon reader (mountCall); deleting its row hands it to this pass.

// carried is the path a call states.
type carried struct {
	p         *graph.RoutePath
	ambiguous bool
	arg       int // index of the argument the path stands in; -1 for an option nested in an object
	opt       bool
}

func isPathLiteral(v string, nargs int) bool {
	return strings.HasPrefix(v, "/") || v == "" && nargs >= 2
}

// carriedPath applies the path rule to a call.
func (b *routeBuilder) carriedPath(rf *routeFile, c lexis.Call) carried {
	key := [2]int{c.Off, c.End}
	if got, ok := rf.carried[key]; ok && c.Line == got.line {
		return got.carried
	}
	r := b.carriedPathOf(rf, c)
	if rf.carried == nil {
		rf.carried = map[[2]int]carriedAt{}
	}
	rf.carried[key] = carriedAt{r, c.Line}
	return r
}

func (b *routeBuilder) carriedPathOf(rf *routeFile, c lexis.Call) carried {
	var cands []carried
	lift := b.carriesDeclaration(rf, c)
	for ai, a := range c.Args {
		if a.Fn {
			continue
		}
		// a call that names a prefix (`prefix('v1')`) in a family that writes its paths without the slash
		if a.Name == "" && len(c.Args) == 1 && b.lx.PrefixCall(c.Name()) && b.lx.RouteWord("slashless_exts", strings.ToLower(path.Ext(rf.path))) {
			if v, interp, ok := rf.strOf(a); ok && !interp && v != "" && slashlessRe.MatchString(v) {
				cands = append(cands, carried{p: &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}, arg: ai})
				continue
			}
		}
		// a call that wraps one path literal (`pathOf("/api")`) stands for that path
		if a.Name == "" && a.Str < 0 && !a.Fn && (strings.Contains(a.Text, "(\"") || strings.Contains(a.Text, "('")) {
			if w := b.wrappedPath(rf, a); w != nil {
				cands = append(cands, carried{p: w, arg: ai})
				continue
			}
		}
		if a.Name == "" {
			if v, interp, ok := rf.strOf(a); ok && !interp && isPathLiteral(v, len(c.Args)) {
				cands = append(cands, carried{p: &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}, arg: ai})
				continue
			}
			// a concatenation that writes a path piece (`c + "/s"`): the value resolver reads it where the route is composed
			if a.Str < 0 && len(c.Args) >= 2 && concatPathRe.MatchString(strings.TrimSpace(a.Text)) {
				cands = append(cands, carried{p: &graph.RoutePath{Text: strings.TrimSpace(a.Text), Expr: true, File: rf.path, Line: a.Line}, arg: ai})
				continue
			}
		}
		b.optionPaths(rf, a, 0, ai, &cands, lift)
	}
	if len(cands) == 0 {
		// a name in the prefix position of a call that goes on to hand over a function or a name
		// (`mount(BASE, router)`): a prefix when the value resolver reads it as a path, else none
		if len(c.Args) >= 2 && c.Args[0].Name == "" && !c.Args[0].Fn {
			if r, ok := lexis.ParseRef(c.Args[0].Text, rf.f.Family); ok && len(r.Parts) >= 1 && !r.New && !r.Call && c.Args[0].Str < 0 && !isNumberText(c.Args[0].Text) {
				later := false
				for _, a := range c.Args[1:] {
					later = later || a.Fn || b.isHandlerArg(rf, a)
				}
				if later {
					return carried{p: &graph.RoutePath{Text: strings.TrimSpace(c.Args[0].Text), Expr: true, Guess: true, File: rf.path, Line: c.Args[0].Line}, arg: 0, opt: true}
				}
			}
		}
		return carried{arg: -1}
	}
	first := cands[0]
	for _, c := range cands[1:] {
		if c.p.Text != first.p.Text {
			return carried{arg: -1, ambiguous: true}
		}
	}
	return first
}

// looseOptionPath reads the one path an options object states (depth <= 2) of a call whose chain or arguments go
// on to register sites (spec W9 R1/R3). When the call BUILDS the value the sites register on (a constructor or a
// head the chain goes on from), the path is the value's own prefix under whatever key the options name it: the
// structure decides, not the key. When the call only HANDS a declaration over (`register(users, { .. })`), the
// options are the callee's own settings and a path counts only under a key that names a path or a prefix; a path
// under any other key (`{ redirectTo: '/login' }`) is an option of something else and never a scope path.
func (b *routeBuilder) looseOptionPath(rf *routeFile, c lexis.Call, anyKey bool) (carried, bool) {
	var found []carried
	var walk func(a lexis.Arg, depth, ai int)
	walk = func(a lexis.Arg, depth, ai int) {
		for _, pr := range a.Pairs {
			if v, interp, ok := rf.strOf(pr.Val); ok && !interp && strings.HasPrefix(v, "/") {
				if !anyKey && !b.lx.PrefixName(unquoteKey(pr.Key.Text)) {
					continue
				}
				found = append(found, carried{p: &graph.RoutePath{Text: v, File: rf.path, Line: pr.Val.Line}, arg: ai, opt: true})
				continue
			}
			if depth < 1 {
				walk(pr.Val, depth+1, ai)
			}
		}
	}
	for ai, a := range c.Args {
		if !a.Fn {
			walk(a, 0, ai)
		}
	}
	if len(found) != 1 {
		return carried{arg: -1}, false
	}
	return found[0], true
}

func unquoteKey(t string) string {
	t = strings.TrimSpace(t)
	if len(t) >= 2 && (t[0] == '"' || t[0] == '\'' || t[0] == '`') && t[len(t)-1] == t[0] {
		return t[1 : len(t)-1]
	}
	return strings.TrimLeft(t, ":")
}

// optionPaths reads a keyword argument or an options object (depth <= 2) for an option named like a prefix.
func (b *routeBuilder) optionPaths(rf *routeFile, a lexis.Arg, depth, ai int, out *[]carried, lift bool) {
	if a.Name != "" && b.lx.PrefixName(a.Name) && (lift || !b.addressKey(a.Name)) {
		if v, interp, ok := rf.strOf(a); ok && !interp && strings.HasPrefix(v, "/") {
			*out = append(*out, carried{p: &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}, arg: ai, opt: true})
		}
	}
	for _, pr := range a.Pairs {
		key := unquoteKey(pr.Key.Text)
		if b.lx.PrefixName(key) && (lift || !b.addressKey(key)) {
			if v, interp, ok := rf.strOf(pr.Val); ok && !interp && strings.HasPrefix(v, "/") {
				*out = append(*out, carried{p: &graph.RoutePath{Text: v, File: rf.path, Line: pr.Val.Line}, arg: ai, opt: true})
				continue
			}
		}
		if depth < 2 {
			b.optionPaths(rf, pr.Val, depth+1, ai, out, lift)
		}
	}
}

// lexHandled says the lexicon already reads the call (a mounting call, a route head, a derive or own-prefix
// call, an include, a resource, a route file): the lexicon reader keeps it, this pass leaves it alone.
func (b *routeBuilder) lexHandled(rf *routeFile, c lexis.Call) bool {
	lx := b.lx
	n := c.Name()
	for _, l := range []string{"mount_callers", "route_head_calls", "derive_calls", "own_prefix_calls", "prefix_head_calls", "include_calls", "verb_arg_calls", "verbless_calls", "verb_path_calls", "mount_wrappers", "root_routers"} {
		if lx.RouteWord(l, n) {
			return true
		}
	}
	if b.isRouteFileCall(n) || b.resourceRow(rf.path, n) != nil {
		return true
	}
	for _, u := range lx.Routes.UnitPrefix.Calls {
		if u.Name == n {
			return true
		}
	}
	return false
}

// fileOrResource says the lexicon reads the call as a route file or a resource row: those readers keep the call.
func (b *routeBuilder) fileOrResource(rf *routeFile, c lexis.Call) bool {
	return b.isRouteFileCall(c.Name()) || b.resourceRow(rf.path, c.Name()) != nil
}

// isHandlerArg says an argument is a handler: a function literal or a name passed as a value.
func (b *routeBuilder) isHandlerArg(rf *routeFile, a lexis.Arg) bool {
	if a.Fn {
		return true
	}
	if a.Name != "" || a.Str >= 0 || len(a.Pairs) > 0 || len(a.Items) > 0 {
		return false
	}
	r, ok := lexis.ParseRef(a.Text, rf.f.Family)
	return ok && !r.New && len(r.Parts) > 0 && !isNumberText(a.Text)
}

func isNumberText(t string) bool {
	t = strings.TrimSpace(t)
	if t == "" {
		return false
	}
	for _, r := range t {
		if (r < '0' || r > '9') && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

type flowEnd struct {
	node int
	used bool
}

type nestedMount struct {
	from, last int
	prefix     *graph.RoutePath
	site       graph.PrefixSite
}

// flow reads the chains, regions and reference arguments of a file. It runs before the lexicon
// readers of assignments, so a variable bound to a chain is the chain's value for all of them.
func (b *routeBuilder) flow(rf *routeFile) {
	f := rf.f
	n := len(f.Calls)
	if n == 0 {
		return
	}
	rf.callCtx = map[int]int{}
	rf.bound = map[int]bool{}
	b.listValues(rf)
	annotAt := map[int]bool{}
	for _, a := range f.Annots {
		annotAt[a.Off] = true
	}
	skip := func(i int) bool {
		c := f.Calls[i]
		return c.Decl || rf.argSite[c.Off] || b.declaresFunc(rf, c) || c.Off < 0 || c.Off >= len(f.Mask) || f.Mask[c.Off] || annotAt[c.Off] && len(c.Callee) == 1 ||
			len(c.Callee) == 1 && (b.lx.IsFuncKeyword(c.Name()) || b.lx.IsTypeKeyword(c.Name()) || b.lx.IsControlKeyword(c.Name()))
	}
	// which calls are registration sites, without making any
	site := map[int]bool{}
	nS, nM, nP, nPl := len(b.m.Sites), len(b.m.Mounts), len(b.pending), len(b.plain)
	b.dry = true
	for i, c := range f.Calls {
		if !skip(i) && (b.implicitRoute(rf, c) || b.callSite(rf, c)) {
			site[i] = true
		}
	}
	b.dry = false
	b.m.Sites, b.m.Mounts, b.pending, b.plain = b.m.Sites[:nS], b.m.Mounts[:nM], b.pending[:nP], b.plain[:nPl]
	b.scopeCalls(rf, site, skip)
	b.argGroups(rf, site)

	next := make([]int, n)
	for i := range next {
		next[i] = -1
	}
	endAt := map[int]int{}
	for i, c := range f.Calls {
		if c.Recv >= 0 {
			next[c.Recv] = i
		}
		endAt[c.End] = i
	}
	headOf := func(i int) int {
		for k := 0; k < 64 && f.Calls[i].Recv >= 0; k++ {
			i = f.Calls[i].Recv
		}
		return i
	}
	// assignments by the end of their expression
	assignAt := map[int][]int{}
	for ai, a := range f.Assigns {
		if a.Recv == "" && (a.Kind == "decl" || a.Kind == "assign") && a.Expr != "" {
			assignAt[a.ExprOff+len(a.Expr)] = append(assignAt[a.ExprOff+len(a.Expr)], ai)
		}
	}
	type lam struct {
		off, end int
		params   []string
	}
	var lams []lam
	for _, c := range f.Calls {
		for _, a := range c.Args {
			if a.Fn && a.BodyEnd > a.BodyOff {
				lams = append(lams, lam{a.BodyOff, a.BodyEnd, a.FnParams})
			}
		}
	}
	// The lambdas by where their body opens, each with the nearest lambda whose body holds it: a call asks only the
	// lambdas it stands in, not every lambda of the file (a dense file has one per route). Bodies that cross each
	// other are no tree; then every lambda is asked.
	sort.SliceStable(lams, func(i, j int) bool {
		return lams[i].off < lams[j].off || lams[i].off == lams[j].off && lams[i].end > lams[j].end
	})
	lamParent, lamTree := make([]int, len(lams)), true
	var open []int
	for i, l := range lams {
		for len(open) > 0 && lams[open[len(open)-1]].end <= l.off {
			open = open[:len(open)-1]
		}
		lamParent[i] = -1
		if len(open) > 0 {
			lamParent[i] = open[len(open)-1]
			lamTree = lamTree && l.end <= lams[lamParent[i]].end
		}
		open = append(open, i)
	}
	// isParamAt: the name is a parameter of a function or lambda the call stands in
	isParamAt := func(c lexis.Call, name string) bool {
		holds := func(l lam) bool {
			if c.Off >= l.off && c.Off < l.end {
				for _, p := range l.params {
					if p == name {
						return true
					}
				}
			}
			return false
		}
		if lamTree {
			// the last lambda that opens at or before the call, then the lambdas that hold it
			for k := sort.Search(len(lams), func(i int) bool { return lams[i].off > c.Off }) - 1; k >= 0; k = lamParent[k] {
				if holds(lams[k]) {
					return true
				}
			}
		} else {
			for _, l := range lams {
				if holds(l) {
					return true
				}
			}
		}
		for _, sc := range rf.chain(c.Scope) {
			for _, p := range f.Scopes[sc].Params {
				if p == name {
					return true
				}
			}
		}
		return false
	}
	b.objectMembers(rf, site)
	out := map[int]int{} // last link -> node the chain ends on
	var nested []nestedMount
	for hi := 0; hi < n; hi++ {
		hc := f.Calls[hi]
		if ag, ok := rf.argGroup[hc.Off]; ok && hc.Recv < 0 && !hc.Decl {
			// a group call that takes its parent router as an argument (spec W12e E2)
			out[hi] = b.makeArgGroup(rf, hc, ag)
			continue
		}
		if hc.Recv >= 0 || skip(hi) {
			continue
		}
		var links []int
		for l := hi; l >= 0; l = next[l] {
			if !skip(l) {
				links = append(links, l)
			}
			if len(links) > 64 {
				break
			}
		}
		// structure before vocabulary (spec W9 R1): a lexicon word on a link does not take the chain out of the pass;
		// only the calls the lexicon reads as files and resources (data, not shape) stay with their readers
		lexChain := false
		for _, l := range links {
			if b.fileOrResource(rf, f.Calls[l]) {
				lexChain = true
			}
		}
		interesting := len(links) > 1
		for _, l := range links {
			c := f.Calls[l]
			if c.Block >= 0 || b.carriedPath(rf, c).p != nil {
				interesting = true
			}
			for _, a := range c.Args {
				if a.Fn || len(a.Items) > 0 || len(a.Pairs) > 0 {
					interesting = true
				}
			}
		}
		if !interesting {
			// a bare call may still pass references
			if !b.fileOrResource(rf, hc) && (!site[hi] || b.lx.RouteVerb(hc.Name()) == "") {
				cp0 := carried{arg: -1}
				if site[hi] {
					cp0 = b.carriedPath(rf, hc)
				}
				b.flowArgs(rf, hi, b.ctx(rf, hc), cp0, &nested, endAt, headOf, isParamAt, false)
			}
			continue
		}
		// base: where the first link acts
		base := -1
		if len(hc.Callee) >= 2 {
			if nd, ok := b.recvVar(rf, hc.Scope, hc.Callee[0]); ok {
				base = nd
			}
		}
		if base < 0 {
			isParam := len(hc.Callee) >= 2 && isParamAt(hc, hc.Callee[0])
			initializer := len(assignAt[f.Calls[links[len(links)-1]].End]) > 0 && b.carriedPath(rf, hc).p != nil
			if !((len(links) > 1 || initializer) && !isParam && !lexChain) {
				base = b.ctx(rf, hc)
			}
		}
		cur := base
		made, prefixed := false, false
		node := func(l int, own *graph.RoutePath, ownSite graph.PrefixSite) int {
			c := f.Calls[l]
			id := b.node(rf.path+"#value#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "value", Name: c.Name(), Ctor: c.Name(), Gen: true})
			if _, ok := b.valScope[id]; !ok {
				b.valScope[id] = c.Scope
			}
			if own != nil {
				b.m.Nodes[id].Own, b.m.Nodes[id].OwnSite = own, ownSite
			}
			return id
		}
		for li, l := range links {
			c := f.Calls[l]
			cp := b.carriedPath(rf, c)
			if cp.p == nil && !cp.ambiguous && (!b.lexHandled(rf, c) || b.inlineTable(rf, c)) {
				// a path by keyword in a call that hands a reference or a list over by keyword is the call's prefix (spec W10 D4.2)
				if kp, ai, ok := b.keywordPath(rf, c); ok {
					cp = carried{p: kp, arg: ai}
				}
			}
			if cp.p == nil && !cp.ambiguous && li+1 < len(links) && b.siteAfter(links[li+1:], site) {
				if lp, ok := b.looseOptionPath(rf, c, true); ok {
					cp = lp
				}
			}
			// a handler-taking link with no path after a prefix link: it serves everything under the prefix (spec W10 D6.2)
			if li > 0 && prefixed && cp.p == nil && !cp.ambiguous && cur >= 0 && !site[l] && b.lx.RouteVerb(c.Name()) == "" && !b.fileOrResource(rf, c) {
				takes, scope := false, false
				for _, a := range c.Args {
					scope = scope || a.Fn || len(a.Pairs) > 0 || len(a.Items) > 0
					if r, ok := lexis.ParseRef(a.Text, rf.f.Family); ok && !r.Call && b.isHandlerArg(rf, a) {
						takes = true // a name handed over; a call's result is no handler
					}
				}
				if takes && !scope && c.Block < 0 {
					b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Node: cur,
						Verbs: []string{"ANY"}, Local: &graph.RoutePath{Text: "/*", File: rf.path, Line: c.Line}, Registrar: c.Name(), CatchAll: true})
					b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Code: graph.CodeSiteCatchAll,
						Detail: "a handler follows the prefix link with no path of its own: ANY <prefix>/*"})
				}
			}
			if b.lexHandled(rf, c) && (b.fileOrResource(rf, c) || cp.p == nil && !cp.ambiguous) {
				if !b.fileOrResource(rf, c) && cur >= 0 && !site[l] {
					// the lexicon reads this call; the pass still reads its structure (references), and a call
					// read twice keeps one mount (spec W9 R1.3, dupMount)
					b.flowArgs(rf, l, cur, cp, &nested, endAt, headOf, isParamAt, false)
					// its lambda or block still configures the value its region stands for (`make { c -> c.web.root = p }`)
					for _, a := range c.Args {
						if a.Fn && a.BodyEnd > a.BodyOff {
							rf.configured = append(rf.configured, configured{call: c.Off + 1, node: -1, params: a.FnParams, off: a.BodyOff, end: a.BodyEnd})
						}
					}
					if c.Block > 0 && c.Block < len(f.Scopes) {
						rf.configured = append(rf.configured, configured{call: c.Off + 1, node: -1, params: f.Scopes[c.Block].Params, off: c.Off, end: rf.lineEndOff(f.Scopes[c.Block].EndLine)})
					}
				}
				continue
			}
			handler, hasFn := false, c.Block >= 0
			for ai, a := range c.Args {
				if ai == cp.arg && !cp.opt {
					continue
				}
				hasFn = hasFn || a.Fn
				// a call's result is a value, not a handler: `nest("/v", f(root()))` names a prefix and a value (spec W10 D4.3)
				if r, ok := lexis.ParseRef(a.Text, rf.f.Family); ok && r.Call && !a.Fn && len(r.Parts) > 0 && !b.declaredAnywhere(r.Parts[len(r.Parts)-1]) {
					continue // unless it calls a function of the repository (it may return what registers)
				}
				handler = handler || b.isHandlerArg(rf, a)
			}
			prefixLink := !site[l] && cp.p != nil && !handler && !hasFn
			// `head("/x").verb(h)`: the verb is a site that takes the head's path itself (headPath): the head is no prefix link
			if prefixLink && li+1 < len(links) && site[links[li+1]] && b.carriedPath(rf, f.Calls[links[li+1]]).p == nil {
				if _, ok := b.headPath(rf, f.Calls[links[li+1]]); ok {
					prefixLink = false
				}
			}
			if cur < 0 { // the value this chain produces starts at its first link
				if prefixLink {
					cur, made, prefixed = node(l, cp.p, rf.site(c.Line)), true, true
					b.placeValue(rf, c, cur)
					b.flowArgs(rf, l, cur, carried{arg: -1}, &nested, endAt, headOf, isParamAt, true)
					continue
				}
				cur, made = node(l, nil, graph.PrefixSite{}), true
				b.placeValue(rf, c, cur)
			}
			if site[l] {
				if made || cur != base {
					rf.callCtx[c.Off] = cur
				}
				// a registrar that names no verb may be a scope that takes a declaration (`adopt("/u", kit)`): the
				// references it names decide when they resolve to something that holds routes (spec W9 R1.5)
				if cur >= 0 && b.lx.RouteVerb(c.Name()) == "" {
					b.flowArgs(rf, l, cur, cp, &nested, endAt, headOf, isParamAt, false)
					// a lambda it takes may register routes through calls (a scope), which only the finished model shows
					before := len(b.m.Nodes)
					b.flowRegions(rf, c, cur, cp)
					for ni := before; ni < len(b.m.Nodes); ni++ {
						b.scopeCands = append(b.scopeCands, scopeCand{site: rf.site(c.Line), node: ni})
					}
				}
				continue
			}
			if prefixLink && b.lx.PrefixCall(c.Name()) && cur >= 0 && (b.m.Nodes[cur].Kind == "var" || b.m.Nodes[cur].Kind == "value") {
				// a call that names a prefix on a value: the value's own prefix (spec W8 B5)
				if b.lexHandled(rf, c) {
					// the lexicon reads the same call (an own-prefix or application-prefix row): one reading stands
					b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Code: graph.CodeMountDup, Detail: "the lexicon reads this prefix call; the data-flow reading was dropped"})
					continue
				}
				if nd := &b.m.Nodes[cur]; nd.Own == nil {
					nd.Own, nd.OwnSite = cp.p, rf.site(c.Line)
					made = true
				} else if nd.Own.Text != cp.p.Text {
					b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Code: graph.CodeMountAmbiguous, Detail: "the value has two different prefixes; the first stands"})
				}
				continue
			}
			if prefixLink {
				id := node(l, nil, graph.PrefixSite{})
				b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: cur, To: id, Prefix: cp.p, Site: rf.site(c.Line), Inner: true})
				cur, made, prefixed = id, true, true
				b.flowArgs(rf, l, cur, carried{arg: -1}, &nested, endAt, headOf, isParamAt, true)
				continue
			}
			// a verb with no path of its own, chained on a prefix link: a route of the value
			if li > 0 && prefixed && cp.p == nil && b.lx.RouteVerb(c.Name()) != "" && b.lx.RouteVerb(c.Name()) != "ANY" && handler {
				b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Node: cur,
					Verbs: []string{b.lx.RouteVerb(c.Name())}, Local: &graph.RoutePath{Text: "", File: rf.path, Line: c.Line}, Registrar: c.Name()})
				continue
			}
			if cp.ambiguous {
				b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Code: "W8-MOUNT-AMBIGUOUS", Detail: "the call carries two different paths; no prefix applied"})
			}
			b.fileMounts(rf, c, cur)
			b.flowRegions(rf, c, cur, cp)
			b.flowArgs(rf, l, cur, cp, &nested, endAt, headOf, isParamAt, false)
		}
		last := links[len(links)-1]
		rf.made = rf.made || made
		if cur >= 0 {
			out[last] = cur
		}
		// a variable bound to the chain is its value
		if !lexChain && cur >= 0 && made {
			for _, ai := range assignAt[f.Calls[last].End] {
				b.bindVar(rf, f.Assigns[ai], cur)
			}
		}
	}
	b.memberPrefixes(rf)
	for _, nm := range nested {
		if to, ok := out[nm.last]; ok && to != nm.from {
			if b.dupMount(nm.from, to, nm.prefix, nm.site) {
				continue
			}
			// the value the call builds already holds the prefix the call carries: a mount of it would say it twice (spec W10 D4.5)
			if own := b.m.Nodes[to].Own; own != nil && nm.prefix != nil && own.Text == nm.prefix.Text && own.Line == nm.prefix.Line && own.File == nm.prefix.File {
				continue
			}
			b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: nm.from, To: to, Prefix: nm.prefix, Site: nm.site, Gen: true})
		}
	}
}

// bindVar makes a variable the value a chain produced, unless a lexicon reader made it already.
func (b *routeBuilder) bindVar(rf *routeFile, a lexis.Assign, node int) {
	key := rf.path + "#var#" + itoaR(a.Scope) + "#" + a.Name
	if _, ok := b.nodes[key]; ok {
		return
	}
	b.nodes[key] = node
	if b.m.Nodes[node].Name == "" || b.m.Nodes[node].Kind == "value" && b.m.Nodes[node].Name == b.m.Nodes[node].Ctor {
		b.m.Nodes[node].Name = a.Name
	}
	b.addVar(rf.path, node)
	if fs := rf.enclosing(a.Scope, lexis.ScopeFunc); fs >= 0 {
		b.varFunc[node] = b.funcNode(rf, fs)
	}
	rf.bound[a.ExprOff] = true
}

// flowRegions opens the regions of a call: one per lambda argument and one for a trailing block.
func (b *routeBuilder) flowRegions(rf *routeFile, c lexis.Call, from int, cp carried) {
	prefix := cp.p
	for ai, a := range c.Args {
		if !a.Fn || a.BodyEnd <= a.BodyOff {
			continue
		}
		node := b.node(rf.path+"#fnregion#"+itoaR(a.Off), graph.RouteNode{File: rf.path, Kind: "region", Name: c.Name(), Gen: true})
		b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: from, To: node, Prefix: prefix, Site: rf.site(c.Line), Gen: true})
		rf.regions = append(rf.regions, routeRegion{node: node, scope: -1, start: a.BodyOff, end: a.BodyEnd})
		rf.configured = append(rf.configured, configured{params: a.FnParams, off: a.BodyOff, end: a.BodyEnd, node: node})
		_ = ai
	}
	if c.Block > 0 && c.Block < len(rf.f.Scopes) {
		node := b.node(rf.path+"#blockregion#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "region", Name: c.Name(), Gen: true})
		b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: from, To: node, Prefix: prefix, Site: rf.site(c.Line), Gen: true})
		rf.regions = append(rf.regions, routeRegion{node: node, scope: c.Block, start: c.Off, end: rf.lineEndOff(rf.f.Scopes[c.Block].EndLine)})
		rf.configured = append(rf.configured, configured{params: rf.f.Scopes[c.Block].Params, off: c.Off, end: rf.lineEndOff(rf.f.Scopes[c.Block].EndLine), node: node})
	}
}

// flowArgs collects what the arguments of a call name: references (mounted when they resolve to a
// declaration that registers routes) and chains (mounted when they end on a value that does).
func (b *routeBuilder) flowArgs(rf *routeFile, ci int, from int, cp carried, nested *[]nestedMount, endAt map[int]int, headOf func(int) int, isParamAt func(lexis.Call, string) bool, ownp bool) {
	c := rf.f.Calls[ci]
	if from < 0 {
		return
	}
	// a call that hands over a declaration and carries one path in an options object (any key) mounts it there:
	// the declaration decides whether the path is a scope path (spec W9 R3); a path that is no scope is never used
	if cp.p == nil && !cp.ambiguous {
		if lp, ok := b.looseOptionPath(rf, c, false); ok {
			cp = lp
		}
	}
	// a keyword argument whose value is a path literal, in a call that also hands a reference over by keyword: the
	// call's prefix (spec W10 D4.2); the key is any name, the structure decides
	kwPrefix := false
	if cp.p == nil && !cp.ambiguous && !b.lexHandled(rf, c) {
		if kp, ai, ok := b.keywordPath(rf, c); ok {
			cp, kwPrefix = carried{p: kp, arg: ai}, true
		}
	}
	var walk func(a lexis.Arg, prefix *graph.RoutePath, depth int)
	walk = func(a lexis.Arg, prefix *graph.RoutePath, depth int) {
		if a.Name != "" {
			a = valueArg(a)
		}
		if a.Fn || a.Str >= 0 {
			return
		}
		for _, it := range a.Items {
			walk(it, prefix, depth+1)
		}
		for _, pr := range a.Pairs {
			pp := prefix
			if v, interp, ok := rf.strOf(pr.Key); ok && !interp && strings.HasPrefix(v, "/") {
				pp = &graph.RoutePath{Text: v, File: rf.path, Line: pr.Key.Line}
				walk(pr.Val, pp, depth+1)
				continue
			}
			if depth < 2 {
				walk(pr.Val, pp, depth+1)
			}
		}
		if len(a.Items) > 0 || len(a.Pairs) > 0 {
			return
		}
		if j, ok := endAt[a.End]; ok && j != ci && rf.f.Calls[headOf(j)].Off == a.Off {
			*nested = append(*nested, nestedMount{from: from, last: j, prefix: prefix, site: rf.site(c.Line)})
		}
		r, ok := lexis.ParseRef(a.Text, rf.f.Family)
		if !ok || len(r.Parts) == 0 || isParamAt(c, r.Parts[0]) {
			return
		}
		b.pending = append(b.pending, routeRef{file: rf.path, from: from, name: r.Parts[0], text: a.Text, parts: r.Parts, site: rf.site(c.Line), prefix: prefix, gen: true, callee: c.Callee, ownp: ownp, kwPrefix: kwPrefix})
	}
	for ai, a := range c.Args {
		if ai == cp.arg && !cp.opt {
			continue
		}
		walk(a, cp.p, 0)
	}
}

// pruneFlow drops the regions the flow pass opened that hold neither a site nor a mount.
func (b *routeBuilder) pruneFlow() {
	for {
		used := map[int]bool{}
		for _, s := range b.m.Sites {
			used[s.Node] = true
		}
		for _, mt := range b.m.Mounts {
			if mt.From >= 0 {
				used[mt.From] = true
			}
		}
		dead := map[int]bool{}
		for i, nd := range b.m.Nodes {
			if nd.Kind == "region" && nd.Gen && !used[i] {
				dead[i] = true
			}
		}
		if len(dead) == 0 {
			return
		}
		keep := b.m.Mounts[:0]
		for _, mt := range b.m.Mounts {
			if !dead[mt.To] {
				keep = append(keep, mt)
			}
		}
		b.m.Mounts = keep
		for i := range dead {
			b.m.Nodes[i].Gen = false // dealt with: it stays a node nothing reaches
		}
	}
}

// bearing lists the nodes that hold routes: a site on them or a mount out of them into one that does.
func (b *routeBuilder) bearing() map[int]bool {
	has := map[int]bool{}
	for _, s := range b.m.Sites {
		has[s.Node] = true
	}
	for changed := true; changed; {
		changed = false
		for _, mt := range b.m.Mounts {
			if mt.From >= 0 && !has[mt.From] && has[mt.To] {
				has[mt.From] = true
				changed = true
			}
		}
	}
	return has
}

func sortedInts(m map[int]bool) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// genRefs mounts the references the flow pass collected: each resolves to a scope, and is mounted
// where its call stands when that scope holds routes (a site, or a mount into one that does). A
// reference to a scope that holds routes only through other references is retried: mounting those
// makes it hold routes.
func (b *routeBuilder) genRefs() {
	var refs []routeRef
	for _, r := range b.pending {
		if r.gen {
			refs = append(refs, r)
		}
	}
	done := make([]bool, len(refs))
	for round := 0; round < 8; round++ {
		progress := false
		has := b.bearing()
		reach := b.reachability()
		for i, r := range refs {
			if done[i] {
				continue
			}
			to, ok := b.refTarget(r)
			if !ok {
				to, ok = b.partsTarget(r)
			}
			if !ok || to == r.from || !has[to] {
				continue
			}
			if r.kwPrefix && !b.listNodes[to] {
				r.prefix = nil // the keyword path is the prefix of a table of routes only
			}
			if reach(to, r.from) {
				done[i] = true
				continue
			}
			// a type is mounted under a path (`register("/items", ItemsView)`): without one a reference to a type
			// (`getLogger(Servlet.class)`) says nothing about serving it
			if b.m.Nodes[to].Kind == "type" && r.prefix == nil && !r.ownp {
				done[i] = true
				continue
			}
			// a value handed to a function of the repository is that function's business (it registers on its parameter)
			if k := b.m.Nodes[to].Kind; k == "var" || k == "value" {
				if rf := b.files[r.file]; rf != nil && len(r.callee) > 0 && len(b.declsFor(rf, r.callee)) > 0 {
					done[i] = true
					continue
				}
			}
			done[i], progress = true, true
			b.scopeNotSite(r)
			if b.dupMount(r.from, to, r.prefix, r.site) {
				continue
			}
			b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: r.from, To: to, Prefix: r.prefix, Site: r.site, Gen: true})
			has = b.bearing()
			reach = b.reachability()
		}
		if !progress {
			return
		}
	}
}

// reachability answers "does scope to lead to scope from through the mounts made so far".
func (b *routeBuilder) reachability() func(to, from int) bool {
	out := map[int][]int{}
	for _, mt := range b.m.Mounts {
		out[mt.From] = append(out[mt.From], mt.To)
	}
	return func(to, from int) bool {
		seen := map[int]bool{to: true}
		for q := []int{to}; len(q) > 0; q = q[1:] {
			for _, n := range out[q[0]] {
				if n == from {
					return true
				}
				if !seen[n] {
					seen[n] = true
					q = append(q, n)
				}
			}
		}
		return false
	}
}

// objectMembers makes the member functions of an object literal reachable through the variable that holds
// it, when a member registers routes: `export const kit = { setup(app) { app.get("/x", h) } }`.
func (b *routeBuilder) objectMembers(rf *routeFile, site map[int]bool) {
	f := rf.f
	for _, a := range f.Assigns {
		if a.Recv != "" || (a.Kind != "decl" && a.Kind != "assign") || !strings.HasPrefix(a.Expr, "{") {
			continue
		}
		for _, s := range f.Scopes {
			if s.Kind != lexis.ScopeFunc || s.Parent <= 0 || f.Scopes[s.Parent].Kind != lexis.ScopeObject || s.Line < a.Line || s.Line > a.EndLine {
				continue
			}
			if ps := f.Scopes[s.Parent]; ps.Line < a.Line || ps.Line > a.EndLine {
				continue
			}
			holds := false
			for i, c := range f.Calls {
				if site[i] && c.Line >= s.Line && c.Line <= s.EndLine {
					holds = true
				}
			}
			if !holds {
				continue
			}
			v := b.varNode(rf, a.Scope, a.Name)
			b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: v, To: b.funcNode(rf, s.ID), Site: rf.site(s.Line), Inner: true, Gen: true})
		}
	}
}

// memberPrefixes reads `x.rootPath = e` (spec W8 B5): an assignment to a member whose name has a prefix word,
// rooted at a variable or at the parameter of the lambda that configures a value, is that value's own prefix.
func (b *routeBuilder) memberPrefixes(rf *routeFile) {
	for _, a := range rf.f.Assigns {
		if a.Recv == "" || a.Root == "" || a.Expr == "" || !b.lx.PrefixCall(a.Name) {
			continue
		}
		node := -1
		for _, cf := range rf.configured {
			if a.ExprOff >= cf.off && a.ExprOff < cf.end && hasWord(cf.params, a.Root) && (node < 0 || cf.off > 0) {
				node = cf.node
				if node < 0 && cf.call > 0 {
					// the region the lexicon reader makes for the call (same key as mountCall's)
					node = b.node(rf.path+"#region#"+itoaR(cf.call-1), graph.RouteNode{File: rf.path, Kind: "region", Name: "call"})
				}
			}
		}
		if node < 0 {
			if ds, ok := rf.findDecl(a.Scope, a.Root); ok {
				node = b.varNode(rf, ds, a.Root)
			}
		}
		if node < 0 || b.m.Nodes[node].Own != nil {
			continue
		}
		p := &graph.RoutePath{Text: a.Expr, Expr: true, File: rf.path, Line: a.Line}
		if v, interp, ok := rf.strOf(lexis.Arg{Str: a.Str}); ok && a.Str >= 0 && !interp {
			if !strings.HasPrefix(v, "/") {
				continue
			}
			p = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}
		}
		if p.Expr {
			// the value of a member the file assigns from the environment, read from the repository's dotenv files
			if vals, name, ok := b.envOfExpr(rf, a); ok {
				switch len(vals) {
				case 0:
				case 1:
					p = &graph.RoutePath{Text: vals[0], File: rf.path, Line: a.Line}
				default:
					b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: a.Line, Text: rf.lineText(a.Line), Code: graph.CodePrefixEnvAmbig,
						Detail: name + " has " + itoaR(len(vals)) + " different values in the dotenv files; no prefix applied"})
					continue
				}
			}
		}
		b.m.Nodes[node].Own, b.m.Nodes[node].OwnSite = p, rf.site(a.Line)
	}
}

var envReadRe2 = regexp.MustCompile(`(?:getenv|environ(?:\.get)?|env|process\.env)\s*[\.(\[]\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// envOfExpr resolves `x.member` (or a bare name) through the assignment the file makes to it and an environment read
// there to the distinct values the dotenv files give that variable.
func (b *routeBuilder) envOfExpr(rf *routeFile, a lexis.Assign) (vals []string, name string, ok bool) {
	expr := strings.TrimSpace(a.Expr)
	src := expr
	if root, member, dotted := strings.Cut(expr, "."); dotted && !strings.ContainsAny(member, ".( ") {
		for _, x := range rf.f.Assigns {
			if x.Root == root && x.Name == member && x.Expr != "" {
				src = x.Expr
			}
		}
	}
	if src == expr {
		// a member of a configuration object: the field's default expression in the repository type (spec W9 R6.2)
		if root, member, dotted := strings.Cut(expr, "."); dotted && !strings.ContainsAny(member, ".( ") {
			if t := ctorTypeOf(rf, root); t != "" {
				if d, ok := b.fieldDefault(t, member); ok {
					src = d
				}
			}
		}
	}
	m := envReadRe2.FindStringSubmatch(src)
	if m == nil {
		return nil, "", false
	}
	name = m[1]
	if name == "getenv" || name == "env" || name == "environ" {
		return nil, "", false
	}
	vals = b.envValues(rf.path, name)
	// a literal fallback written beside the read (`?: "/r"`, `?? "/r"`, `|| "/r"`, `get("K", "/r")`) is one more value
	if fb := fallbackLiteral(src, name); fb != "" {
		vals = append(append([]string{}, vals...), fb)
		sort.Strings(vals)
		vals = uniqSorted(vals)
	}
	return vals, name, true
}

var fallbackQuotedRe = regexp.MustCompile(`"([^"]*)"|'([^']*)'`)

// fallbackLiteral is the string literal of an expression that is not the environment variable's name.
func fallbackLiteral(src, name string) string {
	out := ""
	for _, m := range fallbackQuotedRe.FindAllStringSubmatch(src, -1) {
		v := m[1] + m[2]
		if v != name && strings.HasPrefix(v, "/") {
			out = v
		}
	}
	return out
}

func uniqSorted(in []string) []string {
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// ctorTypeOf is the type name a variable of the file is assigned a construction of: `val cfg = Cfg()`, `cfg = new Cfg(..)`.
func ctorTypeOf(rf *routeFile, name string) string {
	for _, a := range rf.f.Assigns {
		if a.Name != name || a.Recv != "" || a.Expr == "" {
			continue
		}
		e := strings.TrimSpace(a.Expr)
		if sx, ok := lexicon.Default().Syntax(rf.f.Family); ok {
			for _, w := range sx.NewPrefix {
				e = strings.TrimSpace(strings.TrimPrefix(e, w+" "))
			}
		}
		if i := strings.IndexAny(e, "({"); i > 0 {
			if id := strings.TrimSpace(e[:i]); identRe.MatchString(id) {
				return id
			}
		}
	}
	return ""
}

// fieldDefault finds the default expression of field f of the repository type t: a field initializer in the
// type's body, or a parameter default of its primary constructor.
func (b *routeBuilder) fieldDefault(t, f string) (string, bool) {
	// a type with no body (`data class Cfg(val root: String = ..)`) has no scope: its declaration is found by text
	declRe := regexp.MustCompile(`(\w+)\s+` + regexp.QuoteMeta(t) + `\s*\(`)
	for _, path := range sortedMapKeys(b.files) {
		rf := b.files[path]
		for _, m := range declRe.FindAllSubmatchIndex(rf.raw, -1) {
			if !b.lx.IsTypeKeyword(string(rf.raw[m[2]:m[3]])) {
				continue
			}
			if d, ok := paramDefaultAt(rf.raw, m[1]-1, f); ok {
				return d, true
			}
		}
	}
	for _, tn := range b.typeNodes[t] {
		rf := b.files[b.m.Nodes[tn].File]
		if rf == nil {
			continue
		}
		for _, sc := range rf.f.Scopes {
			if sc.Kind != lexis.ScopeType || sc.Name != t {
				continue
			}
			for _, a := range rf.f.Assigns {
				if a.Scope == sc.ID && a.Name == f && a.Recv == "" && a.Expr != "" {
					return a.Expr, true
				}
			}
			if d, ok := ctorParamDefault(rf, sc, t, f); ok {
				return d, true
			}
		}
	}
	return "", false
}

// ctorParamDefault reads `T(val f: X = default, ..)` on the declaration line of the type.
func ctorParamDefault(rf *routeFile, sc lexis.Scope, t, f string) (string, bool) {
	line := rf.lineText(sc.Line)
	off := rf.f.LineStartOffset(sc.Line)
	i := strings.Index(line, t)
	if i < 0 || off < 0 {
		return "", false
	}
	return paramDefaultAt(rf.raw, off+i+len(t), f)
}

// paramDefaultAt reads the parameter list that opens at or after start and returns the default of parameter f.
func paramDefaultAt(raw []byte, start int, f string) (string, bool) {
	for start < len(raw) && raw[start] == ' ' {
		start++
	}
	if start >= len(raw) || raw[start] != '(' {
		return "", false
	}
	rf := &routeFile{raw: raw}
	depth, end := 0, -1
	for k := start; k < len(rf.raw); k++ {
		switch rf.raw[k] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				end = k
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return "", false
	}
	body := string(rf.raw[start+1 : end])
	var params []string
	depth, last := 0, 0
	inStr := byte(0)
	for k := 0; k < len(body); k++ {
		ch := body[k]
		if inStr != 0 {
			if ch == inStr && (k == 0 || body[k-1] != '\\') {
				inStr = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inStr = ch
		case '(', '[', '{', '<':
			depth++
		case ')', ']', '}', '>':
			depth--
		case ',':
			if depth == 0 {
				params = append(params, body[last:k])
				last = k + 1
			}
		}
	}
	params = append(params, body[last:])
	for _, p := range params {
		lhs, rhs, has := strings.Cut(p, "=")
		if !has {
			continue
		}
		lhs = strings.TrimSpace(lhs)
		if c := strings.Index(lhs, ":"); c >= 0 {
			lhs = strings.TrimSpace(lhs[:c])
		}
		fs := strings.Fields(lhs)
		if len(fs) > 0 && fs[len(fs)-1] == f {
			return strings.TrimSpace(rhs), true
		}
	}
	return "", false
}

// envValues lists the distinct values the dotenv files of the unit of a file give a variable.
func (b *routeBuilder) envValues(file, name string) []string {
	if b.envDirs == nil {
		b.envDirs = b.envTable()
	}
	return graph.EnvValuesAt(b.envDirs, file, b.unitDir(file), name)
}

func hasWord(l []string, w string) bool {
	for _, x := range l {
		if x == w {
			return true
		}
	}
	return false
}

// partsTarget resolves a qualified reference `a::b::name` (or `a.b.name`) to the one function or type called
// name whose file is written the way the qualifier says: its path holds the qualifier's segments in order and
// ends at the last of them (a module file or a module directory).
func (b *routeBuilder) partsTarget(r routeRef) (int, bool) {
	n := len(r.parts)
	if n < 2 {
		return 0, false
	}
	name, qual := r.parts[n-1], r.parts[:n-1]
	var cands []int
	seen := map[int]bool{}
	add := func(id int) {
		if !seen[id] {
			seen[id] = true
			cands = append(cands, id)
		}
	}
	for _, d := range b.funcDecls[name] {
		if f2 := b.files[d.file]; f2 != nil && pathHoldsSegments(d.file, qual) {
			add(b.funcNode(f2, d.scope))
		}
	}
	for _, tn := range b.typeNodes[name] {
		if pathHoldsSegments(b.m.Nodes[tn].File, qual) {
			add(tn)
		}
	}
	if len(cands) == 1 {
		return cands[0], true
	}
	return 0, false
}

// pathHoldsSegments says the file's path (extension off, a module marker file standing for its directory)
// contains the segments in order and ends with the last of them.
func pathHoldsSegments(file string, segs []string) bool {
	p := strings.TrimSuffix(file, path.Ext(file))
	elems := strings.Split(p, "/")
	if k := len(elems); k > 1 {
		switch elems[k-1] {
		case "mod", "index", "__init__", "init":
			elems = elems[:k-1]
		}
	}
	// a package is a directory (Go): the file stands for the directory it is in
	if k := len(elems); k > 1 && elems[k-1] != segs[len(segs)-1] && elems[k-2] == segs[len(segs)-1] {
		elems = elems[:k-1]
	}
	j := len(segs) - 1
	for i := len(elems) - 1; i >= 0 && j >= 0; i-- {
		if elems[i] == segs[j] {
			j--
		} else if j == len(segs)-1 {
			return false // the file must end at the last segment
		}
	}
	return j < 0
}

// placeValue says where a value made by a chain lives: in the function that makes it (the function serves it)
// or at the top of its file (the file serves it when something mounts the file).
func (b *routeBuilder) placeValue(rf *routeFile, c lexis.Call, node int) {
	b.addVar(rf.path, node)
	if fs := rf.enclosing(c.Scope, lexis.ScopeFunc); fs >= 0 {
		b.varFunc[node] = b.funcNode(rf, fs)
	}
}

func (b *routeBuilder) addVar(file string, node int) {
	for _, v := range b.varsOf[file] {
		if v == node {
			return
		}
	}
	b.varsOf[file] = append(b.varsOf[file], node)
}

// wrappedPath reads an argument that is a call with exactly one argument, a path literal.
func (b *routeBuilder) wrappedPath(rf *routeFile, a lexis.Arg) *graph.RoutePath {
	for _, i := range rf.callsAtSpan(a.Off, a.End) {
		x := &rf.f.Calls[i]
		if x.Decl || len(x.Args) != 1 || x.Chained || x.Recv >= 0 {
			continue
		}
		if v, interp, ok := rf.strOf(x.Args[0]); ok && !interp && strings.HasPrefix(v, "/") {
			return &graph.RoutePath{Text: v, File: rf.path, Line: x.Args[0].Line}
		}
	}
	return nil
}

// carriesDeclaration says a call hands over something that may hold routes: a lambda, a list of names, a name
// (also as the value of a keyword argument). With one, an option named `path` is a scope's path and not a client's
// address (spec W9 R3); the references decide later whether they hold sites.
func (b *routeBuilder) carriesDeclaration(rf *routeFile, c lexis.Call) bool {
	for _, a := range c.Args {
		if a.Fn || len(a.Items) > 0 {
			return true
		}
		t := strings.TrimSpace(a.Text)
		if a.Name != "" {
			t = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(strings.TrimPrefix(t, a.Name)), "=:"))
		} else if a.Str >= 0 {
			continue
		}
		if t == "" || isNumberText(t) || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "\"") || strings.HasPrefix(t, "'") {
			continue
		}
		if r, ok := lexis.ParseRef(t, rf.f.Family); ok && len(r.Parts) > 0 && !r.Call && !b.lx.LiteralWord(t) {
			return true
		}
	}
	return false
}

// addressKey says an option names an address (baseURL, base_uri, contextUrl): a client's base, not the
// path prefix of a router. The words are the calls section's url_keys.
func (b *routeBuilder) addressKey(name string) bool {
	for _, t := range lexicon.NameTokens(name) {
		if b.lx.CallWord("url_keys", t) {
			return true
		}
	}
	return false
}

// carriedAt is a carriedPath result with the line of the call it was read for.
type carriedAt struct {
	carried
	line int
}

// scopeCalls finds the calls that open a scope: a call with a lambda (or a trailing block) that holds
// registration sites on the lambda's first parameter or on no receiver. Such a call is a SCOPE, never a leaf
// site, even when a vocabulary row would read it as one (spec W9 R1.5). It is removed from site.
func (b *routeBuilder) scopeCalls(rf *routeFile, site map[int]bool, skip func(int) bool) {
	f := rf.f
	rf.scopeCalls = map[int]bool{}
	holds := func(from, to int, param string, self int) bool {
		for _, j := range rf.callsIn(from, to) {
			if j == self || !site[j] {
				continue
			}
			cj := f.Calls[j]
			head := j
			for k := 0; k < 64 && f.Calls[head].Recv >= 0; k++ {
				head = f.Calls[head].Recv
			}
			hc := f.Calls[head]
			if len(hc.Callee) == 1 || param != "" && len(hc.Callee) >= 2 && hc.Callee[0] == param {
				_ = cj
				return true
			}
		}
		return false
	}
	var hit []int
	for i, c := range f.Calls {
		if !site[i] {
			continue
		}
		scope := false
		for _, a := range c.Args {
			if a.Fn && a.BodyEnd > a.BodyOff {
				param := ""
				if len(a.FnParams) > 0 {
					param = a.FnParams[0]
				}
				scope = scope || holds(a.BodyOff, a.BodyEnd, param, i)
			}
			// a list argument whose elements register sites is a scope too (spec W10 D4.1)
			if va := valueArg(a); len(va.Items) > 0 {
				scope = scope || holds(va.Off, va.End, "", i)
			}
		}
		if !scope && c.Block > 0 && c.Block < len(f.Scopes) {
			param := ""
			if ps := f.Scopes[c.Block].Params; len(ps) > 0 {
				param = ps[0]
			}
			scope = holds(c.Off+1, rf.lineEndOff(f.Scopes[c.Block].EndLine), param, i)
		}
		if scope {
			hit = append(hit, i)
		}
	}
	for _, i := range hit {
		rf.scopeCalls[f.Calls[i].Off] = true
		delete(site, i)
	}
}

// dupMount is the one-call-one-reading rule (spec W9 R1.3): when a mount of `to` made by another reader stands at
// the same call site, only one of the two stays: the one that carries a prefix, else the lexicon's (it came first).
// It reports that the new mount must not be made. The dropped one gets a W9-MOUNT-DUP row.
func (b *routeBuilder) dupMount(from, to int, prefix *graph.RoutePath, site graph.PrefixSite) bool {
	if site.File == "" {
		return false
	}
	for i, e := range b.m.Mounts {
		if e.To != to || e.Gen || e.Site.File != site.File || e.Site.Line != site.Line || e.Inner {
			continue
		}
		// the prefix the other reader's path gives: its own, else the one of the region it hangs on
		var have *graph.RoutePath = e.Prefix
		if have == nil {
			for _, up := range b.m.Mounts {
				if up.To == e.From && up.Site.File == site.File && up.Site.Line == site.Line {
					have = up.Prefix
				}
			}
		}
		code := graph.CodeMountDup
		if have == nil && prefix != nil {
			b.m.Mounts = append(b.m.Mounts[:i], b.m.Mounts[i+1:]...)
			b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: site.File, Line: site.Line, Text: site.Text, Code: code, Detail: "two readers mounted one target at this call; the lexicon reader's mount had no prefix and was dropped"})
			return false
		}
		// two readers that read the call the same way are one reading (no decision, no row)
		if (have == nil) != (prefix == nil) || have != nil && prefix != nil && have.Text != prefix.Text {
			b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: site.File, Line: site.Line, Text: site.Text, Code: code, Detail: "two readers mounted one target at this call; the data-flow reader's mount was dropped"})
		}
		return true
	}
	return false
}

// siteAfter says a later link of the chain registers a site (or the chain goes on to).
func (b *routeBuilder) siteAfter(links []int, site map[int]bool) bool {
	for _, l := range links {
		if site[l] {
			return true
		}
	}
	return false
}

// scopeNotSite: a registrar with no verb whose argument resolved to a declaration that holds routes is a scope or
// a mount, not a leaf site (spec W9 R1.5): the site the vocabulary read at that call is withdrawn.
func (b *routeBuilder) scopeNotSite(r routeRef) {
	for i := range b.m.Sites {
		b.withdrawSite(&b.m.Sites[i], r.site.File, r.site.Line, "its argument resolves to a declaration that holds routes")
	}
}

// withdrawSite turns a verb-less site at file:line into a scope, with a row.
func (b *routeBuilder) withdrawSite(s *graph.RouteSite, file string, line int, why string) {
	if s.File == file && s.Line == line && (len(s.Verbs) == 0 || s.CatchAll) && !s.Client {
		s.Client = true
		s.Registrar = "scope"
		b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: s.File, Line: s.Line, Text: s.Text, Code: graph.CodeScopeNotSite, Detail: "a registrar read as a leaf site is a scope: " + why})
	}
}

type scopeCand struct {
	site graph.PrefixSite
	node int
}

// withdrawScopeSites: a registrar with no verb that takes a lambda which turned out to hold routes (through calls
// of functions that register, mounts) is a scope, not a leaf site (spec W9 R1.5).
func (b *routeBuilder) withdrawScopeSites() {
	if len(b.scopeCands) == 0 {
		return
	}
	has := b.bearing()
	for _, sc := range b.scopeCands {
		if !has[sc.node] {
			continue
		}
		for i := range b.m.Sites {
			b.withdrawSite(&b.m.Sites[i], sc.site.File, sc.site.Line, "the lambda it takes holds routes")
		}
	}
}

// keywordPath finds the one keyword argument of a call that is a path literal, when the call also passes a
// reference by keyword (a holder to mount): that path is the prefix of what the references name.
func (b *routeBuilder) keywordPath(rf *routeFile, c lexis.Call) (*graph.RoutePath, int, bool) {
	var found *graph.RoutePath
	idx, refs := -1, 0
	for ai, a := range c.Args {
		if a.Name == "" {
			return nil, -1, false // a call that also takes positional arguments is read by its own rules
		}
		va := valueArg(a)
		if v, interp, ok := rf.strOf(va); ok && !interp && strings.HasPrefix(v, "/") && !strings.Contains(v, "://") {
			if found != nil {
				return nil, -1, false // two paths: nothing says which is the prefix
			}
			found, idx = &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}, ai
			continue
		}
		if va.Fn {
			refs++
			continue
		}
		if len(va.Items) > 0 {
			// a list of references or calls (a table of routes), not a list of words
			for _, it := range va.Items {
				if it.Str < 0 && !isNumberText(it.Text) {
					refs++
					break
				}
			}
			continue
		}
		if va.Str < 0 && len(va.Pairs) == 0 && b.isHandlerArg(rf, va) {
			refs++
		}
	}
	if found == nil || refs == 0 {
		return nil, -1, false
	}
	return found, idx, true
}

// listValues makes a value node of every variable bound to a list or map literal that holds calls: the sites among
// its elements belong to it, never to the file (spec W10 D4.1).
func (b *routeBuilder) listValues(rf *routeFile) {
	for _, a := range rf.f.Assigns {
		if a.Recv != "" || a.Expr == "" || a.Name == "" || (a.Kind != "decl" && a.Kind != "assign") {
			continue
		}
		e := strings.TrimSpace(a.Expr)
		if !strings.HasPrefix(e, "[") && !strings.HasPrefix(e, "{") {
			continue
		}
		inside := rf.callsIn(a.ExprOff, a.ExprOff+len(a.Expr))
		var mine []int
		for _, i := range inside {
			if !rf.f.Calls[i].Decl {
				mine = append(mine, i)
			}
		}
		if len(mine) == 0 {
			continue
		}
		node := b.varNode(rf, a.Scope, a.Name)
		if b.listNodes == nil {
			b.listNodes = map[int]bool{}
		}
		b.listNodes[node] = true
		for _, i := range mine {
			rf.callCtx[rf.f.Calls[i].Off] = node
		}
	}
	// a call that carries its own prefix by keyword and a list of sites: the call builds a value that holds them; the
	// variable the call is assigned to is that value
	for ci, c := range rf.f.Calls {
		if c.Decl || c.Off >= len(rf.f.Mask) || rf.f.Mask[c.Off] {
			continue
		}
		kp, _, ok := b.keywordPath(rf, c)
		if !ok {
			continue
		}
		var inner []int
		for _, a := range c.Args {
			if va := valueArg(a); a.Name != "" && len(va.Items) > 0 {
				for _, i := range rf.callsIn(va.Off, va.End) {
					if !rf.f.Calls[i].Decl && i != ci && rf.f.Calls[i].End <= va.End {
						inner = append(inner, i)
					}
				}
			}
		}
		if len(inner) == 0 {
			continue
		}
		id := b.node(rf.path+"#value#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "value", Name: c.Name(), Ctor: c.Name(), Gen: true})
		if _, ok := b.valScope[id]; !ok {
			b.valScope[id] = c.Scope
		}
		b.m.Nodes[id].Own, b.m.Nodes[id].OwnSite = kp, rf.site(c.Line)
		for _, i := range inner {
			rf.callCtx[rf.f.Calls[i].Off] = id
		}
		for _, a := range rf.f.Assigns {
			if a.Recv == "" && a.Expr != "" && a.ExprOff+len(a.Expr) == c.End && (a.Kind == "decl" || a.Kind == "assign") {
				b.bindVar(rf, a, id)
			}
		}
	}
}

// inlineTable says a call carries a list of calls by keyword: a table of routes written in place.
func (b *routeBuilder) inlineTable(rf *routeFile, c lexis.Call) bool {
	for _, a := range c.Args {
		if va := valueArg(a); a.Name != "" && len(va.Items) > 0 && len(rf.callsIn(va.Off, va.End)) > 0 {
			return true
		}
	}
	return false
}

// declaredAnywhere says a function of the name is declared in the repository (the code index covers files not read yet).
func (b *routeBuilder) declaredAnywhere(name string) bool {
	if len(b.funcDecls[name]) > 0 {
		return true
	}
	return b.code != nil && len(b.code.FuncsNamed(name)) > 0
}
