package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func outboxKinds(t *testing.T, s *Store) map[string]int {
	t.Helper()
	rows, err := s.conn.Query(`SELECT kind, COUNT(*) FROM journal_outbox GROUP BY kind`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		rows.Scan(&k, &n)
		out[k] = n
	}
	return out
}

func TestNodeEdgeChokepointsEmitEvents(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")

	var nodeID int64
	err := s.WithTx(func(tx *Store) error {
		var err error
		nodeID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		_, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:b", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "b", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		bID, _ := tx.GetNodeIDByKey("code:module:dom:b")
		_, err = tx.UpsertEdge(EdgeRow{
			EdgeKey:    "code:module:dom:a->code:module:dom:b:IMPORTS",
			FromNodeID: nodeID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
			Active: true, LastSeenRevisionID: revID, Metadata: "{}",
			FromNodeKey: "code:module:dom:a", ToNodeKey: "code:module:dom:b",
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteNode("code:module:dom:b"); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvNodeUpsert] != 2 {
		t.Errorf("node_upsert = %d, want 2", kinds[EvNodeUpsert])
	}
	if kinds[EvEdgeUpsert] != 1 {
		t.Errorf("edge_upsert = %d, want 1", kinds[EvEdgeUpsert])
	}
	if kinds[EvNodeStatus] != 1 {
		t.Errorf("node_status = %d, want 1 (DeleteNode tombstone)", kinds[EvNodeStatus])
	}
}

func TestEvidenceChokepointsEmitEvents(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	var nodeID int64
	s.WithTx(func(tx *Store) error {
		var err error
		nodeID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		return err
	})

	_, err := s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: nodeID, SourceKind: "file", FilePath: "a.ts",
		LineStart: 3, ExtractorID: "x", ExtractorVersion: "1.0",
		Confidence: 0.8, AssertionKind: "import", Metadata: "{}",
		ValidFromRevisionID: revID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Re-observation (same dedup key) → evidence_status, not a second evidence_add.
	_, err = s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: nodeID, SourceKind: "file", FilePath: "a.ts",
		LineStart: 3, ExtractorID: "x", ExtractorVersion: "1.0",
		Confidence: 0.8, AssertionKind: "import", Metadata: "{}",
		ValidFromRevisionID: revID,
	})
	if err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvEvidenceAdd] != 1 {
		t.Errorf("evidence_add = %d, want 1", kinds[EvEvidenceAdd])
	}
	if kinds[EvEvidenceStatus] != 1 {
		t.Errorf("evidence_status = %d, want 1 (re-observation)", kinds[EvEvidenceStatus])
	}
	if kinds[EvRevisionOpen] != 1 {
		t.Errorf("revision_open = %d, want 1", kinds[EvRevisionOpen])
	}

	var subj, owner string
	s.QueryRowScan(`SELECT subject_key, COALESCE(owner_key,'') FROM journal_outbox WHERE kind='evidence_add'`, &subj, &owner)
	if !strings.HasPrefix(subj, "evidence:") {
		t.Errorf("evidence subject_key = %q, want evidence:<hash>", subj)
	}
	if owner != "code:module:dom:a" {
		t.Errorf("owner_key = %q, want node key", owner)
	}
	// evidence_uid persisted on the row
	var uid string
	s.QueryRowScan(`SELECT COALESCE(evidence_uid,'') FROM graph_evidence`, &uid)
	if uid != subj {
		t.Errorf("evidence_uid = %q, want %q (same as event subject)", uid, subj)
	}
}

func TestAliasGlossarySnapshotEmitEvents(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	var nodeID int64
	s.WithTx(func(tx *Store) error {
		var err error
		nodeID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		return err
	})
	aliasID, err := s.AddAlias(AliasRow{NodeID: nodeID, Alias: "alpha", AliasKind: "name", Confidence: 0.8})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveAlias(aliasID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertTerm(DomainTerm{DomainKey: "dom", Term: "battle"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSnapshot(SnapshotRow{RevisionID: revID, DomainKey: "dom", Kind: "full"}); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	for kind, want := range map[string]int{
		EvAliasAdd: 1, EvAliasDel: 1, EvGlossarySet: 1, EvSnapshot: 1,
	} {
		if kinds[kind] != want {
			t.Errorf("%s = %d, want %d", kind, kinds[kind], want)
		}
	}
}

func TestMarkStaleEmitsTransitionOnlyEvents(t *testing.T) {
	s := openJournalTestStore(t)
	rev1, _ := s.CreateRevision("dom", "", "r1", "manual", "full", "{}")
	s.WithTx(func(tx *Store) error {
		_, err := tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: rev1, Metadata: "{}",
		})
		return err
	})
	rev2, _ := s.CreateRevision("dom", "r1", "r2", "manual", "incremental", "{}")

	if _, err := s.MarkStaleNodes("dom", rev2); err != nil {
		t.Fatal(err)
	}
	// Second call: node already stale → no new event.
	if _, err := s.MarkStaleNodes("dom", rev2); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvNodeStatus] != 1 {
		t.Errorf("node_status = %d, want exactly 1 (transition-only)", kinds[EvNodeStatus])
	}
}

