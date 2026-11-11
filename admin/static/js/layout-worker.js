// layout-worker.js — runs the dagre layout of the Everything view off the
// main thread. A CLASSIC worker (importScripts), not an ES module, so the
// vendored UMD dagre loads the same way it does on the page.
//
// Protocol:  page -> worker  { id, spec }
//            worker -> page  { id, ok: true, result } | { id, ok: false, error }
// spec   = the plain graph spec buildLayoutSpec (graph-renderer.js) makes:
//   { compound, graph: {rankdir, ranksep, nodesep, edgesep, marginx, marginy},
//     groups: [{id, label, paddingTop, paddingBottom, paddingLeft, paddingRight}],
//     nodes:  [{id, width, height, parent?}], edges: [{v, w}] }
// result = { nodes: {id: {x, y}}, groups: {id: {x, y, width, height}},
//            edges: {"v->w": [points]} }
//
// layoutSpec is a plain function of (dagre, spec) so node can run it too.
function layoutSpec(dagre, spec) {
  const g = new dagre.graphlib.Graph({ compound: !!spec.compound });
  g.setGraph(spec.graph || {});
  g.setDefaultEdgeLabel(() => ({}));
  for (const gr of spec.groups || []) {
    g.setNode(gr.id, {
      label: gr.label,
      paddingTop: gr.paddingTop, paddingBottom: gr.paddingBottom,
      paddingLeft: gr.paddingLeft, paddingRight: gr.paddingRight,
    });
  }
  for (const n of spec.nodes) {
    g.setNode(n.id, { width: n.width, height: n.height, label: n.label });
    if (spec.compound && n.parent != null) g.setParent(n.id, n.parent);
  }
  for (const e of spec.edges) {
    if (g.hasNode(e.v) && g.hasNode(e.w)) g.setEdge(e.v, e.w, {});
  }
  dagre.layout(g);
  const out = { nodes: {}, groups: {}, edges: {} };
  for (const n of spec.nodes) {
    const p = g.node(n.id);
    if (p) out.nodes[n.id] = { x: p.x, y: p.y };
  }
  for (const gr of spec.groups || []) {
    const p = g.node(gr.id);
    if (p) out.groups[gr.id] = { x: p.x, y: p.y, width: p.width, height: p.height };
  }
  for (const e of g.edges()) {
    const ed = g.edge(e);
    if (ed && ed.points) out.edges[e.v + '->' + e.w] = ed.points;
  }
  return out;
}

if (typeof importScripts === 'function') {
  importScripts('/vendor/dagre.min.js');
  self.onmessage = (ev) => {
    const { id, spec } = ev.data || {};
    try {
      self.postMessage({ id, ok: true, result: layoutSpec(self.dagre, spec) });
    } catch (err) {
      self.postMessage({ id, ok: false, error: String((err && err.message) || err) });
    }
  };
}
if (typeof module !== 'undefined' && module.exports) module.exports = { layoutSpec };
