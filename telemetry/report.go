package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ReportOptions configures BuildReport.
type ReportOptions struct {
	FilePath           string
	Days               int
	ProjectFilter      string
	IncludeTranscripts bool
	ClaudeDir          string
	CodexDir           string
	AntigravityDirs    []string
}

// MissRecord groups repeated empty or errored queries recorded by MCP telemetry.
type MissRecord struct {
	Tool  string `json:"tool"`
	Query string `json:"query,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Count int    `json:"count"`
}

// FeedbackItem summarizes a recent accuracy or usefulness rating.
type FeedbackItem struct {
	TS      time.Time `json:"ts"`
	Verdict string    `json:"verdict"`
	Tool    string    `json:"tool,omitempty"`
	NodeKey string    `json:"node_key,omitempty"`
	Note    string    `json:"note,omitempty"`
}

// LiveSummary aggregates events recorded in ~/.chronicle/telemetry/events.jsonl.
type LiveSummary struct {
	EventsRead           int            `json:"events_read"`
	MCPCalls             int            `json:"mcp_calls"`
	HelpCalls            int            `json:"help_calls"`
	UniqueSessions       int            `json:"unique_sessions"`
	QueryCalls           int            `json:"query_calls"`
	QueryHits            int            `json:"query_hits"`
	QueryEmpty           int            `json:"query_empty"`
	QueryErrors          int            `json:"query_errors"`
	QueryStale           int            `json:"query_stale"`
	SymbolLikeMisses     int            `json:"symbol_like_misses"`
	InferredRetries      int            `json:"inferred_retries"`
	IncompleteCount      int            `json:"incomplete_count"`
	HitRate              float64        `json:"hit_rate"`
	EmptyRate            float64        `json:"empty_rate"`
	ErrorRate            float64        `json:"error_rate"`
	StaleRate            float64        `json:"stale_rate"`
	InferredRetryRate    float64        `json:"inferred_retry_rate"`
	P50Ms                int64          `json:"p50_ms"`
	P95Ms                int64          `json:"p95_ms"`
	ByClient             []NamedCount   `json:"by_client,omitempty"`
	ByServer             []NamedCount   `json:"by_server,omitempty"`
	ByMode               []NamedCount   `json:"by_mode,omitempty"`
	ByTool               []NamedCount   `json:"by_tool,omitempty"`
	HookFires            int            `json:"hook_fires"`
	HookNudged           int            `json:"hook_nudged"`
	HookRateLimited      int            `json:"hook_rate_limited"`
	HookByTool           []NamedCount   `json:"hook_by_tool,omitempty"`
	FeedbackCount        int            `json:"feedback_count"`
	FeedbackByVerdict    map[string]int `json:"feedback_by_verdict,omitempty"`
	FeedbackAccurateRate *float64       `json:"feedback_accurate_rate,omitempty"`
	FeedbackUsefulRate   *float64       `json:"feedback_useful_rate,omitempty"`
	RecentFeedback       []FeedbackItem `json:"recent_feedback,omitempty"`
	TopMisses            []MissRecord   `json:"top_misses,omitempty"`
}

// Report is the top-level payload returned by `telemetry report`.
type Report struct {
	GeneratedAt   time.Time          `json:"generated_at"`
	Since         time.Time          `json:"since"`
	Days          int                `json:"days"`
	ProjectFilter string             `json:"project_filter,omitempty"`
	FilePath      string             `json:"file_path"`
	Live          LiveSummary        `json:"live"`
	Transcripts   *TranscriptSummary `json:"transcripts,omitempty"`
}

// BuildReport reads live JSONL telemetry and optional local session transcripts
// to summarize Chronicle usage, accuracy, and usefulness.
func BuildReport(opts ReportOptions) (*Report, error) {
	days := opts.Days
	if days <= 0 {
		days = 30
	}
	path := strings.TrimSpace(opts.FilePath)
	if path == "" {
		path = DefaultPath()
	}
	since := time.Now().UTC().AddDate(0, 0, -days)

	events, err := readEvents(path, since, opts.ProjectFilter)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	rep := &Report{
		GeneratedAt:   time.Now().UTC(),
		Since:         since,
		Days:          days,
		ProjectFilter: opts.ProjectFilter,
		FilePath:      path,
		Live:          summarizeLive(events),
	}
	if opts.IncludeTranscripts {
		ts := AnalyzeTranscripts(TranscriptOptions{
			ClaudeDir:       opts.ClaudeDir,
			CodexDir:        opts.CodexDir,
			AntigravityDirs: opts.AntigravityDirs,
			Since:           since,
			ProjectFilter:   opts.ProjectFilter,
		})
		rep.Transcripts = &ts
	}
	return rep, nil
}

func readEvents(path string, since time.Time, projectFilter string) ([]Event, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	filter := strings.ToLower(strings.TrimSpace(projectFilter))
	var out []Event
	err = forEachLine(f, 4*1024*1024, func(line []byte) {
		var ev Event
		if json.Unmarshal(line, &ev) != nil {
			return
		}
		if !since.IsZero() && !ev.TS.IsZero() && ev.TS.Before(since) {
			return
		}
		if filter != "" && !matchesProjectFilter(ev, filter) {
			return
		}
		out = append(out, ev)
	})
	return out, err
}

func matchesProjectFilter(ev Event, filter string) bool {
	if strings.Contains(strings.ToLower(ev.CWD), filter) {
		return true
	}
	for _, r := range ev.Repos {
		if strings.Contains(strings.ToLower(r), filter) {
			return true
		}
	}
	return false
}

func summarizeLive(events []Event) LiveSummary {
	var ls LiveSummary
	ls.EventsRead = len(events)

	sessions := map[string]bool{}
	clients := map[string]int{}
	servers := map[string]int{}
	modes := map[string]int{}
	tools := map[string]int{}
	hookTools := map[string]int{}
	verdicts := map[string]int{}
	misses := map[string]*MissRecord{}
	var durations []int64

	for _, ev := range events {
		switch ev.Kind {
		case KindMCPCall:
			if ev.SessionID != "" {
				sessions[ev.SessionID] = true
			}
			ls.MCPCalls++
			if ev.Client != "" {
				clients[ev.Client]++
			}
			if ev.Server != "" {
				servers[ev.Server]++
			}
			if ev.Mode != "" {
				modes[ev.Mode]++
			}
			if ev.Tool != "" {
				tools[ev.Tool]++
			}
			if ev.DurationMs >= 0 {
				durations = append(durations, ev.DurationMs)
			}
			if ev.Incomplete != nil && *ev.Incomplete {
				ls.IncompleteCount++
			}
			if ev.InferredRetry {
				ls.InferredRetries++
			}
			if ev.Tool == "chronicle_command" && strings.EqualFold(strings.TrimSpace(ev.Query), "help") {
				ls.HelpCalls++
			}
			isQuery := isQueryToolName(ev.Tool) || ev.ResultCount != nil || ev.EmptyResult
			if isQuery {
				ls.QueryCalls++
				switch {
				case ev.IsError:
					ls.QueryErrors++
				case ev.EmptyResult:
					ls.QueryEmpty++
					if ev.Tool == "chronicle_node_search" && isSymbolLikeQuery(ev.Query) {
						ls.SymbolLikeMisses++
					}
				default:
					ls.QueryHits++
				}
				if ev.Freshness == "stale" || ev.Freshness == "unscanned" {
					ls.QueryStale++
				}
				if ev.IsError || ev.EmptyResult {
					repo := strings.Join(ev.Repos, ",")
					key := ev.Tool + "|" + ev.Query + "|" + repo
					if m, ok := misses[key]; ok {
						m.Count++
					} else {
						misses[key] = &MissRecord{Tool: ev.Tool, Query: ev.Query, Repo: repo, Count: 1}
					}
				}
			}
		case KindHookFire:
			ls.HookFires++
			if ev.HookNudged {
				ls.HookNudged++
			}
			if ev.HookRateLimit {
				ls.HookRateLimited++
			}
			if ev.Tool != "" {
				hookTools[ev.Tool]++
			}
		case KindFeedback:
			ls.FeedbackCount++
			if ev.Verdict != "" {
				verdicts[ev.Verdict]++
			}
			ls.RecentFeedback = append(ls.RecentFeedback, FeedbackItem{
				TS:      ev.TS,
				Verdict: ev.Verdict,
				Tool:    ev.TargetTool,
				NodeKey: ev.NodeKey,
				Note:    ev.Note,
			})
		}
	}

	ls.UniqueSessions = len(sessions)
	if ls.QueryCalls > 0 {
		ls.HitRate = float64(ls.QueryHits) / float64(ls.QueryCalls)
		ls.EmptyRate = float64(ls.QueryEmpty) / float64(ls.QueryCalls)
		ls.ErrorRate = float64(ls.QueryErrors) / float64(ls.QueryCalls)
		ls.StaleRate = float64(ls.QueryStale) / float64(ls.QueryCalls)
	}
	if ls.MCPCalls > 0 {
		ls.InferredRetryRate = float64(ls.InferredRetries) / float64(ls.MCPCalls)
	}
	ls.P50Ms, ls.P95Ms = durationPercentiles(durations)
	ls.ByClient = sortNamedCounts(clients, 10)
	ls.ByServer = sortNamedCounts(servers, 10)
	ls.ByMode = sortNamedCounts(modes, 10)
	ls.ByTool = sortNamedCounts(tools, 15)
	ls.HookByTool = sortNamedCounts(hookTools, 10)
	if len(verdicts) > 0 {
		ls.FeedbackByVerdict = verdicts
		accDenom := verdicts["accurate"] + verdicts["inaccurate"] + verdicts["incomplete"] + verdicts["stale"]
		if accDenom > 0 {
			r := float64(verdicts["accurate"]) / float64(accDenom)
			ls.FeedbackAccurateRate = &r
		}
		useDenom := verdicts["useful"] + verdicts["not_useful"]
		if useDenom > 0 {
			r := float64(verdicts["useful"]) / float64(useDenom)
			ls.FeedbackUsefulRate = &r
		}
	}

	if len(ls.RecentFeedback) > 10 {
		ls.RecentFeedback = ls.RecentFeedback[len(ls.RecentFeedback)-10:]
	}
	// Present newest feedback first.
	for i, j := 0, len(ls.RecentFeedback)-1; i < j; i, j = i+1, j-1 {
		ls.RecentFeedback[i], ls.RecentFeedback[j] = ls.RecentFeedback[j], ls.RecentFeedback[i]
	}

	for _, m := range misses {
		ls.TopMisses = append(ls.TopMisses, *m)
	}
	sort.Slice(ls.TopMisses, func(i, j int) bool {
		if ls.TopMisses[i].Count != ls.TopMisses[j].Count {
			return ls.TopMisses[i].Count > ls.TopMisses[j].Count
		}
		return ls.TopMisses[i].Tool < ls.TopMisses[j].Tool
	})
	if len(ls.TopMisses) > 10 {
		ls.TopMisses = ls.TopMisses[:10]
	}
	return ls
}

func durationPercentiles(vals []int64) (p50, p95 int64) {
	if len(vals) == 0 {
		return 0, 0
	}
	cp := append([]int64(nil), vals...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	p50 = cp[(len(cp)-1)*50/100]
	p95 = cp[(len(cp)-1)*95/100]
	return p50, p95
}

// FormatReport renders a concise human-readable usage, accuracy, and
// usefulness report.
func FormatReport(r *Report) string {
	var b strings.Builder
	scope := "all projects"
	if r.ProjectFilter != "" {
		scope = fmt.Sprintf("filter=%q", r.ProjectFilter)
	}
	fmt.Fprintf(&b, "Chronicle Telemetry Report (last %dd, %s)\n", r.Days, scope)
	fmt.Fprintf(&b, "Telemetry file: %s\n\n", r.FilePath)

	l := r.Live
	fmt.Fprintf(&b, "== Live MCP & Hook Telemetry ==\n")
	fmt.Fprintf(&b, "MCP calls: %d (sessions: %d, help_calls=%d) | p50=%dms p95=%dms | retries=%d (%.1f%%)\n",
		l.MCPCalls, l.UniqueSessions, l.HelpCalls, l.P50Ms, l.P95Ms, l.InferredRetries, l.InferredRetryRate*100)
	fmt.Fprintf(&b, "Query calls: %d | hit=%.1f%% (%d) | empty=%.1f%% (%d) | error=%.1f%% (%d) | stale/unscanned=%.1f%% (%d) | incomplete=%d\n",
		l.QueryCalls, l.HitRate*100, l.QueryHits, l.EmptyRate*100, l.QueryEmpty,
		l.ErrorRate*100, l.QueryErrors, l.StaleRate*100, l.QueryStale, l.IncompleteCount)
	if l.SymbolLikeMisses > 0 {
		fmt.Fprintf(&b, "Search misses looking like local code symbols: %d/%d empty\n", l.SymbolLikeMisses, l.QueryEmpty)
	}
	if len(l.ByClient) > 0 {
		fmt.Fprintf(&b, "By client: %s\n", formatNamedCounts(l.ByClient))
	}
	if len(l.ByMode) > 0 {
		fmt.Fprintf(&b, "By mode:   %s\n", formatNamedCounts(l.ByMode))
	}
	if len(l.ByTool) > 0 {
		fmt.Fprintf(&b, "Top tools: %s\n", formatNamedCounts(l.ByTool))
	}
	fmt.Fprintf(&b, "Hooks: fires=%d | nudged=%d | rate_limited=%d\n",
		l.HookFires, l.HookNudged, l.HookRateLimited)

	fmt.Fprintf(&b, "\n== Accuracy & Feedback ==\n")
	if l.FeedbackCount == 0 {
		fmt.Fprintf(&b, "Feedback events: 0 (use chronicle_feedback or `chronicle telemetry feedback`)\n")
	} else {
		fmt.Fprintf(&b, "Feedback events: %d (%v)", l.FeedbackCount, l.FeedbackByVerdict)
		if l.FeedbackAccurateRate != nil {
			fmt.Fprintf(&b, " | accurate=%.1f%%", *l.FeedbackAccurateRate*100)
		}
		if l.FeedbackUsefulRate != nil {
			fmt.Fprintf(&b, " | useful=%.1f%%", *l.FeedbackUsefulRate*100)
		}
		fmt.Fprintln(&b)
		for _, fb := range l.RecentFeedback {
			fmt.Fprintf(&b, "  - [%s] %s tool=%s node=%s %s\n",
				fb.TS.Format("2006-01-02 15:04"), fb.Verdict, fb.Tool, fb.NodeKey, fb.Note)
		}
	}

	if len(l.TopMisses) > 0 {
		fmt.Fprintf(&b, "\n== Top Live Missed / Errored Queries ==\n")
		for _, m := range l.TopMisses {
			fmt.Fprintf(&b, "  - %dx %s query=%q repo=%s\n", m.Count, m.Tool, m.Query, m.Repo)
		}
	}

	if r.Transcripts != nil {
		ts := r.Transcripts
		o := ts.Overall
		fmt.Fprintf(&b, "\n== Local LLM Session Transcripts (Adoption & Usefulness) ==\n")
		fmt.Fprintf(&b, "Overall: %d/%d sessions used Chronicle (adoption %.1f%%, real_queries %d/%d=%.1f%%) | chronicle_calls=%d (empty=%d err=%d) | fallback_to_grep=%d/%d (%.1f%%)\n",
			o.ChronicleSessions, o.TotalSessions, o.AdoptionRate*100,
			o.ChronicleQuerySessions, o.TotalSessions, o.QueryAdoptionRate*100,
			o.ChronicleCalls, o.ChronicleEmptyCalls, o.ChronicleErrorCalls,
			o.FallbackCount, o.ChronicleQueryCalls, o.FallbackRate*100)
		if o.PostHoc.EvaluatedSessions > 0 {
			ph := o.PostHoc
			fmt.Fprintf(&b, "Post-hoc file accuracy: session_hit=%.1f%% (%d/%d) | file_precision=%.1f%% (%d/%d) | edit_recall=%.1f%% (%d/%d across %d edit sessions)\n",
				ph.SessionHitRate*100, ph.SessionHitCount, ph.EvaluatedSessions,
				ph.FilePrecision*100, ph.MatchedReadOrEditFiles, ph.ReturnedFilesTotal,
				ph.EditRecall*100, ph.MatchedEditFiles, ph.EditedFilesTotal, ph.EditEvalSessions)
		}
		note := ""
		if len(ts.ByClient) > 1 {
			note = " [cross-client; compare within each client below]"
		}
		fmt.Fprintf(&b, "Explore before first Edit (median): with_query=%s (n=%d) vs without_query=%s (n=%d)%s\n",
			fmtOptFloat(o.MedianExploreBeforeEditWith), o.EditSessionsWith,
			fmtOptFloat(o.MedianExploreBeforeEditNo), o.EditSessionsWithout, note)

		var clients []string
		for c := range ts.ByClient {
			clients = append(clients, c)
		}
		sort.Strings(clients)
		for _, c := range clients {
			cs := ts.ByClient[c]
			fmt.Fprintf(&b, "  %s: %d/%d sessions (%.1f%%, queries %d/%d=%.1f%%) | calls=%d empty=%d fallback=%.1f%% | median_explore_before_edit: with=%s(n=%d) no=%s(n=%d)\n",
				c, cs.ChronicleSessions, cs.TotalSessions, cs.AdoptionRate*100,
				cs.ChronicleQuerySessions, cs.TotalSessions, cs.QueryAdoptionRate*100,
				cs.ChronicleCalls, cs.ChronicleEmptyCalls, cs.FallbackRate*100,
				fmtOptFloat(cs.MedianExploreBeforeEditWith), cs.EditSessionsWith,
				fmtOptFloat(cs.MedianExploreBeforeEditNo), cs.EditSessionsWithout)
			if cs.PostHoc.EvaluatedSessions > 0 {
				ph := cs.PostHoc
				fmt.Fprintf(&b, "    post_hoc: session_hit=%.1f%% (%d/%d) | file_precision=%.1f%% (%d/%d) | edit_recall=%.1f%% (%d/%d across %d edit sessions)\n",
					ph.SessionHitRate*100, ph.SessionHitCount, ph.EvaluatedSessions,
					ph.FilePrecision*100, ph.MatchedReadOrEditFiles, ph.ReturnedFilesTotal,
					ph.EditRecall*100, ph.MatchedEditFiles, ph.EditedFilesTotal, ph.EditEvalSessions)
			}
		}
		if len(ts.TopTools) > 0 {
			fmt.Fprintf(&b, "Transcript top tools: %s\n", formatNamedCounts(ts.TopTools))
		}
		if len(ts.TopMissedQueries) > 0 {
			fmt.Fprintf(&b, "Transcript missed / fallback queries:\n")
			for _, m := range ts.TopMissedQueries {
				fmt.Fprintf(&b, "  - %dx [%s] %s query=%q\n", m.Count, m.Client, m.Tool, m.Query)
			}
		}
	}
	return b.String()
}

func formatNamedCounts(items []NamedCount) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = fmt.Sprintf("%s=%d", it.Name, it.Count)
	}
	return strings.Join(parts, ", ")
}

func fmtOptFloat(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f", *p)
}

var (
	camelIdentRE  = regexp.MustCompile(`^[a-z][A-Za-z0-9]*[A-Z][A-Za-z0-9]*$`)
	pascalIdentRE = regexp.MustCompile(`^[A-Z][a-z0-9]+(?:[A-Z][A-Za-z0-9]*)+$`)
	snakeIdentRE  = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)
)

func isSymbolLikeQuery(q string) bool {
	q = strings.TrimSpace(q)
	if q == "" || strings.ContainsAny(q, " \t/:.-") {
		return false
	}
	if camelIdentRE.MatchString(q) || snakeIdentRE.MatchString(q) {
		return true
	}
	if pascalIdentRE.MatchString(q) {
		low := strings.ToLower(q)
		for _, suf := range []string{"service", "controller", "repository", "model", "topic", "router", "handler", "endpoint", "gateway"} {
			if strings.HasSuffix(low, suf) {
				return false
			}
		}
		return true
	}
	return false
}
