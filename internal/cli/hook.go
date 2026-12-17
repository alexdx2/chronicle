package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexdx2/chronicle-core/freshness"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/wiring"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/scan"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/telemetry"
	"github.com/spf13/cobra"
)

// The PreToolUse hook fires before Grep/Glob/Read and injects a non-blocking
// reminder that a Chronicle graph exists. It NEVER blocks — exit 0 always,
// permissionDecision "allow". The reminder reports staleness honestly so the
// agent is never pushed toward a stale graph.

func newHookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Manage Chronicle git/agent hooks",
	}
	cmd.AddCommand(newHookInstallCmd(), newHookUninstallCmd(), newHookStatusCmd(), newHookFireCmd())
	return cmd
}

// hookCommand returns the command string written into settings.json. It embeds
// the absolute binary path resolved at install time so the hook fires even when
// ~/.local/bin is not on PATH (GUI git clients, restricted shells).
func hookCommand() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "chronicle hook fire"
	}
	return fmt.Sprintf("%q hook fire", exe)
}

func settingsPath() string {
	base := "."
	if projectPath != "" {
		base = projectPath
	}
	return filepath.Join(base, ".claude", "settings.json")
}

func newHookInstallCmd() *cobra.Command {
	var withGit bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the PreToolUse nudge into .claude/settings.json",
		Run: func(cmd *cobra.Command, args []string) {
			path := settingsPath()
			existing, _ := os.ReadFile(path)
			out, changed, err := wiring.MergeHookIntoSettings(existing, wiring.HookMatcher, hookCommand())
			if err != nil {
				outputError(err)
			}
			if !changed {
				fmt.Println("PreToolUse hook already installed —", path)
			} else {
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					outputError(err)
				}
				if err := os.WriteFile(path, out, 0644); err != nil {
					outputError(err)
				}
				fmt.Println("Installed PreToolUse nudge →", path)
			}
			if withGit {
				if err := installGitPostCommit(); err != nil {
					outputError(err)
				}
				fmt.Println("Installed git post-commit refresh hook")
			}
		},
	}
	cmd.Flags().BoolVar(&withGit, "git", false, "Also install a git post-commit hook that runs 'chronicle refresh'")
	return cmd
}

func newHookUninstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the Chronicle PreToolUse hook from .claude/settings.json",
		Run: func(cmd *cobra.Command, args []string) {
			path := settingsPath()
			existing, err := os.ReadFile(path)
			if err != nil {
				fmt.Println("No settings file —", path)
				return
			}
			out, changed, err := removeHookFromSettings(existing, hookFireMarker())
			if err != nil {
				outputError(err)
			}
			if !changed {
				fmt.Println("No Chronicle hook found in", path)
				return
			}
			if err := os.WriteFile(path, out, 0644); err != nil {
				outputError(err)
			}
			fmt.Println("Removed Chronicle PreToolUse hook from", path)
		},
	}
}

func newHookStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the Chronicle PreToolUse hook is installed",
		Run: func(cmd *cobra.Command, args []string) {
			path := settingsPath()
			existing, err := os.ReadFile(path)
			if err != nil {
				fmt.Println("not installed (no settings file)")
				return
			}
			if strings.Contains(string(existing), hookFireMarker()) {
				fmt.Println("installed →", path)
			} else {
				fmt.Println("not installed →", path)
			}
		},
	}
}

type hookInput struct {
	SessionID string         `json:"session_id"`
	ToolName  string         `json:"tool_name"`
	CWD       string         `json:"cwd"`
	ToolInput map[string]any `json:"tool_input"`
}

func readHookInput(r io.Reader) hookInput {
	data, err := io.ReadAll(io.LimitReader(r, 64<<10))
	_, _ = io.Copy(io.Discard, r) // drain any excess so callers never get EPIPE
	if err != nil || len(data) == 0 {
		return hookInput{}
	}
	var in hookInput
	_ = json.Unmarshal(data, &in)
	return in
}

func newHookFireCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "fire",
		Short:  "Emit the PreToolUse advisory (called by the hook; reads stdin, never blocks)",
		Hidden: true,
		Run: func(cmd *cobra.Command, args []string) {
			in := readHookInput(os.Stdin)
			ctx, rateLimited, hasGraph := hookAdvisoryDetailed()
			if hasGraph {
				cwd := in.CWD
				if cwd == "" {
					if abs, err := filepath.Abs(repoDirForGit()); err == nil {
						cwd = abs
					}
				}
				telemetry.Default().Record(telemetry.Event{
					Kind:          telemetry.KindHookFire,
					SessionID:     in.SessionID,
					Client:        "claude-code",
					Server:        "chronicle",
					Mode:          "single",
					CWD:           cwd,
					Tool:          in.ToolName,
					Query:         telemetry.ExtractQuery(in.ToolName, in.ToolInput),
					HookNudged:    ctx != "",
					HookRateLimit: rateLimited,
				})
			}
			if ctx != "" {
				payload := map[string]any{
					"hookSpecificOutput": map[string]any{
						"hookEventName":      "PreToolUse",
						"permissionDecision": "allow",
						"additionalContext":  ctx,
					},
				}
				b, _ := json.Marshal(payload)
				fmt.Println(string(b))
			}
			os.Exit(0) // never block, regardless of advisory state
		},
	}
}

// hookFireMarker is the stable substring identifying our hook command across
// the absolute-path variations baked in at install time. It lives in freshness
// because that is where the DETECTOR lives — the upkeep panel reports whether
// this hook is installed, and a marker with two copies is a panel that goes on
// saying "not installed" after the installer's wording changes.
func hookFireMarker() string { return freshness.AgentHookMarker }

// --- pure settings transforms (unit-tested) --------------------------------

