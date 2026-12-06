package extract

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/truth"
	"github.com/alexdx2/chronicle-core/truth/extract/lex"
)

func init() {
	Rules = append(Rules,
		funcRule{"spring.gateway_route", isSpringConfigPath, applyGatewayRoutes},
	)
}

// Spring Cloud Gateway routes of application*.yml / .properties
// (spring.cloud.gateway[.server.webflux|.server.webmvc|.mvc].routes). Every
// Path predicate pattern is an endpoint of the gateway (method ANY); the
// route's uri is the host the gateway forwards to (class http). A discovery
// address lb://name is the host "name". The scan reads the same shapes in
// scan/config_gateway.go; this reader shares no code with it.

type gwRoute struct {
	uri      string
	uriLine  int
	patterns []gwPattern
}

type gwPattern struct {
	pattern string
	line    int
}

func applyGatewayRoutes(f *FileCtx) []truth.Fact {
	if f.IsTest || !bytes.Contains(f.Raw, []byte("gateway")) {
		return nil
	}
	var routes []gwRoute
	if strings.HasSuffix(strings.ToLower(f.Path), ".properties") {
		routes = gwPropertyRoutes(f)
	} else {
		routes = gwYAMLRoutes(f)
	}
	lineAt := func(n int) lex.Line {
		if n >= 1 && n <= len(f.Lines) {
			return f.Lines[n-1]
		}
		return lex.Line{Num: n}
	}
	var out []truth.Fact
	for _, r := range routes {
		if r.uri == "" || len(r.patterns) == 0 {
			continue
		}
		for _, p := range r.patterns {
			out = append(out, endpointFact("spring.gateway_route", f, lineAt(p.line), "ANY", p.pattern))
		}
		if host, ok := gwHost(r.uri); ok {
			out = append(out, truth.Fact{
				Class:   truth.ClassHTTP,
				Key:     host,
				Attrs:   map[string]string{"host": host, "path": "", "var": "", "config_key": "spring.cloud.gateway.routes.uri"},
				Primary: evidence(f, lineAt(r.uriLine)),
				Sources: []string{"spring.gateway_route"},
			})
		}
	}
	return out
}

// gwHost is the canonical host of a route uri: lb://name, http(s)://host[:port],
// grpc(s)://host. A templated or local host is no target.
func gwHost(uri string) (string, bool) {
	u := strings.TrimSpace(uri)
	if strings.HasPrefix(strings.ToLower(u), "lb://") {
		u = "http://" + u[len("lb://"):]
	}
	_, host, _, _, ok := httpTarget(u, false)
	return host, ok && host != ""
}

func gwYAMLRoutes(f *FileCtx) []gwRoute {
	var out []gwRoute
	dec := yaml.NewDecoder(bytes.NewReader(f.Raw))
	for i := 0; i < 16; i++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if len(doc.Content) > 0 {
			gwWalk(doc.Content[0], "", &out)
		}
	}
	return out
}

// gwResolve follows YAML aliases (`uri: *svc`).
func gwResolve(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 16; i++ {
		n = n.Alias
	}
	return n
}

// gwEntries lists the key/value pairs of a mapping, aliases followed and merge
// keys (`<<: *base`) expanded before the mapping's own keys.
func gwEntries(n *yaml.Node) [][2]*yaml.Node {
	n = gwResolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var inherited, own [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], gwResolve(n.Content[i+1])
		if k.Tag == "!!merge" {
			if v != nil && v.Kind == yaml.SequenceNode {
				for _, m := range v.Content {
					inherited = append(inherited, gwEntries(m)...)
				}
			} else {
				inherited = append(inherited, gwEntries(v)...)
			}
			continue
		}
		own = append(own, [2]*yaml.Node{k, v})
	}
	return append(inherited, own...)
}

func gwWalk(n *yaml.Node, prefix string, out *[]gwRoute) {
	for _, kv := range gwEntries(n) {
		key := kv[0].Value
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		v := kv[1]
		switch {
		case strings.HasSuffix(path, ".routes") && strings.Contains(path, "cloud.gateway") && v.Kind == yaml.SequenceNode:
			for _, item := range v.Content {
				*out = append(*out, gwYAMLRoute(gwResolve(item)))
			}
		case v.Kind == yaml.MappingNode:
			gwWalk(v, path, out)
		}
	}
}

