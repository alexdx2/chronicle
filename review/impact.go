package review

import (
	"fmt"
	"sort"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/store"
)

// Kind values a SystemRef can carry — a closed, three-member vocabulary
// (SystemRef.Kind is a plain string, per the brief's own type, not a named
// type: these are unexported convenience constants for this file's own use,
// not a public enum).
const (
	kindService        = "service"
	kindExternalSystem = "external_system"
	kindDomain         = "domain"
)

// PathStep is one hop of a SystemImpact's path: the node reached, by name,
// and the edge type that reached it.
type PathStep struct{ Node, Edge string }

// SystemRef names one collapsed system — a service, an external boundary, or
// (the catch-all) a top-level graph node that is neither: a bare domain
// concept, an infra node, or anything else ownershipMap never attributes to
// a service.
type SystemRef struct{ Kind, Key, Name, Repo, Domain string }

// SystemImpact is one system reachable from a seed, collapsed from
// (possibly several) raw graph nodes down to the system that owns them.
type SystemImpact struct {
	System     SystemRef
	Path       []PathStep
	Confidence float64
}

// ImpactQuerier abstracts the impact BFS + collapsing step Analyze needs,
// over one graph version (base or head). CoreImpactQuerier is the single-repo
// implementation; a federated implementation (chronicle-pro, Task 15) can
// satisfy the same interface over a FederatedGraph.
type ImpactQuerier interface {
	// QueryImpact walks depth hops of reverse dependency edges from
	// seedNodeKey and collapses every reached node to the system that owns
	// it, deduplicated by SystemRef.Key (keeping the shortest path).
	QueryImpact(seedNodeKey string, depth int) ([]SystemImpact, error)
	// TopicSubscribers collapses every active CONSUMES_TOPIC edge onto
	// topicNodeKey to the system that owns the subscribing node.
	TopicSubscribers(topicNodeKey string) ([]SystemImpact, error)
	// Collapse resolves a bare node_key (no traversal) to the SystemRef that
	// owns it — the same collapsing step QueryImpact/TopicSubscribers apply
	// to each result, exposed standalone for Analyze's direct-counterpart
	// findings (finding.go).
	Collapse(nodeKey string) (SystemRef, error)
}

// CoreImpactQuerier is the single-repo ImpactQuerier, backed directly by a
// *graph.Graph (and, through it, its *store.Store).
type CoreImpactQuerier struct{ Graph *graph.Graph }

var _ ImpactQuerier = CoreImpactQuerier{}

// QueryImpact runs graph.Graph.QueryImpact (a reverse BFS: who depends on
// seed) and collapses each ImpactEntry to the system that owns it.
//
// Performance note (see task-11-report.md): this calls viewmodel.OwnershipMap
// ONCE per query, building one map for every entry in the result to look
// itself up against — never viewmodel.OwningService per entry, which would
// rebuild the whole graph's ownership map once per impacted node
// (O(results × graph size) instead of O(graph size)).
func (q CoreImpactQuerier) QueryImpact(seed string, depth int) ([]SystemImpact, error) {
	res, err := q.Graph.QueryImpact(seed, graph.ImpactOptions{MaxDepth: depth, TopK: -1})
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.QueryImpact: %w", err)
	}
	if len(res.Impacts) == 0 {
		return nil, nil
	}

	st := q.Graph.Store()
	own, err := viewmodel.OwnershipMap(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.QueryImpact: ownership: %w", err)
	}
	idx, err := nodeIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.QueryImpact: node index: %w", err)
	}

	fi, err := buildFlowIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.QueryImpact: flow triggers: %w", err)
	}

	bestDepth := make(map[string]int, len(res.Impacts))
	best := make(map[string]SystemImpact, len(res.Impacts))
	for _, entry := range res.Impacts {
		refs, ok := collapseAll(own, idx, fi, entry.NodeKey)
		if !ok {
			continue
		}
		for _, ref := range refs {
			if prev, seen := bestDepth[ref.Key]; seen && prev <= entry.Depth {
				continue
			}
			bestDepth[ref.Key] = entry.Depth
			best[ref.Key] = SystemImpact{
				System:     ref,
				Path:       pathStepsFromEntry(entry, idx),
				Confidence: entry.TrustChain,
			}
		}
	}
	return sortedImpacts(best), nil
}

