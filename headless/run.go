package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alexdx2/chronicle-core/extract/deterministic"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/mcpserver"
	"github.com/alexdx2/chronicle-core/store"
)

// RunInput drives one headless extraction over a file list.
//
// Run reads sources and writes the outbox through the scan pipeline, which
// resolves paths via graph.ProjectRoot(): the caller must have set the project
// root (paths.SetProjectRoot) to RepoRoot. Run verifies the outbox lands under
// ChronicleDir and fails otherwise. mcpserver.CommitScanOutbox does not record
// file coverage (only the MCP file_extracted paths do), so Run does it itself.
type RunInput struct {
	// VersionSuffix records project scan configuration alongside the pack version.
	VersionSuffix string
	G             *graph.Graph
	// Catalog supplies tech packs; nil -> built-in packs plus <ChronicleDir>/packs.
	Catalog *prompts.Catalog
	// Guide, when set, wins over Catalog: the caller built it once and uses the
	// same set to decide which files are stale (VersionFor).
	Guide *GuideSet
	// VersionFor gives the coverage version recorded for a file. nil derives it
	// from the packs the file's guide contains.
	VersionFor func(path string) string
	// IsTest says whether a file is test code; such a file gets a line telling
	// the model to report contracts and calls only. nil = no file is a test.
	IsTest func(path string) bool
	// Note, when set, adds a block to the guide of one file (the scan's known
	// config values). It must not contain secrets.
	Note         func(path string) string
	RepoRoot     string
	ChronicleDir string // <RepoRoot>/.depbot (outbox lives under it)
	Domain       string
	Manifest     *manifest.Manifest
	HeadSHA      string
	Files        []string
	// FullScan says the run is a full scan of the domain (scan --full), not the files of one change: its
	// resolve is the one that judges the whole domain, so it also folds twin nodes of one source file
	// (graph.ResolveOptions.RepairFileNodes). An incremental run (`chronicle extract`) leaves that to
	// the sweep.
	FullScan    bool
	Backend     llm.Backend
	Concurrency int // 0 -> 4
	MaxTokens   int // 0 -> 8192
	// MaxFileBytes caps the size of a file sent to the model (0 -> 262144).
	// Larger files, and files with a NUL byte in their first 8 KiB, become
	// "skipped" artifacts without an LLM call.
	MaxFileBytes int64
	// ContextWindow overrides the backend's token window (0 -> ask the backend;
	// cloud backends have none). Files that do not fit are sent in parts.
	ContextWindow int
	// FileTimeout bounds the model time spent on one file (0 = no limit). A
	// file that exceeds it becomes "failed" with an error starting "timeout:";
	// the run goes on. Cancellation of the parent context is not a timeout.
	FileTimeout time.Duration
	// OnFiles, when set, is called after each committed wave (at most
	// graph.ServerMaxWave files) and after the wave's coverage was recorded.
	OnFiles func([]FileUsage)
	// OnFileDone, when set, is called as soon as one file's extraction has
	// finished (any status), before its wave is committed, so a progress
	// display advances per file. It is for progress only: coverage and metrics
	// still go through OnFiles per committed wave. It is called concurrently
	// from the extraction workers and must be safe for that and quick.
	OnFileDone func(path, status string)
	// OnLayer reports the layer of the next dispatched extraction item.
	OnLayer func(string)
}

// testFileNote is appended to the system guide of a file in the scan's test globs.
const testFileNote = "\n\nThis file is a test: report only contracts (endpoint, topic publish/consume); a request it mocks, stubs or asserts on is not a call, so emit no http_call or calls_endpoint; do not declare services or models from it."

const (
	defaultMaxFileBytes = int64(262144)
	maxErrorBytes       = 2000
)

// FileUsage is the per-file outcome and token accounting.
type FileUsage struct {
	Path       string    `json:"path"`
	Status     string    `json:"status"` // artifact status, or "provider_error"
	Usage      llm.Usage `json:"usage"`
	DurationMS int64     `json:"duration_ms"`
	Error      string    `json:"error,omitempty"`
	// Dropped counts facts removed by sanitizeFacts (schema rules the model broke).
	Dropped int `json:"dropped_facts,omitempty"`
	// Bytes is the size of the source sent to the model (0 for files never read).
	Bytes int64 `json:"bytes,omitempty"`
	// Parts is the number of window parts the file was sent in (1 = whole).
	Parts int `json:"parts,omitempty"`
	// HeaderCut is set when a part after the first went out with the file header
	// cut short or left out because the window had no room for all of it.
	HeaderCut bool `json:"header_cut,omitempty"`
	// WindowOverflow is set (text starting with prompt_exceeds_window) when the
	// fixed part of the prompt leaves less than the minimum chunk of the model
	// window: the request went out oversized.
	WindowOverflow string `json:"window_overflow,omitempty"`
	// Facts is the number of the model's facts left after sanitizeFacts and
	// the commit's cleaner.
	Facts int `json:"facts,omitempty"`
	// Kinds is Facts by the facts' kind (set when the wave is committed).
	Kinds map[string]int `json:"kinds,omitempty"`
	// ModelEmpty: the model returned no fact and the deterministic merge added
	// at least one.
	ModelEmpty bool `json:"model_empty,omitempty"`
}

