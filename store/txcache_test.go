package store

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestWithTx_RepeatedStatements(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Exec(`CREATE TABLE tx_probe (k TEXT PRIMARY KEY, v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	err = s.WithTx(func(tx *Store) error {
		for i := 0; i < 50; i++ {
			if _, err := tx.db.Exec(`INSERT INTO tx_probe VALUES (?,?)`, fmt.Sprint(i), i); err != nil {
				return err
			}
			var v int
			if err := tx.db.QueryRow(`SELECT v FROM tx_probe WHERE k=?`, fmt.Sprint(i)).Scan(&v); err != nil || v != i {
				return fmt.Errorf("read back %d: got %d, %v", i, v, err)
			}
		}
		// A constraint error on a prepared statement must not poison the next run.
		if _, err := tx.db.Exec(`INSERT INTO tx_probe VALUES (?,?)`, "1", 1); err == nil {
			return fmt.Errorf("duplicate key was accepted")
		}
		if _, err := tx.db.Exec(`INSERT INTO tx_probe VALUES (?,?)`, "after", 7); err != nil {
			return fmt.Errorf("insert after a failed one: %w", err)
		}
		// A schema change in the middle recompiles, it does not break.
		if _, err := tx.db.Exec(`ALTER TABLE tx_probe ADD COLUMN w TEXT`); err != nil {
			return err
		}
		var v int
		return tx.db.QueryRow(`SELECT v FROM tx_probe WHERE k=?`, "after").Scan(&v)
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.QueryRowScan(`SELECT COUNT(*) FROM tx_probe`, &n); err != nil || n != 51 {
		t.Fatalf("rows after commit = %d, %v; want 51", n, err)
	}
}

// Many different texts: the cache stops growing and everything still runs.
func TestWithTx_StatementCacheIsBounded(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WithTx(func(tx *Store) error {
		for round := 0; round < 2; round++ {
			for i := 0; i < txStmtCacheMax+50; i++ {
				var v int
				if err := tx.db.QueryRow(fmt.Sprintf(`SELECT %d`, i)).Scan(&v); err != nil || v != i {
					return fmt.Errorf("SELECT %d: %d, %v", i, v, err)
				}
			}
		}
		if n := len(tx.db.(*cachedTx).stmts); n != txStmtCacheMax {
			return fmt.Errorf("cache holds %d texts, want %d", n, txStmtCacheMax)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
