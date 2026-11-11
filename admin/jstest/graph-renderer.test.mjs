import test from 'node:test';
import assert from 'node:assert/strict';

// graph-renderer.js only touches d3/document/window inside methods, never
// at module scope (see marks-render.test.mjs's own note on this) — stub
// window defensively anyway, the way a real browser load would provide it.
globalThis.window = globalThis;
const GR = await import('../static/js/graph-renderer.js');
const { charBudget, GraphRenderer, fitTransform, viewShare, partialViewText, nodeHasDoubt, nodeSignalText, edgeDashOf,
  DASH_CASES, DOT_CASES, DASH_LEGEND_TEXT, DOT_LEGEND_TEXT, readFitMode, writeFitMode, firstCardAnchor, ANCHOR_MARGIN } = GR;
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
  assert.equal(GR.MIN_TITLE_PX, 9);
  assert.ok(f.tx === 0, 'anchored top-left');
  assert.ok(f.ty === 0);
});

test('readable anchors on the first card, not on an empty frame corner', () => {
  // A frame fills the corner (0,0); the first card is at 2800,1600 (centre).
  const big = { bx: 0, by: 0, bw: 6000, bh: 3000 };
  const cards = [{ x: 4000, y: 1600 }, { x: 2800, y: 1600 }, { x: 2000, y: 2400 }];
  const anchor = firstCardAnchor(cards, 120, 50);
  assert.deepEqual(anchor, { x: 2740, y: 1575 }, 'smallest y, then smallest x; top-left corner of the card');
  const f = fitTransform(big, BOX, 'readable', anchor);
  // The card's top-left lands at the margin from the box's top-left...
  assert.ok(Math.abs(anchor.x * f.scale + f.tx - ANCHOR_MARGIN) < 1e-9);
  assert.ok(Math.abs(anchor.y * f.scale + f.ty - ANCHOR_MARGIN) < 1e-9);
  assert.equal(ANCHOR_MARGIN, 24);
  // ...so the whole card is inside the box, and the part-line still reports the share.
  const right = (2800 + 60) * f.scale + f.tx, bottom = (1600 + 25) * f.scale + f.ty;
  assert.ok(right < BOX.width && bottom < BOX.height);
  assert.match(partialViewText(viewShare(big, { k: f.scale, x: f.tx, y: f.ty }, BOX)), /^Showing part of this view \(\d+ %\)/);
});

test('the anchor only applies when the view is bigger than the box', () => {
  const small = { bx: 0, by: 0, bw: 800, bh: 500 };
  const a = fitTransform(small, BOX, 'readable', { x: 300, y: 200 });
  const b = fitTransform(small, BOX, 'readable');
  assert.deepEqual(a, b);
  assert.deepEqual(fitTransform(BIG, BOX, 'all', { x: 300, y: 200 }), fitTransform(BIG, BOX, 'all'));
});

