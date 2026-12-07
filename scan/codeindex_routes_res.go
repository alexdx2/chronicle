package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Resources, route files and prefixes written as a chained head, of the route
// engine: a call that registers the conventional routes of a named resource
// (routes.resources), a call whose keyword arguments name route files and their
// prefixes (routes.route_files), the prefix a group takes from the call it hangs
// on (`Route::prefix('v1')->group(..)`), a group that includes a route file.

var (
	symbolRe   = regexp.MustCompile(`^:([A-Za-z_]\w*)$`)
	rocketRe   = regexp.MustCompile(`^(["'])([^"']*)["']\s*=>`)
	fileCallRe = regexp.MustCompile(`^(\w+)\(\s*(['"])([^'"]+)['"]\s*\)$`)
	quotedAny  = regexp.MustCompile(`['"]([^'"]*)['"]`)
)

func (b *routeBuilder) resourceRow(file, name string) *lexicon.ResourceRow {
	ext := strings.ToLower(path.Ext(file))
	for i := range b.lx.Routes.Resources {
		r := &b.lx.Routes.Resources[i]
		okExt := len(r.Exts) == 0
		for _, e := range r.Exts {
			okExt = okExt || e == ext
		}
		for _, c := range r.Calls {
			if c == name && okExt {
				return r
			}
		}
	}
	return nil
}

// symbolPath reads `:name` in the files whose paths are written as symbols.
func (b *routeBuilder) symbolPath(rf *routeFile, a lexis.Arg) (string, bool) {
	if !b.lx.RouteWord("symbol_path_exts", strings.ToLower(path.Ext(rf.path))) {
		return "", false
	}
	if m := symbolRe.FindStringSubmatch(strings.TrimSpace(a.Text)); m != nil {
		return m[1], true
	}
	return "", false
}

// rocketPath reads the key of a `"up" => "target"` pair as the path.
func rocketPath(a lexis.Arg) (string, bool) {
	if m := rocketRe.FindStringSubmatch(strings.TrimSpace(a.Text)); m != nil {
		return m[2], true
	}
	return "", false
}

// words lists the words of an argument that names actions (`[:index, :show]`, `['index']`).
func (b *routeBuilder) actionWords(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range wordRe2.FindAllString(text, -1) {
		out[w] = true
	}
	return out
}

// chainAfter lists the calls chained right after call c (`->only([...])`).
func (b *routeBuilder) chainAfter(rf *routeFile, c lexis.Call) []lexis.Call {
	var out []lexis.Call
	pos := c.End
	for len(out) < 8 {
		for pos < len(rf.raw) && strings.IndexByte(" \t\r\n.-?>", rf.raw[pos]) >= 0 {
			pos++
		}
		var next *lexis.Call
		for i := range rf.f.Calls {
			if rf.f.Calls[i].Off == pos && rf.f.Calls[i].Chained {
				next = &rf.f.Calls[i]
				break
			}
		}
		if next == nil {
			break
		}
		out = append(out, *next)
		pos = next.End
	}
	return out
}

