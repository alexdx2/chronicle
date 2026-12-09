package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

type fakeBackend struct {
	dir      string
	meta     recordMeta // _meta.json of a recorded directory; zero otherwise
	recorded bool       // dir has by-hash/: it was made by the record backend
	misses   atomic.Int64
}

// ReplayStats says how well a replay of a recorded directory matched the
// recording: HashMisses counts requests the recording had no answer for by
// prompt hash (answered by the per-file or default file instead);
// PromptSHAMismatch is non-empty when the core fact schema of this binary is
// not the one the recording ran with.
type ReplayStats struct {
	HashMisses        int
	PromptSHAMismatch string
}

// ReplayStatsOf returns the replay statistics of b, and false when b is not a
// replay of a recorded directory (a recorder, a live backend, hand-made fixtures).
func ReplayStatsOf(b Backend) (ReplayStats, bool) {
	f, ok := b.(*fakeBackend)
	if !ok || !f.recorded {
		return ReplayStats{}, false
	}
	st := ReplayStats{HashMisses: int(f.misses.Load())}
	if rec := f.meta.PromptSHA; rec != "" {
		if now := PromptSHA(); rec != now {
			st.PromptSHAMismatch = "prompt_sha mismatch: recorded " + rec[:min(12, len(rec))] + ", this binary " + now[:12]
		}
	}
	return st, true
}

// Limitation is the line a run reports when a replay did not match its
// recording; "" when it did.
func (s ReplayStats) Limitation() string {
	var parts []string
	if s.HashMisses > 0 {
		parts = append(parts, fmt.Sprintf("replay_hash_misses: %d request(s) were not in the recording and got the per-file answer", s.HashMisses))
	}
	if s.PromptSHAMismatch != "" {
		parts = append(parts, s.PromptSHAMismatch)
	}
	return strings.Join(parts, "; ")
}

// NewFake returns a backend that answers from fixture files in dir. The first
// line of Request.User must be "File: <path>" (or "Review: <commit>", file Review__<commit>.json); the reply is
// <dir>/<path with "/" replaced by "__">.json, else <dir>/default.json.
//
// A directory made by the record backend (record.go) is replayed exactly: a
// request whose system+user text was recorded gets its recorded answer, usage
// and error; one that was not gets the per-file answer ("<path>__part<N>.json"
// for part N of a long file), else default.json.
func NewFake(dir string) Backend {
	f := &fakeBackend{dir: dir}
	if st, err := os.Stat(filepath.Join(dir, "by-hash")); err == nil && st.IsDir() {
		f.recorded = true
	}
	if b, err := os.ReadFile(filepath.Join(dir, "_meta.json")); err == nil {
		_ = json.Unmarshal(b, &f.meta)
	}
	return f
}

func (*fakeBackend) Name() string { return "fake" }

// Model is "fake", or the model the directory was recorded from.
func (f *fakeBackend) Model() string {
	if f.meta.Model != "" {
		return f.meta.Model
	}
	return "fake"
}

// ContextWindow is the recorded backend's window (0 = none), so a replay cuts
// long files into the same parts the recorded run did.
func (f *fakeBackend) ContextWindow() int { return f.meta.ContextWindow }

func (f *fakeBackend) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if b, err := os.ReadFile(filepath.Join(f.dir, "by-hash", requestHash(req)+".json")); err == nil {
		var rec recorded
		if json.Unmarshal(b, &rec) == nil {
			switch {
			case rec.Truncated:
				return Response{Text: rec.Text, Usage: rec.Usage, Model: "fake"}, fmt.Errorf("fake: recorded %w: %s", ErrTruncated, rec.Error)
			case rec.Error != "":
				return Response{Text: rec.Text, Usage: rec.Usage, Model: "fake"}, errors.New("fake: recorded error: " + rec.Error)
			}
			return Response{Text: rec.Text, Model: "fake", Usage: rec.Usage}, nil
		}
	}
	if f.recorded {
		f.misses.Add(1)
	}
	first, _, _ := strings.Cut(req.User, "\n")
	first = strings.TrimRight(first, "\r")
	path, ok := strings.CutPrefix(first, "File: ")
	if !ok {
		// Narration requests are keyed by the head commit: Review__<commit>.json.
		commit, isReview := strings.CutPrefix(first, "Review: ")
		if !isReview {
			return Response{}, fmt.Errorf("fake: first line of user prompt must be %q or %q, got %q", "File: <path>", "Review: <commit>", first)
		}
		path = "Review__" + commit
	}
	key := strings.ReplaceAll(path, "/", "__")
	if m := partLabelRe.FindStringSubmatch(req.User); m != nil {
		key += "__part" + m[1]
	}
	data, err := os.ReadFile(filepath.Join(f.dir, key+".json"))
	if os.IsNotExist(err) {
		data, err = os.ReadFile(filepath.Join(f.dir, "default.json"))
		if os.IsNotExist(err) {
			return Response{}, fmt.Errorf("fake: no fixture for %s", path)
		}
	}
	if err != nil {
		return Response{}, fmt.Errorf("fake: %w", err)
	}
	text := string(data)
	return Response{
		Text:  text,
		Model: "fake",
		Usage: Usage{InputTokens: (len(req.System) + len(req.User)) / 4, OutputTokens: len(text) / 4},
	}, nil
}
