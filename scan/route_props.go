package scan

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
)

// Readers of application config files (properties, yaml) shared by the route engine and the
// collectors of the families that have not moved to it.

var (
	appConfigRe        = regexp.MustCompile(`^(?:application|bootstrap)(?:-[A-Za-z0-9_.\-]+)?\.(?:ya?ml|properties)$`)
	profileRe          = regexp.MustCompile(`^(?:application|bootstrap)-[A-Za-z0-9_.\-]+\.`)
	ktorRootPath       = regexp.MustCompile(`(?m)^\s*rootPath\s*[=:]\s*"?([^"\s#]*)"?`)
	placeholderValueRe = regexp.MustCompile(`^\$\{[^:}]*:([^}]*)\}$`)
)

func cutProp(line string) (key, value string, ok bool) {
	i := strings.IndexAny(line, "=:")
	if i <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
}

type yamlLeaf struct {
	key, value string
	line       int
}

func walkYAMLLeaves(n *yaml.Node, prefix string, out *[]yamlLeaf) {
	for _, kv := range gwPairs(n) {
		k, v := kv[0], kv[1]
		key := joinKeyPath(prefix, k.Value)
		switch {
		case v == nil:
		case v.Kind == yaml.ScalarNode:
			*out = append(*out, yamlLeaf{key: key, value: v.Value, line: v.Line})
		case v.Kind == yaml.MappingNode:
			walkYAMLLeaves(v, key, out)
		}
	}
}

func hasKey(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

// resolvePropValue reads a property value as a path: a literal is itself, a
// whole-value ${ENV:default} is its default, anything else with a placeholder
// is unresolved.
func resolvePropValue(v string) (string, bool) {
	if !strings.Contains(v, "${") {
		return v, true
	}
	if m := placeholderValueRe.FindStringSubmatch(v); m != nil && !strings.Contains(m[1], "${") {
		return m[1], true
	}
	return "", false
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// constPath resolves a constant name to a path value when the repository
// defines exactly one constant of that name (the last segment of a qualified
// name) and its value is a path.
func (c *routeCtx) constPath(expr string) (string, bool) {
	name := expr
	class := ""
	if i := strings.LastIndex(expr, "."); i >= 0 {
		class, name = expr[:i], expr[i+1:]
		if j := strings.LastIndex(class, "."); j >= 0 {
			class = class[j+1:]
		}
	}
	var hits []graph.StringConst
	for _, k := range c.constsNamed(name) {
		if class == "" || strings.EqualFold(k.Class, class) {
			hits = append(hits, k)
		}
	}
	if len(hits) == 0 {
		return "", false
	}
	for _, h := range hits[1:] {
		if h.Value != hits[0].Value {
			return "", false
		}
	}
	return hits[0].Value, true
}

// joinPath joins two path pieces.
func joinPath(a, b string) string {
	return "/" + strings.Join(append(splitSegments(a), splitSegments(b)...), "/")
}

func splitSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
