package scan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
)

// ErrIncomplete is returned (wrapped) by BuildWithStore, together with the
// build report, when files failed extraction and the caller did not allow a
// partial snapshot: nothing was stored. Store.Put is first-write-wins, so an
// incomplete snapshot put by accident would pin the gaps for good.
var ErrIncomplete = errors.New("scan: snapshot is incomplete")

// Base is the snapshot an incremental build starts from.
type Base struct {
	CodeSha string
	Files   snapshot.Files
}

// BuildInput describes one snapshot build (see BuildSnapshot).
type BuildInput struct {
	planOnly bool
	// OnStage reports work before inventory, dependencies, profiling, packs
	// and when dispatching files into extraction layers.
	OnStage       func(string)
	Repo          string // repository name (for metrics and the default ProjectPath)
	CodeRepo      string // any git directory (bare included) holding Sha and the history down to Base.CodeSha
	Sha           string // 40/64 hex
	WorkDir       string // parent of the temporary working copy; "" = os.TempDir()
	ProjectPath   string // GitLab project path for the manifest bootstrap; "" = Repo
	Base          *Base  // nil = full scan from nothing
	Backend       llm.Backend
	Concurrency   int           // 0 -> 2
	ContextWindow int           // 0 -> the backend's window
	FileTimeout   time.Duration // 0 = no limit
	Producer      string        // "" -> "chronicle-scan"
	// OnFiles is called after each committed wave (at most 40 files).
	OnFiles func([]FileMetric)
	// OnFileDone is called as soon as a file's extraction finishes (any
	// status), before the wave is committed; progress only, the metrics still
	// come through OnFiles. It may be called concurrently.
	OnFileDone func(path, status string)
	// AllowPartial lets BuildWithStore put a snapshot whose build has failed
	// files (the result is then marked Partial). Without it such a build is
	// not stored and BuildWithStore returns ErrIncomplete.
	AllowPartial bool
	// StateDir, when set, is a persistent directory for this build (this Sha
	// from this Base): a copy of the working database, the manifest when the
	// bootstrap generated it, and state.json. BuildSnapshot saves it after each
	// committed wave and on every exit, and a later call for the same sha and
	// base starts from it, so a restart redoes no covered file. State of another
	// build, or unusable state, is discarded (said in Limitations). The caller
	// removes the directory once the snapshot is stored.
	StateDir string
	// OnPlan is called once per domain, before the first request to the model.
	OnPlan func(Plan)
	// OnFacts: see FullOptions.OnFacts.
	OnFacts func(path string, groups map[string]int)
	// RetryPaths are files that failed in a partial Base. An incremental build
	// sends them to the model although they did not change since the base (when
	// still present, regular and in scope). Ignored by a full scan, which sends
	// everything not yet covered anyway.
	RetryPaths []string
	// Profile steers the profile layer (see ProfileOptions). The zero value
	// takes the deterministic seed on a full scan and inherits the base's
	// profile on an incremental one.
	Profile ProfileOptions
}

func (in BuildInput) stage(name string) {
	if in.OnStage != nil {
		in.OnStage(name)
	}
}

// BuildResult is what BuildSnapshot produced. On error it is the partial
// state: the metrics of the files that were done are still there.
type BuildResult struct {
	Files        snapshot.Files
	SnapshotID   string
	CodeSha      string
	BaseSha      string // "" for a full scan
	Incremental  bool
	ChangedFiles int // files sent to extraction
	Failed       []FailedFile
	// Skipped are in-scope files that were not scanned on purpose (too large,
	// binary, a symlink, a submodule, not readable), each with its reason.
	Skipped     []FailedFile
	Limitations []string
	Metrics     []FileMetric
	// Profile is what profile.json holds; never nil.
	Profile *ProfileFile
	// Partial: files failed extraction, or a domain holds no evidence asserted
	// by the model although 10 or more of its files were read by it; the
	// snapshot has known gaps.
	Partial bool
	// Ledger holds what the build did with every fact (graph/ledger.go); the
	// caller writes ledger.jsonl from it.
	Ledger *graph.Ledger `json:"-"`
	// ModelCoverage and QualityWarnings are the extraction report's.
	ModelCoverage   ModelCoverage `json:"model_coverage"`
	QualityWarnings []string      `json:"quality_warnings"`
}

// buildMu serializes builds because paths holds the process-global project root.
var buildMu = make(chan struct{}, 1)

// PlanSnapshot runs the build's file selection against a fixed profile and an
// optional base. Temporary build state is discarded after planning.
func PlanSnapshot(ctx context.Context, in BuildInput) ([]Plan, error) {
	if in.Profile.Fixed == nil {
		return nil, errors.New("scan: planning a snapshot needs a fixed profile")
	}
	in.planOnly, in.StateDir = true, ""
	in.Profile.OnPrepared, in.Profile.OnProfile, in.Profile.OnFixedPacks = nil, nil, nil
	var plans []Plan
	in.OnPlan = func(p Plan) { plans = append(plans, p) }
	_, err := BuildSnapshot(ctx, in)
	return plans, err
}

