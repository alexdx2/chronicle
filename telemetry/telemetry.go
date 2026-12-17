// Package telemetry records unified local usage, accuracy, and usefulness
// signals for Chronicle MCP servers, agent hooks, and CLI feedback, and
// analyzes local LLM session transcripts.
package telemetry

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// SchemaVersion is written into every JSONL event for forward compatibility.
	SchemaVersion = 1

	KindMCPCall  = "mcp_call"
	KindHookFire = "hook_fire"
	KindFeedback = "feedback"
)

// ValidVerdicts enumerates allowed explicit and CLI feedback verdicts.
var ValidVerdicts = map[string]bool{
	"accurate":   true,
	"inaccurate": true,
	"incomplete": true,
	"stale":      true,
	"useful":     true,
	"not_useful": true,
}

// Event is one record appended to ~/.chronicle/telemetry/events.jsonl.
type Event struct {
	SchemaVersion int       `json:"v"`
	TS            time.Time `json:"ts"`
	Kind          string    `json:"kind"`
	EventID       string    `json:"event_id"`

	SessionID string   `json:"session_id,omitempty"`
	Client    string   `json:"client,omitempty"`
	Server    string   `json:"server,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	CWD       string   `json:"cwd,omitempty"`
	Repos     []string `json:"repos,omitempty"`

	Tool         string `json:"tool,omitempty"`
	Query        string `json:"query,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
	IsError      bool   `json:"is_error,omitempty"`
	ErrorSummary string `json:"error_summary,omitempty"`

	ResultCount   *int   `json:"result_count,omitempty"`
	EmptyResult   bool   `json:"empty_result,omitempty"`
	Freshness     string `json:"freshness,omitempty"`
	Answerable    *bool  `json:"answerable,omitempty"`
	Incomplete    *bool  `json:"incomplete,omitempty"`
	InferredRetry bool   `json:"inferred_retry,omitempty"`

	HookNudged    bool `json:"hook_nudged,omitempty"`
	HookRateLimit bool `json:"hook_rate_limited,omitempty"`

	TargetEventID string `json:"target_event_id,omitempty"`
	TargetTool    string `json:"target_tool,omitempty"`
	Verdict       string `json:"verdict,omitempty"`
	Note          string `json:"note,omitempty"`
	NodeKey       string `json:"node_key,omitempty"`
}

// ProcessMeta holds server-wide metadata stamped onto telemetry events that
// omit those fields.
type ProcessMeta struct {
	SessionID string
	Server    string
	Mode      string
	CWD       string
	Repos     []string
}

var (
	metaMu      sync.RWMutex
	processMeta = ProcessMeta{SessionID: newEventID()}

	defaultMu      sync.Mutex
	overrideRec    *Recorder
	cachedRecPath  string
	cachedRecorder *Recorder
)

// SetProcessMeta configures defaults applied to recorded events. Calling it
// with an empty SessionID preserves the generated per-process session ID.
func SetProcessMeta(meta ProcessMeta) {
	metaMu.Lock()
	defer metaMu.Unlock()
	if meta.SessionID == "" {
		meta.SessionID = processMeta.SessionID
		if meta.SessionID == "" {
			meta.SessionID = newEventID()
		}
	}
	if len(meta.Repos) > 0 {
		repos := make([]string, len(meta.Repos))
		copy(repos, meta.Repos)
		meta.Repos = repos
	}
	processMeta = meta
}

// GetProcessMeta returns a snapshot of the current process metadata.
func GetProcessMeta() ProcessMeta {
	metaMu.RLock()
	defer metaMu.RUnlock()
	m := processMeta
	if len(m.Repos) > 0 {
		repos := make([]string, len(m.Repos))
		copy(repos, m.Repos)
		m.Repos = repos
	}
	return m
}

// DefaultPath returns the JSONL telemetry file path ($CHRONICLE_TELEMETRY_PATH
// or ~/.chronicle/telemetry/events.jsonl).
func DefaultPath() string {
	if p := strings.TrimSpace(os.Getenv("CHRONICLE_TELEMETRY_PATH")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".chronicle", "telemetry", "events.jsonl")
}

// Disabled reports whether automatic telemetry recording is suppressed.
// Tests never write to the user's real telemetry file unless
// CHRONICLE_TELEMETRY_PATH is set explicitly.
func Disabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CHRONICLE_TELEMETRY_DISABLE")))
	if v == "1" || v == "true" || v == "yes" {
		return true
	}
	if testing.Testing() && strings.TrimSpace(os.Getenv("CHRONICLE_TELEMETRY_PATH")) == "" {
		return true
	}
	return false
}

// Default returns the active default Recorder, or nil when disabled or
// unresolvable.
func Default() *Recorder {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if overrideRec != nil {
		return overrideRec
	}
	if Disabled() {
		return nil
	}
	p := DefaultPath()
	if p == "" {
		return nil
	}
	if cachedRecorder == nil || cachedRecPath != p {
		cachedRecorder = NewRecorder(p)
		cachedRecPath = p
	}
	return cachedRecorder
}

// SetDefault overrides the default Recorder for tests and returns a restore
// function.
func SetDefault(r *Recorder) func() {
	defaultMu.Lock()
	prev := overrideRec
	overrideRec = r
	defaultMu.Unlock()
	return func() {
		defaultMu.Lock()
		overrideRec = prev
		defaultMu.Unlock()
	}
}

