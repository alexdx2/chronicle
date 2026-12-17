package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// TranscriptOptions configures offline inspection of Claude Code, Codex,
// and Antigravity session JSONL logs.
type TranscriptOptions struct {
	ClaudeDir       string
	CodexDir        string
	AntigravityDirs []string
	Since           time.Time
	ProjectFilter   string
}

// PostHocAccuracy measures how often files returned by Chronicle MCP queries
// match files subsequently read or edited in the same coding session.
type PostHocAccuracy struct {
	EvaluatedSessions      int     `json:"evaluated_sessions"`
	EditEvalSessions       int     `json:"edit_eval_sessions"`
	SessionHitCount        int     `json:"session_hit_count"`
	SessionHitRate         float64 `json:"session_hit_rate"`
	ReturnedFilesTotal     int     `json:"returned_files_total"`
	MatchedReadOrEditFiles int     `json:"matched_read_or_edit_files"`
	FilePrecision          float64 `json:"file_precision"`
	EditedFilesTotal       int     `json:"edited_files_total"`
	MatchedEditFiles       int     `json:"matched_edit_files"`
	EditRecall             float64 `json:"edit_recall"`
}

// ClientTranscriptStats summarizes adoption, fallback, post-hoc accuracy, and
// efficiency metrics for one AI client (e.g. "claude-code", "codex", "antigravity").
type ClientTranscriptStats struct {
	Client                      string          `json:"client"`
	TotalSessions               int             `json:"total_sessions"`
	ChronicleSessions           int             `json:"chronicle_sessions"`
	AdoptionRate                float64         `json:"adoption_rate"`
	ChronicleQuerySessions      int             `json:"chronicle_query_sessions"`
	QueryAdoptionRate           float64         `json:"query_adoption_rate"`
	ChronicleCalls              int             `json:"chronicle_calls"`
	ChronicleQueryCalls         int             `json:"chronicle_query_calls"`
	ChronicleEmptyCalls         int             `json:"chronicle_empty_calls"`
	ChronicleErrorCalls         int             `json:"chronicle_error_calls"`
	ExploreCalls                int             `json:"explore_calls"`
	EditCalls                   int             `json:"edit_calls"`
	FallbackCount               int             `json:"fallback_count"`
	FallbackRate                float64         `json:"fallback_rate"`
	MedianExploreBeforeEditWith *float64        `json:"median_explore_before_edit_with_chronicle,omitempty"`
	MedianExploreBeforeEditNo   *float64        `json:"median_explore_before_edit_without_chronicle,omitempty"`
	EditSessionsWith            int             `json:"edit_sessions_with_chronicle"`
	EditSessionsWithout         int             `json:"edit_sessions_without_chronicle"`
	PostHoc                     PostHocAccuracy `json:"post_hoc_accuracy"`
}

// TranscriptMiss records a Chronicle query seen in session transcripts that
// returned empty/error or triggered a follow-up grep.
type TranscriptMiss struct {
	Client string `json:"client"`
	Tool   string `json:"tool"`
	Query  string `json:"query,omitempty"`
	Count  int    `json:"count"`
}

// TranscriptSummary aggregates metrics across all analyzed clients.
type TranscriptSummary struct {
	Overall          ClientTranscriptStats            `json:"overall"`
	ByClient         map[string]ClientTranscriptStats `json:"by_client,omitempty"`
	TopTools         []NamedCount                     `json:"top_tools,omitempty"`
	TopMissedQueries []TranscriptMiss                 `json:"top_missed_queries,omitempty"`
}

// NamedCount is a sorted frequency item used in telemetry reports.
type NamedCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type toolOpKind string

const (
	opChronicle toolOpKind = "chronicle"
	opExplore   toolOpKind = "explore"
	opEdit      toolOpKind = "edit"
	opOther     toolOpKind = "other"
)

type codexEventSource uint8

const (
	srcCodexRespDirect codexEventSource = iota
	srcCodexRespMCP
	srcCodexRespCmd
	srcCodexRespEdit
	srcCodexExecChronicle
	srcCodexExecExplore
	srcCodexExecEdit
	srcCodexItemMCP
	srcCodexItemCmd
	srcCodexItemEdit
)

type sessionToolEvent struct {
	ID            string
	Kind          toolOpKind
	IsGrep        bool
	ToolName      string
	Query         string
	IsQuery       bool
	IsError       bool
	Empty         bool
	TS            time.Time
	ReturnedFiles []string
	TargetFiles   []string
	codexSrc      codexEventSource
}

type parsedSession struct {
	Client  string
	CWD     string
	Project string
	Events  []sessionToolEvent
}