// TestMarkStaleSkipsReSeenVersionedNodes: in versioned mode, re-upserting a
// node closes the rev1 row (valid_to set, status stays 'active') and inserts a
// current row with last_seen=rev2. MarkStaleNodes must not match the closed
// historical row — the node IS present in this revision — and must not touch
// the current row or emit any node_status:stale event.
func TestMarkStaleSkipsReSeenVersionedNodes(t *testing.T) {
	s := openJournalTestStore(t)
	rev1, _ := s.CreateRevision("dom", "", "r1", "manual", "full", "{}")
	if err := s.WithTx(func(tx *Store) error {
		_, err := tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: rev1,
			ValidFromRevisionID: rev1, Metadata: "{}",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rev2, _ := s.CreateRevision("dom", "r1", "r2", "manual", "incremental", "{}")
	// Re-seen at rev2 — versioned close+insert.
	if err := s.WithTx(func(tx *Store) error {
		_, err := tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: rev2,
			ValidFromRevisionID: rev2, Metadata: "{}",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	n, err := s.MarkStaleNodes("dom", rev2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("MarkStaleNodes marked %d nodes, want 0 (node was re-seen at rev2)", n)
	}
	var status string
	if err := s.QueryRowScan(`SELECT status FROM graph_nodes
		WHERE node_key='code:module:dom:a'
		  AND (valid_to_revision_id IS NULL OR valid_to_revision_id = 0)`, &status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Errorf("current version status = %q, want active", status)
	}
	kinds := outboxKinds(t, s)
	if kinds[EvNodeStatus] != 0 {
		t.Errorf("node_status events = %d, want 0 (no stale transition happened)", kinds[EvNodeStatus])
	}
}

// seedNodesAndEdge creates nodes a, b and an a->b IMPORTS edge; returns ids.
func seedNodesAndEdge(t *testing.T, s *Store, revID int64) (aID, bID, edgeID int64) {
	t.Helper()
	err := s.WithTx(func(tx *Store) error {
		var err error
		aID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		bID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:b", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "b", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		if err != nil {
			return err
		}
		edgeID, err = tx.UpsertEdge(EdgeRow{
			EdgeKey:    "code:module:dom:a->code:module:dom:b:IMPORTS",
			FromNodeID: aID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
			Active: true, LastSeenRevisionID: revID, Metadata: "{}",
			FromNodeKey: "code:module:dom:a", ToNodeKey: "code:module:dom:b",
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return aID, bID, edgeID
}

// replayInto flushes src's journal and replays it into a fresh store.
func replayInto(t *testing.T, src *Store) *Store {
	t.Helper()
	if _, err := src.FlushJournal(); err != nil {
		t.Fatal(err)
	}
	dst := openJournalTestStore(t)
	if _, err := dst.ReplayJournal(filepath.Join(src.Dir(), "events")); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestRekeyNodeEmitsAndReplays(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, _ := seedNodesAndEdge(t, s, revID)

	if err := s.RekeyNode(aID, "code:module:dom:a", "code:module:dom:src/a", "src/a.ts", revID); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvNodeRekey] != 1 {
		t.Errorf("node_rekey = %d, want 1", kinds[EvNodeRekey])
	}
	var key, fields string
	s.QueryRowScan(`SELECT subject_key, fields FROM journal_outbox WHERE kind='node_rekey'`, &key, &fields)
	if key != "code:module:dom:a" {
		t.Errorf("node_rekey key = %q, want old node key", key)
	}
	for _, want := range []string{`"new_key":"code:module:dom:src/a"`, `"file_path":"src/a.ts"`} {
		if !strings.Contains(fields, want) {
			t.Errorf("node_rekey fields = %s, missing %s", fields, want)
		}
	}

	dst := replayInto(t, s)
	for _, db := range map[string]*Store{"live": s, "replay": dst} {
		var nodeKey, filePath string
		if err := db.QueryRowScan(`SELECT node_key, COALESCE(file_path,'') FROM graph_nodes WHERE name='a'`, &nodeKey, &filePath); err != nil {
			t.Fatal(err)
		}
		if nodeKey != "code:module:dom:src/a" || filePath != "src/a.ts" {
			t.Errorf("rekeyed node = %q file=%q, want new key + file path", nodeKey, filePath)
		}
		var edgeKey, fromKey string
		if err := db.QueryRowScan(`SELECT edge_key, from_node_key FROM graph_edges`, &edgeKey, &fromKey); err != nil {
			t.Fatal(err)
		}
		if edgeKey != "code:module:dom:src/a->code:module:dom:b:IMPORTS" || fromKey != "code:module:dom:src/a" {
			t.Errorf("edge after rekey = %q from=%q, want rewritten keys", edgeKey, fromKey)
		}
	}
}

func TestRepointEdgeToNodeEmitsAndReplays(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)
	var cID int64
	s.WithTx(func(tx *Store) error {
		var err error
		cID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:c", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "c", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		return err
	})

	if err := s.RepointEdge(edgeID, EdgeRepoint{NewToNodeID: cID, NewToNodeKey: "code:module:dom:c"}); err != nil {
		t.Fatal(err)
	}

	var key, fields string
	s.QueryRowScan(`SELECT subject_key, fields FROM journal_outbox WHERE kind='edge_rekey'`, &key, &fields)
	if key != "code:module:dom:a->code:module:dom:b:IMPORTS" {
		t.Errorf("edge_rekey key = %q, want OLD edge key", key)
	}
	var f map[string]string
	if err := json.Unmarshal([]byte(fields), &f); err != nil {
		t.Fatal(err)
	}
	if f["new_edge_key"] != "code:module:dom:a->code:module:dom:c:IMPORTS" || f["to"] != "code:module:dom:c" {
		t.Errorf("edge_rekey fields = %s, want new_edge_key + to", fields)
	}

	dst := replayInto(t, s)
	for _, db := range map[string]*Store{"live": s, "replay": dst} {
		var toKey string
		var toID int64
		if err := db.QueryRowScan(`SELECT to_node_key, to_node_id FROM graph_edges`, &toKey, &toID); err != nil {
			t.Fatal(err)
		}
		if toKey != "code:module:dom:c" {
			t.Errorf("to_node_key = %q, want code:module:dom:c", toKey)
		}
		gotID, err := db.GetNodeIDByKey("code:module:dom:c")
		if err != nil || toID != gotID {
			t.Errorf("to_node_id = %d, want id of c (%d, err=%v)", toID, gotID, err)
		}
	}
}

func TestRepointEdgeRetypeEmitsAndReplays(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)

	if err := s.RepointEdge(edgeID, EdgeRepoint{NewEdgeType: "CONTAINS"}); err != nil {
		t.Fatal(err)
	}
	var fields string
	s.QueryRowScan(`SELECT fields FROM journal_outbox WHERE kind='edge_rekey'`, &fields)
	if !strings.Contains(fields, `"edge_type":"CONTAINS"`) {
		t.Errorf("edge_rekey fields = %s, missing edge_type", fields)
	}

	dst := replayInto(t, s)
	for _, db := range map[string]*Store{"live": s, "replay": dst} {
		var edgeKey, edgeType string
		if err := db.QueryRowScan(`SELECT edge_key, edge_type FROM graph_edges`, &edgeKey, &edgeType); err != nil {
			t.Fatal(err)
		}
		if edgeType != "CONTAINS" || edgeKey != "code:module:dom:a->code:module:dom:b:CONTAINS" {
			t.Errorf("after retype: key=%q type=%q", edgeKey, edgeType)
		}
	}
}

func TestRepointEdgeKeyConflict(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, bID, edgeID := seedNodesAndEdge(t, s, revID)
	// A CONTAINS edge for the same pair already exists — retype must conflict.
	s.WithTx(func(tx *Store) error {
		_, err := tx.UpsertEdge(EdgeRow{
			EdgeKey:    "code:module:dom:a->code:module:dom:b:CONTAINS",
			FromNodeID: aID, ToNodeID: bID, EdgeType: "CONTAINS", DerivationKind: "hard",
			Active: true, LastSeenRevisionID: revID, Metadata: "{}",
			FromNodeKey: "code:module:dom:a", ToNodeKey: "code:module:dom:b",
		})
		return err
	})

	err := s.RepointEdge(edgeID, EdgeRepoint{NewEdgeType: "CONTAINS"})
	if !errors.Is(err, ErrEdgeKeyConflict) {
		t.Fatalf("err = %v, want ErrEdgeKeyConflict", err)
	}
	kinds := outboxKinds(t, s)
	if kinds[EvEdgeRekey] != 0 {
		t.Errorf("edge_rekey = %d, want 0 (conflict must not emit)", kinds[EvEdgeRekey])
	}
	// Original edge untouched.
	var importsCount int
	s.QueryRowScan(`SELECT COUNT(*) FROM graph_edges WHERE edge_type='IMPORTS'`, &importsCount)
	if importsCount != 1 {
		t.Errorf("IMPORTS edges = %d, want 1 (conflict must not mutate)", importsCount)
	}
}

func TestDeactivateEdgeEmitsEdgeStatusOnce(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)

	if err := s.DeactivateEdge(edgeID, "duplicate_contains"); err != nil {
		t.Fatal(err)
	}
	// Second call: already inactive — transition-only, no second event.
	if err := s.DeactivateEdge(edgeID, "duplicate_contains"); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvEdgeStatus] != 1 {
		t.Errorf("edge_status = %d, want exactly 1", kinds[EvEdgeStatus])
	}
	var key, fields string
	s.QueryRowScan(`SELECT subject_key, fields FROM journal_outbox WHERE kind='edge_status'`, &key, &fields)
	if key != "code:module:dom:a->code:module:dom:b:IMPORTS" {
		t.Errorf("edge_status key = %q, want edge key", key)
	}
	for _, want := range []string{`"active":false`, `"reason":"duplicate_contains"`} {
		if !strings.Contains(fields, want) {
			t.Errorf("edge_status fields = %s, missing %s", fields, want)
		}
	}

	dst := replayInto(t, s)
	var active int
	dst.QueryRowScan(`SELECT active FROM graph_edges`, &active)
	if active != 0 {
		t.Errorf("replayed edge active = %d, want 0", active)
	}
}

func TestUpdateEdgeMetadataEmitsAndReplays(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	_, _, edgeID := seedNodesAndEdge(t, s, revID)

	meta := `{"unmatched_calls":[{"method":"GET","path":"/x/42"}]}`
	if err := s.UpdateEdgeMetadata(edgeID, meta); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvEdgeMeta] != 1 {
		t.Errorf("edge_meta = %d, want 1", kinds[EvEdgeMeta])
	}
	var key string
	s.QueryRowScan(`SELECT subject_key FROM journal_outbox WHERE kind='edge_meta'`, &key)
	if key != "code:module:dom:a->code:module:dom:b:IMPORTS" {
		t.Errorf("edge_meta key = %q, want edge key", key)
	}

	dst := replayInto(t, s)
	var got string
	dst.QueryRowScan(`SELECT metadata FROM graph_edges`, &got)
	if got != meta {
		t.Errorf("replayed metadata = %s, want %s", got, meta)
	}
}

func TestSetNodeStatusEmitsTransitionOnly(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, _, _ := seedNodesAndEdge(t, s, revID)

	if err := s.SetNodeStatus(aID, "deleted"); err != nil {
		t.Fatal(err)
	}
	// Same status again — no second event.
	if err := s.SetNodeStatus(aID, "deleted"); err != nil {
		t.Fatal(err)
	}

	kinds := outboxKinds(t, s)
	if kinds[EvNodeStatus] != 1 {
		t.Errorf("node_status = %d, want exactly 1", kinds[EvNodeStatus])
	}
	var key, fields string
	s.QueryRowScan(`SELECT subject_key, fields FROM journal_outbox WHERE kind='node_status'`, &key, &fields)
	if key != "code:module:dom:a" || !strings.Contains(fields, `"status":"deleted"`) {
		t.Errorf("node_status key=%q fields=%s", key, fields)
	}

	dst := replayInto(t, s)
	var status string
	dst.QueryRowScan(`SELECT status FROM graph_nodes WHERE node_key='code:module:dom:a'`, &status)
	if status != "deleted" {
		t.Errorf("replayed status = %q, want deleted", status)
	}
}

// TestMarkStaleNodesStalesEvidence: a node going stale must stale its evidence
// (journaled), or the post-replay trust recompute derives "active" from the
// still-valid evidence and replay diverges from live (the kafka/redis bug).
func TestMarkStaleNodesStalesEvidence(t *testing.T) {
	s := openJournalTestStore(t)
	rev1, _ := s.CreateRevision("dom", "", "r1", "manual", "full", "{}")
	var aID int64
	s.WithTx(func(tx *Store) error {
		var err error
		aID, err = tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: rev1, Metadata: "{}",
		})
		return err
	})
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: aID, SourceKind: "file", FilePath: "a.ts",
		LineStart: 1, ExtractorID: "x", ExtractorVersion: "1.0",
		Confidence: 0.8, AssertionKind: "import", Metadata: "{}",
		ValidFromRevisionID: rev1,
	}); err != nil {
		t.Fatal(err)
	}
	rev2, _ := s.CreateRevision("dom", "r1", "r2", "manual", "incremental", "{}")

	if _, err := s.MarkStaleNodes("dom", rev2); err != nil {
		t.Fatal(err)
	}

	var evStatus string
	s.QueryRowScan(`SELECT evidence_status FROM graph_evidence LIMIT 1`, &evStatus)
	if evStatus != "stale" {
		t.Errorf("evidence_status = %q, want stale", evStatus)
	}
	var staleEvents int
	s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind='evidence_status' AND fields LIKE '%stale%'`, &staleEvents)
	if staleEvents != 1 {
		t.Errorf("evidence_status stale events = %d, want 1", staleEvents)
	}

	dst := replayInto(t, s)
	var replayed string
	dst.QueryRowScan(`SELECT evidence_status FROM graph_evidence`, &replayed)
	if replayed != "stale" {
		t.Errorf("replayed evidence_status = %q, want stale", replayed)
	}
}

// TestDeleteNodeSupersedesEvidence: deleting a node (tombstone or merge pass)
// must supersede its valid evidence — otherwise the post-replay trust recompute
// derives "active" from it and resurrects the node only on the replay side
// (the external_system merge bug).
func TestDeleteNodeSupersedesEvidence(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "r1", "manual", "full", "{}")
	var aID int64
	s.WithTx(func(tx *Store) error {
		var err error
		aID, err = tx.UpsertNode(NodeRow{
			NodeKey: "service:external_system:dom:x", Layer: "service", NodeType: "external_system", DomainKey: "dom",
			Name: "x", Status: "active", LastSeenRevisionID: revID, Metadata: "{}",
		})
		return err
	})
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "node", NodeID: aID, SourceKind: "file", FilePath: "a.ts",
		LineStart: 1, ExtractorID: "x", ExtractorVersion: "1.0",
		Confidence: 0.8, AssertionKind: "http_call", Metadata: "{}",
		ValidFromRevisionID: revID,
	}); err != nil {
		t.Fatal(err)
	}

	// SetNodeStatus(deleted) — the merge-pass path. (DeleteNode shares the rule.)
	if err := s.SetNodeStatus(aID, "deleted"); err != nil {
		t.Fatal(err)
	}

	var evStatus string
	s.QueryRowScan(`SELECT evidence_status FROM graph_evidence LIMIT 1`, &evStatus)
	if evStatus != "superseded" {
		t.Errorf("evidence_status = %q, want superseded", evStatus)
	}
	var supersededEvents int
	s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind='evidence_status' AND fields LIKE '%superseded%'`, &supersededEvents)
	if supersededEvents != 1 {
		t.Errorf("evidence_status superseded events = %d, want 1", supersededEvents)
	}

	dst := replayInto(t, s)
	var status, replayedEv string
	dst.QueryRowScan(`SELECT status FROM graph_nodes`, &status)
	dst.QueryRowScan(`SELECT evidence_status FROM graph_evidence`, &replayedEv)
	if status != "deleted" || replayedEv != "superseded" {
		t.Errorf("replayed node status=%q evidence=%q, want deleted/superseded", status, replayedEv)
	}
}

