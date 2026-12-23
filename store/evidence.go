package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// EvidenceRow represents a row in graph_evidence.
type EvidenceRow struct {
	EvidenceID              int64   `json:"evidence_id"`
	TargetKind              string  `json:"target_kind"`
	NodeID                  int64   `json:"node_id,omitempty"`
	EdgeID                  int64   `json:"edge_id,omitempty"`
	SourceKind              string  `json:"source_kind"`
	RepoName                string  `json:"repo_name,omitempty"`
	FilePath                string  `json:"file_path,omitempty"`
	LineStart               int     `json:"line_start,omitempty"`
	LineEnd                 int     `json:"line_end,omitempty"`
	ColumnStart             int     `json:"column_start,omitempty"`
	ColumnEnd               int     `json:"column_end,omitempty"`
	Locator                 string  `json:"locator,omitempty"`
	ExtractorID             string  `json:"extractor_id"`
	ExtractorVersion        string  `json:"extractor_version"`
	ASTRule                 string  `json:"ast_rule,omitempty"`
	SnippetHash             string  `json:"snippet_hash,omitempty"`
	CommitSHA               string  `json:"commit_sha,omitempty"`
	ObservedAt              string  `json:"observed_at"`
	VerifiedAt              string  `json:"verified_at,omitempty"`
	Confidence              float64 `json:"confidence"`
	EvidenceStatus          string  `json:"evidence_status"`
	EvidencePolarity        string  `json:"evidence_polarity"`
	EvidenceUID             string  `json:"evidence_uid,omitempty"`
	ContextID               int64   `json:"context_id,omitempty"`
	ValidFromRevisionID     int64   `json:"valid_from_revision_id,omitempty"`
	ValidToRevisionID       int64   `json:"valid_to_revision_id,omitempty"`
	LastVerifiedRevisionID  int64   `json:"last_verified_revision_id,omitempty"`
	InvalidatedByRevisionID int64   `json:"invalidated_by_revision_id,omitempty"`
	InvalidatedReason       string  `json:"invalidated_reason,omitempty"`
	Metadata                string  `json:"metadata"`
	// BlobSHA is the git blob id of FilePath's content as read from disk at
	// report time (see gitutil.BlobSHA / gitutil.FileBlobSHA) — column
	// blob_sha. Empty when the evidence has no file (synthetic/derived) or the
	// writer did not compute one.
	BlobSHA string `json:"blob_sha,omitempty"`
	// Assertion-based verification fields
	Assertion          string `json:"assertion,omitempty"`
	AssertionKind      string `json:"assertion_kind,omitempty"`
	AssertionVersion   string `json:"assertion_version,omitempty"`
	VerificationStatus string `json:"verification_status,omitempty"`
	VerificationReason string `json:"verification_reason,omitempty"`
}

// setEvidenceModelSQL sets metadata.model on one evidence row, keeping the
// other metadata keys. Args: model, evidence_id.
const setEvidenceModelSQL = `UPDATE graph_evidence
	SET metadata = json_set(CASE WHEN json_valid(metadata) THEN metadata ELSE '{}' END, '$.model', ?)
	WHERE evidence_id = ?`

// metadataModel reads the "model" key of an evidence metadata object.
func metadataModel(metadata string) string {
	if metadata == "" || metadata == "{}" {
		return ""
	}
	var m struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal([]byte(metadata), &m)
	return m.Model
}

// addEvidenceDedupLookup returns a target-specific dedup SELECT so SQLite
// uses idx_graph_evidence_node or idx_graph_evidence_edge instead of a full
// table scan.
func addEvidenceDedupLookup(targetKind string) string {
	targetFilter := "target_kind = ? AND edge_id = ? AND (node_id IS NULL OR node_id = 0)"
	if targetKind == "node" {
		targetFilter = "target_kind = ? AND node_id = ? AND (edge_id IS NULL OR edge_id = 0)"
	}
	return `
		SELECT evidence_id FROM graph_evidence
		WHERE ` + targetFilter + `
		  AND source_kind = ?
		  AND COALESCE(repo_name,'') = ?
		  AND COALESCE(file_path,'') = ?
		  AND COALESCE(line_start,0) = ?
		  AND extractor_id = ?
		  AND evidence_polarity = ?
		LIMIT 1
	`
}

// AddEvidence deduplicates by (target_kind, node_id/edge_id, source_kind, repo_name, file_path,
// line_start, extractor_id). If a match is found, updates observed_at/confidence/commit_sha/
// extractor_version. Otherwise inserts.
func (s *Store) AddEvidence(e EvidenceRow) (int64, error) {
	e.Metadata = defaultStr(e.Metadata, "{}")
	var nodeID, edgeID *int64
	if e.TargetKind == "node" {
		nodeID = &e.NodeID
	} else {
		edgeID = &e.EdgeID
	}

	// Check for duplicate (polarity is part of dedup key — negative evidence is separate from positive).
	polarity := e.EvidencePolarity
	if polarity == "" {
		polarity = "positive"
	}

	// Resolve owner key + stable evidence identity + domain for journaling.
	// A missing owner is an integrity bug: evidence pointing at a nonexistent
	// node/edge would journal an event with an empty owner_key, which then
	// hard-fails replay on another machine — fail loud here instead. (Callers
	// always pass a real id: zero ids match no row and fail the same way.)
	ownerKey := ""
	if e.TargetKind == "node" {
		if err := s.db.QueryRow(`SELECT node_key FROM graph_nodes WHERE node_id = ?`, e.NodeID).Scan(&ownerKey); err != nil || ownerKey == "" {
			return 0, fmt.Errorf("AddEvidence: owner node %d not found (err=%v)", e.NodeID, err)
		}
	} else {
		if err := s.db.QueryRow(`SELECT edge_key FROM graph_edges WHERE edge_id = ?`, e.EdgeID).Scan(&ownerKey); err != nil || ownerKey == "" {
			return 0, fmt.Errorf("AddEvidence: owner edge %d not found (err=%v)", e.EdgeID, err)
		}
	}
	evKey := EvidenceKey(e.TargetKind, ownerKey, e.SourceKind, e.RepoName, e.FilePath, e.LineStart, e.ExtractorID, polarity)
	domain := DomainFromNodeKey(ownerKey)
	if e.TargetKind == "edge" {
		domain = domainFromEdgeKey(ownerKey)
	}

	// Split node vs edge target predicate so SQLite uses idx_graph_evidence_node
	// or idx_graph_evidence_edge instead of defeating both with COALESCE().
	targetID := e.EdgeID
	if e.TargetKind == "node" {
		targetID = e.NodeID
	}
	var existingID int64
	err := s.db.QueryRow(addEvidenceDedupLookup(e.TargetKind),
		e.TargetKind, targetID,
		e.SourceKind,
		e.RepoName, e.FilePath, e.LineStart,
		e.ExtractorID,
		polarity,
	).Scan(&existingID)

	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("AddEvidence dedup lookup: %w", err)
	}

	if err == nil {
		// Update existing — return to valid (revalidation is an event, not a state).
		newStatus := "valid"
		var oldStatus, existingUID string
		s.db.QueryRow("SELECT evidence_status, COALESCE(evidence_uid,'') FROM graph_evidence WHERE evidence_id=?", existingID).Scan(&oldStatus, &existingUID)
		_ = oldStatus // stale → valid on re-observation
		if existingUID != "" {
			evKey = existingUID // respect a caller-supplied uid already on the row
		}

		// Re-observation refreshes the claim itself, not just its status:
		// changing metrics (churn, complexity) re-assert every scan, and a
		// frozen assertion would make later mechanical re-verification compare
		// stale claims against fresh source. Assertion/verification fields
		// update only when the caller supplied them (COALESCE keeps old values
		// for status-only touches).
		const updQ = `
			UPDATE graph_evidence
			SET observed_at=strftime('%Y-%m-%dT%H:%M:%SZ','now'),
			    confidence=?,
			    commit_sha=?,
			    extractor_version=?,
			    evidence_status=?,
			    last_verified_revision_id=?,
			    blob_sha=?,
			    assertion=COALESCE(?, assertion),
			    assertion_kind=COALESCE(?, assertion_kind),
			    line_end=COALESCE(?, line_end),
			    verification_status=COALESCE(?, verification_status),
			    verification_reason=COALESCE(?, verification_reason),
			    evidence_uid=COALESCE(evidence_uid, ?)
			WHERE evidence_id=?
		`
		_, err = s.db.Exec(updQ, e.Confidence, nullableStr(e.CommitSHA), e.ExtractorVersion,
			newStatus, nullableInt64(e.ValidFromRevisionID), e.BlobSHA,
			nullableStr(e.Assertion), nullableStr(e.AssertionKind),
			nullableInt(e.LineEnd), nullableStr(e.VerificationStatus), nullableStr(e.VerificationReason),
			evKey, existingID)
		if err != nil {
			return 0, fmt.Errorf("AddEvidence update: %w", err)
		}
		fields := map[string]any{"status": "valid", "confidence": e.Confidence}
		// The model that asserts the fact now is the one the row names; the
		// rest of the metadata is left as it is. Journaled with the refresh so
		// a replay lands on the same model.
		if model := metadataModel(e.Metadata); model != "" {
			if _, err := s.db.Exec(setEvidenceModelSQL, model, existingID); err != nil {
				return 0, fmt.Errorf("AddEvidence model refresh: %w", err)
			}
			fields["model"] = model
		}
		if e.Assertion != "" {
			fields["assertion"] = e.Assertion
		}
		if e.LineEnd != 0 {
			fields["line_end"] = e.LineEnd
		}
		if e.VerificationStatus != "" {
			fields["verification_status"] = e.VerificationStatus
			fields["verification_reason"] = e.VerificationReason
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain, RevisionID: e.ValidFromRevisionID,
			Kind: EvEvidenceStatus, Key: evKey, OwnerKey: ownerKey,
			Fields: fields,
		}); err != nil {
			return 0, err
		}
		return existingID, nil
	}

	// Insert new.
	status := e.EvidenceStatus
	if status == "" {
		status = "valid"
	}

	assertionKind := e.AssertionKind
	if assertionKind == "" {
		assertionKind = ""
	}
	assertionVersion := e.AssertionVersion
	if assertionVersion == "" {
		assertionVersion = "v1"
	}
	assertion := e.Assertion
	if assertion == "" {
		assertion = "{}"
	}
	uid := e.EvidenceUID
	if uid == "" {
		uid = evKey
	}

	const insQ = `
		INSERT INTO graph_evidence
		  (target_kind, node_id, edge_id, source_kind, repo_name, file_path,
		   line_start, line_end, column_start, column_end, locator,
		   extractor_id, extractor_version, ast_rule, snippet_hash, commit_sha,
		   confidence, evidence_status, evidence_polarity,
		   valid_from_revision_id, last_verified_revision_id,
		   context_id, evidence_uid,
		   assertion, assertion_kind, assertion_version,
		   verification_status, verification_reason,
		   metadata, blob_sha)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`
	res, err := s.db.Exec(insQ,
		e.TargetKind, nodeID, edgeID,
		e.SourceKind,
		nullableStr(e.RepoName), nullableStr(e.FilePath),
		nullableInt(e.LineStart), nullableInt(e.LineEnd),
		nullableInt(e.ColumnStart), nullableInt(e.ColumnEnd),
		nullableStr(e.Locator),
		e.ExtractorID, e.ExtractorVersion,
		nullableStr(e.ASTRule), nullableStr(e.SnippetHash), nullableStr(e.CommitSHA),
		e.Confidence, status, polarity,
		nullableInt64(e.ValidFromRevisionID), nullableInt64(e.ValidFromRevisionID),
		nullableInt64(e.ContextID), nullableStr(uid),
		assertion, assertionKind, assertionVersion,
		defaultStr(e.VerificationStatus, "unverified"), defaultStr(e.VerificationReason, ""),
		e.Metadata, e.BlobSHA,
	)
	if err != nil {
		return 0, fmt.Errorf("AddEvidence insert: %w", err)
	}
	id, _ := res.LastInsertId()
	e.EvidencePolarity, e.Assertion, e.AssertionKind, e.EvidenceStatus = polarity, assertion, assertionKind, status
	evFields := evidenceEventFields(e)
	if err := s.appendEvent(journalEvent{
		DomainKey: domain, RevisionID: e.ValidFromRevisionID,
		Kind: EvEvidenceAdd, Key: uid, OwnerKey: ownerKey,
		Fields: evFields,
	}); err != nil {
		return 0, err
	}
	return id, nil
}

