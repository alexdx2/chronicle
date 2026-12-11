package llm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeClaudeScript stands in for the Claude Code binary. It writes what it was
// given (arguments one per line, the variables the backend is about, working
// directory and its contents, stdin, the system prompt file) into
// $FAKE_CLAUDE_DIR and answers with the files the test put there. Only the
// variables under test are written: the developer's environment is not the
// test's to copy to disk.
const fakeClaudeScript = `#!/bin/sh
d="$FAKE_CLAUDE_DIR"
if [ "$1" = "auth" ]; then
  pwd > "$d/auth.cwd"
  ls -A > "$d/auth.ls"
  env | grep -E '^(ANTHROPIC_|CLAUDE|DISABLE_AUTOUPDATER=)' > "$d/auth.env"
  [ -f "$d/auth.json" ] && cat "$d/auth.json"
  [ -f "$d/auth.exit" ] && exit "$(cat "$d/auth.exit")"
  exit 0
fi
printf '%s\n' "$@" > "$d/args"
env | grep -E '^(ANTHROPIC_|CLAUDE|DISABLE_AUTOUPDATER=)' > "$d/env"
pwd > "$d/cwd"
prev=""
for a in "$@"; do
  if [ "$prev" = "--system-prompt-file" ]; then cat "$a" > "$d/system"; ls -A | grep -v -x -F "$a" > "$d/ls"; fi
  prev="$a"
done
cat > "$d/stdin"
[ -f "$d/sleep" ] && exec sleep "$(cat "$d/sleep")"
[ -f "$d/stderr" ] && cat "$d/stderr" >&2
[ -f "$d/response" ] && cat "$d/response"
[ -f "$d/exit" ] && exit "$(cat "$d/exit")"
exit 0
`

const fakeClaudeOK = `{"type":"result","subtype":"success","is_error":false,"result":"[{\"kind\":\"ping\"}]","stop_reason":"end_turn","api_error_status":null,` +
	`"usage":{"input_tokens":12,"output_tokens":34,"cache_read_input_tokens":56,"cache_creation_input_tokens":78},` +
	`"modelUsage":{"claude-haiku-5-5":{"inputTokens":12}},"total_cost_usd":0.5}`

// fakeClaude installs the script and returns its control directory and an env
// lookup that points the backend at it.
func fakeClaude(t *testing.T) (dir string, env func(string) string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake binary is a shell script")
	}
	dir = t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CLAUDE_DIR", dir)
	put(t, dir, "auth.json", `{"loggedIn": true, "authMethod": "oauth_token"}`)
	return dir, func(k string) string {
		if k == EnvClaudeCodeBin {
			return bin
		}
		return ""
	}
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func got(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("the binary did not record %s: %v", name, err)
	}
	return string(b)
}

func TestClaudeCode_OpenNeedsTheBinary(t *testing.T) {
	missing := func(k string) string {
		if k == EnvClaudeCodeBin {
			return filepath.Join(t.TempDir(), "no-such-claude")
		}
		return ""
	}
	_, err := Open("claude-code:haiku", missing)
	if err == nil || errors.Is(err, ErrNoKey) || errors.Is(err, ErrBadSpec) {
		t.Fatalf("a missing binary is its own error, not a skipped run: %v", err)
	}
	if !strings.Contains(err.Error(), EnvClaudeCodeBin) {
		t.Fatalf("the error must say how to point at the binary: %v", err)
	}
	if _, err := Open("claude-code:", missing); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("no model: %v", err)
	}
}

// A binary that is signed in to nothing is "no key": the pipeline is skipped
// (exit 3) instead of failing every file.
func TestClaudeCode_OpenSignedOutIsNoKey(t *testing.T) {
	dir, env := fakeClaude(t)
	put(t, dir, "auth.json", `{"loggedIn": false, "authMethod": "none"}`)
	put(t, dir, "auth.exit", "1")
	if _, err := Open("claude-code:haiku", env); !errors.Is(err, ErrNoKey) {
		t.Fatalf("signed out: want ErrNoKey, got %v", err)
	} else if !strings.Contains(err.Error(), "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("the error must name the CI variable: %v", err)
	}
	// A binary whose answer cannot be read is not refused here: the first
	// request says what is wrong.
	put(t, dir, "auth.json", "unknown command: auth")
	if b, err := Open("claude-code:haiku", env); err != nil || b.Name() != "claude-code" || b.Model() != "haiku" {
		t.Fatalf("unreadable auth status must not block: %v %v", b, err)
	}
}