func TestNodeEventFieldsExcludeDerived(t *testing.T) {
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	s.WithTx(func(tx *Store) error {
		_, err := tx.UpsertNode(NodeRow{
			NodeKey: "code:module:dom:a", Layer: "code", NodeType: "module", DomainKey: "dom",
			Name: "a", Status: "active", LastSeenRevisionID: revID,
			Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9, Metadata: "{}",
		})
		return err
	})
	var fields string
	s.QueryRowScan(`SELECT fields FROM journal_outbox WHERE kind='node_upsert'`, &fields)
	for _, banned := range []string{"confidence", "freshness", "trust_score"} {
		if strings.Contains(fields, banned) {
			t.Errorf("event fields contain derived value %q: %s", banned, fields)
		}
	}
}

// liveEdgeEvidenceLines lists the line_start of the live positive evidence on
// the current edge under key, sorted.
func liveEdgeEvidenceLines(t *testing.T, s *Store, key string) []int {
	t.Helper()
	e, err := s.GetEdgeByKey(key)
	if err != nil {
		t.Fatalf("edge %s: %v", key, err)
	}
	rows, err := s.ListEvidenceByEdge(e.EdgeID)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, ev := range rows {
		if ev.EvidencePolarity != "negative" && (ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated") {
			lines = append(lines, ev.LineStart)
		}
	}
	sort.Ints(lines)
	return lines
}

