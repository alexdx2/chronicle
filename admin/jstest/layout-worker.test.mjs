import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const here = path.dirname(fileURLToPath(import.meta.url));
const staticDir = path.join(here, '../static');
const require = createRequire(import.meta.url);
const dagre = require(path.join(staticDir, 'vendor/dagre.min.js'));
const src = fs.readFileSync(path.join(staticDir, 'js/layout-worker.js'), 'utf8');

// Load the worker file as a plain script: once as node (module.exports),
// once as a worker (importScripts + self.onmessage).
function loadAsModule() {
  const module = { exports: {} };
  vm.runInNewContext(src, { module });
  return module.exports;
}
function loadAsWorker() {
  const posted = [];
  const self = { postMessage: (m) => posted.push(m) };
  const imported = [];
  vm.runInNewContext(src, { self, importScripts: (u) => { imported.push(u); self.dagre = dagre; } });
  return { self, posted, imported };
}

const spec = {
  compound: true,
  graph: { rankdir: 'TB', ranksep: 60, nodesep: 30, edgesep: 20, marginx: 30, marginy: 30 },
  groups: [{ id: 'group_d', label: 'd', paddingTop: 30, paddingBottom: 15, paddingLeft: 15, paddingRight: 15 }],
  nodes: [
    { id: 1, width: 120, height: 50, parent: 'group_d' },
    { id: 2, width: 120, height: 50, parent: 'group_d' },
    { id: 3, width: 120, height: 50 },
  ],
  edges: [{ v: 1, w: 2 }, { v: 2, w: 3 }, { v: 1, w: 99 }],
};

test('layoutSpec returns positions for nodes, frames for groups and routes for edges', () => {
  const { layoutSpec } = loadAsModule();
  const r = layoutSpec(dagre, spec);
  assert.deepEqual(Object.keys(r.nodes).sort(), ['1', '2', '3']);
  assert.ok(r.nodes[1].y < r.nodes[2].y && r.nodes[2].y < r.nodes[3].y);
  assert.ok(r.groups.group_d.width > 120 && isFinite(r.groups.group_d.x));
  assert.ok(Array.isArray(r.edges['1->2']) && r.edges['1->2'].length >= 2);
  assert.equal(r.edges['1->99'], undefined);          // edge to an unknown node is dropped
  JSON.parse(JSON.stringify(r));                      // structured-clone safe
});

test('the worker imports the vendored dagre and answers {id, ok, result}', () => {
  const w = loadAsWorker();
  assert.deepEqual(w.imported, ['/vendor/dagre.min.js']);
  w.self.onmessage({ data: { id: 7, spec } });
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].id, 7);
  assert.equal(w.posted[0].ok, true);
  assert.ok(w.posted[0].result.nodes[3]);
});

test('a layout that throws is answered {ok:false, error}', () => {
  const w = loadAsWorker();
  w.self.onmessage({ data: { id: 8, spec: { nodes: null, edges: [] } } });
  assert.equal(w.posted[0].ok, false);
  assert.equal(w.posted[0].id, 8);
  assert.ok(w.posted[0].error);
});

test('worker output equals what dagre gives the same graph built inline', () => {
  const { layoutSpec } = loadAsModule();
  const g = new dagre.graphlib.Graph({ compound: true });
  g.setGraph(spec.graph); g.setDefaultEdgeLabel(() => ({}));
  g.setNode('group_d', { label: 'd', paddingTop: 30, paddingBottom: 15, paddingLeft: 15, paddingRight: 15 });
  for (const n of spec.nodes) { g.setNode(n.id, { width: n.width, height: n.height }); if (n.parent) g.setParent(n.id, n.parent); }
  g.setEdge(1, 2, {}); g.setEdge(2, 3, {});
  dagre.layout(g);
  const r = layoutSpec(dagre, spec);
  for (const id of [1, 2, 3]) { assert.equal(r.nodes[id].x, g.node(id).x); assert.equal(r.nodes[id].y, g.node(id).y); }
});
