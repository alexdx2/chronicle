package viewmodel

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/graph/salience"
	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/store"
)

// ---------- View: the unified response of the view algebra ----------

// View is the single response shape for any ViewSpec. Groups are frames,
// Nodes are cards, Edges are arrows; Boundary lists connections crossing the
// scope. The spec is echoed back so views are self-describing (shareable
// URLs, back-navigation).
type View struct {
	Spec     ViewSpec   `json:"spec"`
	Title    string     `json:"title,omitempty"`
	Groups   []VGroup   `json:"groups"`
	Nodes    []VNode    `json:"nodes"`
	Edges    []VEdge    `json:"edges"`
	Boundary *VBoundary `json:"boundary,omitempty"`
	// Trace is the ordered node-key sequence of a path view
	// (expand.mode="path"): scope.nodes[0] … scope.nodes[1]. Empty when no
	// path exists (the view then holds just the two seeds) or for non-path
	// views.
	Trace []string `json:"trace,omitempty"`
	// PathBackward reports, for a path view (expand.mode="path"), whether
	// some edge on the path is drawn against the direction of travel from
	// scope.nodes[0] to scope.nodes[1] — after the CONSUMES_TOPIC and
	// EXPOSES_ENDPOINT direction reorientations (task 1, rev 2 follow-up).
	// Renderers use it for direction honesty: the default title reads
	// "A ↔ B" instead of "A → B", and RenderText adds a note. Always false
	// for non-path views.
	PathBackward bool `json:"path_backward,omitempty"`
	// Notes are sentences explaining an empty or partial answer (rev3 task
	// 2): a path with no route, an impact/deps subject with nothing on the
	// other end, a service's C3 with no components, an API lens call left
	// unresolved, a flow's requires arrows skipped by transitive reduction
	// (rev3 fix F1 — folded in here rather than kept as a RenderText-only
	// field, so it reaches markdown/mermaid/the MCP answer/the dashboard
	// the same way every other note does). Decided from the view's own
	// content once it is built, or from the domain edges a preset
	// structurally excludes (the API lens) — never a guess. Renderers
	// surface them the same way: RenderText right after the header,
	// RenderMarkdown before the table, RenderMermaid as "%% note: …"
	// comments, the dashboard as a line above the canvas.
	Notes   []string `json:"notes,omitempty"`
	Missing []string `json:"missing,omitempty"`
	// Hidden accounts for every node the view carries with
	// render_mode=hidden, grouped by (layer, type, reason) — nothing leaves
	// a diagram silently. Reasons are salience Decision.Reason tokens
	// (policy key, noise:<class>, user_override, no_policy) or "isolated"
	// (infrastructure nobody touches in this view).
	Hidden []HiddenEntry `json:"hidden,omitempty"`
	// Table is set when the view's answer is a list, not a picture: the
	// flows lens answers "which use cases exist, where do they enter, who
	// handles them" as rows (service → endpoint → handler → flow). A table
	// view draws no arrows; Nodes stay for provenance and the hidden
	// summary, renderers show the table.
	Table *VTable `json:"table,omitempty"`
	// Unplaced lists marked keys the graph has but this view does not draw.
	Unplaced []string `json:"unplaced,omitempty"`
	// Quality counts the graph edges the view's question covers by how they
	// are known, taken BEFORE folding, hiding and the card budget: what the
	// diagram gate reads, so that dropping a doubtful fact cannot make a
	// diagram look clean.
	Quality FactQuality `json:"quality"`
}

// VTable is the tabular answer of a list view. Rows are sorted; Keys holds
// each row's subject node key (the flow) for drill-in, parallel to Rows.
type VTable struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	Keys    []string   `json:"keys"`
}

