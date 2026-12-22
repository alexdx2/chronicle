package store

import "fmt"

// domainEvidenceOwner is the predicate for the facts of ONE domain: a node of the domain, or an edge that
// leaves a node of the domain. Args: domainKey twice.
const domainEvidenceOwner = `(e.node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key = ?)
		  OR e.edge_id IN (SELECT de.edge_id FROM graph_edges de JOIN graph_nodes dn ON dn.node_id = de.from_node_id WHERE dn.domain_key = ?))`

// LiveEvidencePathsOfDomain lists the distinct file paths of the live (valid or revalidated) rows the named
// extractors wrote for ONE domain (its nodes, and edges leaving its nodes). Configuration-value rows are left
// out: they cite a configuration file for a fact another file's reading stated.
func (s *Store) LiveEvidencePathsOfDomain(domainKey string, extractorIDs []string) ([]string, error) {
	return s.evidencePathsOfDomain(domainKey, extractorIDs, "'valid','revalidated'", "LiveEvidencePathsOfDomain")
}

// UnclosedEvidencePathsOfDomain is LiveEvidencePathsOfDomain including stale rows, so a phase that runs
// after refresh phase 1 stale-marked a changed or deleted manifest still sees and supersedes its rows.
func (s *Store) UnclosedEvidencePathsOfDomain(domainKey string, extractorIDs []string) ([]string, error) {
	return s.evidencePathsOfDomain(domainKey, extractorIDs, "'valid','revalidated','stale'", "UnclosedEvidencePathsOfDomain")
}

func (s *Store) evidencePathsOfDomain(domainKey string, extractorIDs []string, statuses, label string) ([]string, error) {
	if len(extractorIDs) == 0 {
		return nil, nil
	}
	args := []any{domainKey, domainKey}
	for _, id := range extractorIDs {
		args = append(args, id)
	}
	rows, err := s.db.Query(`SELECT DISTINCT e.file_path FROM graph_evidence e
		WHERE COALESCE(e.file_path,'') <> '' AND e.evidence_status IN (`+statuses+`)
		  AND COALESCE(e.ast_rule,'') <> '`+ConfigValueRule+`'
		  AND `+domainEvidenceOwner+`
		  AND e.extractor_id IN (`+placeholderList(len(extractorIDs))+`)
		ORDER BY e.file_path`, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("%s scan: %w", label, err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LiveEvidenceOfDomainPath lists the live rows of the named extractors at one file path for ONE domain (same
// scope as LiveEvidencePathsOfDomain), oldest first.
func (s *Store) LiveEvidenceOfDomainPath(domainKey, filePath string, extractorIDs []string) ([]EvidenceRow, error) {
	if len(extractorIDs) == 0 {
		return nil, nil
	}
	args := []any{filePath, domainKey, domainKey}
	for _, id := range extractorIDs {
		args = append(args, id)
	}
	return s.queryEvidenceArgs(`e.file_path = ? AND e.evidence_status IN ('valid','revalidated')
		AND COALESCE(e.ast_rule,'') <> '`+ConfigValueRule+`'
		AND `+domainEvidenceOwner+`
		AND e.extractor_id IN (`+placeholderList(len(extractorIDs))+`)`, args...)
}
