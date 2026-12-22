package graph

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
)

const foldedFileAlias = "folded_file_key"

type filePathMatch struct {
	file       string
	candidates []string
	exists     bool
}

// matchSourcePath uses exact repository paths only. Import lookup can prefer a
// candidate, but repairing a stored identity requires exactly one match.
func (g *Graph) matchSourcePath(path string) filePathMatch {
	if g.fileTypes != nil {
		if m, ok := g.fileTypes.paths[path]; ok {
			return m
		}
	}
	m := g.findSourcePath(path)
	if g.fileTypes != nil && g.fileTypes.paths != nil {
		g.fileTypes.paths[path] = m
	}
	return m
}

func (g *Graph) findSourcePath(path string) filePathMatch {
	if !filepath.IsLocal(path) {
		return filePathMatch{}
	}
	local := filepath.ToSlash(filepath.Clean(path))
	lx := g.lex()
	exists := func(file string) bool {
		if lx.InSkippedDir(file) {
			return false
		}
		if g.commitBlobs != nil {
			blob, ok := g.commitBlobs(file)
			return ok && blob != ""
		}
		info, err := os.Stat(filepath.Join(ProjectRoot(), filepath.FromSlash(file)))
		return err == nil && info.Mode().IsRegular()
	}
	if exists(local) {
		if lx.SourceExtFile(local) {
			return filePathMatch{file: local, exists: true}
		}
		return filePathMatch{exists: true}
	}

	// A path that already spells a source extension can identify a deleted
	// file. Do not repair it to a new file with a second extension.
	ext := strings.ToLower(filepath.Ext(local))
	if lx.Families.Ext[ext] != "" {
		return filePathMatch{}
	}
	var candidates []string
	for _, suffix := range lx.Imports.PathSuffixes {
		if suffix == "" {
			continue
		}
		candidate := filepath.ToSlash(filepath.Clean(local + suffix))
		if exists(candidate) {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 1 {
		return filePathMatch{file: candidates[0]}
	}
	return filePathMatch{candidates: candidates}
}

func isFileCodeType(nodeType string) bool {
	switch nodeType {
	case "package", "external", "external_system", "endpoint", "topic", "queue":
		return false
	}
	return true
}

type fileNodeCandidate struct {
	node     store.NodeRow
	evidence []store.EvidenceRow
}

func (g *Graph) repairFileNodes(domain string, revisionID int64) error {
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domain, Layer: "code"})
	if err != nil {
		return err
	}
	groups := map[string][]fileNodeCandidate{}
	lx := g.lex()
	for _, n := range nodes {
		if n.DomainKey != domain || n.FilePath == "" || !isFileCodeType(n.NodeType) || (n.Status != "active" && n.Status != "stale") {
			continue
		}
		m := g.matchSourcePath(n.FilePath)
		if m.file != "" {
			groups[m.file] = append(groups[m.file], fileNodeCandidate{node: n})
		} else if n.Status == "active" && !m.exists && !lx.InSkippedDir(n.FilePath) &&
			lx.Families.Ext[strings.ToLower(filepath.Ext(n.FilePath))] == "" {
			code, detail := CodeFilePathMissing, "no source file matches"
			if len(m.candidates) > 1 {
				code, detail = CodeFilePathAmbiguous, strings.Join(m.candidates, ", ")
			}
			// One row per node and stored path across runs: the marker is the path (and the verdict) the
			// last row was written for, so a sweep or a full scan that finds the node as unresolvable as
			// before says nothing, and a changed stored path says it again.
			//
			// The marker is consumed only by a run that reaches this repair AND whose ledger is written to a file
			// (Ledger.Persisted): `scan --full --ledger-out` and the full snapshot build (`scan --out`). The
			// flows that reach the repair with an in-memory ledger only (a plain `scan --full`, `refresh
			// --sweep`, the MCP closing resolve and fold) add the row to that ledger and leave the marker
			// alone, so the first run that keeps its ledger states it. `extract` and `graph restore` never
			// reach the repair.
			//
			marker := "w7:file-path-unresolved:" + n.NodeKey
			seen := code + "|" + n.FilePath
			if got, err := g.store.GetSetting(marker); err == nil && got == seen {
				continue
			}
			g.ledger.AddOnce(Disposition{Stage: StageResolve, File: n.FilePath, Kind: "file_node",
				Code: code, Outcome: OutcomeKept, Result: n.NodeKey, Detail: n.NodeKey + ": " + detail})
			if !g.ledger.Persisted() {
				continue
			}
			if err := g.store.SetSetting(marker, seen); err != nil {
				return fmt.Errorf("%s: remember %s: %w", code, n.NodeKey, err)
			}
		}
	}

	for _, file := range sortedStringKeys(groups) {
		group := groups[file]
		// A stale twin can still have active edges and be revived by resolve.
		// Include it when there is a current representative of its file.
		if !hasActiveFileNode(group) {
			continue
		}
		keep := 0
		if len(group) > 1 {
			for i := range group {
				evs, err := g.store.ListEvidenceByNode(group[i].node.NodeID)
				if err != nil {
					return err
				}
				group[i].evidence = evs
			}
			keep = g.chooseFileNode(domain, file, group)
		}
		keeper := group[keep].node
		if keeper.FilePath != file {
			old := keeper.FilePath
			if err := g.store.RekeyNode(keeper.NodeID, keeper.NodeKey, keeper.NodeKey, file, revisionID); err != nil {
				return err
			}
			keeper.FilePath = file
			g.note(Disposition{Stage: StageResolve, File: file, Kind: "file_node", Outcome: OutcomeRewritten,
				Code: CodeFilePathResolved, Detail: old, Result: keeper.NodeKey})
		}
		for i, dup := range group {
			if i != keep {
				if err := g.foldFileNode(keeper, dup); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func hasActiveFileNode(group []fileNodeCandidate) bool {
	for _, c := range group {
		if c.node.Status == "active" {
			return true
		}
	}
	return false
}

// A current reading chooses the same key as fileKey. With no stated type,
// an unambiguous active node at the conventional key supplies the type. If
// neither decides among twins, prefer live model evidence from this file,
// then any live observation, then the exact path, then lexical key order
// (ListNodes order). A stale twin alone cannot keep an active file stale.
func (g *Graph) chooseFileNode(domain, file string, group []fileNodeCandidate) int {
	stated := g.statedFileNodeType(domain, file)
	if stated != "" {
		key := canonicalNodeKey(g.typedFileKey(domain, file, stated))
		for i, c := range group {
			if c.node.NodeKey == key {
				return i
			}
		}
	} else {
		owner := -1
		for i, c := range group {
			n := c.node
			if n.Status == "active" && (n.NodeKey == canonicalNodeKey(typedNodeKeyFromFile(domain, file, n.NodeType)) ||
				n.NodeKey == canonicalNodeKey(extKeptNodeKey(domain, file, n.NodeType))) {
				if owner >= 0 {
					owner = -1
					break
				}
				owner = i
			}
		}
		if owner >= 0 {
			return owner
		}
	}
	best, bestRank := 0, -1
	for i, c := range group {
		if c.node.Status != "active" {
			continue
		}
		rank := 0
		if c.node.FilePath == file {
			rank = 1
		}
		for _, ev := range c.evidence {
			if !fileNodeLiveEvidence(ev) || ev.EvidencePolarity == "negative" ||
				!store.IsObservationRow(ev) || store.VerificationRefutes(ev.VerificationStatus) {
				continue
			}
			rank = max(rank, 2)
			if ev.ExtractorID == "chronicle-scan" && ev.FilePath == file {
				rank = 3
				break
			}
		}
		if rank > bestRank {
			best, bestRank = i, rank
		}
	}
	return best
}

func fileNodeLiveEvidence(ev store.EvidenceRow) bool {
	return ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated"
}

func (g *Graph) foldFileNode(keeper store.NodeRow, dup fileNodeCandidate) error {
	n := dup.node
	for _, filter := range []store.EdgeFilter{{FromNodeID: n.NodeID}, {ToNodeID: n.NodeID}} {
		edges, err := g.store.ListEdges(filter)
		if err != nil {
			return err
		}
		for _, edge := range edges {
			// A self-edge was already handled by the outgoing query.
			if filter.ToNodeID != 0 && edge.FromNodeID == n.NodeID {
				continue
			}
			if err := g.repointFileEdge(keeper, n.NodeID, edge); err != nil {
				return err
			}
		}
	}

	for _, ev := range dup.evidence {
		if !fileNodeLiveEvidence(ev) || g.matchSourcePath(ev.FilePath).file != keeper.FilePath {
			continue
		}
		ev.EvidenceID, ev.EvidenceUID, ev.NodeID = 0, "", keeper.NodeID
		ev.FilePath = keeper.FilePath
		if _, err := g.store.AddEvidence(ev); err != nil {
			return err
		}
	}
	aliases, err := g.store.ListAliasesByNode(n.NodeID)
	if err != nil {
		return err
	}
	redirect := store.AliasRow{Alias: n.NodeKey, AliasKind: foldedFileAlias, Confidence: 1}
	transferred := append(aliases, redirect)
	if n.Name != "" && n.Name != keeper.Name {
		transferred = append(transferred, store.AliasRow{Alias: n.Name, AliasKind: "name"})
	}
	if err := g.copyFileAliases(keeper.NodeID, transferred); err != nil {
		return err
	}
	for _, alias := range aliases {
		if err := g.store.RemoveAlias(alias.AliasID); err != nil {
			return err
		}
	}

	// A fold changes identity, unlike retiring a file that may come back.
	// Keep the journaled tombstone and old evidence for history. Snapshots drop
	// deleted nodes but carry the keeper's old-key alias through restore.
	if err := g.store.DeleteNode(n.NodeKey); err != nil {
		return err
	}
	if err := g.store.SetNodeStatus(keeper.NodeID, "active"); err != nil {
		return err
	}
	g.note(Disposition{Stage: StageResolve, File: keeper.FilePath, Kind: "file_node", Outcome: OutcomeMerged,
		Code: CodeFileNodeFold, Detail: n.NodeKey, Result: keeper.NodeKey})
	return nil
}

func (g *Graph) repointFileEdge(keeper store.NodeRow, duplicateID int64, edge store.EdgeRow) error {
	var r store.EdgeRepoint
	from, to := edge.FromNodeKey, edge.ToNodeKey
	fromID, toID := edge.FromNodeID, edge.ToNodeID
	if edge.FromNodeID == duplicateID {
		r.NewFromNodeID, r.NewFromNodeKey = keeper.NodeID, keeper.NodeKey
		from, fromID = keeper.NodeKey, keeper.NodeID
	}
	if edge.ToNodeID == duplicateID {
		r.NewToNodeID, r.NewToNodeKey = keeper.NodeID, keeper.NodeKey
		to, toID = keeper.NodeKey, keeper.NodeID
	}
	if fromID == toID {
		// Both ends are now the one file (dup -> keeper, keeper -> dup, or a
		// loop on the duplicate): the relationship is the file's with itself.
		// It is closed with the rows it holds, never left as an active loop.
		if err := g.store.RetireMergedEdge(edge.EdgeID, "merged: both ends are the file "+keeper.FilePath); err != nil {
			return err
		}
		g.note(Disposition{Stage: StageResolve, File: keeper.FilePath, Kind: "file_node", Outcome: OutcomeMerged,
			Code: CodeFileEdgeSelfLoop, Detail: edge.EdgeKey, Result: keeper.NodeKey})
		return nil
	}
	err := g.store.RepointEdge(edge.EdgeID, r)
	if errors.Is(err, store.ErrEdgeKeyConflict) {
		err = g.store.FoldEdgeInto(edge, from+"->"+to+":"+edge.EdgeType)
	}
	return err
}

func (g *Graph) copyFileAliases(nodeID int64, aliases []store.AliasRow) error {
	existing, err := g.store.ListAliasesByNode(nodeID)
	if err != nil {
		return err
	}
	type aliasKey struct{ kind, normalized string }
	seen := map[aliasKey]bool{}
	for _, a := range existing {
		seen[aliasKey{a.AliasKind, a.NormalizedAlias}] = true
	}
	for _, a := range aliases {
		key := aliasKey{a.AliasKind, strings.ToLower(strings.TrimSpace(a.Alias))}
		if seen[key] {
			continue
		}
		a.NodeID = nodeID
		if _, err := g.store.AddAlias(a); err != nil {
			return err
		}
		seen[key] = true
	}
	return nil
}

func (g *Graph) loadFoldedFileKeys() error {
	aliases, err := g.store.ListAliasesByKind(foldedFileAlias)
	if err != nil {
		return err
	}
	g.fileTypes.folded = make(map[string][]int64, len(aliases))
	for _, a := range aliases {
		g.fileTypes.folded[a.Alias] = append(g.fileTypes.folded[a.Alias], a.NodeID)
	}
	return nil
}

// foldedFileNode resolves historical keys to the current node ID. A key
// reused by an active node, or a request for a different file, wins over an
// alias. Aliases on deleted keepers are ignored after a subsequent fold.
func (g *Graph) foldedFileNode(key, file string) *store.NodeRow {
	if g.fileTypes == nil || len(g.fileTypes.folded[key]) == 0 {
		return nil
	}
	if n, err := g.store.GetNodeByKey(key); err == nil && n.Status != "deleted" {
		return nil
	}
	var match *store.NodeRow
	for _, id := range g.fileTypes.folded[key] {
		n, err := g.store.GetNodeByID(id)
		if err != nil || n.Status == "deleted" || (file != "" && n.FilePath != file && n.FilePath != g.matchSourcePath(file).file) {
			continue
		}
		if match != nil && match.NodeID != n.NodeID {
			return nil
		}
		match = n
	}
	return match
}

func (g *Graph) fileReferenceNode(key, file string) *store.NodeRow {
	if n := g.foldedFileNode(key, file); n != nil {
		return n
	}
	if n, err := g.store.GetNodeByKey(key); err == nil && n.Status != "deleted" {
		return n
	}
	return nil
}

func (g *Graph) ensureFoldedFileNode(domain string, revisionID int64, key, file string, keeper *store.NodeRow) (string, error) {
	// A new authoritative reading can really change the file type back.
	// Move the same node ID and its edges, making room if the tombstone
	// still occupies the key. An older reference alone never changes type.
	if file == keeper.FilePath && keeper.Status == "active" {
		typ := g.statedFileNodeType(domain, file)
		if typ != "" && key == canonicalNodeKey(g.typedFileKey(domain, file, typ)) {
			if held, err := g.store.GetNodeByKey(key); err == nil {
				away := fmt.Sprintf("%s/folded/%d", key, held.NodeID)
				err = g.store.RekeyNodeDisplacing(keeper.NodeID, keeper.NodeKey, key, file, revisionID, away)
				if err != nil {
					return "", err
				}
			} else if err := g.store.RekeyNode(keeper.NodeID, keeper.NodeKey, key, file, revisionID); err != nil {
				return "", err
			}
			if err := g.recordFileNodeRekey(keeper.NodeID, keeper.NodeKey, key, file); err != nil {
				return "", err
			}
			g.detResetNameIndex()
			g.retypeImportEdges(keeper.NodeID, revisionID)
			return key, nil
		}
	}
	g.note(Disposition{Stage: StageResolve, File: keeper.FilePath, Kind: "file_node", Outcome: OutcomeRewritten,
		Code: CodeFileNodeRedirect, Detail: key, Result: keeper.NodeKey})
	return keeper.NodeKey, nil
}

// recordFileNodeRekey says a node of a source file now goes by another key and
// writes the ledger row. When the PATH of the key changed (a barrel directory
// node `.../help` that became the node of `.../help/index.ts`), the old key
// becomes an alias of the node too, so a reference that still spells it reaches
// the node, not a new twin. A change of the type alone (a provider that turned
// out to be a controller) is no path change: the old key then names no file and
// stays out of the aliases. Called after the store moved the node, so the alias
// is journaled under the new key.
func (g *Graph) recordFileNodeRekey(nodeID int64, oldKey, newKey, file string) error {
	if oldKey == "" || oldKey == newKey {
		return nil
	}
	if keyPathOf(oldKey) != keyPathOf(newKey) {
		if err := g.copyFileAliases(nodeID, []store.AliasRow{{Alias: oldKey, AliasKind: foldedFileAlias, Confidence: 1}}); err != nil {
			return err
		}
	}
	g.note(Disposition{Stage: StageResolve, File: file, Kind: "file_node", Outcome: OutcomeRewritten,
		Code: CodeFileNodeRekeyed, Detail: oldKey, Result: newKey})
	return nil
}

// keyPathOf is the path part of a code node key: code:<type>:<domain>:<path>.
func keyPathOf(key string) string {
	parts := strings.SplitN(key, ":", 4)
	if len(parts) < 4 {
		return key
	}
	return parts[3]
}

func (g *Graph) redirectFoldedEdgeKey(key string) string {
	if g.fileTypes == nil || len(g.fileTypes.folded) == 0 {
		return key
	}
	from, rest, ok := strings.Cut(key, "->")
	i := strings.LastIndexByte(rest, ':')
	if !ok || i < 0 {
		return key
	}
	to := rest[:i]
	if n := g.foldedFileNode(from, ""); n != nil {
		from = n.NodeKey
	}
	if n := g.foldedFileNode(to, ""); n != nil {
		to = n.NodeKey
	}
	return from + "->" + to + rest[i:]
}