// InsertEvidenceBatch inserts rows with no dedup lookup, in one transaction —
// safe only when the caller guarantees no duplicates exist against the
// destination table. snapshot.Load is exactly that caller: it always builds a
// brand-new, empty store from an already-deduplicated snapshot (FromStore
// reads already-deduped evidence out of a live store, so two entries in one
// exported snapshot can never collide on AddEvidence's own dedup tuple), so
// there is nothing pre-existing to dedupe against in the first place.
//
// AddEvidence's dedup lookup (`COALESCE(node_id, 0) = COALESCE(?, 0)`, etc.)
// is not sargable against any index — confirmed with EXPLAIN QUERY PLAN, it
// is a full graph_evidence table scan regardless of table size — so calling
// AddEvidence once per row makes bulk-loading N evidence rows O(N^2). This
// performs exactly AddEvidence's own "not found" branch (same column list,
// same value defaulting, same evidence_uid and journal-event behavior) via
// insertEvidenceNoDedup, just without the SELECT that makes that branch
// expensive at volume, batched into one transaction the way CopyLocalState
// (store/journal_rebuild.go) batches its own bulk copy: refuse a
// transaction-scoped receiver, begin one transaction, commit once at the end.
//
// This is deliberately narrow — a fix for AddEvidence's shared dedup query
// itself (e.g. an index matching its COALESCE expressions, or reusing the
// existing evidence_uid/idx_evidence_uid index instead of re-deriving the
// dedup tuple column-by-column) belongs in AddEvidence, for every caller, not
// here; that fix needs its own backward-compatibility handling (existing rows
// with an empty evidence_uid) and test coverage.
func (s *Store) InsertEvidenceBatch(rows []EvidenceRow) error {
	if s.conn == nil {
		return fmt.Errorf("InsertEvidenceBatch: store is transaction-scoped")
	}
	if len(rows) == 0 {
		return nil
	}

	sqlTx, err := s.conn.Begin()
	if err != nil {
		return fmt.Errorf("InsertEvidenceBatch begin: %w", err)
	}
	tx := &Store{conn: nil, db: newCachedTx(sqlTx), dbPath: s.dbPath, journalActor: s.journalActor, suppressJournal: s.suppressJournal}

	for i, e := range rows {
		if err := tx.insertEvidenceNoDedup(e); err != nil {
			sqlTx.Rollback()
			return fmt.Errorf("InsertEvidenceBatch row %d: %w", i, err)
		}
	}

	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("InsertEvidenceBatch commit: %w", err)
	}
	// Best-effort, matching WithTx: a flush failure must not fail the
	// already-committed batch — journaling is off for every real caller
	// (Load calls SetJournaling(false) first) so this is a cheap no-op there.
	if _, ferr := s.FlushJournal(); ferr != nil {
		fmt.Fprintf(os.Stderr, "chronicle: journal flush failed (events retained in outbox): %v\n", ferr)
	}
	return nil
}

// insertEvidenceNoDedup performs exactly AddEvidence's "insert new" branch —
// same column list, same value defaulting, same evidence_uid and journal-
// event behavior — without AddEvidence's preceding dedup SELECT. One call per
// row inside InsertEvidenceBatch's transaction.
func (s *Store) insertEvidenceNoDedup(e EvidenceRow) error {
	e.Metadata = defaultStr(e.Metadata, "{}")
	var nodeID, edgeID *int64
	if e.TargetKind == "node" {
		nodeID = &e.NodeID
	} else {
		edgeID = &e.EdgeID
	}

	polarity := e.EvidencePolarity
	if polarity == "" {
		polarity = "positive"
	}

	// Same integrity check as AddEvidence: an evidence row pointing at a
	// nonexistent node/edge is a bug, and journaling an event with an empty
	// owner_key would hard-fail replay on another machine — fail loud here
	// instead of inserting it.
	ownerKey := ""
	if e.TargetKind == "node" {
		if err := s.db.QueryRow(`SELECT node_key FROM graph_nodes WHERE node_id = ?`, e.NodeID).Scan(&ownerKey); err != nil || ownerKey == "" {
			return fmt.Errorf("owner node %d not found (err=%v)", e.NodeID, err)
		}
	} else {
		if err := s.db.QueryRow(`SELECT edge_key FROM graph_edges WHERE edge_id = ?`, e.EdgeID).Scan(&ownerKey); err != nil || ownerKey == "" {
			return fmt.Errorf("owner edge %d not found (err=%v)", e.EdgeID, err)
		}
	}
	domain := DomainFromNodeKey(ownerKey)
	if e.TargetKind == "edge" {
		domain = domainFromEdgeKey(ownerKey)
	}

	status := e.EvidenceStatus
	if status == "" {
		status = "valid"
	}
	assertionVersion := e.AssertionVersion
	if assertionVersion == "" {
		assertionVersion = "v1"
	}
	assertion := e.Assertion
	if assertion == "" {
		assertion = "{}"
	}
	uid := e.EvidenceUID
	if uid == "" {
		uid = EvidenceKey(e.TargetKind, ownerKey, e.SourceKind, e.RepoName, e.FilePath, e.LineStart, e.ExtractorID, polarity)
	}

	const insQ = `
		INSERT INTO graph_evidence
		  (target_kind, node_id, edge_id, source_kind, repo_name, file_path,
		   line_start, line_end, column_start, column_end, locator,
		   extractor_id, extractor_version, ast_rule, snippet_hash, commit_sha,
		   confidence, evidence_status, evidence_polarity,
		   valid_from_revision_id, last_verified_revision_id,
		   context_id, evidence_uid,
		   assertion, assertion_kind, assertion_version,
		   verification_status, verification_reason,
		   metadata, blob_sha)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`
	if _, err := s.db.Exec(insQ,
		e.TargetKind, nodeID, edgeID,
		e.SourceKind,
		nullableStr(e.RepoName), nullableStr(e.FilePath),
		nullableInt(e.LineStart), nullableInt(e.LineEnd),
		nullableInt(e.ColumnStart), nullableInt(e.ColumnEnd),
		nullableStr(e.Locator),
		e.ExtractorID, e.ExtractorVersion,
		nullableStr(e.ASTRule), nullableStr(e.SnippetHash), nullableStr(e.CommitSHA),
		e.Confidence, status, polarity,
		nullableInt64(e.ValidFromRevisionID), nullableInt64(e.ValidFromRevisionID),
		nullableInt64(e.ContextID), nullableStr(uid),
		assertion, e.AssertionKind, assertionVersion,
		defaultStr(e.VerificationStatus, "unverified"), defaultStr(e.VerificationReason, ""),
		e.Metadata, e.BlobSHA,
	); err != nil {
		return fmt.Errorf("insert: %w", err)
	}

	e.EvidencePolarity, e.Assertion, e.EvidenceStatus = polarity, assertion, status
	evFields := evidenceEventFields(e)
	return s.appendEvent(journalEvent{
		DomainKey: domain, RevisionID: e.ValidFromRevisionID,
		Kind: EvEvidenceAdd, Key: uid, OwnerKey: ownerKey,
		Fields: evFields,
	})
}

// evidenceEventFields builds the evidence_add journal payload for a row whose
// polarity/assertion/status are already normalized (shared by AddEvidence and
// BootstrapJournal — the two emitters must stay byte-identical so replay and
// bootstrap produce the same rows).
func evidenceEventFields(e EvidenceRow) map[string]any {
	evFields := map[string]any{
		"target_kind":       e.TargetKind,
		"source_kind":       e.SourceKind,
		"repo_name":         e.RepoName,
		"file_path":         e.FilePath,
		"line_start":        e.LineStart,
		"line_end":          e.LineEnd,
		"locator":           e.Locator,
		"extractor_id":      e.ExtractorID,
		"extractor_version": e.ExtractorVersion,
		"confidence":        e.Confidence,
		"polarity":          e.EvidencePolarity,
		"assertion":         e.Assertion,
		"assertion_kind":    e.AssertionKind,
		"status":            e.EvidenceStatus,
	}
	// Optional columns: omitted when empty/zero to keep journal lines compact.
	if e.Metadata != "" && e.Metadata != "{}" {
		evFields["metadata"] = e.Metadata
	}
	if e.ASTRule != "" {
		evFields["ast_rule"] = e.ASTRule
	}
	if e.SnippetHash != "" {
		evFields["snippet_hash"] = e.SnippetHash
	}
	if e.CommitSHA != "" {
		evFields["commit_sha"] = e.CommitSHA
	}
	if e.BlobSHA != "" {
		evFields["blob_sha"] = e.BlobSHA
	}
	if e.ColumnStart != 0 {
		evFields["column_start"] = e.ColumnStart
	}
	if e.ColumnEnd != 0 {
		evFields["column_end"] = e.ColumnEnd
	}
	// What verification said at creation (a model's claim checked against the
	// file as it was written): a rejected row asserts nothing, and the edge
	// status derived from it ("removed") must replay the same. Omitted when
	// unverified, so journals written before this field keep their meaning.
	if e.VerificationStatus != "" && e.VerificationStatus != "unverified" {
		evFields["verification_status"] = e.VerificationStatus
		if e.VerificationReason != "" {
			evFields["verification_reason"] = e.VerificationReason
		}
	}
	return evFields
}

// ListEvidenceByNode returns all evidence rows for the given node.
func (s *Store) ListEvidenceByNode(nodeID int64) ([]EvidenceRow, error) {
	return s.listEvidence("node_id", nodeID)
}

// ListEvidenceByEdge returns all evidence rows for the given edge.
func (s *Store) ListEvidenceByEdge(edgeID int64) ([]EvidenceRow, error) {
	return s.listEvidence("edge_id", edgeID)
}

func (s *Store) listEvidence(col string, id int64) ([]EvidenceRow, error) {
	return s.queryEvidence("e."+col+" = ?", id)
}

// ListEvidenceBySourceKind returns all evidence rows with the given source_kind
// (across all nodes/edges). Used e.g. to batch-load role_classification claims.
func (s *Store) ListEvidenceBySourceKind(sourceKind string) ([]EvidenceRow, error) {
	return s.queryEvidence("e.source_kind = ?", sourceKind)
}

// ListEvidenceByAssertionKind returns all evidence rows carrying the given
// assertion_kind (across all nodes/edges/domains). Used by pro's package
// index to recover npm identities from import assertions. Full scan —
// graph_evidence has no assertion_kind index and okeep-scale tables
// (~9k rows) don't need one.
func (s *Store) ListEvidenceByAssertionKind(assertionKind string) ([]EvidenceRow, error) {
	return s.queryEvidence("e.assertion_kind = ?", assertionKind)
}

// ListEvidenceAll returns every evidence row, ordered by evidence_id. Used by
// passes that visit every node and edge, where one query per owner costs far
// more than the rows themselves.
func (s *Store) ListEvidenceAll() ([]EvidenceRow, error) {
	return s.queryEvidenceArgs("1 = 1")
}

func (s *Store) queryEvidence(where string, arg any) ([]EvidenceRow, error) {
	return s.queryEvidenceArgs(where, arg)
}