// RunResult summarizes a headless run.
type RunResult struct {
	RevisionID int64                           `json:"revision_id"`
	Model      string                          `json:"model"`
	Files      []FileUsage                     `json:"files"`
	Totals     llm.Usage                       `json:"totals"`
	CostUSD    float64                         `json:"cost_usd"`
	CostKnown  bool                            `json:"cost_known"`
	Extracted  int                             `json:"extracted"`
	Failed     int                             `json:"failed"`
	Commit     *mcpserver.OutboxCommitResult   `json:"commit"`
	Resolve    *graph.ResolveExtractionsResult `json:"resolve"`
	// Retired counts what the files read in this run no longer state: edges
	// and nodes taken out of the graph because no live evidence backs them.
	Retired struct {
		Edges int64 `json:"edges"`
		Nodes int64 `json:"nodes"`
	} `json:"retired"`
	// Standing counts the rows of earlier readings that a file read again
	// under the same instructions did not restate and that the file as it is
	// now still bears out (graph.StandingReadings): they were kept, not retired.
	Standing    int                   `json:"standing_rows"`
	Finalize    *graph.FinalizeResult `json:"finalize"`
	Limitations []string              `json:"limitations"`
	// ReplayHashMisses and PromptSHAMismatch are set only when the backend
	// replays a recorded directory (fake:<dir> made by record:): the number of
	// requests the recording had no answer for by prompt hash, and a note that
	// the core fact schema differs from the recorded one. A replay that matches
	// its recording has 0 and no note.
	ReplayHashMisses  *int   `json:"replay_hash_misses,omitempty"`
	PromptSHAMismatch string `json:"prompt_sha_mismatch,omitempty"`
}

var validArtifactStatus = map[string]bool{
	"extracted": true, "no_runtime_architecture": true, "config_only": true,
	"type_only": true, "generated": true, "skipped": true,
}

// parsedAnswer is a validated model answer.
type parsedAnswer struct {
	Status   string          `json:"status"`
	FromType string          `json:"from_type"`
	Facts    json.RawMessage `json:"facts"`
}

// parseAnswer extracts and validates the model's JSON answer. A top-level
// array is wrapped as {"status":"extracted","facts":<array>}.
func parseAnswer(text string) (*parsedAnswer, error) {
	raw, err := llm.ExtractJSON(text)
	if err != nil {
		return nil, err
	}
	var a parsedAnswer
	if len(raw) > 0 && raw[0] == '[' {
		a = parsedAnswer{Status: "extracted", Facts: raw}
	} else if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("answer is not a JSON object: %w", err)
	}
	if !validArtifactStatus[a.Status] {
		return nil, fmt.Errorf("invalid status %q", truncate(a.Status, 80))
	}
	if len(a.Facts) == 0 || string(a.Facts) == "null" {
		if a.Status == "extracted" {
			return nil, fmt.Errorf("status extracted but facts missing")
		}
		a.Facts = json.RawMessage("[]")
	}
	if a.Facts[0] != '[' {
		return nil, fmt.Errorf("facts must be a JSON array")
	}
	return &a, nil
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Run extracts Files with the LLM backend through the scan pipeline: claim a
// revision, discover, check out obligations, write outbox artifacts, commit,
// resolve and finalize.
// modelExtractorID is the extractor identity of a model reading: its coverage
// rows and its evidence rows carry it.
const modelExtractorID = "chronicle-scan"

