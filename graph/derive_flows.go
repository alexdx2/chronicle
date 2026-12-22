package graph

import (
	"encoding/json"
	"errors"
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
)

// maxInjectDepth caps the BFS transitive-closure over INJECTS edges to prevent
// runaway traversal in pathological graphs.
const maxInjectDepth = 6

// hubInDegreeThreshold: providers injected by this many components or more are
// hubs (prisma, logger, config) — every flow "requires" them, which is noise.
// Field-measured on otopoint: hubs of in-degree 200-450 made derived REQUIRES
// 87% of all edges. Hubs stay traversable but are dropped from REQUIRES output.
const hubInDegreeThreshold = 20

// maxFlowRequires caps derived REQUIRES per flow, closest-first (BFS order):
// a flow "requiring" 45 providers says nothing; the ~15 nearest say plenty.
const maxFlowRequires = 15

// maxUnscopedControllerEndpoints guards against cloning a mega-controller's full
// constructor DI graph onto every single endpoint when the controller exposes
// many routes without method-level call-site scoping.
const maxUnscopedControllerEndpoints = 8

// leaveMegaControllerEndpoints is the count at or below which a controller
// leaves the mega mode (hysteresis, see DeriveFlows).
const leaveMegaControllerEndpoints = 6

// staticAssetExts are the true asset types a web server serves as files:
// images, fonts, style sheets, source maps, favicons and the wasm a page loads.
// staticScriptExts are scripts: they count as assets under a conventional
// static directory or as a UI entry, never as a root-level file ("GET /sw.js"
// could be a route). Documents and media (.pdf, .zip, .csv, .mp4, .html, .json,
// ...) are NOT assets: they are as likely to be a generated download or a page
// ("UI /pricing.html") as a static file, so they are kept as routes.
var (
	staticAssetExts = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true,
		".ico": true, ".webp": true, ".avif": true, ".bmp": true, ".css": true,
		".map": true, ".woff": true, ".woff2": true, ".ttf": true, ".eot": true,
		".otf": true, ".wasm": true,
	}
	staticScriptExts = map[string]bool{".js": true, ".mjs": true, ".cjs": true}
	staticDirs       = map[string]bool{
		"static": true, "assets": true, "public": true, "images": true, "img": true,
		"icons": true, "fonts": true, "css": true, "js": true, "media": true,
		"dist": true, "build": true, "_next": true, "_static": true,
	}
)

// IsStaticAssetEndpointPath reports whether an endpoint display string or route
// target (e.g. "UI /mobile/android-icon-144.png" or "GET /assets/logo.svg?v=1")
// is a literal static web asset rather than a runtime API/flow entry point.
//
// It is deliberately narrow: a real route can end in a file extension
// ("GET /invoices/:id.pdf", "GET /export.zip"). A path is an asset only when it
// has no path parameter or wildcard and either
//   - sits under a conventional static directory (/assets, /static, /public,
//     /images, ...) and has an asset or script extension, or
//   - is a single root-level image/font/style file ("/favicon.ico"), or
//   - is a UI navigation entry ("UI /x/y.png") for an asset or script extension.
//
// A document or media file ("GET /static/manual.pdf", "UI /pricing.html") is
// a route, whatever its directory.
func IsStaticAssetEndpointPath(nameOrPath string) bool {
	s := strings.TrimSpace(nameOrPath)
	if s == "" {
		return false
	}
	method, rawPath := "", s
	if i := strings.IndexByte(s, ' '); i > 0 {
		method = strings.TrimSpace(s[:i])
		rawPath = strings.TrimSpace(s[i+1:])
	}
	if q := strings.IndexAny(rawPath, "?#"); q >= 0 {
		rawPath = rawPath[:q]
	}
	cleanPath := strings.ReplaceAll(rawPath, "\\", "/")
	if strings.ContainsAny(cleanPath, ":{}*[]<>$") {
		return false // a path parameter or wildcard: a route, not a file
	}
	ext := strings.ToLower(path.Ext(cleanPath))
	if ext == "" {
		return false
	}
	segs := strings.Split(strings.Trim(cleanPath, "/"), "/")
	underStaticDir := len(segs) > 1 && staticDirs[strings.ToLower(segs[0])]
	switch {
	case underStaticDir:
		return staticAssetExts[ext] || staticScriptExts[ext]
	case strings.EqualFold(method, "UI"):
		return staticAssetExts[ext] || staticScriptExts[ext]
	case len(segs) == 1:
		return staticAssetExts[ext]
	}
	return false
}