// BuildSnapshot builds the snapshot of code sha in.Sha. With a Base it restores
// the base graph, brings it to Sha deterministically (verification and
// structure) and sends files with missing or stale coverage, including edited
// files, changed pack selections and explicit retries. Without a usable base
// it is a full scan.
//
// The build works in a temporary git worktree of in.CodeRepo, removed on every
// exit path, and never writes to the code repository or to in.Base.
//
// It sets process-wide state (paths) and holds a process-wide mutex for the
// whole build; more parallelism takes separate processes.
func BuildSnapshot(ctx context.Context, in BuildInput) (*BuildResult, error) {
	if !snapshot.ValidCodeSha(in.Sha) {
		return nil, snapshot.ErrBadSha
	}
	if in.Base != nil && !snapshot.ValidCodeSha(in.Base.CodeSha) {
		return nil, fmt.Errorf("scan: base code sha: %w", snapshot.ErrBadSha)
	}
	if (in.Backend == nil && !in.planOnly) || in.CodeRepo == "" {
		return nil, errors.New("scan: BuildSnapshot needs a backend and a code repository")
	}
	res := &BuildResult{CodeSha: in.Sha, Failed: []FailedFile{}, Skipped: []FailedFile{}, Limitations: []string{}, QualityWarnings: []string{}, Metrics: []FileMetric{}, Profile: &ProfileFile{}}
	select {
	case buildMu <- struct{}{}:
		defer func() { <-buildMu }()
	case <-ctx.Done():
		return res, ctx.Err()
	}

	if err := ctx.Err(); err != nil {
		return res, err
	}

	tmp, err := os.MkdirTemp(in.WorkDir, "chronicle-build-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)
	// Absolute: git runs inside CodeRepo, so a relative path would resolve there.
	if tmp, err = filepath.Abs(tmp); err != nil {
		return res, err
	}
	wt := filepath.Join(tmp, "wt")
	defer func() {
		_, _ = gitutil.Run(in.CodeRepo, "worktree", "remove", "--force", "--", wt)
		_, _ = gitutil.Run(in.CodeRepo, "worktree", "prune")
	}()
	if out, err := gitutil.Output(in.CodeRepo, "worktree", "add", "--detach", "--force", "--", wt, in.Sha); err != nil {
		return res, fmt.Errorf("scan: worktree for %s: %w: %s", in.Sha, err, out)
	}

	prevRoot, prevGit, prevDir := paths.Root(), paths.GitDir(), paths.ConfiguredDir()
	paths.SetProjectRoot(wt)
	paths.SetGitDir(wt)
	paths.SetChronicleDir(".depbot")
	defer func() {
		paths.SetProjectRoot(prevRoot)
		paths.SetGitDir(prevGit)
		paths.SetChronicleDir(prevDir)
	}()

	// 1. A base that this repository does not have cannot be diffed against.
	base := in.Base
	if base != nil && !gitutil.OK(wt, "cat-file", "-e", base.CodeSha+"^{commit}") {
		res.Limitations = append(res.Limitations, fmt.Sprintf("base commit %s is not in the repository: full scan", base.CodeSha))
		base = nil
	}

	// 2. Manifest and types: the tree of Sha wins, then the base, then (manifest
	// only) the deterministic bootstrap. Whatever is there is never rewritten.
	projectPath := in.ProjectPath
	if projectPath == "" {
		projectPath = in.Repo
	}
	depDir := filepath.Join(wt, filepath.Dir(snapshot.ManifestPath))
	manPath := filepath.Join(wt, filepath.FromSlash(snapshot.ManifestPath))
	typesPath := filepath.Join(wt, filepath.FromSlash(snapshot.TypesPath))
	// The layers before the scan: inventory, dependencies, profile. The tree's
	// own manifest, when it has one, owns the scope.
	_, treeHasManifest, err := regularFile(manPath)
	if err != nil {
		return res, err
	}
	// The saved state of an earlier attempt at this very build: its database
	// and a manifest the bootstrap generated then (the one thing the tree and
	// the base cannot give back).
	baseSha := ""
	if base != nil {
		baseSha = base.CodeSha
	}
	var restored bool
	if in.StateDir != "" && in.Profile.Fixed != nil {
		raw, err := json.Marshal(in.Profile.Fixed)
		if err != nil {
			return res, err
		}
		in.StateDir += "-profile-" + fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	if in.StateDir != "" && (in.Profile.OnPrepared == nil || in.Profile.Fixed != nil) {
		had := stateHasContent(in.StateDir)
		var rerr error
		restored, rerr = restoreState(in.StateDir, wt, in.Sha, baseSha)
		switch {
		case rerr != nil:
			res.Limitations = append(res.Limitations, "build state not restored: "+rerr.Error())
		case had && !restored:
			res.Limitations = append(res.Limitations, "discarded unusable build state")
		}
	}
	var resume *stateProfile
	if restored {
		resume = readStateProfile(in.StateDir)
	}
	stage, err := buildProfileStage(ctx, in, wt, DomainKey(projectPathOrDir(BootstrapInput{RepoRoot: wt, ProjectPath: projectPath})), base, treeHasManifest, resume)
	if err != nil {
		return res, err
	}
	res.Profile = &stage.file
	res.Limitations = append(res.Limitations, stage.limitations...)
	manifestGenerated, err := prepareConfigFiles(depDir, manPath, typesPath, base, projectPath, wt, stage.writeManifest)
	if err != nil {
		return res, err
	}
	if in.Profile.OnPrepared != nil {
		pf := stage.file
		stage.effectiveProfile(manPath, &pf)
		pf.Limitations = append(append([]string(nil), pf.Limitations...), stage.limitations...)
		observed, err := stage.observation(manPath)
		if err != nil {
			return res, err
		}
		observed.PackFiles, observed.CoreOnlyFiles = stage.packCounts(wt, manPath, pf.Packs)
		if err := in.Profile.OnPrepared(ctx, pf, observed); err != nil {
			return res, err
		}
	}
	if restored {
		if _, serr := os.Stat(filepath.Join(in.StateDir, stateManifest)); serr == nil {
			manifestGenerated = true
		}
	}

	// 3. The graph: the base restored (with the same restore revision that
	// `chronicle graph restore` writes, so the structural phase continues from
	// the base commit), or an empty database.
	reg := registry.LoadDefaults
	if _, ok, _ := regularFile(typesPath); ok {
		reg = func() (*registry.Registry, error) { return registry.LoadFile(typesPath) }
	}
	registryV, err := reg()
	if err != nil {
		return res, fmt.Errorf("scan: load registry: %w", err)
	}
	dbPath := filepath.Join(depDir, "chronicle.db")
	// A database committed in the tree is not this build's state; the restored
	// one is.
	if !restored {
		removeDB(dbPath)
	}
	var (
		g       *graph.Graph
		baseSeq int
	)
	if restored {
		// The database already holds the base graph and the work done on it;
		// only the base's sequence number is still needed for the export.
		if base != nil {
			snap, _, derr := snapshot.Decode(bytes.NewReader(base.Files.Graph), snapshot.DefaultLimits())
			if derr != nil {
				return res, fmt.Errorf("scan: decode base graph: %w", derr)
			}
			baseSeq = snap.Header.Seq
		}
		s, serr := store.OpenWithoutJournalSync(dbPath)
		if serr != nil {
			return res, fmt.Errorf("scan: open restored database: %w", serr)
		}
		defer s.Close()
		g = graph.New(s, registryV)
	} else if base != nil {
		snap, _, derr := snapshot.Decode(bytes.NewReader(base.Files.Graph), snapshot.DefaultLimits())
		if derr != nil {
			return res, fmt.Errorf("scan: decode base graph: %w", derr)
		}
		var closer func() error
		g, closer, err = snapshot.Load(snap, registryV, snapshot.LoadOptions{DBPath: dbPath, SkipJournalSync: true})
		if err != nil {
			return res, fmt.Errorf("scan: restore base graph: %w", err)
		}
		defer closer()
		baseSeq = snap.Header.Seq
		for _, d := range snap.Header.Domains {
			// The same row runGraphRestore writes, from memory instead of git.
			if _, _, err := g.Store().ClaimRevision(store.RevisionClaim{
				DomainKey: d, AfterSHA: base.CodeSha, TriggerKind: "ci_pipeline", Mode: "full",
				Metadata: fmt.Sprintf(`{"kind":"restore","seq":%d,"structural":{"complete":true,"processed":0}}`, snap.Header.Seq),
			}); err != nil {
				return res, fmt.Errorf("scan: claim restore revision for %s: %w", d, err)
			}
		}
	} else {
		s, serr := store.OpenWithoutJournalSync(dbPath)
		if serr != nil {
			return res, fmt.Errorf("scan: open database: %w", serr)
		}
		defer s.Close()
		g = graph.New(s, registryV)
	}
	// The journal is for the live working copy; this database is a build artifact.
	g.Store().SetJournaling(false)
	res.Ledger = g.Ledger()
	g.SetGeneratedScope(manifestGenerated)
	g.Ledger().SetPersisted() // the snapshot build hands the ledger to its caller, which writes ledger.jsonl

	// The build state is saved after each wave and once more on the way out,
	// whatever the outcome. This defer runs before the database is closed and
	// the working copy removed (those were deferred earlier).
	onFiles := in.OnFiles
	if in.StateDir != "" {
		checkpoint := func() error {
			if err := stage.saveStateProfile(in.StateDir); err != nil {
				return err
			}
			return checkpointState(in.StateDir, wt, in.Sha, baseSha, g.Store(), manifestGenerated)
		}
		defer func() {
			if err := checkpoint(); err != nil {
				res.Limitations = append(res.Limitations, "build state not saved: "+err.Error())
			}
		}()
		var ckptWarned bool
		onFiles = func(ms []FileMetric) {
			if in.OnFiles != nil {
				in.OnFiles(ms)
			}
			if err := checkpoint(); err != nil && !ckptWarned {
				ckptWarned = true
				res.Limitations = append(res.Limitations, "build state not saved: "+err.Error())
			}
		}
	}

	// 4/5. Scan.
	opts := FullOptions{
		planOnly: in.planOnly,
		RepoRoot: wt, ProjectPath: projectPath, Backend: in.Backend, Concurrency: in.Concurrency,
		ContextWindow: in.ContextWindow, FileTimeout: in.FileTimeout, OnFiles: onFiles, OnFileDone: in.OnFileDone, OnPlan: in.OnPlan, OnFacts: in.OnFacts,
		Catalog: stage.catalog, Deps: &stage.deps, Profile: &stage.file.Profile, Inventory: stage.inv, ScopeSource: stage.file.ScopeSource, packIDs: stage.fixedPackIDs, OnStage: in.OnStage,
	}
	var (
		rep    *FullReport
		runErr error
	)
	if base == nil {
		rep, runErr = FullScan(ctx, g, opts)
	} else {
		res.Incremental, res.BaseSha = true, base.CodeSha
		rep, runErr = incrementalScan(ctx, g, opts, base.CodeSha, manPath, base.Files.Domain, in.RetryPaths)
	}
	if in.planOnly {
		return res, runErr
	}
	if rep != nil {
		res.Failed = append(res.Failed, rep.Failed...)
		res.Skipped = append(res.Skipped, rep.Skipped...)
		res.Metrics = append(res.Metrics, rep.Metrics...)
		res.Limitations = append(res.Limitations, rep.Limitations...)
		res.ModelCoverage, res.QualityWarnings = rep.ModelCoverage, rep.QualityWarnings
		for _, d := range rep.Domains {
			res.ChangedFiles += d.Sent
		}
	}
	// Partial: files failed, or the model found nothing at all in a run big
	// enough for that to be a defect. (A structural gap alone is not.)
	res.Partial = len(res.Failed) > 0 || (rep != nil && rep.allEmpty())
	var checks []LayerCheck
	if rep != nil {
		checks = rep.Checks
	}
	if runErr != nil {
		return res, runErr
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}

	// 6. Export.
	snapOut, err := snapshot.FromStore(g.Store(), snapshot.ExportOptions{PrevSeq: baseSeq, Registry: snapshot.RegistryFingerprint(registryV)})
	if err != nil {
		return res, fmt.Errorf("scan: export graph: %w", err)
	}
	if rep != nil && len(rep.droppedScope) > 0 {
		omitDroppedScope(snapOut, rep.droppedScope)
	}
	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, snapOut); err != nil {
		return res, fmt.Errorf("scan: encode graph: %w", err)
	}
	res.Files.Graph = buf.Bytes()
	if res.Files.Domain, _, err = regularFile(manPath); err != nil {
		return res, err
	}
	if res.Files.Types, _, err = regularFile(typesPath); err != nil {
		return res, err
	}
	if q, err := viewmodel.RepositoryFactQuality(g.Store()); err == nil {
		stage.file.FactQuality = &q
	}
	stage.file.UnsupportedEndpoints, stage.file.UnsupportedChannels = countSnapshotUnsupportedContracts(snapOut)
	if m, err := manifest.Load(res.Files.Domain); err == nil {
		recordSnapshotModelCoverage(&stage.file, snapOut, m, wt, res.Failed, res.Skipped)
		if stage.file.ModelCoverage != nil && stage.file.ModelCoverage.Sent == 0 && res.ModelCoverage.Sent > 0 {
			stage.file.CoverageScope = "run"
			stage.file.ModelCoverage = &res.ModelCoverage
			stage.file.ModelCoverageUnknown = 0
		}
	}
	stage.file.EvidenceCoverage = RepositoryEvidenceCoverage(g.Store(), snapOut.Header.Domains)
	var checkLims []string
	if res.Files.Profile, checkLims, err = stage.finish(wt, manPath, checks); err != nil {
		return res, fmt.Errorf("scan: profile file: %w", err)
	}
	res.Limitations = append(res.Limitations, checkLims...)
	res.QualityWarnings = append(res.QualityWarnings, stage.qualityWarnings()...)
	res.QualityWarnings = append(res.QualityWarnings, checkQualityWarnings(checks)...)
	if res.SnapshotID, err = res.Files.ContentID(); err != nil {
		return res, fmt.Errorf("scan: snapshot id: %w", err)
	}
	return res, nil
}

// omitDroppedScope removes withdrawn facts from the new snapshot; the
// preceding snapshot still carries their history. Live facts backed elsewhere
// keep their nodes and edges.
func omitDroppedScope(s *snapshot.Snapshot, dropped map[string]bool) {
	hasDroppedEvidence := func(rows []snapshot.Evidence) bool {
		return slices.ContainsFunc(rows, func(e snapshot.Evidence) bool { return dropped[e.File] })
	}
	removed := map[string]bool{}
	s.Nodes = slices.DeleteFunc(s.Nodes, func(n snapshot.Node) bool {
		if (n.Status == "stale" || n.Status == "deleted") && (dropped[n.File] || hasDroppedEvidence(n.Evidence)) {
			removed[n.ID] = true
			return true
		}
		return false
	})
	s.Edges = slices.DeleteFunc(s.Edges, func(e snapshot.Edge) bool {
		return removed[e.From] || removed[e.To] || !e.Active && hasDroppedEvidence(e.Evidence)
	})
	s.Coverage = slices.DeleteFunc(s.Coverage, func(c snapshot.Coverage) bool { return dropped[c.Path] })
}

// countSnapshotUnsupportedContracts counts active contract nodes whose model
// evidence is unsupported and has no live corroborating or inconclusive evidence.
func countSnapshotUnsupportedContracts(snap *snapshot.Snapshot) (endpoints, channels int) {
	type evidenceGrade uint8
	const (
		unsupported evidenceGrade = 1 << iota
		other
	)
	addEvidence := func(grade evidenceGrade, rows []snapshot.Evidence, isAssertion func(string, json.RawMessage) bool) evidenceGrade {
		for _, evidence := range rows {
			if evidence.Polarity != "positive" || (evidence.Status != "valid" && evidence.Status != "revalidated") ||
				evidence.Source == "synthetic" || evidence.Verification == "rejected" || evidence.Verification == "missing" {
				continue
			}
			if evidence.Verification == "unverified" && isAssertion(evidence.AssertionKind, evidence.Assertion) {
				grade |= unsupported
			} else {
				grade |= other
			}
		}
		return grade
	}
	activeEndpoints, activeChannels := make(map[string]evidenceGrade), make(map[string]evidenceGrade)
	for _, n := range snap.Nodes {
		if n.Status != "active" {
			continue
		}
		switch n.Type {
		case "endpoint":
			activeEndpoints[n.ID] = 0
		case "topic", "queue", "async_channel":
			activeChannels[n.ID] = addEvidence(0, n.Evidence, verify.IsChannelNameAssertion)
		}
	}
	for _, edge := range snap.Edges {
		if !edge.Active {
			continue
		}
		switch edge.Type {
		case "EXPOSES_ENDPOINT":
			if grade, ok := activeEndpoints[edge.To]; ok {
				activeEndpoints[edge.To] = addEvidence(grade, edge.Evidence, verify.IsEndpointPathAssertion)
			}
		case "PUBLISHES_TOPIC", "CONSUMES_TOPIC":
			if grade, ok := activeChannels[edge.To]; ok {
				activeChannels[edge.To] = addEvidence(grade, edge.Evidence, verify.IsChannelNameAssertion)
			}
		}
	}
	for _, grade := range activeEndpoints {
		if grade == unsupported {
			endpoints++
		}
	}
	for _, grade := range activeChannels {
		if grade == unsupported {
			channels++
		}
	}
	return endpoints, channels
}

// recordSnapshotModelCoverage folds the current blob's file outcomes from
// the signed graph. It includes earlier readings that survived an incremental
// build and marks old, skipped, or missing observations separately.
func recordSnapshotModelCoverage(pf *ProfileFile, snap *snapshot.Snapshot, m *manifest.Manifest, root string, failed, skipped []FailedFile) {
	files, err := trackedIndex(root)
	if err != nil {
		return
	}
	skippedPaths := make(map[string]bool, len(skipped))
	for _, f := range skipped {
		skippedPaths[f.Path] = true
	}
	paths := make([]string, 0, len(files))
	for p, entry := range files {
		if entry.mode == "100644" || entry.mode == "100755" || skippedPaths[p] {
			paths = append(paths, p)
		}
	}
	coverage := make(map[string]string, len(snap.Coverage))
	for _, c := range snap.Coverage {
		for _, ex := range c.Extractors {
			if ex.ID == snapshot.ModelExtractorID && ex.Blob != "" && ex.Blob == files[c.Path].blob {
				coverage[c.Path] = ex.Status
			}
		}
	}
	reasons := make(map[string]FailedFile, len(failed))
	for _, f := range failed {
		reasons[f.Path] = f
	}
	sort.Strings(paths)
	pf.CoverageScope = "snapshot"
	pf.ModelCoverage = &ModelCoverage{}
	pf.ModelCoverageUnknown = 0
	pf.FailedFiles = nil
	for _, p := range scopedFiles(m, paths) {
		c := pf.ModelCoverage
		if f, failed := reasons[p]; failed {
			c.Failed++
			c.Sent++
			if len(pf.FailedFiles) < 50 {
				pf.FailedFiles = append(pf.FailedFiles, f)
			}
			continue
		}
		switch {
		case coverage[p] == "skipped" || skippedPaths[p]:
			c.Skipped++
			continue
		case coverage[p] == store.ModelCoverageFacts:
			c.WithFacts++
		case coverage[p] == store.ModelCoverageEmpty:
			c.Empty++
		case coverage[p] == store.ModelCoverageEmptyWithCandidates:
			c.Empty++
			c.EmptyWithCandidates++

		default:
			pf.ModelCoverageUnknown++
			continue
		}
		c.Sent++
	}
}

// RepositoryEvidenceCoverage summarizes scan evidence for the supplied graph domains.
func RepositoryEvidenceCoverage(st *store.Store, domains []string) *store.CoverageReport {
	if len(domains) == 0 {
		return nil
	}
	samples := 0
	out := &store.CoverageReport{Samples: &samples}
	for _, domain := range domains {
		c, err := st.EvidenceCoverageReport(domain)
		if err != nil {
			return nil
		}
		out.NodesWithoutEvidence += c.NodesWithoutEvidence
		out.EdgesWithoutEvidence += c.EdgesWithoutEvidence
		out.IncompleteEvidence += c.IncompleteEvidence
		samples += *c.Samples
	}
	return out
}

// regularFile reads path when it is a regular file. A symlink or anything else
// is an error: the tree being built is not trusted, and a link to a file
// outside it must never end up in a snapshot or be written through.
func regularFile(path string) (data []byte, exists bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, true, fmt.Errorf("scan: %s is not a regular file", filepath.Base(path))
	}
	data, err = os.ReadFile(path)
	return data, true, err
}