func Run(ctx context.Context, in RunInput) (*RunResult, error) {
	if in.G == nil || in.Backend == nil || in.Manifest == nil {
		return nil, fmt.Errorf("headless: Run needs a graph, a backend and a manifest")
	}
	conc := in.Concurrency
	if conc <= 0 {
		conc = 4
	}
	maxTokens := in.MaxTokens
	if maxTokens <= 0 {
		maxTokens = llm.DefaultMaxTokens
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in.Files = dedupe(in.Files)
	if len(in.Files) == 0 {
		// An empty scope would mean "no filter" to discovery: refuse to
		// send the whole domain to the model. Readings an interrupted run left
		// unresolved still get resolved (and what they no longer state
		// retired): that needs no model call.
		if pending, err := HasPendingReadings(in.G, in.Domain, in.HeadSHA); err != nil {
			return nil, err
		} else if !pending {
			return &RunResult{Files: []FileUsage{}, Limitations: []string{"no files to extract"}}, nil
		}
	}
	if in.MaxFileBytes <= 0 {
		in.MaxFileBytes = defaultMaxFileBytes
	}
	g, st := in.G, in.G.Store()
	model := in.Backend.Name() + ":" + in.Backend.Model()

	// trigger_kind is CHECK-constrained; "ci_pipeline" is the closest allowed
	// value and the metadata kind carries the real origin.
	rev, _, err := st.ClaimRevision(store.RevisionClaim{
		DomainKey: in.Domain, AfterSHA: in.HeadSHA, TriggerKind: "ci_pipeline", Mode: "incremental",
		Metadata: fmt.Sprintf(`{"kind":"headless","model":%q}`, model),
	})
	if err != nil {
		return nil, fmt.Errorf("headless: claim revision: %w", err)
	}
	runID, err := st.CreateScanRun(rev, in.Domain, 1)
	if err != nil {
		return nil, fmt.Errorf("headless: create scan run: %w", err)
	}
	guide := in.Guide
	if guide == nil {
		cat := in.Catalog
		if cat == nil {
			cat = prompts.BuiltinCatalog()
			if err := cat.AddProjectPacks(filepath.Join(in.ChronicleDir, "packs")); err != nil {
				return nil, fmt.Errorf("project packs: %w", err)
			}
		}
		guide = newGuideSet(g, in.Manifest.Tech, cat)
	}
	versionFor := in.VersionFor
	if versionFor == nil {
		versionFor = func(path string) string {
			_, refs := guide.For(path)
			return ExtractorVersion(refs) + in.VersionSuffix
		}
	}

	coverage, err := st.ListCoverage(in.Domain)
	if err != nil {
		return nil, fmt.Errorf("headless: coverage: %w", err)
	}
	covered := map[string]store.CoverageRow{}
	for _, c := range coverage {
		if c.ExtractorID == modelExtractorID {
			covered[c.FilePath] = c
		}
	}
	versionOK := func(path, stored string) bool {
		return versionCurrent(stored, versionFor(path), in.VersionSuffix, in.VersionFor == nil)
	}
	if err := reopenStaleReadings(st, rev, in.Files, covered, versionOK, func(path string) (string, error) {
		return gitutil.FileBlobSHA(in.RepoRoot, path)
	}); err != nil {
		return nil, err
	}
	var discFiles []string
	if len(in.Files) > 0 {
		disc, err := g.DiscoverFilesOpts(in.RepoRoot, in.Domain, rev, in.Manifest, graph.DiscoverOpts{VotesNeeded: 1, Files: in.Files})
		if err != nil {
			return nil, fmt.Errorf("headless: discover: %w", err)
		}
		discFiles = disc.Files
	}
	if err := st.TransitionScanRun(runID, "phase1_extract", len(discFiles)); err != nil {
		return nil, fmt.Errorf("headless: scan run: %w", err)
	}

	res := &RunResult{RevisionID: rev, Model: model, Commit: &mcpserver.OutboxCommitResult{}}
	discovered := map[string]bool{}
	for _, f := range discFiles {
		discovered[f] = true
	}
	for _, f := range in.Files {
		if !discovered[f] {
			res.Files = append(res.Files, FileUsage{Path: f, Status: "skipped", Error: "not discoverable"})
		}
	}

	wantOutbox := filepath.Join(in.ChronicleDir, "scan-outbox", fmt.Sprintf("%d", rev))
	// fail returns the partial result together with the error.
	fail := func(err error) (*RunResult, error) {
		summarize(res, in.Backend)
		return res, err
	}
	// Record what was observed (with the blob SHA of the file on disk) so
	// freshness sees the new blob. Same extractor identity as the MCP paths.
	// Called per committed wave, so the files a cancelled run did finish keep
	// their coverage.
	// A skipped file with an error (oversize, binary) is recorded too, with its
	// blob: unchanged it is done, changed it is sent again.
	recordCoverage := func(files []FileUsage, commitErrs []string) error {
		var failed []string
		for _, f := range files {
			var status string
			switch {
			case f.Status == "cancelled":
				continue
			case f.Status == "failed" || f.Status == "provider_error" || commitFailed(commitErrs, f.Path):
				failed = append(failed, f.Path)
				continue
			case f.Status == "skipped":
				status = f.Status
			case f.Facts > 0:
				status = store.ModelCoverageFacts
			case f.ModelEmpty:
				status = store.ModelCoverageEmptyWithCandidates
			default:
				status = store.ModelCoverageEmpty
			}
			blob, _ := gitutil.FileBlobSHA(in.RepoRoot, f.Path)
			if err := st.UpsertCoverage(store.CoverageRow{
				DomainKey: in.Domain, FilePath: f.Path, ExtractorID: modelExtractorID,
				ExtractorVersion: versionFor(f.Path),
				Status:           status, BlobSHA: blob,
			}); err != nil {
				return fmt.Errorf("headless: record coverage: %w", err)
			}
		}
		// A forced attempt can fail at the same blob as a previous reading.
		// Remove that coverage so the next run still retries the file.
		for _, domain := range []string{in.Domain, ""} {
			if err := st.DeleteCoverageOf(domain, modelExtractorID, failed); err != nil {
				return fmt.Errorf("headless: clear failed coverage: %w", err)
			}
		}
		return nil
	}
	// The files this run has to read: their scan obligation is open now. A file
	// whose obligation is already satisfied (a current reading) is not work.
	toRead := map[string]bool{}
	if len(in.Files) > 0 {
		open, err := st.ListOpenObligations(rev)
		if err != nil {
			return fail(fmt.Errorf("headless: list open obligations: %w", err))
		}
		for _, o := range open {
			if o.ObligationType == "scan_file" {
				toRead[o.TargetKey] = true
			}
		}
	}
	waves := 0
	for len(in.Files) > 0 {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		batches, err := g.ScanCheckoutBatches(rev, "scan_file", 1000)
		if err != nil {
			return fail(fmt.Errorf("headless: checkout: %w", err))
		}
		if len(batches) == 0 {
			break
		}
		for _, b := range batches {
			if filepath.Clean(b.OutboxDir) != filepath.Clean(wantOutbox) {
				return fail(fmt.Errorf("headless: scan outbox %s is not under %s (set the project root to the repo root)", b.OutboxDir, wantOutbox))
			}
			items := b.Items
			if len(items) == 0 && b.ItemsPath != "" {
				data, err := os.ReadFile(b.ItemsPath)
				if err != nil {
					return fail(fmt.Errorf("headless: read checkout items: %w", err))
				}
				if err := json.Unmarshal(data, &items); err != nil {
					return fail(fmt.Errorf("headless: decode checkout items: %w", err))
				}
			}
			waves++
			files, waveErr := runWave(ctx, in, b, items, guide, conc, maxTokens)
			res.Files = append(res.Files, files...)
			// Always commit what the wave managed to write, even when it
			// was cut short.
			cr, err := mcpserver.CommitFreshScanOutbox(g, in.ChronicleDir, in.Domain, rev, true)
			if err != nil {
				if waveErr != nil {
					return fail(waveErr)
				}
				return fail(fmt.Errorf("headless: commit outbox: %w", err))
			}
			res.Commit.Imported += cr.Imported
			res.Commit.RowsWritten += cr.RowsWritten
			res.Commit.Deduped += cr.Deduped
			res.Commit.Errors += cr.Errors
			res.Commit.DroppedFacts += cr.DroppedFacts
			res.Commit.ModelEmpty = append(res.Commit.ModelEmpty, cr.ModelEmpty...)
			res.Commit.UnstatedFiles = append(res.Commit.UnstatedFiles, cr.UnstatedFiles...)
			for _, list := range [][]FileUsage{res.Files, files} {
				for i := range list {
					// Facts is what the model's answer held after the commit's
					// cleaner, not before it.
					if n, ok := cr.ModelFacts[list[i].Path]; ok {
						list[i].Facts = n
					}
					if k, ok := cr.ModelFactKinds[list[i].Path]; ok {
						list[i].Kinds = k
					}
					// Dropped adds what the cleaner removed to what the
					// sanitizer did.
					list[i].Dropped += cr.DroppedByFile[list[i].Path]
					for _, p := range cr.ModelEmpty {
						if list[i].Path == p {
							list[i].ModelEmpty = true
						}
					}
				}
			}
			res.Commit.Dir = cr.Dir
			res.Commit.ErrorMsgs = append(res.Commit.ErrorMsgs, cr.ErrorMsgs...)
			// A file whose answer the commit refused (too many facts) is a
			// failed file, whatever the model said.
			for i := range res.Files {
				if f := &res.Files[i]; f.Status == "extracted" && commitFailed(cr.ErrorMsgs, f.Path) {
					f.Status, f.Error = "failed", commitMsg(cr.ErrorMsgs, f.Path)
				}
			}
			for i := range files {
				if f := &files[i]; f.Status == "extracted" && commitFailed(cr.ErrorMsgs, f.Path) {
					f.Status, f.Error = "failed", commitMsg(cr.ErrorMsgs, f.Path)
				}
			}
			if covErr := recordCoverage(files, cr.ErrorMsgs); covErr != nil {
				return fail(covErr)
			}
			if in.OnFiles != nil {
				in.OnFiles(files)
			}
			if waveErr != nil {
				return fail(waveErr)
			}
		}
	}
	// A file this run had to read and that no wave read had its obligation
	// satisfied before a wave claimed it (an answer in the outbox that this run
	// did not write): it was not read now, and the report says so instead of
	// leaving it out.
	reported := make(map[string]bool, len(res.Files))
	for _, f := range res.Files {
		reported[f.Path] = true
	}
	for _, f := range discFiles {
		if toRead[f] && !reported[f] {
			res.Files = append(res.Files, FileUsage{Path: f, Status: "skipped", Error: "not read by this run: its obligation was satisfied before a wave claimed it"})
			reported[f] = true
		}
	}
	if pending, err := st.CountPendingObligations(rev, "scan_file"); len(in.Files) > 0 && err == nil && pending > 0 {
		return fail(fmt.Errorf("headless: %d obligations still claimed by a previous run; retry after the claim TTL or on a new head", pending))
	}

	var includeDev bool
	if cfg, ok := in.Manifest.ScanConfigFor(in.Domain); ok && cfg != nil {
		includeDev = cfg.IncludeDevDeps
	}
	// A file read again states its facts afresh: what its earlier readings
	// vouched for is marked stale before resolve writes the new answer, and
	// whatever the new answer no longer states and nothing else backs is
	// retired after it (the same two steps the snapshot build takes).
	var commitErrs []string
	if res.Commit != nil {
		commitErrs = res.Commit.ErrorMsgs
	}
	reread := rereadFiles(res.Files, commitErrs)
	// A file whose answer put no new reading in the store (it equals one already
	// there, which keeps its own status) states nothing afresh: its facts stand.
	reread = withoutFiles(reread, res.Commit)
	// Readings of an earlier, interrupted run (same revision, or another at
	// the current blob) are resolved now and state their files just as a
	// reading made now does.
	pending, err := g.ResolvableStatingFiles(in.Domain, rev)
	if err != nil {
		return nil, fmt.Errorf("headless: list readings to resolve: %w", err)
	}
	reread = dedupe(append(reread, pending...))
	sort.Strings(reread)
	// Only what the model's readings stated: the dependency pass owns its rows
	// on the manifests the model also reads and replaces them itself when it
	// runs (WriteDepsExtractions); `chronicle extract` does not run it, so a
	// manifest read as a neighbour would lose its service and dependencies.
	// A file read again under the instructions of its earlier reading is a
	// second sample of the same question: what the new answer leaves out and
	// the file as it is now still bears out stays (graph.StandingReadings).
	// Only new instructions, or code that no longer holds the cited text,
	// withdraw a fact the new answer does not restate.
	var same []string
	for _, f := range reread {
		if prev, ok := covered[f]; ok && store.IsModelReadingStatus(prev.Status) && prev.ExtractorVersion == versionFor(f) {
			same = append(same, f)
		}
	}
	standing, err := g.StandingReadings(same, modelExtractorID, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(in.RepoRoot, filepath.FromSlash(path)))
	})
	if err != nil {
		return nil, fmt.Errorf("headless: earlier readings still standing: %w", err)
	}
	res.Standing = len(standing)
	if _, _, _, err := st.MarkEvidenceStaleByFilesKeeping(reread, []string{graph.DepsExtractorID}, standing); err != nil {
		return nil, fmt.Errorf("headless: mark previous evidence stale: %w", err)
	}
	if res.Resolve, err = g.ResolveExtractionsWithOptions(in.Domain, rev, graph.ResolveOptions{AllowDegraded: true, IncludeDevDeps: includeDev, RepairFileNodes: in.FullScan}); err != nil {
		return nil, fmt.Errorf("headless: resolve: %w", err)
	}
	if len(reread) > 0 {
		e, n, err := g.FinishReadings(in.Domain, reread, rev)
		if err != nil {
			return nil, fmt.Errorf("headless: retire vanished facts: %w", err)
		}
		res.Retired.Edges, res.Retired.Nodes = e, n
	}
	if err := st.CompleteScanRun(runID); err != nil {
		return nil, fmt.Errorf("headless: complete scan run: %w", err)
	}
	if res.Finalize, err = g.FinalizeIncrementalScan(in.Domain, rev); err != nil {
		return nil, fmt.Errorf("headless: finalize: %w", err)
	}

	summarize(res, in.Backend)
	if waves == 0 {
		res.Limitations = append(res.Limitations, "nothing to extract: all files already satisfied for this head")
	}
	return res, nil
}

