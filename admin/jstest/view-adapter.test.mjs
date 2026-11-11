import test from 'node:test';
import assert from 'node:assert/strict';

// view-adapter.js is a classic script (window.ViewAdapter = {...}, no ES
// exports) — same load pattern index.html uses, just with window stubbed
// to globalThis so the assignment lands somewhere this test can read it
// back (see marks-render.test.mjs for the same pattern on graph-renderer.js).
globalThis.window = globalThis;
await import('../static/js/view-adapter.js');
const { adaptView } = globalThis.ViewAdapter;

function baseView(overrides) {
  return Object.assign({
    spec: { scope: { domain: 'tomandjerry' }, group: { by: 'service' }, collapse: true, layout: { preset: 'c2' } },
    groups: [],
    nodes: [],
    edges: [],
  }, overrides);
}

// ── V3: edge labels come from VEdge.Label, with the ×N weight suffix
// appended the way render.go's arrowLabel appends it — falling back to the
// old category-table label only when a server hasn't set `label` yet. ──

test('adaptView: edge label wins over the category table, verbatim, when weight is 1', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [{ from: 'svc:a', to: 'svc:b', kind: 'CONSUMES_TOPIC', label: 'sub', weight: 1 }],
  });
  const baseLookup = { CONSUMES_TOPIC: { category: 'async', color: '#2e5f8a', shortLabel: 'consumes' } };

  const adapted = adaptView(view, baseLookup);

  assert.equal(adapted.edges.length, 1);
  const e = adapted.edges[0];
  const overlay = adapted.lookupOverlay[e.edge_type];
  assert.ok(overlay, 'edge carrying a label gets an overlay entry');
  assert.equal(overlay.shortLabel, 'sub', 'label alone, no ×N at weight 1');
  assert.equal(overlay.category, 'async', 'category still comes from the base lookup');
});

test('adaptView: edge label gets the ×N weight suffix appended, same rule as render.go’s arrowLabel', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [{ from: 'svc:a', to: 'svc:b', kind: 'CALLS_SERVICE', label: 'HTTP', weight: 2 }],
  });
  const baseLookup = { CALLS_SERVICE: { category: 'sync', color: '#c23030', shortLabel: 'calls' } };

  const adapted = adaptView(view, baseLookup);

  const e = adapted.edges[0];
  const overlay = adapted.lookupOverlay[e.edge_type];
  assert.equal(overlay.shortLabel, 'HTTP ×2', 'base label + ×N, not the category’s "calls ×2"');
});

test('adaptView: no label (old server) falls back to the category table’s short label + ×N', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [{ from: 'svc:a', to: 'svc:b', kind: 'CALLS_SERVICE', weight: 2 }], // no `label` field at all
  });
  const baseLookup = { CALLS_SERVICE: { category: 'sync', color: '#c23030', shortLabel: 'calls' } };

  const adapted = adaptView(view, baseLookup);

  const e = adapted.edges[0];
  const overlay = adapted.lookupOverlay[e.edge_type];
  assert.equal(overlay.shortLabel, 'calls ×2', 'unchanged pre-F9 behaviour when label is absent');
});

test('adaptView: no label, weight 1 — no overlay entry, renderer falls through to the plain category lookup', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [{ from: 'svc:a', to: 'svc:b', kind: 'CALLS_SERVICE', weight: 1 }],
  });
  const baseLookup = { CALLS_SERVICE: { category: 'sync', color: '#c23030', shortLabel: 'calls' } };

  const adapted = adaptView(view, baseLookup);

  const e = adapted.edges[0];
  assert.equal(e.edge_type, 'CALLS_SERVICE', 'edge_type is the raw kind, untouched');
  assert.equal(adapted.lookupOverlay[e.edge_type], undefined, 'no synthetic overlay entry created');
});

// ── V2: a foreign node/card (VNode.domain set, or a C1 "other domain"
// collapsed card) carries a _foreign flag through the adapter so the
// renderer can style it as external. ──

test('adaptView: a VNode with domain set (a foreign neighbour) gets _foreign: true', () => {
  const view = baseView({
    nodes: [{ key: 'service:service:analytics:billing-api', name: 'billing-api', type: 'service', layer: 'service', boundary: true, domain: 'analytics' }],
  });

  const adapted = adaptView(view, {});

  assert.equal(adapted.nodes.length, 1);
  assert.equal(adapted.nodes[0]._foreign, true);
});

test('adaptView: an ordinary in-domain VNode (no domain field) gets _foreign: false', () => {
  const view = baseView({
    nodes: [{ key: 'service:service:tomandjerry:scoreboard-api', name: 'scoreboard-api', type: 'service', layer: 'service' }],
  });

  const adapted = adaptView(view, {});

  assert.equal(adapted.nodes[0]._foreign, false);
});

