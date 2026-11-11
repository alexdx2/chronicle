import test from 'node:test';
import assert from 'node:assert/strict';

globalThis.window = globalThis;
const { ModeController } = await import('../static/js/mode-controller.js');

// A controller with the explore stage stubbed: its render() is the point
// where dagre would run, so it calls the counting dagre.layout stub.
function setup(nodeCount) {
  let layouts = 0;
  globalThis.dagre = { layout() { layouts++; } };
  const mc = new ModeController();
  mc.container = { innerHTML: '' };
  mc.explore = {
    setEdgeCategoryLookup() {},
    visibleNodeCount: () => nodeCount,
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
