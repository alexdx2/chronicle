package scan

import (
	"fmt"
	"strings"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/store"
)

// DependencyResult is what the dependency pass of one refresh did.
type DependencyResult struct {
	// Manifests is the number of files whose dependency rows the pass wrote.
	Manifests int `json:"manifests"`
	// Skipped says why the pass did not run although a file it reads changed.
	Skipped string `json:"skipped,omitempty"`
}

// DependencyPhase runs the deterministic dependency pass (the one `scan --full`
// runs: manifests yield services, packages and DEPENDS_ON edges) when this
// refresh re-checked a file the dependency report is read from (deps.Affects),
// and on a sweep always.
//
// Phase 1 marks every row of a changed file stale and no verifier decides a
// dependency row, so without this pass a changed manifest loses all its
// dependencies and gains none, and `extract` (which leaves the pass's rows as
// they are) cannot bring them back: in a pipeline that never runs `scan
// --full` the dependency layer only shrank. The pass states what each
// manifest asserts now and supersedes the rest, as a full scan does.
//
// The report is read from the working tree (manifests, directory listings),
// the refresh judges the commit head: the pass runs only when no file it reads
// differs from head in the working tree, and otherwise says which one did.
func (e Env) DependencyPhase(g *graph.Graph, domainKey, base, head string, sweep bool) (*DependencyResult, error) {
	if !sweep {
		if base == head {
			return nil, nil
		}
		touched, deleted, err := e.DiffFiles(base, head)
		if err != nil {
			return nil, err
		}
		if !anyAffectsDeps(touched) && !anyAffectsDeps(deleted) {
			return nil, nil
		}
	}
	dirty, err := dirtyDependencyInput(e.RepoDir, head)
	if err != nil {
		return nil, err
	}
	if dirty != "" {
		return &DependencyResult{Skipped: dirty + " differs from the commit in the working tree"}, nil
	}
	m, err := manifest.LoadFile(e.ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("dependencies: load manifest: %w", err)
	}
	inv, err := BuildInventory(e.RepoDir, defaultMaxFileBytes)
	if err != nil {
		return nil, err
	}
	rep, err := deps.ScanWithOptions(e.RepoDir, inv.Manifests, deps.Options{RepoName: domainKey, AllFiles: inv.DepsFiles()})
	if err != nil {
		return nil, err
	}
	own := ownDependencies(rep, m, domainKey)
	rev, _, err := g.Store().ClaimRevision(store.RevisionClaim{
		DomainKey: domainKey, AfterSHA: head, TriggerKind: "git_hook", Mode: "incremental",
		Metadata: `{"kind":"refresh"}`,
		Merge:    map[string]any{"dependencies": true},
	})
	if err != nil {
		return nil, fmt.Errorf("dependencies: claim revision: %w", err)
	}
	var includeDev bool
	if cfg, ok := m.ScanConfigFor(domainKey); ok && cfg != nil {
		includeDev = cfg.IncludeDevDeps
	}
	if _, err := g.WriteDepsExtractionsOpts(domainKey, rev, own, graph.DepsOptions{IncludeDevDeps: includeDev}); err != nil {
		return nil, fmt.Errorf("dependencies: write %s: %w", domainKey, err)
	}
	files := map[string]bool{}
	for _, p := range own.Publishes {
		files[p.File] = true
	}
	for _, d := range own.Depends {
		files[d.File] = true
	}
	return &DependencyResult{Manifests: len(files)}, nil
}

// ownDependencies is the part of the report the domain owns: all of it in a
// single-domain manifest, else the entries of the domain's files (scan --full's
// writeDeps does the same).
func ownDependencies(rep deps.Report, m *manifest.Manifest, domainKey string) deps.Report {
	if len(m.Domains) <= 1 {
		return rep
	}
	own := deps.Report{Warnings: rep.Warnings}
	for _, p := range rep.Publishes {
		if m.DomainForFile(p.File) == domainKey {
			own.Publishes = append(own.Publishes, p)
		}
	}
	for _, d := range rep.Depends {
		if m.DomainForFile(d.File) == domainKey {
			own.Depends = append(own.Depends, d)
		}
	}
	return own
}

func anyAffectsDeps(paths []string) bool {
	for _, p := range paths {
		if deps.Affects(p) {
			return true
		}
	}
	return false
}

// dirtyDependencyInput is the first tracked file the dependency report reads
// whose working-tree content differs from the commit, or "" when there is none.
func dirtyDependencyInput(repoDir, head string) (string, error) {
	out, err := gitutil.RunRaw(repoDir, "diff", "--name-only", "-z", "--no-renames", head, "--")
	if err != nil {
		return "", fmt.Errorf("dependencies: compare the working tree with %s: %w", ShortSHA(head), err)
	}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" && deps.Affects(p) {
			return p, nil
		}
	}
	return "", nil
}
