package scan

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/store"
)

// VerifyPhase is the original refresh, unchanged in behaviour: it returns what
// to print rather than printing, so phase 2 can add to the same output.
//
// quietLine is what a hook says (empty = stay silent), humanLine is the one
// sentence the no-op case prints instead of JSON, and a non-empty one means the
// verification phase has nothing JSON-worthy to report.
//
// sweep replaces the diff with the whole repo: every tracked in-scope file at
// HEAD is re-verified, and every path with a coverage row that HEAD no longer
// carries counts as deleted. The base still only names where the pointer moves
// from; the pointer moves to HEAD as always.
func (e Env) VerifyPhase(g *graph.Graph, domainKey, base, head string, sweep bool) (res *graph.RefreshResult, quietLine, humanLine string, err error) {
	var touchedAll, deletedAll, changed, deleted []string
	if sweep {
		touchedAll, deletedAll, err = e.sweepFiles(g.Store(), domainKey, head)
		changed, deleted = touchedAll, deletedAll
		if err == nil {
			// What the domain's scope no longer holds is retired for this domain alone, before the
			// verification below: it is not a deletion, and no other domain's evidence is touched.
			//
			// The domain's legacy structural rows that stand at a path the commit does not carry (the
			// extension-less path of a source file) are closed first; the real file is read again when it is in
			// scope, so this retirement and the structural phase that follows judge it by its current reading.
			var unlisted []string
			unlisted, err = e.repairEvidencePaths(g, domainKey, head)
			if err == nil {
				// A live code-reader row on a path the commit does not carry (the file was deleted before the
				// snapshot's commit, its coverage went and its rows did not) is a deleted file like any other.
				deletedAll = mergePaths(deletedAll, unlisted)
				deleted = deletedAll
			}
			var outOfScope []string
			if err == nil {
				if outOfScope, err = e.outOfScopePaths(g.Store(), domainKey, head); err == nil {
					_, err = g.RetireOutOfScopeFiles(domainKey, head, outOfScope)
				}
			}
		}
	} else {
		touchedAll, deletedAll, err = e.DiffFiles(base, head)
		if err == nil {
			// A skipped directory states nothing: a file the diff edits there is gone,
			// not re-verified, and what earlier readings of such files vouched for
			// goes the way a sweep takes it.
			var skipped []string
			touchedAll, deletedAll, skipped, err = e.splitSkippedDirs(g.Store(), domainKey, touchedAll, deletedAll)
			changed = FilterRefreshable(touchedAll)
			deleted = append(FilterRefreshable(deletedAll), skipped...)
		}
	}
	if err != nil {
		return nil, "", "", err
	}

	if len(changed) == 0 && len(deleted) == 0 {
		// Nothing this phase can check mechanically — and two very different
		// reasons why, which must not produce the same answer.
		//
		// If NO file the graph holds evidence for changed, the graph really is
		// still good at HEAD, and only a revision recorded there says so:
		// without one a docs-only commit ages the repo into "stale, N commits
		// behind" for changes that cannot have invalidated anything.
		//
		// But if a KNOWN file changed in a language RefreshExtensions does not
		// cover — Ruby, PHP, Java — stamping verified@HEAD would be the graph
		// claiming to have checked code it never read. In a repo written
		// entirely in such a language that is every single commit. Those files
		// are reported as pending instead, which is the honest status: an agent
		// has to look.
		known, err := g.Store().KnownFilePaths(append(append([]string{}, touchedAll...), deletedAll...))
		if err != nil {
			return nil, "", "", err
		}
		res := &graph.RefreshResult{
			HeadSHA:      head,
			ChangedFiles: len(touchedAll),
			DeletedFiles: len(deletedAll),
		}
		if len(known) > 0 {
			res.PendingSemantic = known
			return res, fmt.Sprintf("chronicle refresh: %d file(s) the graph knows changed and need an agent rescan: %s",
				len(known), strings.Join(known, ", ")), "", nil
		}
		if head != base {
			if _, err := g.RecordRefreshNoop(domainKey, head); err != nil {
				return nil, "", "", err
			}
		}
		return res, "", "Graph is current — no refreshable changes since last scan.", nil
	}

	// one git process reads every blob of the pinned commit (a sweep names thousands of files)
	reader := newPinnedReader(e.RepoDir, head)
	defer reader.Close()
	res, err = g.RefreshFromDiffAt(domainKey, head, changed, deleted, reader.Read)
	if err != nil {
		return nil, "", "", err
	}
	line := ""
	if sweep {
		line = fmt.Sprintf("chronicle refresh: swept %d files", len(changed))
		if len(res.PendingSemantic) > 0 {
			line += fmt.Sprintf(", %d need rescan", len(res.PendingSemantic))
		}
	} else if len(res.PendingSemantic) > 0 {
		line = fmt.Sprintf("chronicle refresh: %d files re-verified, %d need rescan",
			res.ChangedFiles, len(res.PendingSemantic))
	}
	return res, line, "", nil
}

