package graph

import (
	"encoding/json"
	"fmt"
	"github.com/alexdx2/chronicle-core/gitutil"
	"os"
	"time"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
)

// VerifyFileResult is the result of verifying all stale evidence in a file.
type VerifyFileResult struct {
	File                string               `json:"file"`
	VerifierID          string               `json:"verifier_id"`
	VerifierVersion     string               `json:"verifier_version"`
	Results             []EvidenceVerifyItem `json:"results"`
	Summary             VerifySummary        `json:"summary"`
	ObligationSatisfied bool                 `json:"obligation_satisfied"`
}

// EvidenceVerifyItem is the result for a single evidence row.
type EvidenceVerifyItem struct {
	EvidenceID     int64  `json:"evidence_id"`
	Target         string `json:"target"`
	AssertionKind  string `json:"assertion_kind"`
	Status         string `json:"status"`
	ChangeType     string `json:"change_type,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ActionTaken    string `json:"action_taken"`
	LocatorUpdated bool   `json:"locator_updated"`
	NeedsClaude    bool   `json:"needs_claude"`
}

// VerifySummary counts results.
type VerifySummary struct {
	Checked     int `json:"checked"`
	Valid       int `json:"valid"`
	Moved       int `json:"moved"`
	Missing     int `json:"missing"`
	Changed     int `json:"changed"`
	Ambiguous   int `json:"ambiguous"`
	Unsupported int `json:"unsupported"`
	// Unchanged counts rows whose previous verdict stood after an
	// inconclusive check. A stale row may still need a semantic reading.
	Unchanged int `json:"unchanged,omitempty"`
}

// VerifyFileEvidence runs mechanical verification on all stale evidence for a file.
func (g *Graph) VerifyFileEvidence(filePath string, revisionID int64, domainKey string) (*VerifyFileResult, error) {
	return g.verifyFileEvidence(filePath, revisionID, domainKey, nil)
}

// verifyFileEvidence is VerifyFileEvidence that knows which rows the caller
// has just taken from valid to stale (withdrawn). Such a row whose file still
// has the bytes it was recorded from (its blob) and whose re-check cannot
// decide (no verifier for its assertion, no assertion, the text found on
// several lines) is put back as it was: the same bytes give the verdict they
// gave when the row was written, and an undecided re-check is no reason to
// withdraw it. A sweep of an unchanged commit would otherwise strip every
// such row from the graph (a dependency's package node, a field read of a
// common name). A decided re-check (missing, moved, verified) applies as
// before, and a file whose bytes changed keeps the row stale for a new reading.
//
// The same holds the other way. A row this run did not withdraw entered the
// re-check already stale (an earlier reading or check withdrew it) or rejected;
// a re-check that cannot decide leaves it as it found it. Without this, a row
// with no line (the verifier finds its text somewhere and keeps it asserted)
// that a re-read withdrew came back on the next sweep, and a review built on
// that graph reported it as added. With withdrawn nil we cannot infer the
// previous state, but an undecided check still cannot undo a refutation.
func (g *Graph) verifyFileEvidence(filePath string, revisionID int64, domainKey string, withdrawn map[int64]bool) (*VerifyFileResult, error) {
	startedAt := time.Now().UTC().Format(time.RFC3339)

	// Get evidence this file needs to re-examine: stale rows, plus rows
	// rejected at creation time (which stay evidence_status='valid' and
	// would otherwise never be looked at again).
	evidence, err := g.store.ListReverifiableEvidenceByFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("VerifyFileEvidence: %w", err)
	}

	// Nothing to verify: the obligation is met without opening the file (a sweep names every tracked file, and
	// most of them have no evidence; reading each one is a git process apiece).
	if len(evidence) == 0 {
		result := &VerifyFileResult{File: filePath, VerifierID: "mixed", VerifierVersion: "v1"}
		g.recordVerificationRun(revisionID, domainKey, filePath, "mixed", "v1", "succeeded", result.Summary, startedAt)
		g.SatisfyFileObligation(revisionID, filePath)
		result.ObligationSatisfied = true
		return result, nil
	}

	// Read file content. Evidence paths are repository-relative: the project
	// root says which tree they are in, not the process's working directory.
	var content []byte
	if g.verifyReader != nil {
		content, err = g.verifyReader(filePath)
		if err == nil && content == nil {
			content = []byte{} // an empty file of the commit is empty, not gone
		}
	} else {
		content, err = os.ReadFile(signalPath(ProjectRoot(), filePath))
	}
	if err != nil {
		// File doesn't exist — all evidence is missing
		result := &VerifyFileResult{
			File:    filePath,
			Summary: VerifySummary{Checked: len(evidence), Missing: len(evidence)},
		}
		for _, ev := range evidence {
			_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "stale", "missing", "file not found", 0, 0, revisionID)
			result.Results = append(result.Results, EvidenceVerifyItem{
				EvidenceID:    ev.EvidenceID,
				Target:        formatEvidenceTarget(ev),
				AssertionKind: ev.AssertionKind,
				Status:        "missing",
				Reason:        "file not found",
				ActionTaken:   "kept_stale",
			})
		}
		g.recordVerificationRun(revisionID, domainKey, filePath, "file_check", "v1", "succeeded", result.Summary, startedAt)
		g.SatisfyFileObligation(revisionID, filePath)
		result.ObligationSatisfied = true
		return result, nil
	}

	reg := verify.DefaultRegistry()
	result := &VerifyFileResult{
		File: filePath,
	}
	contentBlob := ""
	for _, ev := range evidence {
		if withdrawn[ev.EvidenceID] && ev.BlobSHA != "" {
			contentBlob, _ = gitutil.BlobSHA(ProjectRoot(), content)
			break
		}
	}

	for _, ev := range evidence {
		unchanged := withdrawn[ev.EvidenceID] && ev.BlobSHA != "" && ev.BlobSHA == contentBlob
		earlier := withdrawn != nil && !withdrawn[ev.EvidenceID]
		item := g.verifyOneEvidence(ev, content, reg, revisionID, unchanged, earlier)
		result.Results = append(result.Results, item)

		switch item.Status {
		case "valid":
			if item.LocatorUpdated {
				result.Summary.Moved++
			} else {
				result.Summary.Valid++
			}
		case "missing":
			result.Summary.Missing++
		case "ambiguous":
			result.Summary.Ambiguous++
		case "unsupported", "unverified":
			result.Summary.Unsupported++
		case "unchanged":
			result.Summary.Unchanged++
		default:
			result.Summary.Changed++
		}
		result.Summary.Checked++
	}

	// Determine primary verifier for the run record
	verifierID := "mixed"
	if len(evidence) > 0 && evidence[0].AssertionKind != "" {
		v := reg.Get(evidence[0].AssertionKind)
		if v != nil {
			verifierID = v.Kind()
		}
	}
	result.VerifierID = verifierID
	result.VerifierVersion = "v1"

	finishedAt := time.Now().UTC().Format(time.RFC3339)
	g.recordVerificationRun(revisionID, domainKey, filePath, verifierID, "v1", "succeeded", result.Summary, startedAt)
	_ = finishedAt

	// Satisfy obligation
	g.SatisfyFileObligation(revisionID, filePath)
	result.ObligationSatisfied = true

	// Recalculate trust for affected edges
	g.recalcAffectedEdges(evidence)

	return result, nil
}

func (g *Graph) verifyOneEvidence(ev store.EvidenceRow, fileContent []byte, reg *verify.Registry, revisionID int64, unchanged, earlier bool) EvidenceVerifyItem {
	item := EvidenceVerifyItem{
		EvidenceID:    ev.EvidenceID,
		Target:        formatEvidenceTarget(ev),
		AssertionKind: ev.AssertionKind,
	}
	// An undecided re-check of a row whose file has the bytes it was recorded
	// from: the row goes back as it was (see verifyFileEvidence).
	keepUnchanged := func(reason string) EvidenceVerifyItem {
		item.Status = "unchanged"
		item.Reason = reason
		item.ActionTaken = "kept_unchanged"
		item.NeedsClaude = false
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "valid", ev.VerificationStatus, ev.VerificationReason, 0, 0, revisionID)
		return item
	}
	// An undecided re-check of a row this run did not withdraw (it came in
	// stale or rejected): the row stays as it was found (see verifyFileEvidence).
	// A non-rejected stale row still needs a semantic reading when its owner is
	// live or when verification reported the file missing (restored-file rescan).
	leaveAsFound := func(reason string) EvidenceVerifyItem {
		item.Status = "unchanged"
		item.Reason = reason + "; the row was " + ev.EvidenceStatus + " before this re-check and stays so"
		item.ActionTaken = "kept_as_found"
		item.NeedsClaude = ev.EvidenceStatus == "stale" &&
			ev.VerificationStatus != "rejected" &&
			(ev.VerificationStatus == "missing" || g.evidenceOwnerAwaitsRescan(ev))
		return item
	}
	undecided := func(reason string) (EvidenceVerifyItem, bool) {
		switch {
		case unchanged:
			return keepUnchanged(reason + "; the file is unchanged since the row was recorded"), true
		case earlier || store.VerificationRefutes(ev.VerificationStatus):
			return leaveAsFound(reason), true
		}
		return item, false
	}

	// If no assertion, can't verify mechanically
	if ev.AssertionKind == "" || ev.Assertion == "" || ev.Assertion == "{}" {
		if it, ok := undecided("no assertion"); ok {
			return it
		}
		item.Status = "unsupported"
		item.Reason = "no assertion — needs Claude"
		item.ActionTaken = "kept_stale"
		item.NeedsClaude = true
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "stale", "unsupported", "no assertion", 0, 0, revisionID)
		return item
	}

	// Run verifier
	vResult, err := reg.Verify(ev.AssertionKind, fileContent, json.RawMessage(ev.Assertion), locatorFromEvidence(ev))
	if err != nil {
		if it, ok := undecided(err.Error()); ok {
			return it
		}
		item.Status = "unsupported"
		item.Reason = err.Error()
		item.ActionTaken = "kept_stale"
		item.NeedsClaude = true
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "stale", "unsupported", err.Error(), 0, 0, revisionID)
		return item
	}

	item.Status = vResult.Status
	item.ChangeType = vResult.ChangeType
	item.Reason = vResult.Reason

	if vResult.SuggestedAction == verify.KeepAsserted || vResult.Status == "unverified" {
		if it, ok := undecided(vResult.Reason); ok {
			return it
		}
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "valid", vResult.Status, vResult.Reason, 0, 0, revisionID)
		item.ActionTaken = "kept_asserted"
		return item
	}
	switch vResult.Status {
	case "valid":
		// Evidence confirmed — return to valid
		lineStart, lineEnd := 0, 0
		if vResult.NewLocator != nil {
			lineStart = vResult.NewLocator.LineStart
			lineEnd = vResult.NewLocator.LineEnd
			if lineStart != ev.LineStart || lineEnd != ev.LineEnd {
				item.LocatorUpdated = true
			}
		}
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "valid", "verified", vResult.Reason, lineStart, lineEnd, revisionID)
		item.ActionTaken = "verified"

	case "missing":
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "stale", "missing", vResult.Reason, 0, 0, revisionID)
		item.ActionTaken = "kept_stale"

	default: // ambiguous, unsupported, or another undecided result
		if it, ok := undecided(vResult.Reason); ok {
			return it
		}
		_ = g.store.UpdateEvidenceVerification(ev.EvidenceID, "stale", vResult.Status, vResult.Reason, 0, 0, revisionID)
		item.ActionTaken = "kept_stale"
		item.NeedsClaude = true
	}

	return item
}

func (g *Graph) evidenceOwnerAwaitsRescan(ev store.EvidenceRow) bool {
	if ev.TargetKind == "edge" && ev.EdgeID > 0 {
		active, err := g.store.EdgeActiveByID(ev.EdgeID)
		return err != nil || active
	}
	if ev.TargetKind == "node" && ev.NodeID > 0 {
		n, err := g.store.GetNodeByID(ev.NodeID)
		return err != nil || n.Status != "deleted"
	}
	return true
}

func locatorFromEvidence(ev store.EvidenceRow) *verify.Locator {
	if ev.LineStart == 0 && ev.LineEnd == 0 {
		return nil
	}
	return &verify.Locator{
		LineStart: ev.LineStart,
		LineEnd:   ev.LineEnd,
	}
}

func formatEvidenceTarget(ev store.EvidenceRow) string {
	if ev.TargetKind == "edge" {
		return fmt.Sprintf("edge:%d", ev.EdgeID)
	}
	return fmt.Sprintf("node:%d", ev.NodeID)
}

func (g *Graph) recordVerificationRun(revisionID int64, domainKey, filePath, verifierID, version, status string, summary VerifySummary, startedAt string) {
	finishedAt := time.Now().UTC().Format(time.RFC3339)
	_, _ = g.store.CreateVerificationRun(store.VerificationRunRow{
		RevisionID:      revisionID,
		DomainKey:       domainKey,
		FilePath:        filePath,
		VerifierID:      verifierID,
		VerifierVersion: version,
		Status:          status,
		EvidenceChecked: summary.Checked,
		ValidCount:      summary.Valid + summary.Moved,
		MovedCount:      summary.Moved,
		MissingCount:    summary.Missing,
		ChangedCount:    summary.Changed,
		AmbiguousCount:  summary.Ambiguous,
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
	})
}

// SatisfyFileObligation marks a verify_file obligation as satisfied.
func (g *Graph) SatisfyFileObligation(revisionID int64, filePath string) error {
	return g.store.SatisfyObligation(revisionID, "verify_file", filePath)
}

// LiveCheckItem is the result of a read-only evidence verification against the current file.
type LiveCheckItem struct {
	EvidenceID    int64  `json:"evidence_id"`
	FilePath      string `json:"file_path"`
	AssertionKind string `json:"assertion_kind"`
	Status        string `json:"status"` // valid, missing, moved, ambiguous, unsupported, unverified
	ChangeType    string `json:"change_type,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// LiveCheckEvidence performs read-only mechanical verification of evidence assertions
// against the current file contents on disk. Does NOT modify the database.
// Groups evidence by file_path, reads each file once, and verifies each assertion.
// Evidence without assertions or without file_path is skipped.
func (g *Graph) LiveCheckEvidence(evidence []store.EvidenceRow) []LiveCheckItem {
	if len(evidence) == 0 {
		return nil
	}

	// Group evidence by file path.
	byFile := make(map[string][]store.EvidenceRow)
	for _, ev := range evidence {
		if ev.FilePath == "" || ev.AssertionKind == "" || ev.Assertion == "" || ev.Assertion == "{}" {
			continue
		}
		byFile[ev.FilePath] = append(byFile[ev.FilePath], ev)
	}
	if len(byFile) == 0 {
		return nil
	}

	reg := verify.DefaultRegistry()
	var items []LiveCheckItem

	root := ProjectRoot()
	for filePath, evs := range byFile {
		content, err := os.ReadFile(signalPath(root, filePath))
		if err != nil {
			// File gone — all evidence is missing.
			for _, ev := range evs {
				items = append(items, LiveCheckItem{
					EvidenceID:    ev.EvidenceID,
					FilePath:      ev.FilePath,
					AssertionKind: ev.AssertionKind,
					Status:        "missing",
					Reason:        "file not found",
				})
			}
			continue
		}

		for _, ev := range evs {
			vResult, verr := reg.Verify(ev.AssertionKind, content, json.RawMessage(ev.Assertion), locatorFromEvidence(ev))
			if verr != nil {
				continue // verifier error — skip
			}
			// Only report non-valid results (something changed).
			if vResult.Status != "valid" {
				items = append(items, LiveCheckItem{
					EvidenceID:    ev.EvidenceID,
					FilePath:      ev.FilePath,
					AssertionKind: ev.AssertionKind,
					Status:        vResult.Status,
					ChangeType:    vResult.ChangeType,
					Reason:        vResult.Reason,
				})
			}
		}
	}

	return items
}

func (g *Graph) recalcAffectedEdges(evidence []store.EvidenceRow) {
	seen, seenNode := map[int64]bool{}, map[int64]bool{}
	for _, ev := range evidence {
		if ev.TargetKind == "edge" && ev.EdgeID > 0 && !seen[ev.EdgeID] {
			seen[ev.EdgeID] = true
			g.RecalculateEdgeTrust(ev.EdgeID)
		}
		// A node's status follows its rows too: one whose rows the
		// re-check put back is not left as the stale mark made it.
		if ev.TargetKind == "node" && ev.NodeID > 0 && !seenNode[ev.NodeID] {
			seenNode[ev.NodeID] = true
			g.RecalculateNodeTrust(ev.NodeID)
		}
	}
}
