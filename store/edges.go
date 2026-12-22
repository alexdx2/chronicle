package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// EdgeRow represents a row in graph_edges.
type EdgeRow struct {
	EdgeID              int64   `json:"edge_id"`
	EdgeKey             string  `json:"edge_key"`
	FromNodeID          int64   `json:"from_node_id"`
	ToNodeID            int64   `json:"to_node_id"`
	EdgeType            string  `json:"edge_type"`
	DerivationKind      string  `json:"derivation_kind"`
	ContextKey          string  `json:"context_key,omitempty"`
	Active              bool    `json:"active"`
	FirstSeenRevisionID int64   `json:"first_seen_revision_id"`
	LastSeenRevisionID  int64   `json:"last_seen_revision_id"`
	Confidence          float64 `json:"confidence"`
	Freshness           float64 `json:"freshness"`
	TrustScore          float64 `json:"trust_score"`
	Metadata            string  `json:"metadata"`
	FromNodeKey         string  `json:"from_node_key,omitempty"`
	ToNodeKey           string  `json:"to_node_key,omitempty"`
	ValidFromRevisionID int64   `json:"valid_from_revision_id,omitempty"`
	ValidToRevisionID   int64   `json:"valid_to_revision_id,omitempty"`
	ContextID           int64   `json:"context_id,omitempty"`
	// DependencySource is SQ-Contract 2 axis 1: how the edge was derived —
	// "code" (AST/evidence), "manifest" (dependencies/optionalDependencies),
	// "manifest_peer" (peerDependencies). Closed enum, default "code".
	DependencySource string `json:"dependency_source"`
}

// EdgeFilter holds optional filters for ListEdges.
type EdgeFilter struct {
	FromNodeID     int64
	ToNodeID       int64
	EdgeType       string
	DerivationKind string
	Active         *bool
	// DependencySourceIn restricts results to edges whose dependency_source is
	// one of the given values (SQL `dependency_source IN (...)`). Empty = no filter.
	DependencySourceIn []string
}

// UpsertEdge inserts or updates an edge by edge_key.
// If ValidFromRevisionID > 0, versioned mode: close old row, insert new.
// If ValidFromRevisionID == 0, legacy mode: update in place.
func (s *Store) UpsertEdge(e EdgeRow) (int64, error) {
	// The journal (and cross-db diffing) identifies edge endpoints by node key,
	// not row id — ids differ across replays. The ids are what the caller
	// resolved, so they are authoritative: each key is read from the node's
	// row. A caller that left a key empty gets it filled in; a caller that
	// still holds the key a node had before a re-key gets the current one,
	// because an edge_upsert event naming a key no node has cannot be
	// replayed, and a row under it is a second edge for a relationship the
	// graph may already hold. When the edge key was spelled from the stale
	// keys it follows them, so the write lands on the edge that exists.
	statedFrom, statedTo := e.FromNodeKey, e.ToNodeKey
	if k, ok, err := s.currentNodeKey(e.FromNodeID); err != nil {
		return 0, fmt.Errorf("UpsertEdge resolve from_node_key: %w", err)
	} else if ok {
		e.FromNodeKey = k
	} else if e.FromNodeKey == "" && e.FromNodeID > 0 {
		return 0, fmt.Errorf("UpsertEdge resolve from_node_key: node %d: %w", e.FromNodeID, ErrNotFound)
	}
	if k, ok, err := s.currentNodeKey(e.ToNodeID); err != nil {
		return 0, fmt.Errorf("UpsertEdge resolve to_node_key: %w", err)
	} else if ok {
		e.ToNodeKey = k
	} else if e.ToNodeKey == "" && e.ToNodeID > 0 {
		return 0, fmt.Errorf("UpsertEdge resolve to_node_key: node %d: %w", e.ToNodeID, ErrNotFound)
	}
	if (e.FromNodeKey != statedFrom || e.ToNodeKey != statedTo) && statedFrom != "" && statedTo != "" &&
		e.EdgeKey == statedFrom+"->"+statedTo+":"+e.EdgeType {
		e.EdgeKey = e.FromNodeKey + "->" + e.ToNodeKey + ":" + e.EdgeType
	}
	const selQ = `SELECT edge_id, COALESCE(dependency_source,'') FROM graph_edges WHERE edge_key = ? AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0) ORDER BY edge_id DESC LIMIT 1`
	var existingID int64
	var existingSource string
	err := s.db.QueryRow(selQ, e.EdgeKey).Scan(&existingID, &existingSource)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("UpsertEdge lookup: %w", err)
	}

	// SQ-Contract 2 axis 1 default, applied AFTER the exists-check on
	// purpose. "code" is what an absent value means for a BRAND NEW edge
	// (every resolver call site predates this column). For an edge that
	// already exists, absent means "the caller had nothing to say about the
	// source" — so the stored value wins. Defaulting before the lookup made
	// any re-upsert of an existing manifest edge without the field rewrite
	// it to "code", which is a silent promotion from declared-only to
	// runtime: chronicle_edge_upsert / import_all payloads written before
	// the column existed re-import edges exactly that way, and impact then
	// started traversing dependencies nobody proved are ever used.
	//
	// An EXPLICIT "code" from the caller still overwrites a stored
	// "manifest" — that is a deliberate correction (the same dependency was
	// found in real source), not a defaulting accident, and it is the only
	// way to make one.
	if errors.Is(err, sql.ErrNoRows) {
		e.DependencySource = defaultStr(e.DependencySource, "code")
	} else {
		e.DependencySource = defaultStr(e.DependencySource, defaultStr(existingSource, "code"))
	}

	activeInt := 0
	if e.Active {
		activeInt = 1
	}

	if errors.Is(err, sql.ErrNoRows) {
		// No current row — insert new.
		const insQ = `
			INSERT INTO graph_edges
			  (edge_key, from_node_id, to_node_id, edge_type, derivation_kind, context_key,
			   active, first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
			   from_node_key, to_node_key, valid_from_revision_id, context_id, dependency_source)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		`
		res, err := s.db.Exec(insQ,
			e.EdgeKey, e.FromNodeID, e.ToNodeID, e.EdgeType, e.DerivationKind,
			nullableStr(e.ContextKey), activeInt,
			e.FirstSeenRevisionID, e.LastSeenRevisionID, e.Confidence, e.Freshness, e.TrustScore, e.Metadata,
			nullableStr(e.FromNodeKey), nullableStr(e.ToNodeKey), nullableInt64(e.ValidFromRevisionID), nullableInt64(e.ContextID),
			e.DependencySource,
		)
		if err != nil {
			return 0, fmt.Errorf("UpsertEdge insert: %w", err)
		}
		id, _ := res.LastInsertId()
		if err := s.emitEdgeUpsert(e); err != nil {
			return 0, err
		}
		return id, nil
	}

	// Existing row found.
	if e.ValidFromRevisionID > 0 {
		// Versioned mode: close old row, insert new.
		_, err = s.db.Exec(`UPDATE graph_edges SET valid_to_revision_id = ? WHERE edge_id = ?`,
			e.ValidFromRevisionID, existingID)
		if err != nil {
			return 0, fmt.Errorf("UpsertEdge close old: %w", err)
		}

		const insQ = `
			INSERT INTO graph_edges
			  (edge_key, from_node_id, to_node_id, edge_type, derivation_kind, context_key,
			   active, first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
			   from_node_key, to_node_key, valid_from_revision_id, context_id, dependency_source)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		`
		res, err := s.db.Exec(insQ,
			e.EdgeKey, e.FromNodeID, e.ToNodeID, e.EdgeType, e.DerivationKind,
			nullableStr(e.ContextKey), activeInt,
			e.FirstSeenRevisionID, e.LastSeenRevisionID, e.Confidence, e.Freshness, e.TrustScore, e.Metadata,
			nullableStr(e.FromNodeKey), nullableStr(e.ToNodeKey), nullableInt64(e.ValidFromRevisionID), nullableInt64(e.ContextID),
			e.DependencySource,
		)
		if err != nil {
			return 0, fmt.Errorf("UpsertEdge versioned insert: %w", err)
		}
		id, _ := res.LastInsertId()
		if err := s.emitEdgeUpsert(e); err != nil {
			return 0, err
		}
		return id, nil
	}

	// Legacy mode: update in place.
	const updQ = `
		UPDATE graph_edges
		SET derivation_kind=?, context_key=?, active=?, last_seen_revision_id=?,
		    confidence=?, freshness=?, trust_score=?, metadata=?, dependency_source=?,
		    from_node_key=COALESCE(?,from_node_key), to_node_key=COALESCE(?,to_node_key)
		WHERE edge_id=?
	`
	_, err = s.db.Exec(updQ,
		e.DerivationKind, nullableStr(e.ContextKey), activeInt,
		e.LastSeenRevisionID, e.Confidence, e.Freshness, e.TrustScore, e.Metadata, e.DependencySource,
		nullableStr(e.FromNodeKey), nullableStr(e.ToNodeKey),
		existingID,
	)
	if err != nil {
		return 0, fmt.Errorf("UpsertEdge update: %w", err)
	}
	if err := s.emitEdgeUpsert(e); err != nil {
		return 0, err
	}
	return existingID, nil
}

