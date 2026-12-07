package scan

import (
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
)

// Deterministic gateway routes, mirroring what the config pass does for Spring
// Cloud Gateway: a Kong declarative config (services / routes / paths) and an
// nginx `location` + `proxy_pass` are the repository's own routing table. Each
// path is an endpoint of any method that the gateway serves, and the route's
// upstream is a call (graph.GatewayRoute, turned into facts by
// injectGatewayRoutes).

// scanGatewayFile reads one file as a Kong or nginx routing table and reports
// whether it found routes.
func (c *routeCtx) scanGatewayFile(f routeScanFile) bool {
	switch strings.ToLower(path.Ext(f.path)) {
	case ".yml", ".yaml":
		if strings.Contains(f.src, "_format_version") || strings.HasPrefix(strings.ToLower(path.Base(f.path)), "kong") {
			return c.scanKong(f)
		}
		found := false
		if strings.Contains(f.src, "static_resources") || strings.Contains(f.src, "route_config") {
			found = c.scanEnvoy(f) || found
		}
		if strings.Contains(f.src, "traefik.") {
			found = c.scanTraefikLabels(f) || found
		}
		if strings.Contains(f.src, "routers") && strings.Contains(f.src, "rule") {
			found = c.scanTraefikFile(f) || found
		}
		return found
	case ".conf", ".template":
		if strings.Contains(f.src, "upstream") {
			c.collectNginxUpstreams(f)
		}
		if strings.Contains(f.src, "location") && strings.Contains(f.src, "proxy_pass") {
			return c.scanNginx(f)
		}
	}
	return false
}

func (c *routeCtx) scanKong(f routeScanFile) bool {
	dec := yaml.NewDecoder(strings.NewReader(f.raw))
	found := false
	for d := 0; d < 4; d++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if len(doc.Content) == 0 {
			continue
		}
		found = c.kongDoc(f, doc.Content[0]) || found
	}
	return found
}

func yamlScalar(pairs [][2]*yaml.Node, key string) (string, int) {
	for _, kv := range pairs {
		if kv[0].Value == key && kv[1] != nil && kv[1].Kind == yaml.ScalarNode {
			return kv[1].Value, kv[1].Line
		}
	}
	return "", 0
}

func yamlSeq(pairs [][2]*yaml.Node, key string) []*yaml.Node {
	for _, kv := range pairs {
		if kv[0].Value == key && kv[1] != nil && kv[1].Kind == yaml.SequenceNode {
			return kv[1].Content
		}
	}
	return nil
}

// kongDoc reads the services of one document, each with its routes (nested or
// top-level with `service: <name>`).
func (c *routeCtx) kongDoc(f routeScanFile, root *yaml.Node) bool {
	top := gwPairs(root)
	type svc struct {
		uri  string
		line int
	}
	services := map[string]svc{}
	found := false
	emit := func(id string, s svc, route *yaml.Node) {
		var paths []graph.GatewayPath
		for _, p := range yamlSeq(gwPairs(route), "paths") {
			if p.Kind != yaml.ScalarNode || strings.HasPrefix(p.Value, "~") || p.Value == "/" || p.Value == "" {
				continue
			}
			paths = append(paths, graph.GatewayPath{Pattern: p.Value, Line: p.Line})
		}
		if len(paths) == 0 || s.uri == "" {
			return
		}
		c.t.Routes = append(c.t.Routes, graph.GatewayRoute{File: f.path, ID: id, URI: s.uri, URILine: s.line, Paths: paths})
		found = true
	}
	for _, sn := range yamlSeq(top, "services") {
		pairs := gwPairs(sn)
		name, _ := yamlScalar(pairs, "name")
		uri, line := yamlScalar(pairs, "url")
		if uri == "" {
			host, hl := yamlScalar(pairs, "host")
			if host == "" {
				continue
			}
			proto, _ := yamlScalar(pairs, "protocol")
			if proto == "" {
				proto = "http"
			}
			port, _ := yamlScalar(pairs, "port")
			uri, line = proto+"://"+host, hl
			if port != "" {
				uri += ":" + port
			}
		}
		if !strings.Contains(uri, "://") {
			uri = "http://" + uri
		}
		s := svc{uri: uri, line: line}
		services[name] = s
		for _, rn := range yamlSeq(pairs, "routes") {
			id, _ := yamlScalar(gwPairs(rn), "name")
			emit("kong route "+id, s, rn)
		}
	}
	for _, rn := range yamlSeq(top, "routes") {
		pairs := gwPairs(rn)
		name, _ := yamlScalar(pairs, "name")
		ref, _ := yamlScalar(pairs, "service")
		if ref == "" {
			for _, kv := range pairs {
				if kv[0].Value == "service" && kv[1] != nil && kv[1].Kind == yaml.MappingNode {
					ref, _ = yamlScalar(gwPairs(kv[1]), "name")
				}
			}
		}
		if s, ok := services[ref]; ok {
			emit("kong route "+name, s, rn)
		}
	}
	return found
}

