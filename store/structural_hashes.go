package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Structural content hashes: "did the structural phase already look at this
// exact file content, with this rules pack?"
//
// They live in project_settings, NOT on the evidence rows they justify. A file
// contributes many evidence rows, and AddEvidence's dedup path updates an
// existing row without rewriting its metadata — so a hash written into
// evidence metadata is frozen at the moment the row was first inserted and goes
// quietly stale forever after. One record per (domain, file) is also the right
// shape for the question: the phase asks it once per file, before deciding
// whether to parse at all, and a file with zero facts (which has no evidence
// rows to hang a hash on) still needs an answer.
//
// Key:   structural:hash:<domain>:<file_path>
// Value: <sha256>:<pack_version>:<revision_id>
//
// The revision is what makes a rebase recoverable: structure extracted on a
// branch nobody merged was recorded against a revision this checkout can no
// longer reach, and DeleteStructuralHashesAfter forgets exactly those files so
// the next run looks at them again under the base it CAN reach. A two-field
// value (written before the revision was recorded) reads as revision 0, i.e.
// "older than anything" — it is never mistaken for branch-only work.

const structuralHashPrefix = "structural:hash:"

// structuralHashKeyPrefix is every key of one domain. The file path is whatever
// follows, verbatim — it is never split on, so a path containing ':' round
// trips.
func structuralHashKeyPrefix(domain string) string {
	return structuralHashPrefix + domain + ":"
}

func structuralHashKey(domain, filePath string) string {
	return structuralHashKeyPrefix(domain) + filePath
}

// GetStructuralHash returns the content hash and rules-pack version of the last
// structural look at filePath, and whether there was one.
func (s *Store) GetStructuralHash(domain, filePath string) (hash, pack string, ok bool, err error) {
	var value string
	err = s.db.QueryRow(`SELECT value FROM project_settings WHERE key = ?`,
		structuralHashKey(domain, filePath)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("GetStructuralHash %q: %w", filePath, err)
	}
	// A record we cannot read is no record: the caller re-extracts, which is
	// always the safe answer.
	h, rest, found := strings.Cut(value, ":")
	if !found {
		return "", "", false, nil
	}
	// sha256 hex has no colon, so the first one separates the hash; the second
	// (when present) separates the pack from the revision that recorded it.
	p, _, _ := strings.Cut(rest, ":")
	return h, p, true, nil
}

