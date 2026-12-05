package viewmodel

import (
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A certification is a label: it is not a structural proof, and it must not
// turn a derived edge into an asserted one either.
func TestProofOf_CertifiedRowIsIgnored(t *testing.T) {
	cert := store.EvidenceRow{SourceKind: "certified", ExtractorID: "mcp:certify", EvidencePolarity: "positive", EvidenceStatus: "valid", Confidence: 0.95}
	if got := ProofOf([]store.EvidenceRow{cert}); got != ProofDerived {
		t.Fatalf("certified-only edge: proof = %q, want derived (no proof of its own)", got)
	}
	model := store.EvidenceRow{SourceKind: "file", ExtractorID: "chronicle-scan", EvidencePolarity: "positive", EvidenceStatus: "valid", Confidence: 0.6}
	if got := ProofOf([]store.EvidenceRow{model, cert}); got != ProofAsserted {
		t.Fatalf("model + certified: proof = %q, want asserted", got)
	}
}