// AnalyzeTranscripts parses local Claude Code, Codex, and Antigravity JSONL
// session logs to measure adoption rate, grep fallback rate, empty/error
// responses, post-hoc file precision/recall, and exploration calls before edit.
func AnalyzeTranscripts(opts TranscriptOptions) TranscriptSummary {
	if opts.ClaudeDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			opts.ClaudeDir = filepath.Join(home, ".claude", "projects")
		}
	}
	if opts.CodexDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			opts.CodexDir = filepath.Join(home, ".codex", "sessions")
		}
	}
	agyDirs := opts.AntigravityDirs
	if agyDirs == nil {
		agyDirs = defaultAntigravityDirs()
	}

	var sessions []parsedSession
	if opts.ClaudeDir != "" {
		sessions = append(sessions, scanClaudeTranscripts(opts.ClaudeDir, opts.Since)...)
	}
	if opts.CodexDir != "" {
		sessions = append(sessions, scanCodexTranscripts(opts.CodexDir, opts.Since)...)
	}
	for _, adir := range agyDirs {
		if adir != "" {
			sessions = append(sessions, scanAntigravityTranscripts(adir, opts.Since)...)
		}
	}

	filter := strings.ToLower(strings.TrimSpace(opts.ProjectFilter))
	toolFreq := map[string]int{}
	missFreq := map[string]*TranscriptMiss{}

	perClient := map[string]*clientAccum{}
	overall := &clientAccum{}

	for _, sess := range sessions {
		if filter != "" {
			if !strings.Contains(strings.ToLower(sess.CWD), filter) &&
				!strings.Contains(strings.ToLower(sess.Project), filter) {
				continue
			}
		}
		if len(sess.Events) == 0 {
			continue
		}
		acc := perClient[sess.Client]
		if acc == nil {
			acc = &clientAccum{}
			perClient[sess.Client] = acc
		}
		foldSession(sess, overall, toolFreq, missFreq)
		foldSession(sess, acc, nil, nil)
	}

	sum := TranscriptSummary{
		Overall:  overall.finalize("all"),
		ByClient: map[string]ClientTranscriptStats{},
	}
	for c, acc := range perClient {
		sum.ByClient[c] = acc.finalize(c)
	}
	sum.TopTools = sortNamedCounts(toolFreq, 15)
	for _, m := range missFreq {
		sum.TopMissedQueries = append(sum.TopMissedQueries, *m)
	}
	sort.Slice(sum.TopMissedQueries, func(i, j int) bool {
		if sum.TopMissedQueries[i].Count != sum.TopMissedQueries[j].Count {
			return sum.TopMissedQueries[i].Count > sum.TopMissedQueries[j].Count
		}
		return sum.TopMissedQueries[i].Tool < sum.TopMissedQueries[j].Tool
	})
	if len(sum.TopMissedQueries) > 10 {
		sum.TopMissedQueries = sum.TopMissedQueries[:10]
	}
	return sum
}

func defaultAntigravityDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var dirs []string
	if matches, err := filepath.Glob(filepath.Join(home, ".t3", "userdata", "providers", "antigravity", "*", "antigravity-acp", "brain")); err == nil {
		dirs = append(dirs, matches...)
	}
	legacy := filepath.Join(home, ".gemini", "antigravity", "brain")
	if info, err := os.Stat(legacy); err == nil && info.IsDir() {
		dirs = append(dirs, legacy)
	}
	return dirs
}

type clientAccum struct {
	totalSessions          int
	chronicleSessions      int
	chronicleQuerySessions int
	chronicleCalls         int
	chronicleQueryCalls    int
	chronicleEmptyCalls    int
	chronicleErrorCalls    int
	exploreCalls           int
	editCalls              int
	fallbackCount          int
	exploreBeforeWith      []int
	exploreBeforeNo        []int

	postHocEvalSessions  int
	postHocEditSessions  int
	postHocSessionHits   int
	postHocReturnedTotal int
	postHocMatchedFiles  int
	postHocEditedTotal   int
	postHocMatchedEdits  int
}

func (a *clientAccum) finalize(client string) ClientTranscriptStats {
	st := ClientTranscriptStats{
		Client:                 client,
		TotalSessions:          a.totalSessions,
		ChronicleSessions:      a.chronicleSessions,
		ChronicleQuerySessions: a.chronicleQuerySessions,
		ChronicleCalls:         a.chronicleCalls,
		ChronicleQueryCalls:    a.chronicleQueryCalls,
		ChronicleEmptyCalls:    a.chronicleEmptyCalls,
		ChronicleErrorCalls:    a.chronicleErrorCalls,
		ExploreCalls:           a.exploreCalls,
		EditCalls:              a.editCalls,
		FallbackCount:          a.fallbackCount,
		EditSessionsWith:       len(a.exploreBeforeWith),
		EditSessionsWithout:    len(a.exploreBeforeNo),
		PostHoc: PostHocAccuracy{
			EvaluatedSessions:      a.postHocEvalSessions,
			EditEvalSessions:       a.postHocEditSessions,
			SessionHitCount:        a.postHocSessionHits,
			ReturnedFilesTotal:     a.postHocReturnedTotal,
			MatchedReadOrEditFiles: a.postHocMatchedFiles,
			EditedFilesTotal:       a.postHocEditedTotal,
			MatchedEditFiles:       a.postHocMatchedEdits,
		},
	}
	if a.totalSessions > 0 {
		st.AdoptionRate = float64(a.chronicleSessions) / float64(a.totalSessions)
		st.QueryAdoptionRate = float64(a.chronicleQuerySessions) / float64(a.totalSessions)
	}
	if a.chronicleQueryCalls > 0 {
		st.FallbackRate = float64(a.fallbackCount) / float64(a.chronicleQueryCalls)
	}
	if m, ok := medianInts(a.exploreBeforeWith); ok {
		st.MedianExploreBeforeEditWith = &m
	}
	if m, ok := medianInts(a.exploreBeforeNo); ok {
		st.MedianExploreBeforeEditNo = &m
	}
	if st.PostHoc.EvaluatedSessions > 0 {
		st.PostHoc.SessionHitRate = float64(st.PostHoc.SessionHitCount) / float64(st.PostHoc.EvaluatedSessions)
	}
	if st.PostHoc.ReturnedFilesTotal > 0 {
		st.PostHoc.FilePrecision = float64(st.PostHoc.MatchedReadOrEditFiles) / float64(st.PostHoc.ReturnedFilesTotal)
	}
	if st.PostHoc.EditedFilesTotal > 0 {
		st.PostHoc.EditRecall = float64(st.PostHoc.MatchedEditFiles) / float64(st.PostHoc.EditedFilesTotal)
	}
	return st
}

