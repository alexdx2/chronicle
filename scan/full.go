package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/headless"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// FullOptions drive one full scan: a repository from an empty database to a
// complete graph without an agent.
type FullOptions struct {
	planOnly bool
	packIDs  []string
	OnStage  func(string)
	// RepoRoot is the working copy at the commit being scanned; the caller has
	// already done paths.SetProjectRoot(RepoRoot).
	RepoRoot    string
	ProjectPath string
	// Domain restricts the scan to one manifest domain (key or name); empty
	// means every domain of the manifest.
	Domain        string
	Backend       llm.Backend
	Concurrency   int // 0 -> 2
	ContextWindow int
	FileTimeout   time.Duration
	NoExtract     bool // structural pass only
	// Catalog supplies the tech packs; nil -> built-in packs plus the project's
	// <chronicle dir>/packs.
	Catalog *prompts.Catalog
	// Deps, when set, is written as role-deps extractions after the structural
	// pass of each domain (only the manifests the domain owns).
	Deps *deps.Report
	// Profile and Inventory, when Profile is set, feed the deterministic layer
	// checks that run after extraction (FullReport.Checks).
	Profile   *Profile
	Inventory *Inventory
	// ScopeSource says where the scan scope came from (ProfileFile.ScopeSource:
	// model | seed | repo | base). The scope check reports a scope the user
	// wrote ("repo") as a fact, not a failure.
	ScopeSource string
	// OnFiles is called after each committed wave with that wave's metrics.
	OnFiles func([]FileMetric)
	// OnFileDone is called when a file's extraction finishes, before its wave
	// is committed (progress only; may be called concurrently).
	OnFileDone func(path, status string)
	// OnPlan is called once per domain, after the files to send are known and
	// before the first request to the model.
	OnPlan func(Plan)
	// OnFacts is called for each file of a committed wave with the model's facts
	// counted by FactGroup (only for files that have any). They are the facts the
	// model stated, not graph nodes: resolution happens after the last wave.
	OnFacts func(path string, groups map[string]int)
}

// Plan is what a domain's scan is about to do, for progress reporting.
type Plan struct {
	Domain         string
	InScope        int // files to consider (a full scan: the scan scope; an incremental one: the changed and retried files)
	AlreadyCovered int // of them, covered at the same blob (a restored build state included)
	ToSend         int // going to the model
	// Layers counts the files going to the model per extraction layer
	// (LayerNames); nil when none go.
	Layers map[string]int `json:"layers,omitempty"`
}

// FailedFile is a file the scan could not finish, or deliberately passed over.
type FailedFile struct {
	Path   string `json:"path"`
	Error  string `json:"error"`
	Domain string `json:"domain,omitempty"`
}

// DomainReport is what one domain's scan did.
type DomainReport struct {
	Domain         string `json:"domain"`
	InScope        int    `json:"in_scope"`
	AlreadyCovered int    `json:"already_covered"`
	Sent           int    `json:"sent"`
	// Extracted counts the sent files the model handled to the end (any
	// artifact status except failed, cancelled and intentionally skipped).
	Extracted int `json:"extracted"`
	// Retired counts the edges and nodes the files read (or deleted) in this
	// run no longer state and that no other live evidence backs.
	Retired            int                     `json:"retired"`
	Structural         *graph.StructuralResult `json:"structural,omitempty"`
	UnmatchedHTTPCalls int                     `json:"unmatched_http_calls"`
}

// FullReport is the outcome of FullScan. On error or cancellation the report
// is partial and the state on disk is fit to resume from.
type FullReport struct {
	droppedScope    map[string]bool
	HeadSHA         string         `json:"head_sha"`
	ManifestCreated bool           `json:"manifest_created"`
	Domains         []DomainReport `json:"domains"`
	Failed          []FailedFile   `json:"failed"`
	Skipped         []FailedFile   `json:"skipped"` // intentional skips (file too large, binary), not errors
	Metrics         []FileMetric   `json:"metrics"`
	Limitations     []string       `json:"limitations"`
	Checks          []LayerCheck   `json:"checks,omitempty"`
	// Ledger holds what the scan did with every fact (graph/ledger.go); the
	// caller writes ledger.jsonl from it.
	Ledger *graph.Ledger `json:"-"`
	// ModelCoverage says how much the model found; QualityWarnings are the
	// limitations that are about answer quality (they are also in Limitations).
	ModelCoverage        ModelCoverage `json:"model_coverage"`
	QualityWarnings      []string      `json:"quality_warnings"`
	UnsupportedEndpoints int           `json:"unsupported_endpoints,omitempty"` // model endpoint claims graded unsupported in this run
	// Complete: every planned file was processed without failure, the
	// structural pass finished everywhere and the context was not cancelled.
	// How much the model found does not enter into it, with one exception: a
	// domain none of whose stored readings holds a fact stated by the model
	// although allEmptyIncomplete or more of its files were read by the model
	// makes the run incomplete.
	Complete bool `json:"complete"`
	// ReplayHashMisses and PromptSHAMismatch: see headless.RunResult; set only
	// for a replay of a recorded directory.
	ReplayHashMisses  *int   `json:"replay_hash_misses,omitempty"`
	PromptSHAMismatch string `json:"prompt_sha_mismatch,omitempty"`

	refused bool // the all-empty condition holds in some domain
}