// repairEvidencePaths runs graph.RepairEvidencePathsAtHead against the files of the pinned commit and says which
// live code-reader paths the commit does not carry (graph.UnlistedCodeReaderPaths).
func (e Env) repairEvidencePaths(g *graph.Graph, domainKey, head string) ([]string, error) {
	tree, err := treeAtCommit(e.RepoDir, head)
	if err != nil {
		return nil, fmt.Errorf("sweep: %w", err)
	}
	blobOf := func(p string) (string, bool) {
		ent, ok := tree[p]
		return ent.blob, ok && ent.blob != ""
	}
	if _, err = g.RepairEvidencePathsAtHead(domainKey, head, blobOf, e.domainScopeFilter(domainKey)); err != nil {
		return nil, err
	}
	return g.UnlistedCodeReaderPaths(domainKey, blobOf)
}

// mergePaths is the sorted union of two path lists.
func mergePaths(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	set := map[string]bool{}
	for _, p := range a {
		set[p] = true
	}
	for _, p := range b {
		set[p] = true
	}
	return sortedMapKeys(set)
}

// repairEvidencePathsOfTracked is the repair of the full scan and the incremental build, which know the commit's
// files by the tracked index and the domain's scope by its manifest entry.
func repairEvidencePathsOfTracked(g *graph.Graph, domainKey, head string, tracked map[string]string, cfg *manifest.ScanConfig) error {
	_, err := g.RepairEvidencePathsAtHead(domainKey, head, trackedBlobOf(tracked), func(p string) bool { return graph.InScope(p, cfg) })
	return err
}

func trackedBlobOf(tracked map[string]string) func(string) (string, bool) {
	return func(p string) (string, bool) { _, ok := tracked[p]; return "tracked", ok }
}

// splitSkippedDirs takes the files of skipped directories out of a diff: they
// are not changed, they are gone. skipped lists them with every file of the
// domain that a reading or a fact still stands on under such a directory.
func (e Env) splitSkippedDirs(s *store.Store, domainKey string, touched, deleted []string) (keepTouched, keepDeleted, skipped []string, err error) {
	lx := lexicon.Default()
	set := map[string]bool{}
	for _, p := range touched {
		if lx.InSkippedDir(p) {
			set[p] = true
		} else {
			keepTouched = append(keepTouched, p)
		}
	}
	for _, p := range deleted {
		if lx.InSkippedDir(p) {
			set[p] = true
		} else {
			keepDeleted = append(keepDeleted, p)
		}
	}
	standing, err := skippedDirPaths(s, domainKey)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, p := range standing {
		set[p] = true
	}
	return keepTouched, keepDeleted, sortedMapKeys(set), nil
}

