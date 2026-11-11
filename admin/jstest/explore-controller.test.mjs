import test from 'node:test';
import assert from 'node:assert/strict';

globalThis.window = globalThis;
const { ExploreController } = await import('../static/js/explore-controller.js');
const { GraphStore } = await import('../static/js/graph-store.js');

function setup() {
  const store = new GraphStore();
  const mk = (id, domain, extra = {}) => ({ node_id: id, node_key: 'k' + id, name: 'n' + id, node_type: 'service', layer: 'service', domain_key: domain, status: 'active', confidence: 1, ...extra });
  store.load({
    nodes: [mk(1, 'a'), mk(2, 'a'), mk(3, 'b'), mk(4, 'infra', { layer: 'infra', node_type: 'database' })],
    edges: [{ edge_id: 1, from_node_id: 1, to_node_id: 2, edge_type: 'CALLS_SERVICE', status: 'active' },
            { edge_id: 2, from_node_id: 2, to_node_id: 3, edge_type: 'CALLS_SERVICE', status: 'active' }],
  });
  const rendered = [];
  const renderer = { render: (a) => rendered.push(a) };
  const ec = new ExploreController({ store, renderer, selection: {} });
  return { ec, rendered };
}

test('Everything renders with fit mode "all"', () => {
  const { ec, rendered } = setup();
  ec.render();
  assert.equal(rendered.length, 1);
  assert.equal(rendered[0].fitMode, 'all');
});

test('prepare() filters once and hands the layout spec for the same graph', () => {
  const { ec } = setup();
  const { args, spec } = ec.prepare();
  assert.equal(spec.nodes.length, args.nodes.length);
  assert.equal(spec.edges.length, 2);
  assert.equal(spec.compound, true);                      // domain a has two members
  assert.deepEqual(spec.groups.map(g => g.id), ['group_a']);
  const parents = Object.fromEntries(spec.nodes.map(n => [n.id, n.parent]));
  assert.equal(parents[1], 'group_a');
  assert.equal(parents[3], undefined);                    // single member: no frame
  assert.equal(parents[4], undefined);                    // infra is never grouped
});

test('render with a layout result passes it to the renderer', () => {
  const { ec, rendered } = setup();
  const p = ec.prepare();
  ec.render(p, { nodes: {}, groups: {}, edges: {} });
  assert.deepEqual(rendered[0].layoutResult, { nodes: {}, groups: {}, edges: {} });
});