// prepareConfigFiles leaves the manifest (and, when there is one, the types
// file) of the commit being built in the working copy: from its tree, else
// from the base, else a bootstrap for the manifest. generated says the
// manifest is the bootstrap's (neither the tree nor the base had one).
//
// profiled, when set, writes the manifest from the build's fresh profile and
// takes the place of the base's copy and the bootstrap.
func prepareConfigFiles(depDir, manPath, typesPath string, base *Base, projectPath, wt string, profiled func(manPath string) error) (generated bool, err error) {
	if fi, err := os.Lstat(depDir); err == nil && !fi.IsDir() {
		return false, fmt.Errorf("scan: %s in the tree is not a directory", filepath.Base(depDir))
	}
	if err := os.MkdirAll(depDir, 0o755); err != nil {
		return false, err
	}
	_, haveMan, err := regularFile(manPath)
	if err != nil {
		return false, err
	}
	switch {
	case haveMan:
	case profiled != nil:
		if err := profiled(manPath); err != nil {
			return false, err
		}
		generated = true
	case base != nil && len(base.Files.Domain) > 0:
		if err := os.WriteFile(manPath, base.Files.Domain, 0o644); err != nil {
			return false, err
		}
	default:
		if _, err := BootstrapManifest(BootstrapInput{RepoRoot: wt, ProjectPath: projectPath}); err != nil {
			return false, err
		}
		generated = true
	}
	_, haveTypes, err := regularFile(typesPath)
	if err != nil {
		return generated, err
	}
	if !haveTypes && base != nil && len(base.Files.Types) > 0 {
		return generated, os.WriteFile(typesPath, base.Files.Types, 0o644)
	}
	return generated, nil
}

