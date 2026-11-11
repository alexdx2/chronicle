import test from 'node:test';
import assert from 'node:assert/strict';

globalThis.window = globalThis;
const { ModeController } = await import('../static/js/mode-controller.js');

// A controller with the explore stage stubbed and a fake layout worker: the
// test decides when (and whether) the layout answers.
function setup(nodeCount) {
  const mc = new ModeController();
  const calls = { renders: [], jobs: [] };
  mc.container = { innerHTML: '' };
  mc.explore = {
    setEdgeCategoryLookup() {},
    visibleNodeCount: () => nodeCount,
    prepare: () => ({ args: { nodes: new Array(nodeCount) }, spec: { nodes: [] } }),
    render(prepared, result) { calls.renders.push(result || 'sync'); },
  };
  mc.runLayoutOpts = null;
  mc._runLayout = (spec, opts) => {
    let resolve, reject;
    const promise = new Promise((a, b) => { resolve = a; reject = b; });
    const job = { spec, opts, resolve, reject, cancelled: 0, promise, cancel() { job.cancelled++; } };
    calls.jobs.push(job);
    return job;
  };
  mc.store.load({ nodes: [], edges: [] });
  return { mc, calls };
}

test('loadGraph with render:false starts no layout', () => {
  const { mc, calls } = setup(20);
  mc.loadGraph({ nodes: [], edges: [] }, { render: false });
  assert.equal(calls.jobs.length, 0);
});

test('Everything with 1501 nodes shows the message and starts no layout', async () => {
  const { mc, calls } = setup(1501);
  mc.loadGraph({ nodes: [], edges: [] });
  assert.equal(calls.jobs.length, 0);
  assert.match(mc.container.innerHTML,
    /Too large to lay out: 1501 nodes\. Use System, Services or Components, or filter\./);
  assert.equal(ModeController.EVERYTHING_LAYOUT_LIMIT, 1500);
});

test('the Too large branch destroys the renderer and clears the view snapshot', () => {
  const { mc } = setup(1501);
  let destroyed = 0;
  mc.renderer = { destroy() { destroyed++; } };
  window.__chronicleViewState = { mode: 'all', stale: true };
  mc.render();
  assert.equal(destroyed, 1);
  assert.equal(window.__chronicleViewState, null);
});

test('while the layout runs the canvas says "Laying out N nodes…", then draws the result', async () => {
  const { mc, calls } = setup(20);
  const p = mc.render();
  assert.equal(calls.jobs.length, 1);
  assert.equal(calls.jobs[0].opts.timeoutMs, 10000);
  assert.match(mc.container.innerHTML, /Laying out 20 nodes…/);
  assert.equal(calls.renders.length, 0);
  calls.jobs[0].resolve({ nodes: {} });
  await p;
  assert.deepEqual(calls.renders, [{ nodes: {} }]);
});

test('a layout over the time limit shows Too large, naming the 10 s', async () => {
  const { mc, calls } = setup(200);
  const p = mc.render();
  calls.jobs[0].reject({ timeout: true });
  await p;
  assert.match(mc.container.innerHTML,
    /Too large to lay out: 200 nodes took longer than 10 s\. Use System, Services or Components, or filter\./);
  assert.equal(calls.renders.length, 0);
});

test('a newer render cancels the layout still running and ignores its answer', async () => {
  const { mc, calls } = setup(20);
  const p1 = mc.render();
  const p2 = mc.render();
  assert.equal(calls.jobs[0].cancelled, 1);
  calls.jobs[0].resolve({ nodes: { old: 1 } });
  calls.jobs[1].resolve({ nodes: { fresh: 1 } });
  await Promise.all([p1, p2]);
  assert.deepEqual(calls.renders, [{ nodes: { fresh: 1 } }]);
});

test('without Worker support the graph is laid out on the page', () => {
  const { mc, calls } = setup(20);
  mc._runLayout = () => { throw new Error('no Worker'); };
  mc.render();
  assert.deepEqual(calls.renders, ['sync']);
});