// HiddenEntry is one line of the hidden-node summary.
type HiddenEntry struct {
	Layer  string `json:"layer"`
	Type   string `json:"type"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
	// Names holds the display names of the hidden nodes (sorted), but only
	// when Count is small enough (rev3 fix F5, cutoff 3) that naming them
	// is still a summary, not a wall of text: "1 service — empty: shared",
	// not "33 field — filter:layers: a, b, c, …".
	Names []string `json:"names,omitempty"`
	// More counts hidden nodes beyond Names (budget entries list up to
	// budgetNameLimit names in demotion order); Signalled counts, for a
	// budget entry, the hidden cards that carried a provenance signal.
	More      int `json:"more,omitempty"`
	Signalled int `json:"signalled,omitempty"`
}

// budgetNameLimit is how many demoted cards a budget Hidden line names.
const budgetNameLimit = 8

// Group kinds the product-model C1 adds to "domain"/"service"/"unknown".
const (
	GroupKindProduct       = "product"
	GroupKindActor         = "actor"
	GroupKindExternalClass = "external-class"
	GroupKindInfraClass    = "infra-class" // used by Pro's fleet C1; core keeps infra nodes individually
	GroupKindUnassigned    = "unassigned"
)

// VGroup is a grouping frame (service, module, layer or domain).
type VGroup struct {
	Key   string         `json:"key"`
	Name  string         `json:"name"`
	Kind  string         `json:"kind"`
	Stats map[string]int `json:"stats"`
	// Inferred marks a frame whose membership is not backed by a graph
	// edge (e.g. topics framed by the only declared broker); Note says on
	// what basis, so the frame never passes for evidence.
	Inferred bool      `json:"inferred,omitempty"`
	Note     string    `json:"note,omitempty"`
	Marks    []MarkRef `json:"marks,omitempty"`
	// Signal is the provenance line of the service node this card stands
	// for (nodeProvenanceText), so a collapsed service card says what a
	// component card would. Empty for healthy cards and for groups that are
	// not a service.
	Signal string `json:"signal,omitempty"`
}

// VNode is a node card. Endpoint pills come from EXPOSES_ENDPOINT edges and
// model pills from USES_MODEL edges (hierarchy is rendered as decoration,
// never as arrows).
type VNode struct {
	Key        string     `json:"key"`
	Name       string     `json:"name"`
	Type       string     `json:"type"`
	Layer      string     `json:"layer"`
	Group      string     `json:"group"`
	Endpoints  []Endpoint `json:"endpoints,omitempty"`
	UsesModels []string   `json:"uses_models,omitempty"`
	// Detail is a short context label rendered as the node subtitle. Flow
	// nodes carry their TRIGGERS_FLOW source endpoint name here
	// (e.g. "GET /api/score") so the flows LIST view stays meaningful
	// without materializing the trigger endpoints as nodes.
	Detail string `json:"detail,omitempty"`
	// Tier and RenderMode are view-specific salience annotations (registry-
	// driven, resolved at the view's preset level). RenderMode is the UI source
	// of truth (box|collapsed_group|badge|attached_detail|expandable_detail|
	// hidden); Tier is diagnostic. Renderers style/hide nodes accordingly.
	Tier       string `json:"tier,omitempty"`
	RenderMode string `json:"render_mode,omitempty"`
	// SalienceReason is the decisive salience layer for this node (see
	// salience.Decision.Reason) — the one-token answer to "why is it drawn
	// like that", carried so hidden nodes can be explained in place.
	SalienceReason string `json:"salience_reason,omitempty"`
	// Boundary marks a materialized 1-hop boundary target of a
	// service-scoped view (C3): the node sits OUTSIDE the scope but is
	// included so in-view components whose only edges cross the boundary
	// don't render as orphans. Renderers draw boundary nodes dimmed.
	Boundary bool `json:"boundary,omitempty"`
	// Repo names the repository the node was scanned from. Empty in a
	// single-repo view; set by federation views, where a card must say
	// which repo it belongs to.
	Repo string `json:"repo,omitempty"`
	// Domain names the node's own domain when it differs from the view's
	// scope domain (rev3 task 8a: a foreign neighbour drawn on the
	// boundary). Empty for every ordinary in-scope node, since those are
	// loaded FROM the view's domain by construction.
	Domain string `json:"domain,omitempty"`
	// Provenance, straight from the graph row and its evidence: a card
	// that cannot say how sure it is and where its proof lives is a
	// drawing, not memory. Status is omitted when active.
	// Confidence/Trust are never omitted: a zero is a real, alarming value
	// (an edge the graph could not trust at all), not "unknown".
	Confidence    float64 `json:"confidence"`
	Trust         float64 `json:"trust"`
	Status        string  `json:"status,omitempty"`
	EvidenceCount int     `json:"evidence_count"`
	EvidenceRef   string  `json:"evidence_ref,omitempty"`
	// EvidenceRejected counts rows verification could not confirm; with
	// EvidenceCount 0 the card's only proof was rejected — a signal of its
	// own, not "no evidence".
	EvidenceRejected int `json:"evidence_rejected,omitempty"`
	// Signal is the provenance line every renderer prints, computed once
	// here (nodeProvenanceText) so the text, the mermaid and the dashboard
	// never disagree; empty for a healthy card.
	Signal string    `json:"signal,omitempty"`
	Marks  []MarkRef `json:"marks,omitempty"`
	// budgetRank is 1-based order of demotion by the readability budget
	// (0 = not demoted by it); the Hidden line lists the first demoted.
	budgetRank int
	// ChannelClass is, for a topic, what the scan proved about its
	// transport: "broker", "local" or "unknown". Empty on a graph scanned
	// before channels were classified.
	ChannelClass string `json:"channel_class,omitempty"`
}

// VEdge is a rendered arrow. With collapse=true, From/To are group keys (or
// node keys for ungrouped free-standing nodes). Weight counts the component
// graph edges and CollapsedFrom holds their edge keys (in every view, so an
// arrow can always be inspected down to evidence).
// Direction is the DIAGRAM's: CONSUMES_TOPIC arrows run topic → consumer
// (message flow), although the graph stores the dependency consumer →
// topic; CALLS_ENDPOINT lifted onto a service group is drawn as
// CALLS_SERVICE (one arrow per conversation).
type VEdge struct {
	From          string   `json:"from"`
	To            string   `json:"to"`
	Kind          string   `json:"kind"`
	Transport     string   `json:"transport,omitempty"`
	Label         string   `json:"label,omitempty"`
	Weight        int      `json:"weight"`
	CollapsedFrom []string `json:"collapsed_from,omitempty"`
	// Provenance of the arrow: the WEAKEST component edge's confidence,
	// trust and derivation (hard < linked < inferred < unknown), and the
	// SUM of evidence rows behind all components. Synthesized arrows
	// (uses_infra, "via" bypass) carry Derivation "synthesized".
	//
	// A folded arrow (Parts > 1) carries counts instead of a number: Trust
	// and Confidence are omitted (0) and Parts/Confirmed/Unconfirmed/Derived
	// say how the folded edges are known. Parts is the number of graph
	// edges behind the arrow (0 only for a synthesized arrow, which has no
	// graph edge); Confirmed counts ProofStructural parts, Unconfirmed the
	// token_match, asserted and rejected ones, Derived the parts without a
	// row of their own.
	Confidence       float64   `json:"confidence,omitempty"`
	Trust            float64   `json:"trust,omitempty"`
	Parts            int       `json:"parts"`
	Confirmed        int       `json:"confirmed"`
	Unconfirmed      int       `json:"unconfirmed"`
	Derived          int       `json:"derived"`
	Derivation       string    `json:"derivation,omitempty"`
	EvidenceCount    int       `json:"evidence_count"`
	EvidenceRejected int       `json:"evidence_rejected,omitempty"`
	Signal           string    `json:"signal,omitempty"`
	Marks            []MarkRef `json:"marks,omitempty"`

	// parts is one record per call the arrow folds (see addPart); Parts and
	// the three counts are recounted from it.
	parts []partRec
}

// partRec is one call behind an arrow. A covered CALLS_SERVICE twin shares
// the record of the CALLS_ENDPOINT call it covers (same key); twinOnly marks
// a record so far made only of a twin.
type partRec struct {
	key      [2]int64
	keyed    bool
	twinOnly bool
	proof    EdgeProof
}

// partKey identifies the call an edge belongs to: (caller node, callee
// service) for a CALLS_ENDPOINT call and for the CALLS_SERVICE twin that
// covers it.
type partKey struct {
	key     [2]int64
	keyed   bool
	covered bool // a covered CALLS_SERVICE twin
}

// proofRank orders proofs from strongest to weakest.
func proofRank(p EdgeProof) int {
	switch p {
	case ProofStructural:
		return 0
	case ProofTokenMatch:
		return 1
	case ProofRejected:
		return 2
	case ProofAsserted:
		return 3
	}
	return 4
}

func strongerProof(a, b EdgeProof) EdgeProof {
	if proofRank(b) < proofRank(a) {
		return b
	}
	return a
}

// addPart adds one call, or folds a twin into the call it covers (and the
// call into a twin that arrived first): one part per call, with the stronger
// of the two proofs.
func (ve *VEdge) addPart(r partRec, covered bool) {
	if r.keyed {
		for i := range ve.parts {
			p := &ve.parts[i]
			if !p.keyed || p.key != r.key || !(covered || p.twinOnly) {
				continue
			}
			p.proof = strongerProof(p.proof, r.proof)
			if !covered {
				p.twinOnly = false
			}
			ve.recount()
			return
		}
		r.twinOnly = covered
	}
	ve.parts = append(ve.parts, r)
	ve.recount()
}

// absorb folds another arrow's parts into this one.
func (ve *VEdge) absorb(o *VEdge) {
	for _, r := range o.parts {
		ve.addPart(r, r.twinOnly)
	}
}

func (ve *VEdge) recount() {
	ve.Parts, ve.Confirmed, ve.Unconfirmed, ve.Derived = len(ve.parts), 0, 0, 0
	for _, p := range ve.parts {
		switch p.proof {
		case ProofStructural:
			ve.Confirmed++
		case ProofTokenMatch, ProofAsserted, ProofRejected:
			ve.Unconfirmed++
		default:
			ve.Derived++
		}
	}
}

// derivationRank orders derivation kinds from strongest to weakest.
func derivationRank(d string) int {
	switch d {
	case "hard":
		return 0
	case "linked":
		return 1
	case "inferred":
		return 2
	}
	return 3
}

// addEdgeProvenance folds one component edge into an arrow: weakest
// confidence/trust/derivation, summed evidence. Call after Weight++.
func addEdgeProvenance(ve *VEdge, e *store.EdgeRow, sum store.EvidenceSummary, proof EdgeProof, pk partKey) {
	ve.addPart(partRec{key: pk.key, keyed: pk.keyed, proof: proof}, pk.covered)
	evidence := sum.Count
	ve.EvidenceRejected += sum.Rejected
	if ve.Derivation == "" {
		ve.Confidence, ve.Trust, ve.Derivation = e.Confidence, e.TrustScore, e.DerivationKind
		if ve.Derivation == "" {
			ve.Derivation = "unknown"
		}
	} else {
		if e.Confidence < ve.Confidence {
			ve.Confidence = e.Confidence
		}
		if e.TrustScore < ve.Trust {
			ve.Trust = e.TrustScore
		}
		if derivationRank(e.DerivationKind) > derivationRank(ve.Derivation) {
			ve.Derivation = e.DerivationKind
		}
	}
	ve.EvidenceCount += evidence
}

// nodeProvenance fills a VNode's provenance from its row and evidence digest.
func nodeProvenance(v *VNode, n *store.NodeRow, sum store.EvidenceSummary) {
	v.Confidence, v.Trust = n.Confidence, n.TrustScore
	if n.Status != "" && n.Status != "active" {
		v.Status = n.Status
	}
	v.EvidenceCount, v.EvidenceRef, v.EvidenceRejected = sum.Count, sum.Ref, sum.Rejected
	if v.EvidenceRef == "" && n.FilePath != "" {
		v.EvidenceRef = n.FilePath
	}
}

// existenceEvidence digests, per node, the evidence on the hierarchy edges
// that assert it exists: the CONTAINS row of its module and the
// EXPOSES_ENDPOINT row of its handler. A component with no row of its own
// is still proven by the row that put it in its module — "no evidence" on
// 42 of 42 components (the June fixture) was this digest missing.
func existenceEvidence(edges []store.EdgeRow, edgeSum map[int64]store.EvidenceSummary) map[int64]store.EvidenceSummary {
	out := map[int64]store.EvidenceSummary{}
	for i := range edges {
		e := &edges[i]
		if e.EdgeType != "CONTAINS" && e.EdgeType != "EXPOSES_ENDPOINT" {
			continue
		}
		es := edgeSum[e.EdgeID]
		if es.Count == 0 && es.Rejected == 0 {
			continue
		}
		cur := out[e.ToNodeID]
		cur.Count += es.Count
		cur.Rejected += es.Rejected
		if cur.Ref == "" {
			cur.Ref = es.Ref
		}
		out[e.ToNodeID] = cur
	}
	return out
}

// Endpoint is an endpoint pill on a component card.
type Endpoint struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// BoundaryOut is an outgoing dependency crossing the view boundary.
type BoundaryOut struct {
	ToName string `json:"to_name"`
	ToKind string `json:"to_kind"`
	Via    string `json:"via"`
	Kind   string `json:"kind"`
	// Domain names the other end's own domain when it is a foreign
	// neighbour (rev3 task 8a) — empty for a same-domain boundary entry.
	Domain string `json:"domain,omitempty"`
}

// BoundaryIn is an incoming dependency crossing the view boundary.
type BoundaryIn struct {
	FromName string `json:"from_name"`
	Kind     string `json:"kind"`
	// Domain names the other end's own domain when it is a foreign
	// neighbour (rev3 task 8a) — empty for a same-domain boundary entry.
	Domain string `json:"domain,omitempty"`
}

// VBoundary lists edges crossing the view boundary.
type VBoundary struct {
	In  []BoundaryIn  `json:"in"`
	Out []BoundaryOut `json:"out"`
}

// ---------- edge taxonomy ----------

// edgeClasses are the semantic classes accepted in FilterSpec.EdgeKinds and
// ExpandSpec.Edges. Raw edge type names are accepted as well.
var edgeClasses = map[string][]string{
	// sync is a conversation between containers over the wire; INJECTS is
	// construction inside one process (class "internal"), which a container
	// view must never draw as an arrow between free cards.
	"sync":      {"CALLS_SERVICE", "CALLS_ENDPOINT"},
	"internal":  {"INJECTS"},
	"async":     {"PUBLISHES_TOPIC", "CONSUMES_TOPIC"},
	"data":      {"USES_MODEL", "REFERENCES_MODEL"},
	"hierarchy": {"CONTAINS", "EXPOSES_ENDPOINT"},
}

// hierarchyKinds are never traversed or rendered as dependency arrows: they
// feed grouping (CONTAINS) and endpoint pills (EXPOSES_ENDPOINT). One
// exception: path search (shortestPathSets) walks EXPOSES_ENDPOINT too, and
// a path view draws the on-path hop — an endpoint is otherwise an island no
// "how does a request reach X" question can cross (task 1). CONTAINS stays
// out everywhere, including path search.
var hierarchyKinds = map[string]bool{"CONTAINS": true, "EXPOSES_ENDPOINT": true}

// flowKinds are skipped unless the flow layer is visible: a flow-scoped view
// (scope.Flow) or an explicit filter.layers entry containing "flow" (the
// Flows preset) opts them in.
var flowKinds = map[string]bool{"TRIGGERS_FLOW": true, "REQUIRES": true}

// expandEdgeKinds expands classes/raw types to a set of raw edge types.
// Returns nil for an empty input (meaning "no restriction").
func expandEdgeKinds(kinds []string) map[string]bool {
	if len(kinds) == 0 {
		return nil
	}
	out := make(map[string]bool)
	for _, k := range kinds {
		if types, ok := edgeClasses[strings.ToLower(k)]; ok {
			for _, t := range types {
				out[t] = true
			}
			continue
		}
		out[strings.ToUpper(k)] = true
	}
	return out
}

// brokerTransports are matched by the "broker" transport class.
var brokerTransports = map[string]bool{
	"kafka": true, "queue": true, "rabbitmq": true, "amqp": true,
	"nats": true, "sqs": true, "sns": true, "redis": true,
}

func transportMatches(wanted []string, transport string) bool {
	for _, w := range wanted {
		w = strings.ToLower(w)
		if w == transport {
			return true
		}
		if w == "broker" && brokerTransports[transport] {
			return true
		}
	}
	return false
}

// topicEnd is the topic node of a pub/sub edge, nil for any other edge.
func topicEnd(e *store.EdgeRow, nodeByID map[int64]*store.NodeRow) *store.NodeRow {
	if e.EdgeType != "PUBLISHES_TOPIC" && e.EdgeType != "CONSUMES_TOPIC" {
		return nil
	}
	if tn := nodeByID[e.ToNodeID]; tn != nil && tn.NodeType == "topic" {
		return tn
	}
	if fn := nodeByID[e.FromNodeID]; fn != nil && fn.NodeType == "topic" {
		return fn
	}
	return nil
}

// edgeTransport derives the transport of an edge: explicit metadata wins,
// then the edge type implies it (topic edges use topicTransport of the topic
// node — same fallback chain as the legacy C2 builder).
func edgeTransport(e *store.EdgeRow, nodeByID map[int64]*store.NodeRow) string {
	if e.Metadata != "" && e.Metadata != "{}" {
		var meta map[string]any
		if json.Unmarshal([]byte(e.Metadata), &meta) == nil {
			if t, ok := meta["transport"].(string); ok && t != "" {
				return strings.ToLower(t)
			}
		}
	}
	switch e.EdgeType {
	case "CALLS_SERVICE", "CALLS_ENDPOINT":
		return "http"
	case "PUBLISHES_TOPIC", "CONSUMES_TOPIC":
		if tn := nodeByID[e.ToNodeID]; tn != nil && tn.NodeType == "topic" {
			return topicTransport(*tn)
		}
		if fn := nodeByID[e.FromNodeID]; fn != nil && fn.NodeType == "topic" {
			return topicTransport(*fn)
		}
		return "" // a pub/sub edge with no topic node states no transport
	case "INJECTS", "USES_MODEL", "REFERENCES_MODEL", "CONTAINS", "EXPOSES_ENDPOINT":
		return "local"
	}
	return ""
}

func globMatch(pattern, name string) bool {
	ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(name))
	return err == nil && ok
}

// defaultArrowLabel computes an arrow's BASE label — the explicit label
// when the engine already set one at edge-creation time (uses_infra
// "events", "handled by", …), else the protocol/relationship for its
// Kind. Deliberately excludes the "×N" weight suffix: that is folded-edge
// COUNT, already its own JSON field (VEdge.Weight), and arrowLabel
// (render.go) computes it fresh on every call rather than having it baked
// into a stored string — baking it in here would mean calling this twice
// on the same edge (BuildView once to fill Label, then again anywhere
// else that also wants a label) doubles the suffix. Rev3 fix F9: BuildView
// (below) calls this once per edge, at the end, so VEdge.Label — and so
// the JSON payload — carries a real label for every drawn arrow; nothing
// outside BuildView's own pipeline (chronicle-pro's federation views,
// hand-built Views in tests) is required to call this at all, since
// arrowLabel falls back to it automatically when Label is still empty.
// DefaultArrowLabel is defaultArrowLabel for callers outside this package
// that build VEdges by hand (chronicle-pro's federation views): one label
// source for the text, the mermaid and the dashboard.
func DefaultArrowLabel(e *VEdge) string { return defaultArrowLabel(e) }

func defaultArrowLabel(e *VEdge) string {
	if e.Label != "" {
		return e.Label
	}
	switch e.Kind {
	case "CALLS_SERVICE", "CALLS_ENDPOINT":
		return "HTTP"
	case "PUBLISHES_TOPIC":
		return "pub"
	case "CONSUMES_TOPIC":
		return "sub"
	case "INJECTS":
		return "injects"
	case "USES_MODEL":
		return "uses"
	case "REFERENCES_MODEL":
		return "refs"
	case "TRIGGERS_FLOW":
		return "triggers"
	case "REQUIRES":
		return "requires"
	case "EXPOSES_ENDPOINT":
		return "exposes"
	default:
		return strings.ToLower(strings.ReplaceAll(e.Kind, "_", " "))
	}
}

// ---------- BuildView ----------

// BuildView evaluates a ViewSpec over one domain's active nodes and edges.
// Pipeline: load → scope seeds → expand → filter → group → collapse →
// boundary. Pure in-memory; the only store access is the two list calls.
func BuildView(st *store.Store, spec ViewSpec) (*View, error) {
	domain := spec.Scope.Domain
	if domain == "" {
		return nil, fmt.Errorf("view spec: scope.domain is required in V1")
	}
	if err := validateSalienceOverrides(spec.SalienceOverrides); err != nil {
		return nil, fmt.Errorf("view spec: %w", err)
	}
	normMarks, err := NormalizeMarks(spec.Marks)
	if err != nil {
		return nil, fmt.Errorf("view spec: %w", err)
	}
	spec.Marks = normMarks
	pathMode := false
	if spec.Expand != nil {
		switch spec.Expand.Mode {
		case "", "neighbors":
		case "path":
			pathMode = true
			if len(spec.Scope.Nodes) != 2 {
				return nil, fmt.Errorf("view spec: expand.mode \"path\" requires scope.nodes with exactly two keys")
			}
			if spec.Scope.Flow != "" {
				return nil, fmt.Errorf("view spec: expand.mode \"path\" cannot combine with scope.flow")
			}
		default:
			return nil, fmt.Errorf("view spec: expand.mode %q not supported (only \"neighbors\" and \"path\")", spec.Expand.Mode)
		}
	}
	flowScoped := spec.Scope.Flow != ""
	// The flow layer is hidden by default; a flow-scoped view or an explicit
	// filter.layers entry containing "flow" opts it in (the "Flows" preset).
	flowVisible := flowScoped
	if spec.Filter != nil {
		for _, l := range spec.Filter.Layers {
			if l == "flow" {
				flowVisible = true
			}
		}
	}
	groupBy := spec.Group.By
	if groupBy == "" {
		groupBy = "none"
	}
	// flowDirection: topic consumption is drawn topic → consumer (message
	// flow) except in dependency questions, where arrows mean "depends on".
	flowDirection := spec.Layout.Preset != "impact" && spec.Layout.Preset != "deps"

	// ---- a. load: active domain nodes + active edges within the domain ----
	allNodes, err := st.ListNodes(store.NodeFilter{Domain: domain})
	if err != nil {
		return nil, err
	}
	// Stale nodes stay renderable: stale = "awaiting re-verification", the
	// architecture still references them (e.g. shared infra at C1). Only
	// deleted/rejected nodes are dropped.
	nodes := make([]store.NodeRow, 0, len(allNodes))
	for _, n := range allNodes {
		if n.Status == "active" || n.Status == "stale" {
			nodes = append(nodes, n)
		}
	}

	allEdges, err := st.ListEdges(store.EdgeFilter{})
	if err != nil {
		return nil, err
	}
	active := activeEdges(allEdges)

	// A retired node is not drawn, in a service frame by its path or anywhere
	// else: its file was read again and no longer states it, and nothing
	// refers to it. One predicate says which nodes those are
	// (store.RetiredNodeIDs); every other stale node — awaiting
	// re-verification, refuted by the verifier, not seen by the last scan —
	// is drawn with its provenance signal. The retired ones are accounted for
	// in the hidden summary (reason "retired").
	retiredIDs, err := st.RetiredNodeIDs(domain)
	if err != nil {
		return nil, err
	}
	var retired []store.NodeRow
	kept := nodes[:0]
	for _, n := range nodes {
		if retiredIDs[n.NodeID] {
			retired = append(retired, n)
			continue
		}
		kept = append(kept, n)
	}
	nodes = kept

	// Provenance digest (one query): evidence counts + best ref per target.
	nodeSum, edgeSum, err := st.EvidenceSummaries()
	if err != nil {
		// A view that silently reports "no evidence" on every element is
		// worse than no view: the reader would trust the wrong picture.
		return nil, fmt.Errorf("evidence digest: %w", err)
	}

	nodeByID := make(map[int64]*store.NodeRow, len(nodes))
	nodeByKey := make(map[string]*store.NodeRow, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		if !flowVisible && n.Layer == "flow" {
			continue // flow layer hidden unless flow-scoped or filter opts it in
		}
		nodeByID[n.NodeID] = n
		nodeByKey[n.NodeKey] = n
	}

	// An external system the graph knows only as the target of bindings is an address, not a system
	// (W13b part 5, B1): hidden on every preset, no class card on C1.
	addressOnly := addressOnlyExternals(nodes, active)

	// ---- foreign neighbours (rev3 task 8a) ----
	// A node of ANOTHER domain that shares an active CALLS_SERVICE,
	// CALLS_ENDPOINT, PUBLISHES_TOPIC or CONSUMES_TOPIC edge with a node of
	// this view's domain is a foreign neighbour: the same four kinds the
	// boundary switch below classifies as calls/publishes/consumes (task
	// 1's parenthetical). A broader "any non-hierarchy edge" reading would
	// also pull in cross-domain USES_MODEL/INJECTS targets that nothing
	// downstream knows how to draw as boundary material (they are not
	// boundary entries even within one domain today) — the narrower,
	// classifier-matched set is the honest one: only what actually gets
	// drawn decides who is "in". Deleted/rejected nodes never count;
	// external, active and stale do — same statuses this view already
	// keeps for its own domain, above. Foreign neighbours never join
	// inView/seeds: every entry point that could turn a node into a scope
	// member (seeds, BFS expand, pin, path endpoints) is separately
	// guarded below to skip foreignByID ids. This store holds only a stub
	// for a foreign node, not its own neighbourhood, so letting it become
	// a full scope member would draw a card that LOOKS complete but
	// silently is not — boundary material only, per the task's rule.
	foreignByID := make(map[int64]*store.NodeRow)
	{
		foreignCrossingKinds := map[string]bool{
			"CALLS_SERVICE": true, "CALLS_ENDPOINT": true,
			"PUBLISHES_TOPIC": true, "CONSUMES_TOPIC": true,
		}
		checked := make(map[int64]bool)
		for i := range active {
			e := &active[i]
			if !foreignCrossingKinds[e.EdgeType] {
				continue
			}
			fromDom := nodeByID[e.FromNodeID] != nil
			toDom := nodeByID[e.ToNodeID] != nil
			if fromDom == toDom {
				continue // both in this domain, or neither — not a crossing
			}
			otherID := e.ToNodeID
			if toDom {
				otherID = e.FromNodeID
			}
			if checked[otherID] {
				continue
			}
			checked[otherID] = true
			n, err := st.GetNodeByID(otherID)
			if err != nil || n == nil {
				continue // dangling edge target; nothing to load or draw
			}
			if n.DomainKey == domain {
				continue // same domain after all (filtered upstream by status) — not foreign
			}
			switch n.Status {
			case "active", "stale", "external":
			default:
				continue // deleted/rejected never count
			}
			foreignByID[otherID] = n
		}
		// Merge so the crossing edges resolve both ends below and reach
		// the boundary computation the SAME way same-domain out-of-scope
		// neighbours already do (domEdges' "both ends resolve" filter,
		// then the fIn&&!tIn / !fIn&&tIn boundary switch) — never the
		// scope itself, since inView/seeds construction is guarded
		// separately wherever it could reach a foreignByID id.
		for id, n := range foreignByID {
			nodeByID[id] = n
			nodeByKey[n.NodeKey] = n
		}
	}
	isForeign := func(id int64) bool { return foreignByID[id] != nil }
	// localByKey resolves a key to a node the same way nodeByKey does, EXCEPT
	// a foreign stub always misses — every caller of this helper is deciding
	// scope membership (a path endpoint, a pin), where a foreign neighbour
	// must read as "not found" (rev3 task 8a), never as a real hit.
	localByKey := func(k string) *store.NodeRow {
		n := nodeByKey[k]
		if n != nil && isForeign(n.NodeID) {
			return nil
		}
		return n
	}

	// Domain edges: both endpoints must resolve to loaded domain nodes
	// (equivalent to from_node_key containing ":"+domain+":" for V1
	// single-domain stores). Flow edges skipped unless flow-scoped.
	domEdges := make([]store.EdgeRow, 0, len(active))
	for _, e := range active {
		if flowKinds[e.EdgeType] && !flowVisible {
			continue
		}
		if nodeByID[e.FromNodeID] == nil || nodeByID[e.ToNodeID] == nil {
			continue
		}
		domEdges = append(domEdges, e)
	}

	// How each arrow part is known (ProofOf, from its evidence rows): the
	// counts a folded arrow carries. An edge with no row is derived.
	edgeProof, err := proofsOfEdges(st, domEdges, edgeSum)
	if err != nil {
		return nil, fmt.Errorf("edge proofs: %w", err)
	}

	owned := ownershipMap(nodes, active)

	// Hierarchy indices: endpoint → exposing component, node → parent module.
	exposerOf := make(map[int64]int64)
	parentModule := make(map[int64]int64)
	for i := range domEdges {
		e := &domEdges[i]
		switch e.EdgeType {
		case "EXPOSES_ENDPOINT":
			exposerOf[e.ToNodeID] = e.FromNodeID
		case "CONTAINS":
			if fn := nodeByID[e.FromNodeID]; fn != nil && fn.NodeType == "module" {
				parentModule[e.ToNodeID] = e.FromNodeID
			}
		}
	}

	// Pills (decoration from hierarchy/data edges, like the legacy C3).
	endpointPills := make(map[int64][]Endpoint)
	modelPills := make(map[int64][]string)
	for i := range domEdges {
		e := &domEdges[i]
		switch e.EdgeType {
		case "EXPOSES_ENDPOINT":
			if tn := nodeByID[e.ToNodeID]; tn != nil {
				endpointPills[e.FromNodeID] = append(endpointPills[e.FromNodeID], Endpoint{Key: tn.NodeKey, Name: tn.Name})
			}
		case "USES_MODEL":
			if tn := nodeByID[e.ToNodeID]; tn != nil {
				modelPills[e.FromNodeID] = append(modelPills[e.FromNodeID], tn.Name)
			}
		}
	}

	// Flow trigger labels: each flow node carries its TRIGGERS_FLOW source
	// endpoint name as VNode.Detail ("GET /api/score") — the flows LIST view
	// renders flows alone, so the trigger rides along as a subtitle instead
	// of a materialized endpoint node.
	flowTrigger := make(map[int64]string)
	if flowVisible {
		for i := range domEdges {
			e := &domEdges[i]
			if e.EdgeType != "TRIGGERS_FLOW" {
				continue
			}
			if fn := nodeByID[e.FromNodeID]; fn != nil && flowTrigger[e.ToNodeID] == "" {
				flowTrigger[e.ToNodeID] = fn.Name
			}
		}
	}

	// ---- b. scope: seed set ----
	view := &View{Spec: spec}
	seeds := make(map[int64]bool)
	flowTitle := ""
	// flowHandlerID/flowTriggerEndpointID (rev3 task 6): the flow's trigger
	// endpoint and the node that EXPOSES_ENDPOINT to it — set below, in the
	// flowScoped case, once the trigger endpoint is known. Read by the main
	// edge loop further down to draw exactly that one EXPOSES_ENDPOINT hop
	// (endpoint -> handler, "handled by"), the same mechanism a path view
	// already uses (commit b0dc442), not a new one.
	var flowHandlerID, flowTriggerEndpointID int64
	// scopedService is the resolved subject of a single-service c3 view
	// (spec.Scope.Service, tolerant-matched below) — kept for the "owns no
	// components" note, which needs its display name after the tolerant
	// match, not spec.Scope.Service's raw (possibly differently-cased) text.
	var scopedService *store.NodeRow
	switch {
	case flowScoped:
		var flowNode *store.NodeRow
		for _, n := range nodeByID {
			if isForeign(n.NodeID) {
				continue // rev3 task 8a: a foreign stub is never a flow to scope on
			}
			if n.Layer == "flow" && (n.NodeKey == spec.Scope.Flow || n.Name == spec.Scope.Flow || n.QualifiedName == spec.Scope.Flow) {
				flowNode = n
				break
			}
		}
		if flowNode == nil {
			return nil, notFoundf("flow %q not found", spec.Scope.Flow)
		}
		flowTitle = flowNode.Name
		seeds[flowNode.NodeID] = true
		for i := range domEdges {
			e := &domEdges[i]
			if e.EdgeType == "REQUIRES" && e.FromNodeID == flowNode.NodeID {
				seeds[e.ToNodeID] = true // flow dependencies
			}
			if e.EdgeType == "TRIGGERS_FLOW" && e.ToNodeID == flowNode.NodeID {
				seeds[e.FromNodeID] = true // trigger endpoint
				flowTriggerEndpointID = e.FromNodeID
			}
		}
		// The endpoint's own handler (rev3 task 6): the diagram should say
		// who receives the request, not just that some endpoint triggers
		// the flow. It joins the view as a seed; its INJECTS to nodes
		// already in the view (the required providers) draw through the
		// ordinary main edge loop below — no new node gets pulled in
		// through it, only the connection to what is already there.
		if flowTriggerEndpointID != 0 {
			if handlerID, ok := exposerOf[flowTriggerEndpointID]; ok {
				seeds[handlerID] = true
				flowHandlerID = handlerID
			}
		}
	case spec.Scope.Nodes != nil:
		// Nodes PRESENT but empty ([]) is a deliberate blank canvas (the
		// dashboard "New canvas" Custom view): render an empty view instead
		// of falling back to the whole domain.
		for _, k := range spec.Scope.Nodes {
			// rev3 task 8a: a foreign stub resolves by key (nodeByKey now
			// carries it, for the boundary computation) but must not become
			// a scope seed — this store holds none of its own edges, so a
			// direct selection reports it Missing, exactly as if this store
			// had never heard of it at all.
			if n := nodeByKey[k]; n != nil && !isForeign(n.NodeID) {
				seeds[n.NodeID] = true
			} else {
				view.Missing = append(view.Missing, k)
			}
		}
	case spec.Scope.Service != "":
		// flattenIdent: lowercase alnum-only comparison form.
		flattenIdent := func(s string) string {
			var b strings.Builder
			for _, r := range strings.ToLower(s) {
				if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
					b.WriteRune(r)
				}
			}
			return b.String()
		}
		// Tolerant matching: users address services by dir name ("scoreboard-api")
		// while the node may carry the assembly name ("ScoreboardApi") — fall back
		// to flattened (lowercase alnum) comparison.
		want := flattenIdent(spec.Scope.Service)
		var svc *store.NodeRow
		for _, n := range nodeByID {
			if isForeign(n.NodeID) {
				continue // rev3 task 8a: a foreign stub's own components were never loaded
			}
			if n.Layer != "service" || n.NodeType != "service" {
				continue
			}
			if n.NodeKey == spec.Scope.Service || n.Name == spec.Scope.Service ||
				flattenIdent(n.Name) == want {
				svc = n
				break
			}
		}
		if svc == nil {
			return nil, notFoundf("service %q not found", spec.Scope.Service)
		}
		scopedService = svc
		seeds[svc.NodeID] = true
		for nid, owner := range owned {
			if owner.NodeID == svc.NodeID {
				seeds[nid] = true
			}
		}
	default: // whole domain
		for id := range nodeByID {
			if isForeign(id) {
				continue // rev3 task 8a: boundary material only, never a scope member
			}
			seeds[id] = true
		}
	}

	// ---- c. expand: BFS over dependency edges ----
	inView := make(map[int64]bool, len(seeds))
	for id := range seeds {
		inView[id] = true
	}
	// pathPairs holds the unordered consecutive node-id pairs of the found
	// path: in path mode only edges along the path are rendered.
	var pathPairs map[[2]int64]bool
	// pathServiceOf frames a path's end node with the service the caller
	// named (see the path block below).
	pathServiceOf := make(map[int64]string)
	// pathPos maps a path node id to its position in request order
	// (scope.nodes[0]=0 … scope.nodes[1]=len-1). pathBackward flags a
	// rendered path edge whose final direction (after the CONSUMES_TOPIC/
	// EXPOSES_ENDPOINT reorientations below) points from a later position
	// back to an earlier one — direction honesty (task 1, rev 2 follow-up).
	pathPos := make(map[int64]int)
	pathBackward := false
	if pathMode {
		var allow map[string]bool
		if spec.Expand != nil {
			allow = expandEdgeKinds(spec.Expand.Edges)
		}
		a := localByKey(spec.Scope.Nodes[0])
		b := localByKey(spec.Scope.Nodes[1])
		if a != nil && b != nil {
			// A service named as a path endpoint means "anything that
			// service owns": services have no dependency edges of their own,
			// their components do. The path lands on a component and the
			// service frames it, so the reader still sees where it ended.
			endpointSet := func(n *store.NodeRow) map[int64]bool {
				set := map[int64]bool{n.NodeID: true}
				if n.Layer == "service" && n.NodeType == "service" {
					for id, svc := range owned {
						if svc.NodeID == n.NodeID && nodeByID[id] != nil {
							set[id] = true
						}
					}
				}
				return set
			}
			order, pairs := shortestPathSets(endpointSet(a), endpointSet(b), domEdges, nodeByID, allow)
			for i, id := range order {
				inView[id] = true
				view.Trace = append(view.Trace, nodeByID[id].NodeKey)
				pathPos[id] = i
			}
			pathPairs = pairs
			if len(order) > 0 {
				for _, svc := range []*store.NodeRow{a, b} {
					if svc.Layer != "service" || svc.NodeType != "service" {
						continue
					}
					landed := false
					for _, id := range order {
						if id != svc.NodeID && owned[id] != nil && owned[id].NodeID == svc.NodeID {
							pathServiceOf[id] = svc.NodeKey
							landed = true
						}
					}
					if landed {
						delete(inView, svc.NodeID) // the service is the frame, not a card
					}
				}
			}
		}
		// No path (or unresolved seed): the view holds just the seeds with an
		// empty Trace — deliberately not an error.
	} else if ex := spec.Expand; ex != nil && ex.Depth > 0 {
		allow := expandEdgeKinds(ex.Edges)
		dir := ex.Direction
		if dir == "" {
			dir = "out"
		}
		frontier := seeds
		for d := 0; d < ex.Depth && len(frontier) > 0; d++ {
			next := make(map[int64]bool)
			for i := range domEdges {
				e := &domEdges[i]
				if hierarchyKinds[e.EdgeType] {
					continue // hierarchy is never traversed as a dependency
				}
				if allow != nil && !allow[e.EdgeType] {
					continue
				}
				// rev3 task 8a: deps/impact BFS must not step INTO a foreign
				// neighbour — it stays boundary material (an "out"/"in"
				// entry below), never a node the expansion continues from.
				if (dir == "out" || dir == "both") && frontier[e.FromNodeID] && !inView[e.ToNodeID] && !isForeign(e.ToNodeID) {
					next[e.ToNodeID] = true
				}
				if (dir == "in" || dir == "both") && frontier[e.ToNodeID] && !inView[e.FromNodeID] && !isForeign(e.FromNodeID) {
					next[e.FromNodeID] = true
				}
			}
			for id := range next {
				inView[id] = true
			}
			frontier = next
		}
	}

	// ---- d. filter: node predicates (before grouping, design §5.4) ----
	f := spec.Filter
	nodePasses := func(n *store.NodeRow) bool {
		if f == nil {
			return true
		}
		if len(f.Layers) > 0 {
			ok := false
			for _, l := range f.Layers {
				if n.Layer == l {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
		for _, t := range f.ExcludeTypes {
			if n.NodeType == t {
				return false
			}
		}
		if f.MinConfidence > 0 && n.Confidence < f.MinConfidence {
			return false
		}
		if f.Name != "" && !globMatch(f.Name, n.Name) {
			return false
		}
		return true
	}
	// Bypass selectors (filter.bypass_types / filter.bypass_layers): matching
	// nodes are removed-with-bypass — hidden, but the connectivity pass below
	// routes around exactly these. The check runs BEFORE the plain filters so
	// a bypassed type keeps via semantics even when its layer is filtered out.
	bypassTypes := make(map[string]bool)
	bypassLayers := make(map[string]bool)
	if f != nil {
		for _, t := range f.BypassTypes {
			bypassTypes[t] = true
		}
		for _, l := range f.BypassLayers {
			bypassLayers[l] = true
		}
	}
	// callerKeep: sources of filter.callers edges whose target passes the
	// node filters (the API lens's "who calls this endpoint"). Computed
	// before the filter loop so the caller survives its own layer's absence.
	callerKeep := make(map[int64]bool)
	if f != nil && len(f.Callers) > 0 {
		callerKinds := make(map[string]bool, len(f.Callers))
		for _, k := range f.Callers {
			callerKinds[k] = true
		}
		for i := range domEdges {
			e := &domEdges[i]
			if !callerKinds[e.EdgeType] || !inView[e.FromNodeID] || !inView[e.ToNodeID] {
				continue
			}
			if tn := nodeByID[e.ToNodeID]; tn != nil && nodePasses(tn) {
				callerKeep[e.FromNodeID] = true
			}
		}
	}
	// removedBypass: nodes cut by the bypass selectors. Nodes cut by the
	// plain filters (nodePasses) are simply dropped — they sever paths.
	removedBypass := make(map[int64]bool)
	// filteredOut accounts for what the view's own filters removed (layers,
	// exclude_types, name, min_confidence, bypass): those nodes are not
	// VNodes, so the hidden summary is the only place they are named.
	// Aggregated once frames are known: a service cut by filter.layers
	// that comes back as the FRAME of its endpoints (the API lens) is not
	// hidden, it is the frame.
	filteredIDs := make(map[int64]string) // node id → reason
	for id := range inView {
		n := nodeByID[id]
		if spec.Layout.Preset != "c1" && isDeclaredProductNode(n) {
			continue // stays a VNode so applyDeclaredProductRule can say "declared"
		}
		if bypassTypes[n.NodeType] || bypassLayers[n.Layer] {
			removedBypass[id] = true
			delete(inView, id)
			filteredIDs[id] = "filter:bypass"
			continue
		}
		if !nodePasses(n) && !callerKeep[id] {
			delete(inView, id)
			filteredIDs[id] = "filter:" + filterReason(f, n)
		}
	}
	// The scope of the fact-quality count: what the layer/type filters leave,
	// before endpoints are absorbed into their exposer and before any hide
	// rule, fold or budget.
	qualityScope := make(map[int64]bool, len(inView))
	for id := range inView {
		qualityScope[id] = true
	}

	// Pinned keys (palette drops onto an existing view) join the view
	// unconditionally: they bypass node filters and endpoint absorption and
	// always render as VNodes.
	pinned := make(map[int64]bool)
	// rev3 fix F7: a pinned key that resolves to a foreign node (below)
	// is never promoted into scope membership, but it may already be
	// drawn elsewhere in this same view (a c1/c2/c3 boundary-neighbour
	// card, task 8a) — that is a harmless no-op, not an unresolved key.
	// Foreign-neighbour drawing happens well after this loop, so the
	// Missing decision for these is deferred to the end, once view.Nodes
	// is final.
	var pinForeignCandidates []string
	for _, k := range spec.Pin {
		// rev3 task 8a: pinning a foreign neighbour's key must not promote
		// it into a full scope member either (localByKey, same as a path
		// endpoint above) — a foreign neighbour never becomes pinned/
		// inView through this loop.
		n := localByKey(k)
		if n == nil {
			if fn := nodeByKey[k]; fn != nil && isForeign(fn.NodeID) {
				pinForeignCandidates = append(pinForeignCandidates, k)
				continue
			}
			view.Missing = append(view.Missing, k)
			continue
		}
		pinned[n.NodeID] = true
		inView[n.NodeID] = true
		delete(removedBypass, n.NodeID)
	}
	// Hand-selected nodes of a custom view (scope.nodes without expand) are
	// focus nodes too: dropping an entity must show its links — the selected
	// node gets the same neighborhood materialization and absorption bypass
	// as a pin. Expand-driven views (deps/impact/path) stay untouched: their
	// neighborhood IS the expansion.
	if len(spec.Scope.Nodes) > 0 && spec.Expand == nil {
		for id := range seeds {
			pinned[id] = true
		}
	}

	edgeKindAllow := map[string]bool(nil)
	if f != nil {
		edgeKindAllow = expandEdgeKinds(f.EdgeKinds)
	}
	unstatedTopics := map[int64]bool{}
	excludedTypes := map[string]bool{}
	if f != nil {
		for _, t := range f.ExcludeTypes {
			excludedTypes[t] = true
		}
	}
	pinnedOnly := map[string]bool{}
	if f != nil {
		for _, t := range f.PinnedOnly {
			pinnedOnly[t] = true
		}
	}
	// named: the view pins the node itself or the service that owns it.
	named := func(id int64) bool {
		svc := owned[id]
		return pinned[id] || (svc != nil && pinned[svc.NodeID])
	}
	// unnamed edges are left out even where a pinned node brings its edges.
	unnamed := func(e *store.EdgeRow) bool {
		return pinnedOnly[e.EdgeType] && !(named(e.FromNodeID) && named(e.ToNodeID))
	}
	edgePasses := func(e *store.EdgeRow) bool {
		if f == nil {
			return true
		}
		if unnamed(e) {
			return false
		}
		if edgeKindAllow != nil && !edgeKindAllow[e.EdgeType] {
			return false
		}
		if len(f.Transports) > 0 {
			tr := edgeTransport(e, nodeByID)
			if tr == "" {
				// A topic that states no transport is kept under any transport
				// filter (dropping it would be a silent empty view); the view
				// says so in a note.
				if tn := topicEnd(e, nodeByID); tn != nil {
					if !excludedTypes[tn.NodeType] && nodePasses(tn) {
						unstatedTopics[tn.NodeID] = true // the view could draw it
					}
					return true
				}
			}
			if !transportMatches(f.Transports, tr) {
				return false
			}
		}
		return true
	}

	// Absorbed endpoints: an endpoint whose exposing component is in view is
	// rendered as an Endpoint pill on that component (never a VNode); edges
	// touching it are retargeted to the exposer. Path mode skips absorption:
	// every Trace node must render as a real VNode.
	attached := make(map[int64]int64) // endpoint id → exposer id (in view)
	if !pathMode {
		for epID, exID := range exposerOf {
			if pinned[epID] {
				continue // pinned endpoints render as real VNodes, never pills
			}
			if flowScoped && exID == flowHandlerID {
				// rev3 task 6: the flow's own handler joined the view to
				// draw one hop (its trigger endpoint, "handled by"), the
				// same exception a path view makes for its Trace nodes —
				// scoped here to just this one component instead of the
				// whole view. Absorbing the handler's OTHER endpoints as
				// pills would retarget THEIR edges onto it too, pulling in
				// unrelated callers as this flow's boundary; none of them
				// were in view before the handler was added, so leaving
				// them unattached leaves them exactly that untouched.
				continue
			}
			if inView[exID] {
				attached[epID] = exID
				delete(inView, epID)
			}
		}
	}
	retarget := func(id int64) int64 {
		if ex, ok := attached[id]; ok {
			return ex
		}
		return id
	}

	// ---- broker frames ----
	// A topic lives inside its broker (C2 canon). Membership comes from a
	// BELONGS_TO edge when the graph has one; otherwise from the topic's
	// transport matching a broker by name/type; otherwise, with exactly one
	// declared broker, that broker — inferred, and the frame says so.
	// Membership is computed for every grouping (C1 needs it to tell a
	// broker that carries topics from one nobody uses); only service
	// grouping turns the broker into a frame.
	topicClass := topicChannelClasses(domEdges, nodeByID)
	brokerOf := make(map[int64]int64)     // topic id → broker id
	brokerBasis := make(map[int64]string) // broker id → basis note ("" = evidence)
	{
		var brokers []*store.NodeRow
		for id := range inView {
			if n := nodeByID[id]; n.Layer == "infra" && (n.NodeType == "broker" || n.NodeType == "queue") {
				brokers = append(brokers, n)
			}
		}
		sort.Slice(brokers, func(i, j int) bool { return brokers[i].NodeKey < brokers[j].NodeKey })
		if len(brokers) > 0 {
			// An explicit BELONGS_TO edge is evidence of membership, so it frames
			// even an unknown-class topic; only INFERRED membership is withheld
			// below (topicIDs).
			for i := range domEdges {
				e := &domEdges[i]
				if e.EdgeType != "BELONGS_TO" {
					continue
				}
				if fn, tn := nodeByID[e.FromNodeID], nodeByID[e.ToNodeID]; fn != nil && tn != nil && fn.NodeType == "topic" && tn.Layer == "infra" && inView[fn.NodeID] && inView[tn.NodeID] {
					brokerOf[fn.NodeID] = tn.NodeID
				}
			}
			// Deterministic order (sorted topic keys) so the basis note is
			// stable across builds; a frame whose topics needed the weakest
			// basis (the only declared broker) says that, not the strongest.
			topicIDs := make([]int64, 0)
			for id := range inView {
				// A channel whose class is recorded and is not "broker" has no
				// transport to be framed by; a topic with no recorded class
				// (a graph scanned before classes) keeps today's inference.
				if n := nodeByID[id]; n.NodeType == "topic" && brokerOf[id] == 0 && (topicClass[id] == "" || topicClass[id] == "broker") {
					topicIDs = append(topicIDs, id)
				}
			}
			sort.Slice(topicIDs, func(i, j int) bool { return nodeByID[topicIDs[i]].NodeKey < nodeByID[topicIDs[j]].NodeKey })
			basisRank := map[string]int{"transport matches broker": 1, "only declared broker": 2}
			setBasis := func(bid int64, basis string) {
				if basisRank[basis] > basisRank[brokerBasis[bid]] {
					brokerBasis[bid] = basis
				}
			}
			for _, id := range topicIDs {
				n := nodeByID[id]
				// Only a DECLARED transport (metadata) can claim a match;
				// topicTransport's "kafka" default is a guess and must not
				// pass for one — with two brokers it would file every
				// unannotated topic under Kafka and call it evidence.
				if tr, declared := declaredTransport(*n); declared {
					tr = strings.ToLower(tr)
					for _, b := range brokers {
						bn := strings.ToLower(b.Name)
						if strings.Contains(bn, tr) || (tr == "queue" && b.NodeType == "queue") {
							brokerOf[id] = b.NodeID
							setBasis(b.NodeID, "transport matches broker")
							break
						}
					}
				}
				if brokerOf[id] == 0 && len(brokers) == 1 {
					brokerOf[id] = brokers[0].NodeID
					setBasis(brokers[0].NodeID, "only declared broker")
				}
			}
		}
	}
	frameGroups := make(map[string]bool) // group keys rendered as frames even when collapsed
	if groupBy == "service" {
		for _, bid := range brokerOf {
			frameGroups[nodeByID[bid].NodeKey] = true
		}
	} else {
		brokerBasis = make(map[int64]string) // no frames, no basis notes
	}

	// ---- e. group assignment ----
	// Pinned service spotlight (carve-out): when grouping by domain (C1) a
	// pinned service node must not dissolve into the domain box as an orphan
	// card — it is carved out as its OWN group frame (like the C2 frame for
	// that one service): its owned code nodes leave the domain box and join
	// the carved VGroup, so edges lift naturally between the carved service
	// group, the box, topics absorbed in the box, infra and externals. The
	// domain box stats shrink accordingly.
	carvedService := make(map[int64]bool)
	if groupBy == "domain" {
		for id := range pinned {
			if !inView[id] {
				continue
			}
			if n := nodeByID[id]; n != nil && n.Layer == "service" && n.NodeType == "service" {
				carvedService[id] = true
			}
		}
	}
	// structuralKind: "group" → the node IS a grouping frame (VGroup, never a
	// VNode); "hidden" → suppressed (e.g. the service node itself when
	// grouping by module: it is the scope boundary, not a component).
	structuralKind := func(n *store.NodeRow) string {
		isSvc := n.Layer == "service" && n.NodeType == "service"
		switch groupBy {
		case "service":
			if isSvc || frameGroups[n.NodeKey] {
				return "group"
			}
		case "module":
			if n.NodeType == "module" {
				return "group"
			}
			if isSvc {
				return "hidden"
			}
		case "domain":
			if carvedService[n.NodeID] {
				return "group" // pinned service carved out of the domain box
			}
		}
		return ""
	}
	// moduleless: service frames that hold components the scan attached to
	// no module (C3 fallback) — the frame says so instead of passing for a
	// module.
	moduleless := make(map[string]bool)
	groupOf := func(n *store.NodeRow) string {
		switch groupBy {
		case "service":
			if bid, ok := brokerOf[n.NodeID]; ok {
				return nodeByID[bid].NodeKey
			}
			if svc := owned[n.NodeID]; svc != nil {
				return svc.NodeKey
			}
			// A data model nobody owns does not float: it sits in a frame
			// that says the owner is unknown, so the gap is visible and
			// fixable (path prefix, a USES_MODEL edge) rather than silent.
			if n.Layer == "data" {
				return unownedGroupKey
			}
		case "module":
			if mid, ok := parentModule[n.NodeID]; ok {
				if mn := nodeByID[mid]; mn != nil {
					return mn.NodeKey
				}
			}
			if svc := owned[n.NodeID]; svc != nil {
				moduleless[svc.NodeKey] = true
				return svc.NodeKey // fallback: owning service
			}
		case "layer":
			return n.Layer
		case "domain":
			// C1-style: external systems and shared infra stay outside the
			// system box; in-domain topics are internal channels — absorbed
			// into the box (they must not leak into the context diagram).
			if n.NodeType == "external_system" || n.Layer == "infra" {
				return ""
			}
			// The product model's declared product/actor nodes are not
			// part of the system; C1 draws them as the box name and cards.
			if spec.Layout.Preset == "c1" && n.Layer == "ui" && (n.NodeType == "product" || n.NodeType == "actor") {
				return ""
			}
			// Members of a carved (pinned) service join its spotlight group
			// instead of the domain box.
			if svc := owned[n.NodeID]; svc != nil && carvedService[svc.NodeID] {
				return svc.NodeKey
			}
			return domain
		}
		return ""
	}

	// Subjects of expand-driven views (the deps/impact root, path endpoints)
	// must stay visible in collapsed views — answering "deps of X" with a
	// service box that swallows X reads as the wrong answer.
	focusFree := make(map[int64]bool)
	if spec.Expand != nil {
		for id := range seeds {
			focusFree[id] = true
		}
	}
	// The subject's own service is a FRAME in collapsed expand views
	// (deps): its components stay visible around the subject — "arena.service
	// depends on jerry.client and tom.client", not "arena.service depends on
	// arena-api" — while other services still collapse to cards.
	if spec.Collapse && groupBy == "service" {
		for id := range focusFree {
			if svc := owned[id]; svc != nil {
				frameGroups[svc.NodeKey] = true
			}
		}
	}

	memberGroup := make(map[int64]string) // regular in-view nodes → group key ("" = free-standing)
	for id := range inView {
		n := nodeByID[id]
		if structuralKind(n) != "" {
			continue
		}
		g := groupOf(n)
		if g == "" {
			if sk, ok := pathServiceOf[id]; ok {
				g = sk
			}
		}
		// Pinned members stay free-standing in collapsed views: their group
		// renders as a collapsed card, so nesting the pin inside would turn
		// the card into a frame and dangle the group-keyed edges. Members of
		// a frame group stay inside it.
		if (pinned[id] || focusFree[id]) && spec.Collapse && !frameGroups[g] {
			g = ""
		}
		memberGroup[id] = g
	}

	groupsByKey := make(map[string]*VGroup)
	addGroup := func(key, name, kind string) {
		if groupsByKey[key] == nil {
			groupsByKey[key] = &VGroup{Key: key, Name: name, Kind: kind, Stats: map[string]int{}}
		}
	}
	for id := range inView {
		n := nodeByID[id]
		if structuralKind(n) == "group" {
			addGroup(n.NodeKey, n.Name, n.NodeType)
			if basis := brokerBasis[id]; basis != "" {
				groupsByKey[n.NodeKey].Inferred = true
				groupsByKey[n.NodeKey].Note = basis
			}
		}
	}
	for _, g := range memberGroup {
		if g == "" || groupsByKey[g] != nil {
			continue
		}
		if gn := nodeByKey[g]; gn != nil {
			addGroup(g, gn.Name, gn.NodeType)
		} else if g == unownedGroupKey {
			addGroup(g, "owner unknown", "unknown")
			groupsByKey[g].Note = "no service owns these"
		} else {
			addGroup(g, g, groupBy)
		}
	}
	for key := range moduleless {
		if vg := groupsByKey[key]; vg != nil && vg.Note == "" {
			vg.Note = "not in any module"
		}
	}
	type filteredKey struct{ layer, typ, reason string }
	filteredCounts := make(map[filteredKey]int)
	filteredNames := make(map[filteredKey][]string)
	for id, reason := range filteredIDs {
		n := nodeByID[id]
		if groupsByKey[n.NodeKey] != nil {
			continue // it is a frame, not a hidden node
		}
		if addressOnly[id] {
			reason = reasonAddressOnly // an address is named as one whichever filter also removes it
		}
		k := filteredKey{n.Layer, n.NodeType, reason}
		filteredCounts[k]++
		filteredNames[k] = append(filteredNames[k], n.Name)
	}
	for _, n := range retired {
		if !flowVisible && n.Layer == "flow" {
			continue
		}
		k := filteredKey{n.Layer, n.NodeType, "retired"}
		filteredCounts[k]++
		filteredNames[k] = append(filteredNames[k], n.Name)
	}
	var filteredOut []HiddenEntry
	for k, c := range filteredCounts {
		filteredOut = append(filteredOut, HiddenEntry{Layer: k.layer, Type: k.typ, Reason: k.reason, Count: c, Names: hiddenEntryNames(c, filteredNames[k])})
	}
	sort.Slice(filteredOut, func(i, j int) bool {
		if filteredOut[i].Count != filteredOut[j].Count {
			return filteredOut[i].Count > filteredOut[j].Count
		}
		if filteredOut[i].Layer != filteredOut[j].Layer {
			return filteredOut[i].Layer < filteredOut[j].Layer
		}
		return filteredOut[i].Type < filteredOut[j].Type
	})

	// Frame stats (groupStatsFor) run later, right before the "empty
	// services" check (rev3 task 6c) — after isolated-infra/private-topic
	// hiding below decide which members this view actually draws, so a
	// broker's "N topics" counts only the topics this view shows, not
	// every topic the graph still knows about.

	// repKey: the rendered endpoint of a collapsed edge — group key for
	// grouped members and for group nodes themselves, node key otherwise.
	repKey := func(id int64) string {
		n := nodeByID[id]
		if pinned[id] || focusFree[id] {
			return n.NodeKey // pinned/focus nodes always render themselves
		}
		if structuralKind(n) == "group" {
			return n.NodeKey
		}
		if g := memberGroup[id]; g != "" && !frameGroups[g] {
			return g
		}
		return n.NodeKey
	}

	// foreignTwinService (rev3 task 8a): the twin rule's cross-domain
	// counterpart. A same-domain endpoint's owning service comes from
	// exposerOf/owned; a foreign endpoint carries neither (this store
	// never scanned its owner's EXPOSES_ENDPOINT edge) — the substitute
	// signal is the SAME caller's own CALLS_SERVICE into the endpoint's
	// OWN domain. Recorded only when exactly one such foreign service
	// exists for that (caller, domain) pair: two candidates mean the
	// graph does not say which one owns the endpoint, and guessing would
	// draw a lift the graph does not back — the honest fallback (used
	// below, and in the boundary switch) is to leave the endpoint its own
	// dimmed card instead.
	callerForeignSvc := make(map[int64]map[string]int64)   // caller id -> domain -> service id
	foreignSvcAmbiguous := make(map[int64]map[string]bool) // caller id -> domain -> too many candidates
	for i := range domEdges {
		e := &domEdges[i]
		if e.EdgeType != "CALLS_SERVICE" {
			continue
		}
		fn, ok := foreignByID[e.ToNodeID]
		if !ok || fn.Layer != "service" || fn.NodeType != "service" {
			continue
		}
		if foreignSvcAmbiguous[e.FromNodeID][fn.DomainKey] {
			continue
		}
		byDomain := callerForeignSvc[e.FromNodeID]
		if byDomain == nil {
			byDomain = make(map[string]int64)
			callerForeignSvc[e.FromNodeID] = byDomain
		}
		if existing, seen := byDomain[fn.DomainKey]; seen {
			if existing != e.ToNodeID {
				delete(byDomain, fn.DomainKey)
				if foreignSvcAmbiguous[e.FromNodeID] == nil {
					foreignSvcAmbiguous[e.FromNodeID] = make(map[string]bool)
				}
				foreignSvcAmbiguous[e.FromNodeID][fn.DomainKey] = true
			}
			continue
		}
		byDomain[fn.DomainKey] = e.ToNodeID
	}
	foreignTwinService := func(callerID int64, domainKey string) (int64, bool) {
		id, ok := callerForeignSvc[callerID][domainKey]
		return id, ok
	}

	// twinnedCall records, for every active CALLS_ENDPOINT edge, the
	// (caller node id, callee service id) pair its resolution already
	// covers — the caller's component-level CALLS_SERVICE edge to that
	// SAME service (if the graph also has one) is the coarse half of this
	// already-resolved conversation, not a second, unresolved call (rev3
	// task 2, fix round 1). Endpoint ownership reuses `owned`, the same
	// map the rest of BuildView uses to frame endpoints by their exposing
	// service.
	twinnedCall := make(map[[2]int64]bool) // (caller node id, callee service id)
	for i := range domEdges {
		e := &domEdges[i]
		if e.EdgeType != "CALLS_ENDPOINT" {
			continue
		}
		if svc := owned[e.ToNodeID]; svc != nil {
			twinnedCall[[2]int64{e.FromNodeID, svc.NodeID}] = true
			continue
		}
		// rev3 task 8a: same idea, cross-domain — see foreignTwinService.
		if fn, ok := foreignByID[e.ToNodeID]; ok {
			if svcID, ok := foreignTwinService(e.FromNodeID, fn.DomainKey); ok {
				twinnedCall[[2]int64{e.FromNodeID, svcID}] = true
			}
		}
	}
	// callsServiceCovered reports whether a CALLS_SERVICE edge is that
	// coarse twin: CALLS_SERVICE always targets a service node directly,
	// so e.ToNodeID IS the callee service's id already.
	callsServiceCovered := func(e *store.EdgeRow) bool {
		return e.EdgeType == "CALLS_SERVICE" && twinnedCall[[2]int64{e.FromNodeID, e.ToNodeID}]
	}

	// addProv folds one component edge into an arrow, one part per call: a
	// covered CALLS_SERVICE twin joins the part of the CALLS_ENDPOINT call it
	// covers instead of being a part of its own.
	addProv := func(ve *VEdge, e *store.EdgeRow) {
		pk := partKey{}
		switch {
		case callsServiceCovered(e):
			pk = partKey{key: [2]int64{e.FromNodeID, e.ToNodeID}, keyed: true, covered: true}
		case e.EdgeType == "CALLS_ENDPOINT":
			if svc := owned[e.ToNodeID]; svc != nil {
				pk = partKey{key: [2]int64{e.FromNodeID, svc.NodeID}, keyed: true}
			} else if fn, ok := foreignByID[e.ToNodeID]; ok {
				if svcID, ok := foreignTwinService(e.FromNodeID, fn.DomainKey); ok {
					pk = partKey{key: [2]int64{e.FromNodeID, svcID}, keyed: true}
				}
			}
		}
		addEdgeProvenance(ve, e, edgeSum[e.EdgeID], edgeProof[e.EdgeID], pk)
	}

	// isPrivateTopic (rev3 task 3, tightened by task 8a; shared by the
	// boundary pass below — fix F2 — and the c2 node-hiding pass further
	// down, which used to compute this inline just for itself): a topic
	// whose every publisher AND every consumer (PUBLISHES_TOPIC/
	// CONSUMES_TOPIC source, checked over the WHOLE graph via domEdges,
	// not just this view) resolves to one same service is that service
	// talking to itself, not a real conversation. Requires at least one
	// publisher AND at least one consumer — a topic with only one side
	// known is a one-sided event, not a self-conversation. A foreign
	// topic (task 8a) is never private: this domain only ever sees ONE
	// crossing edge for it, never its other side.
	isPrivateTopic := func(topicID int64) bool {
		if isForeign(topicID) {
			return false
		}
		var only *store.NodeRow
		hasPub, hasSub, consistent := false, false, true
		for j := range domEdges {
			e := &domEdges[j]
			if e.ToNodeID != topicID || (e.EdgeType != "PUBLISHES_TOPIC" && e.EdgeType != "CONSUMES_TOPIC") {
				continue
			}
			if e.EdgeType == "PUBLISHES_TOPIC" {
				hasPub = true
			} else {
				hasSub = true
			}
			if !consistent {
				continue // already know; keep scanning only to finish hasPub/hasSub
			}
			svc := owned[e.FromNodeID]
			if svc == nil {
				if fn := nodeByID[e.FromNodeID]; fn != nil && fn.Layer == "service" && fn.NodeType == "service" {
					svc = fn
				}
			}
			if svc == nil {
				consistent = false
				continue
			}
			if only == nil {
				only = svc
			} else if svc.NodeID != only.NodeID {
				consistent = false
			}
		}
		return hasPub && hasSub && consistent && only != nil
	}

	// requiresReduced (rev3 task 6): a flow's "requires" arrow from the use
	// case to X is redundant when X is reachable from another of that same
	// use case's REQUIRES targets by one or more DRAWN INJECTS hops (both
	// endpoints in view) — the dependency already reads through that
	// chain, so the direct arrow would just repeat it (transitive
	// reduction). Computed once over every flow node in domEdges, not just
	// a single scope.flow, so it behaves the same under any flow-visible
	// view. Skipped arrows are not silently dropped: their names (sorted,
	// deduped) become a View.Notes entry below (rev3 fix F1) so every
	// surface — not just RenderText — says so.
	requiresReduced := make(map[[2]int64]bool) // (use case id, target id)
	if flowVisible {
		reqTargets := make(map[int64][]int64) // use case id -> its REQUIRES targets
		for i := range domEdges {
			e := &domEdges[i]
			if e.EdgeType == "REQUIRES" {
				reqTargets[e.FromNodeID] = append(reqTargets[e.FromNodeID], e.ToNodeID)
			}
		}
		injAdjView := make(map[int64][]int64) // in-view INJECTS adjacency
		for i := range domEdges {
			e := &domEdges[i]
			if e.EdgeType == "INJECTS" && inView[e.FromNodeID] && inView[e.ToNodeID] {
				injAdjView[e.FromNodeID] = append(injAdjView[e.FromNodeID], e.ToNodeID)
			}
		}
		reducedNames := make(map[string]bool)
		for ucID, targets := range reqTargets {
			reqSet := make(map[int64]bool, len(targets))
			for _, t := range targets {
				reqSet[t] = true
			}
			for _, y := range targets {
				// BFS from y (one of the use case's own required nodes)
				// over drawn INJECTS: everything reachable this way is
				// "already said" once y itself is drawn as a requirement.
				seen := map[int64]bool{y: true}
				queue := []int64{y}
				for len(queue) > 0 {
					cur := queue[0]
					queue = queue[1:]
					for _, nxt := range injAdjView[cur] {
						if seen[nxt] {
							continue
						}
						seen[nxt] = true
						queue = append(queue, nxt)
					}
				}
				for x := range seen {
					if x == y || !reqSet[x] {
						continue // only redundant when X is ALSO a direct requirement
					}
					requiresReduced[[2]int64{ucID, x}] = true
					if xn := nodeByID[x]; xn != nil {
						reducedNames[xn.Name] = true
					}
				}
			}
		}
		if len(reducedNames) > 0 {
			names := make([]string, 0, len(reducedNames))
			for name := range reducedNames {
				names = append(names, name)
			}
			sort.Strings(names)
			view.Notes = append(view.Notes, fmt.Sprintf("also requires (reached via injects): %s", strings.Join(names, ", ")))
		}
	}

	// ---- f. edges (+ collapse) and g. boundary ----
	type edgeKeyT struct{ from, to, kind, transport string }
	edgeAcc := make(map[edgeKeyT]*VEdge)
	var edgeOrder []edgeKeyT

	type outKeyT struct{ toName, kind, dom string }
	type inKeyT struct{ fromName, kind, dom string }
	outSeen := make(map[outKeyT]bool)
	inSeen := make(map[inKeyT]bool)
	var bOut []BoundaryOut
	var bIn []BoundaryIn

	// addOut/addIn take the boundary entity's own domain (rev3 task 8a):
	// "" for an ordinary same-domain crossing, the foreign neighbour's
	// DomainKey when the other end is one (domOf below resolves it). The
	// domain rides along in the dedupe key too, so a same-named entity in
	// two different foreign domains is never folded into one entry.
	addOut := func(toName, toKind, via, kind, dom string) {
		k := outKeyT{toName, kind, dom}
		if outSeen[k] {
			return
		}
		outSeen[k] = true
		bOut = append(bOut, BoundaryOut{ToName: toName, ToKind: toKind, Via: via, Kind: kind, Domain: dom})
	}
	addIn := func(fromName, kind, dom string) {
		k := inKeyT{fromName, kind, dom}
		if inSeen[k] {
			return
		}
		inSeen[k] = true
		bIn = append(bIn, BoundaryIn{FromName: fromName, Kind: kind, Domain: dom})
	}
	// domOf reports a node's own domain when it is a foreign neighbour
	// (rev3 task 8a), else "" — the argument to every addOut/addIn call
	// below is domOf of whichever side is the BOUNDARY entity (never the
	// in-view side, which is always this view's own domain).
	domOf := func(n *store.NodeRow) string {
		if n != nil && isForeign(n.NodeID) {
			return n.DomainKey
		}
		return ""
	}

	// explicitlyRemoved: the user explicitly removed this node type via
	// exclude_types ("hidden") or the bypass selectors ("via"). Such nodes
	// must not resurface as materialized boundary/pin neighbors — unlike
	// layer-absence, which is level semantics (pins still bring that
	// context as dimmed nodes).
	explicitlyRemoved := func(n *store.NodeRow) bool {
		if n == nil {
			return false
		}
		if bypassTypes[n.NodeType] || bypassLayers[n.Layer] {
			return true
		}
		if f != nil {
			for _, t := range f.ExcludeTypes {
				if n.NodeType == t {
					return true
				}
			}
		}
		return false
	}

	// Service-scoped views (C3) materialize the 1-hop targets of
	// boundary-crossing edges as Boundary VNodes + connecting VEdges, so
	// components whose only edges leave the scope stay visibly connected.
	matBoundary := spec.Scope.Service != "" && !pathMode
	boundaryIDs := make(map[int64]bool)
	renderedKey := func(id int64) string {
		if spec.Collapse {
			return repKey(id)
		}
		return nodeByID[id].NodeKey
	}
	// kind: usually e.EdgeType; CALLS_ENDPOINT targets are lifted to their
	// owning service, so those edges pass CALLS_SERVICE and dedupe with the
	// parallel direct CALLS_SERVICE edge (weight accumulates instead).
	boundaryHandled := make(map[string]bool) // edge keys already rendered as boundary edges
	addBoundaryEdge := func(inViewID int64, bn *store.NodeRow, e *store.EdgeRow, kind string, incoming bool) {
		if !matBoundary || bn == nil || inView[bn.NodeID] || explicitlyRemoved(bn) {
			return
		}
		boundaryHandled[e.EdgeKey] = true
		boundaryIDs[bn.NodeID] = true
		fromKey, toKey := renderedKey(inViewID), bn.NodeKey
		if incoming {
			fromKey, toKey = bn.NodeKey, renderedKey(inViewID)
		}
		k := edgeKeyT{fromKey, toKey, kind, edgeTransport(e, nodeByID)}
		ve := edgeAcc[k]
		if ve == nil {
			ve = &VEdge{From: fromKey, To: toKey, Kind: kind, Transport: k.transport}
			edgeAcc[k] = ve
			edgeOrder = append(edgeOrder, k)
		}
		// A covered CALLS_SERVICE (fix round 1) still counts as evidence
		// for this boundary arrow, it just does not inflate the call count
		// a resolved CALLS_ENDPOINT boundary entry already carries.
		if !callsServiceCovered(e) {
			ve.Weight++
		}
		addProv(ve, e)
		ve.CollapsedFrom = append(ve.CollapsedFrom, e.EdgeKey)
	}

	for i := range domEdges {
		e := &domEdges[i]
		if hierarchyKinds[e.EdgeType] {
			// EXPOSES_ENDPOINT is decoration (an endpoint pill) everywhere
			// except a path view, where the hop lying ON the found path is
			// how a request reaches its handler (task 1); the pathPairs
			// check in the fIn&&tIn case below still limits it to that one
			// hop. A flow view draws the same one hop for its own trigger
			// endpoint (rev3 task 6) — flowHandlerID/flowTriggerEndpointID
			// pin it to that exact pair, so no other EXPOSES_ENDPOINT edge
			// rides along. CONTAINS has no such exception.
			exposesOnPath := pathMode && e.EdgeType == "EXPOSES_ENDPOINT"
			exposesOnFlow := flowScoped && e.EdgeType == "EXPOSES_ENDPOINT" &&
				e.FromNodeID == flowHandlerID && e.ToNodeID == flowTriggerEndpointID
			if !exposesOnPath && !exposesOnFlow {
				continue // hierarchy is decoration (groups + pills), never an arrow
			}
		}
		if flowKinds[e.EdgeType] && !flowVisible {
			continue
		}
		fid := retarget(e.FromNodeID)
		tid := retarget(e.ToNodeID)
		// Pinned nodes bring ALL their edges: edge-level filters don't apply
		// to edges touching an in-view pinned node.
		pinTouch := (pinned[fid] && inView[fid]) || (pinned[tid] && inView[tid])
		if unnamed(e) || (!edgePasses(e) && !pinTouch) {
			continue
		}
		fIn := inView[fid]
		tIn := inView[tid]

		switch {
		case fIn && tIn:
			if fid == tid {
				continue // e.g. a controller calling its own endpoint
			}
			if pathMode {
				a, b := fid, tid
				if a > b {
					a, b = b, a
				}
				if !pathPairs[[2]int64{a, b}] {
					continue // only edges along the found path are rendered
				}
			}
			var fromKey, toKey string
			if spec.Collapse {
				fromKey, toKey = repKey(fid), repKey(tid)
				if fromKey == toKey {
					continue // intra-group edges hidden when collapsed (§5.2)
				}
			} else {
				fromKey, toKey = nodeByID[fid].NodeKey, nodeByID[tid].NodeKey
			}
			kind := e.EdgeType
			if kind == "REQUIRES" && requiresReduced[[2]int64{e.FromNodeID, e.ToNodeID}] {
				continue // rev3 task 6: redundant with a drawn INJECTS chain from another required node
			}
			// One arrow per conversation: a call to another service's
			// endpoint, lifted to that service's group, IS a service call
			// at container altitude — it merges with the parallel
			// CALLS_SERVICE arrow (weight accumulates, collapsed_from keeps
			// both edge kinds for drill-in).
			if kind == "CALLS_ENDPOINT" && spec.Collapse {
				if g := groupsByKey[toKey]; g != nil && g.Kind == "service" {
					kind = "CALLS_SERVICE"
				}
			}
			// Message/request direction: the graph stores CONSUMES_TOPIC as
			// consumer → topic (a dependency) and EXPOSES_ENDPOINT as
			// handler → endpoint (a hierarchy/pill edge); the diagram draws
			// both the way they actually travel instead — topic →
			// consumer, endpoint → handler, "handled by" (task 1) — so
			// publisher → topic → consumer, and endpoint → handler → …,
			// each read in one direction. Dependency questions (deps/
			// impact) keep the CONSUMES_TOPIC dependency direction: every
			// arrow there means "depends on", and the subject stays where
			// the layout puts it. EXPOSES_ENDPOINT only ever reaches here
			// on a path view (the hierarchy check above), so it always
			// flips. dirFrom/dirTo track the same flip in id space so
			// direction honesty (below) can compare against request order.
			dirFrom, dirTo := fid, tid
			var label string
			switch {
			case kind == "CONSUMES_TOPIC" && flowDirection:
				fromKey, toKey = toKey, fromKey
				dirFrom, dirTo = dirTo, dirFrom
			case kind == "EXPOSES_ENDPOINT":
				fromKey, toKey = toKey, fromKey
				dirFrom, dirTo = dirTo, dirFrom
				label = "handled by"
			}
			// Direction honesty (task 1, rev 2 follow-up): a path edge
			// whose final direction points from a later request-order
			// position back to an earlier one means the diagram cannot
			// draw this path as one honest A → B arrow.
			if pathMode {
				if p1, ok1 := pathPos[dirFrom]; ok1 {
					if p2, ok2 := pathPos[dirTo]; ok2 && p1 > p2 {
						pathBackward = true
					}
				}
			}
			k := edgeKeyT{fromKey, toKey, kind, edgeTransport(e, nodeByID)}
			ve := edgeAcc[k]
			if ve == nil {
				ve = &VEdge{From: fromKey, To: toKey, Kind: kind, Label: label, Transport: k.transport, Weight: 0}
				edgeAcc[k] = ve
				edgeOrder = append(edgeOrder, k)
			}
			// A CALLS_SERVICE edge that twins a resolved CALLS_ENDPOINT
			// call by the SAME caller node (fix round 1) is the coarse
			// half of that one call, already counted when the lifted
			// CALLS_ENDPOINT edge merged into this same arrow above — it
			// still rides along as evidence, just not as a second call.
			if !callsServiceCovered(e) {
				ve.Weight++
			}
			addProv(ve, e)
			// Component edge keys ride along in every view (not only
			// collapsed ones): an arrow is inspectable — "why does this
			// exist" resolves to graph edges and their evidence.
			ve.CollapsedFrom = append(ve.CollapsedFrom, e.EdgeKey)

		case fIn && !tIn:
			if pathMode {
				continue // a path view has no boundary entries
			}
			if (spec.Layout.Preset == "c2" || spec.Layout.Preset == "services") &&
				(e.EdgeType == "PUBLISHES_TOPIC" || e.EdgeType == "CONSUMES_TOPIC") &&
				isPrivateTopic(e.ToNodeID) {
				// rev3 fix F2: on c2 this never fires (the topic is drawn
				// in-view, so both sides are fIn&&tIn, not a boundary
				// crossing at all) — on services (which never draws topic
				// nodes) it does, and without this check a service's own
				// private topic would read as a real crossing.
				continue
			}
			// Outgoing boundary (same semantics as legacy C3 / Selection).
			fromNode := nodeByID[fid]
			toNode := nodeByID[e.ToNodeID]
			if fromNode == nil || toNode == nil {
				continue
			}
			switch e.EdgeType {
			case "CALLS_SERVICE":
				if toNode.NodeType == "external_system" {
					addOut(toNode.Name, "external_system", fromNode.Name, "http", domOf(toNode))
					addBoundaryEdge(fid, toNode, e, e.EdgeType, false)
				} else if toNode.Layer == "service" && toNode.NodeType == "service" {
					addOut(toNode.Name, "service", fromNode.Name, "http", domOf(toNode))
					addBoundaryEdge(fid, toNode, e, e.EdgeType, false)
				}
			case "CALLS_ENDPOINT":
				// Lift the called endpoint to its owning service so the
				// boundary entry dedupes with the parallel CALLS_SERVICE.
				if exID, ok := exposerOf[e.ToNodeID]; ok {
					if svc := owned[exID]; svc != nil {
						addOut(svc.Name, "service", fromNode.Name, "http", domOf(svc))
						addBoundaryEdge(fid, svc, e, "CALLS_SERVICE", false)
					}
				} else if fn := foreignByID[e.ToNodeID]; fn != nil {
					// rev3 task 8a: a foreign endpoint has no local
					// EXPOSES_ENDPOINT to resolve its owner through
					// exposerOf — lift it to its twin service when the SAME
					// caller also calls that service directly (the twin
					// rule, cross-domain: foreignTwinService); otherwise it
					// stays its own dimmed card rather than a silent drop —
					// unlike an unresolved same-domain endpoint (a genuine
					// gap left alone above), a foreign one IS what the
					// graph holds, so the honest read draws it.
					if svcID, ok := foreignTwinService(e.FromNodeID, fn.DomainKey); ok {
						svc := foreignByID[svcID]
						addOut(svc.Name, "service", fromNode.Name, "http", domOf(svc))
						addBoundaryEdge(fid, svc, e, "CALLS_SERVICE", false)
					} else {
						addOut(fn.Name, "endpoint", fromNode.Name, "http", domOf(fn))
						addBoundaryEdge(fid, fn, e, "CALLS_ENDPOINT", false)
					}
				}
			case "PUBLISHES_TOPIC":
				addOut(toNode.Name, "topic", fromNode.Name, "async", domOf(toNode))
				addBoundaryEdge(fid, toNode, e, e.EdgeType, false)
			case "CONSUMES_TOPIC":
				if flowDirection {
					// Consumption flows from the channel to the consumer.
					addIn(toNode.Name, "async", domOf(toNode))
					addBoundaryEdge(fid, toNode, e, e.EdgeType, true)
				} else {
					// Dependency questions (rev3 task 6b): every arrow
					// means "depends on" — an in-view consumer of an
					// outside topic depends on it, an out entry, and the
					// materialized edge follows the raw consumer -> topic
					// direction instead of the message-flow reversal.
					addOut(toNode.Name, "topic", fromNode.Name, "async", domOf(toNode))
					addBoundaryEdge(fid, toNode, e, e.EdgeType, false)
				}
			}
			// Other kinds crossing the boundary (INJECTS, USES_MODEL, …) are
			// intentionally not boundary entries: models show as pills.

		case !fIn && tIn:
			if pathMode {
				continue // a path view has no boundary entries
			}
			if (spec.Layout.Preset == "c2" || spec.Layout.Preset == "services") &&
				(e.EdgeType == "PUBLISHES_TOPIC" || e.EdgeType == "CONSUMES_TOPIC") &&
				isPrivateTopic(e.ToNodeID) {
				continue // rev3 fix F2: same self-conversation guard as the outgoing case above
			}
			// Incoming boundary.
			fromNode := nodeByID[e.FromNodeID]
			if fromNode == nil {
				continue
			}
			switch e.EdgeType {
			case "CALLS_SERVICE", "CALLS_ENDPOINT":
				callerSvc := owned[e.FromNodeID]
				if callerSvc == nil && fromNode.Layer == "service" && fromNode.NodeType == "service" {
					callerSvc = fromNode
				}
				if callerSvc != nil {
					addIn(callerSvc.Name, "http", domOf(callerSvc))
					addBoundaryEdge(tid, callerSvc, e, "CALLS_SERVICE", true)
				}
			case "PUBLISHES_TOPIC":
				if pubSvc := owned[e.FromNodeID]; pubSvc != nil {
					addIn(pubSvc.Name, "async", domOf(pubSvc))
					addBoundaryEdge(tid, pubSvc, e, e.EdgeType, true)
				}
			case "CONSUMES_TOPIC":
				if !flowDirection {
					// Dependency questions (rev3 task 6b): an outside
					// consumer of an in-view topic depends on it — impact's
					// question ("what depends on X") — an in entry, with
					// the materialized edge following the raw consumer ->
					// topic direction (bn -> in-view, incoming=true).
					addIn(fromNode.Name, "async", domOf(fromNode))
					addBoundaryEdge(tid, fromNode, e, e.EdgeType, true)
				}
			}
		}
	}

	// ---- pinned connections: dropped nodes bring their neighborhood ----
	// 1-hop neighbors of a pinned node that are OUTSIDE the view materialize
	// as dimmed Boundary nodes with their connecting edges (same mechanism as
	// the C3 boundary materialization) — the "show linked entities" feel.
	addPinEdge := func(fromKey, toKey, kind, transport string, e *store.EdgeRow) {
		k := edgeKeyT{fromKey, toKey, kind, transport}
		ve := edgeAcc[k]
		if ve == nil {
			ve = &VEdge{From: fromKey, To: toKey, Kind: kind, Transport: transport}
			edgeAcc[k] = ve
			edgeOrder = append(edgeOrder, k)
		}
		// A covered CALLS_SERVICE (fix round 1, rev3 task 2) still counts as
		// evidence here too — same helper as the main edge-folding loop and
		// addBoundaryEdge — it just does not inflate the call count a
		// resolved CALLS_ENDPOINT pin edge already carries.
		if e == nil || !callsServiceCovered(e) {
			ve.Weight++
		}
		if e != nil {
			addProv(ve, e)
			ve.CollapsedFrom = append(ve.CollapsedFrom, e.EdgeKey)
		} else if ve.Derivation == "" {
			ve.Derivation = "synthesized"
		}
	}
	if len(pinned) > 0 {
		for i := range domEdges {
			e := &domEdges[i]
			if hierarchyKinds[e.EdgeType] || (flowKinds[e.EdgeType] && !flowVisible) {
				continue
			}
			if boundaryHandled[e.EdgeKey] {
				continue // already drawn by the C3 boundary mechanism
			}
			if unnamed(e) {
				continue
			}
			fid := retarget(e.FromNodeID)
			tid := retarget(e.ToNodeID)
			pf, pt := nodeByID[fid].NodeKey, nodeByID[tid].NodeKey
			if e.EdgeType == "CONSUMES_TOPIC" && flowDirection {
				pf, pt = pt, pf // message flow direction (see the in-view case)
			}
			if pinned[fid] && inView[fid] && !inView[tid] && !explicitlyRemoved(nodeByID[tid]) {
				boundaryIDs[tid] = true
				addPinEdge(pf, pt, e.EdgeType, edgeTransport(e, nodeByID), e)
			}
			if pinned[tid] && inView[tid] && !inView[fid] && !explicitlyRemoved(nodeByID[fid]) {
				boundaryIDs[fid] = true
				addPinEdge(pf, pt, e.EdgeType, edgeTransport(e, nodeByID), e)
			}
		}
		// Pinned endpoints render as nodes; their EXPOSES_ENDPOINT hierarchy
		// edge to the owning component (lifted to its group when collapsed)
		// keeps them visually attached while the owner is in view.
		for epID, exID := range exposerOf {
			if !pinned[epID] || !inView[epID] || !inView[exID] {
				continue
			}
			addPinEdge(renderedKey(exID), nodeByID[epID].NodeKey, "EXPOSES_ENDPOINT", "local", nil)
		}
	}

	// NOTE: layer-opted flow views (the Flows preset) deliberately do NOT
	// materialize out-of-view TRIGGERS_FLOW/REQUIRES endpoints anymore — the
	// flows LIST view shows flows alone, each carrying its trigger endpoint
	// as VNode.Detail; the composition (trigger + REQUIRES targets + edges)
	// lives in the flow-scoped drill-down view (scope.Flow).

	// ---- bypass: keep connectivity through removed-with-bypass nodes ----
	// Nodes cut by filter.bypass_types/bypass_layers don't sever paths: a
	// directed BFS through the removed-node subgraph connects each surviving
	// in-neighbor to every surviving out-neighbor reachable through removed
	// nodes only. CONSUMES_TOPIC is traversed in semantic flow direction
	// (topic → consumer), matching the C2/boundary builders. The synthesized
	// edge keeps the FIRST removed-crossing edge's Kind, is labelled
	// "via <removed node name>" (or "via N nodes" for longer chains),
	// aggregates Weight and carries the underlying edge keys in
	// CollapsedFrom. Fan-out per removed entry node is capped at 16.
	var synEdges []VEdge
	if len(removedBypass) > 0 {
		type bEdge struct {
			from, to int64
			key      string
			kind     string
		}
		sem := func(e *store.EdgeRow) (int64, int64) {
			if e.EdgeType == "CONSUMES_TOPIC" {
				return retarget(e.ToNodeID), retarget(e.FromNodeID)
			}
			return retarget(e.FromNodeID), retarget(e.ToNodeID)
		}
		var entries []bEdge
		outOf := make(map[int64][]bEdge)
		for i := range domEdges {
			e := &domEdges[i]
			if hierarchyKinds[e.EdgeType] || (flowKinds[e.EdgeType] && !flowVisible) || !edgePasses(e) {
				continue
			}
			sf, st := sem(e)
			if sf == st {
				continue
			}
			be := bEdge{from: sf, to: st, key: e.EdgeKey, kind: e.EdgeType}
			if inView[sf] && removedBypass[st] {
				entries = append(entries, be)
			}
			if removedBypass[sf] {
				outOf[sf] = append(outOf[sf], be)
			}
		}
		const maxFanOut = 16
		fanOut := make(map[int64]int) // removed entry node → synthesized edges
		type synKeyT struct{ from, to, kind, label string }
		synAcc := make(map[synKeyT]*VEdge)
		var synOrder []synKeyT
		for _, en := range entries {
			type pathState struct {
				chain int      // removed nodes traversed so far
				keys  []string // underlying edge keys of the path
			}
			visited := map[int64]pathState{en.to: {1, []string{en.key}}}
			queue := []int64{en.to}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				cs := visited[cur]
				for _, be := range outOf[cur] {
					if removedBypass[be.to] {
						if _, seen := visited[be.to]; seen {
							continue
						}
						keys := append(append([]string{}, cs.keys...), be.key)
						visited[be.to] = pathState{cs.chain + 1, keys}
						queue = append(queue, be.to)
						continue
					}
					if !inView[be.to] {
						continue
					}
					fromKey, toKey := renderedKey(en.from), renderedKey(be.to)
					if fromKey == toKey {
						continue
					}
					label := "via " + nodeByID[en.to].Name
					if cs.chain > 1 {
						label = fmt.Sprintf("via %d nodes", cs.chain)
					}
					sk := synKeyT{fromKey, toKey, en.kind, label}
					ve := synAcc[sk]
					if ve == nil {
						if fanOut[en.to] >= maxFanOut {
							continue
						}
						fanOut[en.to]++
						ve = &VEdge{From: fromKey, To: toKey, Kind: en.kind, Label: label, Derivation: "synthesized"}
						synAcc[sk] = ve
						synOrder = append(synOrder, sk)
					}
					ve.Weight++
					ve.CollapsedFrom = append(ve.CollapsedFrom, append(append([]string{}, cs.keys...), be.key)...)
				}
			}
		}
		for _, sk := range synOrder {
			synEdges = append(synEdges, *synAcc[sk])
		}
	}

	// ---- c2/services: foreign neighbours as dimmed boundary cards (rev3
	// task 8a) ----
	// c2 and services are domain-scoped collapsed container views
	// (scope.Service is always "" for them), so matBoundary above is
	// false and addBoundaryEdge never materializes a card — the crossing
	// itself still reached View.Boundary (the main edge loop calls
	// addOut/addIn unconditionally), but nothing DREW it. This block is
	// that drawing, at the SAME altitude the rest of a collapsed view
	// already draws at: arrows start at the caller's collapsed service
	// card (repKey), matching "arrows start at the caller's collapsed
	// service card on c2/services" — c3 needs no equivalent block since
	// matBoundary is already true there (the merge above is enough).
	if spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		addForeignEdge := func(fromKey, toKey, kind string, e *store.EdgeRow) {
			k := edgeKeyT{fromKey, toKey, kind, edgeTransport(e, nodeByID)}
			ve := edgeAcc[k]
			if ve == nil {
				ve = &VEdge{From: fromKey, To: toKey, Kind: kind, Transport: k.transport}
				edgeAcc[k] = ve
				edgeOrder = append(edgeOrder, k)
			}
			// Same twin rule as everywhere else: a covered CALLS_SERVICE
			// adds provenance but no weight, so two twinned endpoint calls
			// plus their coarse service call still read "HTTP ×2".
			if !callsServiceCovered(e) {
				ve.Weight++
			}
			addProv(ve, e)
			ve.CollapsedFrom = append(ve.CollapsedFrom, e.EdgeKey)
		}
		for i := range domEdges {
			e := &domEdges[i]
			did := e.FromNodeID
			fn := foreignByID[e.ToNodeID]
			// Only the "domain calls out" shape: did is a real, in-scope
			// domain node (never itself foreign — a foreign-to-foreign
			// edge belongs to neither domain's view) and fn is its foreign
			// target. All four kinds store their caller/publisher/consumer
			// as FromNodeID (the same convention the rest of BuildView
			// relies on), so this covers every fixture case; an incoming
			// foreign caller stays text-only in View.Boundary (still
			// correct — just not drawn as a card here, matching how a
			// same-domain incoming call without a resolvable caller
			// service also stays text-only above).
			if fn == nil || nodeByID[did] == nil || isForeign(did) || !inView[did] {
				continue
			}
			if explicitlyRemoved(fn) || !edgePasses(e) {
				continue
			}
			callerKey := repKey(did)
			switch e.EdgeType {
			case "CALLS_SERVICE":
				if fn.Layer != "service" || fn.NodeType != "service" {
					continue
				}
				boundaryIDs[fn.NodeID] = true
				addForeignEdge(callerKey, fn.NodeKey, "CALLS_SERVICE", e)
			case "CALLS_ENDPOINT":
				// The twin rule, cross-domain: lift to the caller's own
				// foreign CALLS_SERVICE target in the SAME domain when
				// unambiguous; otherwise the endpoint stays its own
				// dimmed card rather than a silent drop.
				if svcID, ok := foreignTwinService(did, fn.DomainKey); ok {
					svc := foreignByID[svcID]
					boundaryIDs[svc.NodeID] = true
					addForeignEdge(callerKey, svc.NodeKey, "CALLS_SERVICE", e)
				} else {
					boundaryIDs[fn.NodeID] = true
					addForeignEdge(callerKey, fn.NodeKey, "CALLS_ENDPOINT", e)
				}
			case "PUBLISHES_TOPIC":
				boundaryIDs[fn.NodeID] = true
				addForeignEdge(callerKey, fn.NodeKey, "PUBLISHES_TOPIC", e)
			case "CONSUMES_TOPIC":
				boundaryIDs[fn.NodeID] = true
				if flowDirection {
					// Flow direction, as on c2 today: topic -> consumer.
					addForeignEdge(fn.NodeKey, callerKey, "CONSUMES_TOPIC", e)
				} else {
					addForeignEdge(callerKey, fn.NodeKey, "CONSUMES_TOPIC", e)
				}
			}
		}
	}

	// ---- assemble (deterministic order) ----
	for key, vg := range groupsByKey {
		_ = key
		view.Groups = append(view.Groups, *vg)
	}
	sort.Slice(view.Groups, func(i, j int) bool { return view.Groups[i].Key < view.Groups[j].Key })

	// A node with no evidence row of its own is still proven by the row
	// that put it in its module or under its handler (existenceEvidence).
	existence := existenceEvidence(domEdges, edgeSum)
	nodeEvidence := func(id int64) store.EvidenceSummary {
		sum := nodeSum[id]
		if sum.Count == 0 && sum.Rejected == 0 {
			if ex, ok := existence[id]; ok {
				return ex
			}
		}
		return sum
	}

	// A service card carries the provenance line of its own node, computed
	// here where the node row and its evidence are still in scope.
	for i := range view.Groups {
		g := &view.Groups[i]
		if g.Kind != "service" {
			continue
		}
		gn := nodeByKey[g.Key]
		if gn == nil {
			continue
		}
		var vn VNode
		nodeProvenance(&vn, gn, nodeEvidence(gn.NodeID))
		vn.Type, vn.Layer, vn.Key = gn.NodeType, gn.Layer, gn.NodeKey
		g.Signal = nodeProvenanceText(&vn)
	}

	// Fact quality is measured on the graph edges, before the arrows are
	// folded and before any hide rule or the budget runs.
	q, err := measureFactQuality(st, domEdges, nodeByID, qualityScope, edgePasses)
	if err != nil {
		return nil, fmt.Errorf("fact quality: %w", err)
	}
	view.Quality = q
	if len(unstatedTopics) > 0 {
		noun := "topics"
		if len(unstatedTopics) == 1 {
			noun = "topic"
		}
		view.Notes = append(view.Notes, fmt.Sprintf("%d %s with no stated transport kept", len(unstatedTopics), noun))
	}

	salPol := saliencePolicyFor(st)
	salLevel := spec.Layout.Preset
	roleByNode := resolveRolesByNode(st)
	crossing := boundaryCrossings(domEdges, owned)
	// rev3 fix F8: a path or flow view already draws the one endpoint
	// that matters as its own node (the path/trigger endpoint) — a
	// handler's other EXPOSES_ENDPOINT pills would just distract (and can
	// lead with an unrelated endpoint). Every other preset keeps pills.
	suppressPills := spec.Layout.Preset == "path" || spec.Layout.Preset == "flow"
	for id, g := range memberGroup {
		if spec.Collapse && g != "" && !frameGroups[g] {
			continue // grouped members fold into their VGroup
		}
		n := nodeByID[id]
		role, roleConf := effectiveRoleClaim(n, roleByNode)
		var userOv *salience.Override
		if ov, ok := spec.SalienceOverrides[n.NodeKey]; ok {
			userOv = salienceOverride(ov)
		}
		sal := salience.Resolve(salPol, salience.Input{
			NodeType:         n.NodeType,
			Layer:            n.Layer,
			Role:             role,
			RoleConfidence:   roleConf,
			Level:            salLevel,
			NoiseClass:       salience.NoiseClassForPath(salPol, n.FilePath),
			BoundaryCrossing: crossing[n.NodeID],
			UserOverride:     userOv,
		})
		eps := endpointPills[id]
		if suppressPills {
			eps = nil
		}
		vn := VNode{
			Key:        n.NodeKey,
			Name:       n.Name,
			Type:       n.NodeType,
			Layer:      n.Layer,
			Group:      g,
			Domain:     domOf(n),
			Endpoints:  eps,
			UsesModels: modelPills[id],
			Detail:     flowTrigger[id],
			Tier:       string(sal.Tier),
			RenderMode: string(sal.RenderMode),

			SalienceReason: sal.Reason,
			ChannelClass:   topicClass[id],
		}
		nodeProvenance(&vn, n, nodeEvidence(id))
		view.Nodes = append(view.Nodes, vn)
	}
	// Materialized boundary targets (service-scoped views): free-standing,
	// marked Boundary so renderers can dim them.
	for id := range boundaryIDs {
		if inView[id] {
			continue
		}
		n := nodeByID[id]
		vn := VNode{
			Key:      n.NodeKey,
			Name:     n.Name,
			Type:     n.NodeType,
			Layer:    n.Layer,
			Boundary: true,
			Domain:   domOf(n),
		}
		nodeProvenance(&vn, n, nodeEvidence(id))
		view.Nodes = append(view.Nodes, vn)
	}
	sort.Slice(view.Nodes, func(i, j int) bool { return view.Nodes[i].Key < view.Nodes[j].Key })

	// One arrow per conversation at component altitude too: a component
	// that calls another service's endpoint (arrow to the exposing
	// component) AND the service (arrow to its frame) is one conversation;
	// the frame-level arrow folds into the endpoint-level one — weight and
	// edge keys accumulate, provenance takes the weakest.
	if !spec.Collapse {
		endpointArrow := make(map[[2]string]*VEdge) // (from, frame) → CALLS_ENDPOINT arrow
		for _, k := range edgeOrder {
			ve := edgeAcc[k]
			if ve.Kind != "CALLS_ENDPOINT" {
				continue
			}
			if g := memberGroup[nodeIDByKey(nodeByKey, ve.To)]; g != "" && groupsByKey[g] != nil && groupsByKey[g].Kind == "service" {
				key := [2]string{ve.From, g}
				if endpointArrow[key] == nil {
					endpointArrow[key] = ve
				}
			}
		}
		if len(endpointArrow) > 0 {
			kept := edgeOrder[:0]
			for _, k := range edgeOrder {
				ve := edgeAcc[k]
				if ve.Kind == "CALLS_SERVICE" {
					if target := endpointArrow[[2]string{ve.From, ve.To}]; target != nil {
						target.Weight += ve.Weight
						target.CollapsedFrom = append(target.CollapsedFrom, ve.CollapsedFrom...)
						if derivationRank(ve.Derivation) > derivationRank(target.Derivation) {
							target.Derivation = ve.Derivation
						}
						if ve.Confidence < target.Confidence {
							target.Confidence = ve.Confidence
						}
						if ve.Trust < target.Trust {
							target.Trust = ve.Trust
						}
						target.EvidenceCount += ve.EvidenceCount
						target.absorb(ve)
						continue
					}
				}
				kept = append(kept, k)
			}
			edgeOrder = kept
		}
	}
	for _, k := range edgeOrder {
		view.Edges = append(view.Edges, *edgeAcc[k])
	}
	view.Edges = append(view.Edges, synEdges...)
	sort.Slice(view.Edges, func(i, j int) bool {
		a, b := view.Edges[i], view.Edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Label < b.Label
	})

	// C1 context (group:domain + collapse): USES_INFRA edges are not store
	// edges (infra is declared in the manifest), so the domain-collapsed view
	// connects the system box to each free-standing infra node here: kind
	// "uses_infra", labelled by the infra role ("events" for the broker,
	// "cache" for the cache).
	if groupBy == "domain" && spec.Collapse && groupsByKey[domain] != nil {
		var infraEdges []VEdge
		for id := range inView {
			n := nodeByID[id]
			if n.Layer != "infra" || memberGroup[id] != "" {
				continue
			}
			label := n.NodeType
			switch n.NodeType {
			case "broker":
				label = "events"
			case "cache":
				label = "cache"
			case "database":
				label = "db"
			}
			// Infra the manifest declares but nothing in the graph touches
			// (no topic inside it, no component using it) is a claim, not
			// a fact: the arrow says so instead of passing for a use.
			if !infraTouched(id, domEdges, brokerOf) {
				label = "declared, no evidence"
			}
			infraEdges = append(infraEdges, VEdge{
				From: domain, To: n.NodeKey, Kind: "uses_infra", Label: label, Weight: 1, Derivation: "synthesized",
			})
		}
		sort.Slice(infraEdges, func(i, j int) bool { return infraEdges[i].To < infraEdges[j].To })
		view.Edges = append(view.Edges, infraEdges...)
	}

	// Foreign domains on C1 (rev3 task 8b): "who is outside and how do we
	// touch them" is C1's own question, so a foreign neighbour (task 8a)
	// belongs here too — one collapsed card PER FOREIGN DOMAIN (not per
	// node, unlike c2/services' dimmed-node-per-neighbour cards), keyed
	// and labelled by that domain, note "other domain". Stats count
	// DISTINCT foreign member nodes in container language; an endpoint the
	// cross-domain twin rule lifts to its service (foreignTwinService)
	// counts under that service, not as its own "endpoint" — same
	// "lifted, no separate card" reading task 8a already applies to c2.
	// Arrows fold PER DOMAIN, not per node: calls (direct CALLS_SERVICE,
	// twin-lifted or bare CALLS_ENDPOINT alike — C1 answers "do we talk to
	// B over HTTP", not which of B's services) into one "HTTP ×N" arrow,
	// exactly the twin-aware weight accounting c2/services already uses;
	// subscriptions/publications fold per direction into one arrow each,
	// but "×N" there means DISTINCT TOPICS (the rule's own example),
	// so this does not just reuse the generic arrowLabel() weight suffix —
	// Weight is set to that count once, after every crossing edge for that
	// domain has been seen, not incremented per edge like every other
	// arrow's Weight in this file.
	if spec.Layout.Preset == "c1" && groupsByKey[domain] != nil {
		type c1ForeignAgg struct {
			services, topics, endpoints map[int64]bool
			callsVE                     *VEdge
			subVE, pubVE                *VEdge
			subTopics, pubTopics        map[string]string // topic node key -> name
		}
		aggs := make(map[string]*c1ForeignAgg) // foreign domain key -> agg
		aggFor := func(dom string) *c1ForeignAgg {
			a := aggs[dom]
			if a == nil {
				a = &c1ForeignAgg{
					services: map[int64]bool{}, topics: map[int64]bool{}, endpoints: map[int64]bool{},
					subTopics: map[string]string{}, pubTopics: map[string]string{},
				}
				aggs[dom] = a
			}
			return a
		}
		addCallsEdge := func(a *c1ForeignAgg, dom string, e *store.EdgeRow) {
			if a.callsVE == nil {
				a.callsVE = &VEdge{From: domain, To: dom, Kind: "CALLS_SERVICE", Transport: "http"}
			}
			if !callsServiceCovered(e) {
				a.callsVE.Weight++
			}
			addProv(a.callsVE, e)
			a.callsVE.CollapsedFrom = append(a.callsVE.CollapsedFrom, e.EdgeKey)
		}
		for i := range domEdges {
			e := &domEdges[i]
			did := e.FromNodeID
			fn := foreignByID[e.ToNodeID]
			if fn == nil || nodeByID[did] == nil || isForeign(did) || !inView[did] {
				continue // only "this domain calls out" — see the c2/services block's own note on direction
			}
			if explicitlyRemoved(fn) || !edgePasses(e) {
				continue
			}
			a := aggFor(fn.DomainKey)
			switch e.EdgeType {
			case "CALLS_SERVICE":
				if fn.Layer != "service" || fn.NodeType != "service" {
					continue
				}
				a.services[fn.NodeID] = true
				addCallsEdge(a, fn.DomainKey, e)
			case "CALLS_ENDPOINT":
				if svcID, ok := foreignTwinService(did, fn.DomainKey); ok {
					a.services[svcID] = true
				} else {
					a.endpoints[fn.NodeID] = true
				}
				addCallsEdge(a, fn.DomainKey, e)
			case "PUBLISHES_TOPIC":
				a.topics[fn.NodeID] = true
				if a.pubVE == nil {
					a.pubVE = &VEdge{From: domain, To: fn.DomainKey, Kind: "PUBLISHES_TOPIC", Transport: edgeTransport(e, nodeByID)}
				}
				addProv(a.pubVE, e)
				a.pubVE.CollapsedFrom = append(a.pubVE.CollapsedFrom, e.EdgeKey)
				a.pubTopics[fn.NodeKey] = fn.Name
			case "CONSUMES_TOPIC":
				// Message-flow direction (rule: "subscriptions in
				// message-flow direction foreign → system"), same
				// reversal c2 already draws topic -> consumer.
				a.topics[fn.NodeID] = true
				if a.subVE == nil {
					a.subVE = &VEdge{From: fn.DomainKey, To: domain, Kind: "CONSUMES_TOPIC", Transport: edgeTransport(e, nodeByID)}
				}
				addProv(a.subVE, e)
				a.subVE.CollapsedFrom = append(a.subVE.CollapsedFrom, e.EdgeKey)
				a.subTopics[fn.NodeKey] = fn.Name
			}
		}
		if len(aggs) > 0 {
			// eventsLabel: "events: <topic>" for exactly one distinct
			// topic (names it — the rule's own example), "events ×N" for
			// several (N = distinct topics, set directly rather than left
			// to arrowLabel's generic per-edge Weight suffix).
			eventsLabel := func(ve *VEdge, topics map[string]string) {
				names := make([]string, 0, len(topics))
				for _, name := range topics {
					names = append(names, name)
				}
				sort.Strings(names)
				if len(names) == 1 {
					ve.Label = "events: " + names[0]
					ve.Weight = 1
				} else {
					ve.Label = "events"
					ve.Weight = len(names)
				}
			}
			domKeys := make([]string, 0, len(aggs))
			for k := range aggs {
				domKeys = append(domKeys, k)
			}
			sort.Strings(domKeys)
			for _, dk := range domKeys {
				a := aggs[dk]
				stats := map[string]int{}
				if n := len(a.services); n > 0 {
					stats["services"] = n
				}
				if n := len(a.endpoints); n > 0 {
					stats["endpoints"] = n
				}
				if n := len(a.topics); n > 0 {
					stats["topics"] = n
				}
				view.Groups = append(view.Groups, VGroup{Key: dk, Name: dk, Kind: "domain", Note: "other domain", Stats: stats})
				if a.callsVE != nil {
					view.Edges = append(view.Edges, *a.callsVE)
				}
				if a.subVE != nil {
					eventsLabel(a.subVE, a.subTopics)
					view.Edges = append(view.Edges, *a.subVE)
				}
				if a.pubVE != nil {
					eventsLabel(a.pubVE, a.pubTopics)
					view.Edges = append(view.Edges, *a.pubVE)
				}
			}
			// view.Groups was already sorted once during assembly, above —
			// re-sort now that the foreign-domain cards joined it.
			sort.Slice(view.Groups, func(i, j int) bool { return view.Groups[i].Key < view.Groups[j].Key })
		}
	}

	// keepKeys names what the reader asked for — pinned, focus and path
	// nodes — which no post-rule may hide (the address-only rule runs on C1
	// too, so the set is made before the product model).
	keepKeys := map[string]bool{}
	for _, ids := range []map[int64]bool{pinned, focusFree, pathPos2bool(pathPos)} {
		for id := range ids {
			if n := nodeByID[id]; n != nil {
				keepKeys[n.NodeKey] = true
			}
		}
	}
	// The product model on C1: product-named box, actor cards, external
	// systems folded into class cards (c1_product.go).
	if spec.Layout.Preset == "c1" && groupsByKey[domain] != nil {
		in := c1Input{AddressOnly: addressOnly, Keep: keepKeys, Domain: domain, NodeByID: nodeByID, InView: inView, EdgePasses: edgePasses, EdgeSum: edgeSum, EdgeProof: edgeProof, Edges: domEdges}
		for id := range inView {
			if n := nodeByID[id]; n != nil && !isForeign(id) {
				in.Nodes = append(in.Nodes, n)
			}
		}
		sort.Slice(in.Nodes, func(i, j int) bool { return in.Nodes[i].NodeKey < in.Nodes[j].NodeKey })
		applyC1Product(view, in)
	}

	// Isolated infrastructure: declared infra nobody touches in THIS view
	// does not answer the view's question (C2 "how do containers talk") —
	// hidden, revealable, and accounted for below. C1 keeps declared infra
	// because it synthesizes the uses_infra edges above.
	touched := make(map[string]bool)
	for _, e := range view.Edges {
		touched[e.From] = true
		touched[e.To] = true
	}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		// A module inside a service frame is hierarchy (its components are
		// the cards; per-service C3 draws it as the frame) — a card with no
		// arrows answers nothing here.
		if groupBy == "service" && n.Type == "module" && n.RenderMode != string(salience.RenderHidden) && !touched[n.Key] {
			n.Tier = string(salience.TierDetail)
			n.RenderMode = string(salience.RenderHidden)
			n.SalienceReason = "hierarchy"
			continue
		}
		if n.Layer != "infra" || n.RenderMode == string(salience.RenderHidden) || touched[n.Key] || n.Group != "" {
			continue
		}
		if nn := nodeByKey[n.Key]; nn != nil && pinned[nn.NodeID] {
			continue
		}
		n.Tier = string(salience.TierDetail)
		n.RenderMode = string(salience.RenderHidden)
		n.SalienceReason = "isolated"
	}

	// Unowned endpoints (rev3 task 8a follow-up): at container altitude an
	// endpoint is a badge on its service card (the exposer/pill mechanism
	// above absorbs it there); one with no resolvable owner — no
	// EXPOSES_ENDPOINT edge, or its exposer itself attributes to no
	// service — was never absorbed and has nothing to badge onto, so it
	// renders as a free-standing box answering nothing about "how do the
	// containers talk" (the reported case: c2-orders' GET /orders and
	// GET /orders/:id, both with no owner and no arrow at all). Hidden the
	// same way isolated infra is, right above; any edge that DOES touch
	// one (unlike the reported case) is stripped from View.Edges too,
	// same as a private topic's pub/sub edges just below — a hidden
	// node's arrow is not data either. The api lens exists specifically to
	// say what nobody owns, so it is exempt: this is c2/services only.
	// Boundary cards (rev3 task 8a's foreign neighbours, and same-domain
	// C3 boundary material) are excluded on purpose: `owned` is built from
	// THIS domain's own nodes and never resolves a foreign id at all, so
	// this rule would otherwise mislabel every un-twinned foreign endpoint
	// "unowned" too — a different question this task's own dimmed-card
	// handling already answers.
	if spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		hiddenEndpoints := make(map[string]bool)
		for i := range view.Nodes {
			n := &view.Nodes[i]
			if n.Type != "endpoint" || n.RenderMode == string(salience.RenderHidden) || n.Group != "" || n.Boundary {
				continue
			}
			nn := nodeByKey[n.Key]
			if nn == nil || owned[nn.NodeID] != nil {
				continue
			}
			n.Tier = string(salience.TierDetail)
			n.RenderMode = string(salience.RenderHidden)
			n.SalienceReason = "unowned"
			hiddenEndpoints[n.Key] = true
		}
		if len(hiddenEndpoints) > 0 {
			keptEdges := view.Edges[:0]
			for _, e := range view.Edges {
				if hiddenEndpoints[e.From] || hiddenEndpoints[e.To] {
					continue
				}
				keptEdges = append(keptEdges, e)
			}
			view.Edges = keptEdges
		}
	}

	// Private topics (rev3 task 3, tightened by the task 8a follow-up):
	// C2's broker frame draws every topic it carries as a conversation
	// between services — a topic whose every publisher AND every consumer
	// (PUBLISHES_TOPIC/CONSUMES_TOPIC sources) belong to the one same
	// service is not a conversation, it is that service talking to itself
	// (arena-api's own battle-queue). That reading requires BOTH at least
	// one publisher and at least one consumer to be in the graph at all —
	// federation exposed the gap: orders' order-created has a publisher
	// (orders-api) and NO consumer in this store (its consumer lives in
	// the analytics repo, invisible here), and the old rule folded
	// "nothing said otherwise" into "must be private" the moment it saw
	// exactly one service touching the topic. A topic with a publisher and
	// no known consumer (or the reverse) is an outbound/inbound event, not
	// a self-conversation — the graph simply hasn't shown the other side,
	// which is a very different claim from "the other side IS this same
	// service." Checked over the WHOLE graph (domEdges), not just this
	// view: privacy is a fact about the graph, not about what happened to
	// expand here. Hidden
	// the same way isolated infra is, right above — a VNode stays
	// (revealable) but render_mode flips. The renderers already skip an
	// arrow whose endpoint is a hidden VNode, but only inside RenderText/
	// RenderMermaid; View.Edges itself is the API/dashboard data too, so
	// the topic's pub/sub edges are removed from it directly, below —
	// unlike isolated infra (untouched by construction: "no edges" IS its
	// hiding criterion), a private topic starts with live edges, so hiding
	// it needs this extra step. Its owning service's own publishes/
	// consumes stat is untouched (groupStatsFor already ran, off the raw
	// edges, before any of this). C3 of that service never runs this block
	// (preset-gated).
	if spec.Layout.Preset == "c2" {
		hiddenTopics := make(map[string]bool)
		for i := range view.Nodes {
			n := &view.Nodes[i]
			if n.Type != "topic" || n.RenderMode == string(salience.RenderHidden) {
				continue
			}
			topicNode := nodeByKey[n.Key]
			if topicNode == nil {
				continue
			}
			// isPrivateTopic (defined above, shared with the boundary
			// pass — fix F2) already excludes a foreign topic (task 8a):
			// this domain only ever sees ONE crossing edge for it, never
			// enough to call it private honestly.
			if isPrivateTopic(topicNode.NodeID) {
				n.Tier = string(salience.TierDetail)
				n.RenderMode = string(salience.RenderHidden)
				n.SalienceReason = "private"
				hiddenTopics[n.Key] = true
			}
		}
		if len(hiddenTopics) > 0 {
			keptEdges := view.Edges[:0]
			for _, e := range view.Edges {
				if hiddenTopics[e.From] || hiddenTopics[e.To] {
					continue
				}
				keptEdges = append(keptEdges, e)
			}
			view.Edges = keptEdges
		}
	}

	// Post-rules (postrules.go): frame-less structure (a package, a module
	// outside any service) is not a card, and on container views code that
	// no service owns is not a container. Before the frame stats, so a
	// frame counts only what the view draws.
	// keepKeys names what the reader asked for — pinned, focus and path
	// nodes — which no post-rule may hide.
	if spec.Layout.Preset != "c1" {
		declared := map[string]bool{}
		for _, n := range nodeByID {
			if isDeclaredProductNode(n) {
				declared[n.NodeKey] = true
			}
		}
		applyDeclaredProductRule(view, declared, keepKeys)
	}
	if spec.Layout.Preset != "c1" {
		addressKeys := map[string]bool{}
		for id := range addressOnly {
			if n := nodeByID[id]; n != nil {
				addressKeys[n.NodeKey] = true
			}
		}
		applyAddressOnlyRule(view, addressKeys, keepKeys)
	}
	if spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		applyUnownedCodeRule(view, keepKeys)
	}
	if spec.Layout.Preset == "c1" || spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		applyLocalChannelRule(view, keepKeys)
	}
	if spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		applyNoiseExternalRule(view, keepKeys, externalOptsFor(nodeByID, domain))
	}
	// Only a grouped view has frames to be missing from: a path, a flow or
	// a hand-picked selection draws every card free by design.
	if groupBy != "none" && !pathMode && !flowScoped {
		applyFramelessRule(view, keepKeys)
	}
	// A binding is the weaker statement of a dependency a call already draws (W13b part 5, B2).
	dropBindingsBesideCalls(view)

	// Frame stats speak the container's language — what it exposes,
	// publishes, consumes and calls; what a broker carries and who talks
	// to it; how many services a system box holds. Never "N nodes". Run
	// here rather than right after grouping (rev3 task 6c): isolated infra
	// and private topics, both above, have already flipped
	// render_mode=hidden by now, so hiddenMembers excludes them from every
	// member-derived count — a broker's own "N topics"/"publishers"/
	// "subscribers" among them, so a frame's stats describe what it draws.
	// A service's own publishes/consumes stat is deliberately NOT gated
	// the same way (rev3 task 3 decision, unchanged): it says what the
	// service does in the graph, not what this diagram still happens to
	// be showing of some OTHER frame (the broker) that topic sits in.
	hiddenMembers := make(map[int64]bool)
	for i := range view.Nodes {
		if view.Nodes[i].RenderMode == string(salience.RenderHidden) {
			if nn := nodeByKey[view.Nodes[i].Key]; nn != nil {
				hiddenMembers[nn.NodeID] = true
			}
		}
	}
	groupStatsFor(groupsByKey, memberGroup, nodeByID, domEdges, owned, brokerOf, endpointPills, modelPills, retarget, hiddenMembers)

	// rev3 fix F3: `touched` above was built once, before the unowned-
	// endpoint and private-topic edge-stripping passes that run right
	// after it — both can remove a service's only qualifying edge. The
	// module/isolated-infra hiding those passes sit between still wants
	// the EARLY snapshot (unchanged, above); the empty-service check just
	// below wants to know what the view ACTUALLY draws now, so recompute
	// it fresh from the final view.Edges right before that check.
	touched = make(map[string]bool)
	for _, e := range view.Edges {
		touched[e.From] = true
		touched[e.To] = true
	}

	// B6: the C1 box counts the services the C2 of this domain draws. The
	// box's stats exist only now (groupStatsFor, above).
	if spec.Layout.Preset == "c1" {
		own := map[string]bool{} // services the box counted: its own, drawn members
		for id, g := range memberGroup {
			if n := nodeByID[id]; g == domain && n != nil && n.Layer == "service" && n.NodeType == "service" && !hiddenMembers[id] {
				own[n.NodeKey] = true
			}
		}
		if err := alignC1ServiceCount(st, view, domain, own); err != nil {
			return nil, err
		}
	}

	// Empty services (rev3 task 3): on c2/services, a service that owns
	// nothing drawable in this view and has no arrow either answers
	// nothing about "how do the containers talk" — the same question C2's
	// isolated-infra rule above already asks of infrastructure. Unlike an
	// infra node, though, a service is never a free-standing VNode
	// (grouping always turns it into a VGroup, never a hidden card), so
	// there is no salience render_mode to flip: the group itself is
	// removed and accounted for directly, in the same (layer, type,
	// reason) shape hiddenSummary produces for nodes.
	var emptyServiceHidden []HiddenEntry
	if spec.Layout.Preset == "c2" || spec.Layout.Preset == "services" {
		kept := view.Groups[:0]
		for _, g := range view.Groups {
			if g.Kind == "service" && len(g.Stats) == 0 && !touched[g.Key] {
				emptyServiceHidden = append(emptyServiceHidden, HiddenEntry{Layer: "service", Type: "service", Reason: "empty", Count: 1, Names: []string{g.Name}})
				continue
			}
			kept = append(kept, g)
		}
		view.Groups = kept
	}

	// Empty synthetic frames (rev3 task 4): every OTHER group names a real
	// entity — a service, a broker, a module, the domain box — so even
	// fully collapsed, with none of its members drawn individually, its
	// stats still say something true ("2 endpoints"); that is a legitimate
	// collapsed card, left alone (Task 3 above is the one place a real
	// service's own emptiness gets accounted for, and only on c2/
	// services). unownedGroupKey names nothing on its own: it exists only
	// because some member's owner could not be found. When every member
	// folded into it (typically fields, which groupStatsFor has no case
	// for) ends up with no visible card, the frame has zero informative
	// content — drawing an empty box, or an arrow that quietly folds into
	// it (e.g. HAS_FIELD from a model to its fields), would invent
	// structure the graph does not back. This is silent — no Hidden entry,
	// unlike the two cases above: an empty box says nothing, so removing
	// it loses nothing worth accounting for, and the arrow disappears
	// together with the node it could not reach, exactly like an arrow
	// into any other hidden node already does.
	{
		hasVisible := false
		for i := range view.Nodes {
			if view.Nodes[i].Group == unownedGroupKey && view.Nodes[i].RenderMode != string(salience.RenderHidden) {
				hasVisible = true
				break
			}
		}
		if !hasVisible {
			kept := view.Groups[:0]
			for _, g := range view.Groups {
				if g.Key != unownedGroupKey {
					kept = append(kept, g)
				}
			}
			view.Groups = kept
			keptEdges := view.Edges[:0]
			for _, e := range view.Edges {
				if e.From != unownedGroupKey && e.To != unownedGroupKey {
					keptEdges = append(keptEdges, e)
				}
			}
			view.Edges = keptEdges
		}
	}

	// Readability budget (postrules.go), after every other hiding: what
	// the reader asked for — pinned, focus and path nodes — is kept
	// whatever the budget says. A list view has no cards to budget.
	if spec.Layout.Preset != "flows" {
		ext := externalOptsFor(nodeByID, domain)
		applyBudget(view, spec.Layout.Preset, keepKeys, ext, spec.Layout.Budget)
	}

	view.Hidden = append(hiddenSummary(view.Nodes), filteredOut...)
	view.Hidden = append(view.Hidden, emptyServiceHidden...)
	// One global order across all three sources above (salience-hidden
	// nodes, filtered-out nodes, emptied service groups): each was sorted
	// on its own, but concatenation does not interleave them — the biggest
	// silence belongs first regardless of which mechanism produced it.
	sort.Slice(view.Hidden, func(i, j int) bool {
		a, b := view.Hidden[i], view.Hidden[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Layer != b.Layer {
			return a.Layer < b.Layer
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return a.Reason < b.Reason
	})

	// The flows lens is a list, not a picture: every flow as a row —
	// which service it enters through, at which endpoint, who handles it.
	if spec.Layout.Preset == "flows" {
		view.Table = flowsTable(inView, nodeByID, domEdges, exposerOf, owned)
		view.Edges = nil
	}

	// Agent marks annotate what this view draws; they never add to it.
	if len(spec.Marks) > 0 {
		PlaceMarks(view, spec.Marks, buildViewPlacer(st, nodeByKey, nodeByID, attached, memberGroup, active))
	}

	// The boundary answers the view's own question (rev3 task 5): deps asks
	// "what does X depend on" — only crossings OUT are relevant, an
	// incoming caller is impact's question, not deps'. impact asks "what
	// depends on X" — only crossings IN. Every other preset (c1/c2/c3/api/
	// data/services/…) keeps both sides; path/flow never populate either
	// (guarded above, per edge kind).
	switch spec.Layout.Preset {
	case "deps":
		bIn = nil
	case "impact":
		bOut = nil
	}
	if len(bIn) > 0 || len(bOut) > 0 {
		sort.Slice(bIn, func(i, j int) bool {
			if bIn[i].FromName != bIn[j].FromName {
				return bIn[i].FromName < bIn[j].FromName
			}
			return bIn[i].Kind < bIn[j].Kind
		})
		sort.Slice(bOut, func(i, j int) bool {
			if bOut[i].ToName != bOut[j].ToName {
				return bOut[i].ToName < bOut[j].ToName
			}
			return bOut[i].Kind < bOut[j].Kind
		})
		view.Boundary = &VBoundary{In: bIn, Out: bOut}
	}

	// ---- h. notes: say so when the answer is empty or partial (rev3 task
	// 2) — each condition reads the view's own content just built above, or
	// (the API lens) the raw domain edges a preset structurally excludes
	// from its own arrows, never a guess about what "should" be there.
	dispName := func(key string) string {
		if n := nodeByKey[key]; n != nil {
			return n.Name
		}
		return key
	}
	if pathMode {
		// No Trace means no route was found between the two scope nodes
		// (shortestPathSets came back empty) — the view still holds the two
		// seeds (or fewer, if a key did not resolve at all), silently.
		if len(view.Trace) == 0 {
			view.Notes = append(view.Notes, fmt.Sprintf("No path between %s and %s in the graph.", dispName(spec.Scope.Nodes[0]), dispName(spec.Scope.Nodes[1])))
		}
		if pathBackward {
			// Folded in from the old RenderText special-case (task 1, rev 2
			// follow-up) so every note renders through the same mechanism.
			view.Notes = append(view.Notes, "some arrows on this path point back")
		}
	}
	switch spec.Layout.Preset {
	case "impact", "deps":
		// The subject is the view's own scope.nodes[0]; "nothing else in
		// the view" (no dependent/dependency ever got expanded to) is the
		// same signal for both, just read in opposite directions.
		if len(spec.Scope.Nodes) == 1 {
			if subj := nodeByKey[spec.Scope.Nodes[0]]; subj != nil {
				hasOther := false
				for _, n := range view.Nodes {
					if n.Key != subj.NodeKey {
						hasOther = true
						break
					}
				}
				if !hasOther {
					if spec.Layout.Preset == "impact" {
						view.Notes = append(view.Notes, fmt.Sprintf("Nothing in the graph depends on %s.", subj.Name))
					} else {
						view.Notes = append(view.Notes, fmt.Sprintf("%s depends on nothing in the graph.", subj.Name))
					}
				}
			}
		}
	case "c3":
		// Single-service c3 only (target != ""); the all-services c3 has no
		// one subject to report on. An empty view here means the service
		// owns nothing drawable anywhere in the graph, not just nothing
		// visible at this altitude.
		if scopedService != nil && len(view.Nodes) == 0 {
			view.Notes = append(view.Notes, fmt.Sprintf("%s owns no components in the graph.", scopedService.Name))
		}
	case "api":
		// The api lens draws only CALLS_ENDPOINT arrows (filter.edge_kinds);
		// a CALLS_SERVICE edge between two services the lens DOES draw
		// (both own visible content here) never becomes an arrow at all.
		// Most of these are not missing information, though: a caller that
		// already has a resolved CALLS_ENDPOINT to one of the callee's
		// endpoints typically ALSO carries a coarser CALLS_SERVICE edge to
		// the same service for the same conversation (callsServiceCovered,
		// fix round 1) — that edge is a twin, not a second, unresolved
		// call, and skipping it here is what keeps this note from lying.
		// Only an UNCOVERED CALLS_SERVICE edge — a caller with no resolved
		// endpoint call to that service at all — is left unmentioned by
		// the lens's arrows and worth a note. Counted per (caller, callee)
		// service pair from the raw domain edges, since the collapsed
		// C2-style merge that would otherwise fold them into one aggregate
		// arrow does not run in this (uncollapsed) preset.
		type svcPair struct{ caller, callee string }
		counts := make(map[svcPair]int)
		names := make(map[string]string)
		for i := range domEdges {
			e := &domEdges[i]
			if e.EdgeType != "CALLS_SERVICE" || callsServiceCovered(e) {
				continue
			}
			calleeSvc := nodeByID[e.ToNodeID]
			if calleeSvc == nil || calleeSvc.Layer != "service" || calleeSvc.NodeType != "service" {
				continue
			}
			callerSvc := owned[e.FromNodeID]
			if callerSvc == nil || callerSvc.NodeID == calleeSvc.NodeID {
				continue
			}
			if groupsByKey[callerSvc.NodeKey] == nil || groupsByKey[calleeSvc.NodeKey] == nil {
				continue // not a pair this view actually frames
			}
			key := svcPair{callerSvc.NodeKey, calleeSvc.NodeKey}
			counts[key]++
			names[key.caller] = callerSvc.Name
			names[key.callee] = calleeSvc.Name
		}
		pairs := make([]svcPair, 0, len(counts))
		for k := range counts {
			pairs = append(pairs, k)
		}
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].caller != pairs[j].caller {
				return pairs[i].caller < pairs[j].caller
			}
			return pairs[i].callee < pairs[j].callee
		})
		for _, k := range pairs {
			view.Notes = append(view.Notes, fmt.Sprintf("%s also calls %s ×%d without a resolved endpoint.", names[k.caller], names[k.callee], counts[k]))
		}
	}

	// An empty picture with nothing said is a reader's guess: when a preset
	// draws no frame and no card and no earlier note explains it, say what
	// the graph lacks at this altitude (the diagrams audit flagged api/data
	// lenses on graphs without endpoints or models as silent blanks).
	if len(view.Groups) == 0 && view.Table == nil && len(view.Notes) == 0 {
		drawnAny := false
		for i := range view.Nodes {
			if view.Nodes[i].RenderMode != string(salience.RenderHidden) {
				drawnAny = true
				break
			}
		}
		if !drawnAny {
			what := map[string]string{"api": "endpoints", "data": "data models", "c2": "services", "services": "services",
				"c1": "services", "c3": "components", "flow": "flow", "custom": "selected nodes"}[spec.Layout.Preset]
			if what == "" {
				what = "nodes"
			}
			view.Notes = append(view.Notes, fmt.Sprintf("Nothing to draw: the graph of %s has no %s at this altitude.", domain, what))
		}
	}

	// rev3 fix F9: one arrow label SOURCE for every renderer AND the JSON.
	// Edge creation above already sets VEdge.Label for the few kinds that
	// need an engine-computed label no generic kind-switch could produce
	// ("handled by", "events: <topic>", a uses_infra label) — everything
	// else still reads e.Label == "" at this point. Fill it now with its
	// BASE label (defaultArrowLabel; deliberately no "×N" weight suffix —
	// see that function's doc comment), so the JSON carries a real `label`
	// for every drawn arrow. Both renderers read it through arrowLabel
	// (render.go), which adds the weight suffix on top, fresh, every call.
	for i := range view.Edges {
		finishFoldedArrow(&view.Edges[i])
		view.Edges[i].Label = defaultArrowLabel(&view.Edges[i])
		view.Edges[i].Signal = edgeProvenanceText(&view.Edges[i])
	}
	for i := range view.Nodes {
		view.Nodes[i].Signal = nodeProvenanceText(&view.Nodes[i])
	}

	// rev3 fix F7: resolve the deferred pin-foreign Missing decision now
	// that view.Nodes is final — drawn (by whatever mechanism put it
	// there) means not Missing.
	if len(pinForeignCandidates) > 0 {
		drawn := make(map[string]bool, len(view.Nodes))
		for i := range view.Nodes {
			drawn[view.Nodes[i].Key] = true
		}
		for _, k := range pinForeignCandidates {
			if !drawn[k] {
				view.Missing = append(view.Missing, k)
			}
		}
	}

	view.PathBackward = pathBackward
	if view.Title == "" {
		switch {
		case flowScoped:
			view.Title = flowTitle
			if view.Title == "" {
				view.Title = spec.Scope.Flow
			}
		case pathMode:
			// Direction honesty (task 1, rev 2 follow-up): a title that
			// promises a clean A → B when some arrow on the path actually
			// points back would be a diagram inventing confidence the graph
			// doesn't back.
			arrow := "→"
			if pathBackward {
				arrow = "↔"
			}
			view.Title = fmt.Sprintf("%s %s %s", spec.Scope.Nodes[0], arrow, spec.Scope.Nodes[1])
		case spec.Scope.Nodes != nil:
			view.Title = fmt.Sprintf("%d selected nodes", len(spec.Scope.Nodes))
		case spec.Scope.Service != "":
			view.Title = spec.Scope.Service
		default:
			view.Title = domain
		}
	}
	return view, nil
}

// filterReason names which filter predicate removed a node.
func filterReason(f *FilterSpec, n *store.NodeRow) string {
	if f == nil {
		return "policy"
	}
	if len(f.Layers) > 0 {
		ok := false
		for _, l := range f.Layers {
			if n.Layer == l {
				ok = true
				break
			}
		}
		if !ok {
			return "layers"
		}
	}
	for _, t := range f.ExcludeTypes {
		if n.NodeType == t {
			return "exclude_types"
		}
	}
	if f.MinConfidence > 0 && n.Confidence < f.MinConfidence {
		return "min_confidence"
	}
	if f.Name != "" && !globMatch(f.Name, n.Name) {
		return "name"
	}
	return "policy"
}

// hiddenEntryNames returns a HiddenEntry's Names: the given display names,
// sorted, but only when count is small enough (rev3 fix F5, cutoff 3) that
// naming them is still a summary, not a wall of text — nil past that
// point (the count alone is the whole story).
func hiddenEntryNames(count int, names []string) []string {
	if count > 3 || len(names) == 0 {
		return nil
	}
	out := append([]string(nil), names...)
	sort.Strings(out)
	return out
}

// hiddenSummary aggregates hidden VNodes by (layer, type, reason), sorted
// by count desc then key, so the biggest silence is named first.
func hiddenSummary(nodes []VNode) []HiddenEntry {
	type k struct{ layer, typ, reason string }
	acc := make(map[k]int)
	names := make(map[k][]string)
	signalled := make(map[k]int)
	ranked := make(map[k][]*VNode)
	for i := range nodes {
		n := &nodes[i]
		if n.RenderMode != string(salience.RenderHidden) {
			continue
		}
		reason := n.SalienceReason
		if reason == "" {
			reason = "policy"
		}
		kk := k{n.Layer, n.Type, reason}
		acc[kk]++
		names[kk] = append(names[kk], n.Name)
		if reason == reasonBudget {
			ranked[kk] = append(ranked[kk], n)
			if nodeDoubt(n) {
				signalled[kk]++
			}
		}
	}
	if len(acc) == 0 {
		return nil
	}
	out := make([]HiddenEntry, 0, len(acc))
	for kk, c := range acc {
		he := HiddenEntry{Layer: kk.layer, Type: kk.typ, Reason: kk.reason, Count: c, Names: hiddenEntryNames(c, names[kk])}
		if kk.reason == reasonBudget {
			rs := ranked[kk]
			sort.SliceStable(rs, func(a, b int) bool { return rs[a].budgetRank < rs[b].budgetRank })
			he.Names = nil
			for _, n := range rs {
				if len(he.Names) == budgetNameLimit {
					break
				}
				he.Names = append(he.Names, n.Name)
			}
			he.More = c - len(he.Names)
			he.Signalled = signalled[kk]
		}
		out = append(out, he)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Layer != out[j].Layer {
			return out[i].Layer < out[j].Layer
		}
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

// ---------- path search ----------

// shortestPath finds the shortest undirected path from→to over dependency
// edges plus EXPOSES_ENDPOINT (an endpoint ↔ its handler, task 1) —
// optionally restricted to the allow set of raw edge types — but never
// CONTAINS or flow edges (TRIGGERS_FLOW, REQUIRES). Plain BFS; among
// multiple shortest paths the choice is deterministic: each node's
// neighbors are visited in lexicographic node-key order, and the first
// parent to discover a node wins. Returns the ordered node ids and the set
// of unordered consecutive pairs, or (nil, nil) when no path exists.
func shortestPath(from, to int64, edges []store.EdgeRow, nodeByID map[int64]*store.NodeRow, allow map[string]bool) ([]int64, map[[2]int64]bool) {
	return shortestPathSets(map[int64]bool{from: true}, map[int64]bool{to: true}, edges, nodeByID, allow)
}

// shortestPathSets is shortestPath between SETS: the shortest path from any
// source to any target (multi-source BFS). Sources are seeded in sorted
// node-key order so ties resolve deterministically.
func shortestPathSets(from, to map[int64]bool, edges []store.EdgeRow, nodeByID map[int64]*store.NodeRow, allow map[string]bool) ([]int64, map[[2]int64]bool) {
	for id := range from {
		if to[id] {
			return []int64{id}, map[[2]int64]bool{}
		}
	}

	adj := make(map[int64][]int64)
	for i := range edges {
		e := &edges[i]
		// A path walks EXPOSES_ENDPOINT (task 1) but not CONTAINS or flow
		// edges — those still don't answer "how does a request get from A
		// to B".
		if (hierarchyKinds[e.EdgeType] && e.EdgeType != "EXPOSES_ENDPOINT") || flowKinds[e.EdgeType] {
			continue
		}
		if allow != nil && !allow[e.EdgeType] {
			continue
		}
		adj[e.FromNodeID] = append(adj[e.FromNodeID], e.ToNodeID)
		adj[e.ToNodeID] = append(adj[e.ToNodeID], e.FromNodeID)
	}
	for id := range adj {
		ns := adj[id]
		sort.Slice(ns, func(i, j int) bool { return nodeByID[ns[i]].NodeKey < nodeByID[ns[j]].NodeKey })
	}

	sources := make([]int64, 0, len(from))
	for id := range from {
		if nodeByID[id] != nil {
			sources = append(sources, id)
		}
	}
	sort.Slice(sources, func(i, j int) bool { return nodeByID[sources[i]].NodeKey < nodeByID[sources[j]].NodeKey })
	parent := map[int64]int64{}
	for _, id := range sources {
		parent[id] = id
	}
	queue := append([]int64(nil), sources...)
	found := false
	var hit int64
	for len(queue) > 0 && !found {
		cur := queue[0]
		queue = queue[1:]
		for _, nb := range adj[cur] {
			if _, seen := parent[nb]; seen {
				continue
			}
			parent[nb] = cur
			if to[nb] {
				found, hit = true, nb
				break
			}
			queue = append(queue, nb)
		}
	}
	if !found {
		return nil, nil
	}

	var rev []int64
	for id := hit; ; id = parent[id] {
		rev = append(rev, id)
		if parent[id] == id {
			break
		}
	}
	order := make([]int64, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		order = append(order, rev[i])
	}
	pairs := make(map[[2]int64]bool, len(order)-1)
	for i := 0; i+1 < len(order); i++ {
		a, b := order[i], order[i+1]
		if a > b {
			a, b = b, a
		}
		pairs[[2]int64{a, b}] = true
	}
	return order, pairs
}

// pathPos2bool turns the path-position index into a membership set.
func pathPos2bool(pos map[int64]int) map[int64]bool {
	out := make(map[int64]bool, len(pos))
	for id := range pos {
		out[id] = true
	}
	return out
}

// proofsOfEdges decides, for every edge, how it is known (edgeProofOf): from
// its evidence rows, or from its derivation kind when it has none.
func proofsOfEdges(st *store.Store, edges []store.EdgeRow, edgeSum map[int64]store.EvidenceSummary) (map[int64]EdgeProof, error) {
	ids := make([]int64, 0, len(edges))
	for i := range edges {
		ids = append(ids, edges[i].EdgeID)
	}
	ev, err := st.ListEvidenceByEdgeIDs(ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]EdgeProof, len(ids))
	for i := range edges {
		out[edges[i].EdgeID] = edgeProofOf(&edges[i], ev[edges[i].EdgeID])
	}
	return out, nil
}

// finishFoldedArrow runs once the arrow is complete. A folded arrow (more
// than one graph edge behind it) reports its counts instead of the minimum
// of its parts' trust and confidence.
func finishFoldedArrow(e *VEdge) {
	if e.Parts > 1 {
		e.Trust, e.Confidence = 0, 0
	}
}

// externalOptsFor builds the classifier options of a domain's external
// systems: the product's declared externals and the names of the domain's own
// code (an external named like a local component is noise).
func externalOptsFor(nodeByID map[int64]*store.NodeRow, domain string) manifestkind.ExternalOpts {
	ext := manifestkind.ExternalOpts{LocalNames: map[string]bool{}}
	var product *store.NodeRow
	for _, n := range nodeByID {
		if n.DomainKey != domain {
			continue
		}
		if n.Layer == "code" {
			ext.LocalNames[strings.ToLower(n.Name)] = true
		}
		if isProductNode(n) && (product == nil || n.NodeKey < product.NodeKey) {
			product = n
		}
	}
	ext.Vendors, ext.InternalSuffixes = productExternals(product)
	return ext
}

// alignC1ServiceCount makes the system box count the services the C2 of the
// same domain draws. C2's post-rules (empty, unowned, ...) hide services the
// raw member count still holds ("6 services" over 5 cards), so the C2 is
// built and its drawn service groups are the truth. The count is the
// intersection of the box's own members (own: what groupStatsFor counted)
// and the services C2 draws; a service the box never counted (filtered out,
// carved out by a pin) cannot change it.
func alignC1ServiceCount(st *store.Store, view *View, domain string, own map[string]bool) error {
	var box *VGroup
	for i := range view.Groups {
		if view.Groups[i].Key == domain {
			box = &view.Groups[i]
		}
	}
	if box == nil || box.Stats["services"] == 0 {
		return nil
	}
	c2, err := BuildPreset(st, "c2", domain, "")
	if err != nil {
		return err
	}
	count := 0
	for _, g := range c2.Groups {
		if g.Kind == "service" && own[g.Key] {
			count++
		}
	}
	if count == 0 {
		delete(box.Stats, "services")
	} else {
		box.Stats["services"] = count
	}
	return nil
}