// DeriveFlows derives flow nodes deterministically from endpoint nodes in the domain.
//
// For each active contract:endpoint node:
//  1. Find its exposing component (controller/gateway) via EXPOSES_ENDPOINT.
//  2. Compute the REQUIRES set = transitive closure of active INJECTS edges from
//     that component (code-layer only, max depth 6, cycle-safe). The controller
//     itself is excluded; every reached provider is included. When the
//     controller exposes more than maxUnscopedControllerEndpoints endpoints this
//     pass derives a flow for (endpoints already claimed by a traced flow do not
//     count), the per-route closure is meaningless: each flow instead REQUIRES
//     the controller alone and carries metadata requires_mode="controller_ambiguous".
//     Traversal reaches the controller's own targets through the controller.
//     Stale derived REQUIRES edges of a flow are retired when the set changes.
//  3. Upsert a flow:use_case node with a deterministic key, and write:
//     - endpoint TRIGGERS_FLOW flow
//     - flow REQUIRES each provider in the closure
//
// The derivation kind is "inferred" (the registry's derivation_kinds list does
// not include "derived"). Confidence is 0.9.
//
// Idempotent: re-running upserts rather than duplicates (deterministic keys).
func (g *Graph) DeriveFlows(domainKey string, revisionID int64) error {
	active := true

	// Collect all active EXPOSES_ENDPOINT edges.
	exposeEdges, err := g.store.ListEdges(store.EdgeFilter{
		EdgeType: "EXPOSES_ENDPOINT",
		Active:   &active,
	})
	if err != nil {
		return err
	}
	exposeEdges = filterRuntimeEdges(exposeEdges)

	// Collect all active INJECTS edges.
	injectEdges, err := g.store.ListEdges(store.EdgeFilter{
		EdgeType: "INJECTS",
		Active:   &active,
	})
	if err != nil {
		return err
	}
	injectEdges = filterRuntimeEdges(injectEdges)

	// Build a node-ID → node_key + layer lookup (code-layer nodes for injection closure).
	// We need this because graph.UpsertEdge stores IDs but not keys in edge rows.
	allCodeNodes, err := g.store.ListNodes(store.NodeFilter{Layer: "code"})
	if err != nil {
		return err
	}
	codeNodeKey := make(map[int64]string, len(allCodeNodes))
	codeNodeLayer := make(map[int64]string, len(allCodeNodes))
	for _, n := range allCodeNodes {
		codeNodeKey[n.NodeID] = n.NodeKey
		codeNodeLayer[n.NodeID] = n.Layer
	}

	// Build a general ID→key map for all domain nodes (plus code nodes) we may reference.
	idToKey := make(map[int64]string)
	for _, n := range allCodeNodes {
		idToKey[n.NodeID] = n.NodeKey
	}
	if domainNodes, derr := g.store.ListNodes(store.NodeFilter{Domain: domainKey}); derr == nil {
		for _, n := range domainNodes {
			if n.Status == "deleted" || n.Status == "external" || n.NodeType == "external_system" || n.Layer == "flow" {
				continue
			}
			idToKey[n.NodeID] = n.NodeKey
		}
	}
	contractNodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "endpoint"})
	if err != nil {
		return err
	}
	for _, n := range contractNodes {
		idToKey[n.NodeID] = n.NodeKey
	}

	// Build adjacency (node_id → []neighbor node_id) for INJECTS edges (code-layer only).
	// We must verify both sides are code-layer nodes.
	injectAdj := make(map[int64][]int64)
	for _, e := range injectEdges {
		_, fromIsCode := codeNodeKey[e.FromNodeID]
		_, toIsCode := codeNodeKey[e.ToNodeID]
		if !fromIsCode || !toIsCode {
			continue
		}
		injectAdj[e.FromNodeID] = append(injectAdj[e.FromNodeID], e.ToNodeID)
	}

	// Build: endpoint node_id → controller node_id (from EXPOSES_ENDPOINT edges).
	endpointToController := make(map[int64]int64)
	for _, e := range exposeEdges {
		// to_node should be a contract:endpoint; from_node is the controller.
		// Check that the to_node is an endpoint in this domain.
		toKey := resolveNodeKey(g, e.ToNodeID, idToKey)
		if !strings.HasPrefix(toKey, "contract:endpoint:"+domainKey+":") {
			continue
		}
		endpointToController[e.ToNodeID] = e.FromNodeID
	}

	// Inbound INJECTS count per node — identifies hub providers.
	injectInDegree := make(map[int64]int)
	for _, e := range injectEdges {
		injectInDegree[e.ToNodeID]++
	}

	// A controller is a "mega-controller" when it exposes more than
	// maxUnscopedControllerEndpoints endpoints, ALL of them counted: tracing one
	// of its flows (which this pass then leaves alone) must not change the mode
	// of the others. Hysteresis: a controller enters the mode above
	// maxUnscopedControllerEndpoints and leaves it only at
	// leaveMegaControllerEndpoints or fewer, so one route more or less around the
	// threshold does not flip every flow of the controller on each pass; between
	// the two the stored requires_mode of its flows decides.
	ctrlEndpointCount := make(map[int64]int)
	ctrlWasMega := make(map[int64]bool)
	for _, ep := range contractNodes {
		ctrlID, ok := g.derivableEndpointController(domainKey, ep, endpointToController)
		if !ok {
			continue
		}
		ctrlEndpointCount[ctrlID]++
		if !ctrlWasMega[ctrlID] && g.flowIsControllerAmbiguous(flowKeyForEndpoint(domainKey, ep)) {
			ctrlWasMega[ctrlID] = true
		}
	}
	isMega := func(ctrlID int64) bool {
		n := ctrlEndpointCount[ctrlID]
		return n > maxUnscopedControllerEndpoints || (n > leaveMegaControllerEndpoints && ctrlWasMega[ctrlID])
	}

	// Flows derived earlier for what is now classed as a static asset or junk
	// route are retired, not left behind.
	if err := g.retireDerivedFlowsOfNonRoutes(domainKey, revisionID, contractNodes, endpointToController); err != nil {
		return err
	}

	// Process each endpoint in the domain.
	for _, ep := range contractNodes {
		if ep.Status == "deleted" || ep.Status == "stale" {
			continue
		}
		ctrlID, ok := g.derivableEndpointController(domainKey, ep, endpointToController)
		if !ok {
			continue
		}

		// requiredIDs is what this flow REQUIRES. Above the threshold the flow
		// is linked to its controller only: cloning the controller's DI closure
		// or its outbound targets onto every one of N routes says nothing about
		// which route uses which (N x M edges), and an outbound edge kind that
		// is not reverse-traversable (PUBLISHES_TOPIC, no_reverse_impact) must
		// never become reverse-reachable through a derived REQUIRES. Traversal
		// reaches the controller's targets through the controller.
		var requiredIDs []int64
		megaEndpoints := 0
		if isMega(ctrlID) {
			megaEndpoints = ctrlEndpointCount[ctrlID]
			requiredIDs = []int64{ctrlID}
		} else {
			// Compute REQUIRES closure from the controller via INJECTS, max depth 6.
			// Hubs are excluded from the output and the fan-out is capped
			// closest-first (BFS order).
			rawClosure := injectiveClosureIDs(ctrlID, injectAdj, maxInjectDepth)
			requiredIDs = make([]int64, 0, len(rawClosure))
			for _, id := range rawClosure {
				if injectInDegree[id] >= hubInDegreeThreshold {
					continue
				}
				requiredIDs = append(requiredIDs, id)
				if len(requiredIDs) == maxFlowRequires {
					break
				}
			}
		}

		// Derive flow name: lastSegment (METHOD path)
		flowName := deriveFlowName(ep.Name)

		// Deterministic flow key: strip "contract:endpoint:<domain>:" prefix to get the suffix.
		// Traced flows use the SAME key format, so both land on one node.
		flowKey := flowKeyForEndpoint(domainKey, ep)

		// A flow node claimed by traced flow evidence (or renamed by one) carries
		// richer name, REQUIRES, and steps than the derived closure. Leave them
		// alone, except restore a missing/inactive TRIGGERS_FLOW edge so an active
		// endpoint still links to its active traced flow (preserving any existing
		// inactive edge's fields and respecting non-superseded refuting evidence).
		claimed, err := g.flowClaimedByTrace(flowKey, flowName)
		if err != nil {
			return err
		}
		if claimed {
			existing, err := g.store.GetNodeByKey(flowKey)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if existing != nil && existing.Status == "active" {
				activeOnly := true
				triggers, err := g.store.ListEdges(store.EdgeFilter{
					FromNodeID: ep.NodeID,
					ToNodeID:   existing.NodeID,
					EdgeType:   "TRIGGERS_FLOW",
					Active:     &activeOnly,
				})
				if err != nil {
					return err
				}
				if len(triggers) == 0 {
					triggerEdgeKey := ep.NodeKey + "->" + flowKey + ":TRIGGERS_FLOW"
					existingEdge, err := g.store.GetEdgeByKey(triggerEdgeKey)
					if err != nil && !errors.Is(err, store.ErrNotFound) {
						return err
					}
					if existingEdge != nil {
						evs, err := g.store.ListEvidenceByEdge(existingEdge.EdgeID)
						if err != nil {
							return err
						}
						refuted := false
						for _, ev := range evs {
							if ev.EvidenceStatus != "superseded" && (store.VerificationRefutes(ev.VerificationStatus) || ev.EvidencePolarity == "negative") {
								refuted = true
								break
							}
						}
						if refuted {
							continue
						}
						restored := *existingEdge
						// Clear ValidFromRevisionID so UpsertEdge updates the row in place
						// instead of inserting a duplicate edge_key in versioned mode.
						restored.ValidFromRevisionID = 0
						restored.Active = true
						restored.LastSeenRevisionID = revisionID
						if _, err := g.store.UpsertEdge(restored); err != nil {
							return err
						}
					} else {
						if _, err := g.store.UpsertEdge(store.EdgeRow{
							EdgeKey:            triggerEdgeKey,
							FromNodeID:         ep.NodeID,
							ToNodeID:           existing.NodeID,
							FromNodeKey:        ep.NodeKey,
							ToNodeKey:          flowKey,
							EdgeType:           "TRIGGERS_FLOW",
							DerivationKind:     "inferred",
							Active:             true,
							LastSeenRevisionID: revisionID,
							Confidence:         0.9,
							Freshness:          1.0,
							TrustScore:         0.9,
							Metadata:           "{}",
						}); err != nil {
							return err
						}
						if err := g.addEdgeCreationEvidence(triggerEdgeKey, revisionID, "",
							"chronicle:derive_flows", "system_generated", ""); err != nil {
							return err
						}
					}
				}
			}
			continue
		}

		// Upsert the flow node.
		if err := g.ensureFlowNode(domainKey, revisionID, flowKey, flowName); err != nil {
			return err
		}

		// Get the flow node ID.
		flowID, err := g.store.GetNodeIDByKey(flowKey)
		if err != nil {
			continue
		}

		// Upsert TRIGGERS_FLOW: endpoint → flow
		triggerEdgeKey := ep.NodeKey + "->" + flowKey + ":TRIGGERS_FLOW"
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey:            triggerEdgeKey,
			FromNodeID:         ep.NodeID,
			ToNodeID:           flowID,
			FromNodeKey:        ep.NodeKey,
			ToNodeKey:          flowKey,
			EdgeType:           "TRIGGERS_FLOW",
			DerivationKind:     "inferred",
			Active:             true,
			LastSeenRevisionID: revisionID,
			Confidence:         0.9,
			Freshness:          1.0,
			TrustScore:         0.9,
			Metadata:           "{}",
		}); err != nil {
			return err
		}
		if err := g.addEdgeCreationEvidence(triggerEdgeKey, revisionID, "",
			"chronicle:derive_flows", "system_generated", ""); err != nil {
			return err
		}

		// requires_mode is kept correct in both directions: set in mega mode,
		// removed when the controller falls back under the threshold.
		if err := g.syncFlowRequiresMode(flowID, megaEndpoints); err != nil {
			return err
		}

		// Upsert REQUIRES: flow → each provider/target in closure.
		wanted := make(map[int64]bool, len(requiredIDs))
		for _, provID := range requiredIDs {
			provKey, found := codeNodeKey[provID]
			if !found {
				continue
			}
			wanted[provID] = true
			reqEdgeKey := flowKey + "->" + provKey + ":REQUIRES"
			if _, err := g.store.UpsertEdge(store.EdgeRow{
				EdgeKey:            reqEdgeKey,
				FromNodeID:         flowID,
				ToNodeID:           provID,
				FromNodeKey:        flowKey,
				ToNodeKey:          provKey,
				EdgeType:           "REQUIRES",
				DerivationKind:     "inferred",
				Active:             true,
				LastSeenRevisionID: revisionID,
				Confidence:         0.9,
				Freshness:          1.0,
				TrustScore:         0.9,
				Metadata:           "{}",
			}); err != nil {
				return err
			}
			if err := g.addEdgeCreationEvidence(reqEdgeKey, revisionID, "",
				"chronicle:derive_flows", "system_generated", ""); err != nil {
				return err
			}
		}

		// A controller that changed mode (or whose closure shrank) leaves the
		// previous pass's REQUIRES edges behind: retire exactly those this
		// pass derived and no longer wants.
		if err := g.retireUnwantedDerivedRequires(flowID, wanted); err != nil {
			return err
		}
	}

	return nil
}

