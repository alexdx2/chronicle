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
	case ".conf", ".template":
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
	nginxProxyHost = regexp.MustCompile(`^https?://([\w.\-]+)(?::\d+)?`)
)

type nginxUp struct {
	server string
	off    int
}

func (c *routeCtx) scanNginx(f routeScanFile) bool {
	src := nginxComment.ReplaceAllStringFunc(f.raw, func(m string) string { return strings.Repeat(" ", len(m)) })
	upstreams := map[string]nginxUp{}
	for _, m := range nginxUpstream.FindAllStringSubmatchIndex(src, -1) {
		body := src[m[1]:matchBrace(src, m[1]-1)]
		if sm := nginxServer.FindStringSubmatchIndex(body); sm != nil {
			upstreams[src[m[2]:m[3]]] = nginxUp{server: body[sm[2]:sm[3]], off: m[1] + sm[0]}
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