var (
	nginxComment   = regexp.MustCompile(`(?m)#.*$`)
	nginxUpstream  = regexp.MustCompile(`\bupstream\s+([\w.\-]+)\s*\{`)
	nginxServer    = regexp.MustCompile(`\bserver\s+([\w.\-]+(?::\d+)?)\s*[;\s]`)
	nginxLocation  = regexp.MustCompile(`\blocation\s+(=|~\*?|\^~)?\s*(\S+)\s*\{`)
	nginxProxy     = regexp.MustCompile(`\bproxy_pass\s+([^;\s]+)\s*;`)
	nginxReturn    = regexp.MustCompile(`\breturn\s+\d{3}\b`)
	nginxProxyHost = regexp.MustCompile(`^https?://([\w.\-]+)(?::\d+)?`)
)

type nginxUp struct {
	server string
	off    int
}

// resolveNginxUpstreams gives a proxy_pass that names an upstream block of
// another file the block's server: the call stays on the proxy_pass line.
func (c *routeCtx) resolveNginxUpstreams() {
	for i, r := range c.t.Routes {
		if !strings.HasPrefix(r.ID, "nginx location") || r.URI == "" {
			continue
		}
		m := regexp.MustCompile(`^(https?)://([\w.\-]+)$`).FindStringSubmatch(r.URI)
		if m == nil {
			continue
		}
		if server, ok := c.nginxUps[m[2]]; ok {
			c.t.Routes[i].URI = m[1] + "://" + server
			if c.t.Routes[i].URIText == "" {
				c.t.Routes[i].URIText = r.URI
			}
		}
	}
}

func (c *routeCtx) scanNginx(f routeScanFile) bool {
	if c.nginxUps == nil {
		c.nginxUps = map[string]string{}
	}
	src := nginxComment.ReplaceAllStringFunc(f.raw, func(m string) string { return strings.Repeat(" ", len(m)) })
	upstreams := map[string]nginxUp{}
	for _, m := range nginxUpstream.FindAllStringSubmatchIndex(src, -1) {
		body := src[m[1]:matchBrace(src, m[1]-1)]
		if sm := nginxServer.FindStringSubmatchIndex(body); sm != nil {
			upstreams[src[m[2]:m[3]]] = nginxUp{server: body[sm[2]:sm[3]], off: m[1] + sm[0]}
			c.nginxUps[src[m[2]:m[3]]] = body[sm[2]:sm[3]]
		}
	}
	found := false
	for _, m := range nginxLocation.FindAllStringSubmatchIndex(src, -1) {
		mod, pattern := "", src[m[4]:m[5]]
		if m[2] >= 0 {
			mod = src[m[2]:m[3]]
		}
		if strings.HasPrefix(mod, "~") || pattern == "/" || strings.ContainsAny(pattern, "^$()[]|*+?\\") {
			continue // a regular expression location or the catch-all
		}
		body := src[m[1]:matchBrace(src, m[1]-1)]
		pm := nginxProxy.FindStringSubmatchIndex(body)
		if pm == nil && nginxReturn.MatchString(body) {
			// the proxy answers itself (`return 200`): an endpoint, no upstream
			c.t.Routes = append(c.t.Routes, graph.GatewayRoute{
				File: f.path, ID: "nginx location " + pattern, Paths: []graph.GatewayPath{{Pattern: pattern, Line: siteAt(f, m[4]).Line}},
			})
			found = true
			continue
		}
		if pm == nil || strings.Contains(body[pm[2]:pm[3]], "$") {
			continue
		}
		target := body[pm[2]:pm[3]]
		uri, text, off := target, target, m[1]+pm[2]
		if u := nginxProxyHost.FindStringSubmatch(target); u != nil {
			if up, ok := upstreams[u[1]]; ok { // an upstream block names the servers
				scheme := "http"
				if strings.HasPrefix(target, "https") {
					scheme = "https"
				}
				uri, text, off = scheme+"://"+up.server, up.server, up.off
			}
		}
		if !strings.Contains(uri, "://") {
			continue // a unix socket or a bare upstream name
		}
		site := siteAt(f, off)
		c.t.Routes = append(c.t.Routes, graph.GatewayRoute{
			File: f.path, ID: "nginx location " + pattern, URI: uri, URIText: text, URILine: site.Line,
			Paths: []graph.GatewayPath{{Pattern: pattern, Line: siteAt(f, m[4]).Line}},
		})
		found = true
	}
	return found
}