// flowKeyForEndpoint is the deterministic flow key of an endpoint: the
// endpoint key's suffix under the flow prefix. Traced flows use the SAME key
// format, so both land on one node.
func flowKeyForEndpoint(domainKey string, ep store.NodeRow) string {
	epSuffix := strings.TrimPrefix(ep.NodeKey, "contract:endpoint:"+domainKey+":")
	return canonicalNodeKey("flow:use_case:" + domainKey + ":" + epSuffix)
}

// derivableEndpointController returns the controller of an endpoint this pass
// may derive a flow for: live, a real route (not a port or a static asset),
// with a known exposing controller.
func (g *Graph) derivableEndpointController(domainKey string, ep store.NodeRow, endpointToController map[int64]int64) (int64, bool) {
	if ep.Status == "deleted" || ep.Status == "stale" {
		return 0, false
	}
	// Junk endpoints (regex-extracted ports like "GET /:19000") and static assets
	// (.png, .ico, .svg, .css, ...) must not spawn derived flows.
	if !endpointPathHasAlpha(ep.Name) || IsStaticAssetEndpointPath(ep.Name) {
		return 0, false
	}
	ctrlID, ok := endpointToController[ep.NodeID]
	return ctrlID, ok
}

// flowIsControllerAmbiguous reports whether the flow node at flowKey was last
// derived in the controller-ambiguous mode (its stored requires_mode).
func (g *Graph) flowIsControllerAmbiguous(flowKey string) bool {
	n, err := g.store.GetNodeByKey(flowKey)
	if err != nil || n == nil || strings.TrimSpace(n.Metadata) == "" {
		return false
	}
	var meta map[string]any
	if json.Unmarshal([]byte(n.Metadata), &meta) != nil {
		return false
	}
	return meta["requires_mode"] == "controller_ambiguous"
}