// allEmptyIncomplete is the number of files read by the model from which a
// domain without any fact stated by the model makes the run incomplete.
const allEmptyIncomplete = 10

// ModelCoverage counts model outcomes and deliberately skipped files. Empty
// counts the answers that held no fact (whatever the deterministic merge then
// added); EmptyWithCandidates those among them where the parser found facts.
type ModelCoverage struct {
	Sent                int `json:"sent"`
	WithFacts           int `json:"with_facts"`
	Empty               int `json:"empty"`
	EmptyWithCandidates int `json:"empty_with_candidates"`
	Failed              int `json:"failed"`
	Skipped             int `json:"skipped"` // deliberately not sent
}

// domainReading is what the model returned for the files of one domain in this run.
type domainReading struct {
	cov ModelCoverage
}

// allEmptyWarning words the finding that the model returned nothing for n
// files. The domain is named when the manifest has several.
func allEmptyWarning(n int, domain string, multi bool) string {
	w := fmt.Sprintf("the model returned no facts for any of %d files", n)
	if multi {
		w += " in domain " + domain
	}
	return w
}

// qualityWarnings are the limitations about answer quality. A refused domain
// (refused: domain -> the files of it the model has read) states the refusal's
// reason whether or not this run sent anything; a domain that is not refused
// but in which this run's answers held no fact carries the warning alone.
func qualityWarnings(c ModelCoverage, perDomain map[string]*domainReading, keys []string, refused map[string]int, multi bool) []string {
	out := []string{}
	if c.EmptyWithCandidates > 0 {
		out = append(out, fmt.Sprintf("%d files: the model found nothing where the deterministic pass found facts", c.EmptyWithCandidates))
	}
	for _, k := range keys {
		if n, ok := refused[k]; ok {
			out = append(out, allEmptyWarning(n, k, multi))
		} else if d := perDomain[k]; d != nil && d.cov.Sent > 0 && d.cov.WithFacts == 0 && d.cov.Empty > 0 {
			out = append(out, allEmptyWarning(d.cov.Sent, k, multi))
		}
	}
	return out
}

// allEmpty: some domain the run looked at was refused — none of its stored
// readings holds a fact the model stated although allEmptyIncomplete or more
// of its files have been read by the model, in this run or earlier ones.
func (rep *FullReport) allEmpty() bool { return rep.refused }

// readByModel lists the files of a domain with a model reading that is neither
// a skip nor a failure, from this run and earlier ones.
func (r *fullRun) readByModel(domain string) ([]string, error) {
	cov, err := r.g.Store().ListCoverage(domain)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, c := range cov {
		if c.ExtractorID == scanExtractorID && c.Status != "skipped" && c.Status != "failed" {
			files = append(files, c.FilePath)
		}
	}
	return files, nil
}

// domain returns the reading this run accumulates for a domain.
func (r *fullRun) domain(key string) *domainReading {
	if r.reading == nil {
		r.reading = map[string]*domainReading{}
	}
	if r.reading[key] == nil {
		r.reading[key] = &domainReading{}
	}
	return r.reading[key]
}

// noteDomain registers a domain the run looked at, in order; finish judges
// each of them, whether or not the run sent any of its files.
func (r *fullRun) noteDomain(key string) {
	for _, k := range r.domainKeys {
		if k == key {
			return
		}
	}
	r.domainKeys = append(r.domainKeys, key)
}

// refusedDomain judges one domain by its stored readings. The domain is
// refused when no reading of a file the model has read holds a fact the model
// stated and allEmptyIncomplete or more of its source files (sourceFiles) have
// been read; the count of the files read is returned. Their coverage rows are then removed — none of
// them holds a model fact — so the next run sends the files again and the
// condition persists until the model answers.
//
// A read file with no stored reading (the base of an incremental build is
// restored from a snapshot, which carries coverage but not readings) is not
// known to be empty, so a domain with such a file is not refused.
func (r *fullRun) refusedDomain(key string) (int, bool, error) {
	st := r.g.Store()
	stated, unstored, err := st.ModelStatedFact(key, scanExtractorID)
	if err != nil || stated || unstored > 0 {
		return 0, false, err
	}
	read, err := r.readByModel(key)
	if err != nil || sourceFiles(read) < allEmptyIncomplete {
		return 0, false, err
	}
	return len(read), true, st.DeleteCoverageOf(key, scanExtractorID, read)
}

// sourceFiles counts the files that are not data or documents (lexicon non_code_exts). A manifest or a configuration
// document is read by the model too, and "nothing to state" is its expected answer: a repository of deployment
// manifests is not a silent model, so only source files count towards allEmptyIncomplete.
func sourceFiles(files []string) int {
	lx, n := lexicon.Default(), 0
	for _, f := range files {
		if !lx.NonCodeExt(f) {
			n++
		}
	}
	return n
}

