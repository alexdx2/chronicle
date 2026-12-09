package scan

import (
	"bytes"
	"io"
	"path"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Deploy bindings (spec W7 B5). A deploy document says which unit runs with which environment:
// the variable of a unit bound to an address. The pass reads every document that spells an
// environment the way the lexicon's deploy_env_forms say (Helm values, compose and its override
// and env_file, kustomize configMapGenerator literals and patches, Kubernetes manifests, ECS task
// definitions as JSON, Terraform container definitions) and records one graph.EnvBinding for each
// variable whose value is an address. The unit is the image that runs (deploy_unit_keys.image),
// else a name the document writes (deploy_unit_keys.names), else the key it stands under. What the
// document does not say it does not guess: a value that is no address, a unit that has no name,
// a commented-out line, a README, produce nothing.

// bindDoc is one parsed YAML (or JSON) document of a deploy file.
type bindDoc struct {
	file string
	dir  string
	env  string
	raw  []string // lines of the file, for evidence text
	root *yaml.Node
	kind string // kind of a Kubernetes document
	name string // metadata.name of a Kubernetes document
}

// bindIndex is what the first pass over all documents learns, across files.
type bindIndex struct {
	// imageOfKey: directory + key of a mapping that has an image -> the unit that image names
	imageOfKey map[string]string
	// imageOfDir: the directory name a values file stands in -> the unit its root mapping names
	imageOfDir map[string]string
	// workload: metadata.name of a workload document -> the unit its first container's image names
	workload map[string]string
	// configMap: name of a config map a container takes its environment from -> that container's unit
	configMap map[string]string
	// chart: directory -> the name its Chart file gives
	chart map[string]string
}

type bindCollector struct {
	t       *graph.ConfigHosts
	root    string
	docs    []*bindDoc
	idx     bindIndex
	dotenv  map[string]map[string]string
	seen    map[string]bool
	tracked map[string]bool // the files in scope: nothing else is read for a value
}

// dotenvNames are the interpolation files of a directory, strongest first. A
// per-machine .env counts only when it is in scope (tracked); a tracked
// defaults or example file stands in for an untracked one.
var dotenvNames = []string{".env", ".env.defaults", ".env.example", ".env.dist"}

// collectBindings reads the deploy documents among files (repo-relative, tracked, sorted).
func collectBindings(t *graph.ConfigHosts, root string, files []string) {
	c := &bindCollector{t: t, root: root, dotenv: map[string]map[string]string{}, seen: map[string]bool{}, tracked: map[string]bool{},
		idx: bindIndex{imageOfKey: map[string]string{}, imageOfDir: map[string]string{}, workload: map[string]string{}, configMap: map[string]string{}, chart: map[string]string{}}}
	var tf []string
	for _, p := range files {
		c.tracked[p] = true
	}
	for _, p := range files {
		if skipDeployPath(p) {
			continue
		}
		switch strings.ToLower(path.Ext(p)) {
		case ".yaml", ".yml", ".json":
			body, ok := readSmall(root, p)
			if !ok || !mayBindEnv(p, body) {
				continue
			}
			c.addDocs(p, body)
		case ".tf", ".tfvars":
			tf = append(tf, p)
		}
	}
	for _, d := range c.docs {
		c.indexDoc(d)
	}
	for _, d := range c.docs {
		c.walkDoc(d)
	}
	if len(tf) > 0 {
		collectTerraformBindings(c, tf)
	}
}

// skipDeployPath: CI, template sources, dependencies and tests hold no deploy document.
func skipDeployPath(p string) bool {
	lx := lexicon.Default()
	for _, seg := range strings.Split(path.Dir(p), "/") {
		if lx.DeployWord("skip_dirs", seg) {
			return true
		}
	}
	return false
}

// mayBindEnv is the cheap test before a parse: the file names a key that lists an environment.
func mayBindEnv(p string, body []byte) bool {
	lx := lexicon.Default()
	isChart := lx.DeployUnitWord("chart_files", path.Base(p))
	for _, k := range lx.DeployEnvForms.EnvKeys {
		if bytes.Contains(body, []byte(k)) {
			return true
		}
	}
	for _, k := range lx.DeployEnvForms.LiteralKeys {
		if bytes.Contains(body, []byte(k)) {
			return true
		}
	}
	return isChart
}

func (c *bindCollector) addDocs(p string, body []byte) {
	dec := yaml.NewDecoder(bytes.NewReader(body))
	lines := strings.Split(string(body), "\n")
	for {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			if err != io.EOF {
				return // a template or a broken file: nothing to read
			}
			return
		}
		root := &n
		if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
			root = root.Content[0]
		}
		if root.Kind != yaml.MappingNode {
			continue
		}
		d := &bindDoc{file: p, dir: path.Dir(p), env: deployEnvOf(p), raw: lines, root: root}
		if k := mapScalar(root, "kind"); k != "" && lexicon.Default().DeployUnitWord("workload_kinds", k) {
			d.kind = k
		}
		d.name = dotted(root, lexicon.Default().DeployUnitKeys.DocName)
		c.docs = append(c.docs, d)
	}
}