// retireDerivedFlowsOfNonRoutes retires the flow node and the derived
// TRIGGERS_FLOW/REQUIRES edges of an endpoint that is not a real route (a
// static asset, a port misparsed as a path) when no traced flow claims the flow.
// An earlier build derived flows for such endpoints; nothing else removes them.
func (g *Graph) retireDerivedFlowsOfNonRoutes(domainKey string, revisionID int64, endpoints []store.NodeRow, endpointToController map[int64]int64) error {
	for _, ep := range endpoints {
		if ep.Status == "deleted" || ep.Status == "stale" {
			continue
		}
		if _, ok := endpointToController[ep.NodeID]; !ok {
			continue
		}
		if endpointPathHasAlpha(ep.Name) && !IsStaticAssetEndpointPath(ep.Name) {
			continue // a real route
		}
		flowKey := flowKeyForEndpoint(domainKey, ep)
		claimed, err := g.flowClaimedByTrace(flowKey, deriveFlowName(ep.Name))
		if err != nil {
			return err
		}
		if claimed {
			continue
		}
		flow, err := g.store.GetNodeByKey(flowKey)
		if err != nil || flow == nil || flow.Status != "active" {
			continue
		}
		active := true
		for _, f := range []store.EdgeFilter{
			{FromNodeID: ep.NodeID, EdgeType: "TRIGGERS_FLOW", Active: &active},
			{FromNodeID: flow.NodeID, EdgeType: "REQUIRES", Active: &active},
		} {
			edges, err := g.store.ListEdges(f)
			if err != nil {
				return err
			}
			for _, e := range edges {
				if f.EdgeType == "TRIGGERS_FLOW" && e.ToNodeID != flow.NodeID {
					continue
				}
				if err := g.store.DeactivateEdge(e.EdgeID, "derive_flows: endpoint is not a route"); err != nil {
					return err
				}
			}
		}
		if _, err := g.store.RetireNode(flow.NodeID, revisionID); err != nil {
			return err
		}
	}
	return nil
}