// HasPendingReadings says whether readings of domain are waiting to be
// resolved at the tree of head: rows of the head's own revision, or of other
// revisions made from the content now in the tree.
func HasPendingReadings(g *graph.Graph, domain, head string) (bool, error) {
	var rev int64
	if r, err := g.Store().GetRevisionBySHA(domain, head); err == nil && r != nil {
		rev = r.RevisionID
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, fmt.Errorf("headless: look up revision: %w", err)
	}
	files, err := g.ResolvableFiles(domain, rev)
	if err != nil {
		return false, fmt.Errorf("headless: list readings to resolve: %w", err)
	}
	return len(files) > 0, nil
}

// withoutFiles drops from files the ones the commit reports as unstated.
func withoutFiles(files []string, c *mcpserver.OutboxCommitResult) []string {
	if c == nil || len(c.UnstatedFiles) == 0 {
		return files
	}
	skip := map[string]bool{}
	for _, f := range c.UnstatedFiles {
		skip[f] = true
	}
	var out []string
	for _, f := range files {
		if !skip[f] {
			out = append(out, f)
		}
	}
	return out
}

// rereadFiles lists the files this run read to the end: a failed, cancelled or
// skipped file (or one whose answer did not commit) stated nothing, so what it said before stays.
func rereadFiles(files []FileUsage, commitErrs []string) []string {
	var out []string
	for _, f := range files {
		switch f.Status {
		case "failed", "provider_error", "cancelled", "skipped":
			continue
		}
		if commitFailed(commitErrs, f.Path) {
			continue
		}
		out = append(out, f.Path)
	}
	sort.Strings(out)
	return dedupe(out)
}

