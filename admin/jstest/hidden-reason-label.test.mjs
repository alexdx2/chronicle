import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

// hiddenReasonLabel lives inside the Alpine component in index.html (the
// dashboard is one file), so the test lifts the method out of the source.
const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
const m = html.match(/hiddenReasonLabel\(reason\) \{[\s\S]*?\n    \},/);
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
