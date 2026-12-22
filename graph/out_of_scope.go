package graph

import (
	"fmt"
	"sort"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/store"
)

// CodeReaderExtractors are the extractors that read a domain's SOURCE files and so are bound to the domain's
// scan scope: the structural phase, the model scan and the parser facts the scan merges. A coverage row of one of
// them says "this domain read the file as code". The configuration and dependency readers, and the resolver's
// own rows (`chronicle:resolve:*`), are not in the list: they read their documents whatever the include says, so
// they never make a path out of scope.
var CodeReaderExtractors = []string{structural.ExtractorID, legacyModelExtractorID, legacyASTExtractorID}

// IsCodeReaderExtractor reports whether id is one of CodeReaderExtractors.
func IsCodeReaderExtractor(id string) bool {
	for _, c := range CodeReaderExtractors {
		if c == id {
			return true
		}
	}
	return false
}

// RetireOutOfScopeFiles is the one retirement for "this domain's scan scope no longer holds the file" (the
// manifest's include or exclude changed, the file was never in it). It is domain-scoped: the file is still in
// the commit and another domain may scan it, so nothing here reads like a deletion.
//
// For each path the domain's code-reader evidence (rows on its nodes and on edges leaving its nodes) is
// superseded, its code-reader coverage rows, its structural hash and its standing structural reading go, and one
// ledger row (W7-STRUCTURAL-OUT-OF-SCOPE) says so. What no live row backs any more then leaves the graph.
// Nothing is written for a path the domain holds nothing for, so a second run over the same set is silent.
//
// Only what the scope-gone file's OWN reading stated goes. A configuration-value row (a route prefix or a
// host the reading of an in-scope file cites at this path) stays: the fact it describes belongs to that
// in-scope file. The nodes the model made for the file lose their creation rows too (the resolver's
// `chronicle:resolve:*` rows anchored at the path), or they would stand on them forever; a node still
// backed by a live row of an in-scope file stays.
func (g *Graph) RetireOutOfScopeFiles(domainKey, headSHA string, files []string) (int, error) {
	if len(files) == 0 {
		return 0, nil
	}
	revID, _, err := g.store.ClaimRevision(store.RevisionClaim{
		DomainKey:   domainKey,
		AfterSHA:    headSHA,
		TriggerKind: "git_hook",
		Mode:        "incremental",
		Metadata:    `{"kind":"refresh"}`,
		Merge:       map[string]any{"refresh": map[string]any{"noop": false}},
	})
	if err != nil {
		return 0, fmt.Errorf("%s: claim revision: %w", CodeStructuralOutOfScope, err)
	}
	return g.RetireOutOfScopeFilesAt(domainKey, revID, files)
}

