package viewmodel

import (
	"slices"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
)

// EdgeProof is how an edge is known, decided from its evidence rows, never
// from a trust number.
type EdgeProof string

const (
	ProofStructural EdgeProof = "structural"  // a valid positive row from a structural/manual/runtime asserter, or a row verified by a kind other than text_contains
	ProofTokenMatch EdgeProof = "token_match" // best row is a verified text_contains
	ProofAsserted   EdgeProof = "asserted"    // only unverified model rows
	ProofRejected   EdgeProof = "rejected"    // only rejected or missing rows
	ProofDerived    EdgeProof = "derived"     // no rows of its own (derived/synthetic)
)

// ProofOf decides how an edge is known from its evidence rows. Signal rows
// (store.SignalExtractorIDs) describe a node and are not counted.
func ProofOf(evidence []store.EvidenceRow) EdgeProof {
	var structural, token, asserted, refuted bool
	for _, e := range evidence {
		if store.IsSignalExtractor(e.ExtractorID) || e.EvidencePolarity != "positive" || e.SourceKind == graph.CertifiedSourceKind {
			continue // a certification is a label, not proof
		}
		fresh := e.EvidenceStatus == "valid" || e.EvidenceStatus == "revalidated"
		if !fresh && e.EvidenceStatus != "stale" {
			continue // superseded or invalidated rows say nothing
		}
		if store.VerificationRefutes(e.VerificationStatus) {
			refuted = true
			continue
		}
		class := graph.ProofClass(e) // an allowlist of the scanner's own extractors
		verified := e.VerificationStatus == "verified"
		switch {
		case !fresh:
			// Awaiting re-verification: a stale row proves nothing until it is
			// seen again, so whoever wrote it, the edge is unconfirmed.
			if class != "derived" {
				asserted = true
			}
		case class == "structural", verified && e.AssertionKind != "text_contains":
			structural = true
		case verified && e.AssertionKind == "text_contains":
			token = true
		case class == "derived":
			// a system-derived row proves nothing of its own
		default:
			asserted = true
		}
	}
	switch {
	case structural:
		return ProofStructural
	case token:
		return ProofTokenMatch
	case refuted:
		return ProofRejected // refuted rows beat any derived or unverified row beside them
	case asserted:
		return ProofAsserted
	}
	return ProofDerived
}

// FactQuality counts the graph edges a view's question covers, before
// folding, hiding and budget. Confirmed = structural. Unconfirmed =
// token_match + asserted + rejected. Derived edges are counted separately
// and are in neither.
type FactQuality struct {
	Edges      int `json:"edges"`
	Structural int `json:"structural"`
	TokenMatch int `json:"token_match"`
	Asserted   int `json:"asserted"`
	Rejected   int `json:"rejected"`
	Derived    int `json:"derived"`
}

// Add counts one edge by its proof.
func (q *FactQuality) Add(p EdgeProof) {
	q.Edges++
	switch p {
	case ProofStructural:
		q.Structural++
	case ProofTokenMatch:
		q.TokenMatch++
	case ProofAsserted:
		q.Asserted++
	case ProofRejected:
		q.Rejected++
	default:
		q.Derived++
	}
}

// Unconfirmed is TokenMatch + Asserted + Rejected.
func (q FactQuality) Unconfirmed() int { return q.TokenMatch + q.Asserted + q.Rejected }

// UnconfirmedShare is Unconfirmed over (Structural + Unconfirmed); 0 when
// there is nothing to judge.
func (q FactQuality) UnconfirmedShare() float64 {
	den := q.Structural + q.Unconfirmed()
	if den == 0 {
		return 0
	}
	return float64(q.Unconfirmed()) / float64(den)
}

// qualityEdgeKinds are the relationships a container view asks about: who
// calls which service or endpoint, who publishes or consumes which topic.
// Hierarchy, ownership and flow edges are structure, not claims about how the
// system talks.
var qualityEdgeKinds = [...]string{"CALLS_SERVICE", "CALLS_ENDPOINT", "PUBLISHES_TOPIC", "CONSUMES_TOPIC"}

// graphDerivations are the derivation kinds of an edge the graph itself
// derived (registry derivation_kinds). An edge of any other kind with no
// evidence row has nothing behind it.
var graphDerivations = map[string]bool{"inferred": true, "derived": true}

// edgeProofOf is ProofOf for a graph edge. An edge of a covered type with no
// row of its own is derived only when its derivation kind says the graph
// derived it; an imported edge with no evidence is an unproven assertion.
func edgeProofOf(e *store.EdgeRow, evidence []store.EvidenceRow) EdgeProof {
	p := ProofOf(evidence)
	if p != ProofDerived || !slices.Contains(qualityEdgeKinds[:], e.EdgeType) || graphDerivations[e.DerivationKind] {
		return p
	}
	// ProofOf saw nothing it could count. What is left: no rows of its own (an
	// imported edge with no evidence), or rows ProofOf skipped (invalidated).
	// Rows of a derived family (resolve-only edges) keep the edge derived.
	hasOwn, refuted := false, false
	for _, r := range evidence {
		if store.IsSignalExtractor(r.ExtractorID) || r.EvidencePolarity != "positive" || r.EvidenceStatus == "superseded" || r.SourceKind == graph.CertifiedSourceKind {
			continue
		}
		if graph.ProofClass(r) == "derived" {
			return p
		}
		hasOwn = true
		if store.VerificationRefutes(r.VerificationStatus) {
			refuted = true
		}
	}
	if hasOwn && refuted {
		return ProofRejected
	}
	return ProofAsserted
}

// RepositoryFactQuality counts the proof of every active call and topic edge.
func RepositoryFactQuality(st *store.Store) (FactQuality, error) {
	var q FactQuality
	var edges []store.EdgeRow
	active := true
	for _, kind := range qualityEdgeKinds {
		rows, err := st.ListEdges(store.EdgeFilter{EdgeType: kind, Active: &active})
		if err != nil {
			return q, err
		}
		edges = append(edges, rows...)
	}
	ids := make([]int64, 0, len(edges))
	for _, edge := range edges {
		ids = append(ids, edge.EdgeID)
	}
	evidence, err := st.ListEvidenceByEdgeIDs(ids)
	if err != nil {
		return q, err
	}
	for i := range edges {
		q.Add(edgeProofOf(&edges[i], evidence[edges[i].EdgeID]))
	}
	return q, nil
}

// measureFactQuality counts the relationship edges (kinds above) the view's
// question may draw: every covered edge with at least one end in scope (the
// other end may be outside the filter, in another domain, or a topic), looking
// at the graph edges themselves: folding, hiding and the card budget cannot
// change the count.
func measureFactQuality(st *store.Store, edges []store.EdgeRow, nodeByID map[int64]*store.NodeRow, inView map[int64]bool, pass func(*store.EdgeRow) bool) (FactQuality, error) {
	var q FactQuality
	var picked []int64
	byID := map[int64]*store.EdgeRow{}

	for i := range edges {
		e := &edges[i]
		if !slices.Contains(qualityEdgeKinds[:], e.EdgeType) || !pass(e) {
			continue
		}
		from, to := nodeByID[e.FromNodeID], nodeByID[e.ToNodeID]
		if from == nil || to == nil || (!inView[from.NodeID] && !inView[to.NodeID]) {
			continue
		}
		picked = append(picked, e.EdgeID)
		byID[e.EdgeID] = e
	}
	ev, err := st.ListEvidenceByEdgeIDs(picked)
	if err != nil {
		return q, err
	}
	for _, id := range picked {
		q.Add(edgeProofOf(byID[id], ev[id]))
	}
	return q, nil
}