// queryEvidenceArgs is queryEvidence for a WHERE clause with more than one
// placeholder. where must reference graph_evidence's own columns through the
// "e." alias: the query joins graph_nodes/graph_edges (aliased n/ed) to
// resolve each row's owner key for the evidence_uid backfill below, and
// several columns (node_id, edge_id, file_path, confidence, metadata,
// verification_status, ...) exist on more than one of these tables, so an
// unqualified reference would be ambiguous or silently bind to the wrong
// table.
//
// Backfills evidence_uid for legacy rows (written before that column
// existed) on read, exactly like every other reader/writer of graph_evidence
// in this file already does (UpdateEvidenceVerification, MarkEvidenceStaleByFiles,
// markEvidenceStatusForOwner, MarkEvidenceStaleByFilesVersioned,
// SupersedeEvidenceNotIn): derive it from the row's own dedup tuple via
// EvidenceKey and persist it, rather than leaving EvidenceUID "" on every
// caller forever. Before this, ListEvidenceByNode/ListEvidenceByEdge/
// ListEvidenceByEdgeIDs (the only callers of this function) never selected
// evidence_uid at all, so EvidenceRow.EvidenceUID off any of their results
// was always "" regardless of what was actually stored — in particular,
// snapshot/export.go's exportNodes/exportEdges read evidence through exactly
// these two functions, so every exported Evidence.ID was empty too.
func (s *Store) queryEvidenceArgs(where string, args ...any) ([]EvidenceRow, error) {
	q := `
		SELECT e.evidence_id, e.target_kind,
		       COALESCE(e.node_id,0), COALESCE(e.edge_id,0),
		       e.source_kind,
		       COALESCE(e.repo_name,''), COALESCE(e.file_path,''),
		       COALESCE(e.line_start,0), COALESCE(e.line_end,0),
		       COALESCE(e.column_start,0), COALESCE(e.column_end,0),
		       COALESCE(e.locator,''),
		       e.extractor_id, e.extractor_version,
		       COALESCE(e.ast_rule,''), COALESCE(e.snippet_hash,''), COALESCE(e.commit_sha,''),
		       e.observed_at, COALESCE(e.verified_at,''),
		       e.confidence, e.evidence_status, e.evidence_polarity,
		       COALESCE(e.valid_from_revision_id,0), COALESCE(e.valid_to_revision_id,0),
		       COALESCE(e.last_verified_revision_id,0), COALESCE(e.invalidated_by_revision_id,0),
		       COALESCE(e.invalidated_reason,''),
		       COALESCE(e.assertion,'{}'), COALESCE(e.assertion_kind,''), COALESCE(e.assertion_version,'v1'),
		       COALESCE(e.verification_status,'unverified'), COALESCE(e.verification_reason,''),
		       e.metadata, COALESCE(e.blob_sha,''),
		       COALESCE(e.evidence_uid,''), COALESCE(n.node_key, ed.edge_key, '')
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE ` + where + `
		ORDER BY e.evidence_id
	`
	rows, err := s.queryDrained(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listEvidence: %w", err)
	}
	defer rows.Close()

	var out []EvidenceRow
	var ownerKeys []string
	for rows.Next() {
		var r EvidenceRow
		var ownerKey string
		if err := rows.Scan(
			&r.EvidenceID, &r.TargetKind, &r.NodeID, &r.EdgeID,
			&r.SourceKind, &r.RepoName, &r.FilePath,
			&r.LineStart, &r.LineEnd, &r.ColumnStart, &r.ColumnEnd,
			&r.Locator, &r.ExtractorID, &r.ExtractorVersion,
			&r.ASTRule, &r.SnippetHash, &r.CommitSHA,
			&r.ObservedAt, &r.VerifiedAt,
			&r.Confidence, &r.EvidenceStatus, &r.EvidencePolarity,
			&r.ValidFromRevisionID, &r.ValidToRevisionID,
			&r.LastVerifiedRevisionID, &r.InvalidatedByRevisionID,
			&r.InvalidatedReason,
			&r.Assertion, &r.AssertionKind, &r.AssertionVersion,
			&r.VerificationStatus, &r.VerificationReason,
			&r.Metadata, &r.BlobSHA,
			&r.EvidenceUID, &ownerKey,
		); err != nil {
			return nil, fmt.Errorf("listEvidence scan: %w", err)
		}
		out = append(out, r)
		ownerKeys = append(ownerKeys, ownerKey)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		if out[i].EvidenceUID != "" {
			continue
		}
		out[i].EvidenceUID = EvidenceKey(out[i].TargetKind, ownerKeys[i], out[i].SourceKind,
			out[i].RepoName, out[i].FilePath, out[i].LineStart, out[i].ExtractorID, out[i].EvidencePolarity)
		if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`,
			out[i].EvidenceUID, out[i].EvidenceID); err != nil {
			return nil, fmt.Errorf("queryEvidenceArgs uid backfill: %w", err)
		}
	}

	return out, nil
}

// ListStaleEvidenceByFile returns all stale evidence for a given file path.
func (s *Store) ListStaleEvidenceByFile(filePath string) ([]EvidenceRow, error) {
	q := `
		SELECT evidence_id, target_kind,
		       COALESCE(node_id,0), COALESCE(edge_id,0),
		       source_kind,
		       COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(line_start,0), COALESCE(line_end,0),
		       COALESCE(column_start,0), COALESCE(column_end,0),
		       COALESCE(locator,''),
		       extractor_id, extractor_version,
		       COALESCE(ast_rule,''), COALESCE(snippet_hash,''), COALESCE(commit_sha,''),
		       observed_at, COALESCE(verified_at,''),
		       confidence, evidence_status, evidence_polarity,
		       COALESCE(valid_from_revision_id,0), COALESCE(valid_to_revision_id,0),
		       COALESCE(last_verified_revision_id,0), COALESCE(invalidated_by_revision_id,0),
		       COALESCE(invalidated_reason,''),
		       COALESCE(assertion,'{}'), COALESCE(assertion_kind,''), COALESCE(assertion_version,'v1'),
		       COALESCE(verification_status,'unverified'), COALESCE(verification_reason,''),
		       metadata, COALESCE(blob_sha,'')
		FROM graph_evidence
		WHERE file_path = ? AND evidence_status = 'stale'
		ORDER BY evidence_id
	`
	rows, err := s.db.Query(q, filePath)
	if err != nil {
		return nil, fmt.Errorf("ListStaleEvidenceByFile: %w", err)
	}
	defer rows.Close()

	var out []EvidenceRow
	for rows.Next() {
		var r EvidenceRow
		if err := rows.Scan(
			&r.EvidenceID, &r.TargetKind, &r.NodeID, &r.EdgeID,
			&r.SourceKind, &r.RepoName, &r.FilePath,
			&r.LineStart, &r.LineEnd, &r.ColumnStart, &r.ColumnEnd,
			&r.Locator, &r.ExtractorID, &r.ExtractorVersion,
			&r.ASTRule, &r.SnippetHash, &r.CommitSHA,
			&r.ObservedAt, &r.VerifiedAt,
			&r.Confidence, &r.EvidenceStatus, &r.EvidencePolarity,
			&r.ValidFromRevisionID, &r.ValidToRevisionID,
			&r.LastVerifiedRevisionID, &r.InvalidatedByRevisionID,
			&r.InvalidatedReason,
			&r.Assertion, &r.AssertionKind, &r.AssertionVersion,
			&r.VerificationStatus, &r.VerificationReason,
			&r.Metadata, &r.BlobSHA,
		); err != nil {
			return nil, fmt.Errorf("ListStaleEvidenceByFile scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListReverifiableEvidenceByFile returns evidence that re-verification must
// re-examine for a file: stale rows AND rows whose assertion was rejected —
// a rejected verdict deserves a fresh look whenever the file is re-verified.
// Rows another writer owns are left out: the mechanical verifier has no way to
// check a declared decision or a surface extract's claim, so looking at them
// can only produce a refutation of something that was never wrong, and the
// structural phase re-asserts or supersedes its own rows itself.
func (s *Store) ListReverifiableEvidenceByFile(filePath string) ([]EvidenceRow, error) {
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	return s.queryEvidenceArgs(
		"e.file_path = ? AND (e.evidence_status = 'stale' OR (e.evidence_status IN ('valid','revalidated') AND e.verification_status = 'rejected'))"+skipOwned,
		append([]any{filePath}, ownedArgs...)...)
}

// ListLiveEvidenceOfExtractor lists the live rows (valid or revalidated,
// positive, not refuted by a verifier) that extractorID wrote from files: the
// candidates a re-read can find still standing (graph.StandingReadings).
func (s *Store) ListLiveEvidenceOfExtractor(files []string, extractorID string) ([]EvidenceRow, error) {
	var out []EvidenceRow
	for _, part := range chunkStrings(files, sqlVarChunk) {
		args := make([]any, 0, len(part)+1)
		for _, f := range part {
			args = append(args, f)
		}
		args = append(args, extractorID)
		rows, err := s.queryEvidenceArgs(`e.file_path IN (`+placeholderList(len(part))+`)
			AND e.extractor_id = ? AND e.evidence_status IN ('valid','revalidated')
			AND e.evidence_polarity = 'positive' AND COALESCE(e.verification_status,'') <> 'rejected'`, args...)
		if err != nil {
			return nil, fmt.Errorf("ListLiveEvidenceOfExtractor: %w", err)
		}
		out = append(out, rows...)
	}
	return out, nil
}

// UpdateEvidenceVerification updates an evidence row after mechanical verification.
func (s *Store) UpdateEvidenceVerification(evidenceID int64, status, verificationStatus, verificationReason string, lineStart, lineEnd int, revisionID int64) error {
	// Resolve identity + owner for journaling (and uid backfill for legacy rows).
	var (
		uid, targetKind, ownerKey      string
		sourceKind, repoName, filePath string
		rowLineStart                   int
		extractorID, polarity          string
	)
	selErr := s.db.QueryRow(`
		SELECT COALESCE(e.evidence_uid,''), e.target_kind,
		       COALESCE(n.node_key, ed.edge_key, ''),
		       e.source_kind, COALESCE(e.repo_name,''), COALESCE(e.file_path,''),
		       COALESCE(e.line_start,0), e.extractor_id, e.evidence_polarity
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE e.evidence_id = ?
	`, evidenceID).Scan(&uid, &targetKind, &ownerKey,
		&sourceKind, &repoName, &filePath,
		&rowLineStart, &extractorID, &polarity)
	if errors.Is(selErr, sql.ErrNoRows) {
		return nil // row absent — original behavior was a no-op UPDATE
	}
	if selErr != nil {
		return fmt.Errorf("UpdateEvidenceVerification lookup: %w", selErr)
	}
	if ownerKey == "" {
		// Evidence pointing at a missing node/edge is an integrity bug; an
		// event with an empty owner would hard-fail replay — fail loud now.
		return fmt.Errorf("UpdateEvidenceVerification: evidence %d has no owner node/edge", evidenceID)
	}

	_, err := s.db.Exec(`
		UPDATE graph_evidence
		SET evidence_status = ?,
		    verification_status = ?,
		    verification_reason = ?,
		    line_start = CASE WHEN ? > 0 THEN ? ELSE line_start END,
		    line_end = CASE WHEN ? > 0 THEN ? ELSE line_end END,
		    last_verified_revision_id = CASE WHEN ? > 0 THEN ? ELSE last_verified_revision_id END,
		    verified_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE evidence_id = ?
	`, status, verificationStatus, verificationReason,
		lineStart, lineStart, lineEnd, lineEnd,
		revisionID, revisionID,
		evidenceID)
	if err != nil {
		return err
	}

	if uid == "" {
		// Legacy row without a uid — compute from its own dedup tuple and backfill.
		uid = EvidenceKey(targetKind, ownerKey, sourceKind, repoName, filePath, rowLineStart, extractorID, polarity)
		if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, uid, evidenceID); err != nil {
			return fmt.Errorf("UpdateEvidenceVerification uid backfill: %w", err)
		}
	}
	domain := DomainFromNodeKey(ownerKey)
	if targetKind == "edge" {
		domain = domainFromEdgeKey(ownerKey)
	}
	verFields := map[string]any{
		"status":              status,
		"verification_status": verificationStatus,
		"verification_reason": verificationReason,
	}
	// The live UPDATE moves line_start/line_end when > 0 — the event must
	// carry them too or replayed rows keep the stale locations.
	if lineStart > 0 {
		verFields["line_start"] = lineStart
	}
	if lineEnd > 0 {
		verFields["line_end"] = lineEnd
	}
	return s.appendEvent(journalEvent{
		DomainKey: domain, RevisionID: revisionID,
		Kind: EvEvidenceStatus, Key: uid, OwnerKey: ownerKey,
		Fields: verFields,
	})
}

// UpdateEvidenceBlobSHA patches one existing evidence row's blob_sha column
// directly. Deliberately unjournaled, the same shape (and for the same
// reason) as the evidence_uid legacy backfill just above
// (`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`):
// blob_sha, like evidence_uid, is fully deterministic from data already on
// the row (its own file_path, plus a resolvable historical git revision) —
// not new semantic information a journal replay would need an event to
// reproduce. Used by snapshot.BackfillBlobs to fill in the blob a
// pre-blob-tracking evidence row never recorded.
func (s *Store) UpdateEvidenceBlobSHA(evidenceID int64, blob string) error {
	if _, err := s.db.Exec(`UPDATE graph_evidence SET blob_sha = ? WHERE evidence_id = ?`, blob, evidenceID); err != nil {
		return fmt.Errorf("UpdateEvidenceBlobSHA %d: %w", evidenceID, err)
	}
	return nil
}

// Phase-1 verification must neither stale-mark nor re-verify evidence another
// writer owns and will put right itself. Two writers qualify, and they are
// recognised differently — one by source kind, one by extractor id.
//
// ImporterOwnedSourceKinds: a product's own surface extract and the human
// decisions recorded alongside it. They are anchored at product source files,
// so a code refresh sees "that file changed" and would stale-mark them; the
// mechanical verifier, which has no way to check a declared decision, then
// refutes them, and nothing ever puts them back. Measured live: 146 of 146
// declared rows read stale/missing after one refresh. Re-importing the surface
// is the only thing that may change them.
var ImporterOwnedSourceKinds = []string{"declared", "surface_extract"}

// StructuralOwnedExtractorIDs: the post-commit structural phase
// (extract/structural.ExtractorID). Phase 2 re-extracts the file in the same
// run and supersedes exactly what it no longer asserts
// (SupersedeEvidenceNotIn), so letting phase 1 stale-mark it first
// double-counts the change and hands it to a verifier whose verdict is about
// to be overwritten.
//
// This is an extractor list, NOT the `ast` source kind, and the difference is
// load-bearing: graph/complexity.go and graph/similarity.go write `ast` rows
// from their own extractors, nothing but a full scan re-asserts those, and
// exempting them would freeze a churn metric at whatever it was the day it was
// measured.
var StructuralOwnedExtractorIDs = []string{"chronicle-structural"}

// notOwnedByAnotherWriter is the rule as SQL, for the table prefix the query's
// joins need ("" for a bare graph_evidence, "e." when it is aliased). Both
// halves of the rule are one NOT(...) so a caller cannot apply half of it.
//
// There is no Go twin. One existed and had no caller outside its own test:
// every question of this shape is asked of the database, and a second copy of
// a two-part rule is a second chance to apply one part of it.
func notOwnedByAnotherWriter(prefix string) (string, []any) {
	inList := func(values []string) (string, []any) {
		marks := make([]string, len(values))
		args := make([]any, len(values))
		for i, v := range values {
			marks[i] = "?"
			args[i] = v
		}
		return strings.Join(marks, ","), args
	}
	kindMarks, kindArgs := inList(ImporterOwnedSourceKinds)
	idMarks, idArgs := inList(StructuralOwnedExtractorIDs)
	return " AND NOT (" + prefix + "source_kind IN (" + kindMarks + ")" +
			" OR " + prefix + "extractor_id IN (" + idMarks + "))",
		append(kindArgs, idArgs...)
}

// stillAssertedByAnImporter is the rule for the OTHER direction: not "may this
// writer touch that row" but "is this entity still asserted by somebody the
// scan is not allowed to speak for".
//
// A full scan finishes with chronicle_stale_mark, which retires everything not
// seen in the scan's revision. That proxy is exactly right for what a scan
// observes and exactly wrong for an imported layer: a surface import advances
// its own revision and no scan ever re-asserts a ui node, so every ui node has
// last_seen < the next scan's revision and the sweep retires the whole layer —
// nodes, edges and the surface_extract/declared rows under them. Re-importing
// the same extract is then a no-op against the imported-hash gate, so the layer
// cannot come back without --force.
//
// The exemption is by live evidence, not by layer name: an entity that still
// carries a valid importer-owned observation has not stopped being asserted,
// whatever the scan's revision numbering says about it.
// outerTable must be named, not left implicit: graph_evidence has node_id and
// edge_id columns of its own, so an unqualified reference inside the subquery
// binds to the INNER row and the predicate silently degenerates to
// `ie.node_id = ie.node_id` — true for every row, exempting nothing.
func stillAssertedByAnImporter(outerTable, ownerCol string) (string, []any) {
	marks := make([]string, len(ImporterOwnedSourceKinds))
	args := make([]any, len(ImporterOwnedSourceKinds))
	for i, v := range ImporterOwnedSourceKinds {
		marks[i] = "?"
		args[i] = v
	}
	return ` AND NOT EXISTS (
		    SELECT 1 FROM graph_evidence ie
		    WHERE ie.` + ownerCol + ` = ` + outerTable + `.` + ownerCol + `
		      AND ie.evidence_status IN ('valid','revalidated')
		      AND ie.source_kind IN (` + strings.Join(marks, ",") + `)
		  )`, args
}

// MarkEvidenceStaleByFiles marks all valid/revalidated evidence from the given file paths as stale.
// Returns the count and the affected edge/node IDs.
func (s *Store) MarkEvidenceStaleByFiles(filePaths []string) (staleCount int64, affectedEdgeIDs, affectedNodeIDs []int64, err error) {
	return s.MarkEvidenceStaleByFilesExcept(filePaths, nil)
}

// MarkEvidenceStaleByFilesExcept is MarkEvidenceStaleByFiles that leaves the
// rows of keepExtractorIDs as they are. A pass that re-reads a file stales what
// its own earlier reading of the file vouched for; rows another pass wrote from
// the same file, and replaces by its own contract when it runs, are not that
// reading's to withdraw (the model reads package.json and states nothing about
// dependencies: the dependency pass's rows there stay).
func (s *Store) MarkEvidenceStaleByFilesExcept(filePaths, keepExtractorIDs []string) (staleCount int64, affectedEdgeIDs, affectedNodeIDs []int64, err error) {
	return s.MarkEvidenceStaleByFilesKeeping(filePaths, keepExtractorIDs, nil)
}

// MarkEvidenceStaleByFilesKeeping is MarkEvidenceStaleByFilesExcept that also
// leaves the rows keepEvidenceIDs as they are: rows of an earlier reading that
// the file as it is now still bears out (graph.StandingReadings).
func (s *Store) MarkEvidenceStaleByFilesKeeping(filePaths, keepExtractorIDs []string, keepEvidenceIDs []int64) (staleCount int64, affectedEdgeIDs, affectedNodeIDs []int64, err error) {
	return s.markEvidenceStaleByFiles(filePaths, keepExtractorIDs, keepEvidenceIDs, nil)
}

// MarkEvidenceStaleByFilesTracked is MarkEvidenceStaleByFiles that also says
// which rows it took from valid to stale: a re-check that follows can tell the
// rows this mark withdrew from rows an earlier step had already withdrawn.
func (s *Store) MarkEvidenceStaleByFilesTracked(filePaths []string) (staledIDs, affectedEdgeIDs, affectedNodeIDs []int64, err error) {
	_, affectedEdgeIDs, affectedNodeIDs, err = s.markEvidenceStaleByFiles(filePaths, nil, nil, &staledIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	return staledIDs, affectedEdgeIDs, affectedNodeIDs, nil
}

func (s *Store) markEvidenceStaleByFiles(filePaths, keepExtractorIDs []string, keepEvidenceIDs []int64, staled *[]int64) (staleCount int64, affectedEdgeIDs, affectedNodeIDs []int64, err error) {
	if len(filePaths) == 0 {
		return 0, nil, nil, nil
	}
	// SQLite binds a bounded number of variables per statement: the list goes in
	// chunks, all in one transaction.
	keep := make(map[int64]bool, len(keepEvidenceIDs))
	for _, id := range keepEvidenceIDs {
		keep[id] = true
	}
	run := func(tx *Store) error {
		seenE, seenN := map[int64]bool{}, map[int64]bool{}
		for _, part := range chunkStrings(filePaths, sqlVarChunk) {
			c, es, ns, e := tx.markEvidenceStaleByFilesChunk(part, keepExtractorIDs, keep, staled)
			staleCount += c
			if e != nil {
				return e
			}
			for _, id := range es {
				if !seenE[id] {
					seenE[id] = true
					affectedEdgeIDs = append(affectedEdgeIDs, id)
				}
			}
			for _, id := range ns {
				if !seenN[id] {
					seenN[id] = true
					affectedNodeIDs = append(affectedNodeIDs, id)
				}
			}
		}
		return nil
	}
	if s.InTx() {
		err = run(s)
	} else {
		err = s.WithTx(run)
	}
	if err != nil {
		return 0, nil, nil, err
	}
	return staleCount, affectedEdgeIDs, affectedNodeIDs, nil
}

func (s *Store) markEvidenceStaleByFilesChunk(filePaths, keepExtractorIDs []string, keepIDs map[int64]bool, staled *[]int64) (staleCount int64, affectedEdgeIDs, affectedNodeIDs []int64, err error) {

	// Build placeholders.
	placeholders := ""
	args := make([]any, len(filePaths))
	for i, fp := range filePaths {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args[i] = fp
	}

	// Select transitioning rows first (transition-only journaling: rows already
	// stale/invalidated/superseded are excluded by the same status predicate as the UPDATE).
	type staleSubject struct {
		id          int64
		uid         string
		targetKind  string
		ownerKey    string
		sourceKind  string
		repoName    string
		filePath    string
		lineStart   int
		extractorID string
		polarity    string
	}
	// Rows another writer owns are anchored at product source files but are
	// not the code scan's to invalidate — see notOwnedByAnotherWriter.
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	skipOwnedBare, _ := notOwnedByAnotherWriter("")
	if len(keepExtractorIDs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(keepExtractorIDs)), ",")
		skipOwned += " AND e.extractor_id NOT IN (" + marks + ")"
		skipOwnedBare += " AND extractor_id NOT IN (" + marks + ")"
		for _, id := range keepExtractorIDs {
			ownedArgs = append(ownedArgs, id)
		}
	}
	fileAndOwnedArgs := append(append([]any{}, args...), ownedArgs...)

	selQ := `SELECT e.evidence_id, COALESCE(e.evidence_uid,''), e.target_kind,
			COALESCE(n.node_key, ed.edge_key, ''),
			e.source_kind, COALESCE(e.repo_name,''), COALESCE(e.file_path,''),
			COALESCE(e.line_start,0), e.extractor_id, e.evidence_polarity
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE e.file_path IN (` + placeholders + `)
		AND e.evidence_status IN ('valid','revalidated')` + skipOwned
	selRows, err := s.db.Query(selQ, fileAndOwnedArgs...)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles select: %w", err)
	}
	var subjects []staleSubject
	for selRows.Next() {
		var sub staleSubject
		if err := selRows.Scan(&sub.id, &sub.uid, &sub.targetKind, &sub.ownerKey,
			&sub.sourceKind, &sub.repoName, &sub.filePath,
			&sub.lineStart, &sub.extractorID, &sub.polarity); err != nil {
			selRows.Close()
			return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles select scan: %w", err)
		}
		if keepIDs[sub.id] {
			continue
		}
		subjects = append(subjects, sub)
	}
	if err := selRows.Err(); err != nil {
		selRows.Close()
		return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles select rows: %w", err)
	}
	selRows.Close()

	// Mark stale: exactly the rows selected above, so a kept row stays as it is.
	ids := make([]int64, len(subjects))
	for i, sub := range subjects {
		ids[i] = sub.id
	}
	if staled != nil {
		*staled = append(*staled, ids...)
	}
	for _, part := range chunkInt64s(ids, sqlVarChunk) {
		updArgs := make([]any, len(part))
		for i, id := range part {
			updArgs[i] = id
		}
		res, err := s.db.Exec(`UPDATE graph_evidence SET evidence_status='stale'
			WHERE evidence_id IN (`+placeholderList(len(part))+`) AND evidence_status IN ('valid','revalidated')`, updArgs...)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles update: %w", err)
		}
		n, _ := res.RowsAffected()
		staleCount += n
	}

	// Journal one evidence_status per transitioned row (backfilling legacy NULL uids).
	for _, sub := range subjects {
		if sub.uid == "" {
			sub.uid = EvidenceKey(sub.targetKind, sub.ownerKey, sub.sourceKind, sub.repoName, sub.filePath, sub.lineStart, sub.extractorID, sub.polarity)
			if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, sub.uid, sub.id); err != nil {
				return staleCount, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles uid backfill: %w", err)
			}
		}
		domain := DomainFromNodeKey(sub.ownerKey)
		if sub.targetKind == "edge" {
			domain = domainFromEdgeKey(sub.ownerKey)
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain,
			Kind:      EvEvidenceStatus, Key: sub.uid, OwnerKey: sub.ownerKey,
			Fields: map[string]any{"status": "stale"},
		}); err != nil {
			return staleCount, nil, nil, err
		}
	}

	// Get affected edge IDs.
	edgeQ := `SELECT DISTINCT edge_id FROM graph_evidence
		WHERE file_path IN (` + placeholders + `) AND edge_id IS NOT NULL AND evidence_status='stale'` + skipOwnedBare
	rows, err := s.db.Query(edgeQ, fileAndOwnedArgs...)
	if err != nil {
		return staleCount, nil, nil, fmt.Errorf("MarkEvidenceStaleByFiles edges: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		affectedEdgeIDs = append(affectedEdgeIDs, id)
	}

	// Get affected node IDs.
	nodeQ := `SELECT DISTINCT node_id FROM graph_evidence
		WHERE file_path IN (` + placeholders + `) AND node_id IS NOT NULL AND evidence_status='stale'` + skipOwnedBare
	rows2, err := s.db.Query(nodeQ, fileAndOwnedArgs...)
	if err != nil {
		return staleCount, affectedEdgeIDs, nil, fmt.Errorf("MarkEvidenceStaleByFiles nodes: %w", err)
	}
	defer rows2.Close()
	for rows2.Next() {
		var id int64
		rows2.Scan(&id)
		affectedNodeIDs = append(affectedNodeIDs, id)
	}

	return staleCount, affectedEdgeIDs, affectedNodeIDs, nil
}

// markEvidenceStatusForOwner moves all valid/revalidated evidence rows attached
// to one node or edge to newStatus and journals one evidence_status event per
// transitioned row (transition-only, uid backfilled for legacy rows). Status is
// recomputed from evidence after journal replay — a fact whose status was
// forced (stale-mark, merge-delete) while its evidence stayed valid recomputes
// back to active on the replay side and diverges from live. Callers:
// MarkStaleNodes/MarkStaleEdges → "stale"; node delete chokepoints → "superseded"
// (the fact's representation was replaced, e.g. external_system merged into a
// real service node).
func (s *Store) markEvidenceStatusForOwner(targetKind string, ownerID int64, ownerKey, newStatus string) error {
	return s.markEvidenceStatusForOwnerFrom(targetKind, ownerID, ownerKey, newStatus, "'valid','revalidated'")
}

// withdrawNodeEvidence is what the retire step does to the rows of the node it
// retires: every row that still stood — valid, revalidated, or stale and
// awaiting re-verification — is superseded. The node's file was read again and
// no longer states it, so there is nothing left to re-verify; a row left
// "stale" would say otherwise, and is what tells a retired node from one a
// scan merely did not see (RetiredNodeIDs). Journaled like any status change.
func (s *Store) withdrawNodeEvidence(nodeID int64, nodeKey string) error {
	return s.markEvidenceStatusForOwnerFrom("node", nodeID, nodeKey, "superseded", "'valid','revalidated','stale'")
}

// markEvidenceStatusForOwnerFrom is the worker: fromStatuses is the quoted SQL
// list of the statuses that transition.
func (s *Store) markEvidenceStatusForOwnerFrom(targetKind string, ownerID int64, ownerKey, newStatus, fromStatuses string) error {
	ownerCol := "node_id"
	domain := DomainFromNodeKey(ownerKey)
	if targetKind == "edge" {
		ownerCol = "edge_id"
		domain = domainFromEdgeKey(ownerKey)
	}

	type staleSubject struct {
		id          int64
		uid         string
		sourceKind  string
		repoName    string
		filePath    string
		lineStart   int
		extractorID string
		polarity    string
	}
	rows, err := s.db.Query(`
		SELECT evidence_id, COALESCE(evidence_uid,''), source_kind, COALESCE(repo_name,''),
		       COALESCE(file_path,''), COALESCE(line_start,0), extractor_id, evidence_polarity
		FROM graph_evidence
		WHERE `+ownerCol+` = ? AND evidence_status IN (`+fromStatuses+`)`, ownerID)
	if err != nil {
		return fmt.Errorf("markEvidenceStatusForOwner select: %w", err)
	}
	var subjects []staleSubject
	for rows.Next() {
		var sub staleSubject
		if err := rows.Scan(&sub.id, &sub.uid, &sub.sourceKind, &sub.repoName,
			&sub.filePath, &sub.lineStart, &sub.extractorID, &sub.polarity); err != nil {
			rows.Close()
			return fmt.Errorf("markEvidenceStatusForOwner scan: %w", err)
		}
		subjects = append(subjects, sub)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("markEvidenceStatusForOwner rows: %w", err)
	}

	for _, sub := range subjects {
		if _, err := s.db.Exec(
			`UPDATE graph_evidence SET evidence_status=? WHERE evidence_id = ?`, newStatus, sub.id); err != nil {
			return fmt.Errorf("markEvidenceStatusForOwner update: %w", err)
		}
		if sub.uid == "" {
			sub.uid = EvidenceKey(targetKind, ownerKey, sub.sourceKind, sub.repoName, sub.filePath, sub.lineStart, sub.extractorID, sub.polarity)
			if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, sub.uid, sub.id); err != nil {
				return fmt.Errorf("markEvidenceStatusForOwner uid backfill: %w", err)
			}
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain,
			Kind:      EvEvidenceStatus, Key: sub.uid, OwnerKey: ownerKey,
			Fields: map[string]any{"status": newStatus},
		}); err != nil {
			return err
		}
	}
	return nil
}

// CountEvidenceByStatus returns counts of evidence grouped by status for a domain.
func (s *Store) CountEvidenceByStatus(domainKey string) (map[string]int, error) {
	q := `SELECT e.evidence_status, COUNT(*)
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
		WHERE COALESCE(n.domain_key, en.domain_key) = ?
		GROUP BY e.evidence_status`
	rows, err := s.db.Query(q, domainKey)
	if err != nil {
		return nil, fmt.Errorf("CountEvidenceByStatus: %w", err)
	}
	defer rows.Close()
	result := make(map[string]int)
	for rows.Next() {
		var status string
		var count int
		rows.Scan(&status, &count)
		result[status] = count
	}
	return result, rows.Err()
}

// CountCodeEvidenceByStatus is CountEvidenceByStatus over the evidence a scan
// owns — rows another writer owns excluded. It is what freshness reports as
// "touched": a stale row no rescan can refresh is not work an agent can do,
// and counting it turns a healthy graph into an alarming number.
func (s *Store) CountCodeEvidenceByStatus(domainKey string) (map[string]int, error) {
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	q := `SELECT e.evidence_status, COUNT(*)
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
		WHERE COALESCE(n.domain_key, en.domain_key) = ?` + skipOwned + `
		GROUP BY e.evidence_status`
	rows, err := s.db.Query(q, append([]any{domainKey}, ownedArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("CountCodeEvidenceByStatus: %w", err)
	}
	defer rows.Close()
	result := make(map[string]int)
	for rows.Next() {
		var status string
		var count int
		rows.Scan(&status, &count)
		result[status] = count
	}
	return result, rows.Err()
}

// CountRecentlyVerifiedEvidence counts evidence that was re-confirmed in a specific revision
// (evidence_status='valid' AND last_verified_revision_id=revisionID).
func (s *Store) CountRecentlyVerifiedEvidence(domainKey string, revisionID int64) (int, error) {
	q := `SELECT COUNT(*)
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
		WHERE COALESCE(n.domain_key, en.domain_key) = ?
		  AND e.evidence_status = 'valid'
		  AND e.last_verified_revision_id = ?`
	var count int
	err := s.db.QueryRow(q, domainKey, revisionID).Scan(&count)
	return count, err
}

// ListRejectedEvidence returns evidence with verification_status='rejected' for a domain.
func (s *Store) ListRejectedEvidence(domainKey string) ([]EvidenceRow, error) {
	q := `SELECT e.evidence_id, e.target_kind,
	             COALESCE(e.node_id,0), COALESCE(e.edge_id,0),
	             e.source_kind,
	             COALESCE(e.repo_name,''), COALESCE(e.file_path,''),
	             COALESCE(e.line_start,0), COALESCE(e.line_end,0),
	             COALESCE(e.column_start,0), COALESCE(e.column_end,0),
	             COALESCE(e.locator,''),
	             e.extractor_id, e.extractor_version,
	             COALESCE(e.ast_rule,''), COALESCE(e.snippet_hash,''), COALESCE(e.commit_sha,''),
	             e.observed_at, COALESCE(e.verified_at,''),
	             e.confidence, e.evidence_status, e.evidence_polarity,
	             COALESCE(e.valid_from_revision_id,0), COALESCE(e.valid_to_revision_id,0),
	             COALESCE(e.last_verified_revision_id,0), COALESCE(e.invalidated_by_revision_id,0),
	             COALESCE(e.invalidated_reason,''),
	             COALESCE(e.assertion,'{}'), COALESCE(e.assertion_kind,''), COALESCE(e.assertion_version,'v1'),
	             COALESCE(e.verification_status,'unverified'), COALESCE(e.verification_reason,''),
	             e.metadata, COALESCE(e.blob_sha,'')
	      FROM graph_evidence e
	      LEFT JOIN graph_nodes n ON e.node_id = n.node_id
	      LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
	      LEFT JOIN graph_nodes en ON ed.from_node_id = en.node_id
	      WHERE COALESCE(n.domain_key, en.domain_key, ?) = ?
	        AND e.verification_status = 'rejected'
	      ORDER BY e.evidence_id`
	rows, err := s.db.Query(q, domainKey, domainKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []EvidenceRow
	for rows.Next() {
		var r EvidenceRow
		if err := rows.Scan(
			&r.EvidenceID, &r.TargetKind, &r.NodeID, &r.EdgeID,
			&r.SourceKind, &r.RepoName, &r.FilePath,
			&r.LineStart, &r.LineEnd, &r.ColumnStart, &r.ColumnEnd,
			&r.Locator, &r.ExtractorID, &r.ExtractorVersion,
			&r.ASTRule, &r.SnippetHash, &r.CommitSHA,
			&r.ObservedAt, &r.VerifiedAt,
			&r.Confidence, &r.EvidenceStatus, &r.EvidencePolarity,
			&r.ValidFromRevisionID, &r.ValidToRevisionID,
			&r.LastVerifiedRevisionID, &r.InvalidatedByRevisionID,
			&r.InvalidatedReason,
			&r.Assertion, &r.AssertionKind, &r.AssertionVersion,
			&r.VerificationStatus, &r.VerificationReason,
			&r.Metadata, &r.BlobSHA,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// StaleFilePaths returns distinct file paths that have stale evidence a scan
// can do something about. Rows another writer owns are excluded: listing their
// file for rescan sends an agent to re-read a screen whose ui knowledge only a
// surface re-import can restore, or to redo work the structural phase has
// already done.
func (s *Store) StaleFilePaths() ([]string, error) {
	skipOwned, ownedArgs := notOwnedByAnotherWriter("")
	q := `SELECT DISTINCT file_path FROM graph_evidence WHERE evidence_status='stale' AND file_path != ''` + skipOwned
	rows, err := s.db.Query(q, ownedArgs...)
	if err != nil {
		return nil, fmt.Errorf("StaleFilePaths: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var fp string
		rows.Scan(&fp)
		out = append(out, fp)
	}
	return out, rows.Err()
}

// MarkEvidenceStaleByFilesVersioned is the immutable version of MarkEvidenceStaleByFiles.
// Instead of updating evidence status in place, it closes old evidence rows (sets valid_to_revision_id)
// and inserts new rows with 'stale' status.
func (s *Store) MarkEvidenceStaleByFilesVersioned(filePaths []string, revisionID, contextID int64) (staleCount int64, affectedNodeIDs, affectedEdgeIDs []int64, err error) {
	if len(filePaths) == 0 {
		return 0, nil, nil, nil
	}

	// Build placeholders.
	placeholders := ""
	args := make([]any, len(filePaths))
	for i, fp := range filePaths {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args[i] = fp
	}

	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")

	// SELECT all current valid evidence rows from those files (owner key joined for journaling).
	selQ := `SELECT e.evidence_id, e.target_kind,
	         COALESCE(e.node_id,0), COALESCE(e.edge_id,0),
	         e.source_kind,
	         COALESCE(e.repo_name,''), COALESCE(e.file_path,''),
	         COALESCE(e.line_start,0), COALESCE(e.line_end,0),
	         COALESCE(e.column_start,0), COALESCE(e.column_end,0),
	         COALESCE(e.locator,''),
	         e.extractor_id, e.extractor_version,
	         COALESCE(e.ast_rule,''), COALESCE(e.snippet_hash,''), COALESCE(e.commit_sha,''),
	         e.confidence, e.evidence_polarity,
	         COALESCE(e.evidence_uid,''),
	         COALESCE(e.metadata,'{}'),
	         COALESCE(n.node_key, ed.edge_key, ''),
	         COALESCE(e.blob_sha,''),
	         COALESCE(e.verification_status,'unverified'), COALESCE(e.verification_reason,'')
	    FROM graph_evidence e
	    LEFT JOIN graph_nodes n ON e.node_id = n.node_id
	    LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
	    WHERE e.file_path IN (` + placeholders + `)
	      AND e.evidence_status IN ('valid','revalidated')
	      AND (e.valid_to_revision_id IS NULL OR e.valid_to_revision_id = 0)` + skipOwned

	rows, err := s.db.Query(selQ, append(append([]any{}, args...), ownedArgs...)...)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned select: %w", err)
	}
	defer rows.Close()

	type evidenceInfo struct {
		id               int64
		targetKind       string
		nodeID, edgeID   int64
		sourceKind       string
		repoName         string
		filePath         string
		lineStart        int
		lineEnd          int
		columnStart      int
		columnEnd        int
		locator          string
		extractorID      string
		extractorVersion string
		astRule          string
		snippetHash      string
		commitSHA        string
		confidence       float64
		polarity         string
		evidenceUID      string
		metadata         string
		ownerKey         string
		blobSHA          string
		verification     string
		verifyReason     string
	}

	var found []evidenceInfo
	for rows.Next() {
		var e evidenceInfo
		if err := rows.Scan(
			&e.id, &e.targetKind, &e.nodeID, &e.edgeID,
			&e.sourceKind, &e.repoName, &e.filePath,
			&e.lineStart, &e.lineEnd, &e.columnStart, &e.columnEnd,
			&e.locator, &e.extractorID, &e.extractorVersion,
			&e.astRule, &e.snippetHash, &e.commitSHA,
			&e.confidence, &e.polarity, &e.evidenceUID,
			&e.metadata, &e.ownerKey, &e.blobSHA,
			&e.verification, &e.verifyReason,
		); err != nil {
			return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned scan: %w", err)
		}
		found = append(found, e)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned rows: %w", err)
	}

	nodeSet := map[int64]bool{}
	edgeSet := map[int64]bool{}

	for _, e := range found {
		// Resolve stable identity; backfill legacy rows so the superseding row
		// carries the SAME uid as the row it replaces.
		if e.evidenceUID == "" {
			e.evidenceUID = EvidenceKey(e.targetKind, e.ownerKey, e.sourceKind, e.repoName, e.filePath, e.lineStart, e.extractorID, e.polarity)
			if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, e.evidenceUID, e.id); err != nil {
				return staleCount, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned uid backfill: %w", err)
			}
		}

		// Close old row.
		_, err := s.db.Exec(`UPDATE graph_evidence SET valid_to_revision_id = ? WHERE evidence_id = ?`,
			revisionID, e.id)
		if err != nil {
			return staleCount, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned close: %w", err)
		}

		// Insert new stale version.
		var nodeID, edgeID *int64
		if e.targetKind == "node" && e.nodeID != 0 {
			nodeID = &e.nodeID
		}
		if e.targetKind == "edge" && e.edgeID != 0 {
			edgeID = &e.edgeID
		}

		const insQ = `
			INSERT INTO graph_evidence
			  (target_kind, node_id, edge_id, source_kind, repo_name, file_path,
			   line_start, line_end, column_start, column_end, locator,
			   extractor_id, extractor_version, ast_rule, snippet_hash, commit_sha,
			   confidence, evidence_status, evidence_polarity, evidence_uid,
			   valid_from_revision_id, context_id,
			   metadata, blob_sha, verification_status, verification_reason)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		`
		_, err = s.db.Exec(insQ,
			e.targetKind, nodeID, edgeID,
			e.sourceKind,
			nullableStr(e.repoName), nullableStr(e.filePath),
			nullableInt(e.lineStart), nullableInt(e.lineEnd),
			nullableInt(e.columnStart), nullableInt(e.columnEnd),
			nullableStr(e.locator),
			e.extractorID, e.extractorVersion,
			nullableStr(e.astRule), nullableStr(e.snippetHash), nullableStr(e.commitSHA),
			e.confidence, "stale", e.polarity, nullableStr(e.evidenceUID),
			revisionID, nullableInt64(contextID),
			e.metadata, e.blobSHA, e.verification, e.verifyReason,
		)
		if err != nil {
			return staleCount, nil, nil, fmt.Errorf("MarkEvidenceStaleByFilesVersioned insert: %w", err)
		}

		// Journal the transition (transition-only: select already excluded stale rows).
		domain := DomainFromNodeKey(e.ownerKey)
		if e.targetKind == "edge" {
			domain = domainFromEdgeKey(e.ownerKey)
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain, RevisionID: revisionID,
			Kind: EvEvidenceStatus, Key: e.evidenceUID, OwnerKey: e.ownerKey,
			Fields: map[string]any{"status": "stale"},
		}); err != nil {
			return staleCount, nil, nil, err
		}

		staleCount++

		if e.nodeID != 0 {
			nodeSet[e.nodeID] = true
		}
		if e.edgeID != 0 {
			edgeSet[e.edgeID] = true
		}
	}

	for id := range nodeSet {
		affectedNodeIDs = append(affectedNodeIDs, id)
	}
	for id := range edgeSet {
		affectedEdgeIDs = append(affectedEdgeIDs, id)
	}

	return staleCount, affectedNodeIDs, affectedEdgeIDs, nil
}

// nullableInt returns nil for zero ints so they're stored as NULL.
func nullableInt(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// nullableInt64 returns nil for zero int64s so they're stored as NULL.
func nullableInt64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// KnownFilePaths returns the subset of paths the graph holds evidence for, in
// the order given, without duplicates.
//
// It answers one question: "does the graph know anything about this file?" A
// caller deciding whether a commit could possibly have invalidated knowledge
// needs exactly that, and needs it for files of ANY language — including the
// ones no mechanical verifier can check, which are precisely the files a
// refresh must not quietly call verified.
func (s *Store) KnownFilePaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	// SQLite caps host parameters (999 by default), and a diff across a few
	// hundred commits easily exceeds that — chunk rather than fail on a wide
	// range, which is the range this is most needed for.
	const chunk = 400
	known := make(map[string]bool, len(paths))
	for start := 0; start < len(paths); start += chunk {
		end := start + chunk
		if end > len(paths) {
			end = len(paths)
		}
		batch := paths[start:end]
		marks := make([]string, len(batch))
		args := make([]any, len(batch))
		for i, p := range batch {
			marks[i] = "?"
			args[i] = p
		}
		q := `SELECT DISTINCT file_path FROM graph_evidence
		      WHERE file_path IN (` + strings.Join(marks, ",") + `)`
		rows, err := s.db.Query(q, args...)
		if err != nil {
			return nil, fmt.Errorf("KnownFilePaths: %w", err)
		}
		for rows.Next() {
			var fp string
			if err := rows.Scan(&fp); err != nil {
				rows.Close()
				return nil, fmt.Errorf("KnownFilePaths scan: %w", err)
			}
			known[fp] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("KnownFilePaths rows: %w", err)
		}
		rows.Close()
	}

	var out []string
	seen := make(map[string]bool, len(known))
	for _, p := range paths {
		if known[p] && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// --- structural (deterministic) evidence -------------------------------------
//
// The structural phase re-extracts one file with one extractor and the result
// REPLACES that pair's previous contribution: whatever the new pass no longer
// asserts stops being knowledge. These helpers are the three questions that
// contract asks of the store — what did this revision assert, what did it drop,
// and which files still carry rows from an older rules pack.

// placeholderList returns "?,?,?" for n bound arguments.
func placeholderList(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// EvidenceIDsCreatedIn returns the evidence rows (filePath, extractorID)
// asserted in revisionID — rows the revision inserted (valid_from) and rows it
// re-asserted. Re-assertion goes through AddEvidence's dedup path, which
// updates the existing row and stamps last_verified_revision_id rather than
// creating a second one, so a pass that saw the same anchor again would look
// like it had dropped it if only valid_from were consulted. This is the `keep`
// set SupersedeEvidenceNotIn expects.
//
// Caller contract: last_verified_revision_id is also what phase-1
// re-verification stamps. If verification and the structural phase ever shared
// a revision id AND a source kind, a row verification merely re-checked would
// land in `keep` and escape superseding. It cannot today: `ast` rows are
// excluded from verification entirely (StructuralOwnedExtractorIDs), so the
// only writer that can stamp them with a revision is the phase itself.
// Whoever changes that has to give this helper a source-kind filter.
func (s *Store) EvidenceIDsCreatedIn(filePath, extractorID string, revisionID int64) ([]int64, error) {
	rows, err := s.db.Query(`
		SELECT evidence_id FROM graph_evidence
		WHERE file_path = ? AND extractor_id = ?
		  AND (valid_from_revision_id = ? OR last_verified_revision_id = ?)
		ORDER BY evidence_id`, filePath, extractorID, revisionID, revisionID)
	if err != nil {
		return nil, fmt.Errorf("EvidenceIDsCreatedIn: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("EvidenceIDsCreatedIn scan: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("EvidenceIDsCreatedIn rows: %w", err)
	}
	return out, nil
}

// EvidenceIDsCreatedInOnPack is EvidenceIDsCreatedIn restricted to rows stamped
// with extractor_version = version. A row written by an older pack in a revision
// that the current pass reuses (the same commit) is not re-asserted by being in
// that revision: nothing in the new reading restated it, and keeping it would
// make a fact of the old rules permanent. A row the new reading re-observes is
// re-stamped with the new version (AddEvidence's dedup path), so it passes.
func (s *Store) EvidenceIDsCreatedInOnPack(filePath, extractorID string, revisionID int64, version string) ([]int64, error) {
	rows, err := s.db.Query(`
		SELECT evidence_id FROM graph_evidence
		WHERE file_path = ? AND extractor_id = ? AND extractor_version = ?
		  AND (valid_from_revision_id = ? OR last_verified_revision_id = ?)
		ORDER BY evidence_id`, filePath, extractorID, version, revisionID, revisionID)
	if err != nil {
		return nil, fmt.Errorf("EvidenceIDsCreatedInOnPack: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("EvidenceIDsCreatedInOnPack scan: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SupersedeEvidenceNotIn closes the part of (filePath, extractorID)'s previous
// contribution that the latest extraction did not re-assert: every currently
// valid/revalidated row whose evidence_id is not in keep becomes 'superseded'
// with invalidated_by_revision_id = revisionID. Returns rows changed.
//
// Scope is deliberately narrow. Only this extractor's rows on this file move —
// evidence from the agent, from another extractor, or importer-owned
// (declared/surface_extract) rows anchored at the same file are somebody else's
// claim and are left alone. An empty keep is meaningful: a file that now yields
// no facts loses its whole structural contribution.
func (s *Store) SupersedeEvidenceNotIn(filePath, extractorID string, keep []int64, revisionID int64) (int64, error) {
	return s.supersedeEvidenceNotIn("", filePath, extractorID, keep, revisionID, false)
}

// SupersedeDomainEvidenceNotIn limits replacement to facts owned by this
// domain, including edges leaving its nodes, and also closes stale rows left
// by refresh phase 1. Other domains can share a path.
func (s *Store) SupersedeDomainEvidenceNotIn(domainKey, filePath, extractorID string, keep []int64, revisionID int64) (int64, error) {
	if domainKey == "" {
		return 0, fmt.Errorf("domain required for evidence replacement")
	}
	return s.supersedeEvidenceNotIn(domainKey, filePath, extractorID, keep, revisionID, true)
}

func (s *Store) supersedeEvidenceNotIn(domainKey, filePath, extractorID string, keep []int64, revisionID int64, includeStale bool) (int64, error) {
	statuses := `'valid','revalidated'`
	if includeStale {
		statuses = `'valid','revalidated','stale'`
	}
	where := `e.file_path = ? AND e.extractor_id = ? AND e.evidence_status IN (` + statuses + `)`
	args := []any{filePath, extractorID}
	if domainKey != "" {
		where += " AND " + domainEvidenceOwner
		args = append(args, domainKey, domainKey)
	}
	if len(keep) > 0 {
		where += ` AND e.evidence_id NOT IN (` + placeholderList(len(keep)) + `)`
		for _, id := range keep {
			args = append(args, id)
		}
	}
	return s.supersedeEvidenceWhere(where, args, filePath, revisionID, "not re-asserted by structural extraction")
}

// SupersedeEvidenceOfDomainFile closes every live row one extractor holds on one
// file for the facts of ONE domain: a node of the domain, or an edge that leaves a
// node of the domain. A file another domain's scope still includes keeps that
// domain's rows; this is the retirement of a file the domain's scan scope excludes.
//
// Only rows the file's own reading stated go. A configuration-value row
// (ConfigValueRule: the line that holds a route prefix or a host) is written by the
// reading of ANOTHER file and merely cites this one; the fact it describes is that
// other file's, which is still in scope, so the row stays.
func (s *Store) SupersedeEvidenceOfDomainFile(domainKey, filePath, extractorID string, revisionID int64, reason string) (int64, error) {
	where := `e.file_path = ? AND e.extractor_id = ? AND e.evidence_status IN ('valid','revalidated','stale')
		AND COALESCE(e.ast_rule,'') <> '` + ConfigValueRule + `'
		AND (e.node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key = ?)
		  OR e.edge_id IN (SELECT de.edge_id FROM graph_edges de JOIN graph_nodes dn ON dn.node_id = de.from_node_id WHERE dn.domain_key = ?))`
	return s.supersedeEvidenceWhere(where, []any{filePath, extractorID, domainKey, domainKey}, filePath, revisionID, reason)
}

// SupersedeResolverRowsOfDomainFile closes the resolver's own rows (`chronicle:resolve:*`, the
// ensure-node creation row above all) that stand on nodes of ONE domain and are anchored at
// filePath: the row that says "the reading of this file made this node". A node the model
// created for a file the domain's scope no longer holds keeps that row as its only node-level
// backing, so it has to close with the file's readings.
func (s *Store) SupersedeResolverRowsOfDomainFile(domainKey, filePath string, revisionID int64, reason string) (int64, error) {
	where := `e.file_path = ? AND e.extractor_id LIKE 'chronicle:resolve:%' AND e.evidence_status IN ('valid','revalidated','stale')
		AND COALESCE(e.ast_rule,'') <> '` + ConfigValueRule + `'
		AND e.node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key = ?)`
	return s.supersedeEvidenceWhere(where, []any{filePath, domainKey}, filePath, revisionID, reason)
}

// EdgeEvidenceOfFile is one live evidence row of an edge, with the end of the
// edge it points at.
type EdgeEvidenceOfFile struct {
	EvidenceID             int64
	FilePath               string // set by LiveEdgeEvidenceOfDomain
	EdgeKey                string
	EdgeMetadata           string // set by LiveEdgeEvidenceOfDomain: the edge's own metadata JSON
	ToNodeKey              string
	ToNodeName             string
	Assertion              string
	ExtractorID            string
	BlobSHA                string
	ValidFromRevisionID    int64
	LastVerifiedRevisionID int64
}

// LiveEdgeEvidenceOfFile lists the live rows (valid, revalidated or awaiting verification, positive)
// of one extractor on one file that stand on edges of one type.
func (s *Store) LiveEdgeEvidenceOfFile(filePath, extractorID, edgeType string) ([]EdgeEvidenceOfFile, error) {
	rows, err := s.db.Query(`
		SELECT e.evidence_id, ed.edge_key, COALESCE(tn.node_key,''), COALESCE(tn.name,''), COALESCE(e.assertion,''), e.extractor_id, COALESCE(e.blob_sha,''),
		       COALESCE(e.valid_from_revision_id, 0), COALESCE(e.last_verified_revision_id, 0)
		FROM graph_evidence e
		JOIN graph_edges ed ON e.edge_id = ed.edge_id
		LEFT JOIN graph_nodes tn ON tn.node_id = ed.to_node_id
		WHERE e.file_path = ? AND e.extractor_id = ? AND ed.edge_type = ?
		  AND e.evidence_status IN ('valid','revalidated','stale') AND e.evidence_polarity = 'positive'
		ORDER BY e.evidence_id`, filePath, extractorID, edgeType)
	if err != nil {
		return nil, fmt.Errorf("LiveEdgeEvidenceOfFile: %w", err)
	}
	defer rows.Close()
	var out []EdgeEvidenceOfFile
	for rows.Next() {
		var r EdgeEvidenceOfFile
		if err := rows.Scan(&r.EvidenceID, &r.EdgeKey, &r.ToNodeKey, &r.ToNodeName, &r.Assertion, &r.ExtractorID, &r.BlobSHA, &r.ValidFromRevisionID, &r.LastVerifiedRevisionID); err != nil {
			return nil, fmt.Errorf("LiveEdgeEvidenceOfFile scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LiveEdgeEvidenceOfDomain lists the live rows (valid, revalidated or awaiting verification, positive) of the
// named extractors that stand on edges of one type leaving a node of the domain, whatever their file.
func (s *Store) LiveEdgeEvidenceOfDomain(domainKey, edgeType string, extractorIDs ...string) ([]EdgeEvidenceOfFile, error) {
	if len(extractorIDs) == 0 {
		return nil, nil
	}
	args := []any{domainKey, edgeType}
	for _, id := range extractorIDs {
		args = append(args, id)
	}
	rows, err := s.db.Query(`
		SELECT e.evidence_id, COALESCE(e.file_path,''), ed.edge_key, COALESCE(tn.node_key,''), COALESCE(tn.name,''), COALESCE(e.assertion,''), e.extractor_id, COALESCE(e.blob_sha,''),
		       COALESCE(e.valid_from_revision_id, 0), COALESCE(e.last_verified_revision_id, 0), COALESCE(ed.metadata,'')
		FROM graph_evidence e
		JOIN graph_edges ed ON e.edge_id = ed.edge_id
		JOIN graph_nodes fn ON fn.node_id = ed.from_node_id
		LEFT JOIN graph_nodes tn ON tn.node_id = ed.to_node_id
		WHERE fn.domain_key = ? AND ed.edge_type = ? AND e.extractor_id IN (`+placeholderList(len(extractorIDs))+`)
		  AND e.evidence_status IN ('valid','revalidated','stale') AND e.evidence_polarity = 'positive'
		  AND COALESCE(e.file_path,'') <> ''
		ORDER BY e.evidence_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("LiveEdgeEvidenceOfDomain: %w", err)
	}
	defer rows.Close()
	var out []EdgeEvidenceOfFile
	for rows.Next() {
		var r EdgeEvidenceOfFile
		if err := rows.Scan(&r.EvidenceID, &r.FilePath, &r.EdgeKey, &r.ToNodeKey, &r.ToNodeName, &r.Assertion, &r.ExtractorID, &r.BlobSHA, &r.ValidFromRevisionID, &r.LastVerifiedRevisionID, &r.EdgeMetadata); err != nil {
			return nil, fmt.Errorf("LiveEdgeEvidenceOfDomain scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SupersedeEvidenceIDs closes the named live or stale rows of one file
// with a reason, journaled like SupersedeEvidenceNotIn.
func (s *Store) SupersedeEvidenceIDs(filePath string, ids []int64, revisionID int64, reason string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := []any{filePath}
	for _, id := range ids {
		args = append(args, id)
	}
	where := `e.file_path = ? AND e.evidence_status IN ('valid','revalidated','stale') AND e.evidence_id IN (` + placeholderList(len(ids)) + `)`
	return s.supersedeEvidenceWhere(where, args, filePath, revisionID, reason)
}

func (s *Store) supersedeEvidenceWhere(where string, args []any, filePath string, revisionID int64, reason string) (int64, error) {
	// Select the transitioning rows first — journaling is transition-only, and
	// the same predicate drives both statements.

	type subject struct {
		id          int64
		uid         string
		targetKind  string
		ownerKey    string
		sourceKind  string
		repoName    string
		lineStart   int
		extractorID string
		polarity    string
	}
	selRows, err := s.db.Query(`
		SELECT e.evidence_id, COALESCE(e.evidence_uid,''), e.target_kind,
		       COALESCE(n.node_key, ed.edge_key, ''),
		       e.source_kind, COALESCE(e.repo_name,''),
		       COALESCE(e.line_start,0), e.extractor_id, e.evidence_polarity
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("SupersedeEvidenceNotIn select: %w", err)
	}
	var subjects []subject
	for selRows.Next() {
		var sub subject
		if err := selRows.Scan(&sub.id, &sub.uid, &sub.targetKind, &sub.ownerKey,
			&sub.sourceKind, &sub.repoName, &sub.lineStart, &sub.extractorID, &sub.polarity); err != nil {
			selRows.Close()
			return 0, fmt.Errorf("SupersedeEvidenceNotIn scan: %w", err)
		}
		subjects = append(subjects, sub)
	}
	if err := selRows.Err(); err != nil {
		selRows.Close()
		return 0, fmt.Errorf("SupersedeEvidenceNotIn rows: %w", err)
	}
	selRows.Close()
	if len(subjects) == 0 {
		return 0, nil
	}

	ids := make([]any, 0, len(subjects))
	for _, sub := range subjects {
		ids = append(ids, sub.id)
	}
	res, err := s.db.Exec(`
		UPDATE graph_evidence
		SET evidence_status = 'superseded',
		    invalidated_by_revision_id = ?,
		    invalidated_reason = ?
		WHERE evidence_id IN (`+placeholderList(len(ids))+`)`,
		append([]any{revisionID, reason}, ids...)...)
	if err != nil {
		return 0, fmt.Errorf("SupersedeEvidenceNotIn update: %w", err)
	}
	changed, _ := res.RowsAffected()

	// One evidence_status event per transitioned row (uid backfilled for rows
	// written before evidence_uid existed), so replay reaches the same state.
	for _, sub := range subjects {
		if sub.uid == "" {
			sub.uid = EvidenceKey(sub.targetKind, sub.ownerKey, sub.sourceKind, sub.repoName,
				filePath, sub.lineStart, sub.extractorID, sub.polarity)
			if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`,
				sub.uid, sub.id); err != nil {
				return changed, fmt.Errorf("SupersedeEvidenceNotIn uid backfill: %w", err)
			}
		}
		domain := DomainFromNodeKey(sub.ownerKey)
		if sub.targetKind == "edge" {
			domain = domainFromEdgeKey(sub.ownerKey)
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain, RevisionID: revisionID,
			Kind: EvEvidenceStatus, Key: sub.uid, OwnerKey: sub.ownerKey,
			Fields: map[string]any{"status": "superseded"},
		}); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// currentStructuralRows is the predicate for "rows of extractorID that are still
// knowledge". Superseded and invalidated rows are history; stale rows are
// awaiting a verdict and re-extracting them is exactly the wrong batch to spend
// on, so the rules-pack backlog looks only at rows that currently hold.
const currentStructuralRows = `evidence_status IN ('valid','revalidated')`

// FilesWithExtractorVersionOtherThan lists distinct file paths whose current
// rows of extractorID were written by a rules pack other than version, oldest
// pack first, at most limit files (limit <= 0 means no bound).
//
// SECONDARY. The structural phase's own backlog is
// FilesWithStructuralHashNotOnPack, which answers for every file the phase
// looked at — including the ones that produced no evidence at all, and which
// this query therefore cannot see. This one reads the same fact off the rows
// that exist, for auditing a graph and for callers that have no domain in hand.
//
// Packs are integers written as strings, so the numeric CAST orders them ("10"
// sorts after "9", which a plain string compare gets backwards); the textual
// tiebreak keeps the order total when a version is not a number.
func (s *Store) FilesWithExtractorVersionOtherThan(extractorID, version string, limit int) ([]string, error) {
	q := `SELECT file_path FROM graph_evidence
	      WHERE extractor_id = ? AND extractor_version != ?
	        AND file_path IS NOT NULL AND file_path != ''
	        AND ` + currentStructuralRows + `
	      GROUP BY file_path
	      ORDER BY CAST(MIN(extractor_version) AS INTEGER) ASC, MIN(extractor_version) ASC, file_path ASC`
	args := []any{extractorID, version}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("FilesWithExtractorVersionOtherThan: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			return nil, fmt.Errorf("FilesWithExtractorVersionOtherThan scan: %w", err)
		}
		out = append(out, fp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("FilesWithExtractorVersionOtherThan rows: %w", err)
	}
	return out, nil
}

// CountFilesWithExtractorVersionOtherThan is
// FilesWithExtractorVersionOtherThan's predicate as a count, and SECONDARY for
// the same reason. The number the freshness line reports comes from
// CountStructuralHashesNotOnPack.
func (s *Store) CountFilesWithExtractorVersionOtherThan(extractorID, version string) (int, error) {
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(DISTINCT file_path) FROM graph_evidence
		WHERE extractor_id = ? AND extractor_version != ?
		  AND file_path IS NOT NULL AND file_path != ''
		  AND `+currentStructuralRows, extractorID, version).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("CountFilesWithExtractorVersionOtherThan: %w", err)
	}
	return n, nil
}

// EvidenceOwnersSupersededIn returns the distinct nodes and edges that LOST
// evidence in one revision — the rows SupersedeEvidenceNotIn transitioned.
//
// Superseding is the only half of the structural phase's write that the
// resolver cannot recompute trust for: the resolver recalculates whatever it
// writes evidence FOR, but an edge that just lost its last observation was
// never mentioned in this pass at all. Without recomputing these, an endpoint
// deleted from a file would keep its active edge and its old trust score, with
// nothing but superseded rows behind it — the graph asserting a route the
// source no longer has.
func (s *Store) EvidenceOwnersSupersededIn(revisionID int64) (nodeIDs, edgeIDs []int64, err error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT COALESCE(node_id, 0), COALESCE(edge_id, 0)
		FROM graph_evidence
		WHERE invalidated_by_revision_id = ? AND evidence_status = 'superseded'`, revisionID)
	if err != nil {
		return nil, nil, fmt.Errorf("EvidenceOwnersSupersededIn: %w", err)
	}
	defer rows.Close()
	seenNode, seenEdge := map[int64]bool{}, map[int64]bool{}
	for rows.Next() {
		var nodeID, edgeID int64
		if err := rows.Scan(&nodeID, &edgeID); err != nil {
			return nil, nil, fmt.Errorf("EvidenceOwnersSupersededIn scan: %w", err)
		}
		if nodeID > 0 && !seenNode[nodeID] {
			seenNode[nodeID] = true
			nodeIDs = append(nodeIDs, nodeID)
		}
		if edgeID > 0 && !seenEdge[edgeID] {
			seenEdge[edgeID] = true
			edgeIDs = append(edgeIDs, edgeID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("EvidenceOwnersSupersededIn rows: %w", err)
	}
	return nodeIDs, edgeIDs, nil
}

// EvidenceSummary is the per-target provenance digest a diagram element
// carries: how many rows back it and where the best one lives.
type EvidenceSummary struct {
	Count int    `json:"count"`
	Ref   string `json:"ref,omitempty"` // "file:line" (or "file") of the first valid positive row
	// Rejected counts positive rows verification could not confirm
	// (verification_status rejected or missing). They are not in Count —
	// PositiveConfidence ignores them too — but they are not nothing: a
	// fact whose only evidence was rejected is a different signal from a
	// fact that never had any.
	Rejected int `json:"rejected,omitempty"`
}

// EvidenceSummaries digests graph_evidence in one pass: counts and a
// best-evidence ref per node and per edge. Only positive rows that still
// stand (valid, revalidated, stale-awaiting-reverification) count;
// invalidated/superseded/negative rows do not. Ref prefers valid rows,
// then the lowest evidence_id, so it is stable across runs.
func (s *Store) EvidenceSummaries() (nodes map[int64]EvidenceSummary, edges map[int64]EvidenceSummary, err error) {
	// One index-backed scan in evidence_id order; the best ref per target
	// (valid > revalidated > stale, then lowest id) is resolved in Go so
	// SQLite never sorts the whole table.
	rows, err := s.db.Query(`
		SELECT target_kind, COALESCE(node_id,0), COALESCE(edge_id,0),
		       COALESCE(file_path,''), COALESCE(line_start,0), evidence_status,
		       COALESCE(verification_status,'')
		FROM graph_evidence
		WHERE evidence_polarity = 'positive'
		  AND evidence_status IN ('valid','revalidated','stale')
		  AND ` + notCertifiedSQL("graph_evidence") + `
		ORDER BY evidence_id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	rank := func(status string) int {
		switch status {
		case "valid":
			return 0
		case "revalidated":
			return 1
		}
		return 2
	}
	nodes = make(map[int64]EvidenceSummary)
	edges = make(map[int64]EvidenceSummary)
	refRank := map[[2]int64]int{} // (kind 0/1, id) → rank of the current ref
	for rows.Next() {
		var kind, file, status, verification string
		var nid, eid int64
		var line int
		if err := rows.Scan(&kind, &nid, &eid, &file, &line, &status, &verification); err != nil {
			return nil, nil, err
		}
		target, id, k := nodes, nid, [2]int64{0, nid}
		if kind == "edge" {
			target, id, k = edges, eid, [2]int64{1, eid}
		}
		sum := target[id]
		if VerificationRefutes(verification) {
			sum.Rejected++
			target[id] = sum
			continue
		}
		sum.Count++
		if file != "" {
			r := rank(status)
			if cur, ok := refRank[k]; !ok || r < cur {
				sum.Ref = file
				if line > 0 {
					sum.Ref = fmt.Sprintf("%s:%d", file, line)
				}
				refRank[k] = r
			}
		}
		target[id] = sum
	}
	return nodes, edges, rows.Err()
}

// ListEvidenceByEdgeIDs loads evidence rows for many edges in one query,
// keyed by edge id (an arrow's component edges resolve in one round trip).
func (s *Store) ListEvidenceByEdgeIDs(ids []int64) (map[int64][]EvidenceRow, error) {
	out := make(map[int64][]EvidenceRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[start:end]
		placeholders := strings.Repeat("?,", len(part))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := s.queryEvidenceArgs("e.edge_id IN ("+placeholders+")", args...)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.EdgeID] = append(out[r.EdgeID], r)
		}
	}
	return out, nil
}

// refutedVerification lists the verification statuses of a positive row that
// verification could not confirm: the claim was not found in the file
// (rejected) or the file is gone (missing). Such a row asserts nothing, so it
// is never live positive evidence. One definition for trust (graph/trust.go),
// the evidence summaries and the SQL of RetireUnbackedByFiles.
var refutedVerification = []string{"rejected", "missing"}

// VerificationRefutes reports whether a row's verification status means the
// row asserts nothing.
func VerificationRefutes(status string) bool {
	for _, r := range refutedVerification {
		if status == r {
			return true
		}
	}
	return false
}

// refutedListSQL is the quoted list behind the SQL predicates.
func refutedListSQL() string {
	quoted := make([]string, len(refutedVerification))
	for i, r := range refutedVerification {
		quoted[i] = "'" + r + "'"
	}
	return strings.Join(quoted, ",")
}

// refutedSQL holds for the rows VerificationRefutes rejects.
func refutedSQL(alias string) string {
	return "COALESCE(" + alias + ".verification_status,'') IN (" + refutedListSQL() + ")"
}

// notRefutedSQL holds for every row that VerificationRefutes does not reject.
func notRefutedSQL(alias string) string {
	return "COALESCE(" + alias + ".verification_status,'') NOT IN (" + refutedListSQL() + ")"
}

// SupersedeOtherDecisions withdraws every live certification/rejection row of
// a node or edge except keepEvidenceID, so one decision stands per target (the
// latest wins, whatever its polarity or reviewer). The status change is
// journaled like any other. ownerKind is "node" or "edge".
func (s *Store) SupersedeOtherDecisions(ownerKind string, ownerID int64, ownerKey string, keepEvidenceID int64) error {
	ownerCol, domain := "node_id", DomainFromNodeKey(ownerKey)
	if ownerKind == "edge" {
		ownerCol, domain = "edge_id", domainFromEdgeKey(ownerKey)
	}
	rows, err := s.db.Query(`
		SELECT evidence_id, COALESCE(evidence_uid,''), COALESCE(repo_name,''),
		       COALESCE(file_path,''), COALESCE(line_start,0), extractor_id, evidence_polarity
		FROM graph_evidence
		WHERE `+ownerCol+` = ? AND source_kind = ? AND evidence_id <> ?
		  AND evidence_status IN ('valid','revalidated','stale')`, ownerID, CertifiedSourceKind, keepEvidenceID)
	if err != nil {
		return fmt.Errorf("SupersedeOtherDecisions select: %w", err)
	}
	type sub struct {
		id                     int64
		uid, repo, file, extID string
		line                   int
		polarity               string
	}
	var subs []sub
	for rows.Next() {
		var r sub
		if err := rows.Scan(&r.id, &r.uid, &r.repo, &r.file, &r.line, &r.extID, &r.polarity); err != nil {
			rows.Close()
			return fmt.Errorf("SupersedeOtherDecisions scan: %w", err)
		}
		subs = append(subs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range subs {
		if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_status='superseded' WHERE evidence_id = ?`, r.id); err != nil {
			return fmt.Errorf("SupersedeOtherDecisions update: %w", err)
		}
		if r.uid == "" {
			r.uid = EvidenceKey(ownerKind, ownerKey, CertifiedSourceKind, r.repo, r.file, r.line, r.extID, r.polarity)
			if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, r.uid, r.id); err != nil {
				return fmt.Errorf("SupersedeOtherDecisions uid: %w", err)
			}
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domain, Kind: EvEvidenceStatus, Key: r.uid, OwnerKey: ownerKey,
			Fields: map[string]any{"status": "superseded"},
		}); err != nil {
			return err
		}
	}
	return nil
}