test('adaptView: a C1 other-domain card (VGroup kind domain, note "other domain") gets _foreign: true and no drill', () => {
  const view = baseView({
    spec: { scope: { domain: 'tomandjerry' }, group: { by: 'domain' }, collapse: true, layout: { preset: 'c1' } },
    groups: [
      { key: 'tomandjerry', name: 'tomandjerry', kind: 'domain', stats: { services: 3 } }, // own system box
      { key: 'analytics', name: 'analytics', kind: 'domain', note: 'other domain', stats: { services: 2 } }, // foreign
    ],
  });

  const adapted = adaptView(view, {});
  const own = adapted.nodes.find(n => n.node_key === 'tomandjerry');
  const foreign = adapted.nodes.find(n => n.node_key === 'analytics');

  assert.equal(own._foreign, false, 'this view’s own system box is not foreign');
  assert.equal(own._drill, true, 'the own system box keeps its drill affordance');

  assert.equal(foreign._foreign, true, 'the other-domain card is foreign');
  assert.equal(foreign._drill, false, 'a foreign card gets no drill affordance');
  assert.match(foreign._subtitle, /other domain/, 'the subtitle still names it as another domain');
});

// ── Fleet altitudes: C1 columns, expandable product cards, unassigned, repo ──

function fleetView(preset, groups, nodes) {
  return baseView({
    spec: { scope: { domain: '*' }, group: { by: 'domain' }, collapse: true, layout: { preset } },
    groups: groups || [],
    nodes: nodes || [],
  });
}
const byKey = (adapted, key) => adapted.nodes.find(n => n.node_key === key);

test('adaptView c1: actors left, products and domains centre, external and infra classes right, free infra centre', () => {
  const view = fleetView('c1', [
    { key: 'actor:customer', name: 'Customer', kind: 'actor' },
    { key: 'product:shop', name: 'Shop', kind: 'product', stats: { services: 2 } },
    { key: 'domain:billing', name: 'billing', kind: 'domain' },
    { key: 'external:payments', name: 'Payments', kind: 'external-class' },
    { key: 'infra:all', name: 'Infrastructure', kind: 'infra-class' },
  ], [{ key: 'infra:db', name: 'db', type: 'database', layer: 'infra' }]);
  const a = adaptView(view, {});
  assert.equal(byKey(a, 'actor:customer')._column, 'left');
  assert.equal(byKey(a, 'product:shop')._column, 'center');
  assert.equal(byKey(a, 'domain:billing')._column, 'center');
  assert.equal(byKey(a, 'external:payments')._column, 'right');
  assert.equal(byKey(a, 'infra:all')._column, 'right');
  assert.equal(byKey(a, 'infra:db')._column, 'center');
});

test('adaptView c2: no column anywhere; product with services is expandable, without is not', () => {
  const groups = [
    { key: 'product:shop', name: 'Shop', kind: 'product', stats: { services: 3 } },
    { key: 'product:empty', name: 'Empty', kind: 'product', stats: { services: 0 } },
    { key: 'actor:customer', name: 'Customer', kind: 'actor' },
  ];
  const a = adaptView(fleetView('c2', groups, [{ key: 'svc:a', name: 'a', type: 'service', layer: 'service' }]), {});
  a.nodes.forEach(n => assert.equal(n._column, undefined, n.node_key + ' has no column on c2'));
  assert.equal(byKey(a, 'product:shop')._expandable, true);
  assert.ok(!byKey(a, 'product:empty')._expandable);
});

test('adaptView c1: a product card is not expandable', () => {
  const a = adaptView(fleetView('c1', [{ key: 'product:shop', name: 'Shop', kind: 'product', stats: { services: 3 } }]), {});
  assert.ok(!byKey(a, 'product:shop')._expandable);
});

test('adaptView: kind unassigned is flagged _unassigned, other kinds are not', () => {
  const a = adaptView(fleetView('c1', [
    { key: 'product:unassigned', name: 'Unassigned', kind: 'unassigned' },
    { key: 'product:shop', name: 'Shop', kind: 'product' },
  ]), {});
  assert.equal(byKey(a, 'product:unassigned')._unassigned, true);
  assert.equal(byKey(a, 'product:shop')._unassigned, false);
});

test('adaptView: a VNode with repo carries _repo, without it an empty string', () => {
  const a = adaptView(fleetView('c2', [], [
    { key: 'svc:a', name: 'a', type: 'service', layer: 'service', repo: 'repo-a' },
    { key: 'svc:b', name: 'b', type: 'service', layer: 'service' },
  ]), {});
  assert.equal(byKey(a, 'svc:a')._repo, 'repo-a');
  assert.equal(byKey(a, 'svc:b')._repo, '');
});

