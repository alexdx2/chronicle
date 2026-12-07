package scan

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Spring Cloud Gateway routes and application names, read from application*
// YAML and .properties. A route is the repository's own routing table: every
// Path predicate pattern is an endpoint the gateway serves and the route's uri
// is where it forwards traffic. The reference reader in truth/extract
// (rules_gateway.go) reads the same shapes; keep the two in agreement.

// parseGatewayConfig reads the gateway routes and the application name of one
// config file. manifestOf names the manifest of the module that owns a file.
func parseGatewayConfig(t *graph.ConfigHosts, file string, body []byte, manifestOf func(string) string) {
	if lexicon.Default().IsTestPath(file) {
		// Test resources (src/test/resources/application.yml) describe a fixture,
		// not the deployed service; the reference reader skips them too.
		return
	}
	ext := strings.ToLower(path.Ext(file))
	hasRoutes := bytes.Contains(body, []byte("gateway"))
	hasName := bytes.Contains(body, []byte("application"))
	if !hasRoutes && !hasName {
		return
	}
	var routes []graph.GatewayRoute
	var names []string
	switch ext {
	case ".yml", ".yaml":
		dec := yaml.NewDecoder(bytes.NewReader(body))
		for i := 0; i < 16; i++ { // a multi-document file; bound it
			var doc yaml.Node
			if err := dec.Decode(&doc); err != nil {
				break
			}
			if len(doc.Content) == 0 {
				continue
			}
			walkGatewayYAML(doc.Content[0], "", file, &routes, &names)
		}
	case ".properties":
		routes, names = parseGatewayProperties(file, body)
	default:
		return
	}
	for _, r := range routes {
		if r.URI != "" && len(r.Paths) > 0 {
			t.Routes = append(t.Routes, r)
		}
	}
	for _, n := range names {
		t.AppNames = append(t.AppNames, graph.AppName{Name: n, File: file, Manifest: manifestOf(file)})
	}
}

func joinKeyPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// isGatewayRoutesPath: the dotted key path of a Spring Cloud Gateway route
// list (spring.cloud.gateway.routes, ...server.webflux.routes, ...mvc.routes).
func isGatewayRoutesPath(p string) bool {
	return strings.HasSuffix(p, ".routes") && strings.Contains(p, "cloud.gateway")
}

// gwDeref follows YAML aliases (`uri: *svc`) to the node they stand for.
func gwDeref(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 16; i++ {
		n = n.Alias
	}
	return n
}

// gwPairs returns the key/value nodes of a mapping with aliases followed and
// merge keys (`<<: *defaults`) expanded in place; the explicit keys come last.
func gwPairs(n *yaml.Node) [][2]*yaml.Node {
	n = gwDeref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var merged, own [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], gwDeref(n.Content[i+1])
		if k.Value == "<<" && k.Tag == "!!merge" {
			if v != nil && v.Kind == yaml.SequenceNode {
				for _, m := range v.Content {
					merged = append(merged, gwPairs(m)...)
				}
			} else {
				merged = append(merged, gwPairs(v)...)
			}
			continue
		}
		own = append(own, [2]*yaml.Node{k, v})
	}
	return append(merged, own...)
}

func walkGatewayYAML(n *yaml.Node, prefix, file string, routes *[]graph.GatewayRoute, names *[]string) {
	for _, kv := range gwPairs(n) {
		k, v := kv[0], kv[1]
		p := joinKeyPath(prefix, k.Value)
		switch {
		case p == "spring.application.name" && v.Kind == yaml.ScalarNode:
			if name := strings.TrimSpace(v.Value); name != "" && !strings.Contains(name, "${") {
				*names = append(*names, name)
			}
		case isGatewayRoutesPath(p) && v.Kind == yaml.SequenceNode:
			for _, item := range v.Content {
				if r, ok := gatewayRouteFromYAML(gwDeref(item), file); ok {
					*routes = append(*routes, r)
				}
			}
		case v.Kind == yaml.MappingNode:
			walkGatewayYAML(v, p, file, routes, names)
		}
	}
}

func gatewayRouteFromYAML(item *yaml.Node, file string) (graph.GatewayRoute, bool) {
	r := graph.GatewayRoute{File: file}
	if item.Kind != yaml.MappingNode {
		return r, false
	}
	for _, kv := range gwPairs(item) {
		k, v := kv[0], kv[1]
		switch k.Value {
		case "id":
			r.ID = strings.TrimSpace(v.Value)
		case "uri":
			if v.Kind == yaml.ScalarNode {
				r.URI, r.URILine = strings.TrimSpace(v.Value), v.Line
			}
		case "predicates":
			if v.Kind == yaml.SequenceNode {
				for _, pred := range v.Content {
					r.Paths = append(r.Paths, gatewayPathsFromYAML(gwDeref(pred))...)
				}
			}
		}
	}
	return r, true
}

// gatewayPathsFromYAML reads one predicate: `Path=/a/**,/b/**` (shortcut) or
// `{name: Path, args: {pattern: /a/**}}` (fully expanded).
func gatewayPathsFromYAML(pred *yaml.Node) []graph.GatewayPath {
	switch pred.Kind {
	case yaml.ScalarNode:
		return gatewayShortcutPaths(pred.Value, pred.Line)
	case yaml.MappingNode:
		var name string
		var args *yaml.Node
		for _, kv := range gwPairs(pred) {
			switch kv[0].Value {
			case "name":
				name = strings.TrimSpace(kv[1].Value)
			case "args":
				args = kv[1]
			}
		}
		if !strings.EqualFold(name, "Path") || args == nil {
			return nil
		}
		return gatewayArgPatterns(args)
	}
	return nil
}