func TestClaudeCode_CompleteIsOneIsolatedTurn(t *testing.T) {
	dir, env := fakeClaude(t)
	put(t, dir, "response", fakeClaudeOK)
	// Nothing in the caller's environment may re-bill or re-route the binary
	// (a key, another endpoint or provider, another meaning of "haiku") or tie
	// it to the Claude Code session chronicle was started from.
	for _, name := range rerouting {
		t.Setenv(name, "must-not-reach-the-binary")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/the/users/own/config")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "the-subscription-token")
	t.Setenv("CLAUDE_CODE_MAX_OUTPUT_TOKENS", "7")

	b, err := Open("claude-code:haiku", env)
	if err != nil {
		t.Fatal(err)
	}
	system := strings.Repeat("guide line\n", 20000) // 220 KB: over the 128 KiB argument cap
	resp, err := b.Complete(context.Background(), Request{System: system, User: "FILE: a.go\npackage a\n", MaxTokens: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `[{"kind":"ping"}]` {
		t.Fatalf("text = %q", resp.Text)
	}
	if resp.Model != "claude-haiku-5-5" {
		t.Fatalf("the served model id is reported: %q", resp.Model)
	}
	want := Usage{InputTokens: 12, OutputTokens: 34, CacheReadTokens: 56, CacheWriteTokens: 78}
	if resp.Usage != want {
		t.Fatalf("usage = %+v, want %+v (a subscription call reports no cost)", resp.Usage, want)
	}

	args := strings.Split(strings.TrimSuffix(got(t, dir, "args"), "\n"), "\n")
	pair := func(flag string) (string, bool) {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1], true
			}
		}
		return "", false
	}
	has := func(flag string) bool {
		for _, a := range args {
			if a == flag {
				return true
			}
		}
		return false
	}
	if args[0] != "-p" {
		t.Fatalf("print mode first: %q", args)
	}
	for flag, wantVal := range map[string]string{"--model": "haiku", "--output-format": "json", "--tools": "", "--setting-sources": ""} {
		if v, ok := pair(flag); !ok || v != wantVal {
			t.Errorf("%s = %q (present %v), want %q", flag, v, ok, wantVal)
		}
	}
	for _, flag := range []string{"--strict-mcp-config", "--disable-slash-commands", "--no-session-persistence"} {
		if !has(flag) {
			t.Errorf("missing %s: %q", flag, args)
		}
	}
	if has("--bare") {
		t.Error("--bare ignores the subscription credential and must not be passed")
	}
	if has("--system-prompt") {
		t.Error("the system prompt must travel in a file, not in an argument")
	}
	if got(t, dir, "system") != system {
		t.Error("the system prompt file does not carry the whole prompt")
	}
	if got(t, dir, "stdin") != "FILE: a.go\npackage a\n" {
		t.Errorf("stdin = %q", got(t, dir, "stdin"))
	}

	childEnv := "\n" + got(t, dir, "env")
	authEnv := "\n" + got(t, dir, "auth.env")
	for _, name := range rerouting {
		if strings.Contains(childEnv, "\n"+name+"=") {
			t.Errorf("%s reached the binary: the request would be billed or sent somewhere else than the subscription", name)
		}
		// ... and the sign-in question: with a key in sight the binary would
		// answer "signed in" for a subscription that is not there.
		if strings.Contains(authEnv, "\n"+name+"=") {
			t.Errorf("%s reached `claude auth status`", name)
		}
	}
	for _, env := range []string{childEnv, authEnv} {
		if !strings.Contains(env, "\nCLAUDE_CODE_OAUTH_TOKEN=the-subscription-token\n") || !strings.Contains(env, "\nCLAUDE_CONFIG_DIR=/the/users/own/config\n") {
			t.Errorf("the credential and the user's config directory must reach the binary: %q", env)
		}
	}
	for _, kept := range []string{"\nCLAUDE_CODE_OAUTH_TOKEN=the-subscription-token\n", "\nCLAUDE_CODE_MAX_OUTPUT_TOKENS=4096\n", "\nDISABLE_AUTOUPDATER=1\n", "\nCLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\n"} {
		if !strings.Contains(childEnv, kept) {
			t.Errorf("the binary's environment lacks %q", strings.TrimSpace(kept))
		}
	}
	if strings.Contains(childEnv, "\nCLAUDE_CODE_MAX_OUTPUT_TOKENS=7\n") {
		t.Error("the request's output cap must replace the caller's")
	}

	// It runs in a directory of its own with nothing else in it, and the
	// directory is gone afterwards.
	cwd := strings.TrimSpace(got(t, dir, "cwd"))
	wd, _ := os.Getwd()
	if cwd == wd || cwd == "" {
		t.Fatalf("the binary ran in %q: a project directory would load its CLAUDE.md and hooks", cwd)
	}
	if others := strings.TrimSpace(got(t, dir, "ls")); others != "" {
		t.Errorf("the working directory was not empty: %q", others)
	}
	if _, err := os.Stat(cwd); !os.IsNotExist(err) {
		t.Errorf("the request's directory was left behind: %s (%v)", cwd, err)
	}
	// The sign-in question is not asked in the caller's directory either.
	authCwd := strings.TrimSpace(got(t, dir, "auth.cwd"))
	if authCwd == wd || authCwd == "" || strings.TrimSpace(got(t, dir, "auth.ls")) != "" {
		t.Errorf("auth status ran in %q (contents %q): it must not see the repository's own .claude settings", authCwd, got(t, dir, "auth.ls"))
	}
	if _, err := os.Stat(authCwd); !os.IsNotExist(err) {
		t.Errorf("the directory of the sign-in question was left behind: %s (%v)", authCwd, err)
	}

	// Requests run in parallel: each gets a directory of its own.
	if _, err := b.Complete(context.Background(), Request{System: "s", User: "u"}); err != nil {
		t.Fatal(err)
	}
	if second := strings.TrimSpace(got(t, dir, "cwd")); second == cwd {
		t.Errorf("two requests shared the directory %s", cwd)
	}
}

