package graph

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// CertificationResult summarizes one CertifyTarget operation.
type CertificationResult struct {
	TargetKind          string  `json:"target_kind"`
	TargetKey           string  `json:"target_key"`
	Decision            string  `json:"decision"`
	CertificationStatus string  `json:"certification_status"`
	TrustScore          float64 `json:"trust_score"`
	EvidenceID          int64   `json:"evidence_id"`
}

// CertifyTarget records explicit human certification ("certified") or rejection
// ("rejected") via evidence rows — never modifying trust_score columns directly.
// The row is a label: it is not proof, does not move the trust score or the
// fact-quality gate, and a rejection does not deactivate the target (see
// ExistenceEvidence). A positive decision needs a live observation on the
// target ("nothing to certify" otherwise); a rejection of an unobserved target
// is allowed. One decision stands per target: the new decision supersedes the
// previous one whatever its polarity or reviewer.
func (g *Graph) CertifyTarget(targetKind, targetKey, decision, reviewer, reason string, revisionID int64) (*CertificationResult, error) {
	kind := strings.ToLower(strings.TrimSpace(targetKind))
	dec := strings.ToLower(strings.TrimSpace(decision))
	rev := strings.TrimSpace(reviewer)
	if rev == "" {
		rev = "human"
	}
	if kind != "node" && kind != "edge" {
		return nil, fmt.Errorf("CertifyTarget: target_kind must be node or edge, got %q", targetKind)
	}
	if dec != "certified" && dec != "rejected" {
		return nil, fmt.Errorf("CertifyTarget: decision must be certified or rejected, got %q", decision)
	}

	polarity := "positive"
	if dec == "rejected" {
		polarity = "negative"
	}
	// reviewer and reason live in the assertion only: a re-decision by the same
	// polarity refreshes the row in place (store.AddEvidence dedup) and updates
	// the assertion, never the metadata.
	metaBytes, _ := json.Marshal(map[string]any{
		"decision":          dec,
		"no_locator_reason": "human_certification",
	})
	assertionBytes, _ := json.Marshal(map[string]any{
		"decision":   dec,
		"reviewer":   rev,
		"reason":     reason,
		"decided_at": time.Now().UTC().Format(time.RFC3339),
	})
	input := validate.EvidenceInput{
		TargetKind:       kind,
		SourceKind:       CertifiedSourceKind,
		ExtractorID:      "mcp:certify",
		ExtractorVersion: "1.0",
		Locator:          "certify",
		Confidence:       0.95,
		Polarity:         polarity,
		RevisionID:       revisionID,
		AssertionKind:    "decision",
		Assertion:        string(assertionBytes),
		Metadata:         string(metaBytes),
	}

	switch kind {
	case "node":
		n, err := g.store.GetNodeByKey(targetKey)
		if err != nil {
			return nil, fmt.Errorf("CertifyTarget node %s: %w", targetKey, err)
		}
		if dec == "certified" {
			cur, _ := g.store.ListEvidenceByNode(n.NodeID)
			if !HasLiveObservation(cur) {
				return nil, fmt.Errorf("CertifyTarget node %s: nothing to certify: no live observation evidence (a certification is a label on an observed fact)", targetKey)
			}
		}
		evID, err := g.addNodeEvidence(targetKey, input)
		if err != nil {
			return nil, fmt.Errorf("CertifyTarget node %s: %w", targetKey, err)
		}
		if err := g.store.SupersedeOtherDecisions("node", n.NodeID, n.NodeKey, evID); err != nil {
			return nil, fmt.Errorf("CertifyTarget node %s: %w", targetKey, err)
		}
		evs, _ := g.store.ListEvidenceByNode(n.NodeID)
		return &CertificationResult{
			TargetKind:          kind,
			TargetKey:           targetKey,
			Decision:            dec,
			CertificationStatus: ComputeCertificationStatus(evs),
			TrustScore:          n.TrustScore,
			EvidenceID:          evID,
		}, nil
	case "edge":
		e, err := g.store.GetEdgeByKey(targetKey)
		if err != nil {
			return nil, fmt.Errorf("CertifyTarget edge %s: %w", targetKey, err)
		}
		if dec == "certified" {
			cur, _ := g.store.ListEvidenceByEdge(e.EdgeID)
			if !HasLiveObservation(cur) {
				return nil, fmt.Errorf("CertifyTarget edge %s: nothing to certify: no live observation evidence (a certification is a label on an observed fact)", targetKey)
			}
		}
		evID, err := g.addEdgeEvidence(targetKey, input)
		if err != nil {
			return nil, fmt.Errorf("CertifyTarget edge %s: %w", targetKey, err)
		}
		if err := g.store.SupersedeOtherDecisions("edge", e.EdgeID, e.EdgeKey, evID); err != nil {
			return nil, fmt.Errorf("CertifyTarget edge %s: %w", targetKey, err)
		}
		e, err = g.store.GetEdgeByKey(targetKey)
		if err != nil {
			return nil, err
		}
		evs, _ := g.store.ListEvidenceByEdge(e.EdgeID)
		return &CertificationResult{
			TargetKind:          kind,
			TargetKey:           targetKey,
			Decision:            dec,
			CertificationStatus: ComputeCertificationStatus(evs),
			TrustScore:          e.TrustScore,
			EvidenceID:          evID,
		}, nil
	}
	return nil, fmt.Errorf("CertifyTarget: unreachable")
}

// HasLiveObservation reports whether any row is a live positive observation
// (a certification or declaration is a ruling, not an observation).
func HasLiveObservation(evs []store.EvidenceRow) bool {
	for _, e := range evs {
		if isPositiveLive(e) {
			return true
		}
	}
	return false
}

// IsManifestInfraNode reports whether a node was declared by a manifest as
// infrastructure (layer infra, stamped with the raw declared type). Such a node
// is a declaration: it can legitimately have no observation evidence.
func IsManifestInfraNode(n *store.NodeRow) bool {
	return n != nil && n.Layer == "infra" && manifestInfraType(n.Metadata) != ""
}
