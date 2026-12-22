package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/headless"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
)

// ErrProfilePending stops a build before extraction while a profile is reviewed.
var ErrProfilePending = errors.New("profile awaiting approval")

// ProfileOptions steer the profile layer of a snapshot build.
type ProfileOptions struct {
	// Backend asks the model to profile the repository. nil or Off: the
	// deterministic seed (a full scan) or the base's profile (an incremental one).
	Backend llm.Backend
	Off     bool
	// OffReason is the seed reason written when Off is set; "" = the default.
	OffReason string
	// Catalog supplies the packs; nil = built-in packs plus the project's.
	Catalog *prompts.Catalog
	// ForceReprofile asks the model on an incremental build although no
	// manifest or top-level directory changed.
	ForceReprofile bool
	// OperatorNote is review feedback for a fresh model profile.
	OperatorNote string
	// Fixed is an externally selected profile. A committed domain manifest
	// still owns its scope.
	Fixed *ProfileFile
	// OnFixedPacks may author explicitly requested new packs. The callback
	// receives a copy of only those requests, and its changes to that copy
	// do not change the fixed profile.
	OnFixedPacks func(context.Context, *Profile) (*prompts.Catalog, error)
	// OnPrepared sees the effective profile and deterministic observations after
	// pack authoring and manifest preparation, before any extraction. An error
	// ends the build, including ErrProfilePending for a planned stop.
	OnPrepared func(context.Context, ProfileFile, ProfileObservation) error
	// OnProfile is called once after the profile is known and before
	// extraction. The caller may author packs for technologies with Pack ==
	// "new" (changing p) and return the catalog to extract with (nil = keep).
	// ErrProfilePending stops the build. Other errors are recorded as limitations.
	OnProfile func(ctx context.Context, p *Profile) (*prompts.Catalog, error)
}

// profileStage is what the layers before the scan settled: inventory,
// dependencies, profile, catalog.
type profileStage struct {
	fixedPackIDs []string
	inv          *Inventory
	deps         deps.Report
	file         ProfileFile
	catalog      *prompts.Catalog
	limitations  []string
	// writeManifest, when set, writes the profiled manifest (the tree has none
	// and the profile is fresh); nil leaves the base's manifest or the bootstrap.
	writeManifest func(manPath string) error
	// scopeFromBase: the base's manifest, not the profile, scopes this build
	// (finish copies that scope into profile.json, source "base").
	scopeFromBase bool
	fixed         bool
	seed          Profile
	// modelFailure is why the profiling model gave no profile (a model was configured and asked); empty when it
	// answered, was not configured or was off. The seed then decides scope and packs.
	modelFailure string
}

