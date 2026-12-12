package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// NodeRow represents a row in graph_nodes.
type NodeRow struct {
	NodeID              int64   `json:"node_id"`
	NodeKey             string  `json:"node_key"`
	Layer               string  `json:"layer"`
	NodeType            string  `json:"node_type"`
	DomainKey           string  `json:"domain_key"`
	Name                string  `json:"name"`
	QualifiedName       string  `json:"qualified_name,omitempty"`
	RepoName            string  `json:"repo_name,omitempty"`
	FilePath            string  `json:"file_path,omitempty"`
	Lang                string  `json:"lang,omitempty"`
	OwnerKey            string  `json:"owner_key,omitempty"`
	Environment         string  `json:"environment,omitempty"`
	Visibility          string  `json:"visibility,omitempty"`
	Status              string  `json:"status"`
	FirstSeenRevisionID int64   `json:"first_seen_revision_id"`
	LastSeenRevisionID  int64   `json:"last_seen_revision_id"`
	Confidence          float64 `json:"confidence"`
	Freshness           float64 `json:"freshness"`
	TrustScore          float64 `json:"trust_score"`
	Metadata            string  `json:"metadata"`
	SymbolName          string  `json:"symbol_name,omitempty"`
	SupportKind         string  `json:"support_kind,omitempty"`
	ValidFromRevisionID int64   `json:"valid_from_revision_id,omitempty"`
	ValidToRevisionID   int64   `json:"valid_to_revision_id,omitempty"`
	ContextID           int64   `json:"context_id,omitempty"`
}

// NodeFilter holds optional filters for ListNodes.
type NodeFilter struct {
	Layer    string
	NodeType string
	Domain   string
	RepoName string
	Status   string
}

// UpsertNode inserts or updates a node by node_key.
// If the key already exists, immutable fields (layer, node_type, domain_key) must match.
// When ValidFromRevisionID > 0 (versioned mode): closes old version and inserts new.
// When ValidFromRevisionID == 0 (legacy mode): updates in place (backward compatible).
// Returns the node_id.
func (s *Store) UpsertNode(n NodeRow) (int64, error) {
	// Look up the current version of this node (one where valid_to is NULL or 0).
	const selQ = `SELECT node_id, layer, node_type, domain_key FROM graph_nodes
		WHERE node_key = ? AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		ORDER BY node_id DESC LIMIT 1`
	row := s.db.QueryRow(selQ, n.NodeKey)
	var existingID int64
	var existingLayer, existingType, existingDomain string
	err := row.Scan(&existingID, &existingLayer, &existingType, &existingDomain)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("UpsertNode lookup: %w", err)
	}

	if errors.Is(err, sql.ErrNoRows) {
		// No existing current version — insert new.
		id, err := s.insertNodeVersion(n)
		if err != nil {
			return 0, err
		}
		if err := s.emitNodeUpsert(n); err != nil {
			return 0, err
		}
		return id, nil
	}

	// Existing: check immutable fields.
	if existingLayer != n.Layer || existingType != n.NodeType || existingDomain != n.DomainKey {
		return 0, fmt.Errorf("UpsertNode conflict: node_key %q immutable fields mismatch (layer=%s/%s, type=%s/%s, domain=%s/%s)",
			n.NodeKey, existingLayer, n.Layer, existingType, n.NodeType, existingDomain, n.DomainKey)
	}

	if n.ValidFromRevisionID > 0 {
		// Versioned mode: close old version, insert new.
		_, err = s.db.Exec(`UPDATE graph_nodes SET valid_to_revision_id = ? WHERE node_id = ?`,
			n.ValidFromRevisionID, existingID)
		if err != nil {
			return 0, fmt.Errorf("UpsertNode close old version: %w", err)
		}
		id, err := s.insertNodeVersion(n)
		if err != nil {
			return 0, err
		}
		if err := s.emitNodeUpsert(n); err != nil {
			return 0, err
		}
		return id, nil
	}

	// Legacy mode: update in place.
	const updQ = `
		UPDATE graph_nodes
		SET name=?, qualified_name=?, repo_name=?, file_path=?, lang=?, owner_key=?,
		    environment=?, visibility=?, status=?, last_seen_revision_id=?,
		    confidence=?, freshness=?, trust_score=?, metadata=?,
		    symbol_name=?, support_kind=?
		WHERE node_id=?
	`
	_, err = s.db.Exec(updQ,
		n.Name, nullableStr(n.QualifiedName), nullableStr(n.RepoName), nullableStr(n.FilePath),
		nullableStr(n.Lang), nullableStr(n.OwnerKey), nullableStr(n.Environment),
		nullableStr(n.Visibility), n.Status, n.LastSeenRevisionID, n.Confidence, n.Freshness, n.TrustScore, n.Metadata,
		nullableStr(n.SymbolName), nullableStr(n.SupportKind),
		existingID,
	)
	if err != nil {
		return 0, fmt.Errorf("UpsertNode update: %w", err)
	}
	if err := s.emitNodeUpsert(n); err != nil {
		return 0, err
	}
	return existingID, nil
}

