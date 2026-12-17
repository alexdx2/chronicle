package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDisabledInTestsWithoutOverride(t *testing.T) {
	t.Setenv("CHRONICLE_TELEMETRY_PATH", "")
	t.Setenv("CHRONICLE_TELEMETRY_DISABLE", "")
	if !Disabled() {
		t.Fatal("Disabled() must be true under go test when CHRONICLE_TELEMETRY_PATH is unset")
	}
	if Default() != nil {
		t.Fatal("Default() must be nil when disabled in tests")
	}

	tmp := filepath.Join(t.TempDir(), "events.jsonl")
	t.Setenv("CHRONICLE_TELEMETRY_PATH", tmp)
	if Disabled() {
		t.Fatal("Disabled() should be false when CHRONICLE_TELEMETRY_PATH is explicitly set")
	}
	if rec := Default(); rec == nil || rec.Path() != tmp {
		t.Fatalf("Default() = %v, want path %q", rec, tmp)
	}
}

func TestRecorder_RedactionTruncationRetriesAndConcurrency(t *testing.T) {
	prevMeta := GetProcessMeta()
	t.Cleanup(func() { SetProcessMeta(prevMeta) })
	p := filepath.Join(t.TempDir(), "sub", "events.jsonl")
	rec := NewRecorder(p)
	SetProcessMeta(ProcessMeta{
		SessionID: "sess-1",
		Server:    "chronicle",
		Mode:      "single",
		CWD:       "/repo/a",
	})

	// First call: empty result -> should NOT be inferred_retry.
	id1 := rec.Record(Event{
		Kind:        KindMCPCall,
		Tool:        "chronicle_node_search",
		Query:       "Bearer supersecrettoken12345 " + strings.Repeat("x", 300),
		EmptyResult: true,
	})
	if id1 == "" {
		t.Fatal("expected generated event_id")
	}
	// Second call: same tool after empty -> InferredRetry=true.
	rec.Record(Event{
		Kind:  KindMCPCall,
		Tool:  "chronicle_node_search",
		Query: "sk_live_abcdefghij1234567890",
	})
	// Third call: different tool, non-empty -> NOT retry.
	rec.Record(Event{
		Kind:  KindMCPCall,
		Tool:  "chronicle_impact",
		Query: "nodeA",
	})

	// Concurrent writes.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec.Record(Event{
				Kind:    KindFeedback,
				Verdict: "accurate",
				Note:    "token=mysecretvalue123",
			})
		}()
	}
	wg.Wait()

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("file perms = %o, want 0600", mode)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 19 {
		t.Fatalf("line count = %d, want 19", len(lines))
	}

	var first, second Event
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first.InferredRetry {
		t.Fatal("first call must not be InferredRetry")
	}
	if !second.InferredRetry {
		t.Fatal("second call after empty search must be InferredRetry")
	}
	if strings.Contains(string(raw), "supersecrettoken12345") ||
		strings.Contains(string(raw), "sk_live_abcdefghij1234567890") ||
		strings.Contains(string(raw), "mysecretvalue123") {
		t.Fatalf("secret leaked in telemetry output:\n%s", raw)
	}
	if len([]rune(first.Query)) > 260 {
		t.Fatalf("query was not truncated: len=%d", len([]rune(first.Query)))
	}

	// JSON-quoted secrets, AWS/env secrets, Basic & Authorization headers must redact.
	rec.Record(Event{
		Kind:         KindFeedback,
		Verdict:      "inaccurate",
		Query:        `{"password":"hunter2hunter2","token":"abc12345","api_key": "secret999"}`,
		ErrorSummary: `AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI Authorization: Basic dXNlcjpwYXNz`,
		Note:         `{"secret":"topsecretval"}`,
	})
	raw2, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunter2hunter2", "abc12345", "secret999", "wJalrXUtnFEMI", "dXNlcjpwYXNz", "topsecretval"} {
		if strings.Contains(string(raw2), leak) {
			t.Fatalf("secret %q leaked in telemetry:\n%s", leak, raw2)
		}
	}
}