// finish fills the report's closing fields from what the run accumulated. A
// store error while judging the model's output is returned.
func (r *fullRun) finish(ctx context.Context, runErr error) error {
	if r.o.planOnly {
		return nil
	}
	rep := r.rep
	r.coverage.Skipped = len(rep.Skipped)
	rep.ModelCoverage = r.coverage
	refused := map[string]int{}
	var ferr error
	for _, k := range r.domainKeys {
		n, yes, err := r.refusedDomain(k)
		if yes {
			refused[k] = n
			rep.refused = true
		}
		if err != nil && ferr == nil {
			ferr = fmt.Errorf("scan: judge the model's output in domain %s: %w", k, err)
		}
	}
	rep.QualityWarnings = qualityWarnings(r.coverage, r.reading, r.domainKeys, refused, len(r.m.Domains) > 1)
	rep.Limitations = append(append(r.extra, limitationsFor(r.structuralOK, len(rep.Failed))...), rep.QualityWarnings...)
	if st, ok := llm.ReplayStatsOf(r.o.Backend); ok {
		n := st.HashMisses
		rep.ReplayHashMisses, rep.PromptSHAMismatch = &n, st.PromptSHAMismatch
		if line := st.Limitation(); line != "" {
			rep.Limitations = append(rep.Limitations, line)
		}
	}
	rep.Complete = runErr == nil && ferr == nil && ctx.Err() == nil && len(rep.Failed) == 0 && r.structuralOK && !rep.refused
	return ferr
}

// scanExtractorID and the version string are the coverage identity the
// headless pipeline records; a file is "done" when both match and its blob is
// unchanged.
const scanExtractorID = "chronicle-scan"

// FullScan takes the repository at o.RepoRoot's HEAD from nothing (or from a
// partly finished earlier run in the same database) to a full graph: manifest
// bootstrap, structural pass, then LLM extraction of every in-scope file that
// has no coverage at its current blob.
func FullScan(ctx context.Context, g *graph.Graph, o FullOptions) (*FullReport, error) {
	rep := &FullReport{Domains: []DomainReport{}, Failed: []FailedFile{}, Skipped: []FailedFile{}, Metrics: []FileMetric{}, Limitations: []string{}, QualityWarnings: []string{}}
	if g == nil {
		return rep, errors.New("scan: FullScan needs a graph")
	}
	rep.Ledger = g.Ledger()
	if o.Backend == nil && !o.NoExtract && !o.planOnly {
		return rep, errors.New("scan: FullScan needs a backend unless NoExtract is set")
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 2
	}

	head, err := gitutil.Run(o.RepoRoot, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return rep, fmt.Errorf("scan: resolve HEAD in %s: %w", o.RepoRoot, err)
	}
	rep.HeadSHA = head

	boot, err := BootstrapManifest(BootstrapInput{RepoRoot: o.RepoRoot, ProjectPath: o.ProjectPath})
	if err != nil {
		return rep, err
	}
	rep.ManifestCreated = boot.Created
	m, err := manifest.LoadFile(boot.Path)
	if err != nil {
		return rep, fmt.Errorf("scan: load manifest: %w", err)
	}
	domains, err := selectDomains(m, boot, o.Domain)
	if err != nil {
		return rep, err
	}

	// The dependency layer is deterministic (no model): a plain scan builds
	// it the way the layered build does, so manifests yield package nodes
	// and DEPENDS_ON edges on every path.
	if o.Deps == nil {
		inv := o.Inventory
		if inv == nil {
			var err error
			if inv, err = BuildInventory(o.RepoRoot, defaultMaxFileBytes); err != nil {
				return rep, err
			}
		}
		dr, err := deps.ScanWithOptions(o.RepoRoot, inv.Manifests, deps.Options{RepoName: boot.Domain, AllFiles: inv.DepsFiles()})
		if err != nil {
			return rep, err
		}
		o.Deps = &dr
	}

	run := &fullRun{g: g, o: o, m: m, env: Env{RepoDir: o.RepoRoot, ManifestPath: boot.Path}, head: head, rep: rep}
	var runErr error
	for _, d := range domains {
		if runErr = ctx.Err(); runErr != nil {
			break
		}
		if runErr = run.scanDomain(ctx, d, len(m.Domains) > 1); runErr != nil {
			break
		}
	}
	if ferr := run.finish(ctx, runErr); ferr != nil && runErr == nil {
		runErr = ferr
	}
	return rep, runErr
}

// selectDomains picks the domains to scan: the one asked for, or all of them
// with the bootstrap's chosen domain first and the rest by key, so the order
// does not depend on map iteration in the manifest package.
func selectDomains(m *manifest.Manifest, boot BootstrapResult, want string) ([]manifest.DomainEntry, error) {
	if want != "" {
		for _, byKey := range []bool{true, false} { // the key first: a display name may equal another domain's key
			for _, d := range m.Domains {
				if byKey && d.DomainKey() == want || !byKey && d.Name == want {
					return []manifest.DomainEntry{d}, nil
				}
			}
		}
		return nil, fmt.Errorf("scan: manifest has no domain %q", want)
	}
	all := append([]manifest.DomainEntry(nil), m.Domains...)
	sort.SliceStable(all, func(i, j int) bool {
		if (all[i].Key == boot.Domain) != (all[j].Key == boot.Domain) {
			return all[i].Key == boot.Domain
		}
		return all[i].Key < all[j].Key
	})
	return all, nil
}