func addEdgeEvidenceAt(t *testing.T, s *Store, edgeID, revID int64, line int) {
	t.Helper()
	if _, err := s.AddEvidence(EvidenceRow{
		TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "a.ts",
		LineStart: line, ExtractorID: "x", ExtractorVersion: "1.0",
		Confidence: 0.8, AssertionKind: "import", Metadata: "{}",
		ValidFromRevisionID: revID,
	}); err != nil {
		t.Fatal(err)
	}
}

// assertReplaysClean flushes s's journal, replays it into a fresh store and
// fails unless the replayed graph equals the live one.
func assertReplaysClean(t *testing.T, s *Store, when string) {
	t.Helper()
	if _, err := s.FlushJournal(); err != nil {
		t.Fatal(err)
	}
	dst := openJournalTestStore(t)
	if _, err := dst.ReplayJournal(filepath.Join(s.Dir(), "events")); err != nil {
		t.Fatalf("%s: the journal does not replay: %v", when, err)
	}
	diff, err := DiffGraphStores(s, dst)
	if err != nil {
		t.Fatal(err)
	}
	if !diff.Clean() {
		t.Fatalf("%s: replay differs from live:\n%s", when, diff)
	}
}

func activeEdgeCount(t *testing.T, s *Store) (rows, active int) {
	t.Helper()
	if err := s.QueryRowScan(`SELECT COUNT(*), COALESCE(SUM(active),0) FROM graph_edges`, &rows, &active); err != nil {
		t.Fatal(err)
	}
	return rows, active
}

