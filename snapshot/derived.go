package snapshot

import "github.com/alexdx2/chronicle-core/store"

// derivedFlowExtractor identifies the deterministic pass that rebuilds
// flow evidence from the graph on load.
const derivedFlowExtractor = "chronicle:derive_flows"

// derivedEdgeTypes is the closed set of edge types that only ever exist as
// an analytical by-product of a checkout pass (git co-change, near-
// duplicate detection) and never as an extracted architectural fact — the
// same two types the registry's traversal policy already excludes from
// impact/path blast radius (structural_edge_types). Unlike derived
// evidence, which can leave its owning node or edge behind with less
// provenance, a derived-type edge is dropped whole: the edge itself, not
// just something attached to it, is the recomputable part.
var derivedEdgeTypes = map[string]bool{
	"CHANGES_WITH": true,
	"SIMILAR_TO":   true,
}

// IsDerivedEvidence reports whether one evidence row came from a signal pass
// or the flow derivation pass. Older signal rows can use the signal's name as
// their source kind. Current writers identify the signal by extractor ID.
func IsDerivedEvidence(sourceKind, extractorID string) bool {
	return store.IsSignalExtractor(sourceKind) || store.IsSignalExtractor(extractorID) || extractorID == derivedFlowExtractor
}

// IsDerivedEdgeType reports whether edgeType is one of the analytical edge
// types recomputed from a checkout, never extracted — the whole edge is
// left out of the snapshot, not just its evidence.
func IsDerivedEdgeType(edgeType string) bool {
	return derivedEdgeTypes[edgeType]
}
