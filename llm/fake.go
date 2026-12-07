package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type fakeBackend struct {
	dir  string
	meta recordMeta // _meta.json of a recorded directory; zero otherwise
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
	f := fakeBackend{dir: dir}
	if b, err := os.ReadFile(filepath.Join(dir, "_meta.json")); err == nil {
		_ = json.Unmarshal(b, &f.meta)
	}
	return f
}

func (fakeBackend) Name() string { return "fake" }

// Model is "fake", or the model the directory was recorded from.
func (f fakeBackend) Model() string {
	if f.meta.Model != "" {
		return f.meta.Model
	}
	return "fake"
}

// ContextWindow is the recorded backend's window (0 = none), so a replay cuts
// long files into the same parts the recorded run did.
func (f fakeBackend) ContextWindow() int { return f.meta.ContextWindow }

func (f fakeBackend) Complete(ctx context.Context, req Request) (Response, error) {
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
