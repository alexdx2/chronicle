package graph

import (
	"fmt"
	"math"
	"sort"

	"github.com/alexdx2/chronicle-core/store"
)

// ImpactOptions controls the impact query behavior.
// DefaultImpactTopK and MaxImpactTopK bound the Impacts a tool caller can ask
// for: 0 (or below) means the default, anything above the maximum is the maximum.
const (
	DefaultImpactTopK = 50
	MaxImpactTopK     = 500
)

// ClampTopK turns a top_k that came from a tool caller into one QueryImpact may
// receive: non-positive is the default, above MaxImpactTopK is the maximum. A
// negative TopK means "all" to QueryImpact itself, so a caller's value must
// never reach it unclamped.
func ClampTopK(callerTopK int) int {
	switch {
	case callerTopK <= 0:
		return DefaultImpactTopK
	case callerTopK > MaxImpactTopK:
		return MaxImpactTopK
	}
	return callerTopK
}

type ImpactOptions struct {
	MaxDepth int
	MinScore float64
	// TopK caps Impacts. 0 = DefaultImpactTopK; negative = all results within
	// MaxDepth, for internal callers only (a review report, a diagram): input
	// from a tool caller goes through ClampTopK first.
	TopK              int
	DerivationFilter  []string
	IncludeStructural bool
}

// ImpactEntry represents a single impacted node in the result.
type ImpactEntry struct {
	NodeKey     string   `json:"node_key"`
	Name        string   `json:"name"`
	Layer       string   `json:"layer"`
	NodeType    string   `json:"node_type"`
	Depth       int      `json:"depth"`
	ImpactScore float64  `json:"impact_score"`
	TrustChain  float64  `json:"trust_chain"`
	Path        []string `json:"path"`
	EdgeTypes   []string `json:"edge_types"`
	// Precision is set only for field-seeded queries: "field" = reached via an
	// explicit READS_FIELD/WRITES_FIELD edge; "model" = reached through the
	// parent model (potential impact — no field-level usage edge exists yet).
	Precision string `json:"precision,omitempty"`
}

// SurfaceEntry represents an endpoint or topic exposed by an impacted node.
type SurfaceEntry struct {
	Repo      string `json:"repo,omitempty"` // Owning repository in a federated result.
	NodeKey   string `json:"node_key"`
	Name      string `json:"name"`
	ExposedBy string `json:"exposed_by"`
}

// AffectedSurface contains endpoints and topics reachable from impacted nodes.
type AffectedSurface struct {
	Endpoints []SurfaceEntry `json:"endpoints"`
	Topics    []SurfaceEntry `json:"topics"`
}

// ImpactResult holds the full result of an impact query.
type ImpactResult struct {
	ChangedNode     string          `json:"changed_node"`
	Impacts         []ImpactEntry   `json:"impacts"`
	AffectedSurface AffectedSurface `json:"affected_surface"`
	// TotalImpacted counts every node reached (above MinScore) before TopK
	// capped Impacts; len(Impacts) is what was returned and Truncated says
	// the two differ. AffectedSurface covers all of them, not just Impacts.
	TotalImpacted   int  `json:"total_impacted"`
	MaxDepthReached int  `json:"max_depth_reached"`
	Truncated       bool `json:"truncated,omitempty"`
	// PrecisionNote explains the precision labels; set only for field seeds.
	PrecisionNote string `json:"precision_note,omitempty"`
}

