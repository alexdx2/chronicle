import test from 'node:test';
import assert from 'node:assert/strict';

// graph-renderer.js only touches d3/document/window inside methods, never
// at module scope (see marks-render.test.mjs's own note on this) — stub
// window defensively anyway, the way a real browser load would provide it.
globalThis.window = globalThis;
const GR = await import('../static/js/graph-renderer.js');
const { charBudget, GraphRenderer, fitTransform, viewShare, partialViewText, nodeHasDoubt, edgeDashOf,
  DASH_CASES, DASH_LEGEND_TEXT, readFitMode, writeFitMode } = GR;
import { readFileSync } from 'node:fs';

// Rev3 fix V1: card text (title, both subtitle lines, the node mark
// caption, the frame mark caption) used to truncate at counts tuned for
// one width/size — or, for the title, not truncate at all — so a subtitle
// like "provider · scoreboard-api" clipped at a flat 26 chars overflowed
// the 120px card it was drawn on (26 chars at 9px is ~140px). charBudget
// replaces every one of those fixed counts with a single pixel-aware
// rule: floor((widthPx - 10) / (0.6 * fontPx)).

test('charBudget: per-line budgets for a 120px node card, at each line’s own font size', () => {
  assert.equal(charBudget(120, 11), 16, 'title (11px)');
  assert.equal(charBudget(120, 9), 20, 'subtitle line 1 (9px)');
  assert.equal(charBudget(120, 8), 22, 'subtitle line 2 (8px)');
  assert.equal(charBudget(120, 8.5), 21, 'node mark caption (8.5px)');
});

test('charBudget: the old fixed subtitle count overflowed a 120px card; the new budget fits it', () => {
  // The bug report's own numbers: 26 chars at 9px is ~140px wide
  // (26 * 0.6 * 9 = 140.4), wider than the 120px card it was drawn on.
  const oldFixedCount = 26;
  assert.ok(oldFixedCount * 0.6 * 9 > 120, 'sanity: the old fixed count overflowed the card');

  const budget = charBudget(120, 9);
  const pxUsed = budget * 0.6 * 9 + 10; // + the same 10px padding charBudget reserves
  assert.ok(pxUsed <= 120, `budget of ${budget} chars (${pxUsed}px incl. padding) must fit the 120px card`);
});

test('charBudget: a wider group frame gets a larger budget than the fixed-width node card', () => {
  const nodeCardBudget = charBudget(120, 9);
  const wideFrameBudget = charBudget(240, 9);
  assert.ok(wideFrameBudget > nodeCardBudget);
  assert.equal(wideFrameBudget, 42);
});

test('charBudget: a smaller font fits more characters in the same width', () => {
  const at9px = charBudget(120, 9);
  const at8px = charBudget(120, 8);
  assert.ok(at8px > at9px);
});

// ---- Task 18: fit modes, legend, signal on cards -------------------------
const BIG = { bx: 0, by: 0, bw: 6000, bh: 3000 };
const BOX = { width: 990, height: 732 };

test('readable fit never scales titles under 9px', () => {
  const f = fitTransform(BIG, BOX, 'readable');
  assert.ok(f.scale >= 0.818, 'scale ' + f.scale);
  assert.ok(f.scale * 11 >= 9 - 1e-9);
  assert.equal(GraphRenderer.MIN_TITLE_PX, 9);
  assert.ok(f.tx === 0, 'anchored top-left');
  assert.ok(f.ty === 0);
});

test('fit all shows the whole view', () => {
  const f = fitTransform(BIG, BOX, 'all');
  assert.ok(f.scale <= 0.165 + 1e-9, 'scale ' + f.scale);
});

test('partial view reports its share', () => {
  const f = fitTransform(BIG, BOX, 'readable');
  const text = partialViewText(viewShare(BIG, { k: f.scale, x: f.tx, y: f.ty }, BOX));
  assert.match(text, /^Showing part of this view \(\d+ %\) — drag to pan, or Fit all$/);
  // visible 990x732 at 0.818 over 6000x3000: about 6 %
  assert.match(text, /\(6 %\)/);
});

test('the share follows a pan', () => {
  const f = fitTransform(BIG, BOX, 'readable');
  const a = viewShare(BIG, { k: f.scale, x: f.tx, y: f.ty }, BOX);
  const b = viewShare(BIG, { k: f.scale, x: f.tx - 3000 * f.scale, y: f.ty }, BOX);
  assert.ok(Math.abs(a - b) < 1e-9, 'same size window inside the view');
  const edge = viewShare(BIG, { k: f.scale, x: f.tx - 5800 * f.scale, y: f.ty }, BOX);
  assert.ok(edge < a, 'a window hanging off the edge sees less of the view');
});

test('small view shows no indicator', () => {
  const small = { bx: 0, by: 0, bw: 800, bh: 500 };
  const f = fitTransform(small, BOX, 'readable');
  assert.equal(partialViewText(viewShare(small, { k: f.scale, x: f.tx, y: f.ty }, BOX)), '');
});