// incrementalScan brings a restored base graph to HEAD of o.RepoRoot: per
// domain the deterministic phases, then extraction of the files that changed
// between the base commit and HEAD (and only those). Like FullScan, the report
// is returned even with an error.
func incrementalScan(ctx context.Context, g *graph.Graph, o FullOptions, baseSha, manPath string, baseManifest []byte, retry []string) (*FullReport, error) {
	rep := &FullReport{Domains: []DomainReport{}, Failed: []FailedFile{}, Skipped: []FailedFile{}, Metrics: []FileMetric{}, Limitations: []string{}, QualityWarnings: []string{}}
	if o.Concurrency <= 0 {
		o.Concurrency = 2
	}
	head, err := gitutil.Run(o.RepoRoot, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return rep, fmt.Errorf("scan: resolve HEAD in %s: %w", o.RepoRoot, err)
	}
	rep.HeadSHA = head
	m, err := manifest.LoadFile(manPath)
	if err != nil {
		return rep, fmt.Errorf("scan: load manifest: %w", err)
	}
	// The tree difference of the two commits, which is right for a base that is
	// not an ancestor too.
	changed, err := gitdiff.ChangedFiles(o.RepoRoot, baseSha, head)
	if err != nil {
		return rep, err
	}
	run := &fullRun{g: g, o: o, m: m, env: Env{RepoDir: o.RepoRoot, ManifestPath: manPath}, head: head, rep: rep}
	if len(baseManifest) > 0 {
		if bm, berr := manifest.Load(baseManifest); berr == nil {
			run.prevM = bm
		}
	}
	domains, _ := selectDomains(m, BootstrapResult{}, "")
	var runErr error
	for _, d := range domains {
		if runErr = ctx.Err(); runErr != nil {
			break
		}
		if runErr = run.incrementalDomain(ctx, d, baseSha, changed, retry, len(m.Domains) > 1); runErr != nil {
			break
		}
	}
	if ferr := run.finish(ctx, runErr); ferr != nil && runErr == nil {
		runErr = ferr
	}
	return rep, runErr
}

