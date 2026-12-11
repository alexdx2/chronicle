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
	// Origin says who binds (W13b Amendment 2): "deploy" (a deployment or environment document; also the
	// meaning of ""), "config" (a configuration file of the repository that reads the name) or "default"
	// (a default the code writes where it reads the name).
	Origin string
	// As lists the other names the code keeps the same value under (W13b Amendment 4): the field or constant
	// a read is assigned to. Sorted; nil = none. Var is the name that is read.
	As []string `json:"as,omitempty"`
	// Reader says how the repository's code reads the document an own row of origin config comes from, and
	// where ("key at src/loader.ts:12"); "" for every other row.
	Reader string `json:"reader,omitempty"`
	// Beside says a default row was found beside a read in one statement, by the names the reader pass collected and
	// no resolver (W13b part 5, E1b); its ledger row has a code of its own.
	Beside bool `json:"beside,omitempty"`
	// NoUnit marks a row of an address table: a document that gives variables address values and names no
	// unit (an env file, a config-map style data block). Unit is "" then.
	NoUnit bool
	// readerID is the node of the service an own row of an environment file belongs to when that is not the
	// service that owns the file: the service whose code reads the variable (envFileReaders). 0 = the owner.
	readerID int64
}

// The origins of a binding row.
const (
	BindOriginDeploy  = "deploy"
	BindOriginConfig  = "config"
	BindOriginDefault = "default"
)

// UnitName is one name a deployment unit is reachable by (address contract, role "unit").
type UnitName struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // unit | container | hostname | network_alias | service | ingress_host
}

// DeployUnit is a unit a deployment document declares: a compose service, a workload of a cluster.
type DeployUnit struct {
	Name  string     // the node name of the unit (what its image or its key calls it)
	Site  PrefixSite // where the document declares it
	Names []UnitName
	Image string   // without tag or digest; "" = the document gives none
	Build string   // the build context as written; "" = none
	Ports []string // container ports; empty = the document names none
}

// AddUnit records a unit a deployment document declares.
func (c *ConfigHosts) AddUnit(u DeployUnit) {
	if u.Name == "" || u.Site.File == "" || u.Site.Line <= 0 {
		return
	}
	c.Units = append(c.Units, u)
}

// AddBinding records a deploy binding.
func (c *ConfigHosts) AddBinding(b EnvBinding) {
	if (b.Unit == "") == !b.NoUnit || b.Var == "" || b.Site.Line <= 0 {
		return
	}
	if b.Env == "" {
		b.Env = "base"
	}
	c.Bindings = append(c.Bindings, b)
}

// bindingMeta is one binding as the edge's metadata states it.
type bindingMeta struct {
	Var         string   `json:"var"`
	Value       string   `json:"value"`
	Environment string   `json:"environment"`
	File        string   `json:"file"`
	Line        int      `json:"line"`
	Origin      string   `json:"origin"`
	As          []string `json:"as,omitempty"`
}

// fact is the identity of one binding: what is written once (the names a value is kept under are part of
// the row, not of its identity).
func (m bindingMeta) fact() string {
	return m.Var + "\x00" + m.Value + "\x00" + m.Environment + "\x00" + m.File + "\x00" + itoa(m.Line) + "\x00" + m.Origin
}

// bindingSource resolves the node a binding comes from: the unit's node for a unit's binding; the
// node of the document for an address table (no unit, so never a service node: the rows come from
// a file); the service that owns the file for the repository's own values (ownBindingRows).
func (g *Graph) bindingSource(domainKey string, revisionID int64, b EnvBinding) (string, int64) {
	if b.NoUnit {
		key := canonicalNodeKey(g.fileKey(domainKey, b.Site.File, "file"))
		id := g.ensureNodeID(domainKey, revisionID, key, path.Base(b.Site.File), b.Site.File)
		return key, id
	}
	return g.unitNode(domainKey, revisionID, b.Unit)
}

