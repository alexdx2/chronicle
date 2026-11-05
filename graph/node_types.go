package graph

import (
	"strings"

	"github.com/alexdx2/chronicle-core/registry"
)

// nodeTypeAliases maps the type names models actually write for a layer onto
// the registry vocabulary. A model reading a Go file says "service" for an
// injectable struct, "entry point" for main(), "class" for a plain class —
// none of these is a registry type, and a key minted from them
// (`code:service:…`, `code:entry point:…`) is a type no salience policy, no
// renderer and no query knows. The alias says what the model meant.
var nodeTypeAliases = map[string]map[string]string{
	"code": {
		"service":     "provider",
		"entry point": "provider",
		"entrypoint":  "provider",
		"main":        "provider",
		"class":       "provider",
		"component":   "provider",
		"helper":      "provider",
		"client":      "provider",
		"repository":  "repository",
		"handler":     "controller",
		"gateway":     "controller",
		"router":      "controller",
	},
	"contract": {
		"route": "endpoint",
		"api":   "http_api",
		"event": "topic",
		"queue": "topic",
	},
	"data": {
		"entity": "entity",
		"table":  "table",
		"dto":    "model",
		"schema": "model",
	},
	"infra": {
		"db":       "database",
		"postgres": "database",
		"redis":    "cache",
		"kafka":    "broker",
		"rabbitmq": "broker",
	},
}

// nodeTypeFallback is the registry type a layer falls back to when neither
// the registry nor the alias table knows the name: the most common member
// of that layer, so an unknown type becomes an ordinary card instead of an
// invisible one.
var nodeTypeFallback = map[string]string{
	"code":      "provider",
	"service":   "service",
	"contract":  "endpoint",
	"data":      "model",
	"flow":      "use_case",
	"ownership": "owner",
	"infra":     "infrastructure",
	"ci":        "pipeline",
	"ui":        "control",
}

// NormalizeNodeType returns the registry node type to store for a type name
// a fact or a key carries, and whether the name had to be mapped. A name the
// registry already knows for the layer is returned unchanged (false); an
// alias is mapped (true); anything else takes the layer's fallback (true).
// The comparison is case- and separator-insensitive ("Entry_Point" and
// "entry point" are the same name). reg may be nil: then only the alias
// table and the fallback decide, and a name that is neither is NOT trusted —
// it still falls back, because an unregistered type is exactly what this
// function exists to keep out of the graph.
func NormalizeNodeType(reg *registry.Registry, layer, nodeType string) (string, bool) {
	t := strings.TrimSpace(nodeType)
	if t == "" {
		if fb, ok := nodeTypeFallback[layer]; ok {
			return fb, true
		}
		return t, false
	}
	if reg != nil && reg.IsValidNodeType(layer, t) {
		return t, false
	}
	norm := strings.ToLower(t)
	norm = strings.NewReplacer("_", " ", "-", " ").Replace(norm)
	norm = strings.Join(strings.Fields(norm), " ")
	if reg != nil && reg.IsValidNodeType(layer, norm) {
		return norm, norm != t
	}
	if aliases, ok := nodeTypeAliases[layer]; ok {
		if mapped, ok := aliases[norm]; ok {
			if reg == nil || reg.IsValidNodeType(layer, mapped) {
				return mapped, true
			}
		}
	}
	if fb, ok := nodeTypeFallback[layer]; ok {
		return fb, true
	}
	return t, false
}