// Envoy: a static route_config maps a match (prefix or exact path) to a
// cluster; the cluster's load_assignment names the socket address. Each match
// is a route the proxy serves and the cluster's address is the upstream it calls.

type envoyCluster struct {
	addr, port string
	line       int
}

type envoyRoute struct {
	pattern, cluster  string
	line, clusterLine int
	direct            bool // a direct_response: the proxy answers itself
}

func (c *routeCtx) scanEnvoy(f routeScanFile) bool {
	dec := yaml.NewDecoder(strings.NewReader(f.raw))
	clusters := map[string]envoyCluster{}
	var routes []envoyRoute
	for d := 0; d < 4; d++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if len(doc.Content) > 0 {
			envoyWalk(doc.Content[0], clusters, &routes)
		}
	}
	found := false
	for _, r := range routes {
		if r.direct {
			c.t.Routes = append(c.t.Routes, graph.GatewayRoute{
				File: f.path, ID: "envoy direct response", Paths: []graph.GatewayPath{{Pattern: r.pattern, Line: r.line}},
			})
			found = true
			continue
		}
		cl, ok := clusters[r.cluster]
		if !ok || cl.addr == "" {
			continue
		}
		uri := "http://" + cl.addr
		if cl.port != "" {
			uri += ":" + cl.port
		}
		// the call is the route that sends traffic to the cluster: its line names the cluster
		c.t.Routes = append(c.t.Routes, graph.GatewayRoute{
			File: f.path, ID: "envoy route " + r.cluster, URI: uri, URIText: r.cluster, URILine: r.clusterLine,
			Paths: []graph.GatewayPath{{Pattern: r.pattern, Line: r.line}},
		})
		found = true
	}
	return found
}