// sweepFiles is the sweep's changed set: every git-tracked file of the pinned
// commit inside the domain's scan scope (not only the ones a tree-sitter
// extractor supports), and as deleted every path the domain holds a coverage
// row for that the commit no longer carries, or that sits in a skipped directory
// (a lexicon rule that holds for every domain). The commit, not the live HEAD:
// a checkout that moved on while the refresh ran must not change what it judges.
//
// A file the commit carries but the domain's scan scope leaves out is NOT deleted:
// another domain may include it, and the verify phase's deleted list is
// domain-agnostic. outOfScopePaths names those, and graph.RetireOutOfScopeFiles
// retires them for this domain only.
func (e Env) sweepFiles(s *store.Store, domainKey, head string) (touched, deleted []string, err error) {
	gitDir := e.RepoDir
	tree, err := treeAtCommit(gitDir, head)
	if err != nil {
		return nil, nil, fmt.Errorf("sweep: %w", err)
	}
	cfg := e.domainScanConfig(domainKey)
	for p := range tree {
		if graph.InScope(p, cfg) {
			touched = append(touched, p)
		}
	}
	sort.Strings(touched)
	cov, err := s.ListCoverage(domainKey)
	if err != nil {
		return nil, nil, err
	}
	backing, err := s.BackingFilePaths(domainKey)
	if err != nil {
		return nil, nil, err
	}
	lx := lexicon.Default()
	gone := map[string]bool{}
	for _, c := range cov {
		if _, tracked := tree[c.FilePath]; !tracked || lx.InSkippedDir(c.FilePath) {
			gone[c.FilePath] = true
		}
	}
	for p := range backing {
		if lx.InSkippedDir(p) {
			gone[p] = true
		}
	}
	return touched, sortedMapKeys(gone), nil
}

// outOfScopePaths lists the paths this domain's scan scope leaves out that the domain has READ as code: a
// coverage row of a code reader (graph.CodeReaderExtractors) on a tracked file outside every skipped
// directory for which graph.InScope says no. Only code-reader coverage decides it. A node's file_path, a
// resolver creation row and a configuration or dependency reader's row never do: those readers read their
// documents (.env, appsettings.json, a root package.json) whatever the include says.
func (e Env) outOfScopePaths(s *store.Store, domainKey, head string) ([]string, error) {
	tree, err := treeAtCommit(e.RepoDir, head)
	if err != nil {
		return nil, fmt.Errorf("sweep: %w", err)
	}
	cov, err := s.ListCoverage(domainKey)
	if err != nil {
		return nil, err
	}
	return outOfScopeOfCoverage(cov, func(p string) bool { _, ok := tree[p]; return ok }, e.domainScanConfig(domainKey)), nil
}

// outOfScopeOfCoverage is the shared rule of outOfScopePaths: of the coverage rows, the paths a code
// reader read, that are still tracked, outside every skipped directory, which the scan config leaves out.
func outOfScopeOfCoverage(cov []store.CoverageRow, tracked func(string) bool, cfg *manifest.ScanConfig) []string {
	lx := lexicon.Default()
	out := map[string]bool{}
	for _, c := range cov {
		if !graph.IsCodeReaderExtractor(c.ExtractorID) || lx.InSkippedDir(c.FilePath) {
			continue
		}
		if tracked(c.FilePath) && !graph.InScope(c.FilePath, cfg) {
			out[c.FilePath] = true
		}
	}
	return sortedMapKeys(out)
}

// domainScanConfig is the manifest's scan config for the domain, or nil (only
// the always-exclude patterns apply) when the manifest does not name it.
func (e Env) domainScanConfig(domainKey string) *manifest.ScanConfig {
	m, err := manifest.LoadFile(e.ManifestPath)
	if err != nil {
		return nil
	}
	if cfg, ok := m.ScanConfigFor(domainKey); ok {
		return cfg
	}
	return nil
}

// StructuralPhase re-extracts the structure of everything that changed since
// the structural pointer (not since the verification one — they move apart on
// purpose) and hands graph.StructuralRefresh the files and the reader.
func (e Env) StructuralPhase(g *graph.Graph, domainKey, head string, batch int, forceSweep bool) (*graph.StructuralResult, error) {
	// The real files of the legacy evidence paths this run's repair closed are read in addition to the phase's
	// own targets; once they are read, what only the closed rows backed and the reading no longer states leaves
	// the graph (graph.FinishEvidencePathRepair).
	force := g.PendingEvidencePathReads(domainKey)
	res, err := e.structuralPhase(g, domainKey, head, batch, forceSweep, force)
	if err != nil || len(force) == 0 {
		return res, err
	}
	var revID int64
	notRead := map[string]bool{}
	if res != nil {
		revID = res.RevisionID
		for _, f := range res.Failed {
			notRead[f] = true
		}
		for _, f := range res.Unread {
			notRead[f] = true
		}
	} else if rev, lerr := g.Store().GetLatestRevision(domainKey); lerr == nil {
		revID = rev.RevisionID
	}
	if ferr := g.FinishEvidencePathRepair(domainKey, revID, notRead); ferr != nil {
		return res, ferr
	}
	return res, nil
}

