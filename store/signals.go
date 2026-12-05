package store

import (
	"fmt"
	"strings"
)

// SignalExtractorIDs are the extractor ids of the signal pipeline (the
// post-pass chain of a scan's finalize: complexity, git churn and co-change,
// test links, near-duplicates). A signal row describes a node or an edge that
// is there; it is not evidence that the thing exists. This is the one list:
// the retire step (RetireUnbackedByFiles) does not count these rows as live
// backing, and the snapshot leaves the same names out of the committed graph.
var SignalExtractorIDs = []string{
	"complexity-ast",
	"complexity-smells",
	"complexity-graph",
	"churn-git",
	"coupling-git",
	"test-link",
	"similarity-minhash",
}

// IsSignalExtractor reports whether extractorID is one of the signal
// pipeline's.
func IsSignalExtractor(extractorID string) bool {
	for _, id := range SignalExtractorIDs {
		if id == extractorID {
			return true
		}
	}
	return false
}

// CertifiedSourceKind is the source_kind of a human certification or rejection
// (written only by graph.CertifyTarget). Such a row is a label a reviewer put
// on a fact, never an observation of it: every reader that asks "is there
// evidence that this is in the code" must skip it (IsObservationRow /
// notCertifiedSQL).
const CertifiedSourceKind = "certified"

// IsObservationRow reports whether an evidence row can count as an
// observation: false for a certification or rejection label.
func IsObservationRow(e EvidenceRow) bool {
	return e.SourceKind != CertifiedSourceKind
}

// notCertifiedSQL holds for every evidence row that is not a certification
// label (the SQL twin of IsObservationRow).
func notCertifiedSQL(alias string) string {
	return "COALESCE(" + alias + ".source_kind,'') <> '" + CertifiedSourceKind + "'"
}

// notSignalSQL holds for every evidence row that is not a signal row.
func notSignalSQL(alias string) string {
	quoted := make([]string, len(SignalExtractorIDs))
	for i, id := range SignalExtractorIDs {
		quoted[i] = "'" + id + "'"
	}
	return "COALESCE(" + alias + ".extractor_id,'') NOT IN (" + strings.Join(quoted, ",") + ")"
}

// RetiredNodeIDs returns the nodes of a domain that are retired — the one
// definition, for every reader that must not show what is no longer there (a
// view above all).
//
// A node is retired when its status is stale, no active edge touches it, and
// none of its own evidence rows still stands. A row stands while it is valid
// or revalidated, or stale: stale is "awaiting re-verification" (the file
// changed, a scan did not see the node — MarkStaleNodes), and the verifier's
// verdict on a standing row is shown, not hidden. The retire step
// (RetireUnbackedByFiles, RetireNode) withdraws the rows of the node it
// retires (superseded), so what it retired has none. A signal row (see
// SignalExtractorIDs) describes a node and never makes one stand.
//
// A stale node that is not in this set is drawn with its provenance signal.
func (s *Store) RetiredNodeIDs(domainKey string) (map[int64]bool, error) {
	rows, err := s.db.Query(`
		SELECT n.node_id FROM graph_nodes n
		WHERE n.domain_key = ? AND n.status = 'stale'
		  AND (n.valid_to_revision_id IS NULL OR n.valid_to_revision_id = 0)
		  AND NOT EXISTS (SELECT 1 FROM graph_edges e
		      WHERE e.active = 1 AND (e.from_node_id = n.node_id OR e.to_node_id = n.node_id))
		  AND NOT EXISTS (SELECT 1 FROM graph_evidence v
		      WHERE v.node_id = n.node_id AND v.evidence_polarity = 'positive'
		        AND v.evidence_status IN ('valid','revalidated','stale')
		        AND `+notSignalSQL("v")+` AND `+notCertifiedSQL("v")+`)`, domainKey)
	if err != nil {
		return nil, fmt.Errorf("RetiredNodeIDs: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("RetiredNodeIDs scan: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