// emitNodeUpsert records a node_upsert journal event for n.
func (s *Store) emitNodeUpsert(n NodeRow) error {
	return s.appendEvent(journalEvent{
		DomainKey:  n.DomainKey,
		RevisionID: n.LastSeenRevisionID,
		Kind:       EvNodeUpsert,
		Key:        n.NodeKey,
		Fields:     nodeEventFields(n),
	})
}

// nodeEventFields builds the journal event payload for a node upsert.
// Derived values (confidence/freshness/trust_score) are excluded by design.
func nodeEventFields(n NodeRow) map[string]any {
	f := map[string]any{
		"name": n.Name, "layer": n.Layer, "node_type": n.NodeType,
		"domain_key": n.DomainKey, "status": n.Status,
	}
	if n.QualifiedName != "" {
		f["qualified_name"] = n.QualifiedName
	}
	if n.RepoName != "" {
		f["repo_name"] = n.RepoName
	}
	if n.FilePath != "" {
		f["file_path"] = n.FilePath
	}
	if n.Lang != "" {
		f["lang"] = n.Lang
	}
	if n.OwnerKey != "" {
		f["owner_key"] = n.OwnerKey
	}
	if n.Environment != "" {
		f["environment"] = n.Environment
	}
	if n.Visibility != "" {
		f["visibility"] = n.Visibility
	}
	if n.SymbolName != "" {
		f["symbol_name"] = n.SymbolName
	}
	if n.SupportKind != "" {
		f["support_kind"] = n.SupportKind
	}
	if n.Metadata != "" && n.Metadata != "{}" {
		f["metadata"] = n.Metadata
	}
	return f
}

// insertNodeVersion inserts a new node row including versioning columns.
func (s *Store) insertNodeVersion(n NodeRow) (int64, error) {
	const insQ = `
		INSERT INTO graph_nodes
		  (node_key, layer, node_type, domain_key, name, qualified_name, repo_name,
		   file_path, lang, owner_key, environment, visibility, status,
		   first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata,
		   symbol_name, support_kind,
		   valid_from_revision_id, valid_to_revision_id, context_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`
	res, err := s.db.Exec(insQ,
		n.NodeKey, n.Layer, n.NodeType, n.DomainKey, n.Name,
		nullableStr(n.QualifiedName), nullableStr(n.RepoName), nullableStr(n.FilePath),
		nullableStr(n.Lang), nullableStr(n.OwnerKey), nullableStr(n.Environment),
		nullableStr(n.Visibility), n.Status,
		n.FirstSeenRevisionID, n.LastSeenRevisionID, n.Confidence, n.Freshness, n.TrustScore, n.Metadata,
		nullableStr(n.SymbolName), nullableStr(n.SupportKind),
		nullableInt64(n.ValidFromRevisionID), nullableInt64(n.ValidToRevisionID), nullableInt64(n.ContextID),
	)
	if err != nil {
		return 0, fmt.Errorf("UpsertNode insert: %w", err)
	}
	id, _ := res.LastInsertId()
	return id, nil
}

// GetNodeByKey returns the node with the given node_key.
func (s *Store) GetNodeByKey(key string) (*NodeRow, error) {
	const q = `
		SELECT node_id, node_key, layer, node_type, domain_key, name,
		       COALESCE(qualified_name,''), COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(lang,''), COALESCE(owner_key,''), COALESCE(environment,''),
		       COALESCE(visibility,''), status,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata
		FROM graph_nodes WHERE node_key = ? AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		ORDER BY node_id DESC LIMIT 1
	`
	r := &NodeRow{}
	err := s.db.QueryRow(q, key).Scan(
		&r.NodeID, &r.NodeKey, &r.Layer, &r.NodeType, &r.DomainKey, &r.Name,
		&r.QualifiedName, &r.RepoName, &r.FilePath, &r.Lang, &r.OwnerKey,
		&r.Environment, &r.Visibility, &r.Status,
		&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetNodeByKey %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("GetNodeByKey %q: %w", key, err)
	}
	return r, nil
}