// summarize fills the derived fields of res (order, counts, totals, cost).
func summarize(res *RunResult, b llm.Backend) {
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	for _, f := range res.Files {
		res.Totals = res.Totals.Add(f.Usage)
		switch f.Status {
		case "extracted":
			res.Extracted++
		case "failed", "provider_error":
			res.Failed++
		}
	}
	res.CostUSD, res.CostKnown = llm.CostOf(b, res.Totals)
	res.Limitations = []string{"reconcile_endpoints phase not run", "trace_flow phase not run"}
	if line := WindowOverflowLimitation(res.Files); line != "" {
		res.Limitations = append(res.Limitations, line)
	}
	if st, ok := llm.ReplayStatsOf(b); ok {
		n := st.HashMisses
		res.ReplayHashMisses, res.PromptSHAMismatch = &n, st.PromptSHAMismatch
		if line := st.Limitation(); line != "" {
			res.Limitations = append(res.Limitations, line)
		}
	}
}

// WindowOverflowLimitation summarises the files whose request outgrew the
// model window: how many, and the first one's numbers. Empty when none did.
func WindowOverflowLimitation(files []FileUsage) string {
	n, first, path := 0, "", ""
	for _, f := range files {
		if f.WindowOverflow == "" {
			continue
		}
		if n == 0 {
			first, path = f.WindowOverflow, f.Path
		}
		n++
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d file(s) were sent in a request larger than the model window, e.g. %s: %s", n, path, first)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range in {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// commitMsg returns the commit error message of path, without the path prefix.
func commitMsg(msgs []string, path string) string {
	for _, m := range msgs {
		if strings.HasPrefix(m, path+":") {
			return strings.TrimSpace(strings.TrimPrefix(m, path+":"))
		}
	}
	return "commit failed"
}

// commitFailed reports whether CommitScanOutbox named path in an error message.
func commitFailed(msgs []string, path string) bool {
	safe := strings.ReplaceAll(path, "/", "__")
	for _, m := range msgs {
		if strings.HasPrefix(m, path+":") || strings.HasPrefix(m, safe+".json:") {
			return true
		}
	}
	return false
}

var extractionStages = [...]string{
	graph.LayerContracts:    "extract:contracts",
	graph.LayerStructure:    "extract:structure",
	graph.LayerIntegrations: "extract:integrations",
	graph.LayerTests:        "extract:tests",
}

// runWave extracts one checkout batch with a bounded worker pool and writes
// one outbox artifact per item.
func runWave(ctx context.Context, in RunInput, b graph.CheckoutBatch, items []graph.CheckoutItem, guide *GuideSet, conc, maxTokens int) ([]FileUsage, error) {
	out := make([]FileUsage, len(items))
	for i, it := range items {
		out[i] = FileUsage{Path: it.FilePath, Status: "cancelled"}
	}
	errs := make([]error, len(items))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				out[i], errs[i] = extractItem(ctx, in, b, items[i], guide, maxTokens)
				if in.OnFileDone != nil {
					in.OnFileDone(out[i].Path, out[i].Status)
				}
			}
		}()
	}
	layer := 0
	for i := range items {
		if ctx.Err() != nil {
			break
		}
		if in.OnLayer != nil {
			next := graph.LayerOf(items[i].FilePath)
			if next != layer {
				layer = next
				in.OnLayer(extractionStages[layer])
			}
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return out, fmt.Errorf("headless: %s: %w", items[i].FilePath, err)
		}
	}
	return out, ctx.Err()
}

