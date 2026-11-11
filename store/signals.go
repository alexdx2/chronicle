package store

import "strings"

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

// notSignalSQL holds for every evidence row that is not a signal row.
func notSignalSQL(alias string) string {
	quoted := make([]string, len(SignalExtractorIDs))
	for i, id := range SignalExtractorIDs {
		quoted[i] = "'" + id + "'"
	}
	return "COALESCE(" + alias + ".extractor_id,'') NOT IN (" + strings.Join(quoted, ",") + ")"
}