type recentCall struct {
	seq   int
	tool  string
	isErr bool
	empty bool
}

// Recorder appends structured JSONL telemetry events safely across goroutines
// and concurrent local processes.
type Recorder struct {
	path   string
	mu     sync.Mutex
	seq    int
	recent []recentCall
}

// NewRecorder creates a Recorder writing to path. An empty path yields a no-op
// recorder.
func NewRecorder(path string) *Recorder {
	return &Recorder{path: strings.TrimSpace(path)}
}

// Path returns the destination JSONL path.
func (r *Recorder) Path() string {
	if r == nil {
		return ""
	}
	return r.path
}

// Record sanitizes, enriches, and appends ev to the recorder's JSONL file.
// It is best-effort: I/O failures never propagate, so telemetry cannot break
// MCP calls or CLI commands.
func (r *Recorder) Record(ev Event) string {
	if r == nil || r.path == "" {
		return ""
	}
	meta := GetProcessMeta()
	if ev.SchemaVersion == 0 {
		ev.SchemaVersion = SchemaVersion
	}
	if ev.TS.IsZero() {
		ev.TS = time.Now().UTC()
	} else {
		ev.TS = ev.TS.UTC()
	}
	if ev.EventID == "" {
		ev.EventID = newEventID()
	}
	if ev.SessionID == "" {
		ev.SessionID = meta.SessionID
	}
	if ev.Server == "" {
		ev.Server = meta.Server
	}
	if ev.Mode == "" {
		ev.Mode = meta.Mode
	}
	if ev.CWD == "" {
		ev.CWD = meta.CWD
	}
	if len(ev.Repos) == 0 && len(meta.Repos) > 0 {
		ev.Repos = append([]string(nil), meta.Repos...)
	}

	ev.Query = truncateRunes(redactSecrets(ev.Query), 256)
	ev.ErrorSummary = truncateRunes(redactSecrets(ev.ErrorSummary), 200)
	ev.Note = truncateRunes(redactSecrets(ev.Note), 500)

	r.mu.Lock()
	defer r.mu.Unlock()

	if ev.Kind == KindMCPCall && ev.Tool != "" {
		curSeq := r.seq
		r.seq++
		for _, prev := range r.recent {
			if prev.tool == ev.Tool && curSeq-prev.seq <= 3 && (prev.isErr || prev.empty) {
				ev.InferredRetry = true
				break
			}
		}
		r.recent = append(r.recent, recentCall{
			seq:   curSeq,
			tool:  ev.Tool,
			isErr: ev.IsError,
			empty: ev.EmptyResult,
		})
		if len(r.recent) > 10 {
			r.recent = r.recent[len(r.recent)-10:]
		}
	}

	data, err := json.Marshal(ev)
	if err != nil {
		return ev.EventID
	}
	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return ev.EventID
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return ev.EventID
	}
	defer f.Close()

	_ = lockFile(f)
	_, _ = f.Write(data)
	unlockFile(f)
	return ev.EventID
}

func newEventID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(time.Now().Format("150405.000")))
	}
	return hex.EncodeToString(b)
}

var (
	authHeaderRE = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*[A-Za-z0-9_-]+\s+)[^\s"',;}\]]{4,}`)
	bearerRE     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	tokenPrefRE  = regexp.MustCompile(`\b(?:sk_(?:live|test)_[A-Za-z0-9]{10,}|glpat-[A-Za-z0-9_-]{10,}|gh[pousr]_[A-Za-z0-9]{10,}|xox[baprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{16,})\b`)
	kvSecretRE   = regexp.MustCompile(`(?i)([A-Za-z0-9_-]*(?:token|secret|password|passwd|api[_-]?key|auth[_-]?key)[A-Za-z0-9_-]*["']?\s*[:=]\s*["']?)([^\s"',;}\]]{4,})(["']?)`)
)

func redactSecrets(s string) string {
	if s == "" {
		return ""
	}
	s = authHeaderRE.ReplaceAllString(s, "${1}[REDACTED]")
	s = bearerRE.ReplaceAllString(s, "${1} [REDACTED]")
	s = tokenPrefRE.ReplaceAllString(s, "[REDACTED]")
	s = kvSecretRE.ReplaceAllString(s, "${1}[REDACTED]${3}")
	return s
}

// forEachLine reads lines up to maxBytes from r and invokes fn on each
// non-empty line, silently skipping oversized lines instead of aborting the
// rest of the stream.
func forEachLine(r io.Reader, maxBytes int, fn func([]byte)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(frag) > 0 || isPrefix {
			var line []byte
			oversized := false
			line = append(line, frag...)
			if len(line) > maxBytes {
				oversized = true
			}
			for isPrefix {
				frag, isPrefix, err = br.ReadLine()
				if !oversized {
					if len(line)+len(frag) > maxBytes {
						oversized = true
						line = nil
					} else {
						line = append(line, frag...)
					}
				}
				if err != nil {
					break
				}
			}
			if !oversized {
				line = bytes.TrimSpace(line)
				if len(line) > 0 {
					fn(line)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}
