package graph

import (
	"errors"
	"fmt"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
)

// DerivationConfidence maps derivation_kind to a base confidence value.
// This is now the starting point, not the final confidence —
// evidence accumulation and caps determine the actual score.
var DerivationConfidence = map[string]float64{
	"hard":     0.50,
	"linked":   0.40,
	"inferred": 0.30,
	"unknown":  0.15,
}

// CertifiedSourceKind is the source_kind of a human certification or rejection.
// Only CertifyTarget writes it; AddNodeEvidence and AddEdgeEvidence refuse it.
const CertifiedSourceKind = store.CertifiedSourceKind

var errCertifiedSourceKind = errors.New(`source_kind "certified" is written only by chronicle_certify`)

// Asserter tier caps. The asserter (who produced the evidence) determines
// the maximum confidence a row can unlock — not the source_kind alone.
const (
	tierManual     = 0.95 // explicit human assertion
	tierRuntime    = 0.92 // observed at runtime / from live data
	tierStructural = 0.85 // deterministic structural extraction (AST, schemas, manifests)
	tierTokenMatch = 0.70 // verified only by a text_contains token match: the token occurs, nothing structural
	tierLLM        = 0.65 // LLM-asserted, unverified
	tierDerived    = 0.60 // system-derived (resolution, flow derivation, synthetic)
	tierDefault    = 0.65 // unknown asserter — treated like LLM
)

// Asserter classification tables.
var (
	// Manual/operator evidence: explicit human assertions.
	manualSourceKinds = map[string]bool{
		"user_feedback": true, "manual": true,
	}
	// Runtime/data evidence: DB queries, HTTP calls, message bus
	runtimeSourceKinds = map[string]bool{
		"runtime": true, "prisma": true,
	}
	// Deterministic extractors: the scan's AST pass, the post-commit structural
	// phase (extract/structural.ExtractorID), the manifest loader.
	structuralExtractors = map[string]bool{
		"chronicle-ast": true, "chronicle-structural": true, "chronicle:manifest": true,
		DepsExtractorID: true,
	}
	// Source kinds that are structural by nature regardless of extractor:
	// declarative schemas and infra definitions.
	structuralSourceKinds = map[string]bool{
		"openapi": true, "graphql": true, "asyncapi": true,
		"avro": true, "proto": true, "schema_registry": true,
		"terraform": true, "k8s": true, "git": true, "ci": true,
	}
	// LLM extractors: agent-driven scan passes
	llmExtractors = map[string]bool{
		"chronicle-scan": true, "chronicle-auto": true,
	}
	// System-derived extractors: resolution and derivation pipelines
	derivedExtractors = map[string]bool{
		"chronicle:derive_flows": true, "chronicle:system": true,
	}
)

// asserterTier classifies a single evidence row by who asserted it and
// returns the confidence cap that row can unlock.
// Note: source_kind "file" alone says nothing about the asserter —
// LLM evidence is also file-anchored. Classification leans on extractor_id.
func asserterTier(e store.EvidenceRow) float64 {
	tier := unpromotedTier(e)
	// Verification promotion: a verified row counts as structural evidence,
	// regardless of who originally asserted it. Never demotes a higher tier.
	// A text_contains verification proves only that a token occurs in the
	// file, so it unlocks tierTokenMatch, not the structural tier.
	if e.VerificationStatus == "verified" {
		if p := verifiedTier(e); tier < p {
			tier = p
		}
	}
	return tier
}

// unpromotedTier is the tier the asserter alone earns, before any
// verification promotion.
func unpromotedTier(e store.EvidenceRow) float64 {
	tier := tierDefault
	switch {
	case manualSourceKinds[e.SourceKind] || strings.HasPrefix(e.ExtractorID, "mcp:"):
		tier = tierManual
	case runtimeSourceKinds[e.SourceKind]:
		tier = tierRuntime
	case structuralExtractors[e.ExtractorID] || structuralSourceKinds[e.SourceKind]:
		tier = tierStructural
	case llmExtractors[e.ExtractorID]:
		tier = tierLLM
	case strings.HasPrefix(e.ExtractorID, "chronicle:resolve:") ||
		derivedExtractors[e.ExtractorID] || e.SourceKind == "synthetic":
		tier = tierDerived
	}
	return tier
}