// flowClaimedByTrace reports whether the flow node at flowKey belongs to a
// traced flow (carrying unclosed non-derived observation evidence, or — while
// active — renamed from the derived default). A retired (stale/deleted) node
// still carrying valid, revalidated, or stale non-derived observation evidence
// is protected until that evidence is superseded or invalidated.
func (g *Graph) flowClaimedByTrace(flowKey, derivedName string) (bool, error) {
	existing, err := g.store.GetNodeByKey(flowKey)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if existing == nil {
		return false, nil
	}
	if existing.Status == "stale" || existing.Status == "deleted" {
		return hasUnclosedNonDerivedFlowEvidence(g.store, existing.NodeID)
	}
	if existing.Name != derivedName {
		return true, nil
	}
	return hasNonDerivedFlowEvidence(g.store, existing.NodeID)
}

// syncFlowRequiresMode writes requires_mode/controller_endpoints into the flow
// node's metadata when megaEndpoints > 0 and removes them otherwise.
func (g *Graph) syncFlowRequiresMode(flowID int64, megaEndpoints int) error {
	n, err := g.store.GetNodeByID(flowID)
	if err != nil || n == nil {
		return err
	}
	meta := map[string]any{}
	if strings.TrimSpace(n.Metadata) != "" {
		_ = json.Unmarshal([]byte(n.Metadata), &meta)
	}
	_, hadMode := meta["requires_mode"]
	if megaEndpoints > 0 {
		if hadMode && meta["requires_mode"] == "controller_ambiguous" && meta["controller_endpoints"] == float64(megaEndpoints) {
			return nil
		}
		meta["requires_mode"] = "controller_ambiguous"
		meta["controller_endpoints"] = megaEndpoints
	} else {
		if !hadMode {
			return nil
		}
		delete(meta, "requires_mode")
		delete(meta, "controller_endpoints")
	}
	b, _ := json.Marshal(meta)
	n.Metadata = string(b)
	_, err = g.store.UpsertNode(*n)
	return err
}