// QueryImpact performs a reverse BFS from changedNodeKey, finding all nodes
// that would be impacted if the changed node changes.
func (g *Graph) QueryImpact(changedNodeKey string, opts ImpactOptions) (*ImpactResult, error) {
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 10
	}
	topK := opts.TopK
	if topK == 0 {
		topK = 50
	}

	policy := g.reg.TraversalPolicy()

	// Build derivation filter set.
	filterSet := make(map[string]bool, len(opts.DerivationFilter))
	for _, d := range opts.DerivationFilter {
		filterSet[d] = true
	}

	// Get the starting node.
	startNode, err := g.store.GetNodeByKey(changedNodeKey)
	if err != nil {
		return nil, fmt.Errorf("QueryImpact: %w", err)
	}

	// Field mode: a data:field seed additionally hops up HAS_FIELD to the
	// parent model once (structural edges are otherwise never traversed) and
	// labels every entry with how precisely it is known to depend on the field.
	fieldMode := startNode.Layer == "data" && startNode.NodeType == "field"

	type queueItem struct {
		nodeID       int64
		depth        int
		pathKeys     []string // node keys from start to this node
		edgeTypes    []string // edge types traversed
		scoreProduct float64  // product of confidences so far
		precision    string   // field-mode label inherited along the path
	}

	visited := map[int64]bool{startNode.NodeID: true}
	queue := []queueItem{{
		nodeID:       startNode.NodeID,
		depth:        0,
		pathKeys:     []string{changedNodeKey},
		edgeTypes:    []string{},
		scoreProduct: 1.0,
	}}

	var impacts []ImpactEntry
	impactedID := map[string]int64{} // node key -> id, for the affected surface
	maxDepthReached := 0

	active := true

	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]

		if item.depth >= opts.MaxDepth {
			continue
		}

		// Find incoming edges: edges where ToNodeID = current node.
		edges, err := g.store.ListEdges(store.EdgeFilter{
			ToNodeID: item.nodeID,
			Active:   &active,
		})
		if err != nil {
			return nil, fmt.Errorf("QueryImpact ListEdges: %w", err)
		}

		for _, edge := range edges {
			// Field-mode parent hop: from the seed field, HAS_FIELD (model →
			// field) is the one structural edge worth crossing — the parent
			// model IS impacted when its field changes, and continuing from it
			// reaches model-level consumers.
			viaParentModel := fieldMode && item.depth == 0 && edge.EdgeType == "HAS_FIELD"

			// Check traversal policy.
			if !viaParentModel {
				if !opts.IncludeStructural && policy.IsStructural(edge.EdgeType) {
					continue
				}
				if !policy.AllowsReverseImpact(edge.EdgeType) {
					continue
				}
			}

			// Apply derivation filter.
			if len(filterSet) > 0 && !filterSet[edge.DerivationKind] {
				continue
			}

			// SQ-Contract 2 axis 2: impact math is runtime-only — a
			// manifest-declared (not code-evidenced) dependency is not proof
			// the target is actually used, so it must not carry blast radius.
			// (Structural/non-dependency edges like HAS_FIELD never set
			// dependency_source, so this is a no-op for the field-mode hop.)
			if !IsRuntimeDep(edge) {
				continue
			}

			nextID := edge.FromNodeID
			if visited[nextID] {
				continue
			}
			visited[nextID] = true

			// Get node info.
			node, err := g.store.GetNodeByID(nextID)
			if err != nil {
				return nil, fmt.Errorf("QueryImpact GetNodeByID %d: %w", nextID, err)
			}

			nextDepth := item.depth + 1
			if nextDepth > maxDepthReached {
				maxDepthReached = nextDepth
			}

			// Field-mode precision label: decided at the first hop, inherited
			// by everything downstream of that hop.
			precision := item.precision
			if fieldMode && item.depth == 0 {
				if viaParentModel {
					precision = "model"
				} else {
					precision = "field"
				}
			}

			// Compute impact score: 100 * Π(trust_score) * 0.95^(depth-1)
			newScoreProduct := item.scoreProduct * edge.TrustScore
			score := 100.0 * newScoreProduct * math.Pow(0.95, float64(nextDepth-1))
			score = math.Round(score*100) / 100 // round to 2 decimal places

			// Build path and edge types.
			newPath := make([]string, len(item.pathKeys)+1)
			copy(newPath, item.pathKeys)
			newPath[len(item.pathKeys)] = node.NodeKey

			newEdgeTypes := make([]string, len(item.edgeTypes)+1)
			copy(newEdgeTypes, item.edgeTypes)
			newEdgeTypes[len(item.edgeTypes)] = edge.EdgeType

			impactedID[node.NodeKey] = nextID
			impacts = append(impacts, ImpactEntry{
				NodeKey:     node.NodeKey,
				Name:        node.Name,
				Layer:       node.Layer,
				NodeType:    node.NodeType,
				Depth:       nextDepth,
				ImpactScore: score,
				TrustChain:  math.Round(newScoreProduct*1000) / 1000,
				Path:        newPath,
				EdgeTypes:   newEdgeTypes,
				Precision:   precision,
			})

			queue = append(queue, queueItem{
				nodeID:       nextID,
				depth:        nextDepth,
				pathKeys:     newPath,
				edgeTypes:    newEdgeTypes,
				scoreProduct: newScoreProduct,
				precision:    precision,
			})
		}
	}

	// Filter by MinScore.
	filtered := impacts[:0]
	for _, imp := range impacts {
		if imp.ImpactScore >= opts.MinScore {
			filtered = append(filtered, imp)
		}
	}
	impacts = filtered

	// Sort by score descending, then depth ascending.
	sort.Slice(impacts, func(i, j int) bool {
		if impacts[i].ImpactScore != impacts[j].ImpactScore {
			return impacts[i].ImpactScore > impacts[j].ImpactScore
		}
		return impacts[i].Depth < impacts[j].Depth
	})

	// Compute affected surface before TopK slicing so callers receive the full
	// blast-radius surface even when Impacts is capped.
	surface, err := g.collectAffectedSurface(startNode.NodeID, impacts, impactedID)
	if err != nil {
		return nil, fmt.Errorf("QueryImpact affected surface: %w", err)
	}

	// Apply TopK.
	totalImpacted := len(impacts)
	if topK > 0 && len(impacts) > topK {
		impacts = impacts[:topK]
	}

	result := &ImpactResult{
		ChangedNode:     changedNodeKey,
		Impacts:         impacts,
		AffectedSurface: surface,
		TotalImpacted:   totalImpacted,
		Truncated:       len(impacts) < totalImpacted,
		MaxDepthReached: maxDepthReached,
	}
	if fieldMode {
		result.PrecisionNote = "precision=field: code names this exact field (READS_FIELD/WRITES_FIELD). " +
			"precision=model: reached through the parent model — potential impact until field-level usage edges exist."
	}
	return result, nil
}