func TestInspectMCPResultAndFreshness(t *testing.T) {
	if got := ParseFreshnessLine("knowledge: repo scanned@abc · current"); got != "fresh" {
		t.Fatalf("fresh line -> %q", got)
	}
	if got := ParseFreshnessLine("knowledge: auto scanned@22f9f92 +796 · resto scanned@111 current"); got != "stale" {
		t.Fatalf("federated stale line -> %q", got)
	}
	if got := ParseFreshnessLine("knowledge: repo scanned@abc · diverged from 111"); got != "stale" {
		t.Fatalf("diverged line -> %q", got)
	}
	if got := ParseFreshnessLine("knowledge: repo · no scan yet"); got != "unscanned" {
		t.Fatalf("unscanned line -> %q", got)
	}
	if got := ParseFreshnessLine("knowledge: stale-svc scanned@abc1234 current"); got != "fresh" {
		t.Fatalf("repo named stale-svc at current must be fresh, got %q", got)
	}
	if got := ParseFreshnessLine("knowledge: svc+1 scanned@abc1234 · current"); got != "fresh" {
		t.Fatalf("repo named svc+1 at current must be fresh, got %q", got)
	}

	sigNull := InspectMCPResult("chronicle_node_search", "null", "knowledge: r scanned@abc · current", false)
	if sigNull.ResultCount == nil || *sigNull.ResultCount != 0 || !sigNull.EmptyResult || sigNull.Freshness != "fresh" {
		t.Fatalf("null search signals = %+v", sigNull)
	}

	sigImpact := InspectMCPResult("chronicle_impact", `{"total_impacted": 3, "incomplete": true}`, "", false)
	if sigImpact.ResultCount == nil || *sigImpact.ResultCount != 3 || sigImpact.EmptyResult || sigImpact.Incomplete == nil || !*sigImpact.Incomplete {
		t.Fatalf("impact signals = %+v", sigImpact)
	}

	sigPath := InspectMCPResult("chronicle_query_path", `{"paths":[]}`, "", false)
	if sigPath.ResultCount == nil || *sigPath.ResultCount != 0 || !sigPath.EmptyResult {
		t.Fatalf("empty path signals = %+v", sigPath)
	}

	sigAns := InspectMCPResult("chronicle_check_answerable", `{"answerable":false,"reasons":["graph is stale"]}`, "", false)
	if sigAns.Answerable == nil || *sigAns.Answerable || sigAns.Freshness != "stale" {
		t.Fatalf("answerable signals = %+v", sigAns)
	}

	if fb := ImplicitFeedback("chronicle_certify", map[string]any{"status": "rejected", "node_key": "k", "note": "wrong"}, false); fb == nil || fb.Verdict != "inaccurate" {
		t.Fatalf("implicit feedback for certify rejected = %+v", fb)
	}
	if fb := ImplicitFeedback("chronicle_evidence_add", map[string]any{"polarity": "negative", "source_kind": "user_feedback", "node_key": "k"}, false); fb == nil || fb.Verdict != "inaccurate" {
		t.Fatalf("implicit feedback for negative user_feedback = %+v", fb)
	}
	if fb := ImplicitFeedback("chronicle_report_discovery", map[string]any{"title": "missing route"}, false); fb == nil || fb.Verdict != "incomplete" {
		t.Fatalf("implicit feedback for discovery = %+v", fb)
	}
}