// emitEdgeUpsert records an edge_upsert journal event for e.
func (s *Store) emitEdgeUpsert(e EdgeRow) error {
	return s.appendEvent(journalEvent{
		DomainKey:  DomainFromNodeKey(e.FromNodeKey),
		RevisionID: e.LastSeenRevisionID,
		Kind:       EvEdgeUpsert,
		Key:        e.EdgeKey,
		Fields:     edgeEventFields(e),
	})
}

// edgeEventFields builds the journal event payload for an edge upsert.
// Derived values (confidence/freshness/trust_score) are excluded by design.
func edgeEventFields(e EdgeRow) map[string]any {
	f := map[string]any{
		"from": e.FromNodeKey, "to": e.ToNodeKey, "edge_type": e.EdgeType,
		"derivation_kind": e.DerivationKind, "active": e.Active,
		"dependency_source": e.DependencySource,
	}
	if e.ContextKey != "" {
		f["context_key"] = e.ContextKey
	}
	if e.Metadata != "" && e.Metadata != "{}" {
		f["metadata"] = e.Metadata
	}
	return f
}

// GetEdgeByKey returns the current (non-closed) edge with the given edge_key.
func (s *Store) GetEdgeByKey(key string) (*EdgeRow, error) {
	const q = `
		SELECT edge_id, edge_key, from_node_id, to_node_id, edge_type, derivation_kind,
		       COALESCE(context_key,''), active,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
		       COALESCE(from_node_key,''), COALESCE(to_node_key,''),
		       COALESCE(valid_from_revision_id,0), COALESCE(valid_to_revision_id,0), COALESCE(context_id,0),
		       dependency_source
		FROM graph_edges WHERE edge_key = ? AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		ORDER BY edge_id DESC LIMIT 1
	`
	r := &EdgeRow{}
	var activeInt int
	err := s.db.QueryRow(q, key).Scan(
		&r.EdgeID, &r.EdgeKey, &r.FromNodeID, &r.ToNodeID, &r.EdgeType, &r.DerivationKind,
		&r.ContextKey, &activeInt,
		&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
		&r.FromNodeKey, &r.ToNodeKey,
		&r.ValidFromRevisionID, &r.ValidToRevisionID, &r.ContextID,
		&r.DependencySource,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetEdgeByKey %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("GetEdgeByKey %q: %w", key, err)
	}
	r.Active = activeInt != 0
	return r, nil
}