// rerouting are variables of a developer's or a CI's shell that would make the
// binary bill an API key, talk to another endpoint or provider, serve another
// model under the name that was asked for, or act as a part of the Claude
// Code session that started chronicle.
var rerouting = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
	"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
	"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_AGENT_SDK_VERSION",
}

// CLAUDE_CODE_BIN may be relative to where chronicle was started; every call
// runs in another directory and must still find the binary.
func TestClaudeCode_RelativeBinary(t *testing.T) {
	dir, _ := fakeClaude(t)
	put(t, dir, "response", fakeClaudeOK)
	t.Chdir(dir)
	b, err := Open("claude-code:haiku", func(k string) string {
		if k == EnvClaudeCodeBin {
			return "./claude"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Complete(context.Background(), Request{System: "s", User: "u"}); err != nil {
		t.Fatalf("a relative binary path must survive the change of directory: %v", err)
	}
}

func TestClaudeCode_DefaultOutputCapAndEmptySystem(t *testing.T) {
	dir, env := fakeClaude(t)
	put(t, dir, "response", fakeClaudeOK)
	b, err := Open("claude-code:claude-haiku-5-5", env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Complete(context.Background(), Request{User: "hi"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+got(t, dir, "env"), "\nCLAUDE_CODE_MAX_OUTPUT_TOKENS=8192\n") {
		t.Error("MaxTokens 0 must mean DefaultMaxTokens")
	}
	if strings.TrimSpace(got(t, dir, "system")) == "" {
		t.Error("an empty system prompt would bring back the binary's own agent prompt")
	}
}

func TestClaudeCode_Failures(t *testing.T) {
	dir, env := fakeClaude(t)
	b, err := Open("claude-code:haiku", env)
	if err != nil {
		t.Fatal(err)
	}
	ask := func() (Response, error) {
		return b.Complete(context.Background(), Request{System: "s", User: "u"})
	}

	// Cut at the output cap: the binary exits 1 and says so in api_error.
	put(t, dir, "exit", "1")
	put(t, dir, "response", `{"type":"result","is_error":true,"api_error":"max_output_tokens","stop_reason":"stop_sequence","result":"API Error: Claude's response exceeded the 64 output token maximum.","usage":{"input_tokens":14,"output_tokens":256}}`)
	resp, err := ask()
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("output cap: want ErrTruncated, got %v", err)
	}
	if resp.Text != "" || resp.Usage.OutputTokens != 256 {
		t.Fatalf("a cut answer is unusable but its tokens were spent: %+v", resp)
	}

	// An error the API answered: the message and the status reach the caller.
	put(t, dir, "response", `{"type":"result","is_error":true,"api_error_status":404,"result":"There's an issue with the selected model (nope). It may not exist or you may not have access to it."}`)
	if _, err := ask(); err == nil || errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "selected model") {
		t.Fatalf("api error: %v", err)
	}

	// A token the API refuses (expired, revoked): what print mode really
	// answers, exit 1 with subtype "success".
	put(t, dir, "response", `{"type":"result","subtype":"success","is_error":true,"result":"Failed to authenticate. API Error: 401 OAuth access token is invalid.","stop_reason":"stop_sequence","api_error":null,"api_error_status":401,"terminal_reason":"api_error","modelUsage":{}}`)
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Failed to authenticate") {
		t.Fatalf("refused token: %v", err)
	}

	// Errors go to logs and CI artifacts: the credential never does, even if
	// the binary prints it.
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-the-subscription-secret")
	put(t, dir, "response", `{"type":"result","is_error":true,"api_error_status":401,"result":"rejected token sk-ant-oat01-the-subscription-secret"}`)
	if _, err := ask(); err == nil || strings.Contains(err.Error(), "the-subscription-secret") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("the credential must be cut out of the error: %v", err)
	}

	// Signed out between Open and the request.
	put(t, dir, "response", `{"type":"result","is_error":true,"api_error_status":null,"result":"Not logged in · Please run /login"}`)
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("signed out: %v", err)
	}

	// is_error with exit 0 is still an error.
	put(t, dir, "exit", "0")
	if _, err := ask(); err == nil {
		t.Fatal("is_error must fail the request whatever the exit code")
	}

	// A refusal is not an answer.
	put(t, dir, "response", `{"type":"result","is_error":false,"stop_reason":"refusal","result":""}`)
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refusal: %v", err)
	}

	// No result object at all: the last line of stderr is the reason.
	put(t, dir, "exit", "2")
	put(t, dir, "response", "")
	put(t, dir, "stderr", "warming up\nerror: unknown option '--tools' (token sk-ant-oat01-the-subscription-secret)\n")
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "unknown option") || strings.Contains(err.Error(), "the-subscription-secret") {
		t.Fatalf("no result object: %v", err)
	}
	// ... also when the binary exits 0 with something that is not a result.
	put(t, dir, "exit", "0")
	put(t, dir, "response", `{"type":"system","subtype":"init"}`)
	if _, err := ask(); err == nil {
		t.Fatal("output without a result object must fail")
	}
}