func gwYAMLRoute(item *yaml.Node) gwRoute {
	var r gwRoute
	for _, kv := range gwEntries(item) {
		k, v := kv[0].Value, kv[1]
		switch k {
		case "uri":
			r.uri, r.uriLine = strings.TrimSpace(v.Value), v.Line
		case "predicates":
			for _, p := range v.Content {
				r.patterns = append(r.patterns, gwYAMLPatterns(gwResolve(p))...)
			}
		}
	}
	return r
}

func gwYAMLPatterns(p *yaml.Node) []gwPattern {
	switch p.Kind {
	case yaml.ScalarNode:
		return gwShortcut(p.Value, p.Line)
	case yaml.MappingNode:
		isPath := false
		var args *yaml.Node
		for _, kv := range gwEntries(p) {
			switch kv[0].Value {
			case "name":
				isPath = strings.EqualFold(strings.TrimSpace(kv[1].Value), "Path")
			case "args":
				args = kv[1]
			}
		}
		if !isPath || args == nil {
			return nil
		}
		return gwArgValues(args)
	}
	return nil
}

// gwArgValues reads every scalar under a Path predicate's args: mapping values
// (pattern: /a/**, _genkey_0: /a/**), list items and lists under a key
// (patterns: [/a/**, /b/**]). Keys are never patterns.
func gwArgValues(n *yaml.Node) []gwPattern {
	n = gwResolve(n)
	if n == nil {
		return nil
	}
	var out []gwPattern
	switch n.Kind {
	case yaml.ScalarNode:
		out = gwSplit(n.Value, n.Line)
	case yaml.SequenceNode:
		for _, v := range n.Content {
			out = append(out, gwArgValues(v)...)
		}
	case yaml.MappingNode:
		for _, kv := range gwEntries(n) {
			out = append(out, gwArgValues(kv[1])...)
		}
	}
	return out
}

func gwShortcut(s string, line int) []gwPattern {
	name, args, ok := strings.Cut(strings.TrimSpace(s), "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(name), "Path") {
		return nil
	}
	return gwSplit(args, line)
}

func gwSplit(s string, line int) []gwPattern {
	var out []gwPattern
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); strings.HasPrefix(p, "/") {
			out = append(out, gwPattern{p, line})
		}
	}
	return out
}

// groups: 1 route list, 2 route index, 3 field, 4 predicate index, 5 part of an expanded predicate
var gwPropRe = regexp.MustCompile(`^(.*cloud\.gateway\..*?routes)\[(\d+)\]\.(uri|predicates)(?:\[(\d+)\](?:\.(name|args(?:\.[\w.-]+|\[[\w.-]+\])))?)?$`)

func gwPropertyRoutes(f *FileCtx) []gwRoute {
	type key struct {
		prefix string
		idx    int
	}
	type expanded struct {
		isPath   bool
		patterns []gwPattern
	}
	by := map[key]*gwRoute{}
	parts := map[key]map[int]*expanded{}
	var order []key
	for _, l := range f.Lines {
		line := strings.TrimSpace(l.Raw)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		j := strings.IndexAny(line, "=:")
		if j <= 0 {
			continue
		}
		k, v := strings.TrimSpace(line[:j]), strings.TrimSpace(line[j+1:])
		m := gwPropRe.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[2])
		kk := key{m[1], idx}
		r := by[kk]
		if r == nil {
			r = &gwRoute{}
			by[kk] = r
			order = append(order, kk)
		}
		switch {
		case m[3] == "uri":
			r.uri, r.uriLine = v, l.Num
		case m[5] == "":
			r.patterns = append(r.patterns, gwShortcut(v, l.Num)...)
		default:
			n, _ := strconv.Atoi(m[4])
			if parts[kk] == nil {
				parts[kk] = map[int]*expanded{}
			}
			e := parts[kk][n]
			if e == nil {
				e = &expanded{}
				parts[kk][n] = e
			}
			if m[5] == "name" {
				e.isPath = strings.EqualFold(v, "Path")
			} else {
				e.patterns = append(e.patterns, gwSplit(v, l.Num)...)
			}
		}
	}
	var out []gwRoute
	for _, kk := range order {
		r := *by[kk]
		for n := 0; n < 64; n++ {
			if e := parts[kk][n]; e != nil && e.isPath {
				r.patterns = append(r.patterns, e.patterns...)
			}
		}
		out = append(out, r)
	}
	return out
}