func foldSession(sess parsedSession, acc *clientAccum, toolFreq map[string]int, missFreq map[string]*TranscriptMiss) {
	acc.totalSessions++
	usedChronicle := false
	usedQuery := false
	usedQueryBeforeEdit := false
	exploreBeforeFirstEdit := 0
	sawEdit := false

	returnedSet := map[string]bool{}
	var returnedList []string
	hasReturned := false
	touchedSet := map[string]bool{}
	var touchedList []string
	editedSet := map[string]bool{}
	var editedList []string

	for i, ev := range sess.Events {
		switch ev.Kind {
		case opChronicle:
			usedChronicle = true
			acc.chronicleCalls++
			if toolFreq != nil {
				toolFreq[ev.ToolName]++
			}
			if ev.IsError {
				acc.chronicleErrorCalls++
			} else if ev.Empty {
				acc.chronicleEmptyCalls++
			}
			if ev.IsQuery {
				usedQuery = true
				if !sawEdit {
					usedQueryBeforeEdit = true
				}
				acc.chronicleQueryCalls++
				for _, rf := range ev.ReturnedFiles {
					norm := normalizeTrackedPath(rf, sess.CWD)
					if norm != "" && !returnedSet[norm] {
						returnedSet[norm] = true
						returnedList = append(returnedList, norm)
						hasReturned = true
					}
				}
				fellBack := hasGrepFallback(sess.Events, i)
				if fellBack {
					acc.fallbackCount++
				}
				if missFreq != nil && (ev.Empty || ev.IsError || fellBack) {
					key := sess.Client + "|" + ev.ToolName + "|" + ev.Query
					if m, ok := missFreq[key]; ok {
						m.Count++
					} else {
						missFreq[key] = &TranscriptMiss{
							Client: sess.Client,
							Tool:   ev.ToolName,
							Query:  ev.Query,
							Count:  1,
						}
					}
				}
			}
		case opExplore:
			acc.exploreCalls++
			if !sawEdit {
				exploreBeforeFirstEdit++
			}
			if hasReturned {
				for _, tf := range ev.TargetFiles {
					norm := normalizeTrackedPath(tf, sess.CWD)
					if norm != "" && !touchedSet[norm] {
						touchedSet[norm] = true
						touchedList = append(touchedList, norm)
					}
				}
			}
		case opEdit:
			acc.editCalls++
			sawEdit = true
			if hasReturned {
				for _, tf := range ev.TargetFiles {
					norm := normalizeTrackedPath(tf, sess.CWD)
					if norm == "" {
						continue
					}
					if !touchedSet[norm] {
						touchedSet[norm] = true
						touchedList = append(touchedList, norm)
					}
					if !editedSet[norm] {
						editedSet[norm] = true
						editedList = append(editedList, norm)
					}
				}
			}
		}
	}
	if usedChronicle {
		acc.chronicleSessions++
	}
	if usedQuery {
		acc.chronicleQuerySessions++
	}
	if sawEdit {
		if usedQueryBeforeEdit {
			acc.exploreBeforeWith = append(acc.exploreBeforeWith, exploreBeforeFirstEdit)
		} else {
			acc.exploreBeforeNo = append(acc.exploreBeforeNo, exploreBeforeFirstEdit)
		}
	}

	if len(returnedList) > 0 && len(touchedList) > 0 {
		acc.postHocEvalSessions++
		matchedReturned := 0
		for _, rf := range returnedList {
			for _, tf := range touchedList {
				if pathsMatch(rf, tf) {
					matchedReturned++
					break
				}
			}
		}
		if matchedReturned > 0 {
			acc.postHocSessionHits++
		}
		acc.postHocReturnedTotal += len(returnedList)
		acc.postHocMatchedFiles += matchedReturned

		if len(editedList) > 0 {
			acc.postHocEditSessions++
			matchedEdits := 0
			for _, ed := range editedList {
				for _, rf := range returnedList {
					if pathsMatch(rf, ed) {
						matchedEdits++
						break
					}
				}
			}
			acc.postHocEditedTotal += len(editedList)
			acc.postHocMatchedEdits += matchedEdits
		}
	}
}

func hasGrepFallback(events []sessionToolEvent, idx int) bool {
	baseTS := events[idx].TS
	baseID := events[idx].ID
	steps := 0
	for j := idx + 1; j < len(events) && steps < 4; j++ {
		next := events[j]
		if baseID != "" && next.ID == baseID {
			continue // events parsed from the same multi-statement exec call
		}
		if next.Kind == opChronicle {
			steps++
			continue
		}
		if next.Kind == opEdit {
			return false
		}
		if next.Kind == opExplore {
			steps++
			if !baseTS.IsZero() && !next.TS.IsZero() && next.TS.Sub(baseTS) > 60*time.Second {
				return false
			}
			if next.IsGrep {
				return true
			}
		}
	}
	return false
}

// --- Claude Code transcripts -------------------------------------------------

func scanClaudeTranscripts(root string, since time.Time) []parsedSession {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []parsedSession
	for _, proj := range entries {
		if !proj.IsDir() {
			continue
		}
		projPath := filepath.Join(root, proj.Name())
		files, err := os.ReadDir(projPath)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			if !since.IsZero() && info.ModTime().Before(since) {
				continue
			}
			if sess, ok := parseClaudeSessionFile(filepath.Join(projPath, f.Name()), proj.Name()); ok {
				out = append(out, sess)
			}
		}
	}
	return out
}

