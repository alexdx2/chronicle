package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// claudeCode is the Claude Code CLI as a backend: one `claude -p` process per
// request. It is the way to run on a Claude subscription instead of a metered
// API key: the binary answers with whatever it is signed in with, a login on a
// developer machine or CLAUDE_CODE_OAUTH_TOKEN (made once by `claude
// setup-token`) in CI. Chronicle starts the unmodified binary and never reads,
// stores or forwards the credential.
//
// Every request is a single turn with no tools, no MCP servers, no settings
// files and no session on disk, in a private empty working directory of its
// own, so nothing of the machine's own Claude Code setup (CLAUDE.md, hooks,
// plugins) reaches the model and nothing is executed.
type claudeCode struct {
	model string
	bin   string // absolute: every call runs in another directory
}

// EnvClaudeCodeBin overrides the binary the claude-code backend starts
// (default: `claude` on PATH).
const EnvClaudeCodeBin = "CLAUDE_CODE_BIN"

// claudeCodeAuthTimeout bounds the one `claude auth status` call Open makes.
const claudeCodeAuthTimeout = 30 * time.Second

// claudeCodeDropsEnv says whether a variable of the calling shell is kept away
// from the binary. Three kinds are:
//   - what re-bills or re-routes it: in print mode an API key
//     (ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN) is used whenever one is present
//     and would be charged instead of the subscription; ANTHROPIC_BASE_URL,
//     ANTHROPIC_CUSTOM_HEADERS and the CLAUDE_CODE_USE_* provider switches
//     would send the request, and the subscription credential, somewhere
//     else; ANTHROPIC_MODEL and ANTHROPIC_DEFAULT_*_MODEL would change what
//     "haiku" means. `anthropic:` is the backend for a key or a gateway;
//   - what ties it to the Claude Code session chronicle was started from
//     (CLAUDECODE, CLAUDE_CODE_SESSION_ID, CLAUDE_CODE_MESSAGING_SOCKET, ...):
//     a request is a session of its own, the same in an agent's shell, in a
//     terminal and in CI;
//   - every other CLAUDE_CODE_* knob of that shell.
//
// The credential (CLAUDE_CODE_OAUTH_*) and the client certificate
// (CLAUDE_CODE_CLIENT_*) stay, and so does everything that is not Claude's:
// HOME for a local login, proxy and CA settings. Names are compared without
// case: Windows does not tell `anthropic_api_key` from ANTHROPIC_API_KEY.
func claudeCodeDropsEnv(name string) bool {
	name = strings.ToUpper(name)
	switch {
	case strings.HasPrefix(name, "ANTHROPIC_"), name == "CLAUDECODE", strings.HasPrefix(name, "CLAUDE_AGENT_SDK_"), name == "DISABLE_AUTOUPDATER":
		return true
	case strings.HasPrefix(name, "CLAUDE_CODE_OAUTH_"), strings.HasPrefix(name, "CLAUDE_CODE_CLIENT_"):
		return false
	}
	return strings.HasPrefix(name, "CLAUDE_CODE_")
}

// claudeCodeTokenEnv holds the subscription credential in CI. The backend
// never reads it for use; it is looked up only to keep it out of error text.
const claudeCodeTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// NewClaudeCode returns the Claude Code CLI backend for model (an alias such
// as "haiku" or a full model id). It fails when the binary is not installed and
// returns ErrNoKey when the binary is installed but signed in to nothing, so a
// pipeline without the credential is skipped like one without an API key.
func NewClaudeCode(model string, env func(string) string) (Backend, error) {
	name := "claude"
	if env != nil {
		if v := strings.TrimSpace(env(EnvClaudeCodeBin)); v != "" {
			name = v
		}
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("llm: claude-code: %q is not installed (install Claude Code, or point %s at the binary): %w", name, EnvClaudeCodeBin, err)
	}
	// A relative path would stop resolving once a call runs in its own directory.
	if bin, err = filepath.Abs(bin); err != nil {
		return nil, fmt.Errorf("llm: claude-code: %w", err)
	}
	c := &claudeCode{model: model, bin: bin}
	if signedIn, known := c.signedIn(); known && !signedIn {
		return nil, fmt.Errorf("%w: claude-code: the claude binary is not signed in (set CLAUDE_CODE_OAUTH_TOKEN from `claude setup-token`, or sign in with `claude`)", ErrNoKey)
	}
	return c, nil
}

func (c *claudeCode) Name() string  { return "claude-code" }
func (c *claudeCode) Model() string { return c.model }

// Unmetered: a subscription is not billed per call, so a run has no cost to
// report, whatever the price table says of the model's name.
func (c *claudeCode) Unmetered() bool { return true }

// signedIn asks the binary whether it has a credential. known is false when
// the answer cannot be read (an older binary without `auth status`): the first
// request then says what is wrong.
func (c *claudeCode) signedIn() (signedIn, known bool) {
	// Not in the caller's directory: that is the repository being read, and
	// its own .claude settings are none of this call's business.
	dir, err := os.MkdirTemp("", "chronicle-claude-code-")
	if err != nil {
		return false, false
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), claudeCodeAuthTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, "auth", "status")
	cmd.Dir = dir
	cmd.Env = claudeCodeEnv(os.Environ(), 0)
	cmd.WaitDelay = 5 * time.Second
	out, _ := cmd.Output() // exits 1 when signed out, and still prints the JSON
	var st struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &st) != nil || st.LoggedIn == nil {
		return false, false
	}
	return *st.LoggedIn, true
}

