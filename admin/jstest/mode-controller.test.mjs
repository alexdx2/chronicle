import test from 'node:test';
import assert from 'node:assert/strict';

globalThis.window = globalThis;
const { ModeController } = await import('../static/js/mode-controller.js');

// A controller with the explore stage stubbed: its render() is the point
// where dagre would run, so it calls the counting dagre.layout stub.
function setup(nodeCount, cost = { nodes: nodeCount, edges: 0, dummies: 0, cost: nodeCount }) {
  let layouts = 0;
  globalThis.dagre = { layout() { layouts++; } };
  const mc = new ModeController();
  mc.container = { innerHTML: '' };
  mc.explore = {
    setEdgeCategoryLookup() {},
    visibleNodeCount: () => nodeCount,
    layoutCost: () => cost,
    render() { globalThis.dagre.layout(); },
  };
  mc.store.load({ nodes: [], edges: [] });
  return { mc, layouts: () => layouts };
}

test('loadGraph with render:false calls no layout', () => {
  const { mc, layouts } = setup(20);
  mc.loadGraph({ nodes: [], edges: [] }, { render: false });
  assert.equal(layouts(), 0);
});

test('Everything with 1501 nodes shows the message and calls no layout', () => {
  const { mc, layouts } = setup(1501);
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(layouts(), 0);
  assert.match(mc.container.innerHTML,
    /Too large to lay out: 1501 nodes\. Use System, Services or Components, or filter\./);
  assert.equal(ModeController.EVERYTHING_LAYOUT_LIMIT, 1500);
});

test('Everything with 20 nodes lays out once', () => {
  const { mc, layouts } = setup(20);
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(layouts(), 1);
});

test('the Too large branch destroys the renderer before writing the message', () => {
  const { mc } = setup(1501);
  let destroyed = 0;
  mc.renderer = { destroy() { destroyed++; } };
  mc.render();
  assert.equal(destroyed, 1);
});

test('Everything is refused on layout cost below the node limit, with the cost in the message', () => {
  // 485 nodes but 7189 dummy nodes (voice-fresh): the measured 14 s case.
  const { mc, layouts } = setup(485, { nodes: 485, edges: 1301, dummies: 7189, cost: 7674 });
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(layouts(), 0);
  assert.match(mc.container.innerHTML,
    /Too large to lay out: 485 nodes, 1301 edges \(layout size 7674, limit 3000\)\. Use System, Services or Components, or filter\./);
  assert.equal(ModeController.EVERYTHING_LAYOUT_COST_LIMIT, 3000);
});

test('Everything at exactly the cost limit still lays out', () => {
  const { mc, layouts } = setup(129, { nodes: 129, edges: 254, dummies: 2871, cost: 3000 });
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(layouts(), 1);
});

test('the node limit stays an upper bound whatever the cost says', () => {
  const { mc, layouts } = setup(1501, { nodes: 1501, edges: 0, dummies: 0, cost: 1501 });
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(layouts(), 0);
  assert.match(mc.container.innerHTML, /Too large to lay out: 1501 nodes\. Use/);
});