// resourceCall registers the conventional routes of `resources :name, only: [..] do .. end`.
func (b *routeBuilder) resourceCall(rf *routeFile, c lexis.Call) (int, bool) {
	row := b.resourceRow(rf.path, c.Name())
	if row == nil || len(c.Args) == 0 || c.Decl {
		return 0, false
	}
	name := ""
	if v, interp, ok := rf.strOf(c.Args[0]); ok && !interp {
		name = strings.Trim(v, "/")
	} else if s, ok := b.symbolPath(rf, c.Args[0]); ok {
		name = s
	}
	if name == "" {
		return 0, false
	}
	actions := map[string]bool{}
	for _, a := range row.Default {
		actions[a] = true
	}
	f := b.lx.Routes.ResourceFilters
	narrow := func(key, text string) {
		switch key {
		case f.Only:
			ws := b.actionWords(text)
			for a := range actions {
				if !ws[a] {
					delete(actions, a)
				}
			}
		case f.Except:
			for w := range b.actionWords(text) {
				delete(actions, w)
			}
		}
	}
	for _, a := range c.Args[1:] {
		if a.Name != "" {
			narrow(a.Name, strings.TrimPrefix(a.Text, a.Name))
		}
	}
	for _, x := range b.chainAfter(rf, c) {
		for _, a := range x.Args {
			narrow(x.Name(), a.Text)
		}
	}
	node := b.node(rf.path+"#region#"+itoaR(c.Off), graph.RouteNode{File: rf.path, Kind: "region", Name: c.Name()})
	b.m.Nodes[node].Own = &graph.RoutePath{Text: name, File: rf.path, Line: c.Line}
	b.m.Nodes[node].OwnSite = rf.site(c.Line)
	b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: b.mountFrom(rf, c), To: node, Site: rf.site(c.Line)})
	for _, act := range row.Default {
		if !actions[act] {
			continue
		}
		for _, r := range row.Actions[act] {
			b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Node: node, Verbs: []string{strings.ToUpper(r.Verb)},
				Local: &graph.RoutePath{Text: r.Path, File: rf.path, Line: c.Line}, Registrar: c.Name()})
		}
	}
	if blk := b.blockScope(rf, c); blk >= 0 {
		rf.regions = append(rf.regions, routeRegion{node: node, scope: blk, start: c.Off, end: rf.lineEndOff(rf.f.Scopes[blk].EndLine)})
	}
	return node, true
}

// chainHeadPrefix finds the prefix a chained call gets from a prefix_head_calls call before it in its chain.
func (b *routeBuilder) chainHeadPrefix(rf *routeFile, c lexis.Call) *graph.RoutePath {
	if !c.Chained {
		return nil
	}
	pos := c.Off - 1
	for depth := 0; depth < 8; depth++ {
		for pos >= 0 && strings.IndexByte(" \t\r\n.-?>", rf.raw[pos]) >= 0 {
			pos--
		}
		if pos < 0 {
			return nil
		}
		var prev *lexis.Call
		for i := range rf.f.Calls {
			if rf.f.Calls[i].End == pos+1 {
				prev = &rf.f.Calls[i]
			}
		}
		if prev == nil {
			return nil
		}
		if b.lx.RouteWord("prefix_head_calls", prev.Name()) && len(prev.Args) > 0 {
			if p := b.pathOfArg(rf, prev.Args[0]); p != nil && !p.Expr {
				return p
			}
			return nil
		}
		pos = prev.Off - 1
	}
	return nil
}

// routeFilesOf lists the repository files that end with a path written in an argument (`__DIR__.'/../routes/api.php'`).
func (b *routeBuilder) routeFilesOf(from, text string) []string {
	ms := quotedAny.FindAllStringSubmatch(text, -1)
	if len(ms) == 0 || b.code == nil {
		return nil
	}
	rel := ms[len(ms)-1][1]
	if strings.HasPrefix(strings.TrimPrefix(rel, "/"), "..") {
		// written from the file's own directory
		joined := path.Join(path.Dir(from), strings.TrimPrefix(rel, "/"))
		for _, f := range b.code.Files {
			if f == joined {
				return []string{f}
			}
		}
	}
	for strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "./") || strings.HasPrefix(rel, "../") {
		rel = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(rel, "/"), "./"), "../")
	}
	if rel == "" {
		return nil
	}
	var out []string
	best := -1
	for _, f := range b.code.Files {
		if f != rel && !strings.HasSuffix(f, "/"+rel) {
			continue
		}
		// the file nearest to the one that names it
		common := 0
		for a, bb := strings.Split(path.Dir(f), "/"), strings.Split(path.Dir(from), "/"); common < len(a) && common < len(bb) && a[common] == bb[common]; common++ {
		}
		switch {
		case common > best:
			best, out = common, []string{f}
		case common == best:
			out = append(out, f)
		}
	}
	return out
}

