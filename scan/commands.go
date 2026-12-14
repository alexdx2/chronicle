package scan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/headless"
	"github.com/alexdx2/chronicle-core/internal/wiring"
	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/snapshot"
	"github.com/alexdx2/chronicle-core/store"
)

// The bodies of `chronicle refresh`, `chronicle extract` and `chronicle graph
// update`. The commands are wrappers that parse flags, call these and print;
// the end-to-end tests call the same functions, so a step a command takes
// cannot be dropped without a test noticing.

// RefreshOptions are the flags of `chronicle refresh` that change what it does.
type RefreshOptions struct {
	NoStructural    bool // skip phase 2
	StructuralBatch int  // files phase 2 parses per run (0 = default, -1 = no bound)
	Sweep           bool // every in-scope file instead of the diff
}

// RefreshOutput is what one `chronicle refresh` did, in both phases. The
// verification result is embedded so its JSON shape is unchanged for anything
// already reading it; the structural phase adds one key.
type RefreshOutput struct {
	*graph.RefreshResult
	Structural      *graph.StructuralResult `json:"structural,omitempty"`
	StructuralError string                  `json:"structural_error,omitempty"`
	// Sweep is set when --sweep widened both phases to every in-scope file.
	Sweep bool `json:"sweep,omitempty"`
	// Dependencies is the dependency pass that runs with phase 2 (DependencyPhase).
	Dependencies *DependencyResult `json:"dependencies,omitempty"`
}

// Refresh is `chronicle refresh`: phase 1 re-verifies the evidence of what
// changed since the last scan or refresh (and retires what only deleted files
// stated), phase 2 re-extracts structure. quietLine and humanLine are VerifyPhase's.
// A phase 2 failure is returned as structuralErr next to the output: phase 2
// never undoes phase 1.
func (e Env) Refresh(g *graph.Graph, o RefreshOptions) (out *RefreshOutput, quietLine, humanLine string, structuralErr, err error) {
	rev, err := e.RefreshBase(g.Store())
	if err != nil {
		return nil, "", "", nil, err
	}
	head, err := gitutil.Run(e.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return nil, "", "", nil, fmt.Errorf("not a git repository or no HEAD: %w", err)
	}
	head = strings.TrimSpace(head)

	out = &RefreshOutput{Sweep: o.Sweep}
	out.RefreshResult, quietLine, humanLine, err = e.VerifyPhase(g, rev.DomainKey, rev.GitAfterSHA, head, o.Sweep)
	if err != nil {
		return nil, "", "", nil, err
	}
	if out.RefreshResult == nil {
		// Embedding a nil pointer is a marshalling panic, and a hook that
		// panics looks exactly like a broken install.
		out.RefreshResult = &graph.RefreshResult{HeadSHA: head}
	}
	if !o.NoStructural {
		out.Structural, structuralErr = e.StructuralPhase(g, rev.DomainKey, head, o.StructuralBatch, o.Sweep)
		// The dependency pass is structure too (deterministic, no model): it runs
		// beside phase 2 and its failure is reported the same way.
		var depsErr error
		out.Dependencies, depsErr = e.DependencyPhase(g, rev.DomainKey, rev.GitAfterSHA, head, o.Sweep)
		structuralErr = errors.Join(structuralErr, depsErr)
		if structuralErr != nil {
			out.StructuralError = structuralErr.Error()
		}
	}
	return out, quietLine, humanLine, structuralErr, nil
}

// ErrExtractNeedsDomain says the manifest has several domains and none was named.
var ErrExtractNeedsDomain = errors.New("pass --domain")

// ExtractOptions are the inputs of `chronicle extract`.
type ExtractOptions struct {
	RepoRoot     string
	ChronicleDir string
	Manifest     *manifest.Manifest
	Domain       string         // "" = the plan's, else the manifest's only domain
	Files        []string       // explicit list; overrides the plan
	Plan         *headless.Plan // a plan read from a file; nil = computed from Base...Head
	Base, Head   string         // Head "" = "HEAD"; Base is needed only when a plan is computed
	Radius       int
	MaxFiles     int
	MaxBytes     int64

	// Used by Extract only.
	Backend       llm.Backend
	Concurrency   int
	ContextWindow int
}

// ExtractPlan is what an extract run will read.
type ExtractPlan struct {
	Domain string
	Head   string         // the head ref, defaulted
	Plan   *headless.Plan // nil when Files was given explicitly
	Files  []string
}