// surfaceEdgeTypes defines which forward edge types reveal affected surface.
var surfaceEdgeTypes = map[string]string{
	"EXPOSES_ENDPOINT": "endpoints",
	"PUBLISHES_TOPIC":  "topics",
}

// collectAffectedSurface follows forward EXPOSES_ENDPOINT and PUBLISHES_TOPIC
// edges from all impacted nodes (and the changed node itself) to find the
// externally visible surface affected by the change. It reads the edges of
// each surface kind in one query per kind and the names of what they reach in
// one more, whatever the number of impacted nodes (it used to ask the store
// twice per impacted node). idByKey maps an impacted node key to its id.
func (g *Graph) collectAffectedSurface(changedNodeID int64, impacts []ImpactEntry, idByKey map[string]int64) (AffectedSurface, error) {
	type owner struct {
		id  int64
		key string
	}
	owners := []owner{{changedNodeID, "(changed)"}}
	isOwner := map[int64]bool{changedNodeID: true}
	for _, imp := range impacts {
		id, ok := idByKey[imp.NodeKey]
		if !ok || isOwner[id] {
			continue
		}
		isOwner[id] = true
		owners = append(owners, owner{id, imp.NodeKey})
	}

	active := true
	type surfaceEdge struct {
		edge     store.EdgeRow
		category string
	}
	byFrom := map[int64][]surfaceEdge{}
	var targetIDs []int64
	seenTarget := map[int64]bool{}
	for _, et := range []string{"EXPOSES_ENDPOINT", "PUBLISHES_TOPIC"} {
		edges, err := g.store.ListEdges(store.EdgeFilter{EdgeType: et, Active: &active})
		if err != nil {
			return AffectedSurface{}, fmt.Errorf("list %s: %w", et, err)
		}
		for _, e := range edges {
			// SQ-Contract 2 axis 2: affected surface is runtime-only, same
			// rule as QueryImpact above.
			if !isOwner[e.FromNodeID] || !IsRuntimeDep(e) {
				continue
			}
			byFrom[e.FromNodeID] = append(byFrom[e.FromNodeID], surfaceEdge{e, surfaceEdgeTypes[et]})
			if !seenTarget[e.ToNodeID] {
				seenTarget[e.ToNodeID] = true
				targetIDs = append(targetIDs, e.ToNodeID)
			}
		}
	}
	names, err := g.store.NodeNamesByIDs(targetIDs)
	if err != nil {
		return AffectedSurface{}, err
	}

	seen := map[int64]bool{}
	var endpoints []SurfaceEntry
	var topics []SurfaceEntry
	for _, o := range owners {
		for _, se := range byFrom[o.id] {
			e := se.edge
			name, found := names[e.ToNodeID]
			if !found {
				return AffectedSurface{}, fmt.Errorf("missing surface node %d", e.ToNodeID)
			}
			if seen[e.ToNodeID] {
				continue
			}
			seen[e.ToNodeID] = true
			entry := SurfaceEntry{NodeKey: e.ToNodeKey, Name: name, ExposedBy: o.key}
			if se.category == "endpoints" {
				endpoints = append(endpoints, entry)
			} else {
				topics = append(topics, entry)
			}
		}
	}

	return AffectedSurface{
		Endpoints: endpoints,
		Topics:    topics,
	}, nil
}
