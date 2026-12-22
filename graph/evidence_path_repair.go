package graph

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/store"
)

// legacyPathExtractors are the rows the evidence path repair judges: the structural phase's. The extension-less
// path was measured on those rows only; chronicle-scan and chronicle-ast rows at a legacy path are left alone
// (documented in CLAUDE.md).
var legacyPathExtractors = []string{structural.ExtractorID}

// evidencePathAction is what the repair decided for the live legacy structural rows of one stored path.
type evidencePathAction struct {
	path    string
	target  string // the one real file, "" when none (missing or ambiguous)
	code    string
	detail  string
	inScope bool // the real file is in the domain's scope: it is read again
}

// planEvidencePathRepair finds the paths of the domain's live chronicle-structural evidence that are no file of
// the commit. The rules are those of the node path repair (matchSourcePath): the path resolves when the import
// suffixes name exactly one real file; a path that spells no real file (no source extension, not in a skipped
// directory) is missing or ambiguous. A path that spells a source extension, a skipped directory or lies outside
// the repository belongs to the deletion and skipped-directory retirements, never to this repair.
//
// inScope is the domain's scan scope (nil: every file is in scope); a real file in a skipped directory is out of
// scope whatever the scope says.
func (g *Graph) planEvidencePathRepair(domainKey string, blobOf func(string) (string, bool), inScope func(string) bool) ([]evidencePathAction, error) {
	paths, err := g.store.LiveEvidencePathsOfDomain(domainKey, legacyPathExtractors)
	if err != nil {
		return nil, err
	}
	probe := *g
	probe.commitBlobs = blobOf
	defer probe.fileTypesBegin(false, false)()
	lx := g.lex()
	var out []evidencePathAction
	for _, p := range paths {
		if !filepath.IsLocal(p) || lx.InSkippedDir(p) {
			continue
		}
		m := probe.matchSourcePath(p)
		switch {
		case m.exists:
			continue
		case m.file != "" && m.file != p:
			a := evidencePathAction{path: p, target: m.file, detail: p + " -> " + m.file}
			if lx.InSkippedDir(m.file) || inScope != nil && !inScope(m.file) {
				a.code = CodeEvidencePathOutOfScope
			} else {
				a.code, a.inScope = CodeEvidencePathRepaired, true
			}
			out = append(out, a)
		case m.file != "":
			continue
		case lx.Families.Ext[strings.ToLower(filepath.Ext(p))] != "":
			continue
		case len(m.candidates) > 1:
			out = append(out, evidencePathAction{path: p, code: CodeEvidencePathMissing, detail: "ambiguous: " + strings.Join(m.candidates, ", ")})
		default:
			out = append(out, evidencePathAction{path: p, code: CodeEvidencePathMissing, detail: "no source file matches"})
		}
	}
	return out, nil
}

// pendingEvidencePathsKey is the setting that carries a run's closed legacy paths from the repair to the end of
// the structural phase that follows it: legacy path -> the real file that is read again. It is persisted, so a
// crash, a refresh without its structural phase or two processes lose nothing.
func pendingEvidencePathsKey(domainKey string) string { return "w7:evidence-path-pending:" + domainKey }

