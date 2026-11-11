// layout-client.js — page side of layout-worker.js: one layout per worker,
// a time limit, and the worker is terminated when the limit passes or the
// caller cancels. Everything (the unfiltered explore render) goes through it
// so a big graph never blocks the page.

export const LAYOUT_TIMEOUT_MS = 30000;
const WORKER_URL = '/js/layout-worker.js';

// runLayout(spec, {timeoutMs, createWorker}) -> { promise, cancel }.
// Throws synchronously when no worker can be made (no Worker support), so the
// caller can fall back to a layout on the page. The promise resolves with the
// layout result, rejects with {timeout: true} on the time limit or {error}
// on a worker failure.
// cancel() terminates the worker; the promise then never settles.
export function runLayout(spec, { timeoutMs = LAYOUT_TIMEOUT_MS, createWorker = () => new Worker(WORKER_URL) } = {}) {
  let timer = null, done = false;
  const worker = createWorker();   // throws without Worker support, before any promise exists
  const finish = () => {
    done = true;
    if (timer) clearTimeout(timer);
    try { worker.terminate(); } catch {}
  };
  const promise = new Promise((resolve, reject) => {
    worker.onmessage = (ev) => {
      if (done) return;
      const m = ev.data || {};
      finish();
      if (m.ok) resolve(m.result); else reject({ error: m.error || 'layout failed' });
    };
    worker.onerror = (ev) => {
      if (done) return;
      finish();
      reject({ error: String((ev && ev.message) || 'worker error') });
    };
    timer = setTimeout(() => {
      if (done) return;
      finish();
      reject({ timeout: true });
    }, timeoutMs);
    worker.postMessage({ id: 1, spec });
  });
  return { promise, cancel: () => { if (!done) finish(); } };
}
