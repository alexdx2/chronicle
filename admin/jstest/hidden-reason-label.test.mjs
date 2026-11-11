import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

// hiddenReasonLabel lives inside the Alpine component in index.html (the
// dashboard is one file), so the test lifts the method out of the source.
const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
const m = html.match(/hiddenReasonLabel\(reason, type\) \{[\s\S]*?\n    \},/);
assert.ok(m, 'hiddenReasonLabel not found in index.html');
const hiddenReasonLabel = new Function('return {' + m[0].replace(/,$/, '') + '}')().hiddenReasonLabel;

test('hiddenReasonLabel: retired has a human label, not the raw word', () => {
  assert.equal(hiddenReasonLabel('retired'), 'retired — no longer in the code');
});

test('hiddenReasonLabel: existing reasons keep their labels', () => {
  assert.equal(hiddenReasonLabel('isolated'), 'nothing touches it in this view');
  assert.equal(hiddenReasonLabel(''), 'policy');
  assert.equal(hiddenReasonLabel('noise:test'), 'test code');
});

// ── final fix F5: the hidden line carries the budget names, and noise on an
// external reads "noise external" ──
const detailSrc = html.match(/hiddenDetail\(h\) \{[\s\S]*?\n    \},/);
assert.ok(detailSrc, 'hiddenDetail not found in index.html');
const host = new Function('return {' + m[0] + detailSrc[0].replace(/,$/, '') + '}')();

test('hiddenReasonLabel: noise:identifier on an external is "noise external"', () => {
  assert.equal(host.hiddenReasonLabel('noise:identifier', 'external_system'), 'noise external');
  assert.equal(host.hiddenReasonLabel('noise:identifier', 'provider'), 'identifier code');
});

test('hiddenDetail: budget line names up to 8, +N more, and the signalled count', () => {
  const names = ['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'];
  assert.equal(host.hiddenDetail({ type: 'provider', reason: 'budget', count: 11, names, more: 3, signalled: 2 }),
    'budget (2 with a signal): a, b, c, d, e, f, g, h, … +3');
  assert.equal(host.hiddenDetail({ type: 'provider', reason: 'budget', count: 2, names: ['a', 'b'] }), 'budget: a, b');
  assert.equal(host.hiddenDetail({ type: 'service', reason: 'isolated', count: 1, names: ['shared'] }),
    'nothing touches it in this view: shared');
  assert.equal(host.hiddenDetail({ type: 'external_system', reason: 'noise:identifier', count: 4 }), 'noise external');
});
