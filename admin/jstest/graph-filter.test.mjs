import test from 'node:test';
import assert from 'node:assert/strict';
import { estimateLayoutCost } from '../static/js/graph-filter.js';

const N = (...ids) => ids.map(id => ({ node_id: id }));
const E = (...pairs) => pairs.map(([a, b]) => ({ from_node_id: a, to_node_id: b }));

test('a chain has no dummy nodes: every edge crosses one rank', () => {
  const r = estimateLayoutCost(N('a', 'b', 'c'), E(['a', 'b'], ['b', 'c']));
  assert.deepEqual(r, { nodes: 3, edges: 2, dummies: 0, cost: 3 });
});

test('a long edge parallel to a chain adds one dummy per extra rank', () => {
  // a->b->c->d plus a->d: the shortcut spans 3 ranks, 2 dummies.
  const r = estimateLayoutCost(N('a', 'b', 'c', 'd'), E(['a', 'b'], ['b', 'c'], ['c', 'd'], ['a', 'd']));
  assert.equal(r.dummies, 2);
  assert.equal(r.cost, 6);
});

test('cycles, self loops, duplicates and edges to unknown nodes do not break or inflate it', () => {
  const r = estimateLayoutCost(N('a', 'b'), E(['a', 'b'], ['b', 'a'], ['a', 'a'], ['a', 'b'], ['a', 'zzz']));
  assert.equal(r.nodes, 2);
  assert.equal(r.edges, 1);
  assert.equal(r.dummies, 0);
});

test('a deep graph costs more than a wider shallow graph of the same node count', () => {
  const ids = Array.from({ length: 40 }, (_, i) => 'n' + i);
  const deep = [];
  for (let i = 0; i < 39; i++) deep.push([ids[i], ids[i + 1]]);
  for (let i = 0; i < 30; i++) deep.push([ids[0], ids[39 - (i % 10)]]);   // long fan from the root
  const shallow = ids.slice(1).map(id => ['n0', id]);
  assert.ok(estimateLayoutCost(N(...ids), E(...deep)).cost > estimateLayoutCost(N(...ids), E(...shallow)).cost);
});

test('empty input', () => {
  assert.deepEqual(estimateLayoutCost([], []), { nodes: 0, edges: 0, dummies: 0, cost: 0 });
});
