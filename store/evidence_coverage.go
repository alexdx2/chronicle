package store

import "fmt"

// CoverageReport summarizes the evidence-first acceptance state.
type CoverageReport struct {
	Samples              *int `json:"samples,omitempty"`
	NodesWithoutEvidence int  `json:"nodes_without_evidence"`
	EdgesWithoutEvidence int  `json:"edges_without_evidence"`
	IncompleteEvidence   int  `json:"incomplete_evidence"`
}

// ManifestInfraNodeSQL holds for a node (alias n) that a manifest declared as
// infrastructure (layer infra, stamped with the raw declared type). Such a node
// is a declaration, not an observation, so it can legitimately have no
// evidence row of its own.
const manifestInfraNodeSQL = `(n.layer = 'infra' AND (CASE WHEN json_valid(n.metadata) THEN json_extract(n.metadata,'$.manifest_infra_type') END) IS NOT NULL)`

// EvidenceCoverageReport counts active current-version entities without any
// observation evidence row, and, for the domain, evidence rows missing
// required fields (extractor_id, assertion_kind, source_kind,
// locator-or-reason) or containing malformed metadata. Signal rows are exempt
// from completeness requirements. A certification label is not evidence (see
// IsObservationRow): certifying a fact does not close its gap. Manifest
// infrastructure nodes, which have no evidence rows by design, are not gaps.
func (s *Store) EvidenceCoverageReport(domainKey string) (*CoverageReport, error) {
	rep := &CoverageReport{}
	var nodes, edges, evidence int
	err := s.db.QueryRow(`
		SELECT COUNT(*), COUNT(CASE WHEN NOT EXISTS (SELECT 1 FROM graph_evidence e WHERE e.node_id = n.node_id AND `+notCertifiedSQL("e")+`) THEN 1 END)
		FROM graph_nodes n
		WHERE n.status = 'active' AND n.domain_key = ?
		  AND (n.valid_to_revision_id IS NULL OR n.valid_to_revision_id = 0)
		  AND NOT `+manifestInfraNodeSQL+``,
		domainKey).Scan(&nodes, &rep.NodesWithoutEvidence)
	if err != nil {
		return nil, err
	}
	// An edge belongs to its source node's domain (same convention as
	// domainFromEdgeKey) — count only edges in the requested domain.
	err = s.db.QueryRow(`
		SELECT COUNT(*), COUNT(CASE WHEN NOT EXISTS (SELECT 1 FROM graph_evidence e WHERE e.edge_id = ed.edge_id AND `+notCertifiedSQL("e")+`) THEN 1 END)
		FROM graph_edges ed
		JOIN graph_nodes n ON ed.from_node_id = n.node_id
		WHERE ed.active = 1
		  AND n.domain_key = ?
		  AND (ed.valid_to_revision_id IS NULL OR ed.valid_to_revision_id = 0)`,
		domainKey).Scan(&edges, &rep.EdgesWithoutEvidence)
	if err != nil {
		return nil, err
	}
	// Standing rows of the domain only (an edge belongs to its source node's
	// domain), written by the scan: a row another writer owns (a surface import,
	// a declaration, the structural phase) is not the scan's to complete, and a
	// withdrawn row (superseded, invalidated) belongs to a fact that is gone.
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	err = s.db.QueryRow(`
		SELECT COUNT(*), COUNT(CASE WHEN (COALESCE(e.extractor_id,'') = ''
		   OR COALESCE(e.source_kind,'') = ''
		   OR COALESCE(e.assertion_kind,'') = ''
		   OR CASE WHEN json_valid(e.metadata) THEN
		       COALESCE(e.locator,'') = '' AND COALESCE(e.file_path,'') = ''
		       AND COALESCE(json_extract(e.metadata,'$.no_locator_reason'),'') = ''
		       ELSE 1 END) THEN 1 END)
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
		WHERE COALESCE(n.domain_key, en.domain_key) = ?
		  AND e.evidence_status IN ('valid','revalidated','stale')
		  AND `+notSignalSQL("e")+skipOwned,
		append([]any{domainKey}, ownedArgs...)...).Scan(&evidence, &rep.IncompleteEvidence)
	if err != nil {
		return nil, err
	}
	samples := nodes + edges + evidence
	rep.Samples = &samples
	return rep, nil
}

// BackingFilePaths lists, for one domain, the files its live facts rest on: the
// file of every active node, and the file of every evidence row (valid,
// revalidated or stale; a certification label has none) on an active node or
// on an active edge whose source node is in the domain. A retired fact's rows
// are withdrawn, so its file is not listed for it.
func (s *Store) BackingFilePaths(domainKey string) (map[string]bool, error) {
	return s.BackingFilePathsExcept(domainKey)
}

// BackingFilePathsExcept is BackingFilePaths without the evidence rows of the named extractors: a file
// that only those extractors stand behind is not listed. (A node's own file is always listed.)
func (s *Store) BackingFilePathsExcept(domainKey string, extractorIDs ...string) (map[string]bool, error) {
	skip, skipArgs := "", []any(nil)
	if len(extractorIDs) > 0 {
		skip = ` AND e.extractor_id NOT IN (` + placeholderList(len(extractorIDs)) + `)`
		for _, id := range extractorIDs {
			skipArgs = append(skipArgs, id)
		}
	}
	args := []any{domainKey, domainKey}
	args = append(args, skipArgs...)
	args = append(args, domainKey)
	args = append(args, skipArgs...)
	rows, err := s.db.Query(`
		SELECT n.file_path FROM graph_nodes n
		WHERE n.domain_key = ? AND n.status = 'active' AND COALESCE(n.file_path,'') <> ''
		UNION
		SELECT e.file_path FROM graph_evidence e
		JOIN graph_nodes n ON n.node_id = e.node_id
		WHERE n.domain_key = ? AND n.status IN ('active','stale') AND COALESCE(e.file_path,'') <> ''
		  AND e.evidence_status IN ('valid','revalidated','stale') AND `+notCertifiedSQL("e")+skip+`
		UNION
		SELECT e.file_path FROM graph_evidence e
		JOIN graph_edges ed ON ed.edge_id = e.edge_id
		JOIN graph_nodes n ON n.node_id = ed.from_node_id
		WHERE n.domain_key = ? AND ed.active = 1 AND COALESCE(e.file_path,'') <> ''
		  AND e.evidence_status IN ('valid','revalidated','stale') AND `+notCertifiedSQL("e")+skip,
		args...)
	if err != nil {
		return nil, fmt.Errorf("BackingFilePaths: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("BackingFilePaths scan: %w", err)
		}
		out[p] = true
	}
	return out, rows.Err()
}

// CountStaleEvidenceOfLiveFacts counts the stale evidence rows (their file
// changed and nothing read it again) that still belong to a live fact: an
// active or stale-but-not-retired node, or an active edge, of the domain. Rows
// of a deactivated edge or a retired node are not counted, and neither are rows
// another writer owns (see CountCodeEvidenceByStatus), signal rows and
// certification labels.
func (s *Store) CountStaleEvidenceOfLiveFacts(domainKey string) (int, error) {
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(*) FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
		WHERE e.evidence_status = 'stale'
		  AND COALESCE(n.domain_key, en.domain_key) = ?
		  AND (n.status IN ('active','stale') OR ed.active = 1)
		  AND e.evidence_polarity = 'positive'
		  AND `+notSignalSQL("e")+` AND `+notCertifiedSQL("e")+skipOwned,
		append([]any{domainKey}, ownedArgs...)...).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("CountStaleEvidenceOfLiveFacts: %w", err)
	}
	return n, nil
}