func (r *fullRun) incrementalDomain(ctx context.Context, d manifest.DomainEntry, baseSha string, changed []gitdiff.ChangedFile, retry []string, multi bool) error {
	if !r.started {
		r.started = true
		r.structuralOK = true
	}
	dr := DomainReport{Domain: d.Key}
	defer func() { r.rep.Domains = append(r.rep.Domains, dr) }()
	r.noteDomain(d.Key)

	if !r.o.planOnly {
		// What a restored graph holds at an extension-less path goes to its file first, once, before the
		// structural phase that reads the file.
		modes, err := commitModes(r.o.RepoRoot, r.head)
		if err != nil {
			return err
		}
		repairScope := d.Scan
		if err := repairEvidencePathsOfTracked(r.g, d.Key, r.head, modes, &repairScope); err != nil {
			return err
		}
		if _, _, _, err := r.env.VerifyPhase(r.g, d.Key, baseSha, r.head, false); err != nil {
			return fmt.Errorf("scan: verify domain %s: %w", d.Key, err)
		}
		// A live code-reader row on a path the commit does not carry and no coverage names (the file was deleted
		// before the base snapshot's commit) is a deleted file like any other.
		unlisted, err := r.g.UnlistedCodeReaderPaths(d.Key, trackedBlobOf(modes))
		if err != nil {
			return err
		}
		if err := r.retireGoneFiles(d, &dr, unlisted); err != nil {
			return err
		}
		sr, serr := r.env.StructuralPhase(r.g, d.Key, r.head, -1, false)
		dr.Structural = sr
		switch {
		case serr != nil:
			r.structuralOK = false
			r.addExtra("structural pass failed: " + serr.Error())
		case sr != nil && !sr.Complete:
			r.structuralOK = false
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := d.Scan
	seen := map[string]bool{}
	var candidates []string
	add := func(p string) {
		if seen[p] || !graph.InScope(p, &cfg) {
			return
		}
		if multi && r.m.DomainForFile(p) != d.Key {
			return
		}
		if r.skipIrregular(p) {
			return
		}
		seen[p] = true
		candidates = append(candidates, p)
	}
	for _, f := range changed {
		if f.Status != "D" { // a rename reports its new path
			add(f.Path)
		}
	}
	// Files that failed in a partial base are retried although unchanged. The
	// paths come from an older snapshot, so each is checked against the tree
	// being built: only a tracked regular blob at HEAD qualifies (a directory
	// that has since become a symlink must not lead the read out of the clone).
	forced := map[string]bool{} // valid retry paths: extracted even when covered
	if len(retry) > 0 {
		modes, err := commitModes(r.o.RepoRoot, r.head)
		if err != nil {
			return err
		}
		for _, raw := range retry {
			p := path.Clean(filepath.ToSlash(raw))
			if raw == "" || p == "." || !filepath.IsLocal(filepath.FromSlash(p)) {
				continue // not a path inside the tree
			}
			switch mode, ok := modes[p]; {
			case ok && (mode == "100644" || mode == "100755"):
				add(p)
				forced[p] = true
			case ok:
				if !seen[p] {
					seen[p] = true
					r.rep.Skipped = append(r.rep.Skipped, FailedFile{Path: p, Error: "retry: not a regular file (mode " + mode + ")"})
				}
			default:
				// Not tracked at HEAD. Gone is nobody's business; anything that
				// still resolves (e.g. through a symlinked directory) is reported.
				if _, err := os.Lstat(filepath.Join(r.o.RepoRoot, filepath.FromSlash(p))); err == nil && !seen[p] {
					seen[p] = true
					r.rep.Skipped = append(r.rep.Skipped, FailedFile{Path: p, Error: "retry: not a tracked regular file at HEAD"})
				}
			}
		}
	}

	// Every in-scope file is a candidate: pendingFiles keeps those with no
	// coverage row or whose blob or coverage version differs (a rescan with
	// other packs, a file a scope change newly admits, a file that failed in
	// the base).
	scopeList, err := r.inScopeFiles(d, &cfg, multi)
	if err != nil {
		return err
	}
	for _, p := range scopeList {
		if !seen[p] {
			seen[p] = true
			candidates = append(candidates, p)
		}
	}
	if !r.o.planOnly {
		if err := r.invalidateDropped(d, multi); err != nil {
			return err
		}
		// Files of skipped directories state nothing: what an earlier build read
		// from them leaves the graph, as it does in a full scan.
		if err := r.retireSkippedDirs(d, &dr); err != nil {
			return err
		}
	}
	st := r.g.Store()
	guide, err := r.guide()
	if err != nil {
		return err
	}
	table, err := r.readConfig(domainRef{key: d.Key, multi: multi})
	if err != nil {
		return err
	}
	// A change that only moves an address in a config file leaves the code
	// that uses it byte for byte the same, yet the call it makes has moved:
	// extract those files again.
	changedCfg := map[string]bool{}
	for _, f := range changed {
		if IsConfigFile(f.Path) {
			changedCfg[f.Path] = true
		}
		if f.OldPath != "" && IsConfigFile(f.OldPath) {
			changedCfg[f.OldPath] = true
		}
	}
	if len(changedCfg) > 0 {
		for _, p := range configConsumers(table, changedCfg) {
			if seen[p] {
				forced[p] = true
			}
		}
		for _, p := range keyConsumers(r.o.RepoRoot, table, changedCfg, candidates) {
			forced[p] = true
		}
	}
	todo, done, err := pendingFiles(st, d.Key, r.o.RepoRoot, candidates, versionFrom(guide, r.o.RepoRoot))
	if err != nil {
		return err
	}
	if len(forced) > 0 {
		// RetryPaths is the caller's order to extract again: a retried file
		// that matches its coverage row is sent anyway.
		var still []string
		for _, p := range done {
			if forced[p] {
				todo = append(todo, p)
			} else {
				still = append(still, p)
			}
		}
		done = still
		sort.Strings(todo)
	}
	dr.InScope, dr.AlreadyCovered, dr.Sent = len(candidates), len(done), len(todo)
	if r.o.OnPlan != nil {
		r.o.OnPlan(Plan{Domain: d.Key, InScope: len(candidates), AlreadyCovered: len(done), ToSend: len(todo), Layers: layerCounts(todo)})
	}
	if r.o.planOnly {
		return nil
	}
	if err := reopenObligations(st, d.Key, r.head, done); err != nil {
		return err
	}
	if len(todo) > 0 || len(r.pendingReadings(d)) > 0 {
		r.extracted = nil
		if err := r.extract(ctx, d, todo, &dr, guide, false); err != nil {
			return err
		}
		gone := r.extracted
		if len(changedCfg) > 0 {
			// the old address is stated by the config file that no longer holds it
			gone = append(append([]string{}, r.extracted...), sortedKeys(changedCfg)...)
		}
		if err := r.retireVanished(d, gone); err != nil {
			return err
		}
	}
	// A file the change deleted (or renamed away from) states nothing any
	// more: what only it vouched for must leave the graph, whether or not
	// anything else was extracted in this build.
	if gone := goneFiles(changed, multi, r.m, d.Key); len(gone) > 0 {
		if err := r.retireVanished(d, gone); err != nil {
			return err
		}
	}
	// Dependencies are written after extraction so a manifest's service node
	// (minted by the model's declares_service) exists: its edges then start
	// there and the model's and the deps pass's DEPENDS_ON are one edge.
	if err := r.writeDeps(d, multi); err != nil {
		return err
	}
	r.runChecks(d, dr, &cfg, multi)
	unmatched, _ := r.g.FindUnmatchedHTTPCalls(d.Key)
	dr.UnmatchedHTTPCalls = len(unmatched)
	return ctx.Err()
}

// retireVanished deactivates the edges and nodes whose only evidence came from
// files that were just extracted again and no longer state them: a removed
// endpoint must leave the graph, not stay active on stale evidence of the old
// blob. Entities that still have live evidence (declared elsewhere, or again
// in the new version of the file) are untouched.
func (r *fullRun) retireVanished(d manifest.DomainEntry, files []string) error {
	if len(files) == 0 {
		return nil
	}
	var revID int64
	if rev, err := r.g.Store().GetRevisionBySHA(d.Key, r.head); err == nil {
		revID = rev.RevisionID
	} else if !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("scan: look up revision at %s: %w", ShortSHA(r.head), err)
	}
	if _, _, err := r.g.Store().RetireUnbackedByFiles(d.Key, files, revID); err != nil {
		return fmt.Errorf("scan: retire vanished facts: %w", err)
	}
	return nil
}

// invalidateDropped marks the evidence of files that the base's scan covered
// and the current scope no longer does as stale: the graph must not keep
// vouching for code the profile now leaves out.
func (r *fullRun) invalidateDropped(d manifest.DomainEntry, multi bool) error {
	if r.prevM == nil {
		return nil
	}
	st := r.g.Store()
	modes, err := commitModes(r.o.RepoRoot, r.head)
	if err != nil {
		return err
	}
	// The same retirement a full build and a sweep make, for this domain alone: the paths the domain read as
	// code (its own code-reader coverage rows, kept by the restored base) that its scope now leaves out. The
	// decision is the domain's own scope, never DomainForFile, so a file another domain includes, or one that
	// no domain maps to any more, is retired for the domain that dropped it.
	// A restored base lands the coverage of a file no domain includes under the empty domain key, so the rows
	// of that key count for every domain (they stay in the build database; the export omits them).
	all, err := st.ListCoverage("")
	if err != nil {
		return fmt.Errorf("scan: list coverage: %w", err)
	}
	var cov []store.CoverageRow
	for _, c := range all {
		if c.DomainKey == d.Key || c.DomainKey == "" {
			cov = append(cov, c)
		}
	}
	now := d.Scan
	dropped := outOfScopeOfCoverage(cov, func(p string) bool { _, ok := modes[p]; return ok }, &now)
	if len(dropped) == 0 {
		return nil
	}
	if r.rep.droppedScope == nil {
		r.rep.droppedScope = map[string]bool{}
	}
	// The snapshot omits a path's coverage records (they carry no domain) only when NO domain of the current
	// manifest includes the path: a file another domain now includes keeps its coverage, or that domain
	// would send it to the model again.
	for _, p := range dropped {
		included := false
		for i := range r.m.Domains {
			if graph.InScope(p, &r.m.Domains[i].Scan) {
				included = true
				break
			}
		}
		if !included {
			r.rep.droppedScope[p] = true
		}
	}
	rev, _, err := st.ClaimRevision(store.RevisionClaim{
		DomainKey: d.Key, AfterSHA: r.head, TriggerKind: "manual", Mode: "incremental",
		Metadata: `{"kind":"scan"}`,
	})
	if err != nil {
		return fmt.Errorf("scan: claim revision to retire out-of-scope files: %w", err)
	}
	_, err = r.g.RetireOutOfScopeFilesAt(d.Key, rev, dropped)
	return err
}

// commitModes includes symlinks and submodules. Staged changes must not affect
// which files are considered deleted at the revision being scanned.
func commitModes(root, rev string) (map[string]string, error) {
	raw, err := gitutil.RunRaw(root, "ls-tree", "-r", "-z", rev)
	if err != nil {
		return nil, fmt.Errorf("scan: list tree at %s: %w", rev, err)
	}
	modes := map[string]string{}
	for _, record := range strings.Split(raw, "\x00") {
		meta, path, ok := strings.Cut(record, "\t")
		if ok {
			mode, _, _ := strings.Cut(meta, " ")
			modes[path] = mode
		}
	}
	return modes, nil
}

type trackedEntry struct{ mode, blob string }

func trackedIndex(root string) (map[string]trackedEntry, error) {
	out, err := gitutil.RunRaw(root, "-c", "core.quotePath=false", "ls-files", "-s", "-z")
	if err != nil {
		return nil, fmt.Errorf("scan: list tracked files: %w", err)
	}
	files := map[string]trackedEntry{}
	for _, rec := range strings.Split(out, "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		mode, rest, _ := strings.Cut(meta, " ")
		blob, stage, _ := strings.Cut(rest, " ")
		if mode != "" && stage == "0" {
			files[p] = trackedEntry{mode, blob}
		}
	}
	return files, nil
}

// StoreBuildOptions steer BuildWithStore.
type StoreBuildOptions struct {
	Lookup       snapshot.LookupConfig
	TargetSha    string
	TargetBranch string
	Put          snapshot.PutOptions
}

// BuildWithStore finds the best base for in.Sha in st (spec 4.3), builds the
// snapshot from it and stores the result. A sha that already has a snapshot is
// returned as is: no build, nil BuildResult. A build with failed files is not
// stored (ErrIncomplete, with the report) unless in.AllowPartial.
func BuildWithStore(ctx context.Context, st snapshot.Store, in BuildInput, so StoreBuildOptions) (snapshot.PutResult, *BuildResult, error) {
	if !snapshot.ValidCodeSha(in.Sha) {
		return snapshot.PutResult{}, nil, snapshot.ErrBadSha
	}
	baseID := ""
	if in.Base == nil {
		ans, err := snapshot.Lookup(ctx, st, in.CodeRepo, snapshot.LookupQuery{Repo: in.Repo, Sha: in.Sha,
			TargetSha: so.TargetSha, TargetBranch: so.TargetBranch}, so.Lookup)
		switch {
		case err == nil && ans.Match == snapshot.MatchExact:
			_, e, gerr := st.Get(ctx, in.Repo, in.Sha)
			return snapshot.PutResult{Entry: e}, nil, gerr // already built: nothing to do
		case err == nil:
			files, _, gerr := st.Get(ctx, in.Repo, ans.CodeSha)
			if gerr != nil {
				return snapshot.PutResult{}, nil, gerr
			}
			in.Base, baseID = &Base{CodeSha: ans.CodeSha, Files: files}, ans.SnapshotID
		case errors.Is(err, snapshot.ErrNoSnapshot):
			// no base: full scan
		default:
			return snapshot.PutResult{}, nil, err
		}
	} else if id, err := in.Base.Files.ContentID(); err == nil {
		baseID = id
	}
	res, err := BuildSnapshot(ctx, in)
	if err != nil {
		return snapshot.PutResult{}, res, err
	}
	if res.Partial && !in.AllowPartial {
		why := fmt.Sprintf("%d files failed extraction", len(res.Failed))
		if len(res.Failed) == 0 {
			why = strings.Join(res.QualityWarnings, "; ")
		}
		return snapshot.PutResult{}, res, fmt.Errorf("%w: %s", ErrIncomplete, why)
	}
	po := so.Put
	// A build that fell back to a full scan (the base commit was missing) has
	// no base to record.
	if !res.Incremental {
		po.Base = ""
	} else if po.Base == "" {
		po.Base = baseID
	}
	if po.Producer == "" {
		po.Producer = in.Producer
	}
	if po.Producer == "" {
		po.Producer = "chronicle-scan"
	}
	pr, err := st.Put(ctx, in.Repo, in.Sha, res.Files, po)
	return pr, res, err
}

// goneFiles lists the paths a change removed from the tree: deleted files and
// the old side of renames, restricted to the domain's own files in a
// multi-domain repository.
func goneFiles(changed []gitdiff.ChangedFile, multi bool, m *manifest.Manifest, domainKey string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] || (multi && m != nil && m.DomainForFile(p) != domainKey) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, f := range changed {
		if f.Status == "D" {
			add(f.Path)
		} else if f.OldPath != "" && f.OldPath != f.Path {
			add(f.OldPath)
		}
	}
	sort.Strings(out)
	return out
}