// ConfidenceCap returns the maximum confidence allowed given the evidence present.
// The cap is the best asserter tier among valid/revalidated positive,
// non-rejected evidence rows. Better asserters unlock higher caps.
func ConfidenceCap(evidence []store.EvidenceRow) float64 {
	best := 0.0
	for _, e := range evidence {
		if e.EvidencePolarity != "positive" {
			continue
		}
		if e.EvidenceStatus != "valid" && e.EvidenceStatus != "revalidated" {
			continue
		}
		if store.VerificationRefutes(e.VerificationStatus) {
			continue
		}
		if t := asserterTier(e); t > best {
			best = t
		}
	}
	if best == 0 {
		// No qualifying evidence — capped low.
		return tierDefault
	}
	return best
}

// ConfidenceFromDerivation returns the base confidence for a derivation kind.
func ConfidenceFromDerivation(kind string) float64 {
	if c, ok := DerivationConfidence[kind]; ok {
		return c
	}
	return 0.15
}

// CombineConfidence combines independent confidence values: 1 - Π(1 - ci).
func CombineConfidence(confidences []float64) float64 {
	if len(confidences) == 0 {
		return 0.0
	}
	product := 1.0
	for _, c := range confidences {
		product *= (1 - c)
	}
	return 1 - product
}

// verifiedTier is the tier a verified row is promoted to: a token match is
// weaker proof than any other mechanical verification, so for a row whose
// asserter earns less than the structural tier it unlocks tierTokenMatch only.
// An asserter that is already structural or better is never demoted by it.
func verifiedTier(e store.EvidenceRow) float64 {
	if e.AssertionKind == "text_contains" && unpromotedTier(e) < tierStructural {
		return tierTokenMatch
	}
	return tierStructural
}

// effectiveRowConfidence returns the confidence a single evidence row
// contributes to positive confidence. A verified row is floored at its
// verified tier: the structural tier, or tierTokenMatch when only a
// text_contains token match confirmed a non-structural asserter's claim.
// A mechanically confirmed assertion is no longer the asserter's uncertainty.
func effectiveRowConfidence(e store.EvidenceRow) float64 {
	if e.VerificationStatus == "verified" {
		if f := verifiedTier(e); e.Confidence < f {
			return f
		}
	}
	return e.Confidence
}

// EffectiveRowConfidence is the exported form of effectiveRowConfidence: the
// confidence a single evidence row is actually worth, floored once the row
// has been mechanically verified: at the structural tier, or at tierTokenMatch
// (0.70) when the only verification is a text_contains token match on a row
// from a non-structural asserter (a model's claim).
//
// It exists because the stored confidence column is the ASSERTER's number and
// verification never rewrites it — a reverified row can still read 0.1 on
// disk while every trust computation treats it as at least its verified tier.
// Anything outside this package that derives a confidence from a raw evidence
// row (Pro's package tier, for one) must go through here, or the same edge
// gets two different confidences depending on who is asked.
func EffectiveRowConfidence(row store.EvidenceRow) float64 {
	return effectiveRowConfidence(row)
}

// PositiveConfidence computes combined confidence from valid/revalidated positive evidence.
// Rows whose verification_status is "rejected" or "missing" do not count as positive evidence.
// Verified rows contribute at least their verified tier: structural, or 0.70 for a
// token-match-only verification of a model's claim (see effectiveRowConfidence).
func PositiveConfidence(evidence []store.EvidenceRow) float64 {
	var confidences []float64
	for _, e := range evidence {
		if e.EvidencePolarity != "positive" {
			continue
		}
		if e.EvidenceStatus != "valid" && e.EvidenceStatus != "revalidated" {
			continue
		}
		if store.VerificationRefutes(e.VerificationStatus) {
			continue
		}
		confidences = append(confidences, effectiveRowConfidence(e))
	}
	return CombineConfidence(confidences)
}