// fullRun carries what the domains of one FullScan share and accumulate.
type fullRun struct {
	g          *graph.Graph
	o          FullOptions
	m          *manifest.Manifest
	prevM      *manifest.Manifest // the base build's manifest (incremental only)
	extracted  []string           // paths extracted by the latest extract call
	env        Env
	head       string
	rep        *FullReport
	coverage   ModelCoverage
	reading    map[string]*domainReading // by domain
	domainKeys []string                  // the domains the run looked at, in order

	extra        []string // limitations beyond limitationsFor's
	cat          *prompts.Catalog
	structuralOK bool
	started      bool                          // at least one domain began, so structuralOK is meaningful
	configs      map[string]*graph.ConfigHosts // per domain, read by readConfig
}

// guide is the per-file guide set of this run: one catalog, the manifest's
// technologies. Extraction and the staleness test share it, so the version a
// file is recorded at is the version it is compared against.
func (r *fullRun) guide() (*headless.GuideSet, error) {
	if r.cat == nil {
		cat := r.o.Catalog
		if cat == nil {
			cat = prompts.BuiltinCatalog()
			if err := cat.AddProjectPacks(filepath.Join(paths.DirAt(r.o.RepoRoot), "packs")); err != nil {
				return nil, fmt.Errorf("scan: project packs: %w", err)
			}
		}
		r.cat = cat
	}
	tech := r.o.packIDs
	if tech == nil {
		tech = append([]string{}, r.m.Tech...)
		if r.o.Profile != nil {
			tech = append(tech, techIDs(*r.o.Profile)...) // the profile's pack choices join the manifest's technologies
		}
	}
	return headless.NewGuide(r.cat, tech), nil
}

func versionFrom(guide *headless.GuideSet, root string) func(string) string {
	suffix := ScanConfigVersion(root)
	return func(path string) string {
		_, refs := guide.For(path)
		return headless.ExtractorVersion(refs) + suffix
	}
}

func (r *fullRun) addExtra(s string) {
	for _, e := range r.extra {
		if e == s {
			return
		}
	}
	r.extra = append(r.extra, s)
}