// retireUnwantedDerivedRequires deactivates the active REQUIRES edges of a
// flow that only derive_flows evidence supports and that the current pass did
// not re-derive. Edges backed by anything else (a traced flow's REQUIRES) stay.
func (g *Graph) retireUnwantedDerivedRequires(flowID int64, wanted map[int64]bool) error {
	active := true
	edges, err := g.store.ListEdges(store.EdgeFilter{FromNodeID: flowID, EdgeType: "REQUIRES", Active: &active})
	if err != nil {
		return err
	}
	for _, e := range edges {
		if wanted[e.ToNodeID] {
			continue
		}
		evs, err := g.store.ListEvidenceByEdge(e.EdgeID)
		if err != nil {
			return err
		}
		onlyDerived := len(evs) > 0 || e.DerivationKind == "inferred"
		for _, ev := range evs {
			if isNonDerivedLiveEvidence(ev) {
				onlyDerived = false
				break
			}
		}
		if !onlyDerived {
			continue
		}
		if err := g.store.DeactivateEdge(e.EdgeID, "derive_flows: no longer required"); err != nil {
			return err
		}
	}
	return nil
}

// isNonDerivedLiveEvidence reports whether a row is a live observation the
// derive pass did not write. A certification label is not an observation, and a
// stale row (its file changed) is no longer live.
func isNonDerivedLiveEvidence(ev store.EvidenceRow) bool {
	if !store.IsObservationRow(ev) || store.VerificationRefutes(ev.VerificationStatus) {
		return false
	}
	if ev.EvidenceStatus != "valid" && ev.EvidenceStatus != "revalidated" {
		return false
	}
	return ev.ExtractorID != "chronicle:derive_flows"
}

