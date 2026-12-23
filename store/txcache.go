package store

import (
	"database/sql"
	"sync"
)

// txStmtCacheMax bounds how many statements one transaction keeps prepared.
// Queries built with a variable number of placeholders would otherwise fill
// the cache with statements that are never used again.
const txStmtCacheMax = 256

// cachedTx is a transaction that keeps the statements it runs more than once
// prepared. The SQLite driver compiles the text of every Exec and QueryRow
// anew, and for the short statements a scan or a snapshot load repeats
// thousands of times, compiling costs more than running them.
//
// Only Exec and QueryRow go through the cache. Query does not: its rows stay
// open while the caller reads them, and a caller may run the same text again
// before closing them, which one prepared statement cannot serve.
//
// A statement is prepared on its second use, so a one-off costs nothing extra.
// database/sql closes the prepared statements when the transaction ends.
type cachedTx struct {
	tx *sql.Tx

	mu    sync.Mutex
	stmts map[string]*sql.Stmt // nil value: seen once, not prepared yet
}

func newCachedTx(tx *sql.Tx) *cachedTx {
	return &cachedTx{tx: tx, stmts: map[string]*sql.Stmt{}}
}

// stmt returns the prepared statement for query, or nil when the query must
// run directly.
func (c *cachedTx) stmt(query string) *sql.Stmt {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, seen := c.stmts[query]
	if st != nil {
		return st
	}
	if !seen {
		if len(c.stmts) < txStmtCacheMax {
			c.stmts[query] = nil
		}
		return nil
	}
	st, err := c.tx.Prepare(query)
	if err != nil {
		return nil // run it directly: the caller gets the error it always got
	}
	c.stmts[query] = st
	return st
}

func (c *cachedTx) Exec(query string, args ...any) (sql.Result, error) {
	if st := c.stmt(query); st != nil {
		return st.Exec(args...)
	}
	return c.tx.Exec(query, args...)
}

func (c *cachedTx) QueryRow(query string, args ...any) *sql.Row {
	if st := c.stmt(query); st != nil {
		return st.QueryRow(args...)
	}
	return c.tx.QueryRow(query, args...)
}

func (c *cachedTx) Query(query string, args ...any) (*sql.Rows, error) {
	return c.tx.Query(query, args...)
}

// queryDrained is Query for a caller that reads every row before it runs
// anything else on the store. Such a query can use a prepared statement.
func (s *Store) queryDrained(query string, args ...any) (*sql.Rows, error) {
	if c, ok := s.db.(*cachedTx); ok {
		if st := c.stmt(query); st != nil {
			return st.Query(args...)
		}
	}
	return s.db.Query(query, args...)
}