// fileMounts: a group that includes a route file (`group(base_path('routes/api.php'))`) mounts the file's routes.
func (b *routeBuilder) fileMounts(rf *routeFile, c lexis.Call, node int) {
	for _, a := range c.Args {
		m := fileCallRe.FindStringSubmatch(strings.TrimSpace(a.Text))
		if m == nil || !b.lx.RouteWord("file_calls", m[1]) {
			continue
		}
		for _, f := range b.routeFilesOf(rf.path, m[2]+m[3]+m[2]) {
			to := b.node(f+"#file", graph.RouteNode{File: f, Kind: "file"})
			b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: node, To: to, Site: rf.site(c.Line)})
		}
	}
}

// routeFileCall reads `withRouting(api: '../routes/api.php', apiPrefix: 'v1', health: '/up')`.
func (b *routeBuilder) routeFileCall(rf *routeFile, c lexis.Call) {
	for _, row := range b.lx.Routes.RouteFiles {
		if row.Call != c.Name() {
			continue
		}
		prefixOf := func(key string) (string, bool) {
			def := row.Prefixes[key]
			for _, a := range c.Args {
				if a.Name != "" && a.Name == row.PrefixKeys[key] {
					if v, _, ok := rf.strOf(a); ok {
						return v, true
					}
				}
			}
			return def, true
		}
		for _, a := range c.Args {
			if a.Name == "" {
				continue
			}
			if _, ok := row.Prefixes[a.Name]; ok {
				pf, _ := prefixOf(a.Name)
				for _, f := range b.routeFilesOf(rf.path, a.Text) {
					to := b.node(f+"#file", graph.RouteNode{File: f, Kind: "file"})
					var p *graph.RoutePath
					if pf != "" {
						p = &graph.RoutePath{Text: pf, File: rf.path, Line: a.Line}
					}
					b.m.Mounts = append(b.m.Mounts, graph.RouteMount{From: -1, To: to, Prefix: p, Site: rf.site(a.Line)})
				}
			}
			if row.RouteKey != "" && a.Name == row.RouteKey {
				if v, interp, ok := rf.strOf(a); ok && !interp && v != "" {
					b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: a.Line, Text: rf.lineText(a.Line), Node: b.fileNode(rf),
						Verbs: []string{row.RouteVerb}, Local: &graph.RoutePath{Text: v, File: rf.path, Line: a.Line}, Registrar: "implicit"})
				}
			}
		}
	}
}

func (b *routeBuilder) isRouteFileCall(name string) bool {
	for _, r := range b.lx.Routes.RouteFiles {
		if r.Call == name {
			return true
		}
	}
	return false
}

// implicitRoute reads a call that registers a route by itself (`GraphQLModule.forRoot({ path: '/gql' })`).
func (b *routeBuilder) implicitRoute(rf *routeFile, c lexis.Call) bool {
	for _, row := range b.lx.Routes.ImplicitRoutes {
		if row.Call != c.Name() || c.Decl {
			continue
		}
		if row.Receiver != "" && (len(c.Callee) < 2 || c.Callee[len(c.Callee)-2] != row.Receiver) {
			continue
		}
		p := row.Default
		for _, a := range c.Args {
			if v, _, ok := objectKey(a.Text, []string{row.Key}); ok && v != "" && row.Key != "" {
				p = v
			}
		}
		if p == "" && !(row.InRegion && rf.regionAt(c) >= 0) {
			continue // no path of its own: only a call inside a mounting call serves the mount's path
		}
		b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Node: b.ctx(rf, c), Verbs: []string{strings.ToUpper(row.Method)},
			Local: &graph.RoutePath{Text: p, File: rf.path, Line: c.Line}, Registrar: "implicit", Bare: row.Bare})
		return true
	}
	return false
}
