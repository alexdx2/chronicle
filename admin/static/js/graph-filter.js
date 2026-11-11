// graph-filter.js — Pure filter function. No state, no side effects.
// Takes store data + config → returns filtered { nodes, edges }.

export function filterGraph(store, config) {
  const layerSet = new Set(config.layers);
  const hiddenDomains = new Set(config.hiddenDomains || []);
  const hiddenEdgeTypes = new Set(config.hiddenEdgeTypes || []);
  const hiddenNodeTypes = new Set(config.hiddenNodeTypes || []);
  const minConfidence = config.minConfidence || 0;

  let nodes = store.nodes;

  // 1. Layer
  nodes = nodes.filter(n => layerSet.has(n.layer));

  // 2. Node type whitelist (from preset — e.g. C1 only shows modules, not providers)
  if (config.nodeTypes) {
    nodes = nodes.filter(n => config.nodeTypes.has(n.node_type));
  }

  // 3. Repo
  if (config.repoFilter) {
    nodes = nodes.filter(n => !n.repo_name || n.repo_name === config.repoFilter);
  }

  // 4. Node type blacklist (from sidebar toggles)
  if (hiddenNodeTypes.size > 0) {
    nodes = nodes.filter(n => !hiddenNodeTypes.has(n.node_type));
  }

  // 4. Domain
  if (hiddenDomains.size > 0) {
    nodes = nodes.filter(n => !hiddenDomains.has(n.domain_key || '_unassigned'));
  }

  // 5. Focus
  if (config.focusNodeIds) {
    nodes = nodes.filter(n => config.focusNodeIds.has(n.node_id));
  }

  // 6. Confidence slider — compares against the derived trust score
  // (capped confidence × freshness); falls back to raw confidence when the
  // API payload predates trust_score.
  if (minConfidence > 0) {
    nodes = nodes.filter(n => ((n.trust_score ?? n.confidence) || 1) >= minConfidence);
  }

  // 7. Edges
  const nodeIds = new Set(nodes.map(n => n.node_id));
  let edges = store.edges.filter(e =>
    nodeIds.has(e.from_node_id) && nodeIds.has(e.to_node_id)
  );

  if (config.hideStructural && config.structuralEdgeTypes) {
    edges = edges.filter(e => !config.structuralEdgeTypes.has(e.edge_type));
  }

  if (hiddenEdgeTypes.size > 0) {
    edges = edges.filter(e => !hiddenEdgeTypes.has(e.edge_type));
  }

  return { nodes, edges };
}

// Predicted size of the dagre layout graph: real nodes plus the dummy nodes
// dagre inserts on every rank an edge crosses. Measured on the dashboard's
// own graphs the layout time follows this number (about 0.2 s at 160, 3 s at
// 2000-3000, 10 s at 4300, 30 s at 6700 in node) and NOT the node count: a
// 485-node graph with deep dependency chains costs more than a 1230-node
// shallow one. Ranks come from a longest-path pass over the graph with
// cycle-closing edges dropped (O(nodes + edges)), which tracks dagre's own
// network-simplex ranks closely enough for a guard.
export function estimateLayoutCost(nodes, edges) {
  const adj = new Map();
  for (const n of nodes) adj.set(n.node_id, new Set());
  for (const e of edges) {
    const a = adj.get(e.from_node_id);
    if (a && e.from_node_id !== e.to_node_id && adj.has(e.to_node_id)) a.add(e.to_node_id);
  }
  const state = new Map();   // 1 = on the DFS stack, 2 = done
  const dag = new Map();
  const post = [];
  for (const id of adj.keys()) dag.set(id, []);
  for (const root of adj.keys()) {
    if (state.has(root)) continue;
    state.set(root, 1);
    const stack = [[root, adj.get(root).values()]];
    while (stack.length) {
      const [v, it] = stack[stack.length - 1];
      const next = it.next();
      if (next.done) { state.set(v, 2); post.push(v); stack.pop(); continue; }
      const w = next.value;
      const sw = state.get(w);
      if (sw === 1) continue;            // back edge: dagre reverses it, no extra span
      dag.get(v).push(w);
      if (!sw) { state.set(w, 1); stack.push([w, adj.get(w).values()]); }
    }
  }
  const rank = new Map();
  for (const id of adj.keys()) rank.set(id, 0);
  for (let i = post.length - 1; i >= 0; i--) {
    const v = post[i];
    const rv = rank.get(v);
    for (const w of dag.get(v)) if (rank.get(w) < rv + 1) rank.set(w, rv + 1);
  }
  let dummies = 0;
  for (const [v, ws] of dag) for (const w of ws) dummies += Math.max(0, rank.get(w) - rank.get(v) - 1);
  return { nodes: adj.size, edges: [...dag.values()].reduce((s, l) => s + l.length, 0), dummies, cost: adj.size + dummies };
}