// extractItem asks the model about one file and writes the artifact. A
// non-nil error means the artifact could not be written (infrastructure);
// model and provider failures become failed artifacts instead.
type skipErr string

func (e skipErr) Error() string { return string(e) }

// readSource reads a source file, refusing oversized and binary files with a
// skipErr instead of loading them.
func readSource(path string, maxBytes int64) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxBytes {
		return nil, skipErr(fmt.Sprintf("skipped: file too large (%d bytes > cap %d)", fi.Size(), maxBytes))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return nil, skipErr("skipped: binary file")
	}
	return data, nil
}

func extractItem(ctx context.Context, in RunInput, b graph.CheckoutBatch, item graph.CheckoutItem, guide *GuideSet, maxTokens int) (FileUsage, error) {
	start := time.Now()
	fu := FileUsage{Path: item.FilePath}
	art := map[string]any{
		"file_path": item.FilePath, "obligation_id": item.ObligationID,
		"vote_group": item.VoteGroup, "vote_index": item.VoteIndex,
		"revision_id": b.RevisionID, "domain": b.DomainKey,
	}
	fail := func(status, msg string) {
		msg = truncate(msg, maxErrorBytes)
		fu.Status = status
		fu.Error = msg
		art["status"] = "failed"
		art["error_message"] = msg
	}
	skip := func(msg string) {
		fu.Status = "skipped"
		fu.Error = msg
		art["status"] = "skipped"
		art["error_message"] = msg
	}

	content, err := readSource(filepath.Join(in.RepoRoot, item.FilePath), in.MaxFileBytes)
	var sk skipErr
	switch {
	case errors.As(err, &sk):
		skip(string(sk))
	case err != nil:
		fail("failed", "read: "+err.Error())
	default:
		fu.Bytes = int64(len(content))
		// The blob of the bytes sent to the model, taken once here: this is
		// what the reading is a reading of, whatever the working tree becomes
		// before the commit.
		if blob, berr := gitutil.BlobSHA(in.RepoRoot, content); berr == nil {
			art["blob_sha"] = blob
		}
		art["model"] = in.Backend.Name() + ":" + in.Backend.Model()
		var cands []deterministic.Candidate
		if item.DeterministicCandidatesPath != "" {
			if data, err := os.ReadFile(item.DeterministicCandidatesPath); err == nil {
				var payload struct {
					Candidates []deterministic.Candidate `json:"candidates"`
				}
				if json.Unmarshal(data, &payload) == nil {
					cands = payload.Candidates
				}
			}
		}
		sys, packs := guide.ForContent(item.FilePath, content)
		if in.IsTest != nil && in.IsTest(item.FilePath) {
			sys += testFileNote
		}
		if in.Note != nil {
			sys += in.Note(item.FilePath)
		}
		req := BuildPrompt(sys, item.FilePath, content, cands)
		req.MaxTokens = maxTokens
		window := in.ContextWindow
		if wb, ok := in.Backend.(llm.WindowedBackend); ok && window == 0 {
			window = wb.ContextWindow()
		}
		// A backend with a hard window gets the file in pieces that fit it;
		// otherwise the runtime would drop the start of the prompt (the schema).
		chunks := [][]byte{content}
		header := partHeader(content)
		fullHeader := len(header)
		if fixed := BuildPrompt(sys, item.FilePath, nil, cands); window > 0 {
			// The floor below keeps the chunk loop going; the run says so when
			// the prompt itself is what does not fit.
			fu.WindowOverflow = windowOverflow(window, fixed, packs)
			// Every part after the first carries the header: reserve room for it.
			// In a tight window the header is cut to a quarter of the room the
			// file has, and dropped when with it the window is down to the
			// minimum chunk, so it never crowds the part out.
			plain := fixed.User
			header = fitHeader(header, fileBudget(window, fixed)/4)
			fixed.User = plain + partHeaderMarker + string(header) + "\n"
			if fileBudget(window, fixed) <= minChunkBytes {
				header, fixed.User = nil, plain
			}
			if budget := fileBudget(window, fixed); budget > 0 {
				chunks = splitLines(content, budget)
			}
		}
		parts := len(chunks)
		queue := piecesAt(chunks, 0)
		// The time limit is per part: it is set once the number of parts is
		// known and grows when a part is halved.
		fctx, cancelCtx := context.WithCancel(ctx)
		var limit *time.Timer
		if in.FileTimeout > 0 {
			limit = time.AfterFunc(in.FileTimeout*time.Duration(parts), cancelCtx)
		}
		deadline := time.Now().Add(in.FileTimeout * time.Duration(parts))
		defer func() {
			if limit != nil {
				limit.Stop()
			}
			cancelCtx()
		}()
		var answers []*parsedAnswer
		labelled := len(chunks) > 1
		for len(queue) > 0 {
			chunk, off := queue[0].data, queue[0].off
			queue = queue[1:]
			ci, total := len(answers), len(answers)+1+len(queue)
			creq := req
			if labelled {
				chunkCands := cands
				if ci > 0 {
					chunkCands = nil // the deterministic list belongs to the whole file; send it once
				}
				if off > 0 && len(header) < fullHeader {
					fu.HeaderCut = true
				}
				creq = BuildPrompt(sys, item.FilePath, chunk, chunkCands)
				creq.MaxTokens = maxTokens
				creq.User = strings.Replace(creq.User, "File: "+item.FilePath+"\n",
					fmt.Sprintf("File: %s\n%s(part %d of %d of a long file: extract only what appears in this part)\n",
						item.FilePath, partPrefix(header, off), ci+1, total), 1)
			}
			a, failed, perr := askModel(fctx, in.Backend, creq, &fu)
			if failed != "" {
				if errors.Is(perr, llm.ErrTruncated) && len(chunk) > minChunkBytes {
					// The answer did not fit the output cap: ask about this piece
					// in halves. Halving ends at minChunkBytes, so a model that
					// never stops repeating itself still fails below.
					if halves := splitLines(chunk, (len(chunk)+1)/2); len(halves) > 1 {
						queue = append(append(make([]piece, 0, len(halves)+len(queue)), piecesAt(halves, off)...), queue...)
						parts += len(halves) - 1
						if limit != nil {
							deadline = deadline.Add(in.FileTimeout * time.Duration(len(halves)-1))
							limit.Reset(time.Until(deadline))
						}
						labelled = true
						fu.Status = ""
						continue
					}
				}
				if failed == "cancelled" && ctx.Err() == nil && fctx.Err() != nil {
					// The file's own limit ended, not the run.
					fail("failed", fmt.Sprintf("timeout: no answer within %s", in.FileTimeout*time.Duration(parts)))
					answers = nil
					break
				}
				if failed == "cancelled" {
					fu.Status = "cancelled"
					fu.DurationMS = time.Since(start).Milliseconds()
					return fu, nil
				}
				fail(fu.Status, failed)
				answers = nil
				break
			}
			answers = append(answers, a)
		}
		fu.Parts = parts
		var parsed *parsedAnswer
		if len(answers) == parts && fu.Status == "" {
			parsed = mergeAnswers(answers)
			// The run's own catalog: sanitize rules of a project .pack.yaml apply.
			parsed.Facts, fu.Dropped = sanitizeFactsNoted(guide.cat, item.FilePath, content, parsed.Facts, func(raw json.RawMessage, outcome, code, detail string) {
				in.G.Ledger().Add(ledgerRow(item.FilePath, graph.StageSanitize, raw, outcome, code, detail))
			})
			fu.Facts = countFacts(parsed.Facts)
		}
		if parsed != nil {
			fu.Status = parsed.Status
			art["status"] = parsed.Status
			art["from_type"] = parsed.FromType
			art["facts"] = parsed.Facts
		}
	}
	fu.DurationMS = time.Since(start).Milliseconds()

	data, err := json.Marshal(art)
	if err != nil {
		return fu, err
	}
	return fu, writeAtomic(graph.OutboxArtifactPath(b.OutboxDir, item.FilePath), data)
}