// A node is re-keyed and one of its edges would take a key another edge
// already goes by. edge_key is unique: the rewrite used to fail with "UNIQUE
// constraint failed: graph_edges.edge_key" and took the resolve down. The edge
// that cannot move is folded into the one that holds the key: its evidence is
// restated there, it is retired and stays behind under its old key. Re-keying
// the node back folds the other way, onto the row left behind.
//
// The seed is honest (every edge names the key its node has when it is
// written; only the second edge's own key is spelled the other way), so the
// journal replays, and it must replay to the live graph after each re-key.
func TestRekeyNodeOntoExistingEdgeFoldsIt(t *testing.T) {
	const (
		oldA    = "code:module:dom:a"
		newA    = "code:module:dom:src/a"
		b       = "code:module:dom:b"
		oldEdge = oldA + "->" + b + ":IMPORTS"
		newEdge = newA + "->" + b + ":IMPORTS"
	)
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, bID, edgeID := seedNodesAndEdge(t, s, revID)
	addEdgeEvidenceAt(t, s, edgeID, revID, 3)
	// The same relationship, already written under the key a is about to get.
	twinID, err := s.UpsertEdge(EdgeRow{
		EdgeKey: newEdge, FromNodeID: aID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: oldA, ToNodeKey: b,
	})
	if err != nil {
		t.Fatal(err)
	}
	if twinID == edgeID {
		t.Fatal("seed: the second edge was merged into the first")
	}
	addEdgeEvidenceAt(t, s, twinID, revID, 9)
	assertReplaysClean(t, s, "seed")

	if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
		t.Fatalf("RekeyNode onto an existing edge key: %v", err)
	}
	one := func(keeper, retired, nodeKey string) {
		t.Helper()
		if rows, active := activeEdgeCount(t, s); rows != 2 || active != 1 {
			t.Fatalf("edges = %d (%d active), want 2 rows, 1 active", rows, active)
		}
		k, err := s.GetEdgeByKey(keeper)
		if err != nil || !k.Active || k.FromNodeID != aID || k.ToNodeID != bID || k.FromNodeKey != nodeKey {
			t.Fatalf("keeper %s = %+v, %v; want active on a -> b, from %s", keeper, k, err, nodeKey)
		}
		if got := liveEdgeEvidenceLines(t, s, keeper); len(got) != 2 || got[0] != 3 || got[1] != 9 {
			t.Errorf("live evidence on %s at lines %v, want [3 9]: both edges' evidence ends on one edge", keeper, got)
		}
		r, err := s.GetEdgeByKey(retired)
		if err != nil || r.Active {
			t.Fatalf("retired %s = %+v, %v; want an inactive row under its old key", retired, r, err)
		}
		if got := liveEdgeEvidenceLines(t, s, retired); len(got) != 0 {
			t.Errorf("retired edge %s still holds live evidence at lines %v", retired, got)
		}
	}
	one(newEdge, oldEdge, newA)
	kinds := outboxKinds(t, s)
	if kinds[EvNodeRekey] != 1 {
		t.Errorf("node_rekey = %d, want 1", kinds[EvNodeRekey])
	}
	var reason string
	s.QueryRowScan(`SELECT fields FROM journal_outbox WHERE kind='edge_status' AND subject_key='`+oldEdge+`'`, &reason)
	if !strings.Contains(reason, `"active":false`) || !strings.Contains(reason, "merged into "+newA) {
		t.Errorf("the fold is not journaled as a retirement of %s: %s", oldEdge, reason)
	}
	assertReplaysClean(t, s, "after the re-key")

	// And back: the edge under the new key now meets the retired row, which
	// still names the key the node is returning to.
	if err := s.RekeyNode(aID, newA, oldA, "", revID); err != nil {
		t.Fatalf("RekeyNode back: %v", err)
	}
	one(oldEdge, newEdge, oldA)
	assertReplaysClean(t, s, "after re-keying back")

	// And there again.
	if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
		t.Fatalf("RekeyNode a third time: %v", err)
	}
	one(newEdge, oldEdge, newA)
	assertReplaysClean(t, s, "after the third re-key")
}

