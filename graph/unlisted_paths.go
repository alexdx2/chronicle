package graph

import (
	"fmt"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/store"
)

// UnlistedCodeReaderPaths are the paths of the domain's live code-reader evidence (CodeReaderExtractors) that the
// commit does not carry: a file deleted in a commit before the snapshot's has no coverage row any more, and the
// rows of its earlier readings stayed, so no retirement that starts from coverage ever sees them. The paths go the
// way every deleted file goes (the three flows: refresh --sweep, scan --full, the incremental snapshot build).
//
// Left out: a path the commit carries, a path that resolves to one real file (the extension-less legacy path of a
// file that exists, which RepairEvidencePathsAtHead handles and which is never "deleted"), and a path in a
// skipped directory (those have their own handling). blobOf says whether the commit carries a path.
func (g *Graph) UnlistedCodeReaderPaths(domainKey string, blobOf func(string) (string, bool)) ([]string, error) {
	rows, err := g.store.LiveEvidencePathsOfDomain(domainKey, CodeReaderExtractors)
	if err != nil {
		return nil, fmt.Errorf("unlisted paths: %w", err)
	}
	probe := *g
	probe.commitBlobs = blobOf
	defer probe.fileTypesBegin(false, false)()
	lx := g.lex()
	var out []string
	gone := map[string]bool{}
	for _, p := range rows {
		if filepath.IsLocal(p) {
			if lx.InSkippedDir(p) {
				continue
			}
			if _, ok := blobOf(p); ok {
				continue
			}
			if m := probe.matchSourcePath(p); m.exists || m.file != "" {
				continue
			}
		}
		out = append(out, p)
		gone[p] = true
	}
	named, err := probe.unlistedNamedPaths(domainKey, blobOf, gone)
	if err != nil {
		return nil, err
	}
	return append(out, named...), nil
}

// ensureNodeExtractor writes the row that says "a fact named this node", at the path the fact spelled.
const ensureNodeExtractor = "chronicle:resolve:ensure_node"

// unlistedNamedPaths are the paths at which only a naming row stands (ensureNodeExtractor, usually the
// extension-less spelling of an import) and at which no file of the commit is: the component was deleted, its own
// rows went with it, and the naming row alone kept its node active.
//
// A naming row is weaker than a reading: the path it spells may be one no commit ever carries (a generated client,
// an ignored file) that live code still imports. So the path counts as gone only when every node named there is a
// file of the code layer at that very path, and no live edge row of a file that is not gone touches it. An
// ambiguous spelling (two files of the commit match) is not gone either.
func (g *Graph) unlistedNamedPaths(domainKey string, blobOf func(string) (string, bool), gone map[string]bool) ([]string, error) {
	naming := []string{ensureNodeExtractor}
	rows, err := g.store.LiveEvidencePathsOfDomain(domainKey, naming)
	if err != nil {
		return nil, fmt.Errorf("unlisted named paths: %w", err)
	}
	lx := g.lex()
	r := storeTrustReader{g.store}
	var out []string
	for _, p := range rows {
		if gone[p] || !filepath.IsLocal(p) || lx.InSkippedDir(p) {
			continue
		}
		if _, ok := blobOf(p); ok {
			continue
		}
		if m := g.matchSourcePath(p); m.exists || m.file != "" || len(m.candidates) > 0 {
			continue
		}
		evs, err := g.store.LiveEvidenceOfDomainPath(domainKey, p, naming)
		if err != nil {
			return nil, fmt.Errorf("unlisted named paths: %s: %w", p, err)
		}
		dead := len(evs) > 0
		for _, ev := range evs {
			if ev.TargetKind != "node" {
				dead = false
				break
			}
			n, err := g.store.GetNodeByID(ev.NodeID)
			if err != nil {
				return nil, fmt.Errorf("unlisted named paths: %s: %w", p, err)
			}
			if n.Layer != "code" || !isFileCodeType(n.NodeType) || n.FilePath != p ||
				nodeHasLiveEdge(n.NodeID, goneAwareReader{r, gone}) {
				dead = false
				break
			}
		}
		if dead {
			out = append(out, p)
		}
	}
	return out, nil
}

// goneAwareReader reads edge evidence without the rows of files already known to be gone.
type goneAwareReader struct {
	trustReader
	gone map[string]bool
}

func (r goneAwareReader) edgeEvidence(edgeID int64) ([]store.EvidenceRow, error) {
	evs, err := r.trustReader.edgeEvidence(edgeID)
	if err != nil {
		return nil, err
	}
	var kept []store.EvidenceRow
	for _, ev := range evs {
		if !r.gone[ev.FilePath] {
			kept = append(kept, ev)
		}
	}
	return kept, nil
}