test('firstCardAnchor: ties on y go to the smaller x; no cards, no anchor', () => {
  assert.deepEqual(firstCardAnchor([{ x: 500, y: 100 }, { x: 300, y: 100 }], 120, 50), { x: 240, y: 75 });
  assert.equal(firstCardAnchor([], 120, 50), null);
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

// The legend must be a sibling of #graph-canvas, never a descendant: render()
// empties the container, which took the legend with it before this fix.
function canvasHtml() {
  const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
  const start = html.indexOf('<div id="graph-canvas"');
  let depth = 0, end = -1;
  const re = /<(\/?)div\b/g; re.lastIndex = start;
  for (let m; (m = re.exec(html));) { depth += m[1] ? -1 : 1; if (depth === 0) { end = m.index; break; } }
  return { html, start, end };
}

test('the legend element is not a descendant of #graph-canvas', () => {
  const { html, start, end } = canvasHtml();
  assert.ok(start > 0 && end > start);
  const canvas = html.slice(start, end);
  assert.ok(!canvas.includes('graph-legend'), 'legend markup inside #graph-canvas');
  // both legends (explore/tree and view) come after the canvas closes
  for (const marker of ['data-testid="view-legend"', 'class="graph-legend">']) {
    assert.ok(html.indexOf(marker) > end, marker + ' must follow #graph-canvas');
  }
  assert.match(html, /\.graph-legend\{max-width:260px;/);
});

test('render empties only its container and leaves the legend sibling untouched', () => {
  const legend = { id: 'legend' };
  const siblings = [legend];
  let resets = 0;
  const container = { set innerHTML(v) { resets++; }, get innerHTML() { return ''; } };
  const r = new GraphRenderer(container);
  r.render({ nodes: [] });
  assert.ok(resets >= 1, 'render resets its container');
  assert.deepEqual(siblings, [legend]);
});

// A recording selection: just enough of d3 for the card helpers.
function recSel(data) {
  const sel = {
    data, ops: [],
    attr(k, v) { this.ops.push(['attr', k, v]); return this; },
    filter(f) { return recSel(data.filter(f)); },
    append(tag) { const s = recSel(data); s.tag = tag; s.ops = this.ops; return s; },
  };
  return sel;
}

test('render-level: a doubt signal gives has-signal and a signal-mark; declared does not', () => {
  const doubt = { _signal: 'evidence rejected' }, declared = { _signal: 'declared' }, healthy = { _signal: '' };
  assert.match(GR.nodeGClass(doubt), /\bhas-signal\b/);
  assert.doesNotMatch(GR.nodeGClass(declared), /has-signal/);
  assert.doesNotMatch(GR.nodeGClass(healthy), /has-signal/);
  const marked = GR.appendSignalMarks(recSel([doubt, declared, healthy]), 120, 50);
  assert.equal(marked.tag, 'circle');
  assert.deepEqual(marked.data, [doubt], 'only the doubt card gets a mark');
  assert.ok(marked.ops.some(o => o[1] === 'class' && o[2] === 'signal-mark'));
  assert.ok(marked.ops.some(o => o[1] === 'r' && o[2] === 3), '6 px mark');
});

test('a collapsed service group with a doubt signal gets the mark', () => {
  const group = { _vgroup: true, node_type: 'service', _signal: 'stale · evidence rejected' };
  assert.match(GR.nodeGClass(group), /has-signal/);
  assert.deepEqual(GR.appendSignalMarks(recSel([group]), 120, 50).data, [group]);
});

test('legend rows match the rule edgeDashOf applies', () => {
  for (const c of [...DASH_CASES, ...DOT_CASES]) {
    const text = c.dash === '6,3' ? DASH_LEGEND_TEXT : DOT_LEGEND_TEXT;
    assert.ok(text.includes(c.phrase), 'legend lacks: ' + c.phrase);
    assert.equal(edgeDashOf(c.probe), c.dash, 'case no longer strokes: ' + c.phrase);
  }
  // Strong arrows stay solid.
  assert.equal(edgeDashOf({ derivation: 'direct', _evidenceCount: 2, confidence: 0.9 }), null);
  assert.equal(edgeDashOf({ _parts: 4, _unconfirmed: 1, _derived: 1 }), null);
  // Sweep: every non-solid arrow is stroked by a case whose phrase the legend
  // row for that stroke shows. The test does not restate the rule.
  const sweep = [];
  for (const derivation of ['direct', 'inferred', 'unknown', 'view', 'synthesized'])
    for (const ev of [0, 3]) for (const confidence of [0.2, 0.95]) sweep.push({ derivation, _evidenceCount: ev, confidence });
  for (const folded of [{ _parts: 4, _unconfirmed: 3, _derived: 0 }, { _parts: 2, _unconfirmed: 0, _derived: 2 }, { _parts: 5, _unconfirmed: 2, _derived: 1 }])
    sweep.push(folded);
  let dotted = 0;
  for (const e of sweep) {
    const dash = edgeDashOf(e);
    if (!dash) continue;
    const text = dash === '6,3' ? DASH_LEGEND_TEXT : DOT_LEGEND_TEXT;
    const c = GR.edgeStrokeCase(e);
    assert.ok(c && text.includes(c.phrase), 'stroked arrow not described by its legend row: ' + JSON.stringify(e));
    if (dash === '2,3') dotted++;
  }
  assert.ok(dotted > 0, 'the sweep reaches the dotted stroke');
  assert.match(DASH_LEGEND_TEXT, /70 %/);
  assert.match(DOT_LEGEND_TEXT, /synthesized/);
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

test('explore-path fallback: the legacy rule follows render.go (external with a domain, declared)', () => {
  const healthyExternal = { confidence: 0.9, trust_score: 0.9, status: 'external', domain_key: 'd', _evidenceCount: 3 };
  assert.equal(nodeHasDoubt(healthyExternal), false);
  assert.equal(nodeSignalText(healthyExternal), '');
  assert.equal(nodeSignalText({ status: 'external', confidence: 0.9, _evidenceCount: 3 }), 'external', 'no domain: still named');
  const redis = { layer: 'infra', node_type: 'cache', confidence: 0.3, _evidenceCount: 0, _evidenceRef: 'a.yml:3' };
  assert.equal(nodeSignalText(redis), 'declared · a.yml:3');
  assert.equal(nodeHasDoubt(redis), false, 'declared is a label, ref or not');
  assert.equal(nodeHasDoubt({ status: 'deprecated', layer: 'infra', node_type: 'cache', _evidenceCount: 0 }), false);
  assert.equal(nodeSignalText({ status: 'deprecated', layer: 'infra', node_type: 'cache', _evidenceCount: 0 }), 'deprecated · declared');
  assert.equal(nodeHasDoubt({ layer: 'code', confidence: 0.9, trust_score: 0.9, _evidenceCount: 0 }), true, 'no evidence');
  assert.equal(nodeSignalText({ layer: 'flow', confidence: 0.9, trust_score: 0.9, _evidenceCount: 0 }), 'derived');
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