// An active edge with no evidence rows (the local-call INJECTS upsert writes
// none) meets a retired twin under the node's new key. One of the two stays
// active: the fold used to switch the twin on only when there was evidence to
// move, and retired the edge regardless, so the relationship disappeared.
func TestRekeyNodeFoldKeepsAnEvidenceLessEdgeActive(t *testing.T) {
	const (
		oldA    = "code:module:dom:a"
		newA    = "code:module:dom:src/a"
		b       = "code:module:dom:b"
		newEdge = newA + "->" + b + ":IMPORTS"
	)
	for _, tc := range []struct {
		name           string
		edgeOn, twinOn bool
		wantActive     int
	}{
		{"active edge, retired twin", true, false, 1},
		{"retired edge, active twin", false, true, 1},
		{"both active", true, true, 1},
		{"both retired", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openJournalTestStore(t)
			revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
			aID, bID, edgeID := seedNodesAndEdge(t, s, revID) // a -> b, active, no evidence
			if !tc.edgeOn {
				if err := s.DeactivateEdge(edgeID, "seed"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.UpsertEdge(EdgeRow{
				EdgeKey: newEdge, FromNodeID: aID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
				Active: tc.twinOn, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: oldA, ToNodeKey: b,
			}); err != nil {
				t.Fatal(err)
			}
			assertReplaysClean(t, s, "seed")
			if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
				t.Fatalf("RekeyNode: %v", err)
			}
			if rows, active := activeEdgeCount(t, s); rows != 2 || active != tc.wantActive {
				t.Fatalf("edges = %d (%d active), want 2 rows, %d active", rows, active, tc.wantActive)
			}
			if tc.wantActive == 1 {
				if k, err := s.GetEdgeByKey(newEdge); err != nil || !k.Active {
					t.Errorf("the edge under the node's new key = %+v, %v; want it active", k, err)
				}
			}
			assertReplaysClean(t, s, "after the re-key")
		})
	}
}