func pendingEvidencePaths(s *store.Store, domainKey string) map[string]string {
	out := map[string]string{}
	if raw, err := s.GetSetting(pendingEvidencePathsKey(domainKey)); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

func savePendingEvidencePaths(s *store.Store, domainKey string, pending map[string]string) error {
	raw := ""
	if len(pending) > 0 {
		b, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	return s.SetSetting(pendingEvidencePathsKey(domainKey), raw)
}

// PendingEvidencePathReads are the in-scope real files whose legacy rows a repair closed and whose structural
// reading is still owed: the structural phase reads exactly these in addition to its own targets, whatever their
// hash says.
func (g *Graph) PendingEvidencePathReads(domainKey string) []string {
	set := map[string]bool{}
	for _, real := range pendingEvidencePaths(g.store, domainKey) {
		set[real] = true
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// RepairEvidencePathsAtHead closes the domain's legacy structural rows that stand at a path no file of the
// commit has, on the revision at headSHA (claimed only when there is something to close). It runs ONCE per
// domain per run, BEFORE that run's structural phase, with the domain's scope passed explicitly (nil: every file
// is in scope). A closed row is never reopened and nothing is restated through AddEvidence (its dedup would
// reopen rows of an excluded file): the real file is read again instead. It returns the in-scope real files
// whose rows it closed (the same files PendingEvidencePathReads gives until the structural phase finished).
//
// For each stored path:
//
//   - one real file OUTSIDE the domain's scope: the rows are superseded (W7-EVIDENCE-PATH-OUT-OF-SCOPE); the file
//     owes no reading, so the facts nothing else backs are retired here;
//   - one real file IN scope: the rows are superseded (W7-EVIDENCE-PATH-REPAIRED, the real path in the detail)
//     and the path is recorded as pending: the structural phase reads the real file and FinishEvidencePathRepair
//     retires what only the closed rows backed and the reading no longer states;
//   - none, or several: the rows are superseded once (W7-EVIDENCE-PATH-MISSING), and what only they backed is
//     retired.
func (g *Graph) RepairEvidencePathsAtHead(domainKey, headSHA string, blobOf func(string) (string, bool), inScope func(string) bool) ([]string, error) {
	plan, err := g.planEvidencePathRepair(domainKey, blobOf, inScope)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", CodeEvidencePathMissing, err)
	}
	if len(plan) == 0 {
		return nil, nil
	}
	revID, _, err := g.store.ClaimRevision(store.RevisionClaim{
		DomainKey: domainKey, AfterSHA: headSHA, TriggerKind: "git_hook", Mode: "incremental",
		Metadata: `{"kind":"refresh"}`,
		Merge:    map[string]any{"refresh": map[string]any{"noop": false}},
	})
	if err != nil {
		return nil, fmt.Errorf("%s: claim revision: %w", CodeEvidencePathMissing, err)
	}
	reads := map[string]bool{}
	apply := func(tx *store.Store) error {
		pending := pendingEvidencePaths(tx, domainKey)
		for _, a := range plan {
			rows, err := tx.LiveEvidenceOfDomainPath(domainKey, a.path, legacyPathExtractors)
			if err != nil {
				return err
			}
			for _, row := range rows {
				reason := "the stored path " + a.path + " is no file of the commit"
				if _, err := tx.SupersedeEvidenceByIDs([]int64{row.EvidenceID}, revID, reason); err != nil {
					return err
				}
				d := Disposition{Stage: StageResolve, Kind: "evidence", Code: a.code, Detail: a.detail, File: a.path, Outcome: OutcomeDropped, Result: row.ExtractorID}
				if a.inScope {
					d.File, d.Outcome = a.target, OutcomeRewritten
				}
				g.note(d)
			}
			if a.inScope {
				pending[a.path] = a.target
				reads[a.target] = true
			}
		}
		return savePendingEvidencePaths(tx, domainKey, pending)
	}
	if g.store.InTx() {
		err = apply(g.store)
	} else {
		err = g.store.WithTx(apply)
	}
	if err != nil {
		return nil, err
	}
	// What only the closed rows backed leaves the graph now when no reading is owed for it (the file is out of
	// scope, or no file is there); for a file in scope FinishEvidencePathRepair judges it by the current reading.
	var retire []string
	for _, a := range plan {
		if !a.inScope {
			retire = append(retire, a.path)
		}
	}
	if len(retire) > 0 {
		if _, _, err := g.store.RetireUnbackedByFiles(domainKey, retire, revID); err != nil {
			return nil, fmt.Errorf("%s: retire unbacked facts: %w", CodeEvidencePathOutOfScope, err)
		}
		if err := g.retireOrphanReferencedEntities(domainKey, revID); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(reads))
	for f := range reads {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// FinishEvidencePathRepair runs after the structural phase that read the pending files. It retires what only
// the closed legacy rows backed and the reading no longer states (RetireUnbackedByFiles over the legacy paths
// and the real files: an edge or node no live row backs any more is deactivated, what the reading restated stays)
// and clears the pending paths. A file the phase could not read (failed, unread) keeps its pending path: the
// phase's retry set reads it again and the next structural phase finishes the repair.
func (g *Graph) FinishEvidencePathRepair(domainKey string, revisionID int64, notRead map[string]bool) error {
	pending := pendingEvidencePaths(g.store, domainKey)
	if len(pending) == 0 {
		return nil
	}
	var retire []string
	for legacy, real := range pending {
		if notRead[real] {
			continue
		}
		retire = append(retire, legacy, real)
		delete(pending, legacy)
	}
	if len(retire) == 0 {
		return nil
	}
	sort.Strings(retire)
	e, n, err := g.store.RetireUnbackedByFiles(domainKey, retire, revisionID)
	if err != nil {
		return fmt.Errorf("%s: retire unbacked facts: %w", CodeEvidencePathRepaired, err)
	}
	if e+n > 0 {
		g.note(Disposition{Stage: StageResolve, Kind: "evidence", Code: CodeEvidencePathRepaired, Outcome: OutcomeDropped,
			Detail: fmt.Sprintf("retired %d edges and %d nodes that only the closed legacy rows backed and the current reading does not state", e, n)})
	}
	if err := g.retireOrphanReferencedEntities(domainKey, revisionID); err != nil {
		return err
	}
	return savePendingEvidencePaths(g.store, domainKey, pending)
}