func envoyWalk(n *yaml.Node, clusters map[string]envoyCluster, routes *[]envoyRoute) {
	n = gwDeref(n)
	if n == nil {
		return
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			envoyWalk(c, clusters, routes)
		}
	case yaml.MappingNode:
		pairs := gwPairs(n)
		for _, kv := range pairs {
			switch kv[0].Value {
			case "clusters":
				if kv[1] != nil && kv[1].Kind == yaml.SequenceNode {
					for _, cn := range kv[1].Content {
						cp := gwPairs(cn)
						name, _ := yamlScalar(cp, "name")
						if name == "" {
							continue
						}
						if sock := findKey(cn, "socket_address"); sock != nil {
							sp := gwPairs(sock)
							addr, line := yamlScalar(sp, "address")
							port, _ := yamlScalar(sp, "port_value")
							if addr != "" {
								clusters[name] = envoyCluster{addr: addr, port: port, line: line}
							}
						}
					}
				}
			case "routes":
				if kv[1] != nil && kv[1].Kind == yaml.SequenceNode {
					for _, rn := range kv[1].Content {
						rp := gwPairs(rn)
						var pattern string
						var line int
						for _, mk := range rp {
							if mk[0].Value != "match" {
								continue
							}
							mp := gwPairs(mk[1])
							if v, l := yamlScalar(mp, "prefix"); v != "" {
								pattern, line = v, l
							} else if v, l := yamlScalar(mp, "path"); v != "" {
								pattern, line = v, l
							}
						}
						cluster, clusterLine, direct := "", 0, false
						for _, rk := range rp {
							switch rk[0].Value {
							case "route":
								cluster, clusterLine = yamlScalar(gwPairs(rk[1]), "cluster")
							case "direct_response":
								direct = true
							}
						}
						if pattern != "" && pattern != "/" && (cluster != "" || direct) {
							*routes = append(*routes, envoyRoute{pattern: pattern, cluster: cluster, line: line, clusterLine: clusterLine, direct: direct})
						}
					}
				}
			}
			envoyWalk(kv[1], clusters, routes)
		}
	}
}

// findKey returns the value of the first mapping key named key at any depth.
func findKey(n *yaml.Node, key string) *yaml.Node {
	n = gwDeref(n)
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if r := findKey(c, key); r != nil {
				return r
			}
		}
	case yaml.MappingNode:
		for _, kv := range gwPairs(n) {
			if kv[0].Value == key {
				return kv[1]
			}
			if r := findKey(kv[1], key); r != nil {
				return r
			}
		}
	}
	return nil
}

// Traefik: a router's rule names the paths (PathPrefix / Path), its service the
// upstream. Docker labels sit on the container that serves the route (the
// container is the upstream, its server.port the port); the file provider names
// the server url.

var (
	traefikPathRe  = regexp.MustCompile("(?:PathPrefix|Path)\\(([^)]*)\\)")
	traefikLitRe   = regexp.MustCompile("[`'\"]([^`'\"]+)[`'\"]")
	traefikLabelRe = regexp.MustCompile(`^traefik\.http\.(routers|services)\.([^.]+)\.(.+)$`)
)

func traefikPaths(rule string) []string {
	var out []string
	for _, m := range traefikPathRe.FindAllStringSubmatch(rule, -1) {
		for _, l := range traefikLitRe.FindAllStringSubmatch(m[1], -1) {
			if p := l[1]; strings.HasPrefix(p, "/") && p != "/" {
				out = append(out, p)
			}
		}
	}
	return out
}

type traefikLabel struct {
	key, val string
	line     int
}

func (c *routeCtx) scanTraefikLabels(f routeScanFile) bool {
	var doc yaml.Node
	if err := yaml.NewDecoder(strings.NewReader(f.raw)).Decode(&doc); err != nil || len(doc.Content) == 0 {
		return false
	}
	found := false
	for _, kv := range gwPairs(doc.Content[0]) {
		if kv[0].Value != "services" {
			continue
		}
		for _, sv := range gwPairs(kv[1]) {
			container := sv[0].Value
			var labels []traefikLabel
			for _, lv := range gwPairs(sv[1]) {
				if lv[0].Value != "labels" || lv[1] == nil {
					continue
				}
				switch lv[1].Kind {
				case yaml.SequenceNode:
					for _, it := range lv[1].Content {
						if it.Kind != yaml.ScalarNode {
							continue
						}
						k, v, _ := strings.Cut(it.Value, "=")
						labels = append(labels, traefikLabel{strings.TrimSpace(k), strings.TrimSpace(v), it.Line})
					}
				case yaml.MappingNode:
					for _, lp := range gwPairs(lv[1]) {
						v := ""
						if lp[1] != nil {
							v = lp[1].Value
						}
						labels = append(labels, traefikLabel{lp[0].Value, v, lp[0].Line})
					}
				}
			}
			port := ""
			var portLabel traefikLabel
			for _, l := range labels {
				if m := traefikLabelRe.FindStringSubmatch(l.key); m != nil && m[1] == "services" && strings.EqualFold(m[3], "loadbalancer.server.port") {
					port, portLabel = l.val, l
				}
			}
			for _, l := range labels {
				m := traefikLabelRe.FindStringSubmatch(l.key)
				if m == nil || m[1] != "routers" || m[3] != "rule" {
					continue
				}
				var paths []graph.GatewayPath
				for _, p := range traefikPaths(l.val) {
					paths = append(paths, graph.GatewayPath{Pattern: p, Line: l.line})
				}
				if len(paths) == 0 {
					continue
				}
				uri := "http://" + container
				if port != "" {
					uri += ":" + port
				}
				// the upstream is named where the container's port is: that line, else the rule's
				upText, upLine := l.key, l.line
				if port != "" {
					upText, upLine = portLabel.key, portLabel.line
				}
				c.t.Routes = append(c.t.Routes, graph.GatewayRoute{
					File: f.path, ID: "traefik router " + m[2], URI: uri, URIText: upText, URILine: upLine, Paths: paths,
				})
				found = true
			}
		}
	}
	return found
}