// GetNodesByKeys returns nodes matching the given keys (batch lookup).
// Returns found nodes and a list of keys that were not found.
func (s *Store) GetNodesByKeys(keys []string) ([]NodeRow, []string, error) {
	if len(keys) == 0 {
		return nil, nil, nil
	}

	// Build placeholder string for IN clause.
	placeholders := ""
	args := make([]any, len(keys))
	for i, k := range keys {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args[i] = k
	}

	q := `
		SELECT node_id, node_key, layer, node_type, domain_key, name,
		       COALESCE(qualified_name,''), COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(lang,''), COALESCE(owner_key,''), COALESCE(environment,''),
		       COALESCE(visibility,''), status,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata
		FROM graph_nodes
		WHERE node_key IN (` + placeholders + `) AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND status = 'active'
		ORDER BY node_key
	`

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("GetNodesByKeys: %w", err)
	}
	defer rows.Close()

	foundMap := make(map[string]bool, len(keys))
	var out []NodeRow
	for rows.Next() {
		var r NodeRow
		if err := rows.Scan(
			&r.NodeID, &r.NodeKey, &r.Layer, &r.NodeType, &r.DomainKey, &r.Name,
			&r.QualifiedName, &r.RepoName, &r.FilePath, &r.Lang, &r.OwnerKey,
			&r.Environment, &r.Visibility, &r.Status,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
		); err != nil {
			return nil, nil, fmt.Errorf("GetNodesByKeys scan: %w", err)
		}
		foundMap[r.NodeKey] = true
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("GetNodesByKeys rows: %w", err)
	}

	var missing []string
	for _, k := range keys {
		if !foundMap[k] {
			missing = append(missing, k)
		}
	}

	return out, missing, nil
}

