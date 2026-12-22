package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// extractPrimaryKind returns the "kind" from the first fact in a JSON array.
func extractPrimaryKind(factsJSON string) string {
	var facts []struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(factsJSON), &facts); err != nil || len(facts) == 0 {
		return ""
	}
	return facts[0].Kind
}

// ExtractionRow represents facts extracted from a single file during scan.
type ExtractionRow struct {
	ExtractionID   int64  `json:"extraction_id"`
	RevisionID     int64  `json:"revision_id"`
	DomainKey      string `json:"domain_key"`
	FilePath       string `json:"file_path"`
	Status         string `json:"status"`              // extracted, no_runtime_architecture, config_only, type_only, generated, skipped, failed, resolved
	FromType       string `json:"from_type,omitempty"` // controller, module, provider — set by agent at file level
	ExtractionRole string `json:"extraction_role"`     // ast, llm_single, llm_vote, llm_merged
	VoteGroup      string `json:"vote_group,omitempty"`
	VoteIndex      int    `json:"vote_index"`
	FactsJSON      string `json:"facts_json"`
	ErrorMessage   string `json:"error_message,omitempty"`
	// Metadata is a free-form JSON object attached to the extraction row.
	// The deterministic resolver writes {"unresolved":[{kind,name,candidates}]}
	// here — the names it saw but refused to turn into an edge.
	Metadata string `json:"metadata,omitempty"`
	// BlobSHA is the git blob of the content this reading was made from. ""
	// means unknown (rows written before the column existed, or a file that
	// could not be read at commit time); such a row is never reused by another
	// revision.
	BlobSHA   string `json:"blob_sha,omitempty"`
	CreatedAt string `json:"created_at"`
}

// SaveExtraction stores facts extracted from a file by an agent.
// role: "ast", "llm_single", "llm_vote". voteGroup/voteIndex for voting mode.
func (s *Store) SaveExtraction(revisionID int64, domainKey, filePath, status, fromType, factsJSON, errorMessage string) (int64, error) {
	return s.SaveExtractionWithVote(revisionID, domainKey, filePath, status, fromType, factsJSON, errorMessage, "single", "", 0)
}

// SaveExtractionWithVote stores facts with voting metadata.
func (s *Store) SaveExtractionWithVote(revisionID int64, domainKey, filePath, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int) (int64, error) {
	id, _, err := s.SaveExtractionWithOutcome(revisionID, domainKey, filePath, status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex)
	return id, err
}

// SaveExtractionWithOutcome saves an extraction and additionally reports
// whether the facts were actually stored (written=false means dedup returned
// an existing row and the new facts were discarded). Callers surfacing scan
// progress must use this — the 2026-07-05 otopoint scans lost every phase-2
// flow artifact silently because the plain save hid the dedup outcome.
//
// Roles:
//   - "llm_vote": always INSERT (each vote independent)
//   - "flow": phase-2 flow facts — dedup ONLY within role='flow' for the same
//     file (a phase-1 row must never swallow them); re-commit refreshes in place
//   - anything else: dedup by domain+file against non-flow rows
func (s *Store) SaveExtractionWithOutcome(revisionID int64, domainKey, filePath, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int) (int64, bool, error) {
	return s.SaveExtractionAt(revisionID, domainKey, filePath, "", status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex)
}

// SaveExtractionAt is SaveExtractionWithOutcome plus the git blob of the content
// the reading was made from. Dedup (default role): an existing row is reused
// only when it is in the same revision AND has the same blob. The old function
// calls it with blob "".
//
// Why both: a persistent database serves feature branches and main, so a row
// of another revision says nothing about the tree being scanned (revision
// numbers are not git ancestry), and a row of the same revision made from other
// bytes (the working tree was edited mid-run) is a reading of other content.
// Deduping against either discarded the model's answer for the file.
func (s *Store) SaveExtractionAt(revisionID int64, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int) (int64, bool, error) {
	id, written, _, err := s.saveExtractionAt(revisionID, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex, false)
	return id, written, err
}

// ReplaceExtractionAt accepts a successful fresh reading of unchanged content.
// Failed attempts keep the prior reading; other revisions and extraction roles
// retain their independent readings.
//
// An EMPTY successful re-read (no model fact where the stored reading of the
// same revision and blob holds some) never overwrites that reading: it is kept,
// and the discrepancy is recorded on its row (metadata.empty_rereads, a count).
// ReplaceExtractionAtReport tells the caller when that happened.
func (s *Store) ReplaceExtractionAt(revisionID int64, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int) (int64, bool, error) {
	id, written, _, err := s.ReplaceExtractionAtReport(revisionID, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex)
	return id, written, err
}

// ReplaceExtractionAtReport is ReplaceExtractionAt that also reports keptPrior:
// the new reading was empty, the stored one held facts and was kept (written is
// false then, and the stored row's metadata.empty_rereads was incremented).
func (s *Store) ReplaceExtractionAtReport(revisionID int64, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int) (id int64, written, keptPrior bool, err error) {
	return s.saveExtractionAt(revisionID, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex, true)
}