// buildProfileStage runs inventory, dependencies and the profile decision.
// treeHasManifest says the commit being built carries its own manifest, which
// then owns the scope (ScopeSource "repo").
//
// resume, when set, is the profile a restored build state saved: it is used
// as is (no model call, no OnProfile), so the restored manifest matches it.
func buildProfileStage(ctx context.Context, in BuildInput, wt, domainKey string, base *Base, treeHasManifest bool, resume *stateProfile) (*profileStage, error) {
	st := &profileStage{fixed: in.Profile.Fixed != nil}
	opts := in.Profile

	st.catalog = opts.Catalog
	if st.catalog == nil {
		st.catalog = prompts.BuiltinCatalog()
		// A project pack that cannot be read costs that pack, not the build.
		if err := st.catalog.AddProjectPacks(filepath.Join(paths.DirAt(wt), "packs")); err != nil {
			st.limitations = append(st.limitations, "project packs: "+err.Error())
		}
	}
	in.stage("inventory")
	inv, err := BuildInventory(wt, defaultMaxFileBytes)
	if err != nil {
		return nil, err
	}
	st.inv = inv
	in.stage("dependencies")
	if st.deps, err = deps.ScanWithOptions(wt, inv.Manifests, deps.Options{RepoName: domainKey, AllFiles: inv.DepsFiles()}); err != nil {
		return nil, err
	}
	in.stage("profile")
	topDirs := SortedTopDirs(inv)

	var prev *ProfileFile
	manifestsChanged := false
	if base != nil {
		if len(base.Files.Profile) > 0 {
			if pf, perr := ParseProfileFile(base.Files.Profile); perr == nil {
				prev = &pf
			}
		}
		changed, cerr := gitdiff.ChangedFiles(wt, base.CodeSha, in.Sha)
		if cerr != nil {
			return nil, cerr
		}
		for _, c := range changed {
			if deps.IsManifest(c.Path) {
				manifestsChanged = true
				break
			}
		}
	}
	full := base == nil
	needModel := opts.Backend != nil && !opts.Off &&
		(full || prev == nil || opts.ForceReprofile || manifestsChanged)

	seed := Seed(wt, inv.Paths())
	if opts.OnPrepared != nil {
		st.seed = SeedProfile(seed, st.deps)
	}
	pf := ProfileFile{Deps: st.deps, TopDirs: topDirs, ProfiledAt: in.Sha}
	fresh := true
	scopeAdjusted := false
	inheritPrev := func(pf *ProfileFile, p *ProfileFile) {
		pf.Profile, pf.ScopeSource, pf.ScopeProposed = p.Profile, p.ScopeSource, p.ScopeProposed
		pf.Seeded, pf.SeedReason, pf.ProfiledAt = p.Seeded, p.SeedReason, p.ProfiledAt
	}
	switch {
	case st.fixed:
		inheritPrev(&pf, opts.Fixed)
		pf.Limitations = opts.Fixed.Limitations
		pf.FixedPacks = true

	case resume != nil:
		fresh = false
		inheritPrev(&pf, &resume.File)
		pf.Limitations = resume.File.Limitations
		st.limitations = append(st.limitations, resume.Limitations...)
	case needModel:
		window := 0
		if wb, ok := opts.Backend.(llm.WindowedBackend); ok {
			window = wb.ContextWindow()
		}
		req, dropped := buildProfilePrompt(inv, st.deps, seed, st.catalog.Metas(), window, opts.OperatorNote)
		if dropped > 0 {
			note := fmt.Sprintf("profile prompt truncated: %d dependency lines dropped", dropped)
			pf.Limitations = append(pf.Limitations, note)
			st.limitations = append(st.limitations, note)
		}
		// The model is shown the dependency report and the seed's technologies. With neither there is nothing
		// to cite, and a profile without technologies is an answer, not a refusal to answer.
		rules := ProfileRules{Known: st.catalog.Known(), NothingToCite: len(seed.Tech) == 0 && len(st.deps.Depends) == 0}
		p, rerr := RequestProfileRules(ctx, opts.Backend, req, rules)
		if rerr != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			if prev != nil && !full && opts.OnPrepared == nil {
				// Nothing better than the base's profile (and its manifest).
				fresh = false
				inheritPrev(&pf, prev)
				st.limitations = append(st.limitations, "profile taken from the previous snapshot: "+rerr.Error())
				break
			}
			st.modelFailure = rerr.Error()
			st.seedProfile(&pf, seed, rerr.Error())
			break
		}
		verifyModelEvidence(wt, inv, p.Technologies)
		pf.Profile = p
		pf.ScopeSource = "model"
		if !treeHasManifest {
			scope, source, proposed, warn := GuardScope(p, seed, inv, st.deps)
			pf.Profile.Scope, pf.ScopeSource, pf.ScopeProposed = scope, source, proposed
			if warn != "" {
				st.limitations = append(st.limitations, warn)
				pf.SeedReason = warn // the model's profile stands; its scope was replaced or extended
			}
		}
	case prev != nil && !full:
		fresh = false
		inheritPrev(&pf, prev)
		if pf.Seeded {
			st.limitations = append(st.limitations, "profile taken from the seed: "+pf.SeedReason)
		} else if !treeHasManifest && pf.ScopeSource == "model" {
			// A reused scope still meets the dropped-directory check: a
			// service directory added since the base would stay unscanned.
			scope, source, proposed, warn := GuardScope(pf.Profile, seed, inv, st.deps)
			if source == "model" && warn != "" {
				pf.Profile.Scope, pf.ScopeProposed = scope, proposed
				pf.SeedReason = warn
				st.limitations = append(st.limitations, warn)
				scopeAdjusted = true
			}
		}
	default:
		reason := "no profile model configured"
		if opts.Off && opts.OffReason != "" {
			reason = opts.OffReason
		}
		st.seedProfile(&pf, seed, reason)
	}
	if treeHasManifest {
		pf.ScopeSource, pf.ScopeProposed = "repo", nil
	} else if st.fixed && pf.ScopeSource == "repo" {
		pf.ScopeSource = "approved"
	}
	if !fresh && !st.fixed {
		// The profile was decided by an earlier build; a pack that appeared
		// since (authored by another repository, enabled by hand) applies now.
		AdoptCatalogPacks(&pf.Profile, st.catalog)
	}

	in.stage("packs")
	if st.fixed {
		if opts.OnFixedPacks != nil {
			requests := &Profile{}
			for _, t := range pf.Profile.Technologies {
				if t.Pack == "new" {
					requests.Technologies = append(requests.Technologies, t)
				}
			}
			if len(requests.Technologies) > 0 {
				cat, err := opts.OnFixedPacks(ctx, requests)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if err != nil {
					st.limitations = append(st.limitations, "pack authoring: "+err.Error())
				}
				if cat != nil {
					st.catalog = cat
				}
			}
		}
		st.fixedPackIDs = techIDs(pf.Profile)
		for _, tech := range pf.Profile.Technologies {
			if tech.Pack == "" || tech.Pack == "new" {
				id := PackIDFor(tech)
				if _, ok := st.catalog.Get(id); ok {
					st.fixedPackIDs = append(st.fixedPackIDs, id)
				}
			}
		}
		for _, ref := range opts.Fixed.Packs {
			st.fixedPackIDs = append(st.fixedPackIDs, ref.ID)
		}
		// Restrict both the prompt packs and the catalog's declarative rules.
		selected := prompts.NewCatalog()
		for _, pack := range st.catalog.ForTech(st.fixedPackIDs) {
			selected.Add(pack)
		}
		st.catalog = selected
	} else if fresh && opts.OnProfile != nil {
		cat, herr := opts.OnProfile(ctx, &pf.Profile)
		if errors.Is(herr, ErrProfilePending) {
			return nil, herr
		}
		if herr != nil {
			st.limitations = append(st.limitations, "pack authoring: "+herr.Error())
		}
		if cat != nil {
			st.catalog = cat
		}
	}

	// The manifest is written from the profile only when the tree has none and
	// the profile is new: the model answered, or a full scan (which has no
	// manifest to keep). An incremental build never replaces the base's
	// manifest by the seed.
	if (fresh && !treeHasManifest && (st.fixed || full || !pf.Seeded)) || scopeAdjusted {
		cfg, tech := ScopeToScanConfig(pf.Profile.Scope), techIDs(pf.Profile)
		// The infrastructure the dependencies name rides along, as in the
		// bootstrap manifest: a profiled manifest must not lose Kafka.
		names := make([]string, 0, len(st.deps.Depends))
		for _, d := range st.deps.Depends {
			names = append(names, d.Name)
		}
		infra := infrastructureFromDeps([]string{strings.Join(names, "\n")})
		st.writeManifest = func(manPath string) error { return WriteProfiledManifest(manPath, domainKey, cfg, tech, infra) }
	}
	// A fresh seed on an incremental build leaves the base's manifest in
	// charge: the seed's globs were never applied, so profile.json must not
	// claim them as the scope.
	if fresh && !treeHasManifest && st.writeManifest == nil && pf.ScopeSource == "seed" {
		st.scopeFromBase = true
		pf.ScopeSource = "base"
	}
	st.file = pf
	return st, nil
}

