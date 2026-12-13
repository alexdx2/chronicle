package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// FactSchemaVersion is the current version of the graph.jsonl fact schema.
// It mirrors snapshot.FactSchema — store cannot import the snapshot package
// to read it directly without risking an import cycle (snapshot is the
// higher-level package built on top of store), so this constant is the
// store-side source of truth; snapshot.FactSchema is expected to equal it.
// Version 2: the compact fact schema with mount facts (spec W11); files read under version 1 are read again.
const FactSchemaVersion = 2

// Model coverage outcomes record what reached graph resolution for a file.
const (
	ModelCoverageFacts               = "model_facts"
	ModelCoverageEmpty               = "model_empty"
	ModelCoverageEmptyWithCandidates = "model_empty_with_candidates"
)

// IsModelReadingStatus says whether a coverage status records a finished model
// reading of the file (with facts or without), as opposed to a skipped, failed
// or legacy row.
func IsModelReadingStatus(status string) bool {
	switch status {
	case ModelCoverageFacts, ModelCoverageEmpty, ModelCoverageEmptyWithCandidates:
		return true
	}
	return false
}

// CoverageRow is one row of file_coverage: what one extractor saw the last
// time it looked at one file — its outcome (Status) and the git blob of the
// file's content at that moment (BlobSHA).
type CoverageRow struct {
	DomainKey        string
	FilePath         string
	ExtractorID      string
	ExtractorVersion string
	Status           string
	BlobSHA          string
	// ObservedAt is the UTC RFC 3339 time of the observation. UpsertCoverage
	// stamps "now" (millisecond resolution, so same-second observations still
	// order) when it is empty; ListCoverage always fills it.
	ObservedAt string
	// HasFileBlob/FileBlobSHA carry the file-level blob of a snapshot this row
	// was restored from, exactly as exported (possibly empty). A snapshot's
	// per-file blob and its per-extractor blobs are separate facts; the row's
	// own BlobSHA is the extractor's, and this keeps the file's, so a restore
	// followed by an export reproduces the record. Any later observation of the
	// row (UpsertCoverage without it) drops the marker.
	HasFileBlob bool
	FileBlobSHA string
}

// UpsertCoverage records what an extractor observed the last time it looked
// at a file: BlobSHA is computed from the file on disk at report time (see
// gitutil.BlobSHA / gitutil.FileBlobSHA), Status is the outcome it reported
// (e.g. a scan_extractions status). One row per (domain_key, file_path,
// extractor_id) — re-observation overwrites the previous row in place.
func (s *Store) UpsertCoverage(c CoverageRow) error {
	var fileBlobArg any // NULL: no marker
	if c.HasFileBlob {
		fileBlobArg = c.FileBlobSHA
	}
	_, err := s.db.Exec(`
		INSERT INTO file_coverage
		  (domain_key, file_path, extractor_id, extractor_version, status, blob_sha, observed_at, file_blob_sha)
		VALUES (?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), strftime('%Y-%m-%dT%H:%M:%fZ','now')), ?)
		ON CONFLICT(domain_key, file_path, extractor_id) DO UPDATE SET
			extractor_version = excluded.extractor_version,
			status            = excluded.status,
			blob_sha          = excluded.blob_sha,
			observed_at       = excluded.observed_at,
			file_blob_sha     = excluded.file_blob_sha
	`, c.DomainKey, c.FilePath, c.ExtractorID, c.ExtractorVersion, c.Status, c.BlobSHA, c.ObservedAt, fileBlobArg)
	if err != nil {
		return fmt.Errorf("UpsertCoverage: %w", err)
	}
	return nil
}

// ListCoverage returns file_coverage rows for domainKey, or every domain when
// domainKey is "", ordered by file_path then extractor_id.
func (s *Store) ListCoverage(domainKey string) ([]CoverageRow, error) {
	q := `SELECT domain_key, file_path, extractor_id, extractor_version, status, blob_sha, observed_at, file_blob_sha
	      FROM file_coverage`
	var args []any
	if domainKey != "" {
		q += ` WHERE domain_key = ?`
		args = append(args, domainKey)
	}
	q += ` ORDER BY file_path, extractor_id`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("ListCoverage: %w", err)
	}
	defer rows.Close()
	var out []CoverageRow
	for rows.Next() {
		var c CoverageRow
		var fileBlob sql.NullString
		if err := rows.Scan(&c.DomainKey, &c.FilePath, &c.ExtractorID,
			&c.ExtractorVersion, &c.Status, &c.BlobSHA, &c.ObservedAt, &fileBlob); err != nil {
			return nil, fmt.Errorf("ListCoverage scan: %w", err)
		}
		c.HasFileBlob, c.FileBlobSHA = fileBlob.Valid, fileBlob.String
		out = append(out, c)
	}
	return out, rows.Err()
}

// ClearCoverageBlob blanks blob_sha for every extractor's coverage row on
// (domainKey, filePath) — the file becomes stale: still a known file, but its
// last-observed content is no longer trusted.
func (s *Store) ClearCoverageBlob(domainKey, filePath string) error {
	_, err := s.db.Exec(`UPDATE file_coverage SET blob_sha = '', file_blob_sha = NULL WHERE domain_key = ? AND file_path = ?`,
		domainKey, filePath)
	if err != nil {
		return fmt.Errorf("ClearCoverageBlob: %w", err)
	}
	return nil
}

// DeleteCoverageFiles removes every extractor's coverage row of domainKey for
// the given files: the files are gone from the tree. file_coverage is local
// state (not a graph table), so nothing is journaled.
func (s *Store) DeleteCoverageFiles(domainKey string, files []string) error {
	for _, part := range chunkStrings(files, sqlVarChunk) {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := []any{domainKey}
		for _, f := range part {
			args = append(args, f)
		}
		if _, err := s.db.Exec(`DELETE FROM file_coverage WHERE domain_key = ? AND file_path IN (`+marks+`)`, args...); err != nil {
			return fmt.Errorf("DeleteCoverageFiles: %w", err)
		}
	}
	return nil
}

// DeleteCoverageOf removes one extractor's coverage rows of domainKey for the
// given files, so the next run reads them again. Other extractors' rows stay.
func (s *Store) DeleteCoverageOf(domainKey, extractorID string, files []string) error {
	for _, part := range chunkStrings(files, sqlVarChunk) {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := []any{domainKey, extractorID}
		for _, f := range part {
			args = append(args, f)
		}
		if _, err := s.db.Exec(`DELETE FROM file_coverage WHERE domain_key = ? AND extractor_id = ? AND file_path IN (`+marks+`)`, args...); err != nil {
			return fmt.Errorf("DeleteCoverageOf: %w", err)
		}
	}
	return nil
}