func (e Env) structuralPhase(g *graph.Graph, domainKey, head string, batch int, forceSweep bool, force []string) (*graph.StructuralResult, error) {
	gitDir := e.RepoDir
	tree := sync.OnceValues(func() (map[string]treeEntry, error) { return treeAtCommit(gitDir, head) })
	reader := newPinnedReader(gitDir, head)
	defer reader.Close()
	in := graph.StructuralInput{
		DomainKey:          domainKey,
		HeadSHA:            head,
		Tech:               e.manifestTech(),
		BacklogBatch:       batch,
		ForceRead:          force,
		ReconcileFileNodes: forceSweep,
		// the scope discovery and the sweep use: a backlog target outside it is gone for this domain
		InScope: e.domainScopeFilter(domainKey),
		// The phase diffs COMMITS, so it reads commits. Reading the working
		// tree would put structure in the graph that no commit contains —
		// a half-staged file, an editor buffer — attributed to the commit
		// that does not contain it, and record its bytes as already seen.
		ReadFile: reader.Read, // an empty file read without an error is empty, not unreadable
		// the files of the commit: the import index a full scan has, so an aliased import names the same file
		// Only the files a scan's code index holds: a vendored twin of `graphql/builder.ts` is no candidate there,
		// nor is a minified or oversize one (the scan does not lex it), so none of them may make the alias
		// ambiguous here.
		ListFiles: func() ([]string, error) {
			tree, err := tree()
			if err != nil {
				return nil, err
			}
			files := make([]string, 0, len(tree))
			for p, ent := range tree {
				if isCodeIndexed(p) && sourceEligible(p, ent, reader) {
					files = append(files, p)
				}
			}
			sort.Strings(files)
			return files, nil
		},
		// the blob ids of the commit's tree: a stored reading is matched to the commit's content, and no file
		// body outside the batch is opened for it
		BlobOf: func(p string) (string, bool) {
			tree, err := tree()
			if err != nil {
				return "", false
			}
			ent, ok := tree[p]
			return ent.blob, ok
		},
	}

	run := func() (*graph.StructuralResult, error) {
		// BlobOf can report absence only after the commit tree was read.
		if _, err := tree(); err != nil {
			return nil, fmt.Errorf("structural: commit tree: %w", err)
		}
		return e.structural(g, in)
	}

	base, sweep, forgetAfter := e.StructuralBase(g.Store(), domainKey)
	if forceSweep {
		// --sweep: whatever the pointers say, every supported in-scope file is
		// re-extracted. The pointer-forgetting fallback is moot — nothing is
		// diffed — so the records it would drop are simply overwritten.
		base, sweep, forgetAfter = "", true, 0
	}
	var forgotten []string
	if forgetAfter > 0 {
		// The pointer was earned on a branch this checkout cannot reach; the
		// content records those runs wrote go with it.
		//
		// Listed before they are dropped, because dropping a record only means
		// "look at this file again" and the look is driven by the diff — which,
		// now that the pointer has fallen back, does not mention these files at
		// all. Left alone, their nodes and edges keep asserting structure from
		// a branch nobody merged while the pointer says complete.
		var err error
		forgotten, err = g.Store().StructuralHashPathsAfter(domainKey, forgetAfter)
		if err != nil {
			return nil, err
		}
		if _, err := g.Store().DeleteStructuralHashesAfter(domainKey, forgetAfter); err != nil {
			return nil, err
		}
	}
	if sweep {
		// No structural phase has ever completed here, so there is no baseline
		// to diff against: every supported file is owed structure. Bounded per
		// run by graph.DefaultBacklogBatch — the remainder is reported and the
		// pointer stays put until it is drained.
		files, err := e.supportedFilesAtCommit(domainKey, head)
		if err != nil {
			return nil, err
		}
		// A sweep lists what HEAD HAS, so nothing in it can say a file is gone.
		// Across the several runs a drain takes, a file extracted by an earlier
		// batch can be deleted before the last one finishes: it silently stops
		// appearing, and its evidence, its edges and its content record outlive
		// it under a pointer that then stamps complete. Worse, that record can
		// never be re-read (git show fails) nor dropped, so the next pack bump
		// puts it in a backlog that cannot drain and the pointer wedges.
		//
		// What the domain has a record for but HEAD no longer carries is
		// exactly that set.
		deleted, err := goneFromHead(g.Store(), domainKey, files)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 && len(deleted) == 0 && len(force) == 0 {
			// Nothing structural to read, so no structural result: a result
			// makes the caller state the manifest's infrastructure and product
			// nodes, which a repository with no structural-supported file
			// never had. A forced sweep still owns the file identity repair
			// of the nodes a model scan left.
			if forceSweep {
				if rev, err := g.Store().GetLatestRevision(domainKey); err == nil {
					if err := g.RepairFileIdentities(domainKey, rev.RevisionID, in.BlobOf); err != nil {
						return nil, err
					}
				} else if !errors.Is(err, store.ErrNotFound) {
					return nil, err
				}
			}
			return nil, nil
		}
		in.Changed = files
		in.Deleted = deleted
		return run()
	}

	if base == head {
		// The pointer is at HEAD, so the diff is empty — but a rules-pack bump
		// makes files re-extractable without anyone committing anything, and
		// gating on "has the diff moved" would leave that backlog sitting
		// there until somebody happened to commit.
		backlog, err := g.Store().CountStructuralHashesNotOnPack(domainKey, rules.PackVersion)
		if err != nil {
			return nil, err
		}
		if backlog == 0 && len(force) == 0 {
			return nil, nil
		}
		return run()
	}
	files, err := gitdiff.ChangedFiles(gitDir, base, head)
	if err != nil {
		return nil, fmt.Errorf("structural diff (base %s): %w", ShortSHA(base), err)
	}
	// The same scope the sweep enforces. supportedFilesAtHead narrows to the
	// domain's scan globs so the sweep cannot claim files another domain owns;
	// without the same filter here, a file the sweep deliberately skipped was
	// claimed by this domain the moment a later commit happened to touch it,
	// and the two entry points disagreed about what the domain contains.
	inScope := e.domainScopeFilter(domainKey)
	for _, f := range files {
		if !inScope(f.Path) && !(f.OldPath != "" && inScope(f.OldPath)) {
			continue
		}
		switch f.Status {
		case "D":
			in.Deleted = append(in.Deleted, f.Path)
		case "R":
			// A rename is both: the new path has to be read, and the old one
			// stops asserting anything at all. Each side is judged on its own
			// scope — a file renamed into or out of the domain is a real
			// addition or a real removal for it.
			if inScope(f.Path) {
				in.Changed = append(in.Changed, f.Path)
			}
			if f.OldPath != "" && inScope(f.OldPath) {
				in.Deleted = append(in.Deleted, f.OldPath)
			}
		default:
			in.Changed = append(in.Changed, f.Path)
		}
	}
	// Files the pointer's fallback forgot are not in this diff — the branch
	// that structured them is unreachable, so nothing since the new base
	// mentions them. Whatever HEAD still has is re-read under the base this run
	// can actually stand behind; the rest is gone and says so.
	if len(forgotten) > 0 {
		atHead, gone, err := splitByPresenceAtCommit(gitDir, head, forgotten)
		if err != nil {
			return nil, err
		}
		for _, p := range atHead {
			if inScope(p) {
				in.Changed = append(in.Changed, p)
			}
		}
		for _, p := range gone {
			if inScope(p) {
				in.Deleted = append(in.Deleted, p)
			}
		}
	}
	in.Changed = dedupePaths(in.Changed)
	in.Deleted = dedupePaths(in.Deleted)
	if len(in.Changed) == 0 && len(in.Deleted) == 0 {
		// Nothing structural in the diff — but the pointer still has to reach
		// HEAD, or a run of docs-only commits leaves the graph looking as if
		// nobody had structured them.
		in.Changed = nil
	}
	return run()
}