// TopicSubscribers finds every active CONSUMES_TOPIC edge onto topic
// directly (ListEdges, not a BFS — the brief's more precise reuse of
// expandTopicConsumers's IDEA, "a topic's consumers are nodes with a
// CONSUMES_TOPIC edge onto it", rather than that function's own
// QueryImpact-based traversal, which is shaped for a different, older
// reporting path) and collapses each subscriber to its owning system.
func (q CoreImpactQuerier) TopicSubscribers(topic string) ([]SystemImpact, error) {
	st := q.Graph.Store()
	topicNode, err := st.GetNodeByKey(topic)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicSubscribers: %w", err)
	}

	active := true
	edges, err := st.ListEdges(store.EdgeFilter{ToNodeID: topicNode.NodeID, EdgeType: "CONSUMES_TOPIC", Active: &active})
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicSubscribers: list edges: %w", err)
	}
	if len(edges) == 0 {
		return nil, nil
	}

	own, err := viewmodel.OwnershipMap(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicSubscribers: ownership: %w", err)
	}
	idx, err := nodeIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicSubscribers: node index: %w", err)
	}
	fi, err := buildFlowIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicSubscribers: flow triggers: %w", err)
	}

	best := make(map[string]SystemImpact, len(edges))
	for _, e := range edges {
		refs, ok := collapseAll(own, idx, fi, e.FromNodeKey)
		if !ok {
			continue
		}
		for _, ref := range refs {
			if _, dup := best[ref.Key]; dup {
				// Two different subscriber nodes owned by the same system: one
				// entry per SYSTEM, like QueryImpact's own dedup — first one
				// found wins (every candidate has an identical one-step Path
				// shape, so there is no "shorter path" to prefer between them).
				continue
			}
			best[ref.Key] = SystemImpact{
				System:     ref,
				Path:       []PathStep{{Node: topicNode.Name, Edge: "CONSUMES_TOPIC"}},
				Confidence: e.TrustScore,
			}
		}
	}
	return sortedImpacts(best), nil
}

// TopicPublisherQuerier is the optional second half of TopicSubscribers: it
// lets Analyze say "this topic has no publisher in the graph". A querier that
// does not implement it (a federated one, a test fake) simply never produces
// that note.
type TopicPublisherQuerier interface {
	// TopicPublishers collapses every active PUBLISHES_TOPIC edge onto
	// topicNodeKey to the system that owns the publishing node.
	TopicPublishers(topicNodeKey string) ([]SystemImpact, error)
}

var _ TopicPublisherQuerier = CoreImpactQuerier{}

// TopicPublishers is TopicSubscribers' mirror over PUBLISHES_TOPIC edges.
func (q CoreImpactQuerier) TopicPublishers(topic string) ([]SystemImpact, error) {
	st := q.Graph.Store()
	topicNode, err := st.GetNodeByKey(topic)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicPublishers: %w", err)
	}
	active := true
	edges, err := st.ListEdges(store.EdgeFilter{ToNodeID: topicNode.NodeID, EdgeType: "PUBLISHES_TOPIC", Active: &active})
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicPublishers: list edges: %w", err)
	}
	if len(edges) == 0 {
		return nil, nil
	}
	own, err := viewmodel.OwnershipMap(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicPublishers: ownership: %w", err)
	}
	idx, err := nodeIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicPublishers: node index: %w", err)
	}
	fi, err := buildFlowIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: CoreImpactQuerier.TopicPublishers: flow triggers: %w", err)
	}
	best := make(map[string]SystemImpact, len(edges))
	for _, e := range edges {
		refs, ok := collapseAll(own, idx, fi, e.FromNodeKey)
		if !ok {
			continue
		}
		for _, ref := range refs {
			if _, dup := best[ref.Key]; dup {
				continue
			}
			best[ref.Key] = SystemImpact{
				System:     ref,
				Path:       []PathStep{{Node: topicNode.Name, Edge: "PUBLISHES_TOPIC"}},
				Confidence: e.TrustScore,
			}
		}
	}
	return sortedImpacts(best), nil
}

// Collapse resolves nodeKey with no traversal: OwningService's single-lookup
// case (see its own doc comment) — fine to call directly here since Collapse
// itself is a single lookup, never a per-entry step inside a larger loop.
func (q CoreImpactQuerier) Collapse(nodeKey string) (SystemRef, error) {
	return collapseOne(q.Graph.Store(), nodeKey)
}