// SetStructuralHash records what the structural phase saw, replacing any
// previous record for the same file. This is a record, not a history.
func (s *Store) SetStructuralHash(domain, filePath, hash, pack string, revisionID int64) error {
	value := fmt.Sprintf("%s:%s:%d", hash, pack, revisionID)
	if _, err := s.db.Exec(`
		INSERT INTO project_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		structuralHashKey(domain, filePath), value); err != nil {
		return fmt.Errorf("SetStructuralHash %q: %w", filePath, err)
	}
	return nil
}

// DeleteStructuralHash forgets a file — a deletion in the diff. Forgetting what
// was never recorded is not an error: a deleted file may never have been
// structural in the first place.
func (s *Store) DeleteStructuralHash(domain, filePath string) error {
	if _, err := s.db.Exec(`DELETE FROM project_settings WHERE key = ?`,
		structuralHashKey(domain, filePath)); err != nil {
		return fmt.Errorf("DeleteStructuralHash %q: %w", filePath, err)
	}
	return nil
}

// structuralTailExpr is everything after the hash: "<pack>" or "<pack>:<rev>".
// sha256 hex contains no ':', so the first one is the separator; instr returns
// 0 for a value with no separator at all, and substr(value, 1) then yields the
// whole malformed value, which compares unequal to any real pack — a record in
// a shape we do not recognise counts as backlog, and re-extracting is the safe
// answer.
const structuralTailExpr = `substr(value, instr(value, ':') + 1)`

// structuralPackExpr is the pack alone. The ELSE branch reads a record written
// before the revision id was part of the value.
const structuralPackExpr = `CASE WHEN instr(` + structuralTailExpr + `, ':') > 0
	THEN substr(` + structuralTailExpr + `, 1, instr(` + structuralTailExpr + `, ':') - 1)
	ELSE ` + structuralTailExpr + ` END`

// structuralRevExpr is the revision that recorded the look, 0 when the value
// predates the field — "older than anything", never branch-only work.
const structuralRevExpr = `CASE WHEN instr(` + structuralTailExpr + `, ':') > 0
	THEN CAST(substr(` + structuralTailExpr + `, instr(` + structuralTailExpr + `, ':') + 1) AS INTEGER)
	ELSE 0 END`

// structuralBacklogPredicate matches one domain's records that were not written
// by pack. The key prefix is compared with substr rather than LIKE so a domain
// containing '%' or '_' cannot turn into a wildcard.
func structuralBacklogPredicate(domain string) (string, []any) {
	prefix := structuralHashKeyPrefix(domain)
	return `substr(key, 1, ?) = ? AND ` + structuralPackExpr + ` != ?`,
		[]any{len(prefix), prefix}
}

// structuralCoverageExtractorID is the extractor id of the structural phase's
// file_coverage rows.
const structuralCoverageExtractorID = "chronicle-structural"

// structuralBacklog is the files whose structural reading is not on pack, with
// the pack each one is on. Two records say it. The content record of the file
// (project_settings) names a pack other than the current one. And a restored
// graph has no content record at all (a snapshot restore writes none), so a file
// whose chronicle-structural coverage row carries another extractor_version, and
// that has no content record on the current pack, is on that older pack too: its
// facts were stated by rules this build no longer stands for. A file with both
// reads as the older pack of the two.
func (s *Store) structuralBacklog(domain, pack string) (map[string]string, error) {
	where, args := structuralBacklogPredicate(domain)
	rows, err := s.db.Query(`SELECT key, `+structuralPackExpr+` FROM project_settings WHERE `+where,
		append(args, pack)...)
	if err != nil {
		return nil, fmt.Errorf("structuralBacklog: %w", err)
	}
	prefix := structuralHashKeyPrefix(domain)
	out := map[string]string{}
	for rows.Next() {
		var key, p string
		if err := rows.Scan(&key, &p); err != nil {
			rows.Close()
			return nil, fmt.Errorf("structuralBacklog scan: %w", err)
		}
		out[strings.TrimPrefix(key, prefix)] = p
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("structuralBacklog rows: %w", err)
	}
	crows, err := s.db.Query(`
		SELECT c.file_path, c.extractor_version FROM file_coverage c
		WHERE c.domain_key = ? AND c.extractor_id = ? AND c.extractor_version != ?
		  AND NOT EXISTS (SELECT 1 FROM project_settings p
		                  WHERE p.key = ? || c.file_path AND `+strings.ReplaceAll(structuralPackExpr, "value", "p.value")+` = ?)`,
		domain, structuralCoverageExtractorID, pack, prefix, pack)
	if err != nil {
		return nil, fmt.Errorf("structuralBacklog coverage: %w", err)
	}
	defer crows.Close()
	for crows.Next() {
		var file, v string
		if err := crows.Scan(&file, &v); err != nil {
			return nil, fmt.Errorf("structuralBacklog coverage scan: %w", err)
		}
		if prev, ok := out[file]; !ok || packOlder(v, prev) {
			out[file] = v
		}
	}
	return out, crows.Err()
}

// packOlder: a is an older pack than b (integers; anything else sorts as 0, then by text).
func packOlder(a, b string) bool {
	na, nb := packNumber(a), packNumber(b)
	if na != nb {
		return na < nb
	}
	return a < b
}

func packNumber(p string) int {
	n := 0
	for _, r := range p {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
		if n > 1<<30 {
			break
		}
	}
	return n
}

// CountStructuralHashesNotOnPack counts this domain's files whose last
// structural look used a different rules pack — the "340 files on old rules"
// the freshness line owes the reader (see structuralBacklog for the two records
// that say so). Never capped by a batch size.
func (s *Store) CountStructuralHashesNotOnPack(domain, pack string) (int, error) {
	m, err := s.structuralBacklog(domain, pack)
	if err != nil {
		return 0, fmt.Errorf("CountStructuralHashesNotOnPack: %w", err)
	}
	return len(m), nil
}

// FilesWithStructuralHashNotOnPack lists that backlog, oldest pack first, at
// most limit files (limit <= 0 means no bound). A pack bump makes every file it
// touched re-extractable even though the source did not change; the phase works
// through them in bounded batches and `structured` does not advance past HEAD
// until the backlog is empty.
//
// Packs are integers written as strings, so the numeric order applies; the
// textual tiebreak keeps the order total when a value is not a number.
func (s *Store) FilesWithStructuralHashNotOnPack(domain, pack string, limit int) ([]string, error) {
	m, err := s.structuralBacklog(domain, pack)
	if err != nil {
		return nil, fmt.Errorf("FilesWithStructuralHashNotOnPack: %w", err)
	}
	out := make([]string, 0, len(m))
	for f := range m {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := m[out[i]], m[out[j]]
		if a != b {
			return packOlder(a, b)
		}
		return out[i] < out[j]
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// OnStructuralBacklog says one file is in the backlog of FilesWithStructuralHashNotOnPack.
func (s *Store) OnStructuralBacklog(domain, pack, file string) (bool, error) {
	m, err := s.structuralBacklog(domain, pack)
	if err != nil {
		return false, err
	}
	_, ok := m[file]
	return ok, nil
}

// structuralHashPaths runs one listing query over a domain's records and
// returns the file paths, stripped of the key prefix.
func (s *Store) structuralHashPaths(what, where string, args ...any) ([]string, error) {
	rows, err := s.db.Query(`SELECT key FROM project_settings WHERE `+where+` ORDER BY key ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("%s scan: %w", what, err)
		}
		out = append(out, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s rows: %w", what, err)
	}
	return out, nil
}