// StructuralBase picks the commit phase 2 diffs from, and whether it has to
// sweep the whole repo instead.
//
// Its own pointer first: the newest COMPLETED structural phase, which is the
// only commit up to which structure is guaranteed. A pointer this checkout
// cannot reach (built on a branch that was never merged) is unusable, and the
// scan is the fallback — a scan read those files, so diffing from it re-reads
// only what changed since. With neither, nothing structural has ever been
// established here and the answer is the whole repo.
// forgetAfter, when non-zero, is the revision past which this domain's content
// records have to be forgotten before anything else happens: they were written
// by structural runs on a branch this history does not contain.
func (e Env) StructuralBase(s *store.Store, domainKey string) (base string, sweep bool, forgetAfter int64) {
	rev, err := revOrNil(s.LatestStructuralRevision(domainKey))
	if err == nil && rev != nil && rev.GitAfterSHA != "" {
		if isAncestorOfHEAD(e.RepoDir, rev.GitAfterSHA) {
			return rev.GitAfterSHA, false, 0
		}
		if scan, err := revOrNil(s.LatestScanRevision(domainKey)); err == nil && scan != nil &&
			scan.GitAfterSHA != "" && isAncestorOfHEAD(e.RepoDir, scan.GitAfterSHA) {
			return scan.GitAfterSHA, false, scan.RevisionID
		}
	}
	return "", true, 0
}