func removeHookFromSettings(existing []byte, marker string) ([]byte, bool, error) {
	root := map[string]any{}
	if err := json.Unmarshal(existing, &root); err != nil {
		return nil, false, fmt.Errorf("settings.json is not valid JSON: %w", err)
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		return existing, false, nil
	}
	pre, _ := hooks["PreToolUse"].([]any)
	if pre == nil {
		return existing, false, nil
	}
	var kept []any
	for _, e := range pre {
		if wiring.EntryHasChronicleHook(e) {
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == len(pre) {
		return existing, false, nil
	}
	if len(kept) == 0 {
		delete(hooks, "PreToolUse")
	} else {
		hooks["PreToolUse"] = kept
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = hooks
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

// --- advisory text ----------------------------------------------------------

// hookAdvisory builds the reminder, or "" when there is no graph or the graph
// has never been scanned (a DB with zero revisions is a ghost, not knowledge).
//
// Order matters twice. The rate window is checked FIRST, and read-only: this
// runs before every Grep/Glob/Read, and inside the window the answer is "" no
// matter what the graph says — so opening the store and shelling out to git to
// compute a line nobody will see is pure latency on the agent's hot path. The
// marker is touched LAST, only once there is something to say: a ghost DB (or
// any other silent case) must not burn the window, or a real advisory could be
// suppressed for 10 minutes by an empty-graph check that had nothing to report.
func hookAdvisory() string {
	advisory, _, _ := hookAdvisoryDetailed()
	return advisory
}

func hookAdvisoryDetailed() (advisory string, rateLimited, hasGraph bool) {
	resolveWorktreeGraph()
	resolveDefaults()
	if _, err := os.Stat(dbPath); err != nil {
		return "", false, false // no graph in this project
	}
	if withinRateWindow() {
		return "", true, true // already nudged recently — say nothing, and read nothing
	}
	advisory = hookCompute(dbPath, repoDirForGit())
	if advisory == "" {
		return "", false, true
	}
	touchRateMarker()
	return advisory, false, true
}

// hookCompute is the one step that opens the store and runs git. It is a
// variable so a test can prove it is never reached inside the rate window.
var hookCompute = hookAdvisoryFor

// hookNudge is the standing advice; the freshness line in front of it is what
// changes.
const hookNudge = "Prefer chronicle_node_search(q=...) to resolve a name, then " +
	"chronicle_query_deps / chronicle_impact / chronicle_subgraph, over grepping files " +
	"for architecture questions."

// hookAdvisoryFor is the testable body: it opens dbPath, and speaks only when a
// revision exists. repoDir is where git runs.
//
// The staleness line comes from freshness.Compute — the SAME report
// chronicle_freshness, the dashboard header and every query answer's knowledge
// block are built from. It used to be hand-rolled here from the newest
// revision of any kind, which is how the live okeep nudge came to announce the
// surface extract's commit as the point the code was scanned at, and how a
// graph 800 commits behind could read as current.
func hookAdvisoryFor(dbPath, repoDir string) string {
	s, err := store.Open(dbPath)
	if err != nil {
		return ""
	}
	defer s.Close()

	if _, err := s.LatestRevisionAnyDomain(); err != nil {
		return "" // ghost DB: no scan has ever happened here
	}

	// This open consumes the journal sync like any other, and the sync is
	// consumed exactly once. Running on every tool call, the hook is very often
	// the first process to open the store after a `git pull` merged events —
	// and skipping the recompute here does not defer it to the next opener, it
	// destroys it: that opener sees JournalSyncApplied() == 0 and correctly
	// does nothing, leaving replay's placeholder trust on the merged nodes and
	// edges for good. The cost is paid only on an open that actually applied
	// events, which is rare; a wrong trust score is not.
	recalculateTrustAfterSync(s)

	rep, err := freshness.Compute(repoDir, repoLabel(repoDir), "", s)
	if err != nil || rep.Message == "" {
		return ""
	}
	return "Chronicle knowledge graph: " + rep.Message + ". " + hookNudge
}

// repoLabel names a repo the way a human would: the directory's own name.
func repoLabel(repoDir string) string {
	abs, err := filepath.Abs(repoDir)
	if err != nil {
		abs = repoDir
	}
	return filepath.Base(abs)
}

// hookWindow is how long one advisory stands: repeated Grep/Read calls in one
// burst get exactly one reminder.
const hookWindow = 10 * time.Minute

func hookMarkerPath() string {
	return filepath.Join(filepath.Dir(dbPath), "hook-last-fire")
}

// withinRateWindow reports whether an advisory already fired recently. Pure
// read: it never creates or touches the marker, so asking the question costs
// nothing and cannot suppress a later advisory.
func withinRateWindow() bool {
	info, err := os.Stat(hookMarkerPath())
	return err == nil && time.Since(info.ModTime()) < hookWindow
}

// touchRateMarker starts a new window. Called only after an advisory that will
// actually be delivered.
func touchRateMarker() {
	marker := hookMarkerPath()
	now := time.Now()
	os.Chtimes(marker, now, now)
	if _, err := os.Stat(marker); err != nil {
		os.WriteFile(marker, []byte("chronicle hook last-fire timestamp\n"), 0644)
	}
}

// shortSHA is scan.ShortSHA — the one copy of the truncation.
var shortSHA = scan.ShortSHA

func installGitPostCommit() error {
	base := repoDirForGit()
	// --git-path hooks, not --git-dir: inside a linked worktree --git-dir is
	// that worktree's private directory, where git never looks for hooks — an
	// install from a worktree used to write a post-commit hook nothing would
	// ever run. --git-path resolves to the hooks directory git actually uses
	// (the main checkout's, and core.hooksPath when it is set).
	hooks, err := gitutil.Run(base, "rev-parse", "--git-path", "hooks")
	if err != nil {
		return fmt.Errorf("not a git repository: %w", err)
	}
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(base, hooks)
	}
	exe, _ := os.Executable()
	hookPath := filepath.Join(hooks, "post-commit")
	script := fmt.Sprintf("#!/bin/sh\n%s zero-token structural refresh after each commit\n%q refresh --quiet >/dev/null 2>&1 &\n",
		freshness.CommitHookMarker, exe)

	// Never write over somebody else's hook. --git-path honours
	// core.hooksPath, so in a repo using husky or lefthook this path is the
	// project's own TRACKED .husky/post-commit — installing Chronicle used to
	// replace their lint-and-test script with ours and show up as a modified
	// file in git status. An untracked hand-written hook under .git/hooks is
	// no less theirs.
	//
	// Re-running the install over our own hook is still fine: that is how the
	// baked-in binary path gets refreshed after a move or an upgrade.
	if existing, err := os.ReadFile(hookPath); err == nil &&
		!strings.Contains(string(existing), freshness.CommitHookMarker) {
		return fmt.Errorf("%s already exists and was not written by Chronicle — "+
			"add this line to it yourself instead:\n  %q refresh --quiet >/dev/null 2>&1 &", hookPath, exe)
	}

	if err := os.MkdirAll(filepath.Dir(hookPath), 0755); err != nil {
		return err
	}
	return os.WriteFile(hookPath, []byte(script), 0755)
}

// recalculateTrustAfterSync pays the debt this process took on by being the one
// whose store.Open applied merged journal events. Best-effort and silent: the
// hook's job is an advisory line, and it must not fail a tool call over this.
//
// Defaults are enough for a registry here — trust is computed from evidence,
// and nothing in that computation reads a project's type definitions.
func recalculateTrustAfterSync(s *store.Store) {
	if s.JournalSyncApplied() <= 0 {
		return
	}
	reg, err := registry.LoadDefaults()
	if err != nil {
		return
	}
	_ = graph.New(s, reg).RecalculateTrustAfterJournalSync()
}