// configConsumers lists the source files whose use of an address is read from
// one of the changed config files, or from a key those files no longer hold.
func configConsumers(t *graph.ConfigHosts, changed map[string]bool) []string {
	if t == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, u := range t.Uses {
		if _, _, e, ok := t.ResolveSymbol(u.File, u.Symbol); !ok || changed[e.File] {
			add(u.File)
		}
	}
	for _, b := range t.Clients {
		if b.Key == "" {
			continue
		}
		if e, ok := t.Lookup(b.File, b.Key); !ok || changed[e.File] {
			add(b.File)
		}
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// keyConsumers lists the candidate source files that write, as text, a key or
// variable name defined by one of the changed config files: whichever
// language reads it, such a file may build its call from the new value.
func keyConsumers(root string, t *graph.ConfigHosts, changed map[string]bool, candidates []string) []string {
	if t == nil {
		return nil
	}
	var needles []string
	seen := map[string]bool{}
	for _, e := range t.Entries {
		if !changed[e.File] || seen[e.Key] || len(e.Key) < 5 {
			continue
		}
		seen[e.Key] = true
		needles = append(needles, e.Key)
		if i := strings.LastIndexAny(e.Key, ".:"); i > 4 { // the prefix of a bound options class
			needles = append(needles, e.Key[:i])
		}
	}
	if len(needles) == 0 {
		return nil
	}
	var out []string
	for _, p := range candidates {
		if IsConfigFile(p) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil || len(body) > maxConfigBytes {
			continue
		}
		for _, n := range needles {
			if bytes.Contains(body, []byte(n)) {
				out = append(out, p)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}