// RetireOutOfScopeFilesAt is RetireOutOfScopeFiles on a revision the caller already holds (the full scan
// claims its own).
func (g *Graph) RetireOutOfScopeFilesAt(domainKey string, revID int64, files []string) (int, error) {
	if len(files) == 0 {
		return 0, nil
	}
	files = append([]string(nil), files...)
	sort.Strings(files)
	// The nodes the domain keeps for each path, to say which of them the retirement took.
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
	if err != nil {
		return 0, fmt.Errorf("%s: list nodes: %w", CodeStructuralOutOfScope, err)
	}
	gone := map[string]bool{}
	for _, f := range files {
		gone[f] = true
	}
	var ofFiles []store.NodeRow
	for _, n := range nodes {
		if n.FilePath != "" && gone[n.FilePath] && n.Status == "active" {
			ofFiles = append(ofFiles, n)
		}
	}
	for _, file := range files {
		for _, ex := range CodeReaderExtractors {
			if _, err := g.store.SupersedeEvidenceOfDomainFile(domainKey, file, ex, revID, "outside the domain's scan scope"); err != nil {
				return 0, fmt.Errorf("%s: supersede %s: %w", CodeStructuralOutOfScope, file, err)
			}
		}
		if _, err := g.store.SupersedeResolverRowsOfDomainFile(domainKey, file, revID, "outside the domain's scan scope"); err != nil {
			return 0, fmt.Errorf("%s: supersede creation rows of %s: %w", CodeStructuralOutOfScope, file, err)
		}
		if err := g.store.DeleteStructuralHash(domainKey, file); err != nil {
			return 0, fmt.Errorf("%s: forget hash of %s: %w", CodeStructuralOutOfScope, file, err)
		}
		if err := g.store.DeleteStructuralExtraction(domainKey, file); err != nil {
			return 0, fmt.Errorf("%s: forget reading of %s: %w", CodeStructuralOutOfScope, file, err)
		}
		g.noteStructuralGone(file, CodeStructuralOutOfScope, "the domain's scan scope excludes the file")
	}
	for _, ex := range CodeReaderExtractors {
		if err := g.store.DeleteCoverageOf(domainKey, ex, files); err != nil {
			return 0, fmt.Errorf("%s: forget coverage: %w", CodeStructuralOutOfScope, err)
		}
	}
	if _, _, err := g.store.RetireUnbackedByFiles(domainKey, files, revID); err != nil {
		return 0, fmt.Errorf("%s: retire unbacked facts: %w", CodeStructuralOutOfScope, err)
	}
	for _, n := range ofFiles {
		now, err := g.store.GetNodeByKey(n.NodeKey)
		if err != nil || now == nil || now.Status == "active" {
			continue
		}
		g.note(Disposition{Stage: StageResolve, File: n.FilePath, Kind: "node", Outcome: OutcomeDropped,
			Code: CodeStructuralOutOfScope, Result: n.NodeKey,
			Detail: n.NodeKey + ": nothing in the domain's scan scope backs the node of a file the scope excludes"})
	}
	if err := g.closeEdgesOfRetiredNodes(ofFiles); err != nil {
		return 0, fmt.Errorf("%s: close edges of retired nodes: %w", CodeStructuralOutOfScope, err)
	}
	if err := g.retireOrphanReferencedEntities(domainKey, revID); err != nil {
		return 0, fmt.Errorf("%s: retire orphan entities: %w", CodeStructuralOutOfScope, err)
	}
	return len(files), nil
}

// closeEdgesOfRetiredNodes leaves no active edge whose from-node the retirement took. An edge whose channel
// name came from configuration (a producer reading `_cfg["Kafka:Topics:Orders"]`) holds only the
// configuration-value row the producer's own reading wrote, anchored at the configuration file: the file
// supersede above never reaches it, so both ends would go stale while the edge stays active. Such an edge,
// with no other live observation behind it, is closed with its configuration rows (one ledger row each).
func (g *Graph) closeEdgesOfRetiredNodes(of []store.NodeRow) error {
	for _, n := range of {
		now, err := g.store.GetNodeByKey(n.NodeKey)
		if err != nil || now == nil || now.Status == "active" {
			continue
		}
		edges, err := g.store.ListEdges(store.EdgeFilter{FromNodeID: n.NodeID})
		if err != nil {
			return err
		}
		for _, e := range edges {
			if !e.Active {
				continue
			}
			rows, err := g.store.ListEvidenceByEdge(e.EdgeID)
			if err != nil {
				return err
			}
			var configRows []store.EvidenceRow
			backed := false
			for _, ev := range rows {
				if !fileNodeLiveEvidence(ev) || ev.EvidencePolarity == "negative" || !store.IsObservationRow(ev) {
					continue
				}
				if ev.ASTRule == store.ConfigValueRule {
					configRows = append(configRows, ev)
				} else {
					backed = true
				}
			}
			if backed {
				continue
			}
			if err := g.store.DeactivateEdge(e.EdgeID, "the from-node left the domain's scan scope"); err != nil {
				return err
			}
			for _, ev := range configRows {
				g.note(Disposition{Stage: StageResolve, File: ev.FilePath, Kind: "evidence", Outcome: OutcomeDropped,
					Code: CodeStructuralOutOfScope, Result: e.EdgeKey,
					Detail: e.EdgeKey + ": the configuration value of an edge that leaves " + n.NodeKey + ", a node of a file the scope excludes"})
			}
			if len(configRows) == 0 {
				g.note(Disposition{Stage: StageResolve, File: n.FilePath, Kind: "edge", Outcome: OutcomeDropped,
					Code: CodeStructuralOutOfScope, Result: e.EdgeKey,
					Detail: e.EdgeKey + ": no evidence stands behind an edge that leaves " + n.NodeKey + ", a node of a file the scope excludes"})
			}
		}
	}
	return nil
}
