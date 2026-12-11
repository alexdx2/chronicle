package scan

import (
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Unit-wide prefixes and filesystem routes of the route engine: a key of a
// config file, an annotation or a call that prefixes every route of a module
// or application, a servlet table, and the routes a file's place stands for.
// Every name is a row of lexicon `routes`.

func routeLayer(name string) int {
	switch name {
	case "app":
		return graph.RouteLayerApp
	case "mount":
		return graph.RouteLayerMount
	case "version":
		return graph.RouteLayerVersion
	case "class":
		return graph.RouteLayerClass
	}
	return graph.RouteLayerContext
}

// ---- filesystem routes -----------------------------------------------------

func globRe(glob string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			if i+2 < len(glob) && glob[i+2] == '/' {
				b.WriteString("(?:.*/)?")
				i += 2
			} else {
				b.WriteString(".*")
				i++
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '{':
			j := strings.IndexByte(glob[i:], '}')
			if j < 0 {
				b.WriteString(`\{`)
				continue
			}
			alts := strings.Split(glob[i+1:i+j], ",")
			for k := range alts {
				alts[k] = regexp.QuoteMeta(alts[k])
			}
			b.WriteString("(?:" + strings.Join(alts, "|") + ")")
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// fsPath turns the place of a file into a route path.
func fsPath(file, strip string, ps lexicon.ParamSyntax) (string, bool) {
	dir := path.Dir(file)
	segs := strings.Split(dir, "/")
	st := strings.Split(strip, "/")
	at := -1
	for i := 0; i+len(st) <= len(segs); i++ {
		if strings.Join(segs[i:i+len(st)], "/") == strip {
			at = i + len(st)
		}
	}
	if at < 0 {
		return "", false
	}
	var out []string
	for _, s := range segs[at:] {
		switch {
		case ps.GroupOpen != "" && strings.HasPrefix(s, ps.GroupOpen) && strings.HasSuffix(s, ps.GroupClose):
			continue
		case ps.Open != "" && strings.HasPrefix(s, ps.Open) && strings.HasSuffix(s, ps.Close):
			name := strings.TrimSuffix(strings.TrimPrefix(s, ps.Open), ps.Close)
			name = strings.TrimPrefix(name, ps.Rest)
			out = append(out, "{"+name+"}")
		default:
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/"), true
}

func (b *routeBuilder) fsRoutes(rf *routeFile) {
	for _, row := range b.lx.Routes.FilesystemRoutes {
		if !globRe(row.Glob).MatchString(rf.path) {
			continue
		}
		p, ok := fsPath(rf.path, row.Strip, b.lx.Routes.PathParamSyntax)
		if !ok {
			continue
		}
		node := b.fileNode(rf)
		add := func(name string, line int) {
			if v := b.lx.RouteVerb(name); v != "" && v != "ANY" && name == strings.ToUpper(name) {
				b.m.Sites = append(b.m.Sites, graph.RouteSite{File: rf.path, Line: line, Text: rf.lineText(line), Node: node, Verbs: []string{v},
					Local: &graph.RoutePath{Text: p, File: rf.path, Line: line}, FS: true, Registrar: "filesystem"})
			}
		}
		for _, s := range rf.f.Scopes {
			if s.Kind == lexis.ScopeFunc && s.Parent == 0 {
				add(s.Name, s.Line)
			}
		}
		for _, a := range rf.f.Assigns {
			if a.Scope == 0 && a.Recv == "" {
				add(a.Name, a.Line)
			}
		}
		return
	}
}

// ---- unit calls and keys read from source ----------------------------------

func appRootDir(file string) string {
	d := path.Dir(file)
	if path.Base(d) == "src" {
		d = path.Dir(d)
	}
	return d
}

var (
	excludeListRe = regexp.MustCompile(`exclude\s*:\s*\[([\s\S]*)\]`)
	excludeStrRe  = regexp.MustCompile("(?:path\\s*:\\s*)?(['\"`])([^'\"`]*)['\"`]")
)

func excludesOf(opts string) []string {
	m := excludeListRe.FindStringSubmatch(opts)
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range excludeStrRe.FindAllStringSubmatch(m[1], -1) {
		if strings.HasPrefix(strings.TrimSpace(s[0]), "method") {
			continue
		}
		out = append(out, "/"+strings.TrimPrefix(s[2], "/"))
	}
	return out
}

// unitCalls reads the calls and keys of one source file that prefix its unit.
func (b *routeBuilder) unitCalls(rf *routeFile) {
	up := b.lx.Routes.UnitPrefix
	chained := map[int]bool{}
	for _, d := range rf.f.Calls {
		if d.Recv >= 0 {
			chained[d.Recv] = true
		}
	}
	// the argument spans of the file, to tell a call that is itself an argument of another call (built once)
	var argSpans [][3]int
	spansDone := false
	isArg := func(c lexis.Call) bool {
		if !spansDone {
			spansDone = true
			for _, d := range rf.f.Calls {
				for _, a := range d.Args {
					if !a.Fn && a.Off < a.End {
						argSpans = append(argSpans, [3]int{a.Off, a.End, d.Off})
					}
				}
			}
		}
		for _, sp := range argSpans {
			if sp[0] <= c.Off && c.End <= sp[1] && sp[2] != c.Off {
				return true
			}
		}
		return false
	}
	skip := func(c lexis.Call, row string, why string) {
		b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: rf.path, Line: c.Line, Text: rf.lineText(c.Line), Code: graph.CodeUnitCallSkip, Detail: row + " is no application-wide prefix here: " + why})
	}
	for ci, c := range rf.f.Calls {
		if c.Decl {
			continue
		}
		for _, row := range up.Calls {
			if row.Name != c.Name() || len(c.Args) == 0 || !hasExtIn(rf.path, row.Exts) {
				continue
			}
			// a call a chain goes on from, or one that is itself an argument of another call, builds a value: it is no
			// application-wide setting (spec W9 R1)
			if chained[ci] || isArg(c) {
				skip(c, row.Name, "the call builds a value another call goes on from or takes")
				break
			}
			// a call that takes a function or a block is a scope (spec W9 R1.5), never the prefix of the whole application
			takesFn := c.Block >= 0
			for ai, a := range c.Args {
				takesFn = takesFn || a.Fn || len(a.Items) > 0
				// a name handed over after the prefix is a declaration the call mounts
				if ai > 0 && a.Name == "" && a.Str < 0 && len(a.Pairs) == 0 && !isNumberText(a.Text) {
					if r, ok := lexis.ParseRef(a.Text, rf.f.Family); ok && len(r.Parts) > 0 {
						takesFn = true
					}
				}
			}
			if takesFn {
				skip(c, row.Name, "the call takes a function, a block or a declaration to mount")
				continue
			}
			g := unitGlobal{dir: appRootDir(rf.path), file: rf.path, site: rf.site(c.Line), row: row}
			if len(c.Callee) >= 2 {
				g.recv = c.Callee[0]
			}
			for _, as := range rf.f.Assigns {
				if as.ExprOff <= c.Off && c.Off < as.ExprOff+len(as.Expr) {
					g.bound = true
				}
			}
			if v, interp, ok := rf.strOf(c.Args[0]); ok && !interp {
				g.prefix, g.ok = v, true
			} else if exprLike(c.Args[0].Text) {
				// an expression: kept as one, the composer settles it with the repository's values (W13b part 3)
				b.note(rf.path, row.Name+" argument "+strings.TrimSpace(c.Args[0].Text)+" is not a literal; its value is read from the repository's values")
				g.expr = strings.TrimSpace(c.Args[0].Text)
			} else {
				b.note(rf.path, row.Name+" argument "+strings.TrimSpace(c.Args[0].Text)+" is not a literal; no prefix applied")
				continue
			}
			if len(c.Args) > 1 {
				g.exclude = excludesOf(c.Args[1].Text)
			}
			b.globals = append(b.globals, g)
		}
		if v := up.VersionSegment; v.Call != "" && c.Name() == v.Call && len(c.Args) > 0 && hasExtIn(rf.path, v.Exts) {
			opts := c.Args[0].Text
			isURI := false
			for _, tv := range v.TypeValues {
				if strings.Contains(opts, tv) {
					isURI = true
				}
			}
			if !isURI {
				continue
			}
			uv := unitVersion{dir: appRootDir(rf.path), prefix: "v", site: rf.site(c.Line), enabled: true}
			if pm := regexp.MustCompile(v.PrefixKey + `\s*:\s*(` + lexicon.Alt(b.lx.Values.FalseWords) + `|['"]([^'"]*)['"])`).FindStringSubmatch(opts); pm != nil {
				if b.lx.FalseWord(pm[1]) {
					uv.prefix = ""
				} else {
					uv.prefix = pm[2]
				}
			}
			if dm := regexp.MustCompile(v.DefaultKey + `\s*:\s*['"]([^'"]*)['"]`).FindStringSubmatch(opts); dm != nil {
				uv.defVer = dm[1]
			}
			b.versions = append(b.versions, uv)
		}
	}
	base := path.Base(rf.path)
	for _, row := range up.Files {
		if !strings.HasPrefix(base, row.FilePrefix) {
			continue
		}
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(row.Key) + `\s*[:=]\s*(?:(['"` + "`" + `])([^'"` + "`" + `$]*)['"` + "`" + `]|([^,}\s]+))`)
		masked := string(rf.f.Masked())
		for _, m := range re.FindAllStringSubmatchIndex(masked, -1) {
			line := 1 + strings.Count(masked[:m[0]], "\n")
			if m[4] < 0 {
				b.note(rf.path, row.Key+" is not a literal; its value is read from the repository's values")
				if m[6] >= 0 {
					b.unitFiles = append(b.unitFiles, unitFilePrefix{dir: path.Dir(rf.path), expr: strings.TrimSpace(masked[m[6]:m[7]]), site: rf.site(line), row: row})
				}
				continue
			}
			b.unitFiles = append(b.unitFiles, unitFilePrefix{dir: path.Dir(rf.path), prefix: masked[m[4]:m[5]], site: rf.site(line), row: row})
		}
	}
}

type unitFilePrefix struct {
	dir    string
	prefix string
	expr   string // the expression the prefix is configured by, when it is not a literal
	site   graph.PrefixSite
	row    lexicon.UnitFile
}

func hasExtIn(file string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	e := strings.ToLower(path.Ext(file))
	for _, x := range exts {
		if x == e {
			return true
		}
	}
	return false
}

// ---- config documents ------------------------------------------------------

type roProp struct {
	module  string
	key     string
	value   string
	profile bool
	site    graph.PrefixSite
}

// readProps reads the application config files of every module.
func readRouteProps(root string, files []string, moduleDir func(string) string) []roProp {
	cd := lexicon.Default().Routes.UnitPrefix.ConfigDocs
	var props []roProp
	for _, p := range files {
		base := path.Base(p)
		row, fileProfile, ok := cd.ConfigDocOf(base)
		if !ok {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		rawS := string(raw)
		module := moduleDir(p)
		site := func(line int) graph.PrefixSite { return siteLine(routeScanFile{path: p, raw: rawS}, line) }
		add := func(key, value string, line int, profile bool) {
			value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"'`))
			if pre := cd.ProfileKeyPrefix; pre != "" && strings.HasPrefix(key, pre) {
				if i := strings.Index(key, "."); i > 0 {
					key, profile = key[i+1:], true
				}
			}
			props = append(props, roProp{module: module, key: key, value: value, profile: profile, site: site(line)})
		}
		switch {
		case row.Format == "assign_lines":
			for _, key := range row.AssignKeys {
				re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(key) + `\s*[=:]\s*"?([^"\s#]*)"?`)
				for _, m := range re.FindAllStringSubmatchIndex(rawS, -1) {
					v := rawS[m[2]:m[3]]
					if v == "" || strings.Contains(v, "$") {
						continue
					}
					add(key, v, 1+strings.Count(rawS[:m[0]], "\n"), false)
				}
			}
		case strings.HasSuffix(base, ".properties"):
			for i, line := range strings.Split(rawS, "\n") {
				line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
				if line == "" || line[0] == '#' || line[0] == '!' {
					continue
				}
				if k, v, ok := cutProp(line); ok {
					add(k, v, i+1, fileProfile)
				}
			}
		default:
			dec := yaml.NewDecoder(strings.NewReader(rawS))
			for d := 0; d < 16; d++ {
				var doc yaml.Node
				if err := dec.Decode(&doc); err != nil {
					break
				}
				if len(doc.Content) == 0 {
					continue
				}
				var leaves []yamlLeaf
				walkYAMLLeaves(doc.Content[0], "", &leaves)
				docProfile := fileProfile
				for _, l := range leaves {
					if hasKey(cd.ProfileKeys, l.key) {
						docProfile = true
					}
				}
				for _, l := range leaves {
					add(l.key, l.value, l.line, docProfile)
				}
			}
		}
	}
	return props
}

func propsOf(props []roProp, module string, keys ...string) []valued {
	var base, prof []valued
	for _, p := range props {
		if p.module != module || !hasKey(keys, p.key) {
			continue
		}
		if p.profile {
			prof = append(prof, valued{p.value, p.site})
		} else {
			base = append(base, valued{p.value, p.site})
		}
	}
	if len(base) > 0 {
		return base
	}
	return prof
}

// buildHas says a module's build files name the artifact (as a whole name).
func buildHas(builds []string, marker string) bool {
	re := regexp.MustCompile(regexp.QuoteMeta(marker) + `(?:[^\w\-]|$)`)
	for _, b := range builds {
		if re.MatchString(b) {
			return true
		}
	}
	return false
}

func skipByBuild(c lexicon.BuildCond, builds []string) bool {
	if len(c.Has) == 0 && len(c.Lacks) == 0 {
		return false
	}
	for _, h := range c.Has {
		if !buildHas(builds, h) {
			return false
		}
	}
	for _, l := range c.Lacks {
		if buildHas(builds, l) {
			return false
		}
	}
	return true
}

var placeholderRe2 = regexp.MustCompile(`\$\{\s*([A-Za-z0-9_.\-]+)\s*(?::[^}]*)?\}`)

// units turns what the files declare outside their routes into prefixes.
func (b *routeBuilder) units(t *graph.ConfigHosts, root string, files []string, modFiles map[string][]string, moduleDir func(string) string) {
	// a prefix written in code no entry point reaches applies to nothing (spec W10 D5): dropped when it is the only
	// prefix its application shows; several different ones stay, the ambiguity rule decides
	b.keepConfiguringExprs()
	var live []unitGlobal
	distinct := map[string]bool{}
	for _, g := range b.globals {
		distinct[g.prefix+"\x00"+g.expr] = true
	}
	for _, g := range b.globals {
		if ok, why := b.m.Reach.At(g.file, g.site.Line); !ok && len(distinct) == 1 {
			b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: g.file, Line: g.site.Line, Text: g.site.Text, Code: graph.CodeEpUnreached,
				Detail: g.row.Name + " is no application-wide prefix: " + why, Outcome: graph.OutcomeDropped})
			continue
		}
		live = append(live, g)
	}
	b.globals = live
	lx := b.lx
	up := lx.Routes.UnitPrefix
	props := readRouteProps(root, files, moduleDir)
	builds := map[string][]string{}
	for _, p := range files {
		base := path.Base(p)
		if hasKey(up.ConfigDocs.BuildFiles, base) {
			if raw, ok := readSmall(root, p); ok {
				m := moduleDir(p)
				builds[m] = append(builds[m], string(raw))
			}
		}
	}
	engineOf := func(module string, exts []string) []string {
		var out []string
		for _, f := range modFiles[module] {
			if lx.EngineFile(f) && hasExtIn(f, exts) && b.files[f] != nil {
				out = append(out, f)
			}
		}
		return out
	}
	// config keys
	modules := map[string]bool{}
	for _, p := range props {
		modules[p.module] = true
	}
	for _, m := range sortedMapKeys(modules) {
		for _, row := range up.ConfigKeys {
			if skipByBuild(row.SkipIfBuild, builds[m]) {
				continue
			}
			vals := propsOf(props, m, row.Keys...)
			if len(vals) == 0 {
				continue
			}
			v, ok, amb := uniqueValue(vals)
			if amb {
				t.NoteRoute(row.Framework, m, "two different values for "+row.Keys[0]+" in module "+m+"; no prefix applied")
				continue
			}
			if !ok {
				continue
			}
			val, resolved := resolvePropValue(v.value)
			expr := ""
			if !resolved || val == "" && strings.Contains(v.value, "${") {
				// a value the properties alone do not give (another property, an environment read with no default or an empty
				// one): kept as the expression, the composer settles it with the repository's values (W13b part 3)
				t.NoteRoute(row.Framework, v.site.File, "the value of "+row.Keys[0]+" ("+v.value+") is not a literal; it is read from the repository's values")
				val, expr = "", v.value
			}
			fl := engineOf(m, row.Exts)
			if len(fl) == 0 {
				continue
			}
			if len(row.OnlyFiles) > 0 && !hasKey(row.OnlyFiles, path.Base(v.site.File)) {
				continue
			}
			rp := graph.RoutePrefix{Framework: row.Framework, Layer: routeLayer(row.Layer), Files: fl, Prefix: val, Expr: expr, Sites: []graph.PrefixSite{v.site}}
			if expr != "" {
				rp.Refs = propRefs(props, m, expr, 0)
			}
			if len(row.OnlyAnnots) > 0 {
				rp.Files = b.filesWithAnnot(fl, row.OnlyAnnots)
				if len(rp.Files) == 0 {
					continue
				}
			}
			t.AddRoutePrefix(rp)
		}
	}
	// placeholders of route paths
	seenRef := map[string]bool{}
	addRefs := func(p *graph.RoutePath) {
		if p == nil || !strings.Contains(p.Text, "${") {
			return
		}
		for _, k := range placeholderRe2.FindAllStringSubmatch(p.Text, -1) {
			if seenRef[p.File+"\x00"+k[1]] {
				continue
			}
			seenRef[p.File+"\x00"+k[1]] = true
			v, ok, amb := uniqueValue(propsOf(props, moduleDir(p.File), k[1]))
			if amb {
				t.NoteRoute(up.ConfigDocs.Framework(), p.File, "the placeholder ${"+k[1]+"} has two values in module "+moduleDir(p.File))
				continue
			}
			if !ok {
				continue
			}
			if val, resolved := resolvePropValue(v.value); resolved {
				t.RouteProps = append(t.RouteProps, graph.RouteProp{File: p.File, Key: k[1], Value: val, Site: v.site})
			}
		}
	}
	for _, n := range b.m.Nodes {
		addRefs(n.Own)
	}
	for _, s := range b.m.Sites {
		addRefs(s.Local)
	}
	for _, mt := range b.m.Mounts {
		addRefs(mt.Prefix)
	}
	// annotation prefixes (application path), beaten by a servlet table row
	servlet := b.servletApp(root, files, moduleDir)
	byModule := map[string][]valued{}
	openApp := map[string][]valued{}        // the application paths that are expressions no constant gives
	rowOf := map[string]lexicon.UnitAnnot{} // the annotation row a module's application path came from
	for _, a := range b.appPaths {
		v := a.path.Text
		if a.path.Expr {
			c, ok := constOf(b, a.path.Text)
			if !ok {
				t.NoteRoute(a.row.Framework, a.site.File, "@"+a.row.Name+"("+a.path.Text+") is not a literal; its value is read from the repository's values")
				openApp[a.module] = append(openApp[a.module], valued{a.path.Text, a.site})
				rowOf[a.module] = a.row
				continue
			}
			v = c
		}
		byModule[a.module] = append(byModule[a.module], valued{v, a.site})
		rowOf[a.module] = a.row
	}
	for m, vs := range servlet {
		byModule[m] = vs
		if _, ok := rowOf[m]; !ok && len(up.Annots) > 0 {
			rowOf[m] = up.Annots[0] // a descriptor's application mapping is the same kind of prefix
		}
	}
	for _, m := range sortedMapKeys(byModule) {
		v, ok, amb := uniqueValue(byModule[m])
		if amb {
			t.NoteRoute(rowOf[m].Framework, m, "two different application paths in module "+m+"; no prefix applied")
			continue
		}
		if !ok {
			continue
		}
		fl := b.filesImporting(engineOf(m, rowOf[m].Exts), up.ContainerImports)
		if len(fl) == 0 {
			continue
		}
		t.AddRoutePrefix(graph.RoutePrefix{Framework: rowOf[m].Framework, Layer: routeLayer(rowOf[m].Layer), Files: fl, Prefix: v.value, Sites: []graph.PrefixSite{v.site}})
		b.contextRoot(t, root, files, m, fl, moduleDir)
	}
	// an application path written as an expression nothing in the code gives: the prefix is configured, its value is not known here
	for _, m := range sortedMapKeys(openApp) {
		if _, has := byModule[m]; has {
			continue
		}
		v, ok, amb := uniqueValue(openApp[m])
		if amb || !ok {
			continue
		}
		fl := b.filesImporting(engineOf(m, rowOf[m].Exts), up.ContainerImports)
		if len(fl) == 0 {
			continue
		}
		t.AddRoutePrefix(graph.RoutePrefix{Framework: rowOf[m].Framework, Layer: routeLayer(rowOf[m].Layer), Files: fl, Expr: v.value, Sites: []graph.PrefixSite{v.site}})
	}
	// global prefixes
	byDir := map[string][]unitGlobal{}
	for _, g := range b.globals {
		byDir[g.dir] = append(byDir[g.dir], g)
	}
	for _, dir := range sortedMapKeys(byDir) {
		// the literal prefixes and the expressions are two sets: the literals decide as before, the expressions
		// are carried beside them (the composer settles them; a literal never loses to one it cannot read)
		var lits, exprs []unitGlobal
		for _, g := range byDir[dir] {
			if g.expr != "" {
				exprs = append(exprs, g)
			} else {
				lits = append(lits, g)
			}
		}
		for _, gs := range [][]unitGlobal{lits, exprs} {
			if len(gs) == 0 {
				continue
			}
			amb := false
			for _, g := range gs[1:] {
				if g.prefix != gs[0].prefix || g.expr != gs[0].expr {
					amb = true
				}
			}
			if amb {
				t.NoteRoute(gs[0].row.Framework, dir, "two different "+gs[0].row.Name+" values for one application; no prefix applied")
				continue
			}
			t.AddRoutePrefix(graph.RoutePrefix{Framework: gs[0].row.Framework, Layer: routeLayer(gs[0].row.Layer), Dir: dir, Exts: gs[0].row.Exts,
				Prefix: gs[0].prefix, Expr: gs[0].expr, Exclude: gs[0].exclude, Sites: []graph.PrefixSite{gs[0].site}})
		}
	}
	// versions per controller file
	byFile := map[string][]ctrlVersion{}
	for _, cv := range b.ctrlVers {
		byFile[cv.file] = append(byFile[cv.file], cv)
	}
	for _, f := range sortedMapKeys(byFile) {
		uv, ok := b.versionFor(f)
		if !ok {
			continue
		}
		var vers []string
		method := false
		var site graph.PrefixSite
		for _, cv := range byFile[f] {
			method = method || cv.hasMethod
			for _, v := range cv.versions {
				vers = append(vers, v)
				site = cv.site
			}
		}
		if method {
			t.NoteRoute(up.VersionSegment.Framework, f, "the controller uses @"+up.VersionSegment.MethodAnnot+" on methods; the version segment cannot be pinned to the routes")
			continue
		}
		vers = uniqStrings(vers)
		if len(vers) > 1 {
			t.NoteRoute(up.VersionSegment.Framework, f, "the controllers of the file carry different versions; no version segment applied")
			continue
		}
		version := uv.defVer
		if len(vers) == 1 {
			version = vers[0]
		}
		if version == "" || strings.ContainsAny(version, "[]") || hasKey(up.VersionSegment.Neutral, version) {
			continue
		}
		sites := []graph.PrefixSite{uv.site}
		if site.File != "" {
			sites = append(sites, site)
		}
		t.AddRoutePrefix(graph.RoutePrefix{Framework: up.VersionSegment.Framework, Layer: graph.RouteLayerVersion, Files: []string{f}, Prefix: "/" + uv.prefix + version, Sites: sites})
	}
	for _, uf := range b.unitFiles {
		t.AddRoutePrefix(graph.RoutePrefix{Framework: uf.row.Framework, Layer: routeLayer(uf.row.Layer), Dir: uf.dir, Exts: uf.row.Exts,
			Only: uf.row.Only, Prefix: uf.prefix, Expr: uf.expr, Sites: []graph.PrefixSite{uf.site}})
	}
}

