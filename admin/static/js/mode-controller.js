// mode-controller.js — Graph-tab orchestrator for Explore (All) mode.
// Bridges the store/renderer/explore modules into Alpine via the
// onStateChange callback. Workspace/Investigate modes were removed —
// path/impact analysis lives in the view-mode node pivots.

import { GraphStore } from './graph-store.js';
import { GraphRenderer } from './graph-renderer.js';
import { SelectionState } from './selection-state.js';
import { ExploreController } from './explore-controller.js';

export class ModeController {
  // Everything (the unfiltered explore render) lays the whole graph out with
  // dagre in the browser, synchronously. Two guards, both before any layout:
  // a hard upper bound on visible nodes, and a limit on the measured cost
  // driver — nodes plus the dummy nodes dagre adds for every rank an edge
  // crosses (estimateLayoutCost). Measured: 1229 shallow nodes cost less than
  // 485 nodes with deep chains, so node count alone admits graphs that block
  // the page for a minute. At 3000 dagre takes about 3 s in node, 1.5 s in
  // the browser; 4300 already takes 10 s.
  static EVERYTHING_LAYOUT_LIMIT = 1500;
  static EVERYTHING_LAYOUT_COST_LIMIT = 3000;

  constructor({ onStateChange } = {}) {
    this.store = new GraphStore();
    this.renderer = null;
    this.selection = null;
    this.explore = null;
    this._onStateChange = onStateChange || (() => {});
    this._edgeCategoryLookup = {};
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

  render() {
    if (!this.explore) return;
    const n = this.explore.visibleNodeCount();
    let tooLarge = null;
    if (n > ModeController.EVERYTHING_LAYOUT_LIMIT) {
      tooLarge = n + ' nodes';
    } else if (this.explore.layoutCost) {
      const c = this.explore.layoutCost();
      if (c.cost > ModeController.EVERYTHING_LAYOUT_COST_LIMIT) {
        tooLarge = c.nodes + ' nodes, ' + c.edges + ' edges (layout size ' + c.cost +
          ', limit ' + ModeController.EVERYTHING_LAYOUT_COST_LIMIT + ')';
      }
    }
    if (tooLarge) {
      if (this.renderer) this.renderer.destroy();
      if (this.container) {
        this.container.innerHTML = '<div class="empty-state">Too large to lay out: ' + tooLarge +
          '. Use System, Services or Components, or filter.</div>';
      }
      return;
    }
    this.explore.render();
  }

  exportText() {
    if (!this.explore) return '';
    return this.explore.exportText();
  }
}