// applyBindings writes the bindings of the domain's config table: one BINDS_ADDRESS edge from the
// source to what its address names, however many variables, environments and origins bind it (they
// are the edge's metadata.bindings; the first base binding is also its var/value/environment).
// Three kinds of rows meet here: a unit's bindings and an address table's rows (origin deploy), and
// the repository's own values (origin config and default).
func (g *Graph) applyBindings(domainKey string, revisionID int64, result *ResolveExtractionsResult) error {
	if err := g.applyUnits(domainKey, revisionID, result); err != nil {
		return err
	}
	g.noteNamedTables()
	c := g.domainConfig
	var deploy []EnvBinding
	if c != nil {
		deploy = c.Bindings
	}
	rows := make([]bindingRow, 0, len(deploy))
	for _, b := range deploy {
		raw, _ := json.Marshal(b)
		if b.Origin == "" {
			b.Origin = BindOriginDeploy
		}
		note := func(outcome, code, detail, res string) {
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
				Raw: raw, Outcome: outcome, Code: code, Detail: detail, Result: res})
		}
		if b.Target == "" {
			note(OutcomeDropped, CodeBindNoTarget, "the address names no unit or host", "")
			continue
		}
		if !b.NoUnit && flattenName(b.Target) == flattenName(b.Unit) {
			note(OutcomeDropped, CodeBindSelf, "the unit's address names the unit", "")
			continue
		}
		fromKey, fromID := g.bindingSource(domainKey, revisionID, b)
		if fromID == 0 {
			note(OutcomeDropped, CodeBindNoTarget, "the node could not be made", "")
			continue
		}
		rows = append(rows, bindingRow{b: b, fromKey: fromKey, fromID: fromID})
	}
	for _, r := range g.ownBindingRows(domainKey, revisionID, deploy) {
		if flattenName(r.b.Target) == flattenName(r.b.Unit) {
			raw, _ := json.Marshal(r.b)
			g.note(Disposition{File: r.b.Site.File, Line: r.b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: OutcomeDropped, Code: CodeBindSelf, Detail: "the service's own value names the service"})
			continue
		}
		rows = append(rows, r)
	}
	type pair struct{ from, to string }
	groups := map[pair][]bindingRow{}
	var order []pair
	toNodes := map[string]int64{}
	fromNodes := map[string]int64{}
	for _, r := range rows {
		toKey, toID := g.bindingTargetNode(domainKey, revisionID, r.b)
		if toID == 0 {
			raw, _ := json.Marshal(r.b)
			g.note(Disposition{File: r.b.Site.File, Line: r.b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
				Raw: raw, Outcome: OutcomeDropped, Code: CodeBindNoTarget, Detail: "the node could not be made"})
			continue
		}
		p := pair{r.fromKey, toKey}
		if _, ok := groups[p]; !ok {
			order = append(order, p)
		}
		groups[p] = append(groups[p], r)
		toNodes[toKey], fromNodes[r.fromKey] = toID, r.fromID
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].from != order[j].from {
			return order[i].from < order[j].from
		}
		return order[i].to < order[j].to
	})
	// asserted are the rows of evidence of the repository's own bindings this resolve wrote or saw again, by
	// file; configFiles are the documents they stand in (A5).
	asserted := map[string][]int64{}
	configFiles := map[string]bool{}
	originRank := map[string]int{BindOriginDeploy: 0, BindOriginConfig: 1, BindOriginDefault: 2}
	for _, p := range order {
		rs := groups[p]
		sort.SliceStable(rs, func(i, j int) bool {
			bi, bj := rs[i].b, rs[j].b
			if (bi.Env == "base") != (bj.Env == "base") {
				return bi.Env == "base"
			}
			if originRank[bi.Origin] != originRank[bj.Origin] {
				return originRank[bi.Origin] < originRank[bj.Origin]
			}
			if bi.Site.File != bj.Site.File {
				return bi.Site.File < bj.Site.File
			}
			if bi.Site.Line != bj.Site.Line {
				return bi.Site.Line < bj.Site.Line
			}
			return bi.Var < bj.Var
		})
		edgeKey := p.from + "->" + p.to + ":BINDS_ADDRESS"
		metas := make([]bindingMeta, 0, len(rs))
		seen := map[string]bool{}
		var kept []bindingRow
		for _, r := range rs {
			m := bindingMeta{Var: r.b.Var, Value: r.b.Value, Environment: r.b.Env, File: r.b.Site.File, Line: r.b.Site.Line, Origin: r.b.Origin, As: r.b.As}
			if seen[m.fact()] {
				continue // one fact is written once
			}
			seen[m.fact()] = true
			metas = append(metas, m)
			kept = append(kept, r)
		}
		for _, m := range g.carriedDefaults(edgeKey, seen) {
			metas = append(metas, m)
			seen[m.fact()] = true
		}
		first := metas[0]
		meta, _ := json.Marshal(map[string]any{"var": first.Var, "value": first.Value, "environment": first.Environment, "bindings": metas})
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromNodes[p.from], ToNodeID: toNodes[p.to], FromNodeKey: p.from, ToNodeKey: p.to,
			EdgeType: "BINDS_ADDRESS", DerivationKind: "linked", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
			Metadata: string(meta), ValidFromRevisionID: 0,
		}); err != nil {
			return err
		}
		result.EdgesCreated++
		for _, r := range kept {
			b := r.b
			sites := []PrefixSite{b.Site}
			if b.UnitSite.Line > 0 && (b.UnitSite.File != b.Site.File || b.UnitSite.Line != b.Site.Line) {
				sites = append(sites, b.UnitSite)
			}
			extractor := "chronicle-deploy-bindings"
			if b.Origin != BindOriginDeploy {
				extractor = "chronicle-own-bindings"
			}
			for _, s := range sites {
				assertion, _ := json.Marshal(map[string]any{"substring": s.Text})
				evID, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
					TargetKind: "edge", SourceKind: "file", FilePath: s.File, LineStart: s.Line, LineEnd: s.Line,
					ExtractorID: extractor, ExtractorVersion: "1.0", Confidence: 0.9, RevisionID: revisionID,
					AssertionKind: "text_contains", Assertion: string(assertion),
				})
				if err != nil {
					return err
				}
				if b.Origin != BindOriginDeploy {
					asserted[s.File] = append(asserted[s.File], evID)
					if b.Origin == BindOriginConfig {
						configFiles[s.File] = true
					}
				}
				result.EvidenceCreated++
				// The placeholder an address names is held by the same line that binds it: a node
				// with no row of its own is retired as unbacked while this edge, backed by the file,
				// stays active on it (a state the journal cannot replay).
				if strings.HasPrefix(p.to, "service:external_system:") {
					nodeEvID, err := g.resolverNodeEvidence(p.to, validate.EvidenceInput{
						TargetKind: "node", SourceKind: "file", FilePath: s.File, LineStart: s.Line, LineEnd: s.Line,
						ExtractorID: extractor, ExtractorVersion: "1.0", Confidence: 0.9, RevisionID: revisionID,
						AssertionKind: "text_contains", Assertion: string(assertion),
					})
					if err != nil {
						return err
					}
					if b.Origin != BindOriginDeploy {
						asserted[s.File] = append(asserted[s.File], nodeEvID)
					}
					result.EvidenceCreated++
				}
			}
			code := CodeBindAdd
			switch {
			case b.Origin != BindOriginDeploy && b.Beside:
				code = CodeBindDefaultBeside
			case b.Origin != BindOriginDeploy:
				code = CodeBindOwnAdd
			case b.NoUnit:
				code = CodeBindTableAdd
			}
			raw, _ := json.Marshal(b)
			detail := ""
			if b.Reader != "" {
				detail = "read: " + b.Reader
			}
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
				Raw: raw, Outcome: OutcomeAdded, Code: code, Detail: detail, Result: edgeKey})
		}
	}

	return g.retireOwnBindings(domainKey, revisionID, asserted, configFiles)
}