func (b *routeBuilder) versionFor(file string) (unitVersion, bool) {
	best, depth := unitVersion{}, -1
	for _, v := range b.versions {
		if (v.dir == "." || strings.HasPrefix(file, v.dir+"/")) && strings.Count(v.dir, "/") > depth {
			best, depth = v, strings.Count(v.dir, "/")
		}
	}
	return best, depth >= 0
}

// filesWithAnnot keeps the files that hold a site registered by one of the annotations.
func (b *routeBuilder) filesWithAnnot(files, annots []string) []string {
	has := map[string]bool{}
	for _, s := range b.m.Sites {
		for _, a := range annots {
			if s.Annot == a {
				has[s.File] = true
			}
		}
	}
	var out []string
	for _, f := range files {
		if has[f] {
			out = append(out, f)
		}
	}
	return out
}

// constOf reads a constant name as a path value when the repository defines it once.
func constOf(b *routeBuilder, expr string) (string, bool) {
	name := expr
	class := ""
	if i := strings.LastIndex(expr, "."); i >= 0 {
		class, name = expr[:i], expr[i+1:]
		if j := strings.LastIndex(class, "."); j >= 0 {
			class = class[j+1:]
		}
	}
	var val string
	n := 0
	for _, rf := range b.files {
		for _, a := range rf.f.Assigns {
			if a.Name != name || a.Str < 0 || a.Str >= len(rf.f.Strs) {
				continue
			}
			if class != "" {
				ok := false
				for _, s := range rf.f.Scopes {
					if s.Kind == lexis.ScopeType && strings.EqualFold(s.Name, class) && s.ID == a.Scope {
						ok = true
					}
				}
				if !ok {
					continue
				}
			}
			v := rf.f.Strs[a.Str].Value()
			if n > 0 && v != val {
				return "", false
			}
			val, n = v, n+1
		}
	}
	return val, n > 0
}

