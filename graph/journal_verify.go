package graph

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/store"
)

// JournalVerifyResult is the outcome of VerifyJournal.
type JournalVerifyResult struct {
	// NoJournal is true when the events directory does not exist yet.
	NoJournal bool
	Applied   int
	Skipped   int
	Diff      *store.GraphDiff
}

// VerifyJournal is the shadow validator behind `chronicle journal verify`:
// flush pending events, replay the journal into a temporary database,
// recompute derived trust there (trust is never journaled) and diff it
// against the live database. The command and the e2e test both call it, so
// they cannot drift.
func (g *Graph) VerifyJournal() (*JournalVerifyResult, error) {
	live := g.store
	if _, err := live.FlushJournal(); err != nil {
		return nil, fmt.Errorf("flush before verify: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "chronicle-journal-verify-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	replayed, err := store.Open(filepath.Join(tmpDir, "replay.db"))
	if err != nil {
		return nil, fmt.Errorf("open replay db: %w", err)
	}
	defer replayed.Close()

	res, err := replayed.ReplayJournal(filepath.Join(live.Dir(), "events"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &JournalVerifyResult{NoJournal: true, Diff: &store.GraphDiff{}}, nil
		}
		return nil, fmt.Errorf("replay: %w", err)
	}
	if err := New(replayed, g.reg).RecalculateAllTrust(); err != nil {
		return nil, fmt.Errorf("recalculate trust on replay db: %w", err)
	}
	diff, err := store.DiffGraphStores(live, replayed)
	if err != nil {
		return nil, fmt.Errorf("diff: %w", err)
	}
	return &JournalVerifyResult{Applied: res.Applied, Skipped: res.Skipped, Diff: diff}, nil
}