func TestAnalyzeTranscriptsAndBuildReport(t *testing.T) {
	tmp := t.TempDir()
	claudeProj := filepath.Join(tmp, "claude", "-home-alex-okeep")
	codexDay := filepath.Join(tmp, "codex", "2026", "12", "14")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}

	// Claude session 1: uses Chronicle, gets null, falls back to Grep, reads, then edits.
	claudeSess1 := strings.Join([]string{
		`{"type":"assistant","cwd":"/home/alex/personal/okeep","timestamp":"2026-12-14T10:00:00Z","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__chronicle-pro__chronicle_node_search","input":{"q":"BookRating"}}]}}`,
		`{"type":"user","cwd":"/home/alex/personal/okeep","timestamp":"2026-12-14T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"null"}]}}`,
		`{"type":"assistant","cwd":"/home/alex/personal/okeep","timestamp":"2026-12-14T10:00:05Z","message":{"content":[{"type":"tool_use","id":"t2","name":"Grep","input":{"pattern":"BookRating"}},{"type":"tool_use","id":"t3","name":"Edit","input":{"file_path":"a.ts"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProj, "s1.jsonl"), []byte(claudeSess1), 0o644); err != nil {
		t.Fatal(err)
	}

	// Claude session 2: never uses Chronicle, 2 reads before edit.
	claudeSess2 := strings.Join([]string{
		`{"type":"assistant","cwd":"/home/alex/personal/okeep","timestamp":"2026-12-14T11:00:00Z","message":{"content":[{"type":"tool_use","id":"a1","name":"Read","input":{"file_path":"x.ts"}},{"type":"tool_use","id":"a2","name":"Grep","input":{"pattern":"foo"}},{"type":"tool_use","id":"a3","name":"Edit","input":{"file_path":"x.ts"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProj, "s2.jsonl"), []byte(claudeSess2), 0o644); err != nil {
		t.Fatal(err)
	}

	// Codex session: calls tools.mcp__chronicle__chronicle_node_search in exec.
	codexSess := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-14T12:00:00Z","payload":{"cwd":"/home/alex/personal/okeep"}}`,
		`{"type":"response_item","timestamp":"2026-12-14T12:00:05Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"await tools.mcp__chronicle__chronicle_node_search({q:'User'})"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-1.jsonl"), []byte(codexSess), 0o644); err != nil {
		t.Fatal(err)
	}

	eventsPath := filepath.Join(tmp, "events.jsonl")
	rec := NewRecorder(eventsPath)
	rec.Record(Event{Kind: KindMCPCall, Client: "codex", Server: "chronicle-pro", Mode: "federated", CWD: "/home/alex/personal/okeep", Repos: []string{"shared"}, Tool: "chronicle_node_search", Query: "BookRating", DurationMs: 12, EmptyResult: true, Freshness: "stale"})
	rec.Record(Event{Kind: KindHookFire, Client: "claude-code", Server: "chronicle-pro", Mode: "federated", CWD: "/home/alex/personal/okeep", Tool: "Grep", HookNudged: true})
	rec.Record(Event{Kind: KindFeedback, CWD: "/home/alex/personal/okeep", Verdict: "inaccurate", TargetTool: "chronicle_impact", NodeKey: "n1", Note: "missing edge"})

	rep, err := BuildReport(ReportOptions{
		FilePath:           eventsPath,
		Days:               7,
		ProjectFilter:      "okeep",
		IncludeTranscripts: true,
		ClaudeDir:          filepath.Join(tmp, "claude"),
		CodexDir:           filepath.Join(tmp, "codex"),
		AntigravityDirs:    []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Live.MCPCalls != 1 || rep.Live.QueryEmpty != 1 || rep.Live.HookFires != 1 || rep.Live.FeedbackCount != 1 {
		t.Fatalf("unexpected live summary: %+v", rep.Live)
	}
	if rep.Transcripts == nil {
		t.Fatal("expected transcript summary")
	}
	ov := rep.Transcripts.Overall
	if ov.TotalSessions != 3 || ov.ChronicleSessions != 2 || ov.FallbackCount != 1 {
		t.Fatalf("unexpected overall transcript stats: %+v", ov)
	}
	if ov.MedianExploreBeforeEditWith == nil || *ov.MedianExploreBeforeEditWith != 1.0 {
		t.Fatalf("expected median explore before edit with chronicle = 1.0, got %v", ov.MedianExploreBeforeEditWith)
	}
	if ov.MedianExploreBeforeEditNo == nil || *ov.MedianExploreBeforeEditNo != 2.0 {
		t.Fatalf("expected median explore before edit without chronicle = 2.0, got %v", ov.MedianExploreBeforeEditNo)
	}

	formatted := FormatReport(rep)
	for _, want := range []string{"Live MCP & Hook Telemetry", "Accuracy & Feedback", "Local LLM Session Transcripts", "BookRating"} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("formatted report missing %q:\n%s", want, formatted)
		}
	}
	_ = time.Second
}

func TestCodexExecFalseFallbackAndOversizedLines(t *testing.T) {
	tmp := t.TempDir()
	codexDay := filepath.Join(tmp, "codex", "2026", "12", "15")
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}

	// Regression for P1 #2: "find" in query args, r.nodes.find(x=>x), and write_stdin
	// must NOT count as explore/grep fallback or edit.
	codexSess := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-15T10:00:00Z","payload":{"cwd":"/home/alex/personal/okeep"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:02Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const r = await tools.mcp__chronicle__chronicle_node_search({query:\"find payment handler\"}); text(r.nodes.find(x=>x))"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:03Z","payload":{"type":"function_call","name":"write_stdin","call_id":"c2","arguments":"{}"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-no-fallback.jsonl"), []byte(codexSess), 0o644); err != nil {
		t.Fatal(err)
	}

	ts := AnalyzeTranscripts(TranscriptOptions{
		ClaudeDir:       filepath.Join(tmp, "claude"),
		CodexDir:        filepath.Join(tmp, "codex"),
		AntigravityDirs: []string{},
		ProjectFilter:   "okeep",
	})
	if ts.Overall.ChronicleCalls != 1 || ts.Overall.ExploreCalls != 0 || ts.Overall.FallbackCount != 0 || ts.Overall.EditCalls != 0 {
		t.Fatalf("unexpected codex classification: %+v", ts.Overall)
	}

	// Regression for oversized lines in events.jsonl: skipped cleanly without failing BuildReport.
	evPath := filepath.Join(tmp, "events.jsonl")
	hugeLine := `{"v":1,"kind":"mcp_call","ts":"2026-12-15T10:00:00Z","note":"` + strings.Repeat("A", 5*1024*1024) + `"}`
	validLine := `{"v":1,"ts":"` + time.Now().UTC().Format(time.RFC3339) + `","kind":"mcp_call","event_id":"e1","cwd":"/repo/okeep","tool":"chronicle_node_search","duration_ms":0}`
	if err := os.WriteFile(evPath, []byte(hugeLine+"\n"+validLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := BuildReport(ReportOptions{FilePath: evPath, Days: 7, ProjectFilter: "okeep"})
	if err != nil {
		t.Fatalf("BuildReport failed on oversized line: %v", err)
	}
	if rep.Live.MCPCalls != 1 || rep.Live.P50Ms != 0 {
		t.Fatalf("expected 1 surviving valid MCP call with sub-ms duration preserved, got %+v", rep.Live)
	}
}

func TestCodexItemCompletedAntigravityHelpAndPostHocAccuracy(t *testing.T) {
	tmp := t.TempDir()
	claudeDir := filepath.Join(tmp, "claude")
	codexDay := filepath.Join(tmp, "codex", "2026", "12", "16")
	agyConv := filepath.Join(tmp, "agy-brain", "conv-1", ".system_generated", "logs")
	for _, d := range []string{claudeDir, codexDay, agyConv} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Codex session 1: has BOTH custom_tool_call(exec) AND item_completed events.
	// Includes chronicle_command(help), 1 hitting query returning 2 files (1 subsequently read+edited, 1 not),
	// 1 empty search, and FileChange editing both the matched file and one extra file.
	// Expected: deduped to 1 FileChange, 3 Chronicle calls (help + node_search hit + node_search miss),
	// post-hoc precision=1/2=0.5, edit recall=1/2=0.5, session hit=1/1.
	codexSess1 := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:00Z","payload":{"cwd":"/home/alex/personal/okeep"}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:01Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"e1","input":"await tools.mcp__chronicle__chronicle_command({command:'help'})"}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:01Z","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"m1","server":"chronicle","tool":"chronicle_command","arguments":{"command":"help"},"status":"completed","result":{"content":[{"type":"text","text":"commands list"}]}}}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:02Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"e2","input":"await tools.mcp__chronicle__chronicle_node_search({q:'PinData'})"}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:02Z","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"m2","server":"chronicle","tool":"chronicle_node_search","arguments":{"q":"PinData"},"status":"completed","result":{"content":[{"type":"text","text":"[{\"node_key\":\"code:provider:analytics:pin-data\",\"file_path\":\"apps/app/src/server/pin-data.ts\"},{\"node_key\":\"code:provider:analytics:other\",\"file_path\":\"apps/app/src/server/other.ts\"}]"}]}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:03Z","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"m3","server":"chronicle","tool":"chronicle_node_search","arguments":{"q":"loadPinData"},"status":"completed","result":{"content":[{"type":"text","text":"null"}]}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:04Z","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c1","command":["/bin/bash","-lc","cat apps/app/src/server/pin-data.ts"],"cwd":"file:///home/alex/personal/okeep/analytics","status":"completed"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:05Z","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f1","changes":{"/home/alex/personal/okeep/analytics/apps/app/src/server/pin-data.ts":{"type":"update"},"/home/alex/personal/okeep/analytics/apps/app/src/server/extra.ts":{"type":"update"}}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-1.jsonl"), []byte(codexSess1), 0o644); err != nil {
		t.Fatal(err)
	}

	// Codex session 2: only calls chronicle_command(help), 2 reads, then edits -> must NOT count as with_query!
	codexSess2 := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-16T11:00:00Z","payload":{"cwd":"/home/alex/personal/okeep"}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T11:00:01Z","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"h1","server":"chronicle","tool":"chronicle_command","arguments":{"command":"help"},"status":"completed","result":{"content":[{"type":"text","text":"ok"}]}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T11:00:02Z","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c2","command":["/bin/bash","-lc","cat a.ts"],"status":"completed"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T11:00:03Z","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c3","command":["/bin/bash","-lc","rg foo a.ts"],"status":"completed"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T11:00:04Z","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f2","changes":{"/home/alex/personal/okeep/a.ts":{"type":"update"}}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-2.jsonl"), []byte(codexSess2), 0o644); err != nil {
		t.Fatal(err)
	}

	// Antigravity session: quoted Path args + chronicle_node_search + read_file + edit_file.
	agySess := strings.Join([]string{
		`{"step_index":0,"source":"USER_INPUT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-16T12:00:00Z","content":"Active Workspaces:\n- /home/alex/personal/okeep\n"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-16T12:00:01Z","tool_calls":[{"name":"mcp_chronicle-pro_chronicle_node_search","args":{"q":"\"TimelinePlot\""}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-16T12:00:02Z","content":"Created At: 2026-12-16T12:00:02Z\nCompleted At: 2026-12-16T12:00:02Z\n[{\"node_key\":\"code:component:analytics:timeline\",\"file_path\":\"apps/app/src/components/timeline-plot.tsx\"}]"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-16T12:00:03Z","tool_calls":[{"name":"read_file","args":{"Path":"\"/home/alex/personal/okeep/analytics/apps/app/src/components/timeline-plot.tsx\""}},{"name":"edit_file","args":{"Path":"\"/home/alex/personal/okeep/analytics/apps/app/src/components/timeline-plot.tsx\""}}]}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-16T12:00:04Z","content":"ok"}`,
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-16T12:00:04Z","content":"ok"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(agyConv, "transcript.jsonl"), []byte(agySess), 0o644); err != nil {
		t.Fatal(err)
	}

	evPath := filepath.Join(tmp, "events.jsonl")
	rec := NewRecorder(evPath)
	rec.Record(Event{Kind: KindMCPCall, Client: "codex", CWD: "/home/alex/personal/okeep", Tool: "chronicle_command", Query: "help", DurationMs: 1})
	rec.Record(Event{Kind: KindMCPCall, Client: "codex", CWD: "/home/alex/personal/okeep", Tool: "chronicle_node_search", Query: "loadPinData", EmptyResult: true, DurationMs: 5})
	rec.Record(Event{Kind: KindMCPCall, Client: "codex", CWD: "/home/alex/personal/okeep", Tool: "chronicle_node_search", Query: "OrdersService", EmptyResult: true, DurationMs: 5})
	rec.Record(Event{Kind: KindFeedback, Client: "codex", CWD: "/home/alex/personal/okeep", Verdict: "accurate"})
	rec.Record(Event{Kind: KindFeedback, Client: "codex", CWD: "/home/alex/personal/okeep", Verdict: "inaccurate"})
	rec.Record(Event{Kind: KindFeedback, Client: "codex", CWD: "/home/alex/personal/okeep", Verdict: "useful"})

	rep, err := BuildReport(ReportOptions{
		FilePath:           evPath,
		Days:               7,
		ProjectFilter:      "okeep",
		IncludeTranscripts: true,
		ClaudeDir:          claudeDir,
		CodexDir:           filepath.Join(tmp, "codex"),
		AntigravityDirs:    []string{filepath.Join(tmp, "agy-brain")},
	})
	if err != nil {
		t.Fatal(err)
	}

	if rep.Live.HelpCalls != 1 || rep.Live.SymbolLikeMisses != 1 {
		t.Fatalf("unexpected live help/symbol counts: %+v", rep.Live)
	}
	if rep.Live.FeedbackAccurateRate == nil || *rep.Live.FeedbackAccurateRate != 0.5 {
		t.Fatalf("expected feedback accurate rate 0.5, got %v", rep.Live.FeedbackAccurateRate)
	}
	if rep.Live.FeedbackUsefulRate == nil || *rep.Live.FeedbackUsefulRate != 1.0 {
		t.Fatalf("expected feedback useful rate 1.0, got %v", rep.Live.FeedbackUsefulRate)
	}

	codex := rep.Transcripts.ByClient["codex"]
	if codex.TotalSessions != 2 || codex.ChronicleSessions != 2 || codex.ChronicleQuerySessions != 1 {
		t.Fatalf("unexpected codex sessions: %+v", codex)
	}
	if codex.ChronicleCalls != 4 || codex.ChronicleQueryCalls != 2 || codex.ChronicleEmptyCalls != 1 || codex.EditCalls != 2 {
		t.Fatalf("unexpected codex deduplicated counts: %+v", codex)
	}
	if codex.MedianExploreBeforeEditWith == nil || *codex.MedianExploreBeforeEditWith != 1.0 ||
		codex.MedianExploreBeforeEditNo == nil || *codex.MedianExploreBeforeEditNo != 2.0 {
		t.Fatalf("expected help-only session excluded from with_query median: with=%s no=%s", fmtOptFloat(codex.MedianExploreBeforeEditWith), fmtOptFloat(codex.MedianExploreBeforeEditNo))
	}
	if codex.PostHoc.EvaluatedSessions != 1 || codex.PostHoc.FilePrecision != 0.5 || codex.PostHoc.EditRecall != 0.5 {
		t.Fatalf("unexpected codex post-hoc accuracy: %+v", codex.PostHoc)
	}

	agy := rep.Transcripts.ByClient["antigravity"]
	if agy.TotalSessions != 1 || agy.ChronicleQuerySessions != 1 || agy.PostHoc.FilePrecision != 1.0 || agy.PostHoc.EditRecall != 1.0 {
		t.Fatalf("unexpected antigravity stats: %+v", agy)
	}

	txt := FormatReport(rep)
	for _, want := range []string{"help_calls=1", "Search misses looking like local code symbols: 1/2", "accurate=50.0%", "useful=100.0%", "Post-hoc file accuracy", "antigravity:"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("report missing %q:\n%s", want, txt)
		}
	}
}