// versionCurrent reports whether a stored coverage version is the current one
// for a file. Equal is current. So is the version a file got before the
// scan-config suffix was appended to what `chronicle extract` records
// (RunInput.VersionSuffix): the pack part alone. That keeps an upgrade from
// re-reading, with the model, every file an earlier extract covered; the suffix
// is only appended to versions this run writes. A full scan, which supplies its
// own VersionFor, compares exactly (a changed scan config re-reads there).
func versionCurrent(stored, want, suffix string, defaultVersion bool) bool {
	if stored == want {
		return true
	}
	return defaultVersion && suffix != "" && strings.HasSuffix(want, suffix) && stored == strings.TrimSuffix(want, suffix)
}

// reopenStaleReadings reopens the satisfied scan_file obligation of every file
// whose recorded reading no longer matches (other extractor version, or other
// content). Only a file this revision already satisfied can need it, so on a
// fresh revision (a full scan) nothing is looked at; the cheap version check
// runs before the blob is hashed.
func reopenStaleReadings(st *store.Store, rev int64, files []string, covered map[string]store.CoverageRow, versionOK func(path, stored string) bool, blobOf func(string) (string, error)) error {
	satisfied, err := st.SatisfiedScanFileTargets(rev)
	if err != nil {
		return fmt.Errorf("headless: satisfied obligations: %w", err)
	}
	if len(satisfied) == 0 {
		return nil
	}
	for _, path := range files {
		if satisfied[path] == 0 {
			continue
		}
		c, ok := covered[path]
		stale := !ok || !versionOK(path, c.ExtractorVersion)
		if !stale {
			blob, err := blobOf(path)
			stale = err != nil || c.BlobSHA != blob
		}
		if stale {
			if err := st.ReopenSatisfiedScanFile(rev, path); err != nil {
				return fmt.Errorf("headless: reopen stale reading: %w", err)
			}
		}
	}
	return nil
}