// goneFromHead returns the files this domain has a structural record for that
// HEAD no longer offers — deleted, or moved out of the domain's scan scope.
// Either way the domain must stop asserting their structure.
func goneFromHead(s *store.Store, domainKey string, atHead []string) ([]string, error) {
	recorded, err := s.FilesWithStructuralHash(domainKey)
	if err != nil {
		return nil, err
	}
	if len(recorded) == 0 {
		return nil, nil
	}
	present := make(map[string]struct{}, len(atHead))
	for _, p := range atHead {
		present[p] = struct{}{}
	}
	var gone []string
	for _, p := range recorded {
		if _, ok := present[p]; !ok {
			gone = append(gone, p)
		}
	}
	return gone, nil
}

// splitByPresenceAtCommit sorts paths into those the commit still carries and those it
// does not, from one tree listing rather than a subprocess per path.
func splitByPresenceAtCommit(gitDir, rev string, paths []string) (atHead, gone []string, err error) {
	tree, err := treeAtCommit(gitDir, rev)
	if err != nil {
		return nil, nil, fmt.Errorf("structural: %w", err)
	}
	for _, p := range paths {
		if _, ok := tree[p]; ok {
			atHead = append(atHead, p)
		} else {
			gone = append(gone, p)
		}
	}
	return atHead, gone, nil
}