func hasNonDerivedFlowEvidence(st *store.Store, nodeID int64) (bool, error) {
	evs, err := st.ListEvidenceByNode(nodeID)
	if err != nil {
		return false, err
	}
	for _, ev := range evs {
		if isNonDerivedLiveEvidence(ev) {
			return true, nil
		}
	}
	return false, nil
}

// hasUnclosedNonDerivedFlowEvidence matches valid, revalidated, and stale
// positive non-refuted observation rows not written by derive_flows.
func hasUnclosedNonDerivedFlowEvidence(st *store.Store, nodeID int64) (bool, error) {
	evs, err := st.ListEvidenceByNode(nodeID)
	if err != nil {
		return false, err
	}
	for _, ev := range evs {
		if !store.IsObservationRow(ev) || store.VerificationRefutes(ev.VerificationStatus) {
			continue
		}
		if ev.EvidenceStatus != "valid" && ev.EvidenceStatus != "revalidated" && ev.EvidenceStatus != "stale" {
			continue
		}
		if ev.ExtractorID != "chronicle:derive_flows" {
			return true, nil
		}
	}
	return false, nil
}

// endpointPathHasAlpha reports whether the path part of an endpoint name
// (after the leading HTTP-method token, if any) contains at least one letter.
// "GET /:19000" → false (a port misparsed as a route); "DELETE /voucher/:id" → true.
func endpointPathHasAlpha(name string) bool {
	path := name
	if i := strings.IndexByte(name, ' '); i > 0 {
		path = name[i+1:]
	}
	for _, r := range path {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// resolveNodeKey returns the node key for a given node ID, consulting the
// pre-built idToKey map first, then falling back to a store lookup.
func resolveNodeKey(g *Graph, nodeID int64, idToKey map[int64]string) string {
	if key, ok := idToKey[nodeID]; ok {
		return key
	}
	n, err := g.store.GetNodeByID(nodeID)
	if err != nil || n == nil {
		return ""
	}
	return n.NodeKey
}

// injectiveClosureIDs performs a BFS over INJECTS edges starting from originID,
// collecting all reachable provider node IDs (excluding origin itself).
// Terminates at maxDepth hops or when cycles are detected (cycle-safe via visited set).
func injectiveClosureIDs(originID int64, adj map[int64][]int64, maxDepth int) []int64 {
	visited := make(map[int64]bool)
	visited[originID] = true // exclude controller itself

	type entry struct {
		id    int64
		depth int
	}
	queue := []entry{{id: originID, depth: 0}}
	var result []int64

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		if cur.depth >= maxDepth {
			continue
		}
		for _, neighborID := range adj[cur.id] {
			if visited[neighborID] {
				continue
			}
			visited[neighborID] = true
			result = append(result, neighborID)
			queue = append(queue, entry{id: neighborID, depth: cur.depth + 1})
		}
	}
	return result
}

// deriveFlowName converts an endpoint display name to a human-readable flow name.
// Format: lastSegment (METHOD /full/path)
// Examples:
//
//	"POST /arena/attack"      → "attack (POST /arena/attack)"
//	"GET /stats/leaderboard"  → "leaderboard (GET /stats/leaderboard)"
//	"WS /watch-battle"        → "watch-battle (WS /watch-battle)"
//	"GET /"                   → "/ (GET /)"
func deriveFlowName(endpointName string) string {
	// endpointName is "METHOD /path", e.g. "POST /arena/attack"
	parts := strings.SplitN(endpointName, " ", 2)
	if len(parts) != 2 {
		return endpointName
	}
	path := parts[1] // e.g. "/arena/attack"

	// Find the last path segment
	segments := strings.Split(strings.Trim(path, "/"), "/")
	lastSeg := segments[len(segments)-1]
	if lastSeg == "" {
		lastSeg = "/"
	}

	return lastSeg + " (" + endpointName + ")"
}

// ensureFlowNode creates a flow:use_case node if it doesn't already exist,
// and either way (re)asserts its derive-flows evidence.
//
// The evidence call runs on both branches — including when the node already
// exists — so that a flow node loaded from a graph snapshot (which excludes
// derive-flows evidence by design: it is recomputed here, not stored) gets
// its evidence back on the very next DeriveFlows pass rather than being
// stuck with no evidence, and therefore no derivable trust, forever. Before
// this, the already-exists branch returned immediately and never called
// addCreationEvidence, leaving such a node's trust at whatever placeholder
// it was inserted with.
//
// Safe to call unconditionally on every DeriveFlows run, including the
// ordinary repeated-scan case where the node already exists with its
// evidence already current: addCreationEvidence's AddEvidence call dedupes
// on (target_kind, node_id, source_kind, file_path, extractor_id, polarity),
// which is identical across repeat calls for the same flow node, so a repeat
// call revalidates the existing row (observed_at/confidence refreshed, status
// back to "valid") rather than inserting a duplicate — see
// TestDeriveFlows_Idempotent, which pins evidence count staying at 1 across
// two consecutive DeriveFlows runs.
func (g *Graph) ensureFlowNode(domainKey string, revisionID int64, nodeKey, name string) error {
	if existing, err := g.store.GetNodeByKey(nodeKey); err == nil && existing != nil && existing.Status == "active" {
		return g.addCreationEvidence(nodeKey, revisionID, name, "",
			"chronicle:derive_flows", "system_generated")
	}
	if _, err := g.store.UpsertNode(store.NodeRow{
		NodeKey:            nodeKey,
		Layer:              "flow",
		NodeType:           "use_case",
		DomainKey:          domainKey,
		Name:               name,
		FilePath:           "",
		Status:             "active",
		LastSeenRevisionID: revisionID,
		Confidence:         0.9,
		Freshness:          1.0,
		TrustScore:         0.9,
		Metadata:           "{}",
	}); err != nil {
		return err
	}
	return g.addCreationEvidence(nodeKey, revisionID, name, "",
		"chronicle:derive_flows", "system_generated")
}