// FilesWithStructuralHash lists every file this domain has a content record
// for — everything the structural phase has ever looked at and remembers
// looking at.
//
// It is how the sweep learns what it is no longer being shown. The sweep lists
// HEAD's tree, so a file that was extracted by an earlier batch and deleted
// before the drain finished simply stops appearing: nothing in the diff says it
// is gone, and its evidence, its edges and its record would outlive it while
// `complete: true` is stamped over the difference.
func (s *Store) FilesWithStructuralHash(domain string) ([]string, error) {
	prefix := structuralHashKeyPrefix(domain)
	keys, err := s.structuralHashPaths("FilesWithStructuralHash",
		`substr(key, 1, ?) = ?`, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	for i, k := range keys {
		keys[i] = strings.TrimPrefix(k, prefix)
	}
	return keys, nil
}

// StructuralHashPathsAfter lists the files DeleteStructuralHashesAfter would
// forget, so the caller can act on them before they are dropped.
//
// Forgetting a record only means "look at this file again", and the look is
// driven by the diff — which, after the pointer fell back, no longer mentions
// these files at all. Their nodes, edges and evidence stay active, asserting
// structure that came from a branch this checkout cannot reach, while the
// pointer says complete. The caller re-reads the ones HEAD still has and
// supersedes the rest.
func (s *Store) StructuralHashPathsAfter(domain string, revisionID int64) ([]string, error) {
	prefix := structuralHashKeyPrefix(domain)
	keys, err := s.structuralHashPaths("StructuralHashPathsAfter",
		`substr(key, 1, ?) = ? AND `+structuralRevExpr+` > ?`, len(prefix), prefix, revisionID)
	if err != nil {
		return nil, err
	}
	for i, k := range keys {
		keys[i] = strings.TrimPrefix(k, prefix)
	}
	return keys, nil
}

// DeleteStructuralHashesAfter forgets every record this domain wrote after
// revisionID, so those files are looked at again.
//
// It is the answer to a rebase. When the structural pointer names a commit this
// checkout cannot reach, the runs that produced it happened on a branch nobody
// merged: their content records say "already done under this pack" about files
// whose structure came from code that is not in this history. Keeping them
// would leave the new base's version of those files permanently unread — the
// one way a content hash can hide a change instead of skipping a no-op.
//
// The cut is by REVISION ID, not by reachability: revision ids are a local
// insertion order, not a commit graph, so "written after revision N" is a
// proxy for "written on work this checkout can no longer reach", not a proof
// of it. It errs on the side of forgetting — a record dropped for a file that
// was in fact still reachable costs one re-extraction and nothing else, while
// a record kept for an unreachable one costs a file that is never read again.
// Asking git per record would be exact and would also mean one subprocess per
// file; if that trade ever changes, this is the function to change.
func (s *Store) DeleteStructuralHashesAfter(domain string, revisionID int64) (int64, error) {
	prefix := structuralHashKeyPrefix(domain)
	res, err := s.db.Exec(`DELETE FROM project_settings
		WHERE substr(key, 1, ?) = ? AND `+structuralRevExpr+` > ?`,
		len(prefix), prefix, revisionID)
	if err != nil {
		return 0, fmt.Errorf("DeleteStructuralHashesAfter: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