// collapseOne resolves one node against the whole store. It builds the same
// ownership/node/flow indexes the batch path uses and runs the same resolver,
// so a node collapses to the same systems however it is asked. It returns the
// first of them (by key); CollapseAll returns every one.
func collapseOne(st *store.Store, nodeKey string) (SystemRef, error) {
	refs, err := collapseAllInStore(st, nodeKey)
	if err != nil {
		return SystemRef{}, err
	}
	return refs[0], nil
}

func collapseAllInStore(st *store.Store, nodeKey string) ([]SystemRef, error) {
	own, err := viewmodel.OwnershipMap(st)
	if err != nil {
		return nil, fmt.Errorf("review: collapse %s: ownership: %w", nodeKey, err)
	}
	idx, err := nodeIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: collapse %s: node index: %w", nodeKey, err)
	}
	fi, err := buildFlowIndex(st)
	if err != nil {
		return nil, fmt.Errorf("review: collapse %s: flow index: %w", nodeKey, err)
	}
	refs, ok := collapseAll(own, idx, fi, nodeKey)
	if !ok {
		return nil, fmt.Errorf("review: collapse %s: %w", nodeKey, store.ErrNotFound)
	}
	return refs, nil
}

// CollapseAll is Collapse that returns every system the node belongs to. It
// differs from Collapse only for a flow triggered by an async topic or queue
// that several services consume: each consumer is a system the flow runs in.
func (q CoreImpactQuerier) CollapseAll(nodeKey string) ([]SystemRef, error) {
	return collapseAllInStore(q.Graph.Store(), nodeKey)
}

// flowIndex holds, built once per query, what a flow node collapses through:
// the triggers of each flow (TRIGGERS_FLOW sources) and, for an async
// topic/queue trigger, the nodes that handle it.
type flowIndex struct {
	triggers map[string][]string // flow node key -> trigger node keys, sorted
	handlers map[string][]string // topic/queue key -> consumer keys, sorted; publishers only when it has no consumer
}

func buildFlowIndex(st *store.Store) (*flowIndex, error) {
	active := true
	fi := &flowIndex{triggers: map[string][]string{}, handlers: map[string][]string{}}
	edges, err := st.ListEdges(store.EdgeFilter{EdgeType: "TRIGGERS_FLOW", Active: &active})
	if err != nil {
		return nil, fmt.Errorf("review: flowIndex: %w", err)
	}
	for _, e := range edges {
		fi.triggers[e.ToNodeKey] = append(fi.triggers[e.ToNodeKey], e.FromNodeKey)
	}
	byEdge := map[string]map[string][]string{}
	for _, et := range []string{"CONSUMES_TOPIC", "PUBLISHES_TOPIC"} {
		tedges, err := st.ListEdges(store.EdgeFilter{EdgeType: et, Active: &active})
		if err != nil {
			return nil, fmt.Errorf("review: flowIndex %s: %w", et, err)
		}
		m := map[string][]string{}
		for _, te := range tedges {
			m[te.ToNodeKey] = append(m[te.ToNodeKey], te.FromNodeKey)
		}
		byEdge[et] = m
	}
	for topic, cs := range byEdge["CONSUMES_TOPIC"] {
		fi.handlers[topic] = cs
	}
	for topic, ps := range byEdge["PUBLISHES_TOPIC"] {
		if _, has := fi.handlers[topic]; !has {
			fi.handlers[topic] = ps
		}
	}
	for k := range fi.triggers {
		sort.Strings(fi.triggers[k])
	}
	for k := range fi.handlers {
		sort.Strings(fi.handlers[k])
	}
	return fi, nil
}

// collapseAll resolves nodeKey to the systems that own it: an owned node to
// its owning service; a flow node to whatever collapses its triggers — an
// endpoint, or every consumer of an async topic/queue that no service owns —
// and anything else unowned to itself, typed by NodeType. ok is false only
// when the node is unknown. The result is sorted by Key and has no duplicates.
func collapseAll(own, idx map[string]*store.NodeRow, fi *flowIndex, nodeKey string) ([]SystemRef, bool) {
	return collapseAllDepth(own, idx, fi, nodeKey, 0)
}