// stateProfile is what a build state keeps of the profile layer.
type stateProfile struct {
	File        ProfileFile `json:"file"`
	Limitations []string    `json:"limitations,omitempty"`
}

// stateProfileFile is the profile's file in the build state directory.
const stateProfileFile = "profile.json"

// readStateProfile returns the profile saved in a restored build state.
func readStateProfile(stateDir string) *stateProfile {
	raw, err := os.ReadFile(filepath.Join(stateDir, stateProfileFile))
	if err != nil {
		return nil
	}
	var sp stateProfile
	// an empty file is no profile; a profile with a scope and no technologies is one (ProfileRules.NothingToCite)
	if json.Unmarshal(raw, &sp) != nil || (len(sp.File.Profile.Technologies) == 0 && len(sp.File.Profile.Scope.Include) == 0) {
		return nil
	}
	return &sp
}

// saveStateProfile writes the stage's profile into the state directory
// (atomically); checkpoint calls it before state.json is renamed in.
func (st *profileStage) saveStateProfile(stateDir string) error {
	raw, err := json.Marshal(stateProfile{File: st.file, Limitations: st.limitations})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(stateDir, stateProfileFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := renameFile(tmp, filepath.Join(stateDir, stateProfileFile)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// seedProfile fills pf with the deterministic profile and says why.
func (st *profileStage) seedProfile(pf *ProfileFile, seed SeedResult, reason string) {
	pf.Profile = SeedProfile(seed, st.deps)
	pf.ScopeSource, pf.ScopeProposed = "seed", nil
	pf.Seeded, pf.SeedReason = true, reason
	st.limitations = append(st.limitations, "profile taken from the seed: "+reason)
}

// finish completes profile.json after the scan: the layer checks and the packs
// the build's manifest technologies resolved to. It returns the file's bytes.
func (st *profileStage) finish(wt, manPath string, checks []LayerCheck) ([]byte, []string, error) {
	pf := &st.file
	pf.Checks = checks
	st.effectiveProfile(manPath, pf)
	ids := make([]string, 0, len(pf.Packs))
	for _, pack := range pf.Packs {
		ids = append(ids, pack.ID)
	}
	pf.PackMatchers = headless.NewGuide(st.catalog, ids).PackMatchers()
	pf.PackFiles, pf.CoreOnlyFiles = st.packCounts(wt, manPath, pf.Packs)
	b, err := json.MarshalIndent(pf, "", "  ")
	return b, checkLimitations(checks), err
}

// packCounts measures, over the files the manifest at manPath scans, how many
// files each of the packs applies to and how many get only the core guide.
func (st *profileStage) packCounts(wt, manPath string, packs []prompts.PackRef) ([]PackFileCount, *int) {
	m, err := manifest.LoadFile(manPath)
	if err != nil || st.inv == nil {
		return nil, nil
	}
	var files []string
	for _, f := range st.inv.Files {
		if !st.inv.skipped[f.Path] {
			files = append(files, f.Path)
		}
	}
	ids := make([]string, 0, len(packs))
	for _, p := range packs {
		ids = append(ids, p.ID)
	}
	counts, core := CountPackFiles(wt, scopedFiles(m, files), st.catalog, ids)
	if counts == nil {
		counts = []PackFileCount{}
	}
	return counts, &core
}

func (st *profileStage) effectiveProfile(manPath string, pf *ProfileFile) {
	var tech []string
	if m, err := manifest.LoadFile(manPath); err == nil {
		tech = m.Tech
		if (pf.ScopeSource == "repo" || st.scopeFromBase) && len(m.Domains) > 0 {
			if cfg, ok := m.ScanConfigFor(m.Domains[0].DomainKey()); ok {
				pf.Profile.Scope = scopeOf(cfg)
			}
		}
	}
	// The packs applied are the manifest's technologies and the profile's
	// pack choices (the same list for a profiled manifest; a tree manifest or
	// an inherited one gains the profile's later choices this way).
	if st.fixed {
		tech = st.fixedPackIDs // a committed manifest owns scope, but the fixed profile chooses packs
	} else {
		tech = append(tech, techIDs(pf.Profile)...)
	}
	pf.Packs = prompts.Refs(st.catalog.ForTech(tech))
}

func scopeOf(c *manifest.ScanConfig) Scope {
	rules := func(globs []string) []ScopeRule {
		var out []ScopeRule
		for _, g := range globs {
			out = append(out, ScopeRule{Glob: g, Reason: "repository manifest"})
		}
		return out
	}
	return Scope{Include: rules(c.Include), Exclude: rules(c.Exclude), Tests: rules(c.Tests)}
}

// techIDs are the catalog packs the profile names, in technology order
// (the manifest's tech list selects packs by id).
func techIDs(p Profile) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range p.Technologies {
		if t.Pack != "" && t.Pack != "new" && t.Pack != "none" && !seen[t.Pack] {
			seen[t.Pack] = true
			out = append(out, t.Pack)
		}
	}
	return out
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// qualityWarnings are the profile stage's lines for the report's quality_warnings: a seeded profile after a failed
// profiling model says that scope and packs come from the deterministic seed (not when no model is configured or
// profiling is off: that is a choice, not a failure).
func (st *profileStage) qualityWarnings() []string {
	if st.modelFailure == "" {
		return nil
	}
	return []string{"profiling model failed (" + st.modelFailure + "): scope and packs come from the deterministic seed"}
}

// checkQualityWarnings turns a failed scope check into a quality warning: files that register routes lie outside
// the scan scope, so their endpoints cannot be in the graph.
func checkQualityWarnings(checks []LayerCheck) []string {
	var out []string
	for _, c := range checks {
		if c.Layer == "scope" && c.Status == CheckFailed {
			out = append(out, fmt.Sprintf("layer %s: %s", c.Layer, c.Detail))
		}
	}
	return out
}