// PlanExtract decides the domain and the files of an extract run. It calls no model.
func PlanExtract(g *graph.Graph, o ExtractOptions) (*ExtractPlan, error) {
	m := o.Manifest
	domain := o.Domain
	if domain == "" && o.Plan != nil {
		domain = o.Plan.Domain
	}
	if domain == "" {
		if len(m.Domains) != 1 {
			return nil, fmt.Errorf("manifest has %d domains — %w", len(m.Domains), ErrExtractNeedsDomain)
		}
		domain = m.Domains[0].DomainKey()
	}
	p := &ExtractPlan{Domain: domain, Head: o.Head, Plan: o.Plan}
	if p.Head == "" {
		p.Head = "HEAD"
	}
	switch {
	case len(o.Files) > 0:
		p.Files = o.Files
	case o.Plan != nil:
		p.Files = o.Plan.Paths()
	default:
		scanCfg, ok := m.ScanConfigFor(domain)
		if !ok {
			merged := m.MergedScanConfig()
			scanCfg = &merged
		}
		plan, err := headless.BuildPlan(headless.PlanInput{
			G: g, RepoRoot: o.RepoRoot, Domain: domain, Scan: scanCfg,
			Base: o.Base, Head: p.Head, Radius: o.Radius, MaxFiles: o.MaxFiles, MaxBytes: o.MaxBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("plan: %w", err)
		}
		p.Plan, p.Files = plan, plan.Paths()
	}
	return p, nil
}

// Extract is the model step of `chronicle extract`: the files of p are read by
// o.Backend at the head commit and their readings resolved. The domain's config
// table is installed first, as a full scan does before it extracts: a call
// whose address comes from configuration is resolved, and vouched for by its
// config_value row, only with the table.
//
// A non-nil result may come with an error (the run was cut short).
func Extract(ctx context.Context, g *graph.Graph, o ExtractOptions, p *ExtractPlan) (*headless.RunResult, error) {
	if o.Manifest == nil || p == nil {
		return nil, fmt.Errorf("extract needs a manifest and plan")
	}
	headSHA, err := gitutil.Run(o.RepoRoot, "rev-parse", "--verify", "--end-of-options", p.Head+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", p.Head, err)
	}
	table, _, err := domainConfigHosts(g, o.RepoRoot, o.Manifest, domainRef{key: p.Domain, multi: o.Manifest != nil && len(o.Manifest.Domains) > 1})
	if err != nil {
		return nil, err
	}
	var isTest func(string) bool
	for _, d := range o.Manifest.Domains {
		if d.Key == p.Domain {
			if cfg, ok := o.Manifest.ScanConfigFor(d.DomainKey()); ok && cfg != nil {
				isTest = cfg.IsTest
			}
		}
	}
	return headless.Run(ctx, headless.RunInput{
		G: g, RepoRoot: o.RepoRoot, ChronicleDir: o.ChronicleDir, Domain: p.Domain, Manifest: o.Manifest,
		Note: table.PromptSection, IsTest: isTest, VersionSuffix: ScanConfigVersion(o.RepoRoot),
		HeadSHA: headSHA, Files: p.Files, Backend: o.Backend, Concurrency: o.Concurrency, ContextWindow: o.ContextWindow,
	})
}

// GraphUpdateResult is the summary `chronicle graph update` prints.
type GraphUpdateResult struct {
	Path    string          `json:"path"`
	Seq     int             `json:"seq"`
	Counts  snapshot.Counts `json:"counts"`
	Added   int             `json:"added"`
	Removed int             `json:"removed"`
	Changed int             `json:"changed"`
}

// GraphUpdate is `chronicle graph update`: it exports the database into the
// canonical graph.jsonl at graphPath (atomic write). checkOnly writes nothing
// and reports whether the file on disk differs from what would be written.
// warn receives the export's warnings (an edge dropped because an endpoint is
// not exported); nil prints them to stderr.
func GraphUpdate(st *store.Store, reg *registry.Registry, graphPath string, checkOnly bool, warn func(msg string)) (GraphUpdateResult, bool, error) {
	existing, existingErr := os.ReadFile(graphPath)

	existingSeq := 0
	if existingErr == nil {
		if h, err := snapshot.ReadHeader(bytes.NewReader(existing)); err == nil {
			existingSeq = h.Seq
		}
	}
	prevSeq := existingSeq
	if checkOnly && existingSeq > 0 {
		prevSeq = existingSeq - 1
	}

	next, err := snapshot.FromStore(st, snapshot.ExportOptions{
		PrevSeq:  prevSeq,
		Registry: snapshot.RegistryFingerprint(reg),
		Warn:     warn,
	})
	if err != nil {
		return GraphUpdateResult{}, false, fmt.Errorf("export graph: %w", err)
	}

	prevSnap := &snapshot.Snapshot{}
	if existingErr == nil {
		if decoded, _, derr := snapshot.Decode(bytes.NewReader(existing), snapshot.DefaultLimits()); derr == nil {
			prevSnap = decoded
		}
	}
	changes := snapshot.Summarize(prevSnap, next)

	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, next); err != nil {
		return GraphUpdateResult{}, false, fmt.Errorf("encode graph: %w", err)
	}

	result := GraphUpdateResult{
		Path:    graphPath,
		Seq:     next.Header.Seq,
		Counts:  next.Header.Counts,
		Added:   changes.Added,
		Removed: changes.Removed,
		Changed: changes.Changed,
	}

	if checkOnly {
		mismatch := existingErr != nil || !bytes.Equal(existing, buf.Bytes())
		return result, mismatch, nil
	}

	if err := wiring.AtomicWrite(graphPath, buf.Bytes(), 0644); err != nil {
		return GraphUpdateResult{}, false, fmt.Errorf("write %s: %w", graphPath, err)
	}
	return result, false, nil
}