// NegativeConfidence computes combined confidence from valid negative evidence.
func NegativeConfidence(evidence []store.EvidenceRow) float64 {
	var confidences []float64
	for _, e := range evidence {
		if e.EvidencePolarity == "negative" && (e.EvidenceStatus == "valid" || e.EvidenceStatus == "revalidated") {
			confidences = append(confidences, e.Confidence)
		}
	}
	return CombineConfidence(confidences)
}

// BaseConfidence computes positive × (1 - negative).
func BaseConfidence(positive, negative float64) float64 {
	return positive * (1 - negative)
}

// FreshnessScore computes weighted average freshness from evidence,
// weighted by confidence. Caps at 0.6 if any evidence is stale.
func FreshnessScore(evidence []store.EvidenceRow) float64 {
	if len(evidence) == 0 {
		return 1.0
	}

	var weightedSum, totalWeight float64
	hasStale := false

	for _, e := range evidence {
		if e.EvidencePolarity != "positive" {
			continue
		}
		f := evidenceFreshness(e.EvidenceStatus)
		weightedSum += f * e.Confidence
		totalWeight += e.Confidence
		if e.EvidenceStatus == "stale" {
			hasStale = true
		}
	}

	if totalWeight == 0 {
		return 0.0
	}

	freshness := weightedSum / totalWeight

	if hasStale && freshness > 0.6 {
		freshness = 0.6
	}

	return freshness
}

// evidenceFreshness returns the freshness contribution for an evidence status.
func evidenceFreshness(status string) float64 {
	switch status {
	case "valid", "revalidated":
		return 1.0
	case "stale":
		return 0.5
	default: // invalidated, superseded
		return 0.0
	}
}

// TrustScore computes base_confidence × freshness.
func TrustScore(baseConfidence, freshness float64) float64 {
	return baseConfidence * freshness
}

// ComputeEdgeStatus determines edge status from its evidence.
func ComputeEdgeStatus(evidence []store.EvidenceRow) string {
	if len(evidence) == 0 {
		return "unknown"
	}

	hasValidPositive := false
	hasStalePositive := false
	allInvalidated := true
	negConf := NegativeConfidence(evidence)

	for _, e := range evidence {
		if e.EvidencePolarity == "positive" {
			switch e.EvidenceStatus {
			case "valid", "revalidated":
				// A row verification rejected (or could not find) asserts
				// nothing: same predicate as PositiveConfidence. It leaves
				// allInvalidated alone, so rejected-only evidence ends up
				// "removed" rather than "active" at confidence 0.
				if store.VerificationRefutes(e.VerificationStatus) {
					continue
				}
				hasValidPositive = true
				allInvalidated = false
			case "stale":
				hasStalePositive = true
				allInvalidated = false
			case "invalidated", "superseded":
				// counts toward allInvalidated
			}
		}
	}

	if negConf >= 0.8 {
		return "contradicted"
	}
	if hasValidPositive {
		return "active"
	}
	if hasStalePositive {
		return "stale"
	}
	if allInvalidated {
		return "removed"
	}
	return "unknown"
}