test('render keeps the legend element', () => {
  // The legend is a sibling of the container the renderer empties, not a child.
  const legend = { id: 'legend' };
  const parent = { children: [], };
  const container = {
    parentNode: parent, _html: 'x',
    set innerHTML(v) { this._html = v; parent.children = parent.children.filter(c => c === legend || c === container); },
    get innerHTML() { return this._html; },
  };
  parent.children = [container, legend];
  const r = new GraphRenderer(container);
  r.render({ nodes: [] });
  assert.ok(parent.children.includes(legend));
  // and in the page itself: the legend markup sits outside #graph-canvas
  const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
  const start = html.indexOf('<div id="graph-canvas"');
  let depth = 0, end = -1;
  const re = /<(\/?)div\b/g; re.lastIndex = start;
  for (let m; (m = re.exec(html));) { depth += m[1] ? -1 : 1; if (depth === 0) { end = m.index; break; } }
  assert.ok(end > start);
  const canvas = html.slice(start, end);
  assert.ok(!canvas.includes('graph-legend'), 'no legend inside #graph-canvas');
  assert.ok(html.indexOf('data-testid="view-legend"') > end, 'view legend follows the canvas');
});

test('legend dashed text matches the rule edgeDashOf applies', () => {
  for (const c of DASH_CASES) {
    assert.ok(DASH_LEGEND_TEXT.includes(c.phrase), 'legend lacks: ' + c.phrase);
    assert.equal(edgeDashOf(c.probe), '6,3', 'case no longer dashes: ' + c.phrase);
  }
  // Strong arrows stay solid; every dashed outcome is one of the listed cases.
  assert.equal(edgeDashOf({ derivation: 'direct', _evidenceCount: 2, confidence: 0.9 }), null);
  assert.equal(edgeDashOf({ _parts: 4, _unconfirmed: 1, _derived: 1 }), null);
  const sweep = [];
  for (const derivation of ['direct', 'inferred', 'unknown', 'view'])
    for (const ev of [0, 3]) for (const confidence of [0.2, 0.95]) sweep.push({ derivation, _evidenceCount: ev, confidence });
  for (const e of sweep) {
    if (edgeDashOf(e) !== '6,3') continue;
    const covered = DASH_CASES.some(c => edgeDashOf(c.probe) === '6,3' && (
      (c.phrase === 'inferred' && (e.derivation === 'inferred' || e.derivation === 'unknown')) ||
      (c.phrase === 'no evidence' && e._evidenceCount === 0) ||
      (c.phrase.startsWith('confidence') && e.confidence < 0.7)));
    assert.ok(covered, 'dashed arrow not described by the legend: ' + JSON.stringify(e));
  }
  assert.match(DASH_LEGEND_TEXT, /70 %/);
});

test('card with signal gets has-signal; declared is a label, not doubt', () => {
  assert.equal(nodeHasDoubt({ _signal: 'confidence 30% · no evidence' }), true);
  assert.equal(nodeHasDoubt({ _signal: 'evidence rejected' }), true);
  assert.equal(nodeHasDoubt({ _signal: '' }), false, 'healthy');
  assert.equal(nodeHasDoubt({ _signal: 'declared' }), false);
  assert.equal(nodeHasDoubt({ _signal: 'stale · declared' }), false);
  assert.equal(nodeHasDoubt({ _vgroup: true }), false, 'a group with no signal field says nothing');
  assert.equal(nodeHasDoubt({ _vgroup: true, _signal: 'no evidence' }), true, 'collapsed card');
});

function tooltipFor(d) {
  const el = { style: {}, innerHTML: '' };
  const fake = { _tooltipEl: () => el, _markLines() {}, _moveTooltip() {} };
  GraphRenderer.prototype._showTooltip.call(fake, {}, d);
  return el.innerHTML;
}

test('tooltip of a collapsed card contains the signal', () => {
  const html = tooltipFor({ name: 'billing', node_type: 'service', _vgroup: true, _renderMode: 'collapsed_group', _signal: 'confidence 30% · no evidence' });
  assert.match(html, /nht-signal">confidence 30% · no evidence</);
});

test('tooltip of a declared card still prints the declared line', () => {
  const html = tooltipFor({ name: 'redis', node_type: 'cache', confidence: 1, _signal: 'declared' });
  assert.match(html, /nht-signal">declared</);
  assert.equal(nodeHasDoubt({ confidence: 1, _signal: 'declared' }), false);
});

test('fit mode storage that throws never breaks the page', () => {
  globalThis.localStorage = { getItem() { throw new Error('blocked'); }, setItem() { throw new Error('blocked'); } };
  assert.equal(readFitMode(), 'readable');
  assert.doesNotThrow(() => writeFitMode('all'));
  const mem = {};
  globalThis.localStorage = { getItem: k => mem[k] ?? null, setItem: (k, v) => { mem[k] = v; } };
  writeFitMode('all');
  assert.equal(readFitMode(), 'all');
  delete globalThis.localStorage;
});
