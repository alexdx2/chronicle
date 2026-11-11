package viewmodel

import (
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
		if store.IsSignalExtractor(e.ExtractorID) || e.EvidencePolarity != "positive" {
			continue
		}
		fresh := e.EvidenceStatus == "valid" || e.EvidenceStatus == "revalidated"
		if !fresh && e.EvidenceStatus != "stale" {
			continue // superseded or invalidated rows say nothing
		}
		if store.VerificationRefutes(e.VerificationStatus) {
			refuted = true
			continue
		}
		class := graph.AsserterClass(e)
		verified := e.VerificationStatus == "verified"
		switch {
		case !fresh:
			// Awaiting re-verification: a model's claim still unconfirmed.
			if class == "model" {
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
var qualityEdgeKinds = map[string]bool{
	"CALLS_SERVICE": true, "CALLS_ENDPOINT": true, "PUBLISHES_TOPIC": true, "CONSUMES_TOPIC": true,
}

// measureFactQuality counts the relationship edges (kinds above) between in-scope nodes, looking at the graph edges themselves: folding, hiding and
// the card budget cannot change the count.
func measureFactQuality(st *store.Store, edges []store.EdgeRow, nodeByID map[int64]*store.NodeRow, inView map[int64]bool, pass func(*store.EdgeRow) bool) (FactQuality, error) {
	var q FactQuality
	var picked []int64

	for i := range edges {
		e := &edges[i]
		if !qualityEdgeKinds[e.EdgeType] || !pass(e) {
			continue
		}
		from, to := nodeByID[e.FromNodeID], nodeByID[e.ToNodeID]
		if from == nil || to == nil || !inView[from.NodeID] || !inView[to.NodeID] {
			continue
		}
		picked = append(picked, e.EdgeID)
	}
	ev, err := st.ListEvidenceByEdgeIDs(picked)
	if err != nil {
		return q, err
	}
	for _, id := range picked {
		q.Add(ProofOf(ev[id]))
	}
	return q, nil
}