// Two edges of the node that come to ONE key under the node's new key (both
// are a -> b; one goes by another spelling). The first in rekey order —
// active, then by key — takes the key; the order does not depend on row ids,
// so a replayed database picks the same one.
func TestRekeyNodeFoldsItsOwnEdgesThatMeet(t *testing.T) {
	const (
		oldA = "code:module:dom:a"
		newA = "code:module:dom:src/a"
		b    = "code:module:dom:b"
	)
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, bID, edgeID := seedNodesAndEdge(t, s, revID)
	addEdgeEvidenceAt(t, s, edgeID, revID, 3)
	const other = "code:module:dom:zz-a->" + b + ":IMPORTS"
	otherID, err := s.UpsertEdge(EdgeRow{
		EdgeKey: other, FromNodeID: aID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: oldA, ToNodeKey: b,
	})
	if err != nil {
		t.Fatal(err)
	}
	addEdgeEvidenceAt(t, s, otherID, revID, 9)
	assertReplaysClean(t, s, "seed")

	if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
		t.Fatalf("RekeyNode: %v", err)
	}
	const kept = newA + "->" + b + ":IMPORTS"
	k, err := s.GetEdgeByKey(kept)
	if err != nil || !k.Active || k.EdgeID != edgeID {
		t.Fatalf("keeper = %+v, %v; want the edge first in key order (id %d), active under %s", k, err, edgeID, kept)
	}
	if got := liveEdgeEvidenceLines(t, s, kept); len(got) != 2 || got[0] != 3 || got[1] != 9 {
		t.Errorf("live evidence on the keeper at lines %v, want [3 9]", got)
	}
	r, err := s.GetEdgeByKey(other)
	if err != nil || r.Active || len(liveEdgeEvidenceLines(t, s, other)) != 0 {
		t.Errorf("the edge that met it = %+v, %v; want retired under its old key with no live evidence", r, err)
	}
	if rows, active := activeEdgeCount(t, s); rows != 2 || active != 1 {
		t.Errorf("edges = %d (%d active), want 2 rows, 1 active", rows, active)
	}
	assertReplaysClean(t, s, "after the re-key")
}