// ListEdges returns current (non-closed) edges matching the filter.
func (s *Store) ListEdges(f EdgeFilter) ([]EdgeRow, error) {
	base := `
		SELECT edge_id, edge_key, from_node_id, to_node_id, edge_type, derivation_kind,
		       COALESCE(context_key,''), active,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
		       COALESCE(from_node_key,''), COALESCE(to_node_key,''),
		       COALESCE(valid_from_revision_id,0), COALESCE(valid_to_revision_id,0), COALESCE(context_id,0),
		       dependency_source
		FROM graph_edges
	`
	// Always filter to current (non-closed) rows.
	conds := []string{"(valid_to_revision_id IS NULL OR valid_to_revision_id = 0)"}
	var args []any
	if f.FromNodeID != 0 {
		conds = append(conds, "from_node_id = ?")
		args = append(args, f.FromNodeID)
	}
	if f.ToNodeID != 0 {
		conds = append(conds, "to_node_id = ?")
		args = append(args, f.ToNodeID)
	}
	if f.EdgeType != "" {
		conds = append(conds, "edge_type = ?")
		args = append(args, f.EdgeType)
	}
	if f.DerivationKind != "" {
		conds = append(conds, "derivation_kind = ?")
		args = append(args, f.DerivationKind)
	}
	if f.Active != nil {
		v := 0
		if *f.Active {
			v = 1
		}
		conds = append(conds, "active = ?")
		args = append(args, v)
	}
	if len(f.DependencySourceIn) > 0 {
		placeholders := make([]string, len(f.DependencySourceIn))
		for i, ds := range f.DependencySourceIn {
			placeholders[i] = "?"
			args = append(args, ds)
		}
		conds = append(conds, "dependency_source IN ("+strings.Join(placeholders, ",")+")")
	}
	base += " WHERE " + strings.Join(conds, " AND ")
	base += " ORDER BY edge_key"

	rows, err := s.db.Query(base, args...)
	if err != nil {
		return nil, fmt.Errorf("ListEdges: %w", err)
	}
	defer rows.Close()

	var out []EdgeRow
	for rows.Next() {
		var r EdgeRow
		var activeInt int
		if err := rows.Scan(
			&r.EdgeID, &r.EdgeKey, &r.FromNodeID, &r.ToNodeID, &r.EdgeType, &r.DerivationKind,
			&r.ContextKey, &activeInt,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
			&r.FromNodeKey, &r.ToNodeKey,
			&r.ValidFromRevisionID, &r.ValidToRevisionID, &r.ContextID,
			&r.DependencySource,
		); err != nil {
			return nil, fmt.Errorf("ListEdges scan: %w", err)
		}
		r.Active = activeInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteEdge sets the edge active=0 (soft delete).
func (s *Store) DeleteEdge(key string) error {
	res, err := s.db.Exec(`UPDATE graph_edges SET active=0 WHERE edge_key=?`, key)
	if err != nil {
		return fmt.Errorf("DeleteEdge: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("DeleteEdge %q: %w", key, ErrNotFound)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: domainFromEdgeKey(key),
		Kind:      EvEdgeStatus,
		Key:       key,
		Fields:    map[string]any{"active": false},
	}); err != nil {
		return err
	}
	return nil
}

// ErrEdgeKeyConflict is returned by RepointEdge when the recomputed edge_key
// already belongs to another current edge (edge_key is UNIQUE). Callers decide:
// hygiene merges deactivate the now-duplicate edge; other passes skip.
var ErrEdgeKeyConflict = errors.New("edge key already exists")

// EdgeRepoint describes which identity fields of an edge change. Zero fields
// keep their current value; the new edge_key is derived from the result.
type EdgeRepoint struct {
	NewFromNodeID  int64
	NewFromNodeKey string
	NewToNodeID    int64
	NewToNodeKey   string
	NewEdgeType    string
}

// RepointEdge rewrites an edge's endpoints and/or type (post-resolve merge
// passes: external-system → service repoint, module-edge re-type, duplicate
// node merge) and recomputes its edge_key. Emits one edge_rekey event keyed by
// the OLD edge_key; replay re-applies by old key, resolving node ids by key.
// Returns ErrEdgeKeyConflict (without mutating) if the new key is taken.
func (s *Store) RepointEdge(edgeID int64, r EdgeRepoint) error {
	cur, err := s.getEdgeByID(edgeID)
	if err != nil {
		return fmt.Errorf("RepointEdge: %w", err)
	}

	// Each side ends on a node id: the one the caller names, else the one the
	// edge has. The key written for it is the key that node's row carries (the
	// ids are authoritative, as in UpsertEdge) — also for a side the caller
	// did not touch, when the row still names a key its node has left.
	fromKey, toKey, edgeType := cur.FromNodeKey, cur.ToNodeKey, cur.EdgeType
	fields := map[string]any{}
	sets := []string{"edge_key = ?"}
	var args []any
	fromID, toID := cur.FromNodeID, cur.ToNodeID
	if r.NewFromNodeKey != "" {
		fromKey, fromID = r.NewFromNodeKey, r.NewFromNodeID
	}
	if r.NewToNodeKey != "" {
		toKey, toID = r.NewToNodeKey, r.NewToNodeID
	}
	if k, ok, err := s.currentNodeKey(fromID); err != nil {
		return fmt.Errorf("RepointEdge from key: %w", err)
	} else if ok {
		fromKey = k
	}
	if k, ok, err := s.currentNodeKey(toID); err != nil {
		return fmt.Errorf("RepointEdge to key: %w", err)
	} else if ok {
		toKey = k
	}
	if r.NewFromNodeKey != "" || fromKey != cur.FromNodeKey {
		sets = append(sets, "from_node_key = ?", "from_node_id = ?")
		args = append(args, fromKey, fromID)
		fields["from"] = fromKey
	}
	if r.NewToNodeKey != "" || toKey != cur.ToNodeKey {
		sets = append(sets, "to_node_key = ?", "to_node_id = ?")
		args = append(args, toKey, toID)
		fields["to"] = toKey
	}
	if r.NewEdgeType != "" {
		edgeType = r.NewEdgeType
		sets = append(sets, "edge_type = ?")
		args = append(args, r.NewEdgeType)
		fields["edge_type"] = r.NewEdgeType
	}
	newKey := fromKey + "->" + toKey + ":" + edgeType
	if newKey == cur.EdgeKey {
		return nil // nothing changes
	}
	var taken int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM graph_edges WHERE edge_key = ?`, newKey).Scan(&taken); err != nil {
		return fmt.Errorf("RepointEdge key check: %w", err)
	}
	if taken > 0 {
		return fmt.Errorf("RepointEdge %q -> %q: %w", cur.EdgeKey, newKey, ErrEdgeKeyConflict)
	}

	args = append([]any{newKey}, args...)
	args = append(args, edgeID)
	if _, err := s.db.Exec(
		`UPDATE graph_edges SET `+strings.Join(sets, ", ")+` WHERE edge_id = ?`, args...); err != nil {
		return fmt.Errorf("RepointEdge update: %w", err)
	}
	fields["new_edge_key"] = newKey
	return s.appendEvent(journalEvent{
		DomainKey: domainFromEdgeKey(cur.EdgeKey),
		Kind:      EvEdgeRekey,
		Key:       cur.EdgeKey,
		Fields:    fields,
	})
}

// FoldEdgeInto merges dup into the current edge under twinKey, which states the
// same relationship: dup's live evidence is restated on the twin and
// dup is deactivated, which invalidates the rows left on it. The evidence of
// the two edges ends on one edge. A retired twin is switched on again when dup
// is active or has live evidence to hand over, so the relationship stays in
// the graph when either edge stated it — an active edge needs no evidence row
// to be one. Every step is an ordinary journaled write (edge_upsert,
// evidence_add, edge_status), so replay repeats the fold without knowing it
// was one; the twin must therefore go by the keys its nodes have now.
func (s *Store) FoldEdgeInto(dup EdgeRow, twinKey string) error {
	evidence, err := s.ListEvidenceByEdge(dup.EdgeID)
	if err != nil {
		return err
	}
	var live, stale []EvidenceRow
	observed := 0 // live observations: a certification label is handed over but is no reason to keep the edge
	for _, ev := range evidence {
		switch ev.EvidenceStatus {
		case "valid", "revalidated":
			live = append(live, ev)
			if ev.EvidencePolarity != "negative" && IsObservationRow(ev) && !VerificationRefutes(ev.VerificationStatus) {
				observed++
			}
		case "stale":
			// Waiting for verification: the claim is not refuted, so it moves
			// to the surviving edge with the status it has, not to the grave.
			stale = append(stale, ev)
		}
	}
	twin, err := s.GetEdgeByKey(twinKey)
	if errors.Is(err, ErrNotFound) && observed == 0 {
		// The key is held by a closed row only: nothing to hand over to.
		return s.RetireMergedEdge(dup.EdgeID, "merged into "+twinKey)
	}
	if err != nil {
		return err
	}
	twinID := twin.EdgeID
	if !twin.Active && (dup.Active || observed > 0) {
		row := dup
		row.EdgeID, row.EdgeKey = 0, twinKey
		row.FromNodeID, row.FromNodeKey, row.ToNodeID, row.ToNodeKey = twin.FromNodeID, twin.FromNodeKey, twin.ToNodeID, twin.ToNodeKey
		row.Active, row.ValidFromRevisionID = true, 0
		if twinID, err = s.UpsertEdge(row); err != nil {
			return err
		}
	}
	for _, ev := range live {
		ev.EvidenceID, ev.EvidenceUID, ev.EdgeID = 0, "", twinID
		ev.ValidFromRevisionID = ev.LastVerifiedRevisionID
		if _, err := s.AddEvidence(ev); err != nil {
			return err
		}
	}
	if len(stale) > 0 {
		held, err := s.ListEvidenceByEdge(twinID)
		if err != nil {
			return err
		}
		type rowKey struct {
			source, repo, file, extractor, polarity string
			line                                    int
		}
		keyOf := func(ev EvidenceRow) rowKey {
			pol := ev.EvidencePolarity
			if pol == "" {
				pol = "positive"
			}
			return rowKey{ev.SourceKind, ev.RepoName, ev.FilePath, ev.ExtractorID, pol, ev.LineStart}
		}
		heldBy := make(map[rowKey][]EvidenceRow, len(held))
		for _, ev := range held {
			heldBy[keyOf(ev)] = append(heldBy[keyOf(ev)], ev)
		}
		for _, ev := range stale {
			// A live row of the twin (valid, revalidated, stale) says it already; restating would
			// turn it back to valid (AddEvidence revalidates a row it finds).
			var closed []EvidenceRow
			twinStates := false
			refuted := false
			for _, h := range heldBy[keyOf(ev)] {
				switch h.EvidenceStatus {
				case "valid", "revalidated", "stale":
					twinStates = true
				case "superseded":
					closed = append(closed, h)
				case "invalidated":
					if VerificationRefutes(h.VerificationStatus) {
						refuted = true // verification showed the claim false at that place: it is not revived
					} else {
						closed = append(closed, h)
					}
				}
			}
			if twinStates || (refuted && len(closed) == 0) {
				continue
			}
			if len(closed) > 0 {
				// The twin's matching row is closed: the duplicate's claim waits for verification, so
				// the row goes back to stale (a journaled status change; AddEvidence would make it valid).
				last := closed[0]
				for _, c := range closed {
					if c.EvidenceID > last.EvidenceID {
						last = c
					}
				}
				if err := s.reopenEvidenceAsStale(last.EvidenceID); err != nil {
					return err
				}
				continue
			}
			ev.EvidenceID, ev.EvidenceUID, ev.EdgeID = 0, "", twinID
			ev.ValidFromRevisionID = ev.LastVerifiedRevisionID
			if _, err := s.AddEvidence(ev); err != nil {
				return err
			}
		}
	}
	return s.RetireMergedEdge(dup.EdgeID, "merged into "+twinKey)
}

// RetireMergedEdge deactivates an edge whose relationship another edge (or no
// edge, for a loop) states now, and closes every row it still holds, stale
// ones included: a closed edge keeps nothing verification could revive. The
// reason is journaled with the transition.
func (s *Store) RetireMergedEdge(edgeID int64, reason string) error {
	cur, err := s.getEdgeByID(edgeID)
	if err != nil {
		return fmt.Errorf("RetireMergedEdge: %w", err)
	}
	if err := s.DeactivateEdge(edgeID, reason); err != nil {
		return err
	}
	// An already-inactive edge skips DeactivateEdge's withdrawal. Stale
	// rows also need closure so verification cannot revive the edge.
	return s.markEvidenceStatusForOwnerFrom("edge", edgeID, cur.EdgeKey, "invalidated", "'valid','revalidated','stale'")
}

// DeactivateEdge sets active=0 on an edge by id and journals an edge_status
// event keyed by edge_key, with a reason for forensics. Transition-only:
// an already-inactive edge emits nothing.
//
// Status/evidence coherence rule (journal P2 spec §2.1): edge active is
// recomputed from evidence after replay, so a forced deactivation must
// invalidate the edge's valid evidence in the same write — otherwise the
// replayed db recomputes the edge back to active and diverges from live.
func (s *Store) DeactivateEdge(edgeID int64, reason string) error {
	cur, err := s.getEdgeByID(edgeID)
	if err != nil {
		return fmt.Errorf("DeactivateEdge: %w", err)
	}
	res, err := s.db.Exec(`UPDATE graph_edges SET active = 0 WHERE edge_id = ? AND active = 1`, edgeID)
	if err != nil {
		return fmt.Errorf("DeactivateEdge update: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already inactive — no transition, no event
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: domainFromEdgeKey(cur.EdgeKey),
		Kind:      EvEdgeStatus,
		Key:       cur.EdgeKey,
		Fields:    map[string]any{"active": false, "reason": reason},
	}); err != nil {
		return err
	}
	// The structural decision (self-loop, duplicate, conflict, cycle, merge)
	// rejects the edge's supporting claims — invalidate them so replay-side
	// trust recompute converges on active=0.
	return s.markEvidenceStatusForOwner("edge", edgeID, cur.EdgeKey, "invalidated")
}

// UpdateEdgeMetadata replaces an edge's metadata by id and journals an
// edge_meta event keyed by edge_key.
func (s *Store) UpdateEdgeMetadata(edgeID int64, metadata string) error {
	cur, err := s.getEdgeByID(edgeID)
	if err != nil {
		return fmt.Errorf("UpdateEdgeMetadata: %w", err)
	}
	if _, err := s.db.Exec(`UPDATE graph_edges SET metadata = ? WHERE edge_id = ?`, metadata, edgeID); err != nil {
		return fmt.Errorf("UpdateEdgeMetadata update: %w", err)
	}
	return s.appendEvent(journalEvent{
		DomainKey: domainFromEdgeKey(cur.EdgeKey),
		Kind:      EvEdgeMeta,
		Key:       cur.EdgeKey,
		Fields:    map[string]any{"metadata": metadata},
	})
}

// getEdgeByID returns the identity columns of an edge by row id.
func (s *Store) getEdgeByID(edgeID int64) (*EdgeRow, error) {
	r := &EdgeRow{EdgeID: edgeID}
	err := s.db.QueryRow(`
		SELECT edge_key, COALESCE(from_node_key,''), COALESCE(to_node_key,''), edge_type, from_node_id, to_node_id
		FROM graph_edges WHERE edge_id = ?`, edgeID,
	).Scan(&r.EdgeKey, &r.FromNodeKey, &r.ToNodeKey, &r.EdgeType, &r.FromNodeID, &r.ToNodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("edge %d: %w", edgeID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("edge %d: %w", edgeID, err)
	}
	return r, nil
}

// EdgeActiveByID reports whether an edge row is currently active.
func (s *Store) EdgeActiveByID(edgeID int64) (bool, error) {
	var active int
	err := s.db.QueryRow(`SELECT active FROM graph_edges WHERE edge_id = ?`, edgeID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("edge %d: %w", edgeID, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("edge %d active: %w", edgeID, err)
	}
	return active != 0, nil
}

// UpdateEdgeTrust updates computed trust fields on an edge.
func (s *Store) UpdateEdgeTrust(edgeID int64, confidence, freshness, trustScore float64, status string) error {
	// A stale edge (no live positive evidence, only stale rows) keeps whatever
	// active flag it has: RetireUnbackedByFiles turns a vanished fact off, and
	// a trust pass must not turn it back on. Only live evidence re-activates.
	activeExpr := "1"
	switch status {
	case "removed", "contradicted":
		activeExpr = "0"
	case "stale", "unknown":
		activeExpr = "active"
	}
	var wasActive int
	var edgeKey string
	if err := s.db.QueryRow(`SELECT active, edge_key FROM graph_edges WHERE edge_id=?`, edgeID).Scan(&wasActive, &edgeKey); err != nil {
		return fmt.Errorf("UpdateEdgeTrust lookup: %w", err)
	}
	_, err := s.db.Exec(`
		UPDATE graph_edges SET confidence=?, freshness=?, trust_score=?, active=`+activeExpr+` WHERE edge_id=?
	`, confidence, freshness, trustScore, edgeID)
	if err != nil {
		return fmt.Errorf("UpdateEdgeTrust: %w", err)
	}
	// The flag moved with the verdict on the evidence (an edge whose only
	// evidence verification rejected is "removed" the moment it is written):
	// that is a transition like any other, and it is journaled. Unjournaled,
	// the replayed database kept the flag the edge was upserted with, and the
	// verdict of a later pass ("stale" keeps the flag it finds) then differed
	// between the live and the replayed database.
	if nowActive := activeAfterTrust(wasActive, status); nowActive != wasActive {
		return s.appendEvent(journalEvent{
			DomainKey: domainFromEdgeKey(edgeKey),
			Kind:      EvEdgeStatus,
			Key:       edgeKey,
			Fields:    map[string]any{"active": nowActive == 1, "status": status, "reason": "trust"},
		})
	}
	return nil
}

// activeAfterTrust is the active flag UpdateEdgeTrust leaves on an edge that
// had flag was, for the status the evidence gives.
func activeAfterTrust(was int, status string) int {
	switch status {
	case "removed", "contradicted":
		return 0
	case "stale", "unknown":
		return was
	}
	return 1
}

// UpdateEdgeVerificationStatus updates the verification_status field on an edge by key.
func (s *Store) UpdateEdgeVerificationStatus(edgeKey, verificationStatus string) error {
	_, err := s.db.Exec(`UPDATE graph_edges SET verification_status=? WHERE edge_key=?`, verificationStatus, edgeKey)
	return err
}

// GetEdgesWithNoValidEvidence returns active edges that have no valid positive evidence.
// These are candidates for needs_review status. Checks edges that have at least one
// evidence record (to exclude edges that were never evidenced) but no currently valid positive evidence.
func (s *Store) GetEdgesWithNoValidEvidence(domainKey string) ([]EdgeRow, error) {
	q := `
		SELECT e.edge_id, e.edge_key, e.from_node_id, e.to_node_id, e.edge_type,
		       e.derivation_kind, COALESCE(e.context_key,''), e.active,
		       COALESCE(e.first_seen_revision_id,0), COALESCE(e.last_seen_revision_id,0),
		       e.confidence, e.freshness, e.trust_score, e.metadata, e.dependency_source
		FROM graph_edges e
		LEFT JOIN graph_nodes n ON e.from_node_id = n.node_id
		WHERE (n.domain_key = ? OR ? = '')
		  AND e.active = 1
		  AND NOT EXISTS (
			SELECT 1 FROM graph_evidence ev
			WHERE ev.edge_id = e.edge_id
			  AND ev.evidence_polarity = 'positive'
			  AND ev.evidence_status IN ('valid','revalidated')
			  AND ` + notCertifiedSQL("ev") + `
		  )
		  AND EXISTS (
			SELECT 1 FROM graph_evidence ev2
			WHERE ev2.edge_id = e.edge_id AND ` + notCertifiedSQL("ev2") + `
		  )
	`
	rows, err := s.db.Query(q, domainKey, domainKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []EdgeRow
	for rows.Next() {
		var r EdgeRow
		if err := rows.Scan(&r.EdgeID, &r.EdgeKey, &r.FromNodeID, &r.ToNodeID, &r.EdgeType,
			&r.DerivationKind, &r.ContextKey, &r.Active,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID,
			&r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata, &r.DependencySource); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetEdgesBetweenNodes returns current (non-closed) edges where both from_node_id and to_node_id
// are within the provided set of node IDs.
func (s *Store) GetEdgesBetweenNodes(nodeIDs []int64) ([]EdgeRow, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(nodeIDs))
	for i := range nodeIDs {
		placeholders[i] = "?"
	}
	inClause := strings.Join(placeholders, ",")

	q := fmt.Sprintf(`
		SELECT edge_id, edge_key, from_node_id, to_node_id, edge_type, derivation_kind,
		       COALESCE(context_key,''), active,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
		       COALESCE(from_node_key,''), COALESCE(to_node_key,''),
		       COALESCE(valid_from_revision_id,0), COALESCE(valid_to_revision_id,0), COALESCE(context_id,0),
		       dependency_source
		FROM graph_edges
		WHERE (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND from_node_id IN (%s)
		  AND to_node_id IN (%s)
		ORDER BY edge_key
	`, inClause, inClause)

	args := make([]any, 0, len(nodeIDs)*2)
	for _, id := range nodeIDs {
		args = append(args, id)
	}
	for _, id := range nodeIDs {
		args = append(args, id)
	}

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("GetEdgesBetweenNodes: %w", err)
	}
	defer rows.Close()

	var out []EdgeRow
	for rows.Next() {
		var r EdgeRow
		var activeInt int
		if err := rows.Scan(
			&r.EdgeID, &r.EdgeKey, &r.FromNodeID, &r.ToNodeID, &r.EdgeType, &r.DerivationKind,
			&r.ContextKey, &activeInt,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
			&r.FromNodeKey, &r.ToNodeKey,
			&r.ValidFromRevisionID, &r.ValidToRevisionID, &r.ContextID,
			&r.DependencySource,
		); err != nil {
			return nil, fmt.Errorf("GetEdgesBetweenNodes scan: %w", err)
		}
		r.Active = activeInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkStaleEdges marks active edges (from nodes in domainKey) with last_seen < revisionID
// as inactive and journals one edge_status event per actual transition. Repeated calls
// are no-ops: only rows still active=1 transition, so no duplicate events.
// Only CURRENT versions (valid_to unset) are considered: a closed historical
// row keeps active=1 but the re-seen edge's current row has last_seen = this
// revision — touching the closed row would emit a bogus stale event for an
// edge that is still alive.
func (s *Store) MarkStaleEdges(domainKey string, revisionID int64) (int64, error) {
	keepImported, importedArgs := stillAssertedByAnImporter("graph_edges", "edge_id")
	args := append([]any{revisionID, domainKey}, importedArgs...)
	rows, err := s.db.Query(`
		SELECT edge_id, edge_key FROM graph_edges
		WHERE active=1
		  AND last_seen_revision_id < ?
		  AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND from_node_id IN (
		    SELECT node_id FROM graph_nodes WHERE domain_key=?
		  )`+keepImported+`
		ORDER BY edge_key`, args...)
	if err != nil {
		return 0, fmt.Errorf("MarkStaleEdges select: %w", err)
	}
	type staleRow struct {
		id  int64
		key string
	}
	var subjects []staleRow
	for rows.Next() {
		var r staleRow
		if err := rows.Scan(&r.id, &r.key); err != nil {
			rows.Close()
			return 0, fmt.Errorf("MarkStaleEdges scan: %w", err)
		}
		subjects = append(subjects, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("MarkStaleEdges rows: %w", err)
	}

	for _, sub := range subjects {
		if _, err := s.db.Exec(`
			UPDATE graph_edges
			SET active=0
			WHERE edge_id=? AND active=1`, sub.id); err != nil {
			return 0, fmt.Errorf("MarkStaleEdges update: %w", err)
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domainKey, RevisionID: revisionID,
			Kind: EvEdgeStatus, Key: sub.key,
			Fields: map[string]any{"active": false, "status": "stale"},
		}); err != nil {
			return 0, err
		}
		// Stale the edge's evidence too (journaled) — same convergence rule as
		// MarkStaleNodes: post-replay trust recompute derives status from
		// evidence, and valid evidence would flip the edge back to active.
		if err := s.markEvidenceStatusForOwner("edge", sub.id, sub.key, "stale"); err != nil {
			return 0, err
		}
	}
	return int64(len(subjects)), nil
}

// ConfigValueRule marks an evidence row that only confirms a configuration
// value (the config file line that holds a host). Such a row does not back the
// call that was derived from it: RetireUnbackedByFiles ignores it when it looks
// for a live row.
const ConfigValueRule = "config_value"

// RetireUnbackedByFiles deactivates the current edges and then the nodes of
// domainKey that have evidence from one of files that is no longer live
// (stale, superseded or invalidated) and no live positive evidence at all: the
// file was extracted again and no longer states them. A retired node takes the
// evidence-free (derived) edges that touch it along, and a derived node left
// without an active edge goes with them, a boundary node (status external)
// included. A node that an active edge with
// evidence still reaches stays, as do entities still asserted by an importer.
// A signal row (SignalExtractorIDs: complexity, churn, test link, similarity,
// coupling) describes a node or an edge and is never the evidence that keeps
// it: a node whose only live rows are signals is retired, and its signal rows
// go stale with it.
// Each transition is journaled like MarkStaleEdges and MarkStaleNodes. Returns
// the number of edges and nodes retired.
func (s *Store) RetireUnbackedByFiles(domainKey string, files []string, revisionID int64) (edges, nodes int64, err error) {
	return s.retireUnbackedByFiles(domainKey, files, false, revisionID)
}

// RetireUnbackedByDeletedFiles is RetireUnbackedByFiles for files that are gone
// from the tree. A file that was only read again still has its node, and the
// node stays while an active edge with evidence reaches it; a deleted file has
// no node any more, so its own node (the one whose file_path is the deleted
// file) is retired whatever other files still state about it, and every edge
// that touches it goes inactive with it, also an edge that another, unchanged
// file still states: an edge is active only while a live node stands at both
// ends. Those edges are not forgotten; if the file comes back, the files that
// state them are read again in the resolve that revives the node (see
// graph.restoredFileReaders) and the edges become active as they state them.
func (s *Store) RetireUnbackedByDeletedFiles(domainKey string, files []string, revisionID int64) (edges, nodes int64, err error) {
	return s.retireUnbackedByFiles(domainKey, files, true, revisionID)
}

func (s *Store) retireUnbackedByFiles(domainKey string, files []string, deleted bool, revisionID int64) (edges, nodes int64, err error) {
	if len(files) == 0 {
		return 0, 0, nil
	}
	if s.InTx() {
		return s.retireUnbackedByFilesTx(domainKey, files, deleted, revisionID)
	}
	err = s.WithTx(func(tx *Store) error {
		var e error
		edges, nodes, e = tx.retireUnbackedByFilesTx(domainKey, files, deleted, revisionID)
		return e
	})
	return edges, nodes, err
}

func (s *Store) retireUnbackedByFilesTx(domainKey string, files []string, deleted bool, revisionID int64) (edges, nodes int64, err error) {
	// Ordinary invalidation leaves structural rows for the next reading. Deleted
	// files get no next reading, even when another file keeps the same fact alive.
	if deleted {
		paths, err := s.LiveEvidencePathsOfDomain(domainKey, StructuralOwnedExtractorIDs)
		if err != nil {
			return 0, 0, err
		}
		live := make(map[string]bool, len(paths))
		for _, p := range paths {
			live[p] = true
		}
		for _, p := range files {
			if !live[p] {
				continue
			}
			for _, id := range StructuralOwnedExtractorIDs {
				if _, err := s.SupersedeEvidenceOfDomainFile(domainKey, p, id, revisionID, "source file deleted"); err != nil {
					return 0, 0, err
				}
			}
		}
	}
	deadFrom := `EXISTS (SELECT 1 FROM graph_evidence de WHERE de.%[1]s = %[2]s.%[1]s
		      AND de.file_path IN (%[3]s) AND (de.evidence_status IN ('stale','superseded','invalidated')
		           OR (de.evidence_status IN ('valid','revalidated') AND ` + refutedSQL("de") + `)))
		  AND NOT EXISTS (SELECT 1 FROM graph_evidence le WHERE le.%[1]s = %[2]s.%[1]s
		      AND le.evidence_polarity = 'positive' AND le.evidence_status IN ('valid','revalidated')
		      AND le.source_kind <> 'synthetic' AND COALESCE(le.ast_rule,'') <> '` + ConfigValueRule + `'
		      AND ` + notSignalSQL("le") + ` AND ` + notRefutedSQL("le") + ` AND ` + notCertifiedSQL("le") + `)`

	// A call derived from a configuration value is as live as that value: when
	// the config row went stale and no config row is live, the unchanged code
	// line that names the symbol no longer backs the call.
	const deadConfig = `EXISTS (SELECT 1 FROM graph_evidence ce WHERE ce.%[1]s = %[2]s.%[1]s
		      AND ce.file_path IN (%[3]s) AND ce.ast_rule = '` + ConfigValueRule + `' AND ce.evidence_status IN ('stale','superseded','invalidated'))
		  AND NOT EXISTS (SELECT 1 FROM graph_evidence cl WHERE cl.%[1]s = %[2]s.%[1]s
		      AND cl.ast_rule = '` + ConfigValueRule + `' AND cl.evidence_polarity = 'positive' AND cl.evidence_status IN ('valid','revalidated'))`
	deadClause := func(col, alias, marks string) string {
		return "((" + fmt.Sprintf(deadFrom, col, alias, marks) + ") OR (" + fmt.Sprintf(deadConfig, col, alias, marks) + "))"
	}

	type subject = retireSubject
	collectOne := s.collectRetireSubjects
	// collect runs the query once per chunk of files (SQLite binds a bounded
	// number of variables per statement), and returns the union, before anything
	// is retired, so the answer does not depend on the chunking. build gets the
	// placeholders and the arguments of the chunk.
	collect := func(build func(marks string, chunk []any) (string, []any)) ([]subject, error) {
		var out []subject
		seen := map[int64]bool{}
		for _, part := range chunkStrings(files, sqlVarChunk) {
			marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
			chunk := make([]any, len(part))
			for i, f := range part {
				chunk[i] = f
			}
			q, args := build(marks, chunk)
			got, err := collectOne(q, args)
			if err != nil {
				return nil, err
			}
			for _, r := range got {
				if !seen[r.id] {
					seen[r.id] = true
					out = append(out, r)
				}
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].key < out[j].key })
		return out, nil
	}
	retireEdge := func(sub subject) error {
		if err := s.retireEdgeRow(domainKey, revisionID, sub); err != nil {
			return err
		}
		edges++
		return nil
	}
	keepE, keepEArgs := stillAssertedByAnImporter("graph_edges", "edge_id")
	subs, err := collect(func(marks string, chunk []any) (string, []any) {
		args := append([]any{domainKey}, chunk...)
		args = append(args, chunk...) // the second IN (...) of deadConfig
		args = append(args, keepEArgs...)
		return `SELECT edge_id, edge_key, from_node_id, to_node_id FROM graph_edges
		WHERE active=1 AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND from_node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key=?)
		  AND ` + deadClause("edge_id", "graph_edges", marks) + keepE + `
		ORDER BY edge_key`, args
	})
	if err != nil {
		return 0, 0, fmt.Errorf("RetireUnbackedByFiles edges: %w", err)
	}
	touched := map[int64]bool{}
	for _, sub := range subs {
		if err := retireEdge(sub); err != nil {
			return edges, nodes, err
		}
		touched[sub.from], touched[sub.to] = true, true
	}

	keepN, keepNArgs := stillAssertedByAnImporter("graph_nodes", "node_id")
	dead, err := collect(func(marks string, chunk []any) (string, []any) {
		args := append([]any{domainKey}, chunk...)
		args = append(args, chunk...)
		nodeDead := deadClause("node_id", "graph_nodes", marks)
		if deleted {
			// The file is the node's existence: it goes whatever the state of the
			// rows that vouched for it (the structural phase's rows are replaced
			// by its own contract, later than this runs).
			nodeDead = "(" + nodeDead + " OR graph_nodes.file_path IN (" + marks + "))"
			args = append(args, chunk...)
		}
		args = append(args, keepNArgs...)
		return `SELECT node_id, node_key, 0, 0 FROM graph_nodes
		WHERE domain_key=? AND status='active' AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND ` + nodeDead + keepN + `
		ORDER BY node_key`, args
	})
	if err != nil {
		return edges, 0, fmt.Errorf("RetireUnbackedByFiles nodes: %w", err)
	}
	deadSet := map[int64]bool{}
	for _, n := range dead {
		deadSet[n.id] = true
		touched[n.id] = true
	}
	// A deleted file's own node: the file is its existence.
	ownNode := map[int64]bool{}
	fileSet := make(map[string]bool, len(files))
	for _, f := range files {
		fileSet[f] = true
	}
	if deleted {
		for _, n := range dead {
			var fp string
			if err := s.db.QueryRow(`SELECT COALESCE(file_path,'') FROM graph_nodes WHERE node_id=?`, n.id).Scan(&fp); err == nil {
				if fileSet[fp] {
					ownNode[n.id] = true
				}
			}
		}
	}
	ce, cn, err := s.cascadeRetireNodes(domainKey, revisionID, touched, deadSet, ownNode)
	edges += ce
	nodes += cn
	return edges, nodes, err
}

// retireSubject is an edge or node about to be retired (from and to are the edge's ends).
type retireSubject struct {
	id       int64
	key      string
	from, to int64
}

func (s *Store) collectRetireSubjects(q string, args []any) ([]retireSubject, error) {
	rows, qerr := s.db.Query(q, args...)
	if qerr != nil {
		return nil, qerr
	}
	defer rows.Close()
	var out []retireSubject
	for rows.Next() {
		var r retireSubject
		if serr := rows.Scan(&r.id, &r.key, &r.from, &r.to); serr != nil {
			return nil, serr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) retireEdgeRow(domainKey string, revisionID int64, sub retireSubject) error {
	if _, err := s.db.Exec(`UPDATE graph_edges SET active=0 WHERE edge_id=? AND active=1`, sub.id); err != nil {
		return fmt.Errorf("RetireUnbackedByFiles edge update: %w", err)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: domainKey, RevisionID: revisionID, Kind: EvEdgeStatus, Key: sub.key,
		Fields: map[string]any{"active": false, "status": "stale"},
	}); err != nil {
		return err
	}
	// Whatever evidence still reads valid on a retired edge (the synthetic
	// row of a derived link, a config-value row) goes stale with it: edge
	// activity is derived from evidence, and a valid row would switch the
	// edge back on in the replayed db.
	return s.markEvidenceStatusForOwner("edge", sub.id, sub.key, "stale")
}

func (s *Store) retireNodeRow(domainKey string, revisionID int64, sub retireSubject) error {
	if _, err := s.db.Exec(`UPDATE graph_nodes SET status='stale' WHERE node_id=? AND status IN ('active','external')`, sub.id); err != nil {
		return fmt.Errorf("RetireUnbackedByFiles node update: %w", err)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: domainKey, RevisionID: revisionID, Kind: EvNodeStatus, Key: sub.key,
		Fields: map[string]any{"status": "stale"},
	}); err != nil {
		return err
	}
	// Its evidence goes with it — the file-less creation row, the signal
	// rows, and the rows its file's re-read left stale: status is derived
	// from evidence, and a valid row would bring the node back at the next
	// trust recalculation (the same coherence rule as RetireNode). The
	// rows are withdrawn, not left awaiting re-verification.
	return s.withdrawNodeEvidence(sub.id, sub.key)
}

// cascadeRetireNodes retires the nodes of touched that nothing live backs any
// more, with the edges that touch them, and follows to the other ends: a node
// with no evidence of its own (derived) or with dead evidence only survives
// through active edges that carry evidence. deadSet names the nodes whose own
// evidence is dead (a node with evidence of its own and not in it stays);
// ownNode the nodes a deleted file stood for (retired whatever still backs them,
// and the walk does not go on from them).
func (s *Store) cascadeRetireNodes(domainKey string, revisionID int64, touched, deadSet, ownNode map[int64]bool) (edges, nodes int64, err error) {
	// A node with no evidence of its own (derived) or with dead evidence only
	// survives through active edges that carry evidence. When none is left, its
	// evidence-free edges and the node go; their other ends are checked next.
	queue := make([]int64, 0, len(touched))
	for id := range touched {
		queue = append(queue, id)
	}
	sort.Slice(queue, func(i, j int) bool { return queue[i] < queue[j] })
	done := map[int64]bool{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if done[id] {
			continue
		}
		done[id] = true
		var key, status, dom string
		var evN int
		if err := s.db.QueryRow(`SELECT node_key, status, domain_key, (SELECT COUNT(*) FROM graph_evidence WHERE node_id = graph_nodes.node_id AND source_kind <> 'synthetic' AND `+notSignalSQL("graph_evidence")+` AND `+notRefutedSQL("graph_evidence")+` AND `+notCertifiedSQL("graph_evidence")+`)
			FROM graph_nodes WHERE node_id=?`, id).Scan(&key, &status, &dom, &evN); err != nil {
			continue
		}
		// A boundary node (external: an endpoint of another repository's
		// service that a call here named) lives by the calls that name it,
		// like any node without evidence of its own.
		if (status != "active" && status != "external") || dom != domainKey || (evN > 0 && !deadSet[id]) {
			continue
		}
		var backed int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM graph_edges e WHERE e.active=1 AND (e.from_node_id=? OR e.to_node_id=?)
			AND EXISTS (SELECT 1 FROM graph_evidence x WHERE x.edge_id = e.edge_id AND `+edgeBackingSQL+`)`, id, id).Scan(&backed); err != nil || (backed > 0 && !ownNode[id]) {
			continue
		}
		// The edges of a node that goes all go with it, also those another file
		// still states: an edge stays active only while a live node stands at
		// both its ends, and a node whose active edge has live evidence would be
		// brought back by the next trust pass (node status is derived).
		derivedQ := `SELECT e.edge_id, e.edge_key, e.from_node_id, e.to_node_id FROM graph_edges e
			WHERE e.active=1 AND (e.from_node_id=? OR e.to_node_id=?) ORDER BY e.edge_key`
		derived, err := s.collectRetireSubjects(derivedQ, []any{id, id})
		if err != nil {
			return edges, nodes, fmt.Errorf("RetireUnbackedByFiles derived edges: %w", err)
		}
		for _, sub := range derived {
			if err := s.retireEdgeRow(domainKey, revisionID, sub); err != nil {
				return edges, nodes, err
			}
			edges++
			if !ownNode[id] {
				queue = append(queue, sub.from, sub.to)
			}
			// A deleted file's own node takes its edges with it and no more:
			// what stood on the other end of them (a flow that also needs other
			// files) is not judged by this deletion.
		}
		if err := s.retireNodeRow(domainKey, revisionID, retireSubject{id: id, key: key}); err != nil {
			return edges, nodes, err
		}
		nodes++
	}
	return edges, nodes, nil
}

