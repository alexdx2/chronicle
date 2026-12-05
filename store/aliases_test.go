package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestAliasCRUD(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Create a revision and node to attach aliases to.
	revID := createTestRevision(t, s)
	nodeID := createTestNode(t, s, revID)

	// Add alias.
	aliasID, err := s.AddAlias(AliasRow{
		NodeID:     nodeID,
		Alias:      "Orders API",
		AliasKind:  "openapi_title",
		Confidence: 0.9,
	})
	if err != nil {
		t.Fatalf("AddAlias: %v", err)
	}
	if aliasID == 0 {
		t.Fatal("expected non-zero alias_id")
	}

	// List by node.
	aliases, err := s.ListAliasesByNode(nodeID)
	if err != nil {
		t.Fatalf("ListAliasesByNode: %v", err)
	}
	if len(aliases) != 1 {
		t.Fatalf("expected 1 alias, got %d", len(aliases))
	}
	if aliases[0].Alias != "Orders API" {
		t.Errorf("expected alias 'Orders API', got %q", aliases[0].Alias)
	}
	if aliases[0].NormalizedAlias != "orders api" {
		t.Errorf("expected normalized 'orders api', got %q", aliases[0].NormalizedAlias)
	}

	// Lookup by normalized alias.
	found, err := s.ListAliasesByNormalized("orders api", "openapi_title")
	if err != nil {
		t.Fatalf("ListAliasesByNormalized: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 match, got %d", len(found))
	}

	// Duplicate alias (same node, same normalized, same kind) should fail.
	_, err = s.AddAlias(AliasRow{
		NodeID:     nodeID,
		Alias:      "orders api",
		AliasKind:  "openapi_title",
		Confidence: 0.8,
	})
	if err == nil {
		t.Fatal("expected duplicate alias to fail")
	}

	// Different kind should succeed.
	_, err = s.AddAlias(AliasRow{
		NodeID:     nodeID,
		Alias:      "orders api",
		AliasKind:  "dns",
		Confidence: 0.8,
	})
	if err != nil {
		t.Fatalf("AddAlias different kind: %v", err)
	}

	// Remove alias.
	err = s.RemoveAlias(aliasID)
	if err != nil {
		t.Fatalf("RemoveAlias: %v", err)
	}

	aliases, err = s.ListAliasesByNode(nodeID)
	if err != nil {
		t.Fatalf("ListAliasesByNode after remove: %v", err)
	}
	if len(aliases) != 1 {
		t.Fatalf("expected 1 alias after remove (dns one remains), got %d", len(aliases))
	}
}

func TestListAliasesAll(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	revID := createTestRevision(t, s)
	nodeID := createTestNode(t, s, revID)

	if _, err := s.AddAlias(AliasRow{NodeID: nodeID, Alias: "OrderController", AliasKind: "class_name", Confidence: 0.9}); err != nil {
		t.Fatalf("AddAlias: %v", err)
	}
	if _, err := s.AddAlias(AliasRow{NodeID: nodeID, Alias: "orders-api", AliasKind: "dns", Confidence: 0.8}); err != nil {
		t.Fatalf("AddAlias: %v", err)
	}

	all, err := s.ListAliasesAll()
	if err != nil {
		t.Fatalf("ListAliasesAll: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 aliases, got %d", len(all))
	}
	if all[0].NodeID != nodeID || all[1].NodeID != nodeID {
		t.Errorf("expected both aliases on node %d, got %+v", nodeID, all)
	}
	if all[0].NormalizedAlias != "ordercontroller" {
		t.Errorf("expected first alias 'ordercontroller' (alias_id order), got %q", all[0].NormalizedAlias)
	}
}

func createTestRevision(t *testing.T, s *Store) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO graph_revisions (domain_key, git_after_sha, trigger_kind, mode) VALUES ('test', 'abc123', 'manual', 'full')`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func createTestNode(t *testing.T, s *Store, revID int64) int64 {
	t.Helper()
	id, err := s.UpsertNode(NodeRow{
		NodeKey:             "service:service:orders:orders-service",
		Layer:               "service",
		NodeType:            "service",
		DomainKey:           "orders",
		Name:                "orders-service",
		Status:              "active",
		FirstSeenRevisionID: revID,
		LastSeenRevisionID:  revID,
		Confidence:          1.0,
		Metadata:            "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type fakeAliasRows struct {
	yielded bool
	err     error
}

func (f *fakeAliasRows) Next() bool {
	if !f.yielded {
		f.yielded = true
		return true
	}
	return false
}

func (f *fakeAliasRows) Scan(dest ...any) error {
	*(dest[0].(*int64)) = 1
	*(dest[1].(*int64)) = 42
	*(dest[2].(*string)) = "Orders"
	*(dest[3].(*string)) = "orders"
	*(dest[4].(*string)) = "manual"
	*(dest[5].(*float64)) = 0.9
	return nil
}

func (f *fakeAliasRows) Err() error { return f.err }

func TestScanAliases_ChecksRowsErr(t *testing.T) {
	t.Run("fake_rows_err_after_valid_row", func(t *testing.T) {
		errBoom := errors.New("boom mid-iteration")
		rows := &fakeAliasRows{err: errBoom}
		if got, err := scanAliases(rows); !errors.Is(err, errBoom) {
			t.Fatalf("expected scanAliases to return rows.Err() (%v), got rows=%+v err=%v", errBoom, got, err)
		}
	})

	t.Run("sqlite_mid_iteration_error", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "aliases-err.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })

		revID := createTestRevision(t, s)
		nodeID := createTestNode(t, s, revID)
		if _, err := s.AddAlias(AliasRow{
			NodeID: nodeID, Alias: "Orders", AliasKind: "manual", Confidence: 0.9,
		}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.ListAliasesByNode(nodeID); err != nil || len(got) != 1 {
			t.Fatalf("baseline ListAliasesByNode failed: got=%+v err=%v", got, err)
		}

		// Yield one valid alias row, then fail inside sqlite3_step on the second row.
		if _, err := s.db.Exec(`
			DROP TABLE node_aliases;
			CREATE VIEW node_aliases AS
			SELECT 1 AS alias_id, n.node_id AS node_id, 'Orders' AS alias, 'orders' AS normalized_alias, 'manual' AS alias_kind, 0.9 AS confidence
			FROM graph_nodes n
			UNION ALL
			SELECT 2 AS alias_id, n.node_id AS node_id, 'bad' AS alias, 'bad' AS normalized_alias, 'manual' AS alias_kind, 0.9 AS confidence
			FROM graph_nodes n
			WHERE abs(-9223372036854775808) > 0;
		`); err != nil {
			t.Fatal(err)
		}

		if got, err := s.ListAliasesByNode(nodeID); err == nil {
			t.Fatalf("expected ListAliasesByNode to propagate mid-iteration rows.Err(), got %+v", got)
		}
		if got, err := s.ListAliasesAll(); err == nil {
			t.Fatalf("expected ListAliasesAll to propagate mid-iteration rows.Err(), got %+v", got)
		}
	})
}
