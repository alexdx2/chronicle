package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/alexdx2/chronicle-core/graph/prompts"
)

// The record backend ("record:<dir>:<inner spec>") wraps any backend and saves
// each request and answer under dir, in the format the fake backend reads:
//
//	<dir>/<path with "/" -> "__">.json        the answer text of "File: <path>" (the last good one)
//	<dir>/<path>__part<N>.json                the same, for part N of a long file
//	<dir>/Review__<commit>.json               "Review: <commit>" requests
//	<dir>/by-hash/<sha256>.json               every request, keyed by system+user text: the exact
//	                                          answer, usage, model, or the error it ended in
//	<dir>/_meta.json                          the inner backend's name, model and window
//
// Replay (fake:<dir>) looks a request up by hash first, so a run that sends the
// very same prompts gets the very same answers, retries and failures included;
// a prompt that changed falls back to the per-file answer. A request with no key
// (the profile request) whose prompt changed gets the recording's keyless answers
// in the order they were recorded.

// recorded is one by-hash file.
type recorded struct {
	Text  string `json:"text,omitempty"`
	Model string `json:"model,omitempty"`
	Usage Usage  `json:"usage"`
	// Error is the failure the call ended in; Truncated says it was ErrTruncated.
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Key is the per-file key of the request, for people reading the directory.
	Key string `json:"key,omitempty"`
	// Seq is the number of the call within its recorder (1, 2, ...): the order of two answers written in the
	// same instant.
	Seq int64 `json:"seq,omitempty"`
}

// recordMeta is _meta.json.
type recordMeta struct {
	Name          string `json:"name"`
	Model         string `json:"model"`
	ContextWindow int    `json:"context_window,omitempty"`
	// PromptSHA is the sha256 (hex) of the core fact schema the recording ran
	// with. A replay under another schema says so (see ReplayStats).
	PromptSHA string `json:"prompt_sha,omitempty"`
}

// PromptSHA is the sha256 (hex) of the core fact schema of this binary.
func PromptSHA() string {
	sum := sha256.Sum256([]byte(prompts.FactSchema))
	return hex.EncodeToString(sum[:])
}

type recordBackend struct {
	dir   string
	inner Backend
	seq   atomic.Int64
}

// NewRecorder wraps inner so that every call is saved under dir.
func NewRecorder(dir string, inner Backend) (Backend, error) {
	if err := os.MkdirAll(filepath.Join(dir, "by-hash"), 0o755); err != nil {
		return nil, fmt.Errorf("record: %w", err)
	}
	m := recordMeta{Name: inner.Name(), Model: inner.Model(), PromptSHA: PromptSHA()}
	if wb, ok := inner.(WindowedBackend); ok {
		m.ContextWindow = wb.ContextWindow()
	}
	b, _ := json.Marshal(m)
	if err := writeFileAtomic(filepath.Join(dir, "_meta.json"), b); err != nil {
		return nil, fmt.Errorf("record: %w", err)
	}
	return &recordBackend{dir: dir, inner: inner}, nil
}

func (r *recordBackend) Name() string  { return r.inner.Name() }
func (r *recordBackend) Model() string { return r.inner.Model() }

// ContextWindow is the inner backend's, or 0.
func (r *recordBackend) ContextWindow() int {
	if wb, ok := r.inner.(WindowedBackend); ok {
		return wb.ContextWindow()
	}
	return 0
}

func (r *recordBackend) Complete(ctx context.Context, req Request) (Response, error) {
	resp, err := r.inner.Complete(ctx, req)
	if ctx.Err() != nil {
		return resp, err // a cancelled call says nothing about the model
	}
	rec := recorded{Text: resp.Text, Model: resp.Model, Usage: resp.Usage, Key: fixtureKey(req), Seq: r.seq.Add(1)}
	if err != nil {
		rec.Error = err.Error()
		rec.Truncated = errors.Is(err, ErrTruncated)
		rec.Text = resp.Text
	}
	if b, merr := json.Marshal(rec); merr == nil {
		if werr := writeFileAtomic(filepath.Join(r.dir, "by-hash", requestHash(req)+".json"), b); werr != nil {
			return resp, fmt.Errorf("record: %w", werr)
		}
	}
	if err == nil && rec.Key != "" {
		if werr := writeFileAtomic(filepath.Join(r.dir, rec.Key+".json"), []byte(resp.Text)); werr != nil {
			return resp, fmt.Errorf("record: %w", werr)
		}
	}
	return resp, err
}

// requestHash identifies a request by its prompt text.
func requestHash(req Request) string {
	h := sha256.New()
	h.Write([]byte(req.System))
	h.Write([]byte{0})
	h.Write([]byte(req.User))
	if req.Text {
		h.Write([]byte{0, 1})
	}
	return hex.EncodeToString(h.Sum(nil))
}

var partLabelRe = regexp.MustCompile(`\(part (\d+) of \d+ of a long file`)

// fixtureKey is the file name (without ".json") the fake backend's per-file
// fixture of the request has: "" for a request it does not key by file.
func fixtureKey(req Request) string {
	first, _, _ := strings.Cut(req.User, "\n")
	first = strings.TrimRight(first, "\r")
	if path, ok := strings.CutPrefix(first, "File: "); ok {
		key := strings.ReplaceAll(path, "/", "__")
		if m := partLabelRe.FindStringSubmatch(req.User); m != nil {
			key += "__part" + m[1]
		}
		return key
	}
	if commit, ok := strings.CutPrefix(first, "Review: "); ok {
		return "Review__" + commit
	}
	return ""
}

func writeFileAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