// sqlVarChunk is how many file paths one statement binds at a time: SQLite
// fails with "too many SQL variables" past its limit (32766 in current builds,
// 999 in old ones), and a list is bound more than once in one statement.
const sqlVarChunk = 500

// chunkStrings splits list into pieces of at most n.
func chunkStrings(list []string, n int) [][]string {
	var out [][]string
	for len(list) > n {
		out = append(out, list[:n])
		list = list[n:]
	}
	if len(list) > 0 {
		out = append(out, list)
	}
	return out
}

// A stale observation still backs an active relationship while the file is
// waiting to be verified. Withdrawn or refuted observations cannot back it.
var edgeBackingSQL = `x.evidence_polarity = 'positive' AND x.evidence_status IN ('valid','revalidated','stale')
	AND x.source_kind <> 'synthetic' AND COALESCE(x.ast_rule,'') <> '` + ConfigValueRule + `'
	AND ` + notSignalSQL("x") + ` AND ` + notRefutedSQL("x") + ` AND ` + notCertifiedSQL("x")

// EdgeHasLiveEvidence uses current observations to decide whether to revive
// a retired node. Retirement also considers unrefuted stale observations.
func (s *Store) EdgeHasLiveEvidence(edgeID int64) (bool, error) {
	return s.edgeHasBacking(edgeID, true)
}