func (s *Store) saveExtractionAt(revisionID int64, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int, replace bool) (id int64, written, keptPrior bool, err error) {
	id, written, keptPrior, err = s.saveExtractionAtInner(revisionID, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup, voteIndex, replace)
	return
}

func (s *Store) saveExtractionAtInner(revisionID int64, domainKey, filePath, blobSHA, status, fromType, factsJSON, errorMessage, role, voteGroup string, voteIndex int, replace bool) (int64, bool, bool, error) {
	if factsJSON == "" {
		factsJSON = "[]"
	}

	insert := func() (int64, bool, bool, error) {
		res, err := s.db.Exec(`
			INSERT INTO scan_extractions (revision_id, domain_key, file_path, blob_sha, status, from_type, extraction_role, vote_group, vote_index, facts_json, error_message)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, revisionID, domainKey, filePath, blobSHA, status, fromType, role, voteGroup, voteIndex, factsJSON, nullableStr(errorMessage))
		if err != nil {
			return 0, false, false, fmt.Errorf("SaveExtraction: %w", err)
		}
		id, err := res.LastInsertId()
		return id, true, false, err
	}

	// llm_vote: always INSERT (no dedup — each vote is independent)
	if role == "llm_vote" {
		return insert()
	}

	// flow: dedup within role='flow' only; refresh in place on re-commit of the
	// same revision and blob. A flow reading of other content is a new row, or a
	// tree at the old blob would adopt flows read from the new one.
	if role == "flow" {
		var existingID int64
		err := s.db.QueryRow(`
			SELECT extraction_id FROM scan_extractions
			WHERE domain_key = ? AND file_path = ? AND extraction_role = 'flow'
			  AND revision_id = ? AND blob_sha = ?
			ORDER BY extraction_id DESC LIMIT 1
		`, domainKey, filePath, revisionID, blobSHA).Scan(&existingID)
		if err == nil {
			_, uerr := s.db.Exec(`UPDATE scan_extractions SET facts_json = ?, from_type = ?, status = ?, error_message = ? WHERE extraction_id = ?`,
				factsJSON, fromType, status, nullableStr(errorMessage), existingID)
			if uerr != nil {
				return 0, false, false, fmt.Errorf("SaveExtraction: %w", uerr)
			}
			return existingID, true, false, nil
		}
		return insert()
	}

	// ast / llm_single / default: dedup by domain + file against rows that
	// belong to the same conversation. A flow row is phase 2's, and a
	// structural row is the refresh phase's standing answer for the file
	// (StructuralExtractionRole) — deduping a scan's reading against either
	// would throw the scan's facts away.
	var existingID int64
	var existingFacts string
	err := s.db.QueryRow(`
		SELECT extraction_id, facts_json FROM scan_extractions
		WHERE domain_key = ? AND file_path = ? AND revision_id = ? AND blob_sha = ?
		  AND COALESCE(extraction_role,'single') NOT IN ('flow', '`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')
		ORDER BY extraction_id DESC LIMIT 1
	`, domainKey, filePath, revisionID, blobSHA).Scan(&existingID, &existingFacts)
	if err == nil {
		if replace && (status == "extracted" || status == "no_runtime_architecture" || status == "config_only" || status == "type_only") {
			if emptyRereadOf(existingFacts, factsJSON) {
				// The fresh reading found nothing where the stored one found
				// something: keep what was read, and say so on its row.
				if _, err := s.db.Exec(`UPDATE scan_extractions SET metadata = json_set(CASE WHEN json_valid(metadata) THEN metadata ELSE '{}' END, '$.empty_rereads', COALESCE(json_extract(CASE WHEN json_valid(metadata) THEN metadata ELSE '{}' END, '$.empty_rereads'), 0) + 1) WHERE extraction_id = ?`, existingID); err != nil {
					return 0, false, false, fmt.Errorf("record empty re-read: %w", err)
				}
				return existingID, false, true, nil
			}
			_, err := s.db.Exec(`UPDATE scan_extractions SET facts_json = ?, from_type = ?, status = ?, extraction_role = ?, error_message = NULL, metadata = '{}' WHERE extraction_id = ?`, factsJSON, fromType, status, role, existingID)
			if err != nil {
				return 0, false, false, fmt.Errorf("replace extraction: %w", err)
			}
			return existingID, true, false, nil
		}
		if factsJSON == "[]" || factsJSON == "" {
			return existingID, false, false, nil
		}
		if existingFacts == "[]" || existingFacts == "" {
			s.db.Exec(`UPDATE scan_extractions SET facts_json = ?, from_type = ?, status = 'extracted', extraction_role = ? WHERE extraction_id = ?`, factsJSON, fromType, role, existingID)
			return existingID, true, false, nil
		}
		// A stored row that holds no model fact is the parser's placeholder,
		// not a reading to protect: the model's answer replaces it in place and
		// the row is open again, so the next resolve reads it. A row that
		// already holds a model fact keeps first-writer-wins below.
		if !holdsModelFact(existingFacts) && holdsModelFact(factsJSON) {
			if _, err := s.db.Exec(`UPDATE scan_extractions SET facts_json = ?, from_type = ?, status = 'extracted', extraction_role = ? WHERE extraction_id = ?`, factsJSON, fromType, role, existingID); err != nil {
				return 0, false, false, fmt.Errorf("SaveExtraction: replace parser-only row: %w", err)
			}
			return existingID, true, false, nil
		}
		// Same primary fact kind already stored for this file — dedup.
		//
		// Scoped to the same conversation, exactly like the lookup above. The
		// structural phase records an import fact for nearly every file it
		// reads, so an unscoped match hit ITS standing row for any scan row
		// whose first fact was an import: the scan's facts were dropped
		// (written=false), chronicle_import_extractions reported the file as
		// deduped, and the id handed back belonged to another writer's row.
		primaryKind := extractPrimaryKind(factsJSON)
		var existingWithKind int64
		if primaryKind != "" {
			s.db.QueryRow(`
				SELECT extraction_id FROM scan_extractions
				WHERE domain_key = ? AND file_path = ? AND revision_id = ? AND blob_sha = ? AND facts_json LIKE ?
				  AND COALESCE(extraction_role,'single') NOT IN ('flow', '`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')
				LIMIT 1
			`, domainKey, filePath, revisionID, blobSHA, "%\"kind\":\""+primaryKind+"\"%").Scan(&existingWithKind)
			if existingWithKind > 0 {
				return existingWithKind, false, false, nil
			}
		}
	}

	return insert()
}

// StructuralExtractionRole marks the row the deterministic structural phase
// keeps for a file. It is its own role because the phase REPLACES its previous
// answer on every run, while every other role's dedup exists to stop a second
// writer overwriting the first: SaveExtraction would have handed the phase back
// the row from the previous commit and silently discarded the new facts, so the
// file's structure could never change again.
const StructuralExtractionRole = "structural"

// DepsExtractionRole marks the standing rows of the deterministic dependency
// pass: one row per manifest file, replaced on every run. Like the structural
// phase's rows they belong to another writer than a scan and are excluded from
// every scan-owned listing, dedup and resolve.
const DepsExtractionRole = "deps"

// StructuralOutcomeUnreadable marks a standing structural row whose file could
// not be read at all, as against one the parser choked on.
//
// scan_extractions.status is a CHECK enum with no room for a new value, so both
// land as 'failed' and the difference rides in metadata. It is worth keeping:
// a parse failure is a file to hand a model, an unread file is a file to look
// at again, and reporting them as one number would ask for the wrong fix.
const StructuralOutcomeUnreadable = "unreadable"

// SaveStructuralExtraction stores the structural phase's answer for one file,
// replacing its previous one and re-pointing it at the revision now being
// resolved. One row per (domain, file) — this is a standing answer, not a
// history; the history lives in the evidence rows it justifies.
//
// outcome is written to metadata as structural_outcome; empty means the plain
// reading of status.
func (s *Store) SaveStructuralExtraction(revisionID int64, domainKey, filePath, status, fromType, factsJSON, errorMessage, outcome string) (int64, error) {
	metadata := "{}"
	if outcome != "" {
		buf, err := json.Marshal(map[string]string{"structural_outcome": outcome})
		if err != nil {
			return 0, fmt.Errorf("SaveStructuralExtraction: %w", err)
		}
		metadata = string(buf)
	}
	return s.saveStandingExtraction(revisionID, domainKey, filePath, StructuralExtractionRole, status, fromType, factsJSON, errorMessage, metadata)
}

// SaveStandingExtraction is the standing-row upsert for any role that keeps one
// row per (domain, file): the previous answer is replaced and re-pointed at
// revisionID. The structural phase and the deps pass both write through it.
func (s *Store) SaveStandingExtraction(revisionID int64, domainKey, filePath, role, status, fromType, factsJSON, errorMessage string) (int64, error) {
	return s.saveStandingExtraction(revisionID, domainKey, filePath, role, status, fromType, factsJSON, errorMessage, "{}")
}

func (s *Store) saveStandingExtraction(revisionID int64, domainKey, filePath, role, status, fromType, factsJSON, errorMessage, metadata string) (int64, error) {
	if factsJSON == "" {
		factsJSON = "[]"
	}
	var existingID int64
	err := s.db.QueryRow(`
		SELECT extraction_id FROM scan_extractions
		WHERE domain_key = ? AND file_path = ? AND extraction_role = ?
		ORDER BY extraction_id DESC LIMIT 1
	`, domainKey, filePath, role).Scan(&existingID)
	if err == nil {
		// metadata is reset with the facts: the unresolved names recorded on
		// the row describe the answer being replaced, not the new one.
		if _, uerr := s.db.Exec(`
			UPDATE scan_extractions
			SET revision_id = ?, status = ?, from_type = ?, facts_json = ?,
			    error_message = ?, metadata = ?
			WHERE extraction_id = ?`,
			revisionID, status, fromType, factsJSON, nullableStr(errorMessage), metadata, existingID); uerr != nil {
			return 0, fmt.Errorf("SaveStandingExtraction %q: %w", role, uerr)
		}
		return existingID, nil
	}
	res, err := s.db.Exec(`
		INSERT INTO scan_extractions (revision_id, domain_key, file_path, status, from_type, extraction_role, vote_index, facts_json, error_message, metadata)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?)
	`, revisionID, domainKey, filePath, status, fromType, role, factsJSON, nullableStr(errorMessage), metadata)
	if err != nil {
		return 0, fmt.Errorf("SaveStandingExtraction %q: %w", role, err)
	}
	return res.LastInsertId()
}

// DeleteStructuralExtraction forgets the phase's standing row for one file.
// Called when the file is gone: a deleted file's `failed` row would otherwise
// keep it in the retry set forever, spending a batch slot per run on something
// that cannot come back.
func (s *Store) DeleteStructuralExtraction(domainKey, filePath string) error {
	if _, err := s.db.Exec(`DELETE FROM scan_extractions
		WHERE domain_key = ? AND file_path = ? AND extraction_role = ?`,
		domainKey, filePath, StructuralExtractionRole); err != nil {
		return fmt.Errorf("DeleteStructuralExtraction %q: %w", filePath, err)
	}
	return nil
}

// DeleteStandingExtraction forgets a standing row of any role for one file.
func (s *Store) DeleteStandingExtraction(domainKey, filePath, role string) error {
	if _, err := s.db.Exec(`DELETE FROM scan_extractions
		WHERE domain_key = ? AND file_path = ? AND extraction_role = ?`,
		domainKey, filePath, role); err != nil {
		return fmt.Errorf("DeleteStandingExtraction %q %q: %w", role, filePath, err)
	}
	return nil
}

// StructuralFailures lists the files whose STANDING structural answer is "no
// answer", split by why. They are two different disclosures and one retry set:
// the phase re-targets both on every run, and the freshness line reports them
// as "failed to parse" and "not read" separately.
//
// Standing, not historical: there is one row per (domain, file), so a file
// that failed three runs ago is still here — which is the point. Counting the
// last run's stamp instead let a failure disappear the moment any other commit
// landed.
func (s *Store) StructuralFailures(domainKey string) (failed, unreadable []string, err error) {
	rows, qerr := s.db.Query(`
		SELECT file_path, COALESCE(metadata,'{}') FROM scan_extractions
		WHERE domain_key = ? AND extraction_role = ? AND status = 'failed'
		ORDER BY file_path`, domainKey, StructuralExtractionRole)
	if qerr != nil {
		return nil, nil, fmt.Errorf("StructuralFailures: %w", qerr)
	}
	defer rows.Close()
	for rows.Next() {
		var path, metadata string
		if err := rows.Scan(&path, &metadata); err != nil {
			return nil, nil, fmt.Errorf("StructuralFailures scan: %w", err)
		}
		var m struct {
			Outcome string `json:"structural_outcome"`
		}
		_ = json.Unmarshal([]byte(metadata), &m)
		if m.Outcome == StructuralOutcomeUnreadable {
			unreadable = append(unreadable, path)
		} else {
			failed = append(failed, path)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("StructuralFailures rows: %w", err)
	}
	return failed, unreadable, nil
}

// ListScanExtractions is ListExtractions without the structural phase's
// standing rows — what a SCAN's coverage, counts and file index are about. The
// phase writes one row per file that outlives the revision it was last
// resolved on, so counting it as part of a scan's work would report files the
// scan never touched.
func (s *Store) ListScanExtractions(revisionID int64, domainKey string) ([]ExtractionRow, error) {
	all, err := s.ListExtractions(revisionID, domainKey)
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, e := range all {
		if e.ExtractionRole == StructuralExtractionRole || e.ExtractionRole == DepsExtractionRole {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// ListExtractions returns all extractions for a revision.
//
// extraction_role is selected, and that is load-bearing rather than tidy: it
// was missing, so every row came back with an empty role and every caller that
// filters on one filtered nothing — ListScanExtractions kept the structural
// phase's rows in a scan's coverage, and the resolver's role-scoped file index
// matched zero rows and left the index EMPTY, which made an import guess the
// type of the file it points at and mint a second, mistyped node for the same
// path.
func (s *Store) ListExtractions(revisionID int64, domainKey string) ([]ExtractionRow, error) {
	q := `SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE revision_id = ? AND domain_key = ?
	      ORDER BY extraction_id`
	rows, err := s.db.Query(q, revisionID, domainKey)
	if err != nil {
		return nil, fmt.Errorf("ListExtractions: %w", err)
	}
	defer rows.Close()

	var out []ExtractionRow
	for rows.Next() {
		var r ExtractionRow
		if err := rows.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListStandingExtractionsByRole returns one writer's CURRENT rows for a domain,
// across every revision.
//
// It exists for the structural phase, whose rows are a standing answer rather
// than a history: SaveStructuralExtraction keeps one row per (domain, file) and
// re-points it at whatever revision last touched the file. Asking for a single
// revision therefore returns only the files THIS run happened to look at, and
// the resolver's file index — which decides what a class name means — has never
// heard of the rest of the repo. A relative import of a file structured three
// commits ago then falls through to class-name inference and mints a second,
// mistyped node for a path that already has one.
//
// Role-scoped on purpose. The rule the index rests on is "whoever is resolving
// indexes their own rows"; this widens the revision scope without mixing two
// writers' accounts of the same file.
func (s *Store) ListStandingExtractionsByRole(domainKey, role string) ([]ExtractionRow, error) {
	q := `SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE domain_key = ? AND COALESCE(extraction_role,'single') = ?
	      ORDER BY extraction_id`
	rows, err := s.db.Query(q, domainKey, role)
	if err != nil {
		return nil, fmt.Errorf("ListStandingExtractionsByRole: %w", err)
	}
	defer rows.Close()

	var out []ExtractionRow
	for rows.Next() {
		var r ExtractionRow
		if err := rows.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// NewestScanExtractionAtBlob returns the newest scan-owned reading of a file
// that was made from the given blob, in any revision and whether or not it has
// been resolved; nil when there is none. A vote row (role llm_vote) is one of
// several answers for the file and is never returned here; see
// ScanVoteRowsAtBlob. The structural phase's and the
// manifest pass's standing rows are another writer's account, a flow row is
// phase 2's, a failed read states nothing, and a row with no blob is a reading
// of unknown content: none of them is returned.
func (s *Store) NewestScanExtractionAtBlob(domainKey, filePath, blobSHA string) (*ExtractionRow, error) {
	if blobSHA == "" {
		return nil, nil
	}
	var r ExtractionRow
	err := s.db.QueryRow(`SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE domain_key = ? AND file_path = ? AND blob_sha = ? AND status <> 'failed'
	        AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`', 'flow', 'llm_vote')
	      ORDER BY extraction_id DESC LIMIT 1`, domainKey, filePath, blobSHA).Scan(
		&r.ExtractionID, &r.RevisionID, &r.DomainKey,
		&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
		&r.VoteGroup, &r.VoteIndex,
		&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("NewestScanExtractionAtBlob: %w", err)
	}
	return &r, nil
}

