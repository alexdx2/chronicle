package scan

import (
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Units (address contract, role "unit"; spec W13b U1). A deployment document declares units: a
// compose service, a workload of a cluster. Each unit is written with every name it is reachable
// by (its key, the container's name, its host name, the aliases it has on a network, the service
// objects whose selector matches the workload's labels, the hosts an ingress routes to such a
// service), its image, build context and container ports, whether or not it binds an address.
// What the document does not say is not written. The words (which key lists units, which key
// names a port) are the lexicon's deploy_unit_keys rows.

// unitDecl is a unit while the documents are still being read.
type unitDecl struct {
	unit   graph.DeployUnit
	labels map[string]string // the labels of a workload, for the service objects that select it
	key    string            // the file + line that declare it
}

// unitFacts are the things documents say about a service object or an ingress, joined to the
// workloads when every document has been read.
type serviceObject struct {
	name     string
	selector map[string]string
}

type ingressRoute struct {
	host    string
	service string
}

func (c *bindCollector) declareUnits() {
	lx := lexicon.Default()
	var decls []*unitDecl
	var services []serviceObject
	var ingresses []ingressRoute
	for _, d := range c.docs {
		kind := mapScalar(d.root, "kind")
		switch {
		case d.kind != "":
			if u := c.declareWorkload(d); u != nil {
				decls = append(decls, u)
			}
		case kind != "" && lx.DeployUnitWord("service_kinds", kind):
			if s, ok := c.serviceObjectOf(d); ok {
				services = append(services, s)
			}
		case kind != "" && lx.DeployUnitWord("ingress_kinds", kind):
			ingresses = append(ingresses, c.ingressRoutesOf(d)...)
		default:
			decls = append(decls, c.declareCollection(d)...)
		}
	}
	declared := map[string]bool{}
	for _, u := range decls {
		declared[u.unit.Name] = true
	}
	for _, u := range c.fromBindings() {
		if !declared[u.unit.Name] {
			decls = append(decls, u)
		}
	}
	// service objects select workloads by labels; an ingress routes a host to a service object
	svcOfName := map[string]serviceObject{}
	for _, s := range services {
		svcOfName[s.name] = s
	}
	for _, u := range decls {
		for _, s := range services {
			if len(s.selector) == 0 || len(u.labels) == 0 {
				continue
			}
			match := true
			for k, v := range s.selector {
				if u.labels[k] != v {
					match = false
					break
				}
			}
			if match {
				u.unit.Names = append(u.unit.Names, graph.UnitName{Name: s.name, Kind: "service"})
				for _, in := range ingresses {
					if in.service == s.name && in.host != "" {
						u.unit.Names = append(u.unit.Names, graph.UnitName{Name: in.host, Kind: "ingress_host"})
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, u := range decls {
		u.unit.Names = normaliseNames(u.unit.Names)
		u.unit.Ports = uniqSortedStrings(u.unit.Ports)
		k := u.unit.Name + "\x00" + u.unit.Site.File + "\x00" + itoaR(u.unit.Site.Line)
		if seen[k] {
			continue
		}
		seen[k] = true
		c.t.AddUnit(u.unit)
	}
}

func normaliseNames(in []graph.UnitName) []graph.UnitName {
	seen := map[graph.UnitName]bool{}
	var out []graph.UnitName
	for _, n := range in {
		n.Name = strings.ToLower(strings.TrimSpace(n.Name))
		if n.Name == "" || strings.ContainsAny(n.Name, "{$} ") || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

func uniqSortedStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// declareCollection reads a compose-style document: a key of the collections row lists units.
func (c *bindCollector) declareCollection(d *bindDoc) []*unitDecl {
	lx := lexicon.Default()
	var out []*unitDecl
	for _, p := range pairs(d.root) {
		if !lx.DeployUnitWord("collections", p[0].Value) {
			continue
		}
		coll := deref(p[1])
		if coll == nil || coll.Kind != yaml.MappingNode {
			continue
		}
		// a mapping under such a key lists units only when one of its entries runs something: states an
		// image or a build (any other document that has a `services` key is no deployment)
		runs := false
		for _, e := range pairs(coll) {
			if m := deref(e[1]); m != nil && m.Kind == yaml.MappingNode && runsSomething(m) {
				runs = true
			}
		}
		if !runs {
			continue
		}
		for _, e := range pairs(coll) {
			key, m := e[0], deref(e[1])
			if m == nil || m.Kind != yaml.MappingNode || lx.TemplateKey(key.Value) {
				continue
			}
			ref := c.unitOf(d, m, key.Value)
			if ref.name == "" {
				continue
			}
			u := &unitDecl{unit: graph.DeployUnit{Name: ref.name, Site: siteOfNode(d, key)}}
			u.unit.Names = append(u.unit.Names, graph.UnitName{Name: key.Value, Kind: "unit"})
			c.unitFields(d, m, u, nil)
			out = append(out, u)
		}
	}
	return out
}

// unitFields reads what a mapping states about the unit it describes: names, image, build, ports.
// containers, when not nil, are the container mappings of a workload (their names are container names).
func (c *bindCollector) unitFields(d *bindDoc, m *yaml.Node, u *unitDecl, containers []*yaml.Node) {
	lx := lexicon.Default()
	for _, k := range lx.DeployUnitKeys.ContainerName {
		if v := mapScalar(m, k); v != "" {
			u.unit.Names = append(u.unit.Names, graph.UnitName{Name: v, Kind: "container"})
		}
	}
	for _, k := range lx.DeployUnitKeys.Hostname {
		if v := mapScalar(m, k); v != "" {
			u.unit.Names = append(u.unit.Names, graph.UnitName{Name: v, Kind: "hostname"})
		}
	}
	for _, p := range pairs(m) {
		if lx.DeployUnitWord("network_keys", p[0].Value) {
			nets := deref(p[1])
			if nets == nil || nets.Kind != yaml.MappingNode {
				continue
			}
			for _, np := range pairs(nets) {
				for _, ak := range lx.DeployUnitKeys.AliasKeys {
					al := mapGet(np[1], ak)
					if al == nil || al.Kind != yaml.SequenceNode {
						continue
					}
					for _, a := range al.Content {
						if a = deref(a); a != nil && a.Kind == yaml.ScalarNode {
							u.unit.Names = append(u.unit.Names, graph.UnitName{Name: a.Value, Kind: "network_alias"})
						}
					}
				}
			}
		}
	}
	for _, k := range lx.DeployUnitKeys.Image {
		if n, _ := dottedNode(m, k); n != nil && n.Kind == yaml.ScalarNode {
			if ref := imageRef(n.Value); ref != "" {
				u.unit.Image = ref
				break
			}
		}
	}
	for _, k := range lx.DeployUnitKeys.Build {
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
		if ctx != "" && !strings.ContainsAny(ctx, "{$}") {
			u.unit.Build = ctx
			break
		}
	}
	for _, cm := range append([]*yaml.Node{m}, containers...) {
		u.unit.Ports = append(u.unit.Ports, c.portsOf(cm)...)
	}
}

// portsOf lists the container ports a mapping states under the port rows of the lexicon.
func (c *bindCollector) portsOf(m *yaml.Node) []string {
	lx := lexicon.Default()
	var out []string
	for _, p := range pairs(m) {
		if !lx.DeployUnitWord("port_keys", p[0].Value) {
			continue
		}
		list := deref(p[1])
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for _, e := range list.Content {
			e = deref(e)
			if e == nil {
				continue
			}
			switch e.Kind {
			case yaml.ScalarNode:
				if v := containerPortOf(e.Value); v != "" {
					out = append(out, v)
				}
			case yaml.MappingNode:
				for _, ep := range pairs(e) {
					if inList(lx.DeployUnitKeys.PortValueKeys, ep[0].Value) {
						if pv := deref(ep[1]); pv != nil && pv.Kind == yaml.ScalarNode {
							if v := containerPortOf(pv.Value); v != "" {
								out = append(out, v)
							}
						}
					}
				}
			}
		}
	}
	// a container of a workload states its port in a list of mappings under a port key of its own
	return out
}

// containerPortOf is the container side of a port mapping ("127.0.0.1:8080:80/tcp" -> "80").
func containerPortOf(v string) string {
	v = strings.TrimSpace(strings.Trim(v, `"'`))
	if i := strings.IndexByte(v, '/'); i >= 0 {
		v = v[:i]
	}
	if i := strings.LastIndexByte(v, ':'); i >= 0 {
		v = v[i+1:]
	}
	if v == "" || strings.ContainsAny(v, "{$}-") {
		return ""
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return v
}

// imageRef is the image as written without its tag and digest (registry and path stay). "" when
// a template piece is left in it.
func imageRef(img string) string {
	img = strings.TrimSpace(strings.Trim(strings.TrimSpace(img), `"'`))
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
	depth = 0
	cut := len(img)
	for i := last + 1; i < len(img); i++ {
		switch img[i] {
		case '{':
			depth++
		case '}':
			depth--
		case '@', ':':
			if depth == 0 && i < cut {
				cut = i
			}
		}
	}
	img = img[:cut]
	if img == "" || strings.ContainsAny(img, "{$} ") {
		return ""
	}
	return img
}

// declareWorkload reads a workload document: the unit its first container's image names, the
// names of its containers, its labels and ports.
func (c *bindCollector) declareWorkload(d *bindDoc) *unitDecl {
	lx := lexicon.Default()
	name := c.idx.workload[d.name]
	if name == "" {
		name = strings.ToLower(d.name)
	}
	n := c.docNameNode(d)
	if name == "" || n == nil {
		return nil
	}
	u := &unitDecl{unit: graph.DeployUnit{Name: name, Site: siteOfNode(d, n)}}
	if d.name != "" {
		u.unit.Names = append(u.unit.Names, graph.UnitName{Name: d.name, Kind: "unit"})
	}
	// containers: every mapping that sits in a list under a containers row
	var containers []*yaml.Node
	var walk func(x *yaml.Node, depth int)
	walk = func(x *yaml.Node, depth int) {
		x = deref(x)
		if x == nil || depth > 8 {
			return
		}
		switch x.Kind {
		case yaml.MappingNode:
			for _, p := range pairs(x) {
				if lx.DeployUnitWord("containers", p[0].Value) {
					if l := deref(p[1]); l != nil && l.Kind == yaml.SequenceNode {
						for _, e := range l.Content {
							if e = deref(e); e != nil && e.Kind == yaml.MappingNode {
								containers = append(containers, e)
							}
						}
					}
					continue
				}
				walk(p[1], depth+1)
			}
		case yaml.SequenceNode:
			for _, e := range x.Content {
				walk(e, depth+1)
			}
		}
	}
	walk(d.root, 0)
	for _, cm := range containers {
		if v := mapScalar(cm, "name"); v != "" {
			u.unit.Names = append(u.unit.Names, graph.UnitName{Name: v, Kind: "container"})
		}
	}
	c.unitFields(d, d.root, u, containers)
	if u.unit.Image == "" {
		for _, cm := range containers {
			for _, k := range lx.DeployUnitKeys.Image {
				if v := mapScalar(cm, k); v != "" {
					if ref := imageRef(v); ref != "" {
						u.unit.Image = ref
					}
				}
				if u.unit.Image != "" {
					break
				}
			}
			if u.unit.Image != "" {
				break
			}
		}
	}
	// the labels a service object selects by
	u.labels = map[string]string{}
	for _, lk := range lx.DeployUnitKeys.LabelKeys {
		if ln, _ := dottedNode(d.root, lk); ln != nil && ln.Kind == yaml.MappingNode {
			for _, p := range pairs(ln) {
				if v := deref(p[1]); v != nil && v.Kind == yaml.ScalarNode {
					u.labels[p[0].Value] = v.Value
				}
			}
			break
		}
	}
	return u
}

// serviceObjectOf reads a service object: its name and the labels it selects.
func (c *bindCollector) serviceObjectOf(d *bindDoc) (serviceObject, bool) {
	lx := lexicon.Default()
	if d.name == "" {
		d.name = dotted(d.root, lx.DeployUnitKeys.DocName)
	}
	s := serviceObject{name: d.name, selector: map[string]string{}}
	if s.name == "" {
		return s, false
	}
	for _, sk := range lx.DeployUnitKeys.SelectorKeys {
		sel, _ := dottedNode(d.root, sk)
		if sel == nil || sel.Kind != yaml.MappingNode {
			continue
		}
		for _, p := range pairs(sel) {
			if v := deref(p[1]); v != nil && v.Kind == yaml.ScalarNode {
				s.selector[p[0].Value] = v.Value
			}
		}
		break
	}
	return s, len(s.selector) > 0
}

// ingressRoutesOf reads the hosts an ingress routes and the service objects they go to: a mapping
// with a host key holds, below it, the mappings that name a backend service.
func (c *bindCollector) ingressRoutesOf(d *bindDoc) []ingressRoute {
	lx := lexicon.Default()
	var out []ingressRoute
	var backends func(n *yaml.Node, host string, depth int)
	backends = func(n *yaml.Node, host string, depth int) {
		n = deref(n)
		if n == nil || depth > 10 {
			return
		}
		switch n.Kind {
		case yaml.MappingNode:
			for _, bk := range lx.DeployUnitKeys.BackendKeys {
				if v := dotted(n, bk); v != "" {
					out = append(out, ingressRoute{host: host, service: v})
				}
			}
			for _, p := range pairs(n) {
				backends(p[1], host, depth+1)
			}
		case yaml.SequenceNode:
			for _, e := range n.Content {
				backends(e, host, depth+1)
			}
		}
	}
	var find func(n *yaml.Node, depth int)
	find = func(n *yaml.Node, depth int) {
		n = deref(n)
		if n == nil || depth > 10 {
			return
		}
		switch n.Kind {
		case yaml.MappingNode:
			host := ""
			for _, hk := range lx.DeployUnitKeys.HostKeys {
				if v := mapScalar(n, hk); v != "" {
					host = v
				}
			}
			if host != "" {
				for _, p := range pairs(n) {
					backends(p[1], host, depth+1)
				}
				return
			}
			for _, p := range pairs(n) {
				find(p[1], depth+1)
			}
		case yaml.SequenceNode:
			for _, e := range n.Content {
				find(e, depth+1)
			}
		}
	}
	find(d.root, 0)
	return out
}

// fromBindings gives a unit that only a binding named (a Helm values file, an ECS task definition,
// a Terraform stack) its own record: its key is its name and its site is where the document
// names it.
func (c *bindCollector) fromBindings() []*unitDecl {
	var out []*unitDecl
	seen := map[string]bool{}
	for _, b := range c.t.Bindings {
		if b.NoUnit || b.UnitSite.Line <= 0 {
			continue
		}
		k := b.Unit + "\x00" + b.UnitSite.File + "\x00" + itoaR(b.UnitSite.Line)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, &unitDecl{unit: graph.DeployUnit{Name: b.Unit, Site: b.UnitSite, Names: []graph.UnitName{{Name: b.Unit, Kind: "unit"}}}})
	}
	return out
}

func inList(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