// retireOwnBindings closes what the repository's own configuration documents stated before and this resolve
// no longer states (W13b A5). The table is read whole every time, so a document row is decided every time:
// the evidence at a document line that no row of this resolve asserts again goes (its row is gone: the line
// that read the key was removed, the document is no longer named), and an edge or a placeholder node that
// nothing else backs is retired by the existing rule. Only the documents that hold a row of origin config,
// now or in an edge written before, are looked at; a default is found where its call is read and goes with
// the file that writes it (that file's evidence is marked stale when it is read again).
func (g *Graph) retireOwnBindings(domainKey string, revisionID int64, asserted map[string][]int64, configFiles map[string]bool) error {
	if g.domainConfig == nil {
		return nil // the table is not installed: nothing here says a row is gone
	}
	files := map[string]bool{}
	for f := range configFiles {
		files[f] = true
	}
	edges, err := g.store.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS"})
	if err != nil {
		return err
	}
	for _, e := range edges {
		if !e.Active || store.DomainFromNodeKey(e.FromNodeKey) != domainKey || e.Metadata == "" {
			continue
		}
		var md struct {
			Bindings []bindingMeta `json:"bindings"`
		}
		if json.Unmarshal([]byte(e.Metadata), &md) != nil {
			continue
		}
		for _, m := range md.Bindings {
			if m.Origin == BindOriginConfig {
				files[m.File] = true
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	sorted := make([]string, 0, len(files))
	for f := range files {
		sorted = append(sorted, f)
	}
	sort.Strings(sorted)
	var changed int64
	for _, f := range sorted {
		n, err := g.store.SupersedeEvidenceNotIn(f, "chronicle-own-bindings", asserted[f], revisionID)
		if err != nil {
			return err
		}
		changed += n
	}
	if changed == 0 {
		return nil
	}
	if _, _, err := g.store.RetireUnbackedByFiles(domainKey, sorted, revisionID); err != nil {
		return err
	}
	return g.recalculateSupersededTrust(revisionID)
}

// carriedDefaults are the rows of origin "default" an edge already holds from files this resolve did not
// read: a default is found where its call is read, so a resolve of other files must not drop it. The row
// stays only while the file still has a live evidence row on the edge at that line.
func (g *Graph) carriedDefaults(edgeKey string, written map[string]bool) []bindingMeta {
	old, err := g.store.GetEdgeByKey(edgeKey)
	if err != nil || old == nil || !old.Active || old.Metadata == "" {
		return nil
	}
	var md struct {
		Bindings []bindingMeta `json:"bindings"`
	}
	if json.Unmarshal([]byte(old.Metadata), &md) != nil {
		return nil
	}
	var evs []store.EvidenceRow
	var out []bindingMeta
	loaded := false
	for _, m := range md.Bindings {
		if m.Origin != BindOriginDefault || g.batchFiles[m.File] || written[m.fact()] {
			continue
		}
		if !loaded {
			evs, _ = g.store.ListEvidenceByEdge(old.EdgeID)
			loaded = true
		}
		for _, ev := range evs {
			if ev.FilePath == m.File && ev.LineStart == m.Line && (ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated") && ev.EvidencePolarity != "negative" {
				out = append(out, m)
				break
			}
		}
	}
	return out
}

// unitNode is the node of a unit: the repository's own service of that name, else a service node
// that stands for the deployed unit (status external, its code lives elsewhere).
func (g *Graph) unitNode(domainKey string, revisionID int64, name string) (string, int64) {
	if svc := g.ownServiceByName(domainKey, name); svc != nil {
		return svc.NodeKey, svc.NodeID
	}
	key := canonicalNodeKey("service:service:" + domainKey + ":" + name)
	existing, _ := g.store.GetNodeByKey(key)
	id := g.ensureNodeID(domainKey, revisionID, key, name, "")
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