// ScanVoteRowsAtBlob returns the vote rows (role llm_vote, not failed) of the
// newest vote group stored for a file at the given blob, oldest first; nil when
// there are none. A caller with no normal reading of the file tallies them.
func (s *Store) ScanVoteRowsAtBlob(domainKey, filePath, blobSHA string) ([]ExtractionRow, error) {
	if blobSHA == "" {
		return nil, nil
	}
	var rev int64
	var group string
	err := s.db.QueryRow(`SELECT revision_id, COALESCE(vote_group,'') FROM scan_extractions
	      WHERE domain_key = ? AND file_path = ? AND blob_sha = ? AND status <> 'failed' AND extraction_role = 'llm_vote'
	      ORDER BY extraction_id DESC LIMIT 1`, domainKey, filePath, blobSHA).Scan(&rev, &group)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ScanVoteRowsAtBlob: %w", err)
	}
	rows, err := s.db.Query(`SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE domain_key = ? AND file_path = ? AND blob_sha = ? AND status <> 'failed' AND extraction_role = 'llm_vote'
	        AND revision_id = ? AND COALESCE(vote_group,'') = ?
	      ORDER BY extraction_id`, domainKey, filePath, blobSHA, rev, group)
	if err != nil {
		return nil, fmt.Errorf("ScanVoteRowsAtBlob: %w", err)
	}
	defer rows.Close()
	var out []ExtractionRow
	for rows.Next() {
		var r ExtractionRow
		if err := rows.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListUnresolvedExtractions returns extractions with status='extracted' (not yet resolved into graph).
func (s *Store) ListUnresolvedExtractions(revisionID int64, domainKey string) ([]ExtractionRow, error) {
	return s.ListUnresolvedExtractionsByRole(revisionID, domainKey, "")
}

// ListUnresolvedExtractionsByRole is ListUnresolvedExtractions narrowed to one
// extraction_role. An empty role means "every role a scan owns", which
// excludes StructuralExtractionRole — see below.
//
// Two writers can now share a revision: the structural phase resolves on the
// revision the refresh or the scan already opened. Without the narrowing, a
// deterministic resolve would pick up an agent's rows on that revision, build
// the graph from facts it never read, and mark them resolved — the agent's
// work consumed by a pass that cannot produce it.
func (s *Store) ListUnresolvedExtractionsByRole(revisionID int64, domainKey, role string) ([]ExtractionRow, error) {
	q := `SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE revision_id = ? AND domain_key = ? AND status = 'extracted'`
	args := []any{revisionID, domainKey}
	if role != "" {
		q += ` AND COALESCE(extraction_role,'single') = ?`
		args = append(args, role)
	} else {
		// "Every role" means every role a SCAN owns. The structural phase's
		// standing row is another writer's, exactly as this caller's own rows
		// are not the structural phase's — the exclusion has to run both ways
		// or a scan resolves and closes work it did not do.
		q += ` AND COALESCE(extraction_role,'single') NOT IN ('` + StructuralExtractionRole + `', '` + DepsExtractionRole + `')`
	}
	q += ` ORDER BY extraction_id`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("ListUnresolvedExtractions: %w", err)
	}
	defer rows.Close()

	var out []ExtractionRow
	for rows.Next() {
		var r ExtractionRow
		if err := rows.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListResolvableExtractions returns the scan-owned rows with status 'extracted'
// that a resolve at revisionID may use: every row of revisionID itself, plus
// rows of other revisions whose blob_sha is non-empty and equals
// wantBlob[file_path] (the blob of the file in the tree being scanned). A row
// with an empty blob from another revision is never returned. Revision numbers
// are not compared: one database serves several branches, so a lower number is
// not an ancestor.
//
// The unit of adoption is the newest other revision's FULL SET of pending rows
// for a file at that blob (every vote of a group, the phase-1 row and the flow
// row together), never a single row. A file that revisionID has ANY scan-owned
// row for, in any status, borrows nothing: the run's own reading supersedes,
// however many times resolve has run since (CloseSupersededExtractions closes
// the older ones).
func (s *Store) ListResolvableExtractions(revisionID int64, domainKey string, wantBlob map[string]string) ([]ExtractionRow, error) {
	ownFiles, err := s.scanFilesOfRevision(revisionID, domainKey)
	if err != nil {
		return nil, err
	}
	all, err := s.db.Query(`SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE domain_key = ? AND status = 'extracted'
	        AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')
	      ORDER BY extraction_id`, domainKey)
	if err != nil {
		return nil, fmt.Errorf("ListResolvableExtractions: %w", err)
	}
	defer all.Close()

	var own []ExtractionRow
	// file -> revision -> rows; newest = revision holding the highest extraction_id.
	type group struct {
		rows  []ExtractionRow
		maxID int64
	}
	borrowed := map[string]map[int64]*group{}
	for all.Next() {
		var r ExtractionRow
		if err := all.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		if r.RevisionID == revisionID {
			own = append(own, r)
			continue
		}
		if ownFiles[r.FilePath] || r.BlobSHA == "" || r.BlobSHA != wantBlob[r.FilePath] {
			continue
		}
		byRev := borrowed[r.FilePath]
		if byRev == nil {
			byRev = map[int64]*group{}
			borrowed[r.FilePath] = byRev
		}
		g := byRev[r.RevisionID]
		if g == nil {
			g = &group{}
			byRev[r.RevisionID] = g
		}
		g.rows = append(g.rows, r)
		g.maxID = r.ExtractionID
	}
	if err := all.Err(); err != nil {
		return nil, err
	}
	var out []ExtractionRow
	for _, byRev := range borrowed {
		var best *group
		for _, g := range byRev {
			if best == nil || g.maxID > best.maxID {
				best = g
			}
		}
		out = append(out, best.rows...)
	}
	out = append(out, own...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ExtractionID < out[j].ExtractionID })
	return out, nil
}

// scanFilesOfRevision is the set of files revisionID has any scan-owned row
// for, whatever its status.
func (s *Store) scanFilesOfRevision(revisionID int64, domainKey string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT file_path FROM scan_extractions
		WHERE domain_key = ? AND revision_id = ?
		  AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')`, domainKey, revisionID)
	if err != nil {
		return nil, fmt.Errorf("scanFilesOfRevision: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// CloseSupersededExtractions marks resolved the pending rows of OTHER revisions
// for files that revisionID has now handled (it has a scan-owned row for them,
// or adopted some), when their blob equals the tree's: an older reading of the
// same content that the newer one replaced must not be adopted by a later
// resolve. Rows of a different blob are left as they are.
func (s *Store) CloseSupersededExtractions(revisionID int64, domainKey string, wantBlob map[string]string, adoptedFiles map[string]bool) error {
	ownFiles, err := s.scanFilesOfRevision(revisionID, domainKey)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT extraction_id, file_path, COALESCE(blob_sha,'') FROM scan_extractions
		WHERE domain_key = ? AND revision_id <> ? AND status = 'extracted'
		  AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')`, domainKey, revisionID)
	if err != nil {
		return fmt.Errorf("CloseSupersededExtractions: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var file, blob string
		if err := rows.Scan(&id, &file, &blob); err != nil {
			rows.Close()
			return err
		}
		if blob != "" && blob == wantBlob[file] && (ownFiles[file] || adoptedFiles[file]) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return s.MarkExtractionIDsResolved(ids)
}

// ExtractedFilePaths lists the files that have a scan-owned row still waiting
// to be resolved, in any revision of the domain — the set of files whose
// current blob a resolve has to know (see ListResolvableExtractions).
func (s *Store) ExtractedFilePaths(domainKey string) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT file_path FROM scan_extractions
		WHERE domain_key = ? AND status = 'extracted'
		  AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')
		ORDER BY file_path`, domainKey)
	if err != nil {
		return nil, fmt.Errorf("ExtractedFilePaths: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MountExtractions returns the scan-owned readings of a domain that hold a mount fact, whatever their status
// but a failed one, oldest first. A reading stays after a resolve took it, and it is what states a mount for the
// files a later run does not read again.
func (s *Store) MountExtractions(domainKey string) ([]ExtractionRow, error) {
	rows, err := s.db.Query(`SELECT extraction_id, revision_id, domain_key, file_path, status,
	             COALESCE(from_type,''), COALESCE(extraction_role,'single'),
	             COALESCE(vote_group,''), COALESCE(vote_index,0),
	             facts_json, COALESCE(error_message,''), COALESCE(metadata,'{}'), COALESCE(blob_sha,''), created_at
	      FROM scan_extractions
	      WHERE domain_key = ? AND status <> 'failed' AND facts_json LIKE '%mount%'
	        AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`', 'flow', 'llm_vote')
	      ORDER BY extraction_id`, domainKey)
	if err != nil {
		return nil, fmt.Errorf("MountExtractions: %w", err)
	}
	defer rows.Close()
	var out []ExtractionRow
	for rows.Next() {
		var r ExtractionRow
		if err := rows.Scan(&r.ExtractionID, &r.RevisionID, &r.DomainKey,
			&r.FilePath, &r.Status, &r.FromType, &r.ExtractionRole,
			&r.VoteGroup, &r.VoteIndex,
			&r.FactsJSON, &r.ErrorMessage, &r.Metadata, &r.BlobSHA, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkExtractionIDsResolved closes exactly the named rows. A resolve that
// adopted rows of other revisions (ListResolvableExtractions) closes those by
// id: the by-revision close would never reach them.
func (s *Store) MarkExtractionIDsResolved(ids []int64) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`UPDATE scan_extractions SET status = 'resolved' WHERE extraction_id = ? AND status = 'extracted'`, id); err != nil {
			return fmt.Errorf("MarkExtractionIDsResolved: %w", err)
		}
	}
	return nil
}

// UpdateExtractionMetadata merges patch into scan_extractions.metadata for one
// extraction row. Top-level keys in patch replace keys already stored; keys the
// patch does not mention survive. A nil/empty patch is a no-op, and an
// extraction id that names no row is reported — the caller is asserting the row
// exists (it just resolved its facts).
func (s *Store) UpdateExtractionMetadata(extractionID int64, patch map[string]any) error {
	if extractionID <= 0 || len(patch) == 0 {
		return nil
	}
	var current string
	err := s.db.QueryRow(`SELECT COALESCE(metadata,'{}') FROM scan_extractions WHERE extraction_id = ?`, extractionID).Scan(&current)
	if err != nil {
		return fmt.Errorf("UpdateExtractionMetadata: %w", err)
	}
	merged := map[string]any{}
	if current != "" {
		// A row written before this column existed (or hand-edited) must not
		// fail the merge — an unreadable value is replaced, not preserved.
		_ = json.Unmarshal([]byte(current), &merged)
	}
	for k, v := range patch {
		merged[k] = v
	}
	buf, err := json.Marshal(merged)
	if err != nil {
		return fmt.Errorf("UpdateExtractionMetadata: %w", err)
	}
	if _, err := s.db.Exec(`UPDATE scan_extractions SET metadata = ? WHERE extraction_id = ?`, string(buf), extractionID); err != nil {
		return fmt.Errorf("UpdateExtractionMetadata: %w", err)
	}
	return nil
}

// MarkExtractionsResolved marks extractions as resolved after graph build.
func (s *Store) MarkExtractionsResolved(revisionID int64, domainKey string) error {
	return s.MarkExtractionsResolvedByRole(revisionID, domainKey, "")
}

// MarkExtractionsResolvedByRole closes only the rows one writer owns. An empty
// role means "every role a scan owns" and excludes the structural phase's, the
// same way the phase's own role excludes the scan's. A resolve may only mark
// resolved what it actually resolved.
func (s *Store) MarkExtractionsResolvedByRole(revisionID int64, domainKey, role string) error {
	q := `UPDATE scan_extractions SET status = 'resolved'
	      WHERE revision_id = ? AND domain_key = ? AND status = 'extracted'`
	args := []any{revisionID, domainKey}
	if role != "" {
		q += ` AND COALESCE(extraction_role,'single') = ?`
		args = append(args, role)
	} else {
		q += ` AND COALESCE(extraction_role,'single') NOT IN ('` + StructuralExtractionRole + `', '` + DepsExtractionRole + `')`
	}
	_, err := s.db.Exec(q, args...)
	return err
}

// GetScanCoverage returns file processing stats for a revision.
func (s *Store) GetScanCoverage(revisionID int64, domainKey string) (total, extracted, noArch, skipped, errored int, err error) {
	q := `SELECT status, COUNT(*) FROM scan_extractions
	      WHERE revision_id = ? AND domain_key = ?
	      GROUP BY status`
	rows, err := s.db.Query(q, revisionID, domainKey)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		rows.Scan(&status, &count)
		total += count
		switch status {
		case "extracted", "resolved":
			extracted += count
		case "no_runtime_architecture", "config_only", "type_only", "generated":
			noArch += count
		case "skipped":
			skipped += count
		case "failed":
			errored += count
		}
	}
	return total, extracted, noArch, skipped, errored, rows.Err()
}

// emptyRereadOf reports whether a new reading is empty where the stored one is
// not: the new one holds no model fact (nothing, or only the parser's), and the
// stored one holds a model fact or, when the new one is literally empty, any
// fact at all. Replacing then would lose what was read.
func emptyRereadOf(storedFacts, newFacts string) bool {
	if holdsModelFact(newFacts) {
		return false
	}
	if holdsModelFact(storedFacts) {
		return true
	}
	var stored, fresh []json.RawMessage
	if json.Unmarshal([]byte(storedFacts), &stored) != nil || json.Unmarshal([]byte(newFacts), &fresh) != nil {
		return false
	}
	return len(fresh) == 0 && len(stored) > 0
}

// holdsModelFact reports whether a facts_json value holds at least one fact
// that is not the parser's alone: origin absent, empty or "ast+llm" ("ast" is
// a fact only the parser found). Facts that are not a flat list hold none.
func holdsModelFact(factsJSON string) bool {
	var list []map[string]any
	if json.Unmarshal([]byte(factsJSON), &list) != nil {
		return false
	}
	for _, f := range list {
		if o, _ := f["origin"].(string); o != "ast" {
			return true
		}
	}
	return false
}

// ModelStatedFact reports whether the model stated anything in domainKey,
// read from the stored readings of the files that have a coverage row of
// extractorID with a status other than skipped and failed. A file's reading is
// its newest scan-owned row (any role except the structural and the deps one).
// stated: some such reading holds at least one fact that is not the parser's
// alone — origin absent, empty or "ast+llm"; "ast" is a fact only the parser
// found (holdsModelFact). The walk stops at the first such file.
//
// unstored, meaningful only when stated is false, counts the covered files
// that have no stored reading at all: a database restored from a snapshot
// carries the coverage rows but not the readings, so for those files what the
// model said is unknown rather than nothing.
func (s *Store) ModelStatedFact(domainKey, extractorID string) (stated bool, unstored int, err error) {
	rows, err := s.db.Query(`
		SELECT c.file_path, x.facts_json
		FROM file_coverage c
		LEFT JOIN scan_extractions x
		  ON x.domain_key = c.domain_key AND x.file_path = c.file_path
		 AND COALESCE(x.extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`')
		WHERE c.domain_key = ? AND c.extractor_id = ? AND c.status NOT IN ('skipped', 'failed')
		ORDER BY c.file_path, x.extraction_id DESC`, domainKey, extractorID)
	if err != nil {
		return false, 0, fmt.Errorf("ModelStatedFact: %w", err)
	}
	defer rows.Close()
	last, first := "", true
	for rows.Next() {
		var path string
		var facts sql.NullString
		if err := rows.Scan(&path, &facts); err != nil {
			return false, 0, fmt.Errorf("ModelStatedFact scan: %w", err)
		}
		if !first && path == last {
			continue // an older reading of the same file
		}
		last, first = path, false
		if !facts.Valid {
			unstored++
			continue
		}
		if holdsModelFact(facts.String) {
			return true, 0, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, 0, fmt.Errorf("ModelStatedFact: %w", err)
	}
	return false, unstored, nil
}

// ScanFactsForEvidence returns scan readings of an evidence row's source blob.
// For older rows without a blob, only the revisions recorded on the evidence
// may supply a reading. Structural readings and model votes are separate.
func (s *Store) ScanFactsForEvidence(domain, file string, ev EdgeEvidenceOfFile) ([]string, error) {
	rows, err := s.db.Query(`SELECT facts_json FROM scan_extractions
		WHERE domain_key = ? AND file_path = ? AND status IN ('extracted','resolved')
		  AND COALESCE(extraction_role,'single') NOT IN ('`+StructuralExtractionRole+`', '`+DepsExtractionRole+`', 'flow', 'llm_vote')
		  AND CASE WHEN ? <> '' THEN blob_sha = ?
		           ELSE COALESCE(blob_sha,'') = '' AND revision_id IN (?, ?) END
		ORDER BY extraction_id`, domain, file, ev.BlobSHA, ev.BlobSHA, ev.ValidFromRevisionID, ev.LastVerifiedRevisionID)
	if err != nil {
		return nil, fmt.Errorf("ScanFactsForEvidence: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var facts string
		if err := rows.Scan(&facts); err != nil {
			return nil, fmt.Errorf("ScanFactsForEvidence scan: %w", err)
		}
		out = append(out, facts)
	}
	return out, rows.Err()
}
