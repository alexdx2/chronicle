package graph

import (
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// Deploy bindings (spec W7 B5). A deploy document (Helm values, compose, kustomize, a Kubernetes
// manifest, an ECS task definition, Terraform) binds an environment variable of a named unit to
// an address. The scan reads the document (scan/codeindex_bindings.go) and says which unit, which
// variable, which value, in which environment, and where each is written. This file turns the
// bindings into the graph: the unit's node (the repository's own service when it has one of that
// name, else a service node whose status is external: the unit runs from another repository),
// the node of what the address names, and a BINDS_ADDRESS edge with the evidence at the line of
// the value and at the line of the unit's name.

// EnvBinding is one variable of one unit bound to an address by a deploy document.
type EnvBinding struct {
	Unit     string     // the name of the unit: the image that runs, else the deployment's own name
	UnitSite PrefixSite // where the document names the unit
	Var      string
	Value    string // the value as written ("http://x:${PORT:-80}")
	Resolved string // the value with the document's own variables filled in
	Site     PrefixSite
	Env      string // "base", or the environment the document states (prod, local, staging)
	Target   string // the unit or host the address names (service name, port and cluster suffix stripped)
}

// AddBinding records a deploy binding.
func (c *ConfigHosts) AddBinding(b EnvBinding) {
	if b.Unit == "" || b.Var == "" || b.Site.Line <= 0 {
		return
	}
	if b.Env == "" {
		b.Env = "base"
	}
	c.Bindings = append(c.Bindings, b)
}

// bindingMeta is one binding as the edge's metadata states it.
type bindingMeta struct {
	Var         string `json:"var"`
	Value       string `json:"value"`
	Environment string `json:"environment"`
	File        string `json:"file"`
	Line        int    `json:"line"`
}

// applyBindings writes the bindings of the domain's config table: one BINDS_ADDRESS edge from the
// unit to what its address names, however many variables and environments bind it (they are the
// edge's metadata.bindings; the first base binding is also its var/value/environment).
func (g *Graph) applyBindings(domainKey string, revisionID int64, result *ResolveExtractionsResult) error {
	c := g.domainConfig
	if c == nil || len(c.Bindings) == 0 {
		return nil
	}
	type pair struct{ unit, target string }
	groups := map[pair][]EnvBinding{}
	var order []pair
	for _, b := range c.Bindings {
		raw, _ := json.Marshal(b)
		note := func(outcome, code, detail, res string) {
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
				Raw: raw, Outcome: outcome, Code: code, Detail: detail, Result: res})
		}
		if b.Target == "" {
			note(OutcomeDropped, CodeBindNoTarget, "the address names no unit or host", "")
			continue
		}
		if flattenName(b.Target) == flattenName(b.Unit) {
			note(OutcomeDropped, CodeBindSelf, "the unit's address names the unit", "")
			continue
		}
		p := pair{strings.ToLower(b.Unit), strings.ToLower(b.Target)}
		if _, ok := groups[p]; !ok {
			order = append(order, p)
		}
		groups[p] = append(groups[p], b)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].unit != order[j].unit {
			return order[i].unit < order[j].unit
		}
		return order[i].target < order[j].target
	})
	for _, p := range order {
		bs := groups[p]
		sort.SliceStable(bs, func(i, j int) bool {
			if (bs[i].Env == "base") != (bs[j].Env == "base") {
				return bs[i].Env == "base"
			}
			if bs[i].Site.File != bs[j].Site.File {
				return bs[i].Site.File < bs[j].Site.File
			}
			return bs[i].Site.Line < bs[j].Site.Line
		})
		fromKey, fromID := g.bindingUnitNode(domainKey, revisionID, bs[0])
		toKey, toID := g.bindingTargetNode(domainKey, revisionID, bs[0])
		if fromID == 0 || toID == 0 {
			for _, b := range bs {
				raw, _ := json.Marshal(b)
				g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
					Raw: raw, Outcome: OutcomeDropped, Code: CodeBindNoTarget, Detail: "the node could not be made"})
			}
			continue
		}
		edgeKey := fromKey + "->" + toKey + ":BINDS_ADDRESS"
		metas := make([]bindingMeta, 0, len(bs))
		for _, b := range bs {
			metas = append(metas, bindingMeta{Var: b.Var, Value: b.Value, Environment: b.Env, File: b.Site.File, Line: b.Site.Line})
		}
		first := metas[0]
		meta, _ := json.Marshal(map[string]any{"var": first.Var, "value": first.Value, "environment": first.Environment, "bindings": metas})
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID, FromNodeKey: fromKey, ToNodeKey: toKey,
			EdgeType: "BINDS_ADDRESS", DerivationKind: "linked", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
			Metadata: string(meta), ValidFromRevisionID: 0,
		}); err != nil {
			return err
		}
		result.EdgesCreated++
		for _, b := range bs {
			sites := []PrefixSite{b.Site}
			if b.UnitSite.Line > 0 && (b.UnitSite.File != b.Site.File || b.UnitSite.Line != b.Site.Line) {
				sites = append(sites, b.UnitSite)
			}
			for _, s := range sites {
				assertion, _ := json.Marshal(map[string]any{"substring": s.Text})
				if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
					TargetKind: "edge", SourceKind: "file", FilePath: s.File, LineStart: s.Line, LineEnd: s.Line,
					ExtractorID: "chronicle-deploy-bindings", ExtractorVersion: "1.0", Confidence: 0.9, RevisionID: revisionID,
					AssertionKind: "text_contains", Assertion: string(assertion),
				}); err != nil {
					return err
				}
				result.EvidenceCreated++
			}
			raw, _ := json.Marshal(b)
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
				Raw: raw, Outcome: OutcomeAdded, Code: CodeBindAdd, Result: edgeKey})
		}
	}
	return nil
}