func TestTranscriptEdgeCasesDeclinedBareNameSecretsAndSedInPlace(t *testing.T) {
	tmp := t.TempDir()
	codexDay := filepath.Join(tmp, "codex", "2026", "12", "17")
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}

	codexSess := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-17T00:10:00Z","payload":{"cwd":"/repo"}}`,
		// Non-chronicle McpToolCall must NOT suppress custom_tool_call(exec) chronicle queries.
		`{"type":"event_msg","timestamp":"2026-12-17T00:10:01Z","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"o1","server":"stripe","tool":"get_balance","arguments":{},"status":"completed"}}}`,
		`{"type":"response_item","timestamp":"2026-12-17T00:10:02Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"e1","input":"await tools.mcp__chronicle__chronicle_node_search({q:'token=supersecret999'})"}}`,
		`{"type":"response_item","timestamp":"2026-12-17T00:10:02Z","payload":{"type":"custom_tool_call_output","call_id":"e1","output":"[{\"file_path\":\"index.ts\"}]"}}`,
		// Declined/failed FileChange and CommandExecution must be ignored.
		`{"type":"event_msg","timestamp":"2026-12-17T00:10:03Z","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f_declined","status":"declined","changes":{"/repo/a.ts":{"type":"update"}}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-17T00:10:04Z","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c_failed","status":"failed","command":["/bin/bash","-lc","cat /repo/a.ts"]}}}`,
		// sed -i must classify as edit (no s/foo/bar/g path extracted), and /repo/sub/index.ts must NOT match bare index.ts.
		`{"type":"event_msg","timestamp":"2026-12-17T00:10:05Z","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c_sed","status":"completed","command":["/bin/bash","-lc","sed -i 's/foo/bar/g' sub/index.ts"]}}}`,
		`{"type":"event_msg","timestamp":"2026-12-17T00:10:06Z","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f_ok","status":"completed","changes":{"/repo/sub/index.ts":{"type":"update"}}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-edge.jsonl"), []byte(codexSess), 0o644); err != nil {
		t.Fatal(err)
	}

	// Secret redaction on query extraction across Claude/Antigravity/Codex helpers.
	evClaude := classifyClaudeTool("1", "mcp__chronicle__chronicle_node_search", map[string]any{"q": "Authorization: Bearer mysecrettoken123"}, time.Now())
	if strings.Contains(evClaude.Query, "mysecrettoken123") {
		t.Fatalf("claude transcript query leaked secret: %q", evClaude.Query)
	}

	ts := AnalyzeTranscripts(TranscriptOptions{
		ClaudeDir:       filepath.Join(tmp, "claude"),
		CodexDir:        filepath.Join(tmp, "codex"),
		AntigravityDirs: []string{},
		ProjectFilter:   "repo",
	})
	codex := ts.ByClient["codex"]
	if codex.ChronicleCalls != 1 || codex.ChronicleQueryCalls != 1 {
		t.Fatalf("non-chronicle McpToolCall suppressed exec chronicle call: %+v", codex)
	}
	if codex.ExploreCalls != 0 {
		t.Fatalf("declined CommandExecution or sed -i counted as explore: %+v", codex)
	}
	// Completed sed -i + completed FileChange = 2 edits (declined FileChange ignored).
	if codex.EditCalls != 2 {
		t.Fatalf("expected EditCalls=2 (ignored declined FileChange), got %+v", codex)
	}
	if codex.PostHoc.MatchedReadOrEditFiles != 0 || codex.PostHoc.MatchedEditFiles != 0 {
		t.Fatalf("bare filename index.ts must not suffix-match sub/index.ts: %+v", codex.PostHoc)
	}
}