// ---- servlet tables --------------------------------------------------------

var (
	xmlBlockRe = func(tag string) *regexp.Regexp { return regexp.MustCompile(`(?s)<` + tag + `>(.*?)</` + tag + `>`) }
	xmlElemRe  = func(tag string) *regexp.Regexp {
		return regexp.MustCompile(`<` + tag + `>\s*([^<\s]+)\s*</` + tag + `>`)
	}
)

type servletRow struct {
	module    string
	class     string
	pattern   string
	site      graph.PrefixSite
	container bool
}

func (b *routeBuilder) servletRows(root string, files []string, moduleDir func(string) string) []servletRow {
	if b.servlets != nil {
		return b.servlets
	}
	st := b.lx.Routes.UnitPrefix.DescriptorMounts
	out := []servletRow{}
	b.servlets = out
	if st.File == "" {
		return out
	}
	for _, p := range files {
		if path.Base(p) != st.File {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		src := string(raw)
		rf := routeScanFile{path: p, raw: src}
		classOf, cont := map[string]string{}, map[string]bool{}
		for _, m := range xmlBlockRe(st.Servlet).FindAllStringSubmatch(src, -1) {
			name := xmlElemRe(st.Name).FindStringSubmatch(m[1])
			cls := xmlElemRe(st.Class).FindStringSubmatch(m[1])
			if name == nil {
				continue
			}
			if cls != nil {
				classOf[name[1]] = cls[1]
				if hasKey(st.Containers, cls[1]) {
					cont[name[1]] = true
				}
			}
			for _, mk := range st.ContainerMarkers {
				if strings.Contains(m[1], mk) {
					cont[name[1]] = true
				}
			}
		}
		for _, m := range xmlBlockRe(st.Mapping).FindAllStringSubmatchIndex(src, -1) {
			block := src[m[2]:m[3]]
			name := xmlElemRe(st.Name).FindStringSubmatch(block)
			pat := regexp.MustCompile(`<` + st.Pattern + `>\s*([^<\s]+)\s*</` + st.Pattern + `>`).FindStringSubmatchIndex(block)
			if name == nil || pat == nil {
				continue
			}
			out = append(out, servletRow{module: moduleDir(p), class: classOf[name[1]], pattern: block[pat[2]:pat[3]],
				site: siteAt(rf, m[2]+pat[0]), container: cont[name[1]]})
		}
	}
	b.servlets = out
	return out
}

// servletApp gives the application path a resource-framework servlet is mapped to, per module.
func (b *routeBuilder) servletApp(root string, files []string, moduleDir func(string) string) map[string][]valued {
	out := map[string][]valued{}
	for _, r := range b.servletRows(root, files, moduleDir) {
		if !r.container {
			continue
		}
		v := strings.TrimSuffix(strings.TrimSuffix(r.pattern, "*"), "/")
		out[r.module] = append(out[r.module], valued{v, r.site})
	}
	return out
}

// servletMounts mounts the class a servlet row names under its pattern.
func (b *routeBuilder) servletMounts(root string, files []string, moduleDir func(string) string) []graph.RouteMount {
	var out []graph.RouteMount
	for _, r := range b.servletRows(root, files, moduleDir) {
		if r.container || r.class == "" {
			continue
		}
		name := r.class
		if i := strings.LastIndex(name, "."); i >= 0 {
			name = name[i+1:]
		}
		cands := b.typeNodes[name]
		if len(cands) != 1 || strings.Contains(r.pattern, "*") && !strings.HasSuffix(r.pattern, "/*") {
			continue
		}
		out = append(out, graph.RouteMount{From: -1, To: cands[0], Prefix: &graph.RoutePath{Text: strings.TrimSuffix(r.pattern, "/*"), File: r.site.File, Line: r.site.Line}, Site: r.site})
	}
	return out
}

// contextRoot adds a web archive's context root of a module with an application path.
func (b *routeBuilder) contextRoot(t *graph.ConfigHosts, root string, files []string, module string, fl []string, moduleDir func(string) string) {
	cr := b.lx.Routes.UnitPrefix.ArchiveRoot
	if cr.File == "" {
		return
	}
	var roots []valued
	for _, p := range files {
		if path.Base(p) != cr.File || moduleDir(p) != module {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		if m := xmlElemRe(cr.Element).FindStringSubmatchIndex(string(raw)); m != nil {
			roots = append(roots, valued{string(raw)[m[2]:m[3]], siteAt(routeScanFile{path: p, raw: string(raw)}, m[0])})
		}
	}
	if v, ok, amb := uniqueValue(roots); ok {
		t.AddRoutePrefix(graph.RoutePrefix{Framework: cr.Framework, Layer: graph.RouteLayerContext, Files: fl, Prefix: v.value, Sites: []graph.PrefixSite{v.site}})
		return
	} else if amb {
		t.NoteRoute(cr.Framework, module, "two different context roots in module "+module+"; no prefix applied")
		return
	}
	for _, p := range files {
		if path.Base(p) != cr.BuildFile || path.Dir(p) != module && !(module == "." && path.Dir(p) == ".") {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		src := string(raw)
		if !regexp.MustCompile(`<packaging>\s*` + cr.Packaging + `\s*</packaging>`).MatchString(src) {
			continue
		}
		m := regexp.MustCompile(`<` + cr.FinalName + `>\s*([^<\s$]+)\s*</` + cr.FinalName + `>`).FindStringSubmatchIndex(src)
		if m == nil || hasKey(cr.RootNames, src[m[2]:m[3]]) {
			continue
		}
		t.AddRoutePrefix(graph.RoutePrefix{Framework: cr.Framework, Layer: graph.RouteLayerContext, Files: fl, Prefix: "/" + src[m[2]:m[3]], Sites: []graph.PrefixSite{siteAt(routeScanFile{path: p, raw: src}, m[0])}})
	}
}

// propRefs reads the properties of a module's configuration an expression names (`${key}` or `${key:default}`),
// and the ones their values name in turn: what the composer needs to settle the expression (W13b part 3).
func propRefs(props []roProp, module, text string, depth int) []graph.RouteProp {
	if depth > 4 {
		return nil
	}
	var out []graph.RouteProp
	seen := map[string]bool{}
	for _, k := range placeholderRe2.FindAllStringSubmatch(text, -1) {
		if seen[k[1]] {
			continue
		}
		seen[k[1]] = true
		v, ok, _ := uniqueValue(propsOf(props, module, k[1]))
		if !ok {
			continue
		}
		out = append(out, graph.RouteProp{File: v.site.File, Key: k[1], Value: v.value, Site: v.site})
		out = append(out, propRefs(props, module, v.value, depth+1)...)
	}
	return out
}

// exprLike says the text of an argument reads as an expression a value can be found for (a name, a member, a call, a
// template), not a number, a flag or a block.
func exprLike(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || isNumberText(t) {
		return false
	}
	lx := lexicon.Default()
	if lx.LiteralWord(t) || lx.LiteralWord(strings.ToLower(t)) || lx.IsSelfWord(t) {
		return false
	}
	c := t[0]
	return c == '_' || c == '$' || c == '`' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// keepConfiguringExprs drops the prefixes that are only an expression (nothing literal to read) when the call is not a
// configuration of the application: the call is the value of an assignment, it is a function the repository declares,
// or its receiver is not an object the unit registers routes on while other objects are (W13b: an expression is
// settled with the repository's values, so it must not be taken from a call that merely shares a word with a prefix call).
func (b *routeBuilder) keepConfiguringExprs() {
	recvs := map[string]map[string]bool{}
	for _, s := range b.m.Sites {
		rf := b.files[s.File]
		if rf == nil {
			continue
		}
		d := appRootDir(s.File)
		for _, c := range rf.f.Calls {
			if c.Decl || c.Line != s.Line {
				continue
			}
			cc := c
			for i := 0; cc.Chained && cc.Recv >= 0 && cc.Recv < len(rf.f.Calls) && i < 32; i++ {
				cc = rf.f.Calls[cc.Recv]
			}
			if len(cc.Callee) >= 2 {
				if recvs[d] == nil {
					recvs[d] = map[string]bool{}
				}
				recvs[d][cc.Callee[0]] = true
			}
		}
	}
	var out []unitGlobal
	for _, g := range b.globals {
		if g.expr != "" {
			why := ""
			switch {
			case g.bound:
				why = "the call builds a value that is assigned"
			case len(b.funcDecls[g.row.Name]) > 0:
				why = g.row.Name + " is a function the repository declares"
			case g.recv != "" && len(recvs[g.dir]) > 0 && !recvs[g.dir][g.recv]:
				why = g.recv + " is no object the unit registers its routes on"
			}
			if why != "" {
				b.m.Ledger = append(b.m.Ledger, graph.RouteLedger{File: g.file, Line: g.site.Line, Text: g.site.Text, Code: graph.CodeUnitCallSkip,
					Detail: g.row.Name + " is no application-wide prefix here: " + why})
				continue
			}
		}
		out = append(out, g)
	}
	b.globals = out
}