// scanDomain runs the structural pass and the extraction for one domain. The
// error is the run's (cancellation or infrastructure); failed files are not.
func (r *fullRun) scanDomain(ctx context.Context, d manifest.DomainEntry, multi bool) error {
	if !r.started {
		r.started = true
		r.structuralOK = true
	}
	dr := DomainReport{Domain: d.Key}
	defer func() { r.rep.Domains = append(r.rep.Domains, dr) }()
	r.noteDomain(d.Key)

	if !r.o.planOnly {
		// Legacy structural rows at an extension-less path are closed once, before the structural phase: it reads
		// their real files in scope whatever their hash says, and ends by retiring what only the closed rows backed.
		modes, err := commitModes(r.o.RepoRoot, r.head)
		if err != nil {
			return err
		}
		repairCfg, _ := r.m.ScanConfigFor(d.DomainKey())
		if err := repairEvidencePathsOfTracked(r.g, d.Key, r.head, modes, repairCfg); err != nil {
			return err
		}
		// Structural pass: no model, no previous scan needed. A failure here is not
		// fatal — extraction does not depend on it — but the scan is then incomplete.
		sr, serr := r.env.StructuralPhase(r.g, d.Key, r.head, -1, true)
		dr.Structural = sr
		switch {
		case serr != nil:
			r.structuralOK = false
			r.addExtra("structural pass failed: " + serr.Error())
		case sr != nil && !sr.Complete:
			r.structuralOK = false
		}
		// The manifest's infrastructure (brokers, caches, databases) is part of
		// the structural picture: without a model run nothing else would create
		// those nodes, and C1 would say the system touches nothing.
		if sr != nil {
			if err := r.g.EnsureManifestInfra(d.Key, sr.RevisionID, r.m); err != nil {
				r.addExtra("manifest infrastructure: " + err.Error())
			}
			if _, err := r.g.EnsureManifestProduct(d.Key, sr.RevisionID, r.m); err != nil {
				r.addExtra("manifest product: " + err.Error())
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	scanCfg, _ := r.m.ScanConfigFor(d.DomainKey())
	list, err := r.inScopeFiles(d, scanCfg, multi)
	if err != nil {
		return err
	}
	dr.InScope = len(list)

	st := r.g.Store()
	guide, err := r.guide()
	if err != nil {
		return err
	}
	table, err := r.readConfig(domainRef{key: d.Key, multi: multi})
	if err != nil {
		return err
	}
	if !r.o.planOnly {
		if err := r.retireDeleted(d, &dr); err != nil {
			return err
		}
	}
	todo, done, err := pendingFiles(st, d.Key, r.o.RepoRoot, list, versionFrom(guide, r.o.RepoRoot))
	if err != nil {
		return err
	}
	pending := r.pendingReadings(d)
	todo, done = forceConfigConsumers(r.o.RepoRoot, table, list, todo, done, pending)
	dr.AlreadyCovered = len(done)
	dr.Sent = len(todo)
	if r.o.OnPlan != nil {
		send := len(todo)
		if r.o.NoExtract {
			send = 0
		}
		var layers map[string]int
		if send > 0 {
			layers = layerCounts(todo)
		}
		r.o.OnPlan(Plan{Domain: d.Key, InScope: len(list), AlreadyCovered: len(done), ToSend: send, Layers: layers})
	}

	if r.o.planOnly {
		return nil
	}
	if err := reopenObligations(st, d.Key, r.head, done); err != nil {
		return err
	}
	switch {
	case r.o.NoExtract:
		dr.Sent = 0
		r.addExtra("semantic extraction not run (structural pass only)")
	case len(todo) == 0:
		// Readings an interrupted run left unresolved are resolved (and what
		// they no longer state retired) although nothing is left to send.
		if len(pending) > 0 {
			if err := r.extract(ctx, d, nil, &dr, guide, true); err != nil {
				return err
			}
		}
		r.addExtra("nothing to extract: every in-scope file already covered at its current blob")
	default:
		if err := r.extract(ctx, d, todo, &dr, guide, true); err != nil {
			return err
		}
	}

	// Dependencies are written after extraction so a manifest's service node
	// (minted by the model's declares_service) exists: its edges then start
	// there and the model's and the deps pass's DEPENDS_ON are one edge.
	if err := r.writeDeps(d, multi); err != nil {
		return err
	}
	r.runChecks(d, dr, scanCfg, multi)
	unmatched, _ := r.g.FindUnmatchedHTTPCalls(d.Key)
	dr.UnmatchedHTTPCalls = len(unmatched)
	return ctx.Err()
}

// pendingReadings lists the files of d whose readings wait to be resolved at
// the current tree (an earlier run was cut before its resolve).
func (r *fullRun) pendingReadings(d manifest.DomainEntry) []string {
	var rev int64
	if row, err := r.g.Store().GetRevisionBySHA(d.Key, r.head); err == nil && row != nil {
		rev = row.RevisionID
	}
	files, err := r.g.ResolvableFiles(d.Key, rev)
	if err != nil {
		return nil
	}
	return files
}

// forceConfigConsumers moves the consumers of a config file that is about to be
// read again, or whose reading is waiting to be resolved, from done to todo, as
// the snapshot build does: a call whose address comes from the config rests on
// a config_value row that only resolving its consumer rewrites, so re-reading
// the config alone would retire a call whose code and value did not change. A
// consumer whose own reading is pending resolve restates the row already.
func forceConfigConsumers(root string, table *graph.ConfigHosts, list, todo, done, pending []string) ([]string, []string) {
	changed := map[string]bool{}
	for _, p := range todo {
		if IsConfigFile(p) {
			changed[p] = true
		}
	}
	inPending := map[string]bool{}
	for _, p := range pending {
		inPending[p] = true
		if IsConfigFile(p) {
			changed[p] = true
		}
	}
	if len(changed) == 0 || len(done) == 0 {
		return todo, done
	}
	force := map[string]bool{}
	for _, p := range configConsumers(table, changed) {
		force[p] = true
	}
	for _, p := range keyConsumers(root, table, changed, list) {
		force[p] = true
	}
	inTodo := map[string]bool{}
	for _, p := range todo {
		inTodo[p] = true
	}
	var still []string
	for _, p := range done {
		if force[p] && !inTodo[p] && !inPending[p] {
			todo = append(todo, p)
		} else {
			still = append(still, p)
		}
	}
	sort.Strings(todo)
	return todo, still
}

// retireDeleted takes out of the graph what only files deleted from the tree
// vouched for: the domain's coverage rows name every file an earlier scan read,
// those no longer tracked are gone, their evidence goes stale, the facts nothing
// else backs are retired, and the coverage rows are dropped.
func (r *fullRun) retireDeleted(d manifest.DomainEntry, dr *DomainReport) error {
	st := r.g.Store()
	cov, err := st.ListCoverage(d.Key)
	if err != nil {
		return fmt.Errorf("scan: list coverage: %w", err)
	}
	backing, err := st.BackingFilePaths(d.Key)
	if err != nil {
		return err
	}
	tracked, err := commitModes(r.o.RepoRoot, r.head)
	if err != nil {
		return err
	}
	lx := lexicon.Default()
	goneSet := map[string]bool{}
	// A live code-reader row on a path the commit does not carry and no coverage names (the file was deleted
	// before the snapshot's commit) is a deleted file like any other.
	unlisted, err := r.g.UnlistedCodeReaderPaths(d.Key, trackedBlobOf(tracked))
	if err != nil {
		return err
	}
	for _, p := range unlisted {
		goneSet[p] = true
	}
	for _, c := range cov {
		if _, ok := tracked[c.FilePath]; !ok || lx.InSkippedDir(c.FilePath) {
			goneSet[c.FilePath] = true
		}
	}
	for p := range backing {
		if lx.InSkippedDir(p) {
			goneSet[p] = true
		}
	}
	// What the domain's manifest no longer includes is not deleted (the file is in the commit and another
	// domain may scan it): this domain's own facts on it are retired, the way a refresh --sweep does.
	scanCfg, _ := r.m.ScanConfigFor(d.DomainKey())
	outOfScope := outOfScopeOfCoverage(cov, func(p string) bool { _, ok := tracked[p]; return ok }, scanCfg)
	if len(outOfScope) > 0 {
		rev, _, err := st.ClaimRevision(store.RevisionClaim{
			DomainKey: d.Key, AfterSHA: r.head, TriggerKind: "manual", Mode: "incremental",
			Metadata: `{"kind":"scan"}`,
		})
		if err != nil {
			return fmt.Errorf("scan: claim revision to retire out-of-scope files: %w", err)
		}
		if _, err := r.g.RetireOutOfScopeFilesAt(d.Key, rev, outOfScope); err != nil {
			return err
		}
	}
	return r.retireGoneFiles(d, dr, sortedMapKeys(goneSet))
}

// skippedDirPaths are the files of the domain that a scan once read or that back
// a fact and that lie under a skipped directory: output or vendored code states
// nothing, whatever an earlier scan read.
func skippedDirPaths(st *store.Store, domainKey string) ([]string, error) {
	cov, err := st.ListCoverage(domainKey)
	if err != nil {
		return nil, fmt.Errorf("scan: list coverage: %w", err)
	}
	backing, err := st.BackingFilePaths(domainKey)
	if err != nil {
		return nil, err
	}
	lx := lexicon.Default()
	set := map[string]bool{}
	for _, c := range cov {
		if lx.InSkippedDir(c.FilePath) {
			set[c.FilePath] = true
		}
	}
	for p := range backing {
		if lx.InSkippedDir(p) {
			set[p] = true
		}
	}
	return sortedMapKeys(set), nil
}

// retireSkippedDirs retires what files of skipped directories vouched for. The
// full scan does it through retireDeleted; an incremental build calls it alone.
func (r *fullRun) retireSkippedDirs(d manifest.DomainEntry, dr *DomainReport) error {
	gone, err := skippedDirPaths(r.g.Store(), d.Key)
	if err != nil {
		return err
	}
	return r.retireGoneFiles(d, dr, gone)
}

// retireGoneFiles: the evidence of the files goes stale, the facts nothing else
// backs are retired, and the coverage rows are dropped.
func (r *fullRun) retireGoneFiles(d manifest.DomainEntry, dr *DomainReport, gone []string) error {
	st := r.g.Store()
	if len(gone) == 0 {
		return nil
	}
	if _, _, _, err := st.MarkEvidenceStaleByFiles(gone); err != nil {
		return fmt.Errorf("scan: mark deleted files' evidence stale: %w", err)
	}
	var revID int64
	if rev, err := st.GetRevisionBySHA(d.Key, r.head); err == nil {
		revID = rev.RevisionID
	} else if !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("scan: look up revision at %s: %w", ShortSHA(r.head), err)
	}
	e, n, err := st.RetireUnbackedByDeletedFiles(d.Key, gone, revID)
	if err != nil {
		return fmt.Errorf("scan: retire deleted files' facts: %w", err)
	}
	if _, err := r.g.SettleStemKeysOfDeleted(d.Key, gone, revID); err != nil {
		return fmt.Errorf("scan: settle the keys of files that shared a stem with a deleted one: %w", err)
	}
	dr.Retired += int(e + n)
	return st.DeleteCoverageFiles(d.Key, gone)
}

// writeDeps stores the dependency extractions of the manifests this domain
// owns, on the revision of head (claimed the way the headless run claims it,
// so the extraction that preceded it joins the same row).
func (r *fullRun) writeDeps(d manifest.DomainEntry, multi bool) error {
	if r.o.Deps == nil {
		return nil
	}
	own := deps.Report{Warnings: r.o.Deps.Warnings}
	for _, p := range r.o.Deps.Publishes {
		if !multi || r.m.DomainForFile(p.File) == d.Key {
			own.Publishes = append(own.Publishes, p)
		}
	}
	for _, dep := range r.o.Deps.Depends {
		if !multi || r.m.DomainForFile(dep.File) == d.Key {
			own.Depends = append(own.Depends, dep)
		}
	}
	rev, _, err := r.g.Store().ClaimRevision(store.RevisionClaim{
		DomainKey: d.Key, AfterSHA: r.head, TriggerKind: "manual", Mode: "incremental",
		Metadata: `{"kind":"scan"}`,
	})
	if err != nil {
		return fmt.Errorf("scan: claim revision for dependencies: %w", err)
	}
	var includeDev bool
	if cfg, ok := r.m.ScanConfigFor(d.DomainKey()); ok && cfg != nil {
		includeDev = cfg.IncludeDevDeps
	}
	if _, err := r.g.WriteDepsExtractionsOpts(d.Key, rev, own, graph.DepsOptions{IncludeDevDeps: includeDev}); err != nil {
		return fmt.Errorf("scan: write dependencies of %s: %w", d.Key, err)
	}
	return nil
}

// runChecks appends the layer checks of the finished domain. The domain's
// own report entry joins r.rep.Domains only when scanDomain returns, so the
// checks read a view that already includes it (the coverage check counts
// the files it sent).
func (r *fullRun) runChecks(d manifest.DomainEntry, dr DomainReport, scanCfg *manifest.ScanConfig, multi bool) {
	if r.o.Profile == nil || r.o.Inventory == nil {
		return
	}
	view := *r.rep
	view.Domains = append(append([]DomainReport{}, r.rep.Domains...), dr)
	var owns func(string) bool
	if multi {
		owns = func(p string) bool { return r.m.DomainForFile(p) == d.Key }
	}
	r.rep.Checks = append(r.rep.Checks, LayerChecksScopedFrom(r.g, d.Key, *r.o.Profile, &view, r.o.Inventory, scanCfg, owns, r.o.ScopeSource == "repo")...)
}

// pendingFiles splits candidates into the files the model still has to see
// (todo) and those a finished chronicle-scan observation already covers at the
// file's current blob and at the coverage version versionFor gives for it
// (done). Order is kept.
func pendingFiles(st *store.Store, domainKey, root string, candidates []string, versionFor func(path string) string) (todo, done []string, err error) {
	cov, err := st.ListCoverage("")
	if err != nil {
		return nil, nil, fmt.Errorf("scan: list coverage: %w", err)
	}
	type coveredAt struct{ blob, version string }
	covered := map[string]coveredAt{} // path -> a finished chronicle-scan observation
	// A snapshot without nodes restores its coverage under no domain; such
	// rows count unless the domain has its own row for the file.
	own := map[string]bool{}
	for _, c := range cov {
		if c.ExtractorID != scanExtractorID || (c.DomainKey != domainKey && c.DomainKey != "") {
			continue
		}
		if c.DomainKey == "" && own[c.FilePath] {
			continue
		}
		own[c.FilePath] = own[c.FilePath] || c.DomainKey != ""
		blob := c.BlobSHA
		if blob == "" && c.HasFileBlob {
			// Restored from a snapshot that did not say which blob the model
			// read: whether the file is pending is decided from the file-level
			// blob, as it was before snapshots named one per extractor. Only
			// the freshness report calls that coverage unknown.
			blob = c.FileBlobSHA
		}
		covered[c.FilePath] = coveredAt{blob, c.ExtractorVersion}
	}
	for _, p := range candidates {
		blob, berr := gitutil.FileBlobSHA(root, p)
		if want, ok := covered[p]; ok && berr == nil && want.blob == blob && want.version == versionFor(p) {
			done = append(done, p)
		} else {
			todo = append(todo, p)
		}
	}
	return todo, done, nil
}

// reopenObligations: the pipeline counts a failed file's artifact as a
// satisfied obligation, so on a revision that already exists for head only the
// obligations of really covered files (done) may survive; otherwise a rerun
// would silently skip the files that failed.
func reopenObligations(st *store.Store, domainKey, head string, done []string) error {
	rev, err := st.GetRevisionBySHA(domainKey, head)
	switch {
	case err == nil:
		if _, derr := st.DeleteScanFileObligationsForRevision(rev.RevisionID, done); derr != nil {
			return fmt.Errorf("scan: reopen revision %d: %w", rev.RevisionID, derr)
		}
	case !errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("scan: look up revision at %s: %w", ShortSHA(head), err)
	}
	return nil
}

// inScopeFiles lists tracked files inside the domain's scan scope (and, with
// several domains, owned by this one), in git's order.
func (r *fullRun) inScopeFiles(d manifest.DomainEntry, cfg *manifest.ScanConfig, multi bool) ([]string, error) {
	out, err := gitutil.RunRaw(r.o.RepoRoot, "-c", "core.quotePath=false", "ls-tree", "-r", "--name-only", "-z", r.head)
	if err != nil {
		return nil, fmt.Errorf("scan: list tracked files: %w", err)
	}
	var list []string
	for _, p := range strings.Split(out, "\x00") {
		if p == "" || !graph.InScope(p, cfg) {
			continue
		}
		if multi && r.m.DomainForFile(p) != d.Key {
			continue
		}
		if r.skipIrregular(p) {
			continue
		}
		list = append(list, p)
	}
	return list, nil
}

// skipIrregular says whether the in-scope path p is not a regular file of the
// working copy, and if so records it in the report's Skipped with the reason
// (it is an intentional skip, not a failure, but never silent). Only regular
// files are sent: headless reads with os.ReadFile, which follows a tracked
// symlink out of the working copy, and a submodule is a directory.
func (r *fullRun) skipIrregular(p string) bool {
	fi, err := os.Lstat(filepath.Join(r.o.RepoRoot, filepath.FromSlash(p)))
	var why string
	switch {
	case err != nil:
		why = "cannot stat: " + err.Error()
	case fi.Mode().IsRegular():
		return false
	case fi.Mode()&os.ModeSymlink != 0:
		why = "symlink: not followed"
	case fi.IsDir():
		why = "directory or submodule: not scanned"
	default:
		why = "not a regular file (" + fi.Mode().Type().String() + ")"
	}
	for _, sk := range r.rep.Skipped {
		if sk.Path == p && sk.Error == why {
			return true // already reported (a second pass over the same tree)
		}
	}
	r.rep.Skipped = append(r.rep.Skipped, FailedFile{Path: p, Error: why})
	return true
}

// extract runs the headless pipeline over todo and folds the per-file outcomes
// into the report. A cancelled or failed run still contributes what it did.
//
// full says the run is a full scan of the domain (scan --full, scanDomain): only then does the resolve fold the
// twin nodes of a source file (graph.ResolveOptions.RepairFileNodes). The incremental snapshot build
// (incrementalDomain) reads the files of one change and leaves the identities as they stand.
func (r *fullRun) extract(ctx context.Context, d manifest.DomainEntry, todo []string, dr *DomainReport, guide *headless.GuideSet, full bool) error {
	model := r.o.Backend.Name() + ":" + r.o.Backend.Model()
	res, runErr := headless.Run(ctx, headless.RunInput{
		G: r.g, RepoRoot: r.o.RepoRoot, ChronicleDir: paths.DirAt(r.o.RepoRoot), Domain: d.Key, Manifest: r.m,
		HeadSHA: r.head, Files: todo, FullScan: full, Backend: r.o.Backend, Concurrency: r.o.Concurrency,
		ContextWindow: r.o.ContextWindow, FileTimeout: r.o.FileTimeout,
		OnFileDone: r.o.OnFileDone, OnLayer: r.o.OnStage, Guide: guide, VersionFor: versionFrom(guide, r.o.RepoRoot), IsTest: r.isTest(d),
		Note: r.configNote(d.Key),
		OnFiles: func(fs []headless.FileUsage) {
			if r.o.OnFacts != nil {
				for _, f := range fs {
					if g := FactGroups(f.Kinds); len(g) > 0 {
						r.o.OnFacts(f.Path, g)
					}
				}
			}
			ms := MetricsFrom(model, fs, time.Now())
			r.rep.Metrics = append(r.rep.Metrics, ms...)
			if r.o.OnFiles != nil {
				r.o.OnFiles(ms)
			}
		},
	})
	if res != nil {
		for _, f := range res.Files {
			switch {
			case f.Status == "failed" || f.Status == "provider_error":
				dom := r.domain(d.Key)
				r.coverage.Sent++
				r.coverage.Failed++
				dom.cov.Sent++
				dom.cov.Failed++
				r.rep.Failed = append(r.rep.Failed, FailedFile{Path: f.Path, Error: f.Error, Domain: d.Key})
			case f.Status == "skipped" && f.Error != "":
				r.rep.Skipped = append(r.rep.Skipped, FailedFile{Path: f.Path, Error: f.Error, Domain: d.Key})
			case f.Status == "cancelled", f.Status == "skipped":
				// not done, not an error: the next run picks it up
			default:
				dom := r.domain(d.Key)
				r.coverage.Sent++
				dom.cov.Sent++
				if f.Facts > 0 {
					r.coverage.WithFacts++
					dom.cov.WithFacts++
				} else {
					r.coverage.Empty++
					dom.cov.Empty++
					if f.ModelEmpty {
						r.coverage.EmptyWithCandidates++
					}
				}
				dr.Extracted++
				r.extracted = append(r.extracted, f.Path)
			}
		}
	}
	if res != nil {
		if line := headless.WindowOverflowLimitation(res.Files); line != "" {
			r.addExtra(line)
		}
		dr.Retired += int(res.Retired.Edges + res.Retired.Nodes)
		if res.Resolve != nil {
			r.rep.UnsupportedEndpoints += res.Resolve.UnsupportedEndpoints
		}
	}
	if runErr != nil {
		return fmt.Errorf("scan: extract domain %s: %w", d.Key, runErr)
	}
	return nil
}

// configNote gives the prompt of each file the domain's known config values.
func (r *fullRun) configNote(domain string) func(string) string {
	t := r.configs[domain]
	if t.Empty() {
		return nil
	}
	return t.PromptSection
}

// isTest is the domain's test-glob predicate (nil without test globs).
func (r *fullRun) isTest(d manifest.DomainEntry) func(string) bool {
	cfg, ok := r.m.ScanConfigFor(d.DomainKey())
	if !ok || cfg == nil || len(cfg.Tests) == 0 {
		return nil
	}
	return cfg.IsTest
}

// limitationsFor says what a scan did not do, honestly.
func limitationsFor(structuralComplete bool, failed int) []string {
	var out []string
	if !structuralComplete {
		out = append(out, "structural pass did not complete")
	}
	if failed > 0 {
		out = append(out, fmt.Sprintf("%d files failed extraction and will be retried by the next run", failed))
	}
	return append(out, "trace_flow phase not run")
}
