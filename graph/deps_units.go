package graph

import (
	"encoding/json"
	"strings"

	"github.com/alexdx2/chronicle-core/validate"
)

// declaredServiceKey is the node key of the service a declares_service fact
// names. A fact of the deterministic deps pass names the unit exactly: a Go
// module of a workspace keeps its whole module path, which the npm-shaped
// import normalizer would cut to its host (three modules of one workspace
// would then share one key).
func declaredServiceKey(domainKey string, f Fact) string {
	name := normalizePackageName(f.To)
	if f.Origin == depsOrigin && strings.Contains(f.To, "/") && !strings.HasPrefix(f.To, "@") {
		name = validate.NormalizeQualifiedName(f.To)
	}
	return canonicalNodeKey("service:service:" + domainKey + ":" + name)
}

// markWorkspaceUnit records on the service node of a workspace unit what the
// unit is (app, worker, library). A fact without UnitKind leaves the node as
// it is.
func (g *Graph) markWorkspaceUnit(nodeKey string, f Fact) {
	if f.Origin != depsOrigin || f.UnitKind == "" {
		return
	}
	n, err := g.store.GetNodeByKey(nodeKey)
	if err != nil || n == nil {
		return
	}
	meta := map[string]any{}
	if n.Metadata != "" {
		_ = json.Unmarshal([]byte(n.Metadata), &meta)
		if meta == nil {
			meta = map[string]any{}
		}
	}
	if meta["unit_kind"] == f.UnitKind && meta["workspace_unit"] == true {
		return
	}
	meta["unit_kind"] = f.UnitKind
	meta["workspace_unit"] = true
	b, err := json.Marshal(meta)
	if err != nil {
		return
	}
	n.Metadata = string(b)
	g.store.UpsertNode(*n)
}
