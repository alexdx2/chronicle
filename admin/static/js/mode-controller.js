// mode-controller.js — Graph-tab orchestrator for Explore (All) mode.
// Bridges the store/renderer/explore modules into Alpine via the
// onStateChange callback. Workspace/Investigate modes were removed —
// path/impact analysis lives in the view-mode node pivots.

import { GraphStore } from './graph-store.js';
import { GraphRenderer } from './graph-renderer.js';
import { SelectionState } from './selection-state.js';
import { ExploreController } from './explore-controller.js';
import { runLayout, LAYOUT_TIMEOUT_MS } from './layout-client.js';

export class ModeController {
  // Everything (the unfiltered explore render) lays the whole graph out with
  // dagre in a Web Worker (layout-worker.js), so the page never blocks, with
  // a time limit; the layout time depends on crossings, not just size, so no
  // size estimate is trustworthy (a 200-node/500-edge two-rank graph took
  // 8 s, a 600/1200 layered one 16 s). The one pre-check left is a hard node
  // bound for the obviously huge.
  static EVERYTHING_LAYOUT_LIMIT = 1500;
  static EVERYTHING_LAYOUT_TIMEOUT_MS = LAYOUT_TIMEOUT_MS;

  constructor({ onStateChange } = {}) {
    this.store = new GraphStore();
    this.renderer = null;
    this.selection = null;
    this.explore = null;
    this._onStateChange = onStateChange || (() => {});
    this._edgeCategoryLookup = {};
    this._layoutJob = null;   // the running worker layout, if any
    this._layoutSeq = 0;
    // Seams for tests: how a layout is started, and the timeout.
    this._runLayout = runLayout;
  }

  async init(containerEl) {
    this.container = containerEl;
    this.renderer = new GraphRenderer(containerEl);
    this.selection = new SelectionState({
      onChange: (state) => this._onStateChange(state),
    });

    // Fetch registry for structural edge types
    let structuralEdgeTypes = new Set();
    try {
      const res = await fetch('/api/registry');
      const registry = await res.json();
      if (registry.traversal_policy && registry.traversal_policy.structural_edge_types) {
        structuralEdgeTypes = new Set(registry.traversal_policy.structural_edge_types);
      }
    } catch {}

    this.explore = new ExploreController({
      store: this.store,
      renderer: this.renderer,
      selection: this.selection,
      onStateChange: (state) => this._onStateChange(state),
    });
    this.explore.setStructuralEdgeTypes(structuralEdgeTypes);
  }

  // render:false stores the data and builds the indexes only — booting
  // straight into a preset view must not lay the whole graph out first.
  loadGraph(apiResponse, { render = true } = {}) {
    if (!render) this.cancel();   // a view may be active: no Everything answer may land on it
    this.store.load(apiResponse);
    if (this.explore) this.explore.setEdgeCategoryLookup(this._edgeCategoryLookup);
    if (render) this.render();
  }

  setEdgeCategoryLookup(lookup) {
    this._edgeCategoryLookup = lookup || {};
    if (this.explore) this.explore.setEdgeCategoryLookup(lookup);
  }

  get mode() { return 'explore'; }

  setMode(mode) {
    // Only Explore remains; kept for call-site compatibility.
    this._onStateChange({ mode: 'explore' });
    this.render();
  }

  // render(): Everything. Returns a promise that settles when the draw (or
  // the message) is on the page; the page itself is never blocked meanwhile.
  render() {
    if (!this.explore) return Promise.resolve();
    this._cancelLayout();
    const seq = ++this._layoutSeq;
    const prepared = this.explore.prepare();   // the one filter pass of this render
    const n = prepared.args.nodes.length;
    if (n > ModeController.EVERYTHING_LAYOUT_LIMIT) {
      return this._showMessage('<div class="empty-state">Too large to lay out: ' + n +
        ' nodes. Use System, Services or Components, or filter.</div>');
    }
    let job;
    try {
      job = this._runLayout(prepared.spec, { timeoutMs: ModeController.EVERYTHING_LAYOUT_TIMEOUT_MS });
    } catch {
      this.explore.render(prepared);       // no worker support: lay out here
      return Promise.resolve();
    }
    this._layoutJob = job;
    this._showMessage('<div class="empty-state" data-testid="layout-progress">Laying out ' +
      n + ' nodes…</div>');
    return job.promise.then(
      (result) => {
        if (seq !== this._layoutSeq) return;
        this._layoutJob = null;
        this.explore.render(prepared, result);
      },
      (err) => {
        if (seq !== this._layoutSeq) return;
        this._layoutJob = null;
        if (err && err.timeout) {
          const secs = Math.round(ModeController.EVERYTHING_LAYOUT_TIMEOUT_MS / 1000);
          this._showMessage('<div class="empty-state">Too large to lay out: ' + n +
            ' nodes took longer than ' + secs + ' s. Use System, Services or Components, or filter.</div>');
        } else {
          const esc = t => String(t).replace(/[&<>]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' }[c]));
          this._showMessage('<div class="empty-state">Layout failed: ' +
            esc((err && err.error) || 'unknown error') + '</div>');
        }
      });
  }

  _cancelLayout() {
    if (this._layoutJob) { this._layoutJob.cancel(); this._layoutJob = null; }
  }

  // cancel(): whatever else the page is about to draw (a preset view, Tree)
  // owns the canvas now. Terminates a running Everything layout and bumps the
  // sequence, so neither its answer nor its timeout touches the canvas or
  // the validation snapshot.
  cancel() {
    this._layoutSeq++;
    this._cancelLayout();
  }

  // A message instead of a drawing: the renderer is torn down and the
  // validation snapshot of the previous draw is dropped, so nothing reports
  // a graph that is not on the screen.
  _showMessage(html) {
    if (this.renderer) this.renderer.destroy();
    if (this.container) this.container.innerHTML = html;
    window.__chronicleViewState = null;
    return Promise.resolve();
  }

  exportText() {
    if (!this.explore) return '';
    return this.explore.exportText();
  }
}