// ListLiveEdgeEvidenceMarked lists the valid rows of edge evidence whose assertion holds marker (a
// quoted fragment of the JSON, such as `"derived":"gql-use`) on an edge whose source node key
// contains fromContains. A pass that derives facts from other files (an operation used in a file it is
// not defined in) finds with it what an earlier run derived.
func (s *Store) ListLiveEdgeEvidenceMarked(marker, fromContains string) ([]EvidenceRow, error) {
	rows, err := s.db.Query(`
		SELECT e.evidence_id, COALESCE(e.file_path,''), COALESCE(e.line_start,0), COALESCE(e.assertion,'')
		FROM graph_evidence e JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE e.target_kind = 'edge' AND e.evidence_status IN ('valid','revalidated')
		  AND e.evidence_polarity = 'positive' AND instr(e.assertion, ?) > 0
		  AND instr(ed.from_node_key, ?) > 0
		ORDER BY e.evidence_id`, marker, fromContains)
	if err != nil {
		return nil, fmt.Errorf("ListLiveEdgeEvidenceMarked: %w", err)
	}
	defer rows.Close()
	var out []EvidenceRow
	for rows.Next() {
		var r EvidenceRow
		if err := rows.Scan(&r.EvidenceID, &r.FilePath, &r.LineStart, &r.Assertion); err != nil {
			return nil, fmt.Errorf("ListLiveEdgeEvidenceMarked scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SupersedeEvidenceByIDs makes the given valid rows superseded by revisionID, journaled like
// SupersedeEvidenceNotIn. reason is written to invalidated_reason.
func (s *Store) SupersedeEvidenceByIDs(ids []int64, revisionID int64, reason string) (int64, error) {
	return s.supersedeEvidenceByIDs(ids, revisionID, reason, "'valid','revalidated'")
}

// SupersedeStaleReadings closes the scan, AST and resolve rows a completed
// reading left stale. The owner can still be active on another file's evidence,
// or already inactive in a restored snapshot. Neither tells us which files were
// read. Leave other files, other domains and other writers alone.
func (s *Store) SupersedeStaleReadings(domain string, files []string, revisionID int64) (int64, error) {
	var ids []int64
	skipOwned, ownedArgs := notOwnedByAnotherWriter("e.")
	for _, part := range chunkStrings(files, sqlVarChunk) {
		args := make([]any, 0, len(part)+1+len(ownedArgs))
		for _, path := range part {
			args = append(args, path)
		}
		args = append(args, domain)
		rows, err := s.db.Query(`
			SELECT e.evidence_id FROM graph_evidence e
			LEFT JOIN graph_edges ed ON ed.edge_id = e.edge_id
			JOIN graph_nodes n ON n.node_id = COALESCE(e.node_id, ed.from_node_id)
			WHERE e.file_path IN (`+placeholderList(len(part))+`) AND n.domain_key = ?
			  AND e.evidence_status = 'stale'
			  AND (e.extractor_id IN ('chronicle-scan','chronicle-ast') OR e.extractor_id LIKE 'chronicle:resolve:%')
			  AND (e.valid_to_revision_id IS NULL OR e.valid_to_revision_id = 0)
			  AND `+notSignalSQL("e")+` AND `+notCertifiedSQL("e")+skipOwned+` ORDER BY e.evidence_id`, append(args, ownedArgs...)...)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}
	return s.supersedeEvidenceByIDs(ids, revisionID, "not restated by the new reading", "'stale'")
}

// reopenEvidenceAsStale puts one closed row (superseded, invalidated) back to stale: the claim it states is
// waiting for verification again. A journaled status change, like every other.
func (s *Store) reopenEvidenceAsStale(evidenceID int64) error {
	var uid, targetKind, ownerKey, sourceKind, repoName, file, ext, polarity string
	var line int
	err := s.db.QueryRow(`
		SELECT COALESCE(e.evidence_uid,''), e.target_kind, COALESCE(n.node_key, ed.edge_key, ''),
		       e.source_kind, COALESCE(e.repo_name,''), COALESCE(e.file_path,''), COALESCE(e.line_start,0),
		       e.extractor_id, e.evidence_polarity
		FROM graph_evidence e
		LEFT JOIN graph_nodes n ON e.node_id = n.node_id
		LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
		WHERE e.evidence_id = ? AND e.evidence_status IN ('superseded','invalidated')`, evidenceID).
		Scan(&uid, &targetKind, &ownerKey, &sourceKind, &repoName, &file, &line, &ext, &polarity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reopenEvidenceAsStale select: %w", err)
	}
	if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_status = 'stale' WHERE evidence_id = ?`, evidenceID); err != nil {
		return fmt.Errorf("reopenEvidenceAsStale update: %w", err)
	}
	if uid == "" {
		uid = EvidenceKey(targetKind, ownerKey, sourceKind, repoName, file, line, ext, polarity)
		if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, uid, evidenceID); err != nil {
			return fmt.Errorf("reopenEvidenceAsStale uid backfill: %w", err)
		}
	}
	domain := DomainFromNodeKey(ownerKey)
	if targetKind == "edge" {
		domain = domainFromEdgeKey(ownerKey)
	}
	return s.appendEvent(journalEvent{
		DomainKey: domain, Kind: EvEvidenceStatus, Key: uid, OwnerKey: ownerKey,
		Fields: map[string]any{"status": "stale"},
	})
}

func (s *Store) supersedeEvidenceByIDs(ids []int64, revisionID int64, reason, fromStatuses string) (int64, error) {
	var total int64
	for _, part := range chunkInt64s(ids, sqlVarChunk) {
		where := `e.evidence_id IN (` + placeholderList(len(part)) + `) AND e.evidence_status IN (` + fromStatuses + `)`
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		type subject struct {
			id                                                   int64
			uid, targetKind, ownerKey, sourceKind, repoName, ext string
			file, polarity                                       string
			lineStart                                            int
		}
		q, err := s.db.Query(`
			SELECT e.evidence_id, COALESCE(e.evidence_uid,''), e.target_kind, COALESCE(n.node_key, ed.edge_key, ''),
			       e.source_kind, COALESCE(e.repo_name,''), COALESCE(e.file_path,''), COALESCE(e.line_start,0),
			       e.extractor_id, e.evidence_polarity
			FROM graph_evidence e
			LEFT JOIN graph_nodes n ON e.node_id = n.node_id
			LEFT JOIN graph_edges ed ON e.edge_id = ed.edge_id
			WHERE `+where, args...)
		if err != nil {
			return total, fmt.Errorf("SupersedeEvidenceByIDs select: %w", err)
		}
		var subjects []subject
		for q.Next() {
			var sub subject
			if err := q.Scan(&sub.id, &sub.uid, &sub.targetKind, &sub.ownerKey, &sub.sourceKind, &sub.repoName,
				&sub.file, &sub.lineStart, &sub.ext, &sub.polarity); err != nil {
				q.Close()
				return total, fmt.Errorf("SupersedeEvidenceByIDs scan: %w", err)
			}
			subjects = append(subjects, sub)
		}
		q.Close()
		if err := q.Err(); err != nil {
			return total, err
		}
		if len(subjects) == 0 {
			continue
		}
		upd := make([]any, 0, len(subjects)+2)
		upd = append(upd, revisionID, reason)
		for _, sub := range subjects {
			upd = append(upd, sub.id)
		}
		res, err := s.db.Exec(`UPDATE graph_evidence SET evidence_status = 'superseded', invalidated_by_revision_id = ?,
			invalidated_reason = ? WHERE evidence_id IN (`+placeholderList(len(subjects))+`)`, upd...)
		if err != nil {
			return total, fmt.Errorf("SupersedeEvidenceByIDs update: %w", err)
		}
		n, _ := res.RowsAffected()
		total += n
		for _, sub := range subjects {
			if sub.uid == "" {
				sub.uid = EvidenceKey(sub.targetKind, sub.ownerKey, sub.sourceKind, sub.repoName, sub.file, sub.lineStart, sub.ext, sub.polarity)
				if _, err := s.db.Exec(`UPDATE graph_evidence SET evidence_uid = ? WHERE evidence_id = ?`, sub.uid, sub.id); err != nil {
					return total, fmt.Errorf("SupersedeEvidenceByIDs uid backfill: %w", err)
				}
			}
			domain := DomainFromNodeKey(sub.ownerKey)
			if sub.targetKind == "edge" {
				domain = domainFromEdgeKey(sub.ownerKey)
			}
			if err := s.appendEvent(journalEvent{
				DomainKey: domain, RevisionID: revisionID, Kind: EvEvidenceStatus, Key: sub.uid, OwnerKey: sub.ownerKey,
				Fields: map[string]any{"status": "superseded"},
			}); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func chunkInt64s(ids []int64, n int) [][]int64 {
	var out [][]int64
	for len(ids) > 0 {
		k := n
		if k > len(ids) {
			k = len(ids)
		}
		out = append(out, ids[:k])
		ids = ids[k:]
	}
	return out
}
