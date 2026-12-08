package scan

import (
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// sourceStore reads and lexes each source file of one config pass once and
// shares the result between the code index, the route model and the
// declarative-client pass. The cache is bounded by an estimate of the memory
// the lexical model of the files holds (the budget); a file that falls out is
// lexed again by whoever asks next, which only happens for repositories larger
// than the budget. A file the lexicon's source_limits refuse (oversize,
// bundled) is never lexed; the refusal is a row of the ledger (ConfigHosts.Skipped).
type sourceStore struct {
	root   string
	t      *graph.ConfigHosts
	lx     *lexicon.Lexicon
	cache  map[string]*sourceEntry
	order  []string
	bytes  int
	budget int
	// virtual: the extension a file admitted by its content stands for (spec W9 R7), by path
	virtual map[string]string
}

type sourceEntry struct {
	f    *lexis.File
	raw  []byte
	cost int
}

// lexedCostFactor estimates the bytes of lexical model per source byte.
const lexedCostFactor = 14

// sourceCacheBudget is the estimated memory the cache may hold.
const sourceCacheBudget = 768 << 20

func newSourceStore(root string, t *graph.ConfigHosts) *sourceStore {
	return &sourceStore{root: root, t: t, lx: lexicon.Default(), cache: map[string]*sourceEntry{}, budget: sourceCacheBudget}
}

// read returns the source of p, or false when it is missing or refused.
func (s *sourceStore) read(p string) ([]byte, bool) {
	if e, ok := s.cache[p]; ok {
		return e.raw, true
	}
	fp := filepath.Join(s.root, filepath.FromSlash(path.Clean(p)))
	fi, err := os.Lstat(fp)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	if max := int64(s.lx.SourceLimits.MaxBytes); max > 0 && fi.Size() > max {
		s.t.NoteSkip(p, graph.CodeSkipOversize, fmt.Sprintf("%d bytes, over the %d byte limit", fi.Size(), max))
		return nil, false
	}
	raw, err := os.ReadFile(fp)
	if err != nil {
		return nil, false
	}
	if code, detail := s.lx.SourceSkip(raw); code != "" {
		s.t.NoteSkip(p, skipCode(code), detail)
		return nil, false
	}
	return raw, true
}

func skipCode(c string) string {
	if c == lexicon.SkipMinified {
		return graph.CodeSkipMinified
	}
	return graph.CodeSkipOversize
}

// lex returns the lexical model of p and its source; the model is shared, callers must not change it.
func (s *sourceStore) lex(p string) (*lexis.File, []byte, bool) {
	if e, ok := s.cache[p]; ok {
		return e.f, e.raw, e.f != nil
	}
	raw, ok := s.read(p)
	if !ok {
		return nil, nil, false
	}
	f := lexis.Scan(p+s.virtual[p], raw, s.lx)
	e := &sourceEntry{f: f, raw: raw, cost: len(raw) * lexedCostFactor}
	if !f.Known() {
		e.f = nil
		e.cost = len(raw)
	}
	s.cache[p] = e
	s.order = append(s.order, p)
	s.bytes += e.cost
	for s.bytes > s.budget && len(s.order) > 1 {
		old := s.order[0]
		s.order = s.order[1:]
		if oe, ok := s.cache[old]; ok {
			s.bytes -= oe.cost
			delete(s.cache, old)
		}
	}
	return e.f, e.raw, e.f != nil
}