// claudeCodeEnv is the child's environment: base without what
// claudeCodeDropsEnv names, with the output cap (0 = the binary's own) and
// without update checks and telemetry.
func claudeCodeEnv(base []string, maxTokens int) []string {
	out := make([]string, 0, len(base)+3)
	for _, kv := range base {
		if name, _, _ := strings.Cut(kv, "="); !claudeCodeDropsEnv(name) {
			out = append(out, kv)
		}
	}
	if maxTokens > 0 {
		out = append(out, "CLAUDE_CODE_MAX_OUTPUT_TOKENS="+strconv.Itoa(maxTokens))
	}
	return append(out, "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
}

// claudeCodeResult is the part of `claude -p --output-format json` this
// backend reads.
type claudeCodeResult struct {
	Type           string `json:"type"`
	IsError        bool   `json:"is_error"`
	Result         string `json:"result"`
	StopReason     string `json:"stop_reason"`
	APIError       string `json:"api_error"`
	APIErrorStatus *int   `json:"api_error_status"`
	Usage          struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

func (c *claudeCode) Complete(ctx context.Context, req Request) (Response, error) {
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	// A directory of its own per request: requests run in parallel, and one
	// must not find another's files in its working directory.
	dir, err := os.MkdirTemp("", "chronicle-claude-code-")
	if err != nil {
		return Response{}, fmt.Errorf("llm: claude-code: %w", err)
	}
	defer os.RemoveAll(dir)
	system := req.System
	if strings.TrimSpace(system) == "" {
		// An empty prompt would bring back the binary's own agent prompt.
		system = "Answer the request."
	}
	// The system prompt goes through a file: a command-line argument is capped
	// by the kernel (128 KiB on Linux), an extraction guide with packs is not.
	const systemFile = "system.txt"
	if err := os.WriteFile(filepath.Join(dir, systemFile), []byte(system), 0o600); err != nil {
		return Response{}, fmt.Errorf("llm: claude-code: %w", err)
	}

	cmd := exec.CommandContext(ctx, c.bin,
		"-p",
		"--model", c.model,
		"--output-format", "json",
		"--system-prompt-file", systemFile,
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--disable-slash-commands",
		"--no-session-persistence",
	)
	cmd.Dir = dir
	cmd.Env = claudeCodeEnv(os.Environ(), maxTokens)
	cmd.Stdin = strings.NewReader(req.User)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Response{}, fmt.Errorf("llm: claude-code: %w", ctxErr)
	}

	// A failed run still prints its result object, with the reason in it.
	var res claudeCodeResult
	if jerr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &res); jerr != nil || res.Type != "result" {
		detail := claudeCodeDetail(stderr.String())
		if detail == "" {
			detail = claudeCodeDetail(stdout.String())
		}
		if runErr == nil {
			runErr = errors.New("no result object in the output")
		}
		return Response{}, fmt.Errorf("llm: claude-code: %w: %s", runErr, detail)
	}
	resp := Response{
		Text: res.Result,
		Usage: Usage{
			InputTokens:      res.Usage.InputTokens,
			OutputTokens:     res.Usage.OutputTokens,
			CacheReadTokens:  res.Usage.CacheReadInputTokens,
			CacheWriteTokens: res.Usage.CacheCreationInputTokens,
		},
		Model: c.servedModel(res.ModelUsage),
	}
	if res.APIError == "max_output_tokens" || res.StopReason == "max_tokens" {
		return Response{Usage: resp.Usage, Model: resp.Model}, fmt.Errorf("llm: claude-code: %w (max_output_tokens)", ErrTruncated)
	}
	if res.StopReason == "refusal" {
		return Response{Usage: resp.Usage, Model: resp.Model}, errors.New("llm: claude-code refused the request")
	}
	if res.IsError || runErr != nil {
		status := ""
		if res.APIErrorStatus != nil {
			status = fmt.Sprintf(" (HTTP %d)", *res.APIErrorStatus)
		}
		return Response{Usage: resp.Usage, Model: resp.Model}, fmt.Errorf("llm: claude-code%s: %s", status, claudeCodeDetail(res.Result))
	}
	return resp, nil
}

// servedModel is the model id the binary reports for the call (the alias
// "haiku" resolves to a full id there), or the requested name when it reports
// none or more than one.
func (c *claudeCode) servedModel(usage map[string]json.RawMessage) string {
	if len(usage) != 1 {
		return c.model
	}
	ids := make([]string, 0, 1)
	for id := range usage {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids[0]
}

// claudeCodeDetail is what an error says of the binary's own words: the last
// non-empty line, cut to a readable length. Errors end up in logs and in CI
// artifacts, so the subscription credential is cut out of the line should the
// binary ever print it.
func claudeCodeDetail(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if token := strings.TrimSpace(os.Getenv(claudeCodeTokenEnv)); len(token) >= 8 {
		line = strings.ReplaceAll(line, token, "[redacted]")
	}
	if len(line) > 400 {
		line = line[:400]
	}
	return line
}