func parseClaudeSessionFile(path, projDir string) (parsedSession, bool) {
	f, err := os.Open(path)
	if err != nil {
		return parsedSession{}, false
	}
	defer f.Close()

	sess := parsedSession{Client: "claude-code", Project: projDir}
	indexByID := map[string]int{}

	_ = forEachLine(f, 16*1024*1024, func(line []byte) {
		hasTool := bytes.Contains(line, []byte(`"tool_use"`)) || bytes.Contains(line, []byte(`"tool_result"`))
		if !hasTool && (sess.CWD != "" || !bytes.Contains(line, []byte(`"cwd"`))) {
			return
		}
		var row struct {
			Type      string `json:"type"`
			CWD       string `json:"cwd"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		if row.CWD != "" && sess.CWD == "" {
			sess.CWD = row.CWD
		}
		if len(row.Message.Content) == 0 || row.Message.Content[0] != '[' {
			return
		}
		var blocks []struct {
			Type      string         `json:"type"`
			ID        string         `json:"id"`
			Name      string         `json:"name"`
			Input     map[string]any `json:"input"`
			ToolUseID string         `json:"tool_use_id"`
			IsError   bool           `json:"is_error"`
			Content   any            `json:"content"`
		}
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			return
		}
		ts, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				ev := classifyClaudeTool(b.ID, b.Name, b.Input, ts)
				if b.ID != "" {
					indexByID[b.ID] = len(sess.Events)
				}
				sess.Events = append(sess.Events, ev)
			case "tool_result":
				if idx, ok := indexByID[b.ToolUseID]; ok {
					sess.Events[idx].IsError = b.IsError
					if !b.IsError {
						if txt, ok := toolResultText(b.Content); ok {
							sess.Events[idx].Empty = isEmptyToolResult(txt)
							if sess.Events[idx].Kind == opChronicle && sess.Events[idx].IsQuery {
								sess.Events[idx].ReturnedFiles = extractCodeFilePaths(txt)
							}
						}
					}
				}
			}
		}
	})
	return sess, len(sess.Events) > 0
}

func classifyClaudeTool(id, name string, input map[string]any, ts time.Time) sessionToolEvent {
	ev := sessionToolEvent{
		ID:       id,
		ToolName: stripMCPPrefix(name),
		TS:       ts,
	}
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "chronicle"):
		ev.Kind = opChronicle
		ev.ToolName = stripMCPPrefix(name)
		ev.IsQuery = isQueryToolName(ev.ToolName)
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(ev.ToolName, input)), 160)
	case name == "Read":
		ev.Kind = opExplore
		if fp := firstNonEmptyArg(input, "file_path", "path"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(name, input)), 160)
	case name == "Grep" || name == "Glob":
		ev.Kind = opExplore
		ev.IsGrep = true
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(name, input)), 160)
	case name == "Bash":
		cmd := strArg(input, "command")
		switch {
		case codexShellGrepRE.MatchString(cmd):
			ev.Kind = opExplore
			ev.IsGrep = true
		case sedInPlaceRE.MatchString(cmd):
			ev.Kind = opEdit
		case codexShellReadRE.MatchString(cmd):
			ev.Kind = opExplore
			ev.TargetFiles = extractCommandFilePaths(cmd)
		default:
			ev.Kind = opOther
		}
	case name == "Edit" || name == "MultiEdit" || name == "Write" || name == "NotebookEdit":
		ev.Kind = opEdit
		if fp := firstNonEmptyArg(input, "file_path", "notebook_path", "path"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
	default:
		ev.Kind = opOther
	}
	return ev
}

// --- Codex transcripts -------------------------------------------------------

var (
	codexChronicleExecRE     = regexp.MustCompile(`tools\.(mcp__chronicle[a-zA-Z0-9_-]*)\s*\(`)
	codexChronicleExecCallRE = regexp.MustCompile(`tools\.mcp__chronicle[a-zA-Z0-9_-]*\s*\([^)]*\)`)
	codexShellGrepRE         = regexp.MustCompile(`tools\.(?:grep|glob|search_files)\s*\(|(?:^|[;\n|&\x60"'(\[]\s*)(?:rg|grep)\s+|(?:^|[;\n|&\x60"'(\[]\s*)find\s+[./~"$-]`)
	codexShellReadRE         = regexp.MustCompile(`tools\.(?:read_file|list_dir|view_file)\s*\(|(?:^|[;\n|&\x60"'(\[]\s*)(?:cat|sed|head|tail)\s+`)
	sedInPlaceRE             = regexp.MustCompile(`(?:^|[;\n|&\x60"'(\[]\s*)sed\s+(?:-[^\s]*i|--in-place)\b`)
	codexShellEditRE         = regexp.MustCompile(`apply_patch|tools\.(?:edit_file|write_file)\s*\(`)
)

func scanCodexTranscripts(root string, since time.Time) []parsedSession {
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if !since.IsZero() && info.ModTime().Before(since) {
			return nil
		}
		files = append(files, p)
		return nil
	})

	var out []parsedSession
	for _, f := range files {
		if sess, ok := parseCodexSessionFile(f); ok {
			out = append(out, sess)
		}
	}
	return out
}

func parseCodexSessionFile(path string) (parsedSession, bool) {
	f, err := os.Open(path)
	if err != nil {
		return parsedSession{}, false
	}
	defer f.Close()

	sess := parsedSession{Client: "codex"}
	indexByCall := map[string]int{}
	var allEvents []sessionToolEvent
	var hasItemMCP, hasItemCmd, hasItemEdit bool

	setSessionCWD := func(raw string) {
		raw = strings.TrimSpace(raw)
		raw = strings.TrimPrefix(raw, "file://")
		if raw != "" && sess.CWD == "" {
			sess.CWD = raw
			sess.Project = filepath.Base(raw)
		}
	}

	_ = forEachLine(f, 16*1024*1024, func(line []byte) {
		isItemCompleted := bytes.Contains(line, []byte(`"event_msg"`)) && bytes.Contains(line, []byte(`"item_completed"`))
		isResp := bytes.Contains(line, []byte(`"function_call`)) ||
			bytes.Contains(line, []byte(`"mcp_tool_call`)) ||
			bytes.Contains(line, []byte(`"custom_tool_call`))
		if !isItemCompleted && !isResp && !bytes.Contains(line, []byte(`"session_meta"`)) {
			return
		}
		var row struct {
			Type      string          `json:"type"`
			Timestamp string          `json:"timestamp"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil || len(row.Payload) == 0 {
			return
		}
		ts, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
		switch row.Type {
		case "session_meta":
			var meta struct {
				CWD string `json:"cwd"`
			}
			if json.Unmarshal(row.Payload, &meta) == nil {
				setSessionCWD(meta.CWD)
			}
		case "response_item":
			var item struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				CallID    string `json:"call_id"`
				Arguments string `json:"arguments"`
				Input     string `json:"input"`
				Output    any    `json:"output"`
			}
			if json.Unmarshal(row.Payload, &item) != nil {
				return
			}
			switch item.Type {
			case "function_call", "mcp_tool_call":
				var args map[string]any
				_ = json.Unmarshal([]byte(item.Arguments), &args)
				ev := classifyCodexTool(item.CallID, item.Name, args, ts)
				if item.Type == "mcp_tool_call" && ev.Kind == opChronicle {
					ev.codexSrc = srcCodexRespMCP
				} else if ev.Kind == opEdit && (strings.Contains(strings.ToLower(item.Name), "apply_patch") || item.Name == "apply_patch") {
					ev.codexSrc = srcCodexRespEdit
					if len(ev.TargetFiles) == 0 {
						ev.TargetFiles = parseApplyPatchFiles(item.Arguments)
					}
				}
				if item.CallID != "" {
					indexByCall[item.CallID] = len(allEvents)
				}
				allEvents = append(allEvents, ev)
			case "function_call_output", "mcp_tool_call_output", "custom_tool_call_output":
				if idx, ok := indexByCall[item.CallID]; ok {
					if txt, ok := extractCodexOutputText(item.Output); ok {
						allEvents[idx].Empty = isEmptyToolResult(txt)
						if allEvents[idx].Kind == opChronicle && allEvents[idx].IsQuery {
							allEvents[idx].ReturnedFiles = extractCodeFilePaths(txt)
						}
					}
				}
			case "custom_tool_call":
				if item.Name == "exec" && item.Input != "" {
					evs := classifyCodexExec(item.CallID, item.Input, ts)
					if item.CallID != "" && len(evs) > 0 && evs[0].Kind == opChronicle {
						indexByCall[item.CallID] = len(allEvents)
					}
					allEvents = append(allEvents, evs...)
				} else if item.Name == "apply_patch" && item.Input != "" {
					allEvents = append(allEvents, sessionToolEvent{
						ID:          item.CallID,
						Kind:        opEdit,
						ToolName:    "apply_patch",
						TS:          ts,
						TargetFiles: parseApplyPatchFiles(item.Input),
						codexSrc:    srcCodexRespEdit,
					})
				} else if item.Name != "" {
					ev := classifyCodexTool(item.CallID, item.Name, nil, ts)
					allEvents = append(allEvents, ev)
				}
			}
		case "event_msg":
			var msg struct {
				Type string `json:"type"`
				Item struct {
					Type      string         `json:"type"`
					ID        string         `json:"id"`
					Server    string         `json:"server"`
					Tool      string         `json:"tool"`
					Arguments map[string]any `json:"arguments"`
					Status    string         `json:"status"`
					Result    any            `json:"result"`
					Error     any            `json:"error"`
					Command   []string       `json:"command"`
					CWD       string         `json:"cwd"`
					Changes   map[string]any `json:"changes"`
				} `json:"item"`
			}
			if json.Unmarshal(row.Payload, &msg) != nil || msg.Type != "item_completed" {
				return
			}
			it := msg.Item
			setSessionCWD(it.CWD)
			switch it.Type {
			case "McpToolCall":
				combined := strings.ToLower(it.Server + " " + it.Tool)
				if !strings.Contains(combined, "chronicle") {
					return
				}
				hasItemMCP = true
				tname := stripMCPPrefix(it.Tool)
				ev := sessionToolEvent{
					ID:       it.ID,
					Kind:     opChronicle,
					ToolName: tname,
					IsQuery:  isQueryToolName(tname),
					Query:    truncateRunes(redactSecrets(ExtractQuery(tname, it.Arguments)), 160),
					IsError:  (it.Status != "" && it.Status != "completed") || it.Error != nil,
					TS:       ts,
					codexSrc: srcCodexItemMCP,
				}
				if !ev.IsError {
					if r, ok := it.Result.(map[string]any); ok {
						if txt, ok := toolResultText(r["content"]); ok {
							ev.Empty = isEmptyToolResult(txt)
							if ev.IsQuery {
								ev.ReturnedFiles = extractCodeFilePaths(txt)
							}
						}
					}
				}
				allEvents = append(allEvents, ev)
			case "FileChange":
				hasItemEdit = true
				if it.Status != "" && it.Status != "completed" {
					return
				}
				files := make([]string, 0, len(it.Changes))
				for fp := range it.Changes {
					if fp != "" {
						files = append(files, fp)
					}
				}
				sort.Strings(files)
				allEvents = append(allEvents, sessionToolEvent{
					ID:          it.ID,
					Kind:        opEdit,
					ToolName:    "FileChange",
					TS:          ts,
					TargetFiles: files,
					codexSrc:    srcCodexItemEdit,
				})
			case "CommandExecution":
				hasItemCmd = true
				if it.Status != "" && it.Status != "completed" {
					return
				}
				cmd := extractCodexCommandString(it.Command)
				ev := classifyCodexShellCmd(it.ID, "CommandExecution", cmd, ts)
				ev.codexSrc = srcCodexItemCmd
				allEvents = append(allEvents, ev)
			}
		}
	})

	sess.Events = make([]sessionToolEvent, 0, len(allEvents))
	for _, ev := range allEvents {
		switch ev.codexSrc {
		case srcCodexExecChronicle, srcCodexRespMCP:
			if hasItemMCP {
				continue
			}
		case srcCodexExecExplore, srcCodexRespCmd:
			if hasItemCmd {
				continue
			}
		case srcCodexExecEdit, srcCodexRespEdit:
			if hasItemEdit {
				continue
			}
		}
		sess.Events = append(sess.Events, ev)
	}
	return sess, len(sess.Events) > 0
}

func extractCodexCommandString(parts []string) string {
	if len(parts) >= 3 && (parts[1] == "-c" || parts[1] == "-lc") {
		return strings.Join(parts[2:], " ")
	}
	return strings.Join(parts, " ")
}

func extractCodexOutputText(out any) (string, bool) {
	if arr, ok := out.([]any); ok {
		var parts []string
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					trimmed := strings.TrimSpace(t)
					if strings.HasPrefix(trimmed, "Script completed\n") && strings.HasSuffix(trimmed, "Output:") {
						continue
					}
					parts = append(parts, t)
				}
			}
		}
		if len(parts) > 0 {
			return parts[0], true
		}
	}
	return toolResultText(out)
}

func classifyCodexTool(id, name string, args map[string]any, ts time.Time) sessionToolEvent {
	ev := sessionToolEvent{ID: id, ToolName: stripMCPPrefix(name), TS: ts, codexSrc: srcCodexRespDirect}
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "chronicle"):
		ev.Kind = opChronicle
		ev.codexSrc = srcCodexRespMCP
		ev.IsQuery = isQueryToolName(ev.ToolName)
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(ev.ToolName, args)), 160)
	case lower == "write_stdin":
		ev.Kind = opOther
	case lower == "exec_command" || lower == "shell" || lower == "shell_command":
		cmd := strArg(args, "cmd")
		if cmd == "" {
			cmd = strArg(args, "command")
		}
		ev = classifyCodexShellCmd(id, name, cmd, ts)
		ev.codexSrc = srcCodexRespCmd
	case strings.Contains(lower, "grep") || strings.Contains(lower, "glob") || strings.Contains(lower, "read"):
		ev.Kind = opExplore
		ev.IsGrep = strings.Contains(lower, "grep") || strings.Contains(lower, "glob")
		if fp := firstNonEmptyArg(args, "file_path", "path", "Path", "target_file"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
	case strings.Contains(lower, "apply_patch") || strings.Contains(lower, "edit_file") || strings.Contains(lower, "write_file") || lower == "edit" || lower == "write":
		ev.Kind = opEdit
		ev.codexSrc = srcCodexRespEdit
		if fp := firstNonEmptyArg(args, "file_path", "path", "Path", "target_file"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
	default:
		ev.Kind = opOther
	}
	return ev
}

func classifyCodexShellCmd(id, toolName, cmd string, ts time.Time) sessionToolEvent {
	ev := sessionToolEvent{ID: id, ToolName: toolName, TS: ts}
	switch {
	case codexShellGrepRE.MatchString(cmd):
		ev.Kind = opExplore
		ev.IsGrep = true
	case sedInPlaceRE.MatchString(cmd):
		ev.Kind = opEdit
	case codexShellReadRE.MatchString(cmd):
		ev.Kind = opExplore
		ev.TargetFiles = extractCommandFilePaths(cmd)
	case codexShellEditRE.MatchString(cmd):
		ev.Kind = opEdit
		ev.TargetFiles = parseApplyPatchFiles(cmd)
	default:
		ev.Kind = opOther
	}
	return ev
}

func classifyCodexExec(callID, input string, ts time.Time) []sessionToolEvent {
	var out []sessionToolEvent
	matches := codexChronicleExecRE.FindAllStringSubmatch(input, -1)
	for _, m := range matches {
		tname := stripMCPPrefix(m[1])
		out = append(out, sessionToolEvent{
			ID:       callID,
			Kind:     opChronicle,
			ToolName: tname,
			IsQuery:  isQueryToolName(tname),
			TS:       ts,
			codexSrc: srcCodexExecChronicle,
		})
	}
	// Strip Chronicle tool invocations (and their query strings) before looking
	// for shell grep/read commands so words like "find" inside query strings do
	// not register as fallback greps.
	cleaned := codexChronicleExecCallRE.ReplaceAllString(input, " ")
	if codexShellGrepRE.MatchString(cleaned) {
		out = append(out, sessionToolEvent{ID: callID, Kind: opExplore, IsGrep: true, ToolName: "exec_grep", TS: ts, codexSrc: srcCodexExecExplore})
	} else if codexShellReadRE.MatchString(cleaned) {
		out = append(out, sessionToolEvent{ID: callID, Kind: opExplore, ToolName: "exec_read", TS: ts, TargetFiles: extractCommandFilePaths(cleaned), codexSrc: srcCodexExecExplore})
	}
	if codexShellEditRE.MatchString(cleaned) {
		out = append(out, sessionToolEvent{ID: callID, Kind: opEdit, ToolName: "exec_edit", TS: ts, TargetFiles: parseApplyPatchFiles(cleaned), codexSrc: srcCodexExecEdit})
	}
	return out
}

// --- Antigravity transcripts -------------------------------------------------

var activeWorkspacesLineRE = regexp.MustCompile(`(?m)^-\s+(/[^\s]+)\s*$`)

func scanAntigravityTranscripts(brainRoot string, since time.Time) []parsedSession {
	entries, err := os.ReadDir(brainRoot)
	if err != nil {
		return nil
	}
	var out []parsedSession
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		logPath := filepath.Join(brainRoot, e.Name(), ".system_generated", "logs", "transcript.jsonl")
		info, err := os.Stat(logPath)
		if err != nil || info.IsDir() {
			continue
		}
		if !since.IsZero() && info.ModTime().Before(since) {
			continue
		}
		if sess, ok := parseAntigravitySessionFile(logPath); ok {
			out = append(out, sess)
		}
	}
	return out
}

func parseAntigravitySessionFile(path string) (parsedSession, bool) {
	f, err := os.Open(path)
	if err != nil {
		return parsedSession{}, false
	}
	defer f.Close()

	sess := parsedSession{Client: "antigravity"}
	var pendingResults []int // FIFO indices of tool_calls awaiting matching GENERIC result lines

	_ = forEachLine(f, 16*1024*1024, func(line []byte) {
		hasCalls := bytes.Contains(line, []byte(`"tool_calls"`))
		isGeneric := bytes.Contains(line, []byte(`"GENERIC"`))
		isUserWS := sess.CWD == "" && bytes.Contains(line, []byte(`Active Workspaces:`))
		if !hasCalls && !isGeneric && !isUserWS {
			return
		}
		var row struct {
			Type      string `json:"type"`
			Status    string `json:"status"`
			Error     string `json:"error"`
			Content   string `json:"content"`
			CreatedAt string `json:"created_at"`
			ToolCalls []struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		if isUserWS {
			if m := activeWorkspacesLineRE.FindStringSubmatch(row.Content); len(m) == 2 {
				sess.CWD = strings.TrimSpace(m[1])
				sess.Project = filepath.Base(sess.CWD)
			}
		}
		ts, _ := time.Parse(time.RFC3339Nano, row.CreatedAt)
		switch row.Type {
		case "PLANNER_RESPONSE":
			pendingResults = pendingResults[:0]
			for _, tc := range row.ToolCalls {
				args := decodeAgyArgs(tc.Args)
				ev := classifyAntigravityTool(tc.Name, args, ts)
				if sess.CWD == "" && len(ev.TargetFiles) > 0 {
					// Keep CWD best-effort from absolute workspace path when USER_INPUT lacked one.
					if dir := inferWorkspaceFromPath(ev.TargetFiles[0]); dir != "" {
						sess.CWD = dir
						sess.Project = filepath.Base(dir)
					}
				}
				idx := len(sess.Events)
				sess.Events = append(sess.Events, ev)
				pendingResults = append(pendingResults, idx)
			}
		case "GENERIC":
			if len(pendingResults) > 0 {
				idx := pendingResults[0]
				pendingResults = pendingResults[1:]
				if row.Error != "" || strings.EqualFold(row.Status, "INVALID") || strings.EqualFold(row.Status, "ERROR") {
					sess.Events[idx].IsError = true
				} else if sess.Events[idx].Kind == opChronicle {
					txt := stripCompletedAtHeader(row.Content)
					sess.Events[idx].Empty = isEmptyToolResult(txt)
					if sess.Events[idx].IsQuery {
						sess.Events[idx].ReturnedFiles = extractCodeFilePaths(txt)
					}
				}
			}
		}
	})
	return sess, len(sess.Events) > 0
}

func decodeAgyArgs(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		s, ok := v.(string)
		if !ok {
			out[k] = v
			continue
		}
		trimmed := strings.TrimSpace(s)
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			var decoded string
			if json.Unmarshal([]byte(trimmed), &decoded) == nil {
				out[k] = decoded
				continue
			}
		}
		out[k] = s
	}
	return out
}

func stripCompletedAtHeader(content string) string {
	lines := strings.Split(content, "\n")
	i := 0
	for i < len(lines) {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "Created At:") || strings.HasPrefix(l, "Completed At:") || strings.HasPrefix(l, "Command exited with code") {
			i++
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines[i:], "\n"))
}

func inferWorkspaceFromPath(p string) string {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	dir := filepath.Dir(p)
	if strings.Contains(dir, "/home/") {
		parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
		if len(parts) >= 4 {
			return "/" + filepath.Join(parts[:4]...)
		}
	}
	return dir
}

func classifyAntigravityTool(name string, args map[string]any, ts time.Time) sessionToolEvent {
	tname := stripMCPPrefix(name)
	ev := sessionToolEvent{
		ToolName: tname,
		TS:       ts,
	}
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "chronicle"):
		ev.Kind = opChronicle
		ev.IsQuery = isQueryToolName(ev.ToolName)
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(ev.ToolName, args)), 160)
	case name == "read_file" || name == "view_file" || name == "list_dir":
		ev.Kind = opExplore
		if fp := firstNonEmptyArg(args, "Path", "AbsolutePath", "file_path", "path"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(name, args)), 160)
	case name == "grep_search" || name == "find_by_name":
		ev.Kind = opExplore
		ev.IsGrep = true
		ev.Query = truncateRunes(redactSecrets(ExtractQuery(name, args)), 160)
	case name == "edit_file" || name == "write_file" || name == "replace_file_content" || name == "multi_replace_file_content" || name == "write_to_file":
		ev.Kind = opEdit
		if fp := firstNonEmptyArg(args, "Path", "TargetFile", "file_path", "path"); fp != "" {
			ev.TargetFiles = []string{fp}
		}
	case name == "run_command":
		cmd := strArg(args, "CommandLine")
		switch {
		case codexShellGrepRE.MatchString(cmd):
			ev.Kind = opExplore
			ev.IsGrep = true
		case sedInPlaceRE.MatchString(cmd):
			ev.Kind = opEdit
		case codexShellReadRE.MatchString(cmd):
			ev.Kind = opExplore
			ev.TargetFiles = extractCommandFilePaths(cmd)
		default:
			ev.Kind = opOther
		}
	default:
		ev.Kind = opOther
	}
	return ev
}

// --- file path & matching helpers --------------------------------------------

var (
	codeExtPathRE  = regexp.MustCompile("`([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+\\.(?:ts|tsx|js|jsx|mjs|cjs|go|py|rs|yaml|yml|json|sql|css|scss|md|prisma|proto|toml))`")
	applyPatchRE   = regexp.MustCompile(`(?m)^\*\*\*\s+(?:Update|Add|Delete)\s+File:\s+(.+?)\s*$`)
	shellReadArgRE = regexp.MustCompile(`(?:^|\s)(?:cat|head|tail|sed)\s+(?:-[^\s]+\s+)*["']?([A-Za-z0-9._/~-]+(?:/[A-Za-z0-9._-]+)+)["']?`)
)

func extractCodeFilePaths(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	addPath := func(raw string) {
		raw = normalizeTrackedPath(raw, "")
		if raw == "" || strings.ContainsAny(raw, " \t\n\r") {
			return
		}
		if !strings.Contains(raw, "/") && !strings.Contains(raw, ".") {
			return
		}
		if !seen[raw] {
			seen[raw] = true
			out = append(out, raw)
		}
	}

	var parsed any
	if json.Unmarshal([]byte(trimmed), &parsed) == nil && parsed != nil {
		var walk func(any)
		walk = func(v any) {
			switch x := v.(type) {
			case []any:
				for _, item := range x {
					walk(item)
				}
			case map[string]any:
				for _, k := range []string{"file_path", "file", "path", "source_file", "target_file"} {
					if s, ok := x[k].(string); ok {
						addPath(s)
					}
				}
				for _, val := range x {
					switch val.(type) {
					case []any, map[string]any:
						walk(val)
					}
				}
			}
		}
		walk(parsed)
		return out
	}

	// Non-JSON responses (e.g. chronicle_review_report markdown).
	for _, m := range codeExtPathRE.FindAllStringSubmatch(trimmed, -1) {
		addPath(m[1])
	}
	return out
}

func parseApplyPatchFiles(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range applyPatchRE.FindAllStringSubmatch(text, -1) {
		p := normalizeTrackedPath(m[1], "")
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func extractCommandFilePaths(cmd string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range shellReadArgRE.FindAllStringSubmatch(cmd, -1) {
		p := normalizeTrackedPath(m[1], "")
		if p != "" && !seen[p] && !strings.HasPrefix(p, "/dev/") {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func normalizeTrackedPath(raw, cwd string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "file://")
	s = filepath.ToSlash(s)
	s = strings.TrimPrefix(s, "./")
	if s == "" || s == "." {
		return ""
	}
	if cwd != "" {
		c := strings.TrimSuffix(filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(cwd), "file://")), "/")
		if c != "" && strings.HasPrefix(s, c+"/") {
			s = strings.TrimPrefix(s, c+"/")
		}
	}
	return s
}

func pathsMatch(returned, touched string) bool {
	if returned == "" || touched == "" {
		return false
	}
	if returned == touched {
		return true
	}
	if strings.Contains(returned, "/") && strings.HasSuffix(touched, "/"+returned) {
		return true
	}
	if strings.Contains(touched, "/") && strings.HasSuffix(returned, "/"+touched) {
		return true
	}
	return false
}

func firstNonEmptyArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := strArg(args, k); v != "" {
			return v
		}
	}
	return ""
}

// --- helpers -----------------------------------------------------------------

func stripMCPPrefix(name string) string {
	const p = "mcp__chronicle"
	if strings.HasPrefix(name, p) {
		if idx := strings.Index(name[len(p):], "__"); idx >= 0 {
			return name[len(p)+idx+2:]
		}
	}
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "mcp_") {
		if idx := strings.Index(lower, "chronicle_"); idx >= 0 {
			return name[idx:]
		}
	}
	return name
}

func isQueryToolName(name string) bool {
	switch name {
	case "chronicle_node_search", "chronicle_query_deps", "chronicle_query_reverse_deps",
		"chronicle_impact", "chronicle_query_path", "chronicle_subgraph",
		"chronicle_insights", "chronicle_review_report", "chronicle_check_answerable",
		"chronicle_wiki_federated", "chronicle_wiki_page", "chronicle_query_stats",
		"chronicle_node_get", "chronicle_node_list", "chronicle_edge_list":
		return true
	}
	return false
}

func toolResultText(c any) (string, bool) {
	switch v := c.(type) {
	case string:
		return v, true
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					return t, true
				}
			}
		}
	}
	return "", false
}

func isEmptyToolResult(txt string) bool {
	s := strings.TrimSpace(txt)
	switch {
	case s == "" || s == "null" || s == "[]":
		return true
	case strings.Contains(s, `"total_impacted": 0`) || strings.Contains(s, `"total_impacted":0`):
		return true
	case strings.Contains(s, `"paths": []`) || strings.Contains(s, `"paths":[]`):
		return true
	case strings.Contains(s, `"nodes": []`) || strings.Contains(s, `"nodes":[]`):
		return true
	}
	return false
}

func medianInts(vals []int) (float64, bool) {
	if len(vals) == 0 {
		return 0, false
	}
	cp := append([]int(nil), vals...)
	sort.Ints(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return float64(cp[mid]), true
	}
	return float64(cp[mid-1]+cp[mid]) / 2.0, true
}

func sortNamedCounts(m map[string]int, limit int) []NamedCount {
	if len(m) == 0 {
		return nil
	}
	out := make([]NamedCount, 0, len(m))
	for k, v := range m {
		out = append(out, NamedCount{Name: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// suppress unused import warning guard in case bufio isn't needed directly
var _ = bufio.ErrBufferFull