func (c *routeCtx) scanTraefikFile(f routeScanFile) bool {
	var doc yaml.Node
	if err := yaml.NewDecoder(strings.NewReader(f.raw)).Decode(&doc); err != nil || len(doc.Content) == 0 {
		return false
	}
	var http *yaml.Node
	for _, kv := range gwPairs(doc.Content[0]) {
		if kv[0].Value == "http" {
			http = kv[1]
		}
	}
	if http == nil {
		return false
	}
	type server struct {
		url  string
		line int
	}
	servers := map[string]server{}
	var routers, services *yaml.Node
	for _, kv := range gwPairs(http) {
		switch kv[0].Value {
		case "routers":
			routers = kv[1]
		case "services":
			services = kv[1]
		}
	}
	for _, sv := range gwPairs(services) {
		if lb := findKey(sv[1], "servers"); lb != nil && lb.Kind == yaml.SequenceNode {
			for _, sn := range lb.Content {
				if u, l := yamlScalar(gwPairs(sn), "url"); u != "" {
					servers[sv[0].Value] = server{u, l}
					break
				}
			}
		}
	}
	found := false
	for _, rv := range gwPairs(routers) {
		rp := gwPairs(rv[1])
		rule, rline := yamlScalar(rp, "rule")
		svc, _ := yamlScalar(rp, "service")
		if svc == "" {
			svc = rv[0].Value
		}
		sv, ok := servers[svc]
		if !ok {
			continue
		}
		var paths []graph.GatewayPath
		for _, p := range traefikPaths(rule) {
			paths = append(paths, graph.GatewayPath{Pattern: p, Line: rline})
		}
		if len(paths) == 0 {
			continue
		}
		c.t.Routes = append(c.t.Routes, graph.GatewayRoute{File: f.path, ID: "traefik router " + rv[0].Value, URI: sv.url, URILine: sv.line, Paths: paths})
		found = true
	}
	return found
}

// collectNginxUpstreams reads the upstream blocks of a file that may hold no
// location: another file's proxy_pass names them.
func (c *routeCtx) collectNginxUpstreams(f routeScanFile) {
	if c.nginxUps == nil {
		c.nginxUps = map[string]string{}
	}
	src := nginxComment.ReplaceAllStringFunc(f.raw, func(m string) string { return strings.Repeat(" ", len(m)) })
	for _, m := range nginxUpstream.FindAllStringSubmatchIndex(src, -1) {
		body := src[m[1]:matchBrace(src, m[1]-1)]
		if sm := nginxServer.FindStringSubmatchIndex(body); sm != nil {
			c.nginxUps[src[m[2]:m[3]]] = body[sm[2]:sm[3]]
		}
	}
}

// matchBrace is the offset of the brace that closes the one opened at open (len(src) when none does).
func matchBrace(src string, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(src)
}