func collapseAllDepth(own, idx map[string]*store.NodeRow, fi *flowIndex, nodeKey string, depth int) ([]SystemRef, bool) {
	if svc, ok := own[nodeKey]; ok {
		return []SystemRef{systemRefFromNode(svc, kindService)}, true
	}
	n, ok := idx[nodeKey]
	if !ok {
		return nil, false
	}
	if n.Layer == "flow" && depth < 4 && fi != nil {
		seen := map[string]SystemRef{}
		add := func(key string) {
			if refs, ok := collapseAllDepth(own, idx, fi, key, depth+1); ok {
				for _, r := range refs {
					seen[r.Key] = r
				}
			}
		}
		for _, trigger := range fi.triggers[nodeKey] {
			tn := idx[trigger]
			if tn != nil && tn.Layer == "contract" && (tn.NodeType == "topic" || tn.NodeType == "queue") {
				if _, owned := own[trigger]; !owned && len(fi.handlers[trigger]) > 0 {
					for _, h := range fi.handlers[trigger] {
						add(h)
					}
					continue
				}
			}
			add(trigger)
		}
		if len(seen) > 0 {
			out := make([]SystemRef, 0, len(seen))
			for _, r := range seen {
				out = append(out, r)
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
			return out, true
		}
	}
	return []SystemRef{systemRefFromNode(n, kindForUnowned(n))}, true
}

// kindForUnowned decides the SystemRef.Kind for a node ownershipMap never
// attributed to a service: a node explicitly marked as living outside this
// graph (NodeType "external_system", the same check graph/review_report.go's
// isExternalImpact uses) is Kind "external_system"; a node that IS itself a
// service (ownershipMap never assigns a service its own self as "owner") is
// Kind "service"; everything else — a bare domain concept, an infra node,
// anything ownershipMap's containment/path/name rules never reached — falls
// to the catch-all Kind "domain", matching OwningService's own doc comment
// ("ok=false — узел ничей (домен верхнего уровня)").
func kindForUnowned(n *store.NodeRow) string {
	switch {
	case n.NodeType == "external_system":
		return kindExternalSystem
	case n.Layer == "service" && n.NodeType == "service":
		return kindService
	default:
		return kindDomain
	}
}

func systemRefFromNode(n *store.NodeRow, kind string) SystemRef {
	return SystemRef{Kind: kind, Key: n.NodeKey, Name: n.Name, Repo: n.RepoName, Domain: n.DomainKey}
}

// nodeIndex lists every current node in st, keyed by its own node_key — the
// one full-graph pass QueryImpact/TopicSubscribers each make once per query
// (alongside viewmodel.OwnershipMap's own pass) to resolve Repo/Domain/Name
// for an unowned entry and human-readable names for every PathStep hop,
// without a per-entry store round trip.
func nodeIndex(st *store.Store) (map[string]*store.NodeRow, error) {
	nodes, err := st.ListNodes(store.NodeFilter{})
	if err != nil {
		return nil, err
	}
	idx := make(map[string]*store.NodeRow, len(nodes))
	for i := range nodes {
		idx[nodes[i].NodeKey] = &nodes[i]
	}
	return idx, nil
}

// pathStepsFromEntry zips entry.Path against entry.EdgeTypes: Path is node
// keys from the seed to this entry INCLUDING the seed itself as element 0
// (confirmed empirically against graph/impact.go's own construction — see
// task-11-report.md), so the seed is sliced off first, leaving exactly
// len(EdgeTypes) keys to zip 1:1 against the edge types that reached them.
func pathStepsFromEntry(entry graph.ImpactEntry, idx map[string]*store.NodeRow) []PathStep {
	keys := entry.Path
	if len(keys) > 0 {
		keys = keys[1:]
	}
	n := len(keys)
	if len(entry.EdgeTypes) < n {
		n = len(entry.EdgeTypes)
	}
	steps := make([]PathStep, 0, n)
	for i := 0; i < n; i++ {
		steps = append(steps, PathStep{Node: nodeName(idx, keys[i]), Edge: entry.EdgeTypes[i]})
	}
	return steps
}

func nodeName(idx map[string]*store.NodeRow, key string) string {
	if n, ok := idx[key]; ok {
		return n.Name
	}
	return key
}

// sortedImpacts flattens a System.Key -> SystemImpact map into a
// deterministically ordered slice (sorted by System.Key) — QueryImpact and
// TopicSubscribers both dedup into a map first, and map iteration order is
// not stable, so callers (and tests) need a fixed order from here on.
func sortedImpacts(m map[string]SystemImpact) []SystemImpact {
	out := make([]SystemImpact, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].System.Key < out[j].System.Key })
	return out
}
