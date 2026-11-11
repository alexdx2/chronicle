import test from 'node:test';
import assert from 'node:assert/strict';
import { runLayout } from '../static/js/layout-client.js';

function fakeWorker() {
  const w = { terminated: 0, sent: [], terminate() { w.terminated++; }, postMessage(m) { w.sent.push(m); } };
  return w;
}

test('a worker answer resolves the promise and terminates the worker', async () => {
  const w = fakeWorker();
  const job = runLayout({ nodes: [] }, { createWorker: () => w, timeoutMs: 1000 });
  assert.equal(w.sent.length, 1);
  w.onmessage({ data: { id: 1, ok: true, result: { nodes: { a: { x: 1, y: 2 } } } } });
  assert.deepEqual(await job.promise, { nodes: { a: { x: 1, y: 2 } } });
  assert.equal(w.terminated, 1);
});

test('the time limit terminates the worker and rejects with {timeout:true}', async () => {
  const w = fakeWorker();
  const job = runLayout({}, { createWorker: () => w, timeoutMs: 20 });
  await assert.rejects(job.promise, (e) => e.timeout === true);
  assert.equal(w.terminated, 1);
});

test('cancel terminates the worker without settling', async () => {
  const w = fakeWorker();
  const job = runLayout({}, { createWorker: () => w, timeoutMs: 20 });
  job.cancel();
  assert.equal(w.terminated, 1);
  const r = await Promise.race([job.promise.then(() => 'settled', () => 'settled'), new Promise(r => setTimeout(() => r('pending'), 60))]);
  assert.equal(r, 'pending');
});

test('a worker error and a failed answer reject with {error}', async () => {
  const w = fakeWorker();
  const job = runLayout({}, { createWorker: () => w });
  w.onmessage({ data: { id: 1, ok: false, error: 'boom' } });
  await assert.rejects(job.promise, (e) => e.error === 'boom');
});

test('no Worker support throws synchronously (the caller falls back to the page)', () => {
  assert.throws(() => runLayout({}, { createWorker: () => { throw new ReferenceError('Worker is not defined'); } }), /Worker is not defined/);
});