// gatewayArgPatterns collects the patterns of a Path predicate's args: scalar
// values of a mapping (`pattern: /a/**`, `_genkey_0: /a/**`), a list
// (`- /a/**`) and a list under a key (`patterns: [/a/**, /b/**]`).
func gatewayArgPatterns(n *yaml.Node) []graph.GatewayPath {
	n = gwDeref(n)
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return splitGatewayPatterns(n.Value, n.Line)
	case yaml.SequenceNode:
		var out []graph.GatewayPath
		for _, v := range n.Content {
			out = append(out, gatewayArgPatterns(v)...)
		}
		return out
	case yaml.MappingNode:
		var out []graph.GatewayPath
		for _, kv := range gwPairs(n) {
			out = append(out, gatewayArgPatterns(kv[1])...)
		}
		return out
	}
	return nil
}

// gatewayShortcutPaths reads "Path=/a/**, /b/**"; any other predicate gives none.
func gatewayShortcutPaths(s string, line int) []graph.GatewayPath {
	name, args, ok := strings.Cut(strings.TrimSpace(s), "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(name), "Path") {
		return nil
	}
	return splitGatewayPatterns(args, line)
}

func splitGatewayPatterns(s string, line int) []graph.GatewayPath {
	var out []graph.GatewayPath
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "/") {
			out = append(out, graph.GatewayPath{Pattern: p, Line: line})
		}
	}
	return out
}

// groups: 1 route list prefix, 2 route index, 3 field, 4 predicate index, 5 part of an expanded predicate
var propRouteRe = regexp.MustCompile(`^(.*cloud\.gateway\..*?routes)\[(\d+)\]\.(id|uri|predicates)(?:\[(\d+)\](?:\.(name|args(?:\.[\w.-]+|\[[\w.-]+\])))?)?$`)

// parseGatewayProperties reads the .properties spelling:
//
//	spring.cloud.gateway.routes[0].uri=lb://customers-service
//	spring.cloud.gateway.routes[0].predicates[0]=Path=/api/customer/**
//	spring.cloud.gateway.routes[0].predicates=Path=/api/customer/**
//	spring.cloud.gateway.routes[0].predicates[0].name=Path
//	spring.cloud.gateway.routes[0].predicates[0].args.pattern=/api/customer/**
func parseGatewayProperties(file string, body []byte) ([]graph.GatewayRoute, []string) {
	type key struct {
		prefix string
		idx    int
	}
	type predicate struct {
		name string
		args []graph.GatewayPath
	}
	byRoute := map[key]*graph.GatewayRoute{}
	expanded := map[key]map[int]*predicate{}
	var order []key
	var names []string
	for i, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		j := strings.IndexAny(line, "=:")
		if j <= 0 {
			continue
		}
		k, v := strings.TrimSpace(line[:j]), strings.TrimSpace(line[j+1:])
		if k == "spring.application.name" && v != "" && !strings.Contains(v, "${") {
			names = append(names, v)
			continue
		}
		m := propRouteRe.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[2])
		kk := key{m[1], idx}
		r := byRoute[kk]
		if r == nil {
			r = &graph.GatewayRoute{File: file}
			byRoute[kk] = r
			order = append(order, kk)
		}
		switch {
		case m[3] == "id":
			r.ID = v
		case m[3] == "uri":
			r.URI, r.URILine = v, i+1
		case m[5] == "":
			r.Paths = append(r.Paths, gatewayShortcutPaths(v, i+1)...)
		default:
			pi, _ := strconv.Atoi(m[4])
			if expanded[kk] == nil {
				expanded[kk] = map[int]*predicate{}
			}
			pr := expanded[kk][pi]
			if pr == nil {
				pr = &predicate{}
				expanded[kk][pi] = pr
			}
			if m[5] == "name" {
				pr.name = v
			} else {
				pr.args = append(pr.args, splitGatewayPatterns(v, i+1)...)
			}
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		if order[a].prefix != order[b].prefix {
			return order[a].prefix < order[b].prefix
		}
		return order[a].idx < order[b].idx
	})
	var routes []graph.GatewayRoute
	for _, kk := range order {
		r := *byRoute[kk]
		var indexes []int
		for pi := range expanded[kk] {
			indexes = append(indexes, pi)
		}
		sort.Ints(indexes)
		for _, pi := range indexes {
			if pr := expanded[kk][pi]; strings.EqualFold(pr.name, "Path") {
				r.Paths = append(r.Paths, pr.args...)
			}
		}
		routes = append(routes, r)
	}
	return routes, names
}

// nearestManifestFn returns a function that names the manifest (pom.xml,
// build.gradle[.kts]) of the module owning a file: the closest one in the
// file's own directory or above, among the tracked files.
func nearestManifestFn(files []string) func(string) string {
	set := map[string]bool{}
	for _, f := range files {
		switch path.Base(f) {
		case "pom.xml", "build.gradle", "build.gradle.kts":
			set[f] = true
		}
	}
	return func(file string) string {
		for dir := path.Dir(file); ; dir = path.Dir(dir) {
			for _, m := range []string{"pom.xml", "build.gradle.kts", "build.gradle"} {
				cand := m
				if dir != "." {
					cand = dir + "/" + m
				}
				if set[cand] {
					return cand
				}
			}
			if dir == "." || dir == "/" {
				return ""
			}
		}
	}
}