// bindingUnitNode is the node of the unit: the repository's own service of that name, else a
// service node that stands for the deployed unit (status external, its code lives elsewhere).
func (g *Graph) bindingUnitNode(domainKey string, revisionID int64, b EnvBinding) (string, int64) {
	if svc := g.ownServiceByName(domainKey, b.Unit); svc != nil {
		return svc.NodeKey, svc.NodeID
	}
	key := canonicalNodeKey("service:service:" + domainKey + ":" + b.Unit)
	existing, _ := g.store.GetNodeByKey(key)
	id := g.ensureNodeID(domainKey, revisionID, key, b.Unit, "")
	if id == 0 {
		return key, 0
	}
	if existing == nil {
		g.noteEvidenceErr(g.store.SetNodeStatus(id, "external"))
	}
	return key, id
}

// bindingTargetNode is the node of what the address names: the repository's own service of that
// name, else the external system of that name (the placeholder an http call to it would mint).
func (g *Graph) bindingTargetNode(domainKey string, revisionID int64, b EnvBinding) (string, int64) {
	if svc := g.ownServiceByName(domainKey, b.Target); svc != nil {
		return svc.NodeKey, svc.NodeID
	}
	key := canonicalNodeKey("service:external_system:" + domainKey + ":" + b.Target)
	return key, g.ensureNodeID(domainKey, revisionID, key, b.Target, "")
}

// DeployEnvValue is a value a deploy document (compose, a workload, a config map) gives an environment variable to a
// unit, whatever the value says: a path as well as an address. A key the code reads is set per deployment by it.
type DeployEnvValue struct {
	Unit  string
	Var   string
	Value string
	Site  PrefixSite
}

// AddDeployEnv records a deploy environment value.
func (c *ConfigHosts) AddDeployEnv(v DeployEnvValue) {
	if v.Unit == "" || v.Var == "" || strings.TrimSpace(v.Value) == "" {
		return
	}
	c.DeployEnv = append(c.DeployEnv, v)
}

// DeployEnvValuesOf lists the distinct values the deploy documents give a variable to a unit. A document that names
// the unit of the code, or names no unit of the repository, counts; one that names another unit of the repository
// says nothing here.
func (c *ConfigHosts) DeployEnvValuesOf(unit string, unitDirs []string, name string) []string {
	if c == nil {
		return nil
	}
	mine := path.Base(unit)
	other := map[string]bool{}
	for _, d := range unitDirs {
		if b := path.Base(d); d != "." && d != "" && b != mine {
			other[b] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range c.DeployEnv {
		if e.Var != name || other[e.Unit] && e.Unit != mine || seen[e.Value] {
			continue
		}
		seen[e.Value] = true
		out = append(out, e.Value)
	}
	sort.Strings(out)
	return out
}
