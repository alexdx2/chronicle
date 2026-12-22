package graph

import (
	"fmt"
	"path/filepath"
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
	}
	return out, nil
}