test('adaptView c2: the Unassigned card with services is expandable, on c1 it is not', () => {
  const g = [{ key: 'product:unassigned', name: 'Unassigned', kind: 'unassigned', stats: { repos: 2, services: 3 } }];
  assert.equal(byKey(adaptView(fleetView('c2', g), {}), 'product:unassigned')._expandable, true);
  assert.ok(!byKey(adaptView(fleetView('c1', g), {}), 'product:unassigned')._expandable);
  g[0].stats.services = 0;
  assert.ok(!byKey(adaptView(fleetView('c2', g), {}), 'product:unassigned')._expandable);
});

// ── B2: a folded arrow carries counts, not a trust number ──

test('adaptView: a folded arrow keeps its counts and has no trust number', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [
      { from: 'svc:a', to: 'svc:b', kind: 'CALLS_SERVICE', weight: 10, parts: 10, confirmed: 6, unconfirmed: 4, derived: 0 },
      { from: 'svc:b', to: 'svc:a', kind: 'CALLS_SERVICE', weight: 1, parts: 1, confirmed: 0, unconfirmed: 1, derived: 0 },
    ],
  });
  const [folded, single] = adaptView(view, {}).edges;
  assert.equal(folded._parts, 10);
  assert.equal(folded._confirmed, 6);
  assert.equal(folded._unconfirmed, 4);
  assert.equal(folded.trust_score, null, 'no trust number on a folded arrow');
  assert.equal(single.trust_score, 0, 'an omitted trust on a single arrow is a real 0');
});

// ── fix round 1: a folded arrow is judged by its parts' proofs alone ──

const { edgeDashOf, edgeSignalLine } = await import('../static/js/graph-renderer.js');

test('edgeDashOf: 195 structural parts with one inferred are not dashed; mostly unconfirmed and all derived are', () => {
  const base = { derivation: 'inferred', confidence: 0.9, _evidenceCount: 3 };
  assert.equal(edgeDashOf({ ...base, _parts: 195, _confirmed: 195, _unconfirmed: 0, _derived: 0 }), null);
  assert.equal(edgeDashOf({ ...base, _parts: 10, _confirmed: 3, _unconfirmed: 7, _derived: 0 }), '6,3');
  assert.equal(edgeDashOf({ ...base, _parts: 4, _confirmed: 0, _unconfirmed: 0, _derived: 4 }), '6,3');
  assert.equal(edgeDashOf({ derivation: 'inferred', _parts: 1, _evidenceCount: 1 }), '6,3', 'single arrows unchanged');
});

test('edgeSignalLine: the counts replace the N-of-M signal', () => {
  const esc = x => x;
  const e = { _signal: '7 of 10 unconfirmed', _parts: 10, _confirmed: 3, _unconfirmed: 7, _derived: 0 };
  assert.equal(edgeSignalLine(e, esc), '! 3 confirmed, 7 unconfirmed');
  const g = { _signal: '7 of 10 unconfirmed', _parts: 10, _confirmed: 2, _unconfirmed: 7, _derived: 1 };
  assert.equal(edgeSignalLine(g, esc), '! 2 confirmed, 7 unconfirmed, 1 derived');
  const f = { _signal: '', _parts: 10, _confirmed: 6, _unconfirmed: 4, _derived: 0 };
  assert.equal(edgeSignalLine(f, esc), '6 confirmed, 4 unconfirmed');
  assert.equal(edgeSignalLine({ _signal: 'derived', _parts: 4, _confirmed: 0, _unconfirmed: 0, _derived: 4 }, esc), 'derived');
});

// ── final fix F2: a folded arrow has no trust number; its counts stand in ──
const { edgeTrustLine } = globalThis.ViewAdapter;

test('adaptView: folded arrow without trust gets null, not 100%; single and parts-0 missing trust read 0', () => {
  const view = baseView({
    nodes: [
      { key: 'svc:a', name: 'A', type: 'service', layer: 'service' },
      { key: 'svc:b', name: 'B', type: 'service', layer: 'service' },
    ],
    edges: [
      { from: 'svc:a', to: 'svc:b', kind: 'CALLS_SERVICE', weight: 10, parts: 10, confirmed: 0, unconfirmed: 10, derived: 0 },
      { from: 'svc:b', to: 'svc:a', kind: 'CALLS_SERVICE', weight: 1, parts: 1, confirmed: 0, unconfirmed: 1, derived: 0 },
      { from: 'svc:a', to: 'svc:a', kind: 'CALLS_SERVICE', weight: 1 }, // federated arrow: parts 0, real trust 0 omitted
    ],
  });
  const [folded, single, federated] = adaptView(view, {}).edges;
  assert.equal(folded.trust_score, null);
  assert.equal(folded.confidence, null);
  assert.equal(single.trust_score, 0);
  assert.equal(single.confidence, 0);
  assert.equal(federated.trust_score, 0);
  assert.equal(federated.confidence, 0);
});