// dedupePaths keeps the first occurrence of each path. The structural input is
// assembled from several sources — the diff, the pointer's forgotten set — and
// they can legitimately name the same file.
func dedupePaths(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	seen := make(map[string]struct{}, len(paths))
	out := paths[:0]
	for _, p := range paths {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// supportedFilesAtCommit is every file in the pinned commit's tree with a deterministic
// extractor, narrowed to the domain's own scan.include/exclude when the
// manifest defines them — the sweep must not claim files another domain owns.
//
// The commit's tree, not the index and not the live HEAD: the phase reads
// committed blobs of the commit it was given.
func (e Env) supportedFilesAtCommit(domainKey, rev string) ([]string, error) {
	tree, err := treeAtCommit(e.RepoDir, rev)
	if err != nil {
		return nil, fmt.Errorf("structural: %w", err)
	}
	inScope := e.domainScopeFilter(domainKey)
	var files []string
	for path := range tree {
		if !structural.Supported(path) || !inScope(path) {
			continue
		}
		files = append(files, path)
	}
	sort.Strings(files)
	return files, nil
}

// domainScopeFilter is the domain's scan scope as discovery states it: graph.InScope
// over the domain's manifest scan config (skipped directories, the always-exclude
// patterns such as **/generated/** and **/migrations/**, the manifest exclude even
// when there is no include, the include). A manifest that does not mention the
// domain says nothing about which files are its own, so the config is nil and only
// the rules every scan has apply: narrowing by another domain's patterns would
// silently leave files unstructured forever. The structural file list, the
// sweep's touched list and discovery all decide with this one predicate.
func (e Env) domainScopeFilter(domainKey string) func(string) bool {
	cfg := e.domainScanConfig(domainKey)
	return func(path string) bool { return graph.InScope(path, cfg) }
}

// manifestTech is the rule packs the structural extractor applies. A missing or
// broken manifest is not an error here: the packs are an enrichment, and a
// refresh that refused to run without one would break every repo that has not
// filled it in.
func (e Env) manifestTech() []string {
	m, err := manifest.LoadFile(e.ManifestPath)
	if err != nil {
		return nil
	}
	return m.Tech
}

// RefreshBase picks the commit the VERIFICATION phase diffs from: the newer of
// the last scan and the last refresh, and never a layer import or the
// structural phase's own revision (LatestRefreshRevision excludes those).
//
// The two rules it enforces are the two ways the naive "newest revision of any
// kind" answer goes wrong.
//
// A surface import is named by the commit the EXTRACT was made at — a product
// generates it whenever it likes, on whatever branch it likes — so it says
// nothing about which commit the code knowledge came from. Diffing from it
// re-reads files nobody touched: measured live in okeep/auto, 72 files
// stale-marked where the true base gives 1.
//
// And a base must actually be on this branch. A commit that is not an ancestor
// of HEAD produces a diff of the symmetric difference — every file either side
// touched — which reads as "the world changed" rather than as "I cannot answer
// that". The scan is the fallback, and when even that is off-branch the answer
// is a refusal, not a guess.
func (e Env) RefreshBase(s *store.Store) (*store.Revision, error) {
	scanRev, err := revOrNil(s.LatestScanRevision(""))
	if err != nil {
		return nil, err
	}
	refreshRev, err := revOrNil(s.LatestRefreshRevision(""))
	if err != nil {
		return nil, err
	}
	if scanRev == nil {
		return nil, errors.New("no prior scan found — run a full scan before refresh")
	}

	base := scanRev
	if refreshRev != nil && refreshRev.RevisionID > base.RevisionID && refreshRev.GitAfterSHA != "" {
		base = refreshRev
	}
	if base.GitAfterSHA == "" {
		return nil, errors.New("last revision has no git SHA — cannot diff; run a full scan")
	}
	if isAncestorOfHEAD(e.RepoDir, base.GitAfterSHA) {
		return base, nil
	}
	if base != scanRev && scanRev.GitAfterSHA != "" && isAncestorOfHEAD(e.RepoDir, scanRev.GitAfterSHA) {
		return scanRev, nil
	}
	return nil, fmt.Errorf(
		"the graph's commit %s is not an ancestor of HEAD — it was built on a branch this checkout does not contain; "+
			"check out that branch or rescan before refresh", ShortSHA(scanRev.GitAfterSHA))
}

// isAncestorOfHEAD is false both for "no" and for "that commit is not in this
// repo at all" — a base this checkout cannot reach is unusable either way.
func isAncestorOfHEAD(repoDir, sha string) bool {
	if !gitutil.OK(repoDir, "cat-file", "-e", sha+"^{commit}") {
		return false
	}
	return gitutil.OK(repoDir, "merge-base", "--is-ancestor", sha, "HEAD")
}

// revOrNil maps ErrNotFound to (nil, nil): "there is no such revision" is an
// answer this caller acts on, not a failure.
func revOrNil(rev *store.Revision, err error) (*store.Revision, error) {
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rev, nil
}

// DiffFiles lists what changed and what was deleted between base and
// head, through the same reader phase 2 uses.
//
// Phase 1 used to run its own `git diff --name-only` and split on newlines,
// which lost two kinds of file. A path with a non-ASCII byte came back
// C-quoted — `"src/caf\303\251.ts"`, quotation marks included — so it matched
// no extension, matched no evidence row, and left phase 1 concluding that
// nothing it knows about changed: the graph then stamped verified@HEAD over a
// file whose evidence it never looked at. And a rename reported only the new
// path, so the old one kept asserting facts about a file that no longer exists.
//
// gitdiff.ChangedFiles reads NUL-separated records with core.quotePath off, so
// neither can happen, and both phases now see one diff.
func (e Env) DiffFiles(base, head string) (touched, deleted []string, err error) {
	files, derr := gitdiff.ChangedFiles(e.RepoDir, base, head)
	if derr != nil {
		return nil, nil, fmt.Errorf("git diff failed (base %s): %w", base, derr)
	}
	for _, f := range files {
		switch f.Status {
		case "D":
			deleted = append(deleted, f.Path)
		case "R":
			// A rename is both: the new path changed, and the old one stops
			// asserting anything at all.
			touched = append(touched, f.Path)
			if f.OldPath != "" {
				deleted = append(deleted, f.OldPath)
			}
		default:
			touched = append(touched, f.Path)
		}
	}
	return touched, deleted, nil
}

// FilterRefreshable keeps the files whose type the deterministic refresh can
// re-verify (see RefreshExtensions).
func FilterRefreshable(files []string) []string {
	var out []string
	for _, f := range files {
		if structural.IsGraphQLDocument(f) { // the one extension list both refresh phases share
			out = append(out, f)
			continue
		}
		if IsConfigFile(f) { // a config file's evidence (an address in .env, application.yml) goes stale when it changes
			out = append(out, f)
			continue
		}
		for _, ext := range RefreshExtensions {
			if strings.HasSuffix(f, ext) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// treeEntry is a blob of a commit's tree: its git id and its size in bytes.
type treeEntry struct {
	blob string
	size int64
}

// treeAtCommit maps every file the commit holds (repo-relative, slash separated) to its blob, from
// one `git ls-tree -r -l`.
func treeAtCommit(gitDir, rev string) (map[string]treeEntry, error) {
	cmd := exec.Command("git", "-C", gitDir, "-c", "core.quotePath=false", "ls-tree", "-r", "-l", "-z", rev)
	cmd.Env = cleanGitEnv(os.Environ()) // a trace on stdout would be taken for tree records
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s: %w", rev, err)
	}
	out := string(raw)
	tree := map[string]treeEntry{}
	for _, rec := range strings.Split(out, "\x00") {
		// <mode> SP <type> SP <object> SP+ <size> TAB <path>
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 4 && fields[1] == "blob" {
			size, _ := strconv.ParseInt(fields[3], 10, 64)
			tree[p] = treeEntry{blob: fields[2], size: size}
		}
	}
	return tree, nil
}

// sourceEligible applies the full scan's source rules to a file of the pinned commit: one over the size
// limit, or a bundle (a line over the limit, or dense text), is not lexed there and so is no candidate of
// the import index. A file too small to be a bundle is decided from its size alone; only the others are
// read, from the commit.
func sourceEligible(p string, ent treeEntry, r *pinnedReader) bool {
	l := lexicon.Default().SourceLimits
	if l.MaxBytes > 0 && ent.size > int64(l.MaxBytes) {
		return false
	}
	floor := int64(-1) // the smallest size at which a file can be a bundle
	if l.MaxLineBytes > 0 {
		floor = int64(l.MaxLineBytes) + 1
	}
	if l.DenseMinBytes > 0 && l.DenseAvgLine > 0 && (floor < 0 || int64(l.DenseMinBytes) < floor) {
		floor = int64(l.DenseMinBytes)
	}
	if floor < 0 || ent.size < floor {
		return true
	}
	raw, err := r.Read(p)
	if err != nil {
		return true // unreadable here is not a reason to drop a candidate the scan may hold
	}
	code, _ := lexicon.Default().SourceSkip(raw)
	return code == ""
}