// deployEnvOf is the environment a deploy file states: the directory under one of env_dirs, else
// the one word of a file named for a kind of document (values-prod.yaml, compose.override.yml),
// else "base".
func deployEnvOf(p string) string {
	lx := lexicon.Default()
	segs := strings.Split(path.Dir(p), "/")
	for i, s := range segs {
		if lx.DeployWord("env_dirs", s) && i+1 < len(segs) {
			return strings.ToLower(segs[i+1])
		}
	}
	return envWordOfFile(path.Base(p))
}

// envWordOfFile: the file name without its extensions, split at - _ . ; when it holds a word that
// names a kind of document (values, compose, kustomization) and exactly one other word, that word
// is the environment.
func envWordOfFile(base string) string {
	lx := lexicon.Default()
	stem := strings.ToLower(base)
	for _, ext := range []string{".yaml", ".yml", ".json", ".tfvars", ".tf"} {
		stem = strings.TrimSuffix(stem, ext)
	}
	words := strings.FieldsFunc(stem, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	kind, other := 0, []string{}
	for _, w := range words {
		if lx.DeployWord("env_ignore_words", w) {
			kind++
		} else {
			other = append(other, w)
		}
	}
	if kind == 0 || len(other) != 1 {
		return "base"
	}
	if r, ok := lx.DeployEnvForms.EnvWords[other[0]]; ok {
		return r
	}
	return other[0]
}

// ---- YAML helpers -------------------------------------------------------------------------

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// pairs lists the key/value nodes of a mapping, the keys of a merge (<<: *anchor) included
// unless the mapping states them itself.
func pairs(m *yaml.Node) [][2]*yaml.Node {
	m = deref(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	var out [][2]*yaml.Node
	own := map[string]bool{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != "<<" {
			own[m.Content[i].Value] = true
		}
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Value == "<<" {
			var srcs []*yaml.Node
			if dv := deref(v); dv != nil && dv.Kind == yaml.SequenceNode {
				srcs = dv.Content
			} else {
				srcs = []*yaml.Node{v}
			}
			for _, s := range srcs {
				for _, p := range pairs(s) {
					if !own[p[0].Value] {
						out = append(out, p)
					}
				}
			}
			continue
		}
		out = append(out, [2]*yaml.Node{k, v})
	}
	return out
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	for _, p := range pairs(m) {
		if p[0].Value == key {
			return deref(p[1])
		}
	}
	return nil
}

func mapScalar(m *yaml.Node, key string) string {
	if n := mapGet(m, key); n != nil && n.Kind == yaml.ScalarNode {
		return n.Value
	}
	return ""
}

// dotted reads a.b.c from nested mappings and returns the scalar there.
func dotted(m *yaml.Node, key string) string {
	n, _ := dottedNode(m, key)
	if n != nil && n.Kind == yaml.ScalarNode {
		return n.Value
	}
	return ""
}

func dottedNode(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	var cur, parent *yaml.Node = deref(m), nil
	for _, part := range strings.Split(key, ".") {
		if cur == nil || cur.Kind != yaml.MappingNode {
			return nil, nil
		}
		parent = cur
		cur = mapGet(cur, part)
	}
	return cur, parent
}

// ---- unit identity ------------------------------------------------------------------------

// imageUnit is the name an image reference gives its unit: no registry, no tag, no digest, and
// nothing a template still has to fill in.
func imageUnit(img string) string {
	img = strings.TrimSpace(strings.Trim(strings.TrimSpace(img), `"'`))
	// the last slash outside a ${...} or {{...}} piece ends the registry path
	depth, last := 0, -1
	for i := 0; i < len(img); i++ {
		switch img[i] {
		case '{':
			depth++
		case '}':
			depth--
		case '/':
			if depth == 0 {
				last = i
			}
		}
	}
	img = img[last+1:]
	depth = 0
	for i := 0; i < len(img); i++ {
		switch img[i] {
		case '{':
			depth++
		case '}':
			depth--
		case ':', '@':
			if depth == 0 {
				img = img[:i]
			}
		}
		if len(img) <= i+1 && i >= len(img) {
			break
		}
	}
	if img == "" || strings.ContainsAny(img, "{$} ") {
		return ""
	}
	return strings.ToLower(img)
}

// unitOf names the unit a mapping that holds an environment belongs to, and the node that says so.
type unitRef struct {
	name string
	node *yaml.Node
}

func (c *bindCollector) unitOf(d *bindDoc, m *yaml.Node, key string) unitRef {
	lx := lexicon.Default()
	for _, k := range lx.DeployUnitKeys.Image {
		if n, _ := dottedNode(m, k); n != nil && n.Kind == yaml.ScalarNode {
			if u := imageUnit(n.Value); u != "" {
				return unitRef{u, n}
			}
		}
	}
	if u := c.idx.imageOfKey[d.dir+"\x00"+key]; u != "" && key != "" {
		return unitRef{u, nil}
	}
	if u := c.imageOnly(m, d.dir, true); u != "" {
		return unitRef{u, nil}
	}
	if d.kind != "" && d.name != "" {
		if u := c.idx.workload[d.name]; u != "" {
			return unitRef{u, c.docNameNode(d)}
		}
	}
	for _, k := range lx.DeployUnitKeys.Names {
		if n, _ := dottedNode(m, k); n != nil && n.Kind == yaml.ScalarNode && !strings.ContainsAny(n.Value, "{$}") && n.Value != "" {
			return unitRef{strings.ToLower(n.Value), n}
		}
	}
	if key != "" {
		if u := c.idx.imageOfDir[key]; u != "" {
			return unitRef{u, nil}
		}
		return unitRef{strings.ToLower(key), nil}
	}
	if d.name != "" {
		return unitRef{strings.ToLower(d.name), c.docNameNode(d)}
	}
	if n := c.idx.chart[d.dir]; n != "" {
		return unitRef{strings.ToLower(n), nil}
	}
	return unitRef{}
}

func (c *bindCollector) docNameNode(d *bindDoc) *yaml.Node {
	n, _ := dottedNode(d.root, lexicon.Default().DeployUnitKeys.DocName)
	return n
}

// ---- first pass ---------------------------------------------------------------------------

func (c *bindCollector) indexDoc(d *bindDoc) {
	lx := lexicon.Default()
	if lx.DeployUnitWord("chart_files", path.Base(d.file)) {
		if n := mapScalar(d.root, "name"); n != "" {
			c.idx.chart[d.dir] = n
		}
	}
	// a values file: its root mapping names the unit its directory holds
	if u := c.rootUnit(d); u != "" && path.Dir(d.dir) != "" {
		base := path.Base(d.dir)
		if _, dup := c.idx.imageOfDir[base]; !dup {
			c.idx.imageOfDir[base] = u
		}
	}
	var walk func(n *yaml.Node, key string)
	walk = func(n *yaml.Node, key string) {
		n = deref(n)
		if n == nil {
			return
		}
		switch n.Kind {
		case yaml.MappingNode:
			if u := c.imageOnly(n, d.dir, false); u != "" {
				if key != "" {
					if _, dup := c.idx.imageOfKey[d.dir+"\x00"+key]; !dup {
						c.idx.imageOfKey[d.dir+"\x00"+key] = u
					}
				}
				if d.kind != "" && d.name != "" {
					if _, dup := c.idx.workload[d.name]; !dup {
						c.idx.workload[d.name] = u
					}
				}
				for _, p := range pairs(n) {
					if lx.DeployWord("env_file_keys", p[0].Value) {
						continue
					}
				}
				c.indexConfigRefs(n, u)
			}
			for _, p := range pairs(n) {
				walk(p[1], p[0].Value)
			}
		case yaml.SequenceNode:
			for _, e := range n.Content {
				walk(e, key)
			}
		}
	}
	walk(d.root, "")
}

// imageOnly is the unit the mapping's own image names.
func (c *bindCollector) imageOnly(m *yaml.Node, dir string, withBuild bool) string {
	for _, k := range lexicon.Default().DeployUnitKeys.Image {
		if n, _ := dottedNode(m, k); n != nil && n.Kind == yaml.ScalarNode {
			if u := imageUnit(n.Value); u != "" {
				return u
			}
		}
	}
	if !withBuild {
		return ""
	}
	// no image: the unit is built from a directory, and goes by that directory's name
	for _, k := range lexicon.Default().DeployUnitKeys.Build {
		n, _ := dottedNode(m, k)
		if n == nil {
			continue
		}
		ctx := ""
		switch n.Kind {
		case yaml.ScalarNode:
			ctx = n.Value
		case yaml.MappingNode:
			ctx = mapScalar(n, "context")
		}
		if ctx == "" || strings.ContainsAny(ctx, "{$}") || strings.Contains(ctx, "://") {
			continue
		}
		name := path.Base(path.Clean(path.Join(dir, ctx)))
		if name == "." || name == "/" {
			name = filepath.Base(c.root)
		}
		return strings.ToLower(name)
	}
	return ""
}

// rootUnit is the unit the root mapping of a document names for itself: an image, else a name.
func (c *bindCollector) rootUnit(d *bindDoc) string {
	if d.kind != "" {
		return ""
	}
	if u := c.imageOnly(d.root, d.dir, false); u != "" {
		return u
	}
	for _, k := range lexicon.Default().DeployUnitKeys.Names {
		if v := dotted(d.root, k); v != "" && !strings.ContainsAny(v, "{$}") && strings.Contains(k, ".") {
			return strings.ToLower(v)
		}
	}
	return ""
}

// indexConfigRefs: a container that takes its environment from a config map by name (envFrom,
// valueFrom) is the unit that config map's generated literals belong to.
func (c *bindCollector) indexConfigRefs(container *yaml.Node, unit string) {
	lx := lexicon.Default()
	var walk func(n *yaml.Node, depth int)
	walk = func(n *yaml.Node, depth int) {
		n = deref(n)
		if n == nil || depth > 6 {
			return
		}
		switch n.Kind {
		case yaml.MappingNode:
			for _, p := range pairs(n) {
				if lx.DeployWord("config_refs", p[0].Value) {
					if name := mapScalar(p[1], "name"); name != "" {
						if _, dup := c.idx.configMap[name]; !dup {
							c.idx.configMap[name] = unit
						}
					}
					continue
				}
				walk(p[1], depth+1)
			}
		case yaml.SequenceNode:
			for _, e := range n.Content {
				walk(e, depth+1)
			}
		}
	}
	walk(container, 0)
}

// ---- second pass --------------------------------------------------------------------------

type envEntry struct {
	name, value string
	node        *yaml.Node
	file        string // set when the entry comes from an env file
	line        int
	text        string
}

func (c *bindCollector) walkDoc(d *bindDoc) {
	lx := lexicon.Default()
	var walk func(n *yaml.Node, key string, top bool)
	walk = func(n *yaml.Node, key string, top bool) {
		n = deref(n)
		if n == nil {
			return
		}
		switch n.Kind {
		case yaml.MappingNode:
			for _, p := range pairs(n) {
				k := p[0].Value
				if top && lx.TemplateKey(k) {
					continue
				}
				switch {
				case lx.DeployWord("env_keys", k):
					c.emit(d, n, key, c.entriesOf(p[1]))
				case lx.DeployWord("literal_keys", k):
					c.emit(d, n, c.generatorKey(n), c.entriesOf(p[1]))
				case lx.DeployWord("env_file_keys", k):
					c.emit(d, n, c.generatorKey(n, key), c.envFileEntries(d, p[1]))
				}
				walk(p[1], k, false)
			}
		case yaml.SequenceNode:
			for _, e := range n.Content {
				walk(e, key, false)
			}
		}
	}
	walk(d.root, "", true)
}

// generatorKey: a generated config map (a mapping with a name and literals or env files) stands
// for the unit that takes it; its name is the key the unit is looked up by.
func (c *bindCollector) generatorKey(n *yaml.Node, fallback ...string) string {
	if name := mapScalar(n, "name"); name != "" {
		return "\x00cm:" + name
	}
	if len(fallback) > 0 {
		return fallback[0]
	}
	return ""
}

// entriesOf reads an environment: [{name, value}], ["NAME=value"], {NAME: value}.
func (c *bindCollector) entriesOf(v *yaml.Node) []envEntry {
	lx := lexicon.Default()
	v = deref(v)
	if v == nil {
		return nil
	}
	var out []envEntry
	switch v.Kind {
	case yaml.SequenceNode:
		for _, e := range v.Content {
			e = deref(e)
			switch e.Kind {
			case yaml.ScalarNode:
				if i := strings.IndexByte(e.Value, '='); i > 0 {
					out = append(out, envEntry{name: strings.TrimSpace(e.Value[:i]), value: e.Value[i+1:], node: e})
				}
			case yaml.MappingNode:
				var name, val string
				var vn *yaml.Node
				for _, p := range pairs(e) {
					pv := deref(p[1])
					if pv == nil || pv.Kind != yaml.ScalarNode {
						continue
					}
					switch {
					case lx.DeployWord("entry_name_keys", p[0].Value):
						name = pv.Value
					case lx.DeployWord("entry_value_keys", p[0].Value):
						val, vn = pv.Value, pv
					}
				}
				if name != "" && vn != nil {
					out = append(out, envEntry{name: name, value: val, node: vn})
				}
			}
		}
	case yaml.MappingNode:
		for _, p := range pairs(v) {
			pv := deref(p[1])
			if pv != nil && pv.Kind == yaml.ScalarNode {
				out = append(out, envEntry{name: p[0].Value, value: pv.Value, node: pv})
			}
		}
	}
	return out
}

// envFileEntries reads the dotenv files an owner names (a path or a list of paths, relative to
// the document).
func (c *bindCollector) envFileEntries(d *bindDoc, v *yaml.Node) []envEntry {
	v = deref(v)
	var names []string
	switch {
	case v == nil:
	case v.Kind == yaml.ScalarNode:
		names = append(names, v.Value)
	case v.Kind == yaml.SequenceNode:
		for _, e := range v.Content {
			e = deref(e)
			if e.Kind == yaml.ScalarNode {
				names = append(names, e.Value)
			} else if e.Kind == yaml.MappingNode {
				if p := mapScalar(e, "path"); p != "" {
					names = append(names, p)
				}
			}
		}
	}
	var out []envEntry
	for _, n := range names {
		rel := path.Clean(path.Join(d.dir, n))
		body, ok := readSmall(c.root, rel)
		if !ok {
			continue
		}
		lines := strings.Split(string(body), "\n")
		for i, l := range lines {
			t := strings.TrimSpace(strings.TrimSuffix(l, "\r"))
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			t = strings.TrimPrefix(t, "export ")
			j := strings.IndexByte(t, '=')
			if j <= 0 {
				continue
			}
			out = append(out, envEntry{name: strings.TrimSpace(t[:j]), value: t[j+1:], file: rel, line: i + 1, text: t})
		}
	}
	return out
}

// varsOf is the interpolation table of a directory: its .env file.
func (c *bindCollector) varsOf(dir string) map[string]string {
	if m, ok := c.dotenv[dir]; ok {
		return m
	}
	m := map[string]string{}
	var body []byte
	for _, n := range dotenvNames {
		p := path.Join(dir, n)
		if !c.tracked[p] {
			continue
		}
		if b, ok := readSmall(c.root, p); ok {
			body = b
			break
		}
	}
	if p := path.Join(dir, ".env"); !c.tracked[p] {
		if _, ok := readSmall(c.root, p); ok {
			c.t.NoteSkip(p, graph.CodeBindUntrackedEnv, "an untracked .env differs per machine: its values are not read")
		}
	}
	if body != nil {
		for _, l := range strings.Split(string(body), "\n") {
			t := strings.TrimSpace(strings.TrimSuffix(l, "\r"))
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			t = strings.TrimPrefix(t, "export ")
			if i := strings.IndexByte(t, '='); i > 0 {
				m[strings.TrimSpace(t[:i])] = strings.Trim(strings.TrimSpace(t[i+1:]), `"'`)
			}
		}
	}
	c.dotenv[dir] = m
	return m
}

// emit records the address entries of an environment owned by mapping m (standing under key).
func (c *bindCollector) emit(d *bindDoc, m *yaml.Node, key string, entries []envEntry) {
	if len(entries) == 0 {
		return
	}
	var unit unitRef
	if strings.HasPrefix(key, "\x00cm:") {
		name := strings.TrimPrefix(key, "\x00cm:")
		unit = unitRef{name: strings.ToLower(name), node: nil}
		if u := c.idx.configMap[name]; u != "" {
			unit.name = u
		}
	} else {
		unit = c.unitOf(d, m, key)
	}
	if unit.name == "" {
		return
	}
	vars := c.varsOf(d.dir)
	for _, e := range entries {
		resolved := interpolate(e.value, vars)
		// every value a deployment gives a variable, address or not: a path the code reads from a key is set here too
		dsite := graph.PrefixSite{File: d.file}
		if e.file != "" {
			dsite = graph.PrefixSite{File: e.file, Line: e.line, Text: e.text}
		} else if e.node != nil {
			dsite = siteOfNode(d, e.node)
		}
		c.t.AddDeployEnv(graph.DeployEnvValue{Unit: unit.name, Var: e.name, Value: strings.TrimSpace(resolved), Site: dsite})
		target, ok := bindingTarget(e.name, resolved)
		if !ok {
			continue
		}
		site := graph.PrefixSite{File: d.file, Line: 0}
		if e.file != "" {
			site = graph.PrefixSite{File: e.file, Line: e.line, Text: e.text}
		} else if e.node != nil {
			site = siteOfNode(d, e.node)
		}
		usite := graph.PrefixSite{File: d.file}
		if unit.node != nil {
			usite = siteOfNode(d, unit.node)
		} else {
			usite = c.unitLine(d, unit.name)
		}
		target = c.targetUnit(d.dir, target)
		c.add(graph.EnvBinding{Unit: unit.name, UnitSite: usite, Var: e.name, Value: strings.TrimSpace(e.value), Resolved: resolved,
			Site: site, Env: d.env, Target: target})
	}
}

// targetUnit: a host inside a compose network or a cluster is the key of a service of the same
// document set; the unit that service runs is what the address names.
func (c *bindCollector) targetUnit(dir, target string) string {
	if u := c.idx.imageOfKey[dir+"\x00"+target]; u != "" {
		return u
	}
	return target
}

// unitLine is the first line of the document that holds the unit's name, for evidence.
func (c *bindCollector) unitLine(d *bindDoc, unit string) graph.PrefixSite {
	for i, l := range d.raw {
		if strings.Contains(strings.ToLower(l), unit) && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			return graph.PrefixSite{File: d.file, Line: i + 1, Text: strings.TrimSpace(strings.TrimSuffix(l, "\r"))}
		}
	}
	return graph.PrefixSite{File: d.file}
}

func siteOfNode(d *bindDoc, n *yaml.Node) graph.PrefixSite {
	line := n.Line
	if line <= 0 || line > len(d.raw) {
		return graph.PrefixSite{File: d.file}
	}
	text := strings.TrimSpace(strings.TrimSuffix(d.raw[line-1], "\r"))
	if len(text) > 300 {
		text = strings.TrimSpace(text[:300])
	}
	return graph.PrefixSite{File: d.file, Line: line, Text: text}
}

func (c *bindCollector) add(b graph.EnvBinding) {
	k := b.Unit + "\x00" + b.Var + "\x00" + b.Env + "\x00" + b.Site.File + "\x00" + itoaR(b.Site.Line)
	if c.seen[k] || b.Site.Line <= 0 {
		return
	}
	c.seen[k] = true
	c.t.AddBinding(b)
}