// NodeNamesByIDs returns the display name of every node id found, in as few
// queries as SQLite's bound-variable limit allows (one per chunk of ids).
func (s *Store) NodeNamesByIDs(ids []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	for start := 0; start < len(ids); start += sqlVarChunk {
		end := start + sqlVarChunk
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[start:end]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := s.db.Query(`SELECT node_id, name FROM graph_nodes WHERE node_id IN (`+marks+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("NodeNamesByIDs: %w", err)
		}
		for rows.Next() {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, fmt.Errorf("NodeNamesByIDs scan: %w", err)
			}
			out[id] = name
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// GetNodeByID returns the node with the given node_id.
func (s *Store) GetNodeByID(id int64) (*NodeRow, error) {
	const q = `
		SELECT node_id, node_key, layer, node_type, domain_key, name,
		       COALESCE(qualified_name,''), COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(lang,''), COALESCE(owner_key,''), COALESCE(environment,''),
		       COALESCE(visibility,''), status,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata
		FROM graph_nodes WHERE node_id = ?
	`
	r := &NodeRow{}
	err := s.db.QueryRow(q, id).Scan(
		&r.NodeID, &r.NodeKey, &r.Layer, &r.NodeType, &r.DomainKey, &r.Name,
		&r.QualifiedName, &r.RepoName, &r.FilePath, &r.Lang, &r.OwnerKey,
		&r.Environment, &r.Visibility, &r.Status,
		&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("GetNodeByID %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("GetNodeByID %d: %w", id, err)
	}
	return r, nil
}

// GetNodeIDByKey returns the node_id for the given node_key.
func (s *Store) GetNodeIDByKey(key string) (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT node_id FROM graph_nodes WHERE node_key = ?`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("GetNodeIDByKey %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("GetNodeIDByKey %q: %w", key, err)
	}
	return id, nil
}

// ListNodes returns nodes matching the filter, ordered by node_key.
func (s *Store) ListNodes(f NodeFilter) ([]NodeRow, error) {
	base := `
		SELECT node_id, node_key, layer, node_type, domain_key, name,
		       COALESCE(qualified_name,''), COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(lang,''), COALESCE(owner_key,''), COALESCE(environment,''),
		       COALESCE(visibility,''), status,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata
		FROM graph_nodes WHERE (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
	`
	var args []any
	if f.Layer != "" {
		base += " AND layer = ?"
		args = append(args, f.Layer)
	}
	if f.NodeType != "" {
		base += " AND node_type = ?"
		args = append(args, f.NodeType)
	}
	if f.Domain != "" {
		base += " AND domain_key = ?"
		args = append(args, f.Domain)
	}
	if f.RepoName != "" {
		base += " AND repo_name = ?"
		args = append(args, f.RepoName)
	}
	if f.Status != "" {
		base += " AND status = ?"
		args = append(args, f.Status)
	}
	base += " ORDER BY node_key"

	rows, err := s.db.Query(base, args...)
	if err != nil {
		return nil, fmt.Errorf("ListNodes: %w", err)
	}
	defer rows.Close()

	var out []NodeRow
	for rows.Next() {
		var r NodeRow
		if err := rows.Scan(
			&r.NodeID, &r.NodeKey, &r.Layer, &r.NodeType, &r.DomainKey, &r.Name,
			&r.QualifiedName, &r.RepoName, &r.FilePath, &r.Lang, &r.OwnerKey,
			&r.Environment, &r.Visibility, &r.Status,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
		); err != nil {
			return nil, fmt.Errorf("ListNodes scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchNodesByName finds active nodes whose name matches (case-insensitive).
// Returns up to 10 matches, preferring exact matches first.
func (s *Store) SearchNodesByName(name string) ([]NodeRow, error) {
	const q = `
		SELECT node_id, node_key, layer, node_type, domain_key, name,
		       COALESCE(qualified_name,''), COALESCE(repo_name,''), COALESCE(file_path,''),
		       COALESCE(lang,''), COALESCE(owner_key,''), COALESCE(environment,''),
		       COALESCE(visibility,''), status,
		       first_seen_revision_id, last_seen_revision_id, confidence, freshness, trust_score, metadata
		FROM graph_nodes
		WHERE (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		  AND status = 'active'
		  AND name LIKE ?
		ORDER BY
		  CASE WHEN LOWER(name) = LOWER(?) THEN 0 ELSE 1 END,
		  node_key
		LIMIT 10
	`
	rows, err := s.db.Query(q, "%"+name+"%", name)
	if err != nil {
		return nil, fmt.Errorf("SearchNodesByName: %w", err)
	}
	defer rows.Close()

	var out []NodeRow
	for rows.Next() {
		var r NodeRow
		if err := rows.Scan(
			&r.NodeID, &r.NodeKey, &r.Layer, &r.NodeType, &r.DomainKey, &r.Name,
			&r.QualifiedName, &r.RepoName, &r.FilePath, &r.Lang, &r.OwnerKey,
			&r.Environment, &r.Visibility, &r.Status,
			&r.FirstSeenRevisionID, &r.LastSeenRevisionID, &r.Confidence, &r.Freshness, &r.TrustScore, &r.Metadata,
		); err != nil {
			return nil, fmt.Errorf("SearchNodesByName scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteNode sets the status of the node to 'deleted' (tombstone) and
// supersedes its valid evidence — see SetNodeStatus for why deleted facts
// must not keep valid existence evidence.
func (s *Store) DeleteNode(key string) error {
	nodeID, err := s.GetNodeIDByKey(key)
	if err != nil {
		return fmt.Errorf("DeleteNode %q: %w", key, ErrNotFound)
	}
	res, err := s.db.Exec(`UPDATE graph_nodes SET status='deleted' WHERE node_key=?`, key)
	if err != nil {
		return fmt.Errorf("DeleteNode: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("DeleteNode %q: %w", key, ErrNotFound)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: DomainFromNodeKey(key),
		Kind:      EvNodeStatus,
		Key:       key,
		Fields:    map[string]any{"status": "deleted"},
	}); err != nil {
		return err
	}
	return s.markEvidenceStatusForOwner("node", nodeID, key, "superseded")
}

// RekeyNode re-keys a node to a new node_key (stem-merge: an import fact minted
// the node under a class-name key before the file scan produced the path key)
// and rewrites the denormalized keys on every edge touching it. One node_rekey
// event keyed by the OLD key carries the whole rewrite — replay re-applies the
// same UPDATEs after resolving the node by its old key.
//
// An edge whose key under the new node key is already another edge's key (or
// two edges of the node that come to the same key) states a relationship the
// graph already holds. rekeyNodeEdges leaves such an edge behind under its old
// key, and it is then folded into the edge that holds the key (FoldEdgeInto:
// its live evidence is restated there, it is retired).
//
// The fold comes AFTER the node_rekey event, in the journal as in the
// database. Its own events (edge_upsert, evidence_add, edge_status) name the
// keeper by the node's new key, and when the keeper is a row an earlier fold
// left behind, that key is one the node only has once the re-key is applied:
// journaled before it, the edge_upsert named a node that did not exist yet and
// the journal stopped replaying.
func (s *Store) RekeyNode(nodeID int64, oldKey, newKey, filePath string, revisionID int64) error {
	return s.rekeyNode(nodeID, oldKey, newKey, filePath, revisionID, "")
}

// RekeyNodeDisplacing is RekeyNode to a key a node that is no longer active
// (a retired node of a deleted file) still goes by: that node is renamed to
// displacedTo first, in the same node_rekey event, so the move is one event
// and a replay of the journal makes the same two renames. The key must be held
// by a node that is not active, and displacedTo must be free.
func (s *Store) RekeyNodeDisplacing(nodeID int64, oldKey, newKey, filePath string, revisionID int64, displacedTo string) error {
	if displacedTo == "" {
		return fmt.Errorf("RekeyNodeDisplacing %q: no key for the displaced node", newKey)
	}
	return s.rekeyNode(nodeID, oldKey, newKey, filePath, revisionID, displacedTo)
}

// displaceNode renames the node that is not active and goes by key to
// displacedTo, with its edges.
func (s *Store) displaceNode(movingID int64, key, displacedTo string) error {
	var id int64
	var status string
	err := s.db.QueryRow(`SELECT node_id, status FROM graph_nodes WHERE node_key = ? AND node_id <> ?
		AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0) ORDER BY node_id LIMIT 1`, key, movingID).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("displace %q: %w", key, err)
	}
	if status == "active" {
		return fmt.Errorf("displace %q: the node that holds it is active", key)
	}
	layer, nodeType := layerAndTypeOf(displacedTo)
	if _, err := s.db.Exec(
		`UPDATE graph_nodes SET node_key = ?, layer = COALESCE(NULLIF(?,''), layer), node_type = COALESCE(NULLIF(?,''), node_type)
		 WHERE node_id = ?`, displacedTo, layer, nodeType, id); err != nil {
		return fmt.Errorf("displace %q: %w", key, err)
	}
	// Edges that cannot take the new key stay behind under the old one.
	if _, err := s.rekeyNodeEdges(id, displacedTo); err != nil {
		return fmt.Errorf("displace %q: %w", key, err)
	}
	return nil
}

func (s *Store) rekeyNode(nodeID int64, oldKey, newKey, filePath string, revisionID int64, displacedTo string) error {
	if displacedTo != "" {
		if err := s.displaceNode(nodeID, newKey, displacedTo); err != nil {
			return err
		}
	}
	// layer and node_type come WITH the key, because they are part of it:
	// a node keyed code:controller:d:src/x whose node_type still says provider
	// contradicts itself, and every reader that filters by type — impact,
	// search, the C4 views — answers about the type rather than the key.
	// Rekeying a node and leaving its type behind is how one node came to be
	// two different things depending on which column you asked.
	layer, nodeType := layerAndTypeOf(newKey)
	if _, err := s.db.Exec(
		`UPDATE graph_nodes SET node_key = ?, file_path = ?, last_seen_revision_id = ?,
		        layer = COALESCE(NULLIF(?,''), layer), node_type = COALESCE(NULLIF(?,''), node_type)
		 WHERE node_id = ?`,
		newKey, nullableStr(filePath), revisionID, layer, nodeType, nodeID); err != nil {
		return fmt.Errorf("RekeyNode node update: %w", err)
	}
	left, err := s.rekeyNodeEdges(nodeID, newKey)
	if err != nil {
		return fmt.Errorf("RekeyNode: %w", err)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey:  DomainFromNodeKey(oldKey),
		RevisionID: revisionID,
		Kind:       EvNodeRekey,
		Key:        oldKey,
		Fields:     rekeyFields(newKey, filePath, displacedTo),
	}); err != nil {
		return err
	}
	for _, e := range left {
		_, _, held := rekeyedEdgeKeys(e, nodeID, newKey)
		if err := s.FoldEdgeInto(e, held); err != nil {
			return fmt.Errorf("RekeyNode: fold %q into %q: %w", e.EdgeKey, held, err)
		}
	}
	return nil
}

func rekeyFields(newKey, filePath, displacedTo string) map[string]any {
	f := map[string]any{"new_key": newKey, "file_path": filePath}
	if displacedTo != "" {
		f["displace_to"] = displacedTo
	}
	return f
}

// currentNodeKey is the node_key the row nodeID carries now. ok is false when
// there is no such row (or no id to look up).
func (s *Store) currentNodeKey(nodeID int64) (key string, ok bool, err error) {
	if nodeID <= 0 {
		return "", false, nil
	}
	err = s.db.QueryRow(`SELECT node_key FROM graph_nodes WHERE node_id = ?`, nodeID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return key, true, nil
}

// edgesTouchingNode lists every edge row on nodeID in the order a rekey
// handles them: active edges first, then by edge_key. Neither depends on row
// ids, so the live database and a replayed one walk the same order.
func (s *Store) edgesTouchingNode(nodeID int64) ([]EdgeRow, error) {
	rows, err := s.db.Query(`
		SELECT edge_id, edge_key, from_node_id, to_node_id, edge_type, derivation_kind,
		       COALESCE(context_key,''), active,
		       COALESCE(first_seen_revision_id,0), COALESCE(last_seen_revision_id,0), confidence, freshness, trust_score, metadata,
		       COALESCE(from_node_key,''), COALESCE(to_node_key,''),
		       COALESCE(valid_from_revision_id,0), COALESCE(valid_to_revision_id,0), COALESCE(context_id,0),
		       dependency_source
		FROM graph_edges WHERE from_node_id = ? OR to_node_id = ?
		ORDER BY active DESC, edge_key`, nodeID, nodeID)
	if err != nil {
		return nil, err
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
			return nil, err
		}
		r.Active = activeInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// rekeyedEdgeKeys is what an edge on nodeID is called once the node goes by
// newKey: the node's side(s) take the new key, the other side keeps its own.
func rekeyedEdgeKeys(e EdgeRow, nodeID int64, newKey string) (from, to, edgeKey string) {
	from, to = e.FromNodeKey, e.ToNodeKey
	if e.FromNodeID == nodeID {
		from = newKey
	}
	if e.ToNodeID == nodeID {
		to = newKey
	}
	return from, to, from + "->" + to + ":" + e.EdgeType
}

// edgeKeysInUse returns which of keys some edge row goes by, in one query per
// 400 keys.
func (s *Store) edgeKeysInUse(keys []string) (map[string]bool, error) {
	used := map[string]bool{}
	for len(keys) > 0 {
		n := min(len(keys), 400)
		args := make([]any, n)
		for i, k := range keys[:n] {
			args[i] = k
		}
		keys = keys[n:]
		rows, err := s.db.Query(`SELECT edge_key FROM graph_edges WHERE edge_key IN (?`+strings.Repeat(",?", n-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return nil, err
			}
			used[k] = true
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return used, nil
}

// rekeyNodeEdges rewrites the denormalized from/to node keys and the derived
// edge_key on every edge touching nodeID, and returns the edges it had to
// leave behind. Shared by RekeyNode and its replay.
//
// edge_key is unique. An edge whose new key another edge holds is left as it
// is, under its old key and still naming the key the node had: who takes a
// contested key is the edge that already goes by it, else the first in rekey
// order (active, then by key). An edge blocked only by one that has since
// moved is tried again. None of this depends on row ids, so replay lands on
// the same rows. RekeyNode then folds each edge left behind into the holder of
// its key and retires it; replay does the same from the fold's own events and
// ignores the returned list.
//
// What becomes of a retired row left behind: it stays in the database, and the
// snapshot export (snapshot.FromStore) leaves it out because an inactive edge
// naming a node key no exported node has is dropped silently there. That holds
// while the key is unused; if another node later takes the key, or this node
// returns to it, the row is a retired edge between two existing nodes and is
// exported as one (active:false) — and a re-key back folds onto it.
func (s *Store) rekeyNodeEdges(nodeID int64, newKey string) ([]EdgeRow, error) {
	edges, err := s.edgesTouchingNode(nodeID)
	if err != nil {
		return nil, fmt.Errorf("edges of node: %w", err)
	}
	// Keys in use: by this node's edges (tracked here as they move) and, for
	// the keys they want, by any edge at all — one lookup for the node.
	var wanted []string
	for _, e := range edges {
		if _, _, k := rekeyedEdgeKeys(e, nodeID, newKey); k != e.EdgeKey {
			wanted = append(wanted, k)
		}
	}
	held, err := s.edgeKeysInUse(wanted)
	if err != nil {
		return nil, fmt.Errorf("edge key check: %w", err)
	}
	for len(edges) > 0 {
		var blocked []EdgeRow
		for _, e := range edges {
			from, to, k := rekeyedEdgeKeys(e, nodeID, newKey)
			if k != e.EdgeKey {
				if held[k] {
					blocked = append(blocked, e)
					continue
				}
				delete(held, e.EdgeKey)
				held[k] = true
			}
			if _, err := s.db.Exec(
				`UPDATE graph_edges SET from_node_key = ?, to_node_key = ?, edge_key = ? WHERE edge_id = ?`,
				from, to, k, e.EdgeID); err != nil {
				return nil, fmt.Errorf("edge_key recompute: %w", err)
			}
		}
		if len(blocked) == len(edges) {
			return blocked, nil // nothing moved this round: these stay behind
		}
		edges = blocked
	}
	return nil, nil
}

// SetNodeStatus sets a node's status by id and journals the transition as a
// node_status event keyed by node_key. No-op (and no event) if the status
// already matches — transition-only, like MarkStaleNodes.
func (s *Store) SetNodeStatus(nodeID int64, status string) error {
	var nodeKey, oldStatus string
	if err := s.db.QueryRow(
		`SELECT node_key, status FROM graph_nodes WHERE node_id = ?`, nodeID,
	).Scan(&nodeKey, &oldStatus); err != nil {
		return fmt.Errorf("SetNodeStatus lookup %d: %w", nodeID, err)
	}
	if oldStatus == status {
		return nil
	}
	if _, err := s.db.Exec(`UPDATE graph_nodes SET status = ? WHERE node_id = ?`, status, nodeID); err != nil {
		return fmt.Errorf("SetNodeStatus update: %w", err)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: DomainFromNodeKey(nodeKey),
		Kind:      EvNodeStatus,
		Key:       nodeKey,
		Fields:    map[string]any{"status": status},
	}); err != nil {
		return err
	}
	if status == "deleted" {
		// A deleted node must not keep valid existence evidence: trust recompute
		// derives status from evidence and would resurrect it (on the journal
		// replay side first — live and replay then diverge). The merge passes
		// delete placeholders whose representation moved to another node, so
		// their evidence is superseded, not refuted.
		return s.markEvidenceStatusForOwner("node", nodeID, nodeKey, "superseded")
	}
	return nil
}

// UpdateNodeMetadata replaces the metadata JSON on a node row. Used by the
// complexity pass to fold derived metrics into the node without a versioned
// re-upsert (mirrors UpdateNodeTrust's single-column update).
func (s *Store) UpdateNodeMetadata(nodeID int64, metadata string) error {
	if metadata == "" {
		metadata = "{}"
	}
	if _, err := s.db.Exec(`UPDATE graph_nodes SET metadata=? WHERE node_id=?`, metadata, nodeID); err != nil {
		return fmt.Errorf("UpdateNodeMetadata: %w", err)
	}
	return nil
}

// UpdateNodeTrust updates computed trust fields on a node.
func (s *Store) UpdateNodeTrust(nodeID int64, confidence, freshness, trustScore float64, status string) error {
	_, err := s.db.Exec(`
		UPDATE graph_nodes SET confidence=?, freshness=?, trust_score=?, status=? WHERE node_id=?
	`, confidence, freshness, trustScore, status, nodeID)
	if err != nil {
		return fmt.Errorf("UpdateNodeTrust: %w", err)
	}
	return nil
}

// MarkStaleNodes marks active nodes not seen in this revision as stale and
// journals one node_status event per actual transition. Repeated calls are
// no-ops: only rows still 'active' transition, so no duplicate events.
// Only CURRENT versions (valid_to unset) are considered: in versioned mode a
// closed historical row keeps status='active' but a re-seen node's current row
// has last_seen = this revision — marking the closed row would emit a bogus
// stale event for a node that is still very much alive.
func (s *Store) MarkStaleNodes(domainKey string, revisionID int64) (int64, error) {
	keepImported, importedArgs := stillAssertedByAnImporter("graph_nodes", "node_id")
	args := append([]any{domainKey, revisionID}, importedArgs...)
	rows, err := s.db.Query(`
		SELECT node_id, node_key FROM graph_nodes
		WHERE domain_key=? AND status='active' AND last_seen_revision_id < ?
		  AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)`+keepImported+`
		ORDER BY node_key`, args...)
	if err != nil {
		return 0, fmt.Errorf("MarkStaleNodes select: %w", err)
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
			return 0, fmt.Errorf("MarkStaleNodes scan: %w", err)
		}
		subjects = append(subjects, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("MarkStaleNodes rows: %w", err)
	}

	for _, sub := range subjects {
		if _, err := s.db.Exec(`
			UPDATE graph_nodes
			SET status='stale'
			WHERE node_id=? AND status='active'`, sub.id); err != nil {
			return 0, fmt.Errorf("MarkStaleNodes update: %w", err)
		}
		if err := s.appendEvent(journalEvent{
			DomainKey: domainKey, RevisionID: revisionID,
			Kind: EvNodeStatus, Key: sub.key,
			Fields: map[string]any{"status": "stale"},
		}); err != nil {
			return 0, err
		}
		// Stale the node's evidence too (journaled). Status is recomputed from
		// evidence after journal replay — a stale node with valid evidence
		// recomputes back to active and replay diverges from live.
		if err := s.markEvidenceStatusForOwner("node", sub.id, sub.key, "stale"); err != nil {
			return 0, err
		}
	}
	return int64(len(subjects)), nil
}

// RetireNode marks one active node stale and journals the transition, and
// withdraws its evidence in the same write so the derived status stays coherent
// (a stale node with valid evidence recomputes back to active). No-op for a
// node that is not active. Returns whether the node was retired.
func (s *Store) RetireNode(nodeID, revisionID int64) (bool, error) {
	var key, domain string
	err := s.db.QueryRow(`SELECT node_key, domain_key FROM graph_nodes WHERE node_id=? AND status='active'`, nodeID).Scan(&key, &domain)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("RetireNode lookup: %w", err)
	}
	if _, err := s.db.Exec(`UPDATE graph_nodes SET status='stale' WHERE node_id=? AND status='active'`, nodeID); err != nil {
		return false, fmt.Errorf("RetireNode update: %w", err)
	}
	if err := s.appendEvent(journalEvent{
		DomainKey: domain, RevisionID: revisionID, Kind: EvNodeStatus, Key: key,
		Fields: map[string]any{"status": "stale"},
	}); err != nil {
		return false, err
	}
	if err := s.withdrawNodeEvidence(nodeID, key); err != nil {
		return false, err
	}
	return true, nil
}

// nullableStr returns nil for empty strings so they're stored as NULL.
func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func defaultStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// CountNodesByStatus counts nodes in one status ('active', 'stale', ...).
// Empty domainKey counts across every domain.
func (s *Store) CountNodesByStatus(domainKey, status string) (int, error) {
	q := `SELECT COUNT(*) FROM graph_nodes WHERE status = ?`
	args := []any{status}
	if domainKey != "" {
		q += ` AND domain_key = ?`
		args = append(args, domainKey)
	}
	var n int
	if err := s.db.QueryRow(q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountNodesByStatus: %w", err)
	}
	return n, nil
}

// layerAndTypeOf reads the two fixed segments a node key opens with:
// layer:type:domain:qualified_name. Empty strings for a key that does not have
// them, so a caller leaves the stored values alone rather than blanking them.
func layerAndTypeOf(nodeKey string) (layer, nodeType string) {
	parts := strings.SplitN(nodeKey, ":", 4)
	if len(parts) < 4 {
		return "", ""
	}
	return parts[0], parts[1]
}

// RetireDomain deactivates everything the domain holds: its active edges, and its active and external nodes
// (an external node is a reference a call made; with the domain gone nothing reaches it). Edges that
// touch a node of the domain from outside go inactive too. Each transition is journaled like
// MarkStaleEdges and MarkStaleNodes and the evidence of what is retired goes stale with it. It is the
// healing step for a domain a wrong key once stamped (a display name used as the key): the nodes under the
// right key take over. Returns the number of edges and nodes retired.
func (s *Store) RetireDomain(domainKey string, revisionID int64) (edges, nodes int64, err error) {
	type row struct {
		id  int64
		key string
	}
	collect := func(q string) ([]row, error) {
		rows, err := s.db.Query(q, domainKey)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.key); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	es, err := collect(`SELECT edge_id, edge_key FROM graph_edges
		WHERE active=1 AND (from_node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key=?1)
		                 OR to_node_id IN (SELECT node_id FROM graph_nodes WHERE domain_key=?1))
		ORDER BY edge_key`)
	if err != nil {
		return 0, 0, fmt.Errorf("RetireDomain edges: %w", err)
	}
	for _, e := range es {
		if _, err := s.db.Exec(`UPDATE graph_edges SET active=0 WHERE edge_id=? AND active=1`, e.id); err != nil {
			return edges, nodes, fmt.Errorf("RetireDomain edge update: %w", err)
		}
		if err := s.appendEvent(journalEvent{DomainKey: domainKey, RevisionID: revisionID, Kind: EvEdgeStatus, Key: e.key,
			Fields: map[string]any{"active": false, "status": "stale"}}); err != nil {
			return edges, nodes, err
		}
		if err := s.markEvidenceStatusForOwner("edge", e.id, e.key, "stale"); err != nil {
			return edges, nodes, err
		}
		edges++
	}
	ns, err := collect(`SELECT node_id, node_key FROM graph_nodes
		WHERE domain_key=? AND status IN ('active','external')
		  AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)
		ORDER BY node_key`)
	if err != nil {
		return edges, 0, fmt.Errorf("RetireDomain nodes: %w", err)
	}
	for _, n := range ns {
		if _, err := s.db.Exec(`UPDATE graph_nodes SET status='stale' WHERE node_id=? AND status IN ('active','external')`, n.id); err != nil {
			return edges, nodes, fmt.Errorf("RetireDomain node update: %w", err)
		}
		if err := s.appendEvent(journalEvent{DomainKey: domainKey, RevisionID: revisionID, Kind: EvNodeStatus, Key: n.key,
			Fields: map[string]any{"status": "stale"}}); err != nil {
			return edges, nodes, err
		}
		if err := s.markEvidenceStatusForOwner("node", n.id, n.key, "stale"); err != nil {
			return edges, nodes, err
		}
		nodes++
	}
	return edges, nodes, nil
}
