package viewmodel

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

func (f *prFixture) rowOn(edgeKey, extractor, sourceKind, verification, kind, status string) {
	f.t.Helper()
	eid := f.edgeID(edgeKey)
	if status == "" {
		status = "valid"
	}
	if _, err := f.st.AddEvidence(store.EvidenceRow{TargetKind: "edge", EdgeID: eid, SourceKind: sourceKind, FilePath: "x.ts", LineStart: 1,
		ExtractorID: extractor, ExtractorVersion: "1", Confidence: 0.65, EvidenceStatus: status, EvidencePolarity: "positive",
		VerificationStatus: verification, AssertionKind: kind, Metadata: "{}"}); err != nil {
		f.t.Fatal(err)
	}
}

// F1: an arrow drawn from an edge with one end outside the filtered scope
// still counts.
func TestGate_CountsEdgesWithOneEndInScope(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("service:service:d:b", "service", "service", "b", "b/package.json")
	f.node("code:controller:d:a/src/c", "code", "controller", "c", "a/src/c.ts")
	f.node("contract:endpoint:d:b/get", "contract", "endpoint", "GET /x", "b/src/x.ts")
	f.edge("service:service:d:b", "contract:endpoint:d:b/get", "EXPOSES_ENDPOINT")
	f.edge("code:controller:d:a/src/c", "contract:endpoint:d:b/get", "CALLS_ENDPOINT")
	f.rowOn("code:controller:d:a/src/c->contract:endpoint:d:b/get:CALLS_ENDPOINT", "chronicle-scan", "file", "unverified", "", "")
	v, err := BuildPreset(f.st, "services", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Quality.Edges != 1 || v.Quality.Asserted != 1 || v.Quality.UnconfirmedShare() != 1 {
		t.Fatalf("services: quality %+v, edges drawn %d", v.Quality, len(v.Edges))
	}
}

func TestGate_CountsTopicEdgeWithTopicOutOfScope(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:provider:d:a/src/p", "code", "provider", "p", "a/src/p.ts")
	f.node("contract:topic:d:t", "contract", "topic", "t", "")
	f.edge("code:provider:d:a/src/p", "contract:topic:d:t", "PUBLISHES_TOPIC")
	f.rowOn("code:provider:d:a/src/p->contract:topic:d:t:PUBLISHES_TOPIC", "chronicle-scan", "file", "unverified", "", "")
	v, err := BuildPreset(f.st, "services", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Quality.Edges != 1 || v.Quality.Asserted != 1 {
		t.Fatalf("services topic: quality %+v", v.Quality)
	}
}

func TestGate_CountsCrossDomainCall(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:provider:d:a/src/p", "code", "provider", "p", "a/src/p.ts")
	id, err := f.st.UpsertNode(store.NodeRow{NodeKey: "service:service:o:other", Layer: "service", NodeType: "service", DomainKey: "o", Name: "other",
		Status: "active", Confidence: 0.9, Freshness: 1, TrustScore: 0.9, Metadata: "{}", LastSeenRevisionID: f.rev})
	if err != nil {
		t.Fatal(err)
	}
	f.ids["service:service:o:other"] = id
	f.edge("code:provider:d:a/src/p", "service:service:o:other", "CALLS_SERVICE")
	f.rowOn("code:provider:d:a/src/p->service:service:o:other:CALLS_SERVICE", "chronicle-scan", "file", "unverified", "", "")
	for _, preset := range []string{"c1", "c2", "services"} {
		v, err := BuildPreset(f.st, preset, "d", "")
		if err != nil {
			t.Fatal(err)
		}
		if v.Quality.Edges != 1 || v.Quality.Asserted != 1 {
			t.Fatalf("%s: quality %+v", preset, v.Quality)
		}
	}
}

// F3: an unverified agent or scan row is an assertion, whatever its source kind.
func TestProofOf_AgentAndScanRowsAreNeverStructural(t *testing.T) {
	mcp := row("mcp:edge_upsert", "unverified", "")
	mcp.SourceKind = "manual"
	if got := ProofOf([]store.EvidenceRow{mcp}); got != ProofAsserted {
		t.Fatalf("mcp:edge_upsert: got %s want asserted", got)
	}
	prisma := row("chronicle-scan", "unverified", "")
	prisma.SourceKind = "prisma"
	if got := ProofOf([]store.EvidenceRow{prisma}); got != ProofAsserted {
		t.Fatalf("chronicle-scan prisma: got %s want asserted", got)
	}
	// verified by a stronger kind still counts
	mcp.VerificationStatus, mcp.AssertionKind = "verified", "file_exists"
	if got := ProofOf([]store.EvidenceRow{mcp}); got != ProofStructural {
		t.Fatalf("verified mcp row: got %s want structural", got)
	}
	// deterministic extractors stay structural
	for _, ex := range []string{"chronicle-ast", "chronicle-structural", "chronicle:manifest"} {
		if got := ProofOf([]store.EvidenceRow{row(ex, "unverified", "")}); got != ProofStructural {
			t.Fatalf("%s: got %s want structural", ex, got)
		}
	}
}

// F4: no rows is derived only for a graph derivation; stale deterministic
// rows are not proof.
func TestProof_EvidenceLessAndStaleOnly(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("service:service:d:b", "service", "service", "b", "b/package.json")
	f.node("service:service:d:c", "service", "service", "c", "c/package.json")
	f.node("service:service:d:e", "service", "service", "e", "e/package.json")
	f.edge("service:service:d:a", "service:service:d:b", "CALLS_SERVICE") // hard, no rows
	if _, err := f.st.UpsertEdge(store.EdgeRow{EdgeKey: "k-inferred", FromNodeID: f.ids["service:service:d:a"], ToNodeID: f.ids["service:service:d:c"],
		EdgeType: "CALLS_SERVICE", DerivationKind: "inferred", Active: true, Confidence: 0.3, Freshness: 1, TrustScore: 0.3, Metadata: "{}", LastSeenRevisionID: f.rev}); err != nil {
		t.Fatal(err)
	}
	f.edge("service:service:d:a", "service:service:d:e", "CALLS_SERVICE")
	f.rowOn("service:service:d:a->service:service:d:e:CALLS_SERVICE", "chronicle-ast", "file", "unverified", "", "stale")
	v, err := BuildPreset(f.st, "c2", "d", "")
	if err != nil {
		t.Fatal(err)
	}
	want := FactQuality{Edges: 3, Asserted: 2, Derived: 1}
	if v.Quality != want {
		t.Fatalf("quality %+v want %+v", v.Quality, want)
	}
}

// F6
func TestTransportFilter_KeepsUnstatedTopicsWithNote(t *testing.T) {
	f := newPRFixture(t)
	f.node("service:service:d:a", "service", "service", "a", "a/package.json")
	f.node("code:provider:d:a/src/p", "code", "provider", "p", "a/src/p.ts")
	f.node("contract:topic:d:t", "contract", "topic", "t", "")
	f.edge("code:provider:d:a/src/p", "contract:topic:d:t", "PUBLISHES_TOPIC")
	for _, tr := range []string{"kafka", "broker"} {
		spec := PresetSpec("c2", "d", "")
		spec.Filter = &FilterSpec{Transports: []string{tr}}
		v, err := BuildView(f.st, spec)
		if err != nil {
			t.Fatal(err)
		}
		if v.Quality.Edges != 1 {
			t.Fatalf("%s: topic edge dropped, quality %+v", tr, v.Quality)
		}
		found := false
		for _, n := range v.Notes {
			if strings.Contains(n, "1 topics with no stated transport kept") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: no note, notes %q", tr, v.Notes)
		}
	}
}

func TestEdgeTransport_PubSubWithoutTopicNodeIsEmpty(t *testing.T) {
	a := &store.NodeRow{NodeID: 1, NodeType: "service"}
	b := &store.NodeRow{NodeID: 2, NodeType: "service"}
	e := &store.EdgeRow{EdgeType: "PUBLISHES_TOPIC", FromNodeID: 1, ToNodeID: 2}
	if got := edgeTransport(e, map[int64]*store.NodeRow{1: a, 2: b}); got != "" {
		t.Fatalf("got %q want empty", got)
	}
}