// ExistenceEvidence drops the rows that are not evidence that the thing
// exists. Today that is exactly source_kind "declared": a human ruling
// recorded beside a node (a verdict on a control, an owner for a field) says
// what SHOULD be true of it, never that it is there — nobody observed
// anything. Letting a declaration into the trust formula means writing an
// opinion about a scanned Prisma field moves that field's trust score, which
// is how a product decision quietly rewrites a code fact.
//
// Declarations are still stored, still queryable, still shown: they are just
// not counted as observations.
//
// A certification (source_kind "certified", written only by CertifyTarget) is
// the same kind of row: a label a human put on a fact. It is never proof that
// the fact is there, so it neither raises the trust score, nor lifts the
// confidence cap, nor — as a rejection — contradicts and deactivates the fact.
func ExistenceEvidence(evidence []store.EvidenceRow) []store.EvidenceRow {
	out := evidence[:0:0]
	for _, e := range evidence {
		if e.SourceKind == "declared" || !store.IsObservationRow(e) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// ComputeTrust calculates all trust metrics from evidence for an edge or node.
// Confidence is capped based on the quality tier of available evidence.
// Declarations are filtered out first — see ExistenceEvidence.
func ComputeTrust(evidence []store.EvidenceRow) (confidence, freshness, trustScore float64, status string) {
	evidence = ExistenceEvidence(evidence)
	pos := PositiveConfidence(evidence)
	neg := NegativeConfidence(evidence)
	base := BaseConfidence(pos, neg)
	fresh := FreshnessScore(evidence)

	// If strong negative evidence, trust near 0.
	if neg >= 0.8 {
		fresh = 0.0
	}

	// Apply evidence-quality cap.
	cap := ConfidenceCap(evidence)
	if base > cap {
		base = cap
	}

	trust := TrustScore(base, fresh)
	st := ComputeEdgeStatus(evidence)
	return base, fresh, trust, st
}

// RecalculateEdgeTrust recomputes trust for an edge from its evidence.
func (g *Graph) RecalculateEdgeTrust(edgeID int64) error {
	return g.recalculateEdgeTrust(edgeID, storeTrustReader{g.store})
}

func (g *Graph) recalculateEdgeTrust(edgeID int64, r trustReader) error {
	evidence, err := r.edgeEvidence(edgeID)
	if err != nil {
		return err
	}

	// An edge backed by nothing but declarations has no observation to derive
	// trust from — leave what is there rather than deriving a number from
	// rows that were never observations.
	//
	// The len(evidence) > 0 half matters: an edge with NO evidence must still
	// be recomputed. Journal replay inserts 1.0/1.0/1.0 placeholders and
	// relies on RecalculateAllTrust to correct them, so skipping the
	// evidence-free case would leave a rebuilt graph claiming full trust in
	// edges nothing backs.
	if len(evidence) > 0 && len(ExistenceEvidence(evidence)) == 0 {
		return nil
	}

	confidence, freshness, trustScore, status := ComputeTrust(evidence)
	if status == "removed" && hasLiveDeclaredRow(evidence) {
		// An importer-declared fact whose observation rows were superseded stays
		// active until the importer retracts its ruling; "unknown" keeps the
		// edge's current active flag unchanged.
		status = "unknown"
	}
	return g.store.UpdateEdgeTrust(edgeID, confidence, freshness, trustScore, status)
}

func hasLiveDeclaredRow(evidence []store.EvidenceRow) bool {
	for _, e := range evidence {
		if e.SourceKind == "declared" && (e.EvidenceStatus == "valid" || e.EvidenceStatus == "revalidated") {
			return true
		}
	}
	return false
}

// RecalculateTrustAfterJournalSync recomputes derived trust when THIS process's
// store.Open was the one that applied merged journal events, and does nothing
// otherwise. Every opener must call it.
//
// Trust is derived from evidence and never journaled, so replay writes
// placeholders and leaves the real values to be recomputed. The sync is also
// consumed exactly once: whichever process opens the store first after a
// `git pull` marks the events applied, and every opener after it sees
// JournalSyncApplied() == 0 and correctly skips the work. That makes "the
// opener that applied the events owes the recompute" an invariant rather than
// a convention — an opener that skips it does not merely defer the cost, it
// destroys it, and the merged nodes and edges keep replay's placeholder 1.0
// for good while every answer reports them as fully trusted.
//
// It is a method on Graph rather than a step inside store.Open because trust
// is the graph's model, not the store's.
func (g *Graph) RecalculateTrustAfterJournalSync() error {
	if g.store.JournalSyncApplied() <= 0 {
		return nil
	}
	return g.RecalculateAllTrust()
}

// RecalculateAllTrust recomputes trust for every current node and edge.
// Used after journal replay — trust is derived, never journaled.
func (g *Graph) RecalculateAllTrust() error {
	// Edges first: nodeHasLiveEdge reads the edge active flag, which must
	// already be current when a node's liveness is decided.
	edges, err := g.store.ListEdges(store.EdgeFilter{})
	if err != nil {
		return err
	}
	nodes, err := g.store.ListNodes(store.NodeFilter{})
	if err != nil {
		return err
	}
	r, err := newMemTrustReader(g.store, nodes)
	if err != nil {
		return err
	}
	for _, e := range edges {
		if err := g.recalculateEdgeTrust(e.EdgeID, r); err != nil {
			return err
		}
	}
	if err := r.loadActiveEdges(); err != nil {
		return err
	}
	// nodeHasLiveEdge reads the counterpart's stored status, which may still
	// be last run's value when the counterpart is recomputed later in the
	// pass. After the first full pass only the neighbours of nodes whose
	// status changed can be affected, so repeat for those alone (in node_key
	// order, which keeps it deterministic) until nothing changes; bounded
	// because mutually-dependent pairs can oscillate.
	neighbours := make(map[int64][]int64)
	for _, e := range edges {
		if e.FromNodeID == e.ToNodeID {
			continue
		}
		neighbours[e.FromNodeID] = append(neighbours[e.FromNodeID], e.ToNodeID)
		neighbours[e.ToNodeID] = append(neighbours[e.ToNodeID], e.FromNodeID)
	}
	prev := make(map[int64]string, len(nodes))
	for _, n := range nodes {
		prev[n.NodeID] = n.Status
	}
	// pass recomputes the given nodes and returns those whose status changed.
	pass := func(todo func(id int64) bool) (map[int64]bool, error) {
		changed := map[int64]bool{}
		for _, n := range nodes {
			if !todo(n.NodeID) {
				continue
			}
			if err := g.recalculateNodeTrust(n.NodeID, r); err != nil {
				return nil, err
			}
			cur, err := r.nodeStatus(n.NodeID)
			if err != nil {
				return nil, fmt.Errorf("recalculate trust: reload node %d: %w", n.NodeID, err)
			}
			if cur != prev[n.NodeID] {
				prev[n.NodeID] = cur
				changed[n.NodeID] = true
			}
		}
		return changed, nil
	}
	changed, err := pass(func(int64) bool { return true })
	if err != nil {
		return err
	}
	for iter := 1; iter < maxTrustPasses && len(changed) > 0; iter++ {
		affected := map[int64]bool{}
		for id := range changed {
			for _, nb := range neighbours[id] {
				affected[nb] = true
			}
		}
		if len(affected) == 0 {
			break
		}
		if changed, err = pass(func(id int64) bool { return affected[id] }); err != nil {
			return err
		}
	}
	return nil
}

// maxTrustPasses bounds the node-pass fixpoint in RecalculateAllTrust.
const maxTrustPasses = 3

// RecalculateNodeTrust recomputes trust for a node from its evidence.
func (g *Graph) RecalculateNodeTrust(nodeID int64) error {
	return g.recalculateNodeTrust(nodeID, storeTrustReader{g.store})
}

func (g *Graph) recalculateNodeTrust(nodeID int64, r trustReader) error {
	evidence, err := r.nodeEvidence(nodeID)
	if err != nil {
		return err
	}

	if len(evidence) == 0 {
		// Nodes without evidence keep defaults (unchanged behaviour).
		return nil
	}
	// A node whose only evidence is a declaration is in the same position: a
	// ruling asserts nothing about existence, so there is nothing to derive
	// trust from. Keep what is stored rather than deriving from non-observations.
	if len(ExistenceEvidence(evidence)) == 0 {
		return nil
	}

	confidence, freshness, trustScore, status := ComputeTrust(evidence)
	// Map edge-specific statuses to valid node statuses.
	switch status {
	case "contradicted", "removed":
		// A node whose own existence evidence has gone (a superseded
		// structural row, say) is still alive while an active edge with live
		// evidence points at it: that edge is independent proof the thing is
		// there (a topic one consumer stopped asserting, still consumed by
		// another and published by a third). Contradiction always wins.
		if status == "removed" && (nodeHasLiveEdge(nodeID, r) || hasLiveDeclaredRow(evidence)) {
			status = "active"
		} else if status == "removed" && nodeIsRetired(nodeID, r) {
			// Retired already (RetireUnbackedByFiles, journaled as stale): a
			// node whose own row was superseded while an edge still vouched for
			// it, and whose last edge then went. "No evidence left" adds
			// nothing to that, and rewriting it as deleted here would make the
			// status depend on whether a recalculation happened to run after
			// the retire — the live db says stale, the replayed one deleted.
			status = "stale"
		} else {
			status = "deleted"
		}
	}
	// Preserve boundary markers: evidence supports an external node's existence,
	// not its locality. Only contradiction (→ deleted) may override "external".
	if status != "deleted" {
		if cur, nerr := r.nodeStatus(nodeID); nerr == nil && cur == "external" {
			status = "external"
		}
	}
	if err := g.store.UpdateNodeTrust(nodeID, confidence, freshness, trustScore, status); err != nil {
		return err
	}
	r.nodeUpdated(nodeID, status)
	return nil
}

// nodeIsRetired reports whether the node is stored as stale.
func nodeIsRetired(nodeID int64, r trustReader) bool {
	status, err := r.nodeStatus(nodeID)
	return err == nil && status == "stale"
}

// nodeHasLiveEdge reports whether an active, non-derived edge touching the
// node carries at least one positive, valid, not-rejected evidence row and
// leads to a counterpart that is itself not deleted.
func nodeHasLiveEdge(nodeID int64, r trustReader) bool {
	for _, e := range r.activeEdges(nodeID) {
		if e.EdgeType == "CHANGES_WITH" || e.EdgeType == "SIMILAR_TO" {
			continue // derived analytics, not extracted facts
		}
		other := e.FromNodeID
		if other == nodeID {
			other = e.ToNodeID
		}
		if other == nodeID {
			continue
		}
		if status, err := r.nodeStatus(other); err != nil || status == "deleted" {
			continue
		}
		ev, err := r.edgeEvidence(e.EdgeID)
		if err != nil {
			continue
		}
		for _, row := range ev {
			if isPositiveLive(row) {
				return true
			}
		}
	}
	return false
}

// isPositiveLive is the predicate PositiveConfidence uses: a positive row that
// is valid/revalidated and was not rejected or found missing by verification.
func isPositiveLive(e store.EvidenceRow) bool {
	if e.EvidencePolarity != "positive" {
		return false
	}
	if e.SourceKind == "declared" || !store.IsObservationRow(e) {
		return false // a declaration or a certification is a ruling, not an observation
	}
	if e.EvidenceStatus != "valid" && e.EvidenceStatus != "revalidated" {
		return false
	}
	return !store.VerificationRefutes(e.VerificationStatus)
}

// AsserterClass names who asserted an evidence row, before any verification
// promotion: "structural" (a deterministic extractor, the operator, runtime
// data), "derived" (system resolution or a synthetic row) or "model" (an LLM
// or an unknown asserter). It reads the same tables as ConfidenceCap, so no
// second list of extractors exists.
func AsserterClass(e store.EvidenceRow) string {
	switch t := unpromotedTier(e); {
	case t >= tierStructural:
		return "structural"
	case t == tierDerived:
		return "derived"
	}
	return "model"
}

// DeterministicExtractorIDs are the extractors the scanner itself runs: the
// scan's AST pass, the post-commit structural phase, the dependency, manifest
// and config passes, and the surface importer. This is the one list behind
// "confirmed" in a view's fact quality; any other extractor id (an agent that
// names itself in chronicle_evidence_add, "claude-code", "codex", the LLM scan
// passes, chronicle-resolve-review which an agent can call) is an assertion
// whatever source_kind it claims. Signal rows (store.SignalExtractorIDs) and
// derived rows (chronicle:resolve:*, chronicle:derive_flows, chronicle:system,
// synthetic) are neither: the first describe a node, the second prove nothing
// of their own. An imported payload's extractor_id is taken as written (the
// import design trusts it).
var DeterministicExtractorIDs = []string{
	"chronicle-ast", "chronicle-structural", "chronicle:manifest",
	DepsExtractorID, "chronicle-config", "okeep-surface",
	// What the config pass reads from the repository's own files and deployment documents (W13b): the
	// bindings of deploy and own origin and the units. The scanner reads them itself.
	"chronicle-deploy-bindings", "chronicle-own-bindings", "chronicle-deploy-units",
}

// ProofClass says what an evidence row's asserter earns toward "confirmed":
// "structural" (a deterministic scanner extractor), "derived" (system
// resolution or a synthetic row) or "model" (everyone else). Unlike
// AsserterClass, which sets confidence caps and lets a manual or runtime
// source_kind lift them, the source kind never counts here.
func ProofClass(e store.EvidenceRow) string {
	for _, id := range DeterministicExtractorIDs {
		if e.ExtractorID == id {
			return "structural"
		}
	}
	if strings.HasPrefix(e.ExtractorID, "chronicle:resolve:") || derivedExtractors[e.ExtractorID] || e.SourceKind == "synthetic" {
		return "derived"
	}
	return "model"
}

// ComputeCertificationStatus derives the certification label of a node or
// edge strictly from its evidence rows: "certified", "certified_stale",
// "rejected", "verified" or "draft".
//
// Certification is a label, never proof. "certified" needs a valid positive
// row of source_kind "certified" (written only by CertifyTarget) AND at least
// one valid positive non-certified observation still standing: a certification
// does not outlive the evidence it was given on, it becomes "certified_stale".
// "rejected" comes only from a valid negative "certified" row. There is one
// current decision per target: when more than one valid decision row is
// present (an older database, an import), the latest by observed_at (then
// evidence id) decides, whatever its polarity. Other manual
// source kinds do not count: "manual" is what chronicle_node_upsert and
// chronicle_edge_upsert write, "user_feedback" is accepted from any caller of
// chronicle_evidence_add, and "manual_resolution" is the default of
// chronicle_resolve_review — an agent can write each of them.
func ComputeCertificationStatus(evidence []store.EvidenceRow) string {
	if len(evidence) == 0 {
		return "draft"
	}
	hasCertified, hasRejected, hasObservation, hasVerified := false, false, false, false
	var latest *store.EvidenceRow // one current decision per target: the latest wins, whatever its polarity
	for i := range evidence {
		e := evidence[i]
		if e.EvidenceStatus != "valid" && e.EvidenceStatus != "revalidated" {
			continue
		}
		if e.SourceKind == CertifiedSourceKind {
			if e.EvidencePolarity != "negative" && e.EvidencePolarity != "positive" {
				continue
			}
			if latest == nil || e.ObservedAt > latest.ObservedAt || (e.ObservedAt == latest.ObservedAt && e.EvidenceID > latest.EvidenceID) {
				latest = &evidence[i]
			}
			continue
		}
		if !isPositiveLive(e) {
			continue
		}
		hasObservation = true
		if e.VerificationStatus == "verified" || structuralExtractors[e.ExtractorID] || structuralSourceKinds[e.SourceKind] {
			hasVerified = true
		}
	}
	if latest != nil {
		if latest.EvidencePolarity == "negative" {
			hasRejected = true
		} else {
			hasCertified = true
		}
	}
	switch {
	case hasRejected:
		return "rejected"
	case hasCertified && hasObservation:
		return "certified"
	case hasCertified:
		return "certified_stale"
	case hasVerified:
		return "verified"
	}
	return "draft"
}