// countFacts returns the number of elements of a JSON array of facts.
func countFacts(raw json.RawMessage) int {
	var fs []json.RawMessage
	if json.Unmarshal(raw, &fs) != nil {
		return 0
	}
	return len(fs)
}

// askModel sends one request, retrying once when the answer is not the required
// JSON. It returns the parsed answer, or a non-empty failure message and, for a
// provider failure, the error itself (nil when the model answered but not in
// JSON). fu.Status is set to "provider_error" or "failed" accordingly; the
// failure "cancelled" means the context ended and the file is not a model failure.
func askModel(ctx context.Context, b llm.Backend, req llm.Request, fu *FileUsage) (*parsedAnswer, string, error) {
	firstUser := req.User
	var lastText string
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := b.Complete(ctx, req)
		fu.Usage = fu.Usage.Add(resp.Usage)
		if err != nil {
			if ctx.Err() != nil {
				return nil, "cancelled", err
			}
			fu.Status = "provider_error"
			return nil, err.Error(), err
		}
		lastText = resp.Text
		a, perr := parseAnswer(resp.Text)
		if perr == nil {
			return a, "", nil
		}
		req.User = firstUser + "\n\nYour previous answer was not the required JSON object (" + perr.Error() + "). Answer again with only the JSON object."
	}
	fu.Status = "failed"
	return nil, truncate(lastText, 2000), nil
}

// writeAtomic writes data to path via a temp file and rename so the commit
// never reads a half-written artifact. The temp name does not end in .json.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