// A caller that resolved a node by id and still holds the key the node had
// before a re-key. The ids are authoritative: the stored edge, its journal
// event and the replayed graph carry the node's current key, and the edge is
// the one that already states the relationship, not a second row beside it.
func TestUpsertEdgeCorrectsAStaleNodeKey(t *testing.T) {
	const (
		oldA    = "code:module:dom:a"
		newA    = "code:module:dom:src/a"
		b       = "code:module:dom:b"
		c       = "code:module:dom:c"
		newEdge = newA + "->" + b + ":IMPORTS"
	)
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, bID, edgeID := seedNodesAndEdge(t, s, revID)
	cID, err := s.UpsertNode(NodeRow{NodeKey: c, Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "c", Status: "active", LastSeenRevisionID: revID, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
		t.Fatal(err)
	}

	// The relationship that exists, restated under the stale spelling.
	id, err := s.UpsertEdge(EdgeRow{
		EdgeKey: oldA + "->" + b + ":IMPORTS", FromNodeID: aID, ToNodeID: bID, EdgeType: "IMPORTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: oldA, ToNodeKey: b,
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != edgeID {
		t.Errorf("the restated edge is row %d, want the existing row %d", id, edgeID)
	}
	// A new relationship, stale on the "to" side.
	if _, err := s.UpsertEdge(EdgeRow{
		EdgeKey: c + "->" + oldA + ":IMPORTS", FromNodeID: cID, ToNodeID: aID, EdgeType: "IMPORTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: c, ToNodeKey: oldA,
	}); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{newEdge: true, c + "->" + newA + ":IMPORTS": true}
	edges, err := s.ListEdges(EdgeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != len(want) {
		t.Errorf("%d edges, want %d", len(edges), len(want))
	}
	for _, e := range edges {
		if !want[e.EdgeKey] || e.EdgeKey != e.FromNodeKey+"->"+e.ToNodeKey+":"+e.EdgeType {
			t.Errorf("stored edge %s (from %s, to %s): want the node's current key throughout", e.EdgeKey, e.FromNodeKey, e.ToNodeKey)
		}
	}
	var stale int
	s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind='edge_upsert'
		AND lamport > (SELECT lamport FROM journal_outbox WHERE kind='node_rekey')
		AND (subject_key LIKE '%`+oldA+`-%' OR subject_key LIKE '%`+oldA+`:%' OR fields LIKE '%"`+oldA+`"%')`, &stale)
	if stale != 0 {
		t.Errorf("%d edge_upsert events written after the re-key still name %s", stale, oldA)
	}
	var after int
	s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind='edge_upsert'
		AND lamport > (SELECT lamport FROM journal_outbox WHERE kind='node_rekey') AND fields LIKE '%"`+newA+`"%'`, &after)
	if after != 2 {
		t.Errorf("%d edge_upsert events after the re-key name %s, want 2", after, newA)
	}
	assertReplaysClean(t, s, "after the stale upserts")
}

// RepointEdge is given a stale key for the node it moves an edge onto: the row
// and the edge_rekey event carry the key that node has.
func TestRepointEdgeCorrectsAStaleNodeKey(t *testing.T) {
	const (
		oldA = "code:module:dom:a"
		newA = "code:module:dom:src/a"
		b    = "code:module:dom:b"
		c    = "code:module:dom:c"
	)
	s := openJournalTestStore(t)
	revID, _ := s.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	aID, bID, _ := seedNodesAndEdge(t, s, revID)
	cID, err := s.UpsertNode(NodeRow{NodeKey: c, Layer: "code", NodeType: "module", DomainKey: "dom",
		Name: "c", Status: "active", LastSeenRevisionID: revID, Metadata: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	cb, err := s.UpsertEdge(EdgeRow{
		EdgeKey: c + "->" + b + ":CALLS", FromNodeID: cID, ToNodeID: bID, EdgeType: "CALLS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: revID, Metadata: "{}", FromNodeKey: c, ToNodeKey: b,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RekeyNode(aID, oldA, newA, "src/a.ts", revID); err != nil {
		t.Fatal(err)
	}
	if err := s.RepointEdge(cb, EdgeRepoint{NewToNodeID: aID, NewToNodeKey: oldA}); err != nil {
		t.Fatal(err)
	}
	e, err := s.GetEdgeByKey(c + "->" + newA + ":CALLS")
	if err != nil || e.ToNodeID != aID || e.ToNodeKey != newA {
		t.Fatalf("repointed edge = %+v, %v; want it on a under %s", e, err, newA)
	}
	var fields string
	s.QueryRowScan(`SELECT fields FROM journal_outbox WHERE kind='edge_rekey'`, &fields)
	if strings.Contains(fields, `"`+oldA+`"`) || !strings.Contains(fields, `"to":"`+newA+`"`) {
		t.Errorf("edge_rekey fields = %s, want the node's current key", fields)
	}
	assertReplaysClean(t, s, "after the repoint")
}