test('edgeTrustLine: folded arrow prints its counts, warning when most are unconfirmed', () => {
  const warn = edgeTrustLine({ parts: 10, confirmed: 0, unconfirmed: 10, derived: 0, trust: null, confidence: null });
  assert.equal(warn.text, '0 confirmed, 10 unconfirmed');
  assert.equal(warn.warn, true);
  const ok = edgeTrustLine({ parts: 10, confirmed: 6, unconfirmed: 4, derived: 0, trust: null, confidence: null });
  assert.equal(ok.text, '6 confirmed, 4 unconfirmed');
  assert.equal(ok.warn, false);
  const half = edgeTrustLine({ parts: 4, confirmed: 1, unconfirmed: 2, derived: 1, trust: null, confidence: null });
  assert.equal(half.text, '1 confirmed, 2 unconfirmed, 1 derived');
  assert.equal(half.warn, false, '2*2 > 4 is false');
});

test('edgeTrustLine: a single arrow prints its number, 0 reads 0%', () => {
  assert.equal(edgeTrustLine({ parts: 1, trust: 0, confidence: 0 }).text, 'confidence 0%');
  assert.equal(edgeTrustLine({ parts: 1, trust: 0.9, confidence: 0.9 }).text, 'confidence 90%');
  assert.equal(edgeTrustLine({ parts: 0, trust: 0, confidence: 0 }).text, 'confidence 0%');
});

test('adaptView: a collapsed service group carries its signal into _signal', () => {
  const view = baseView({
    groups: [
      { key: 'service:service:d:a', name: 'a', kind: 'service', stats: {}, signal: 'stale · evidence rejected' },
      { key: 'service:service:d:b', name: 'b', kind: 'service', stats: {} },
    ],
  });
  const byKey = Object.fromEntries(adaptView(view, {}).nodes.map(n => [n.node_key, n]));
  assert.equal(byKey['service:service:d:a']._signal, 'stale · evidence rejected');
  assert.equal(byKey['service:service:d:b']._signal, '');
});

// G3: the server omits `signal` (omitempty) for a healthy card; the adapter
// makes it '' so a view card never falls to the explore-path legacy rule,
// which would mark {confidence .9, trust .9, status 'external', evidence 3}.
test('adaptView: a healthy card as the server sends it (no signal key) carries _signal "" and no doubt', async () => {
  const { nodeHasDoubt } = await import('../static/js/graph-renderer.js');
  const view = baseView({
    groups: [{ key: 'service:service:d:g', name: 'g', kind: 'service', stats: {} }],
    nodes: [{ key: 'svc:ext', name: 'Ext', type: 'service', layer: 'service', status: 'external',
              confidence: 0.9, trust: 0.9, evidence_count: 3 }],
  });
  const out = adaptView(view, {}).nodes;
  for (const n of out) {
    assert.equal(n._signal, '', n.node_key);
    assert.equal(nodeHasDoubt(n), false, n.node_key);
  }
});

// ── C6: the page asks for a domain key the database has ──
test('pickDomain: manifest name is a label; the first graph request uses domain_keys', () => {
  const { pickDomain } = globalThis.ViewAdapter;
  const info = { name: 'okeep.auto (autocar)', domain: 'okeep.auto (autocar)', domain_keys: ['auto'] };
  assert.equal(pickDomain(info, ''), 'auto');
  assert.equal(pickDomain(info, 'stale-domain'), 'auto');
  assert.equal('/api/graph?domain=' + pickDomain(info, ''), '/api/graph?domain=auto');
  assert.equal(pickDomain({ domain_keys: ['a', 'b'] }, 'b'), 'b');
  // no domain_keys (older/Pro server): behaviour unchanged
  assert.equal(pickDomain({ domain: 'x' }, ''), 'x');
  assert.equal(pickDomain({ domain_keys: [] }, 'r'), 'r');
  // G5: manifest name is not a key → the largest domain, not the first key
  const multi = { domain: 'Label', domain_keys: ['aaa', 'big', 'mid'] };
  assert.equal(pickDomain(multi, 'gone', { aaa: 3, big: 900, mid: 40 }), 'big');
  assert.equal(pickDomain(multi, '', { aaa: 3, big: 900, mid: 40 }), 'big');
  // info.domain wins over size when it is a key
  assert.equal(pickDomain({ domain: 'mid', domain_keys: ['aaa', 'big', 'mid'] }, 'gone', { aaa: 3, big: 900, mid: 40 }), 'mid');
  // remembered key wins over everything
  assert.equal(pickDomain(multi, 'aaa', { aaa: 3, big: 900 }), 'aaa');
});