func (s *Store) edgeHasBacking(edgeID int64, currentOnly bool) (bool, error) {
	q := `SELECT EXISTS (SELECT 1 FROM graph_evidence x WHERE x.edge_id = ? AND ` + edgeBackingSQL
	if currentOnly {
		q += ` AND x.evidence_status <> 'stale'`
	}
	var backed bool
	if err := s.db.QueryRow(q+`)`, edgeID).Scan(&backed); err != nil {
		return false, fmt.Errorf("edge backing: %w", err)
	}
	return backed, nil
}

// ReferencedEntityTypes are the node types of the contract layer that exist
// only because something references them (an endpoint a controller or a call
// names, a topic a producer or a consumer names).
var ReferencedEntityTypes = []string{"endpoint", "topic"}

// referencedCreationExtractors write the file-less row that records why a
// referenced entity exists: the resolver's ensure-node path, and the structural
// phase's own creation row.
var referencedCreationExtractors = map[string]bool{
	"chronicle:resolve:ensure_node": true,
	structuralCreationExtractorID:   true,
}

// structuralCreationExtractorID is the extractor of the structural phase's creation row.
const structuralCreationExtractorID = "chronicle-structural"

// OrphanReferencedEntities lists the active referenced entities (ReferencedEntityTypes)
// of a domain that nothing stands behind any more: no active edge of theirs
// carries backing evidence, and their own current evidence is
// only creation rows that name no file (assertion kind referenced_entity). A node
// with a file-backed row of its own (declared in a spec or a config), with any
// other kind of row, with no row at all, or declared by a manifest stays.
func (s *Store) OrphanReferencedEntities(domainKey string) ([]NodeRow, error) {
	var out []NodeRow
	for _, nodeType := range ReferencedEntityTypes {
		nodes, err := s.ListNodes(NodeFilter{Domain: domainKey, NodeType: nodeType})
		if err != nil {
			return nil, err
		}
		for _, n := range nodes {
			if n.Status != "active" || n.FilePath != "" || strings.Contains(n.Metadata, "declared_by") {
				continue
			}
			orphan, err := s.isOrphanReferencedEntity(n)
			if err != nil {
				return nil, err
			}
			if orphan {
				out = append(out, n)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeKey < out[j].NodeKey })
	return out, nil
}

func (s *Store) isOrphanReferencedEntity(n NodeRow) (bool, error) {
	edges, err := s.ListEdges(EdgeFilter{ToNodeID: n.NodeID})
	if err != nil {
		return false, err
	}
	outEdges, err := s.ListEdges(EdgeFilter{FromNodeID: n.NodeID})
	if err != nil {
		return false, err
	}
	for _, e := range append(edges, outEdges...) {
		if !e.Active {
			continue
		}
		live, err := s.edgeHasBacking(e.EdgeID, false)
		if err != nil {
			return false, err
		}
		if live {
			return false, nil
		}
	}
	evs, err := s.ListEvidenceByNode(n.NodeID)
	if err != nil {
		return false, err
	}
	// creation: live creation rows; closed: creation rows already withdrawn (superseded,
	// invalidated or refuted). A creation row is the one that records why a referenced entity
	// exists: a file-less ensure_node row, or a chronicle-structural referenced_entity row
	// whatever its file (the structural phase anchors it to the file that named the entity, and
	// supersedes it with that file's other rows).
	creation, closed := 0, 0
	for _, ev := range evs {
		if ev.EvidencePolarity != "" && ev.EvidencePolarity != "positive" {
			continue
		}
		if !IsObservationRow(ev) || IsSignalExtractor(ev.ExtractorID) {
			continue
		}
		isCreation := referencedCreationExtractors[ev.ExtractorID] && ev.AssertionKind == "referenced_entity" &&
			(ev.FilePath == "" || ev.ExtractorID == structuralCreationExtractorID)
		live := ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated" || ev.EvidenceStatus == "stale"
		if live && VerificationRefutes(ev.VerificationStatus) {
			live = false
		}
		if !live {
			if isCreation {
				closed++
			}
			continue
		}
		if !isCreation {
			return false, nil // a live row of any other kind: a declaration, an agent's reading, an importer's
		}
		if ev.EvidenceStatus != "stale" {
			creation++
		}
	}
	return creation > 0 || closed > 0, nil
}

// RetireOrphanReferencedEntities retires what OrphanReferencedEntities lists,
// the way an endpoint whose file was re-read is retired: the node goes stale
// with its withdrawn creation row, the derived edges that touch it go inactive,
// and whatever derived node was left with no active edge follows (the flow its
// endpoint triggered). Returns the keys retired, in key order, and the edges and
// nodes that went, the first ones included.
func (s *Store) RetireOrphanReferencedEntities(domainKey string, revisionID int64) (keys []string, edges, nodes int64, err error) {
	run := func(tx *Store) error {
		orphans, err := tx.OrphanReferencedEntities(domainKey)
		if err != nil || len(orphans) == 0 {
			return err
		}
		touched := map[int64]bool{}
		dead := map[int64]bool{}
		for _, n := range orphans {
			touched[n.NodeID], dead[n.NodeID] = true, true
		}
		edges, nodes, err = tx.cascadeRetireNodes(domainKey, revisionID, touched, dead, nil)
		if err != nil {
			return err
		}
		for _, n := range orphans {
			current, err := tx.GetNodeByID(n.NodeID)
			if err != nil {
				return err
			}
			if current.Status == "stale" {
				keys = append(keys, n.NodeKey)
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
		return nil, 0, 0, err
	}
	return keys, edges, nodes, nil
}