func TestClaudeCode_CancelStopsTheBinary(t *testing.T) {
	dir, env := fakeClaude(t)
	put(t, dir, "sleep", "30")
	b, err := Open("claude-code:haiku", env)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = b.Complete(ctx, Request{System: "s", User: "u"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the context's error, got %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the binary was not stopped: %s", took)
	}
}

// A subscription is not billed per call: the run's cost is unknown even when
// the model's full id is in the price table.
func TestClaudeCode_CostIsUnknown(t *testing.T) {
	_, env := fakeClaude(t)
	b, err := Open("claude-code:claude-haiku-5-5", env)
	if err != nil {
		t.Fatal(err)
	}
	u := Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	if _, known := Cost("claude-haiku-5-5", u); !known {
		t.Fatal("premise: the price table lists claude-haiku-5-5")
	}
	if usd, known := CostOf(b, u); known || usd != 0 {
		t.Fatalf("a subscription run must report no cost, got $%v known=%v", usd, known)
	}
	metered, err := Open("fake:"+t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, known := CostOf(metered, Usage{CostUSD: 0.25}); !known {
		t.Fatal("a metered backend keeps its provider-reported cost")
	}
}

func TestClaudeCodeEnv(t *testing.T) {
	base := []string{"PATH=/bin", "HOME=/home/u", "HTTPS_PROXY=http://proxy:3128", "ANTHROPIC_API_KEY=k", "ANTHROPIC_AUTH_TOKEN=t",
		"ANTHROPIC_BASE_URL=https://elsewhere", "CLAUDE_CODE_USE_BEDROCK=1", "MY_ANTHROPIC_NOTE=keep", "CLAUDE_CONFIG_DIR=/cfg",
		"CLAUDE_CODE_OAUTH_TOKEN=tok", "CLAUDE_CODE_CLIENT_CERT=/cert.pem", "DISABLE_AUTOUPDATER=0",
		"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=parent", "CLAUDE_CODE_EXTRA_BODY={}", "CLAUDE_CODE_MAX_OUTPUT_TOKENS=7",
		// Windows does not tell the case of a variable's name.
		"anthropic_api_key=k", "Anthropic_Base_Url=https://elsewhere", "claudecode=1"}
	env := strings.Join(claudeCodeEnv(base, 0), "\n")
	for _, want := range []string{"PATH=/bin", "HOME=/home/u", "HTTPS_PROXY=http://proxy:3128", "MY_ANTHROPIC_NOTE=keep", "CLAUDE_CONFIG_DIR=/cfg", "CLAUDE_CODE_OAUTH_TOKEN=tok", "CLAUDE_CODE_CLIENT_CERT=/cert.pem", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"} {
		if !strings.Contains("\n"+env+"\n", "\n"+want+"\n") {
			t.Errorf("missing %s in %q", want, env)
		}
	}
	for _, not := range []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "ANTHROPIC_BASE_URL=", "CLAUDE_CODE_USE_BEDROCK=", "DISABLE_AUTOUPDATER=0", "CLAUDE_CODE_MAX_OUTPUT_TOKENS",
		"CLAUDECODE=", "CLAUDE_CODE_SESSION_ID=", "CLAUDE_CODE_EXTRA_BODY=", "anthropic_api_key=", "Anthropic_Base_Url=", "claudecode="} {
		if strings.Contains("\n"+env+"\n", "\n"+not) {
			t.Errorf("%s must not be in %q", not, env)
		}
	}
}
