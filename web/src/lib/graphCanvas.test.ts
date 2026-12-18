import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { mergeNeighbourhoods } from '@/lib/graph';
import {
  AMBER_STEPS,
  MAX_D,
  MIN_D,
  arcGeometry,
  nodeDiameter,
  presentRelations,
  shareStep,
  toCanvas,
} from '@/lib/graphCanvas';
import { COL_W, ROW_H, layoutGraph } from '@/lib/graphLayout';

describe('arcGeometry (same-column relation arcs)', () => {
  it('bows wider with the rows spanned, clamped inside one column', () => {
    expect(arcGeometry(1).bow).toBe(46);
    expect(arcGeometry(2).bow).toBeGreaterThan(arcGeometry(1).bow);
    // A disk 30 rows from its VM: the arc stays within one column, its label too.
    const far = arcGeometry(30);
    expect(far.bow).toBe(COL_W - 30);
    expect(far.labelDx).toBeGreaterThan(-COL_W);
    expect(arcGeometry(-1).bow).toBe(24);
  });

  it('clamped arcs share the label x; their labels stay apart by y (half a row at least)', () => {
    // A VM at row 0, disks at rows 6 and 30: both clamped, so one x, midpoints 12 rows apart.
    const [a, b] = [6, 30].map((r) => ({ x: arcGeometry(r).labelDx, y: (r * ROW_H) / 2 }));
    expect(a?.x).toBe(b?.x);
    expect(Math.abs((a?.y ?? 0) - (b?.y ?? 0))).toBeGreaterThanOrEqual(ROW_H / 2);
    // Neighbouring targets: midpoints exactly half a row apart, clear of an 11 px label.
    expect(ROW_H / 2).toBeGreaterThanOrEqual(11);
  });
});
import type { GraphEdge, GraphNode, GraphResponse } from '@/types/api';
import CLUSTER from '@/test/fixtures/graph/graph-cluster.json';
import VM_SHARED from '@/test/fixtures/graph/graph-vm-shared.json';

describe('nodeDiameter', () => {
  it('10 px at €0, 44 px at the max, monotone in √amount', () => {
    expect(nodeDiameter(0, 100)).toBe(MIN_D);
    expect(nodeDiameter(100, 100)).toBe(MAX_D);
    expect(nodeDiameter(25, 100)).toBeCloseTo(MIN_D + (MAX_D - MIN_D) * 0.5);
    expect(nodeDiameter(1, 100)).toBeLessThan(nodeDiameter(4, 100));
  });
  it('negative, NaN, zero max and above-max inputs stay within 10–44', () => {
    expect(nodeDiameter(-5, 100)).toBe(MIN_D);
    expect(nodeDiameter(Number.NaN, 100)).toBe(MIN_D);
    expect(nodeDiameter(5, 0)).toBe(MIN_D);
    expect(nodeDiameter(5, Number.NaN)).toBe(MIN_D);
    expect(nodeDiameter(500, 100)).toBe(MAX_D);
  });
});

describe('shareStep', () => {
  it('buckets share of parent EUR into the 5 amber steps', () => {
    expect(shareStep(4.99, 100)).toBe(1);
    expect(shareStep(5, 100)).toBe(2);
    expect(shareStep(15, 100)).toBe(3);
    expect(shareStep(30, 100)).toBe(4);
    expect(shareStep(50, 100)).toBe(5);
    expect(shareStep(100, 100)).toBe(5);
  });
  it('zero, negative and NaN are the hatched neutral step; a €0 parent is step 5', () => {
    expect(shareStep(0, 100)).toBe('zero');
    expect(shareStep(-3, 100)).toBe('zero');
    expect(shareStep(Number.NaN, 100)).toBe('zero');
    expect(shareStep(3, 0)).toBe(5);
  });
});

function node(
  id: string,
  amount: number,
  parent: string,
  extra: Partial<GraphNode> = {},
): GraphNode {
  return {
    id,
    kind: id.slice(0, id.indexOf(':')),
    name: id,
    amount,
    parent_id: parent,
    parent_name: parent,
    child_count: 1,
    stub: false,
    shared_by: 0,
    meta: {
      type: '',
      sku: '',
      status: 'live',
      location: '',
      with_attachments_amount: null,
      attachments_as_of: null,
    },
    ...extra,
  };
}
function resp(
  focus: GraphNode,
  nodes: GraphNode[],
  edges: GraphEdge[] = [],
  rest: GraphResponse['rest'] = null,
): GraphResponse {
  return {
    billing_currency: 'EUR',
    month: '2026-11',
    focus: { ...focus, attachments: null },
    ancestors: [],
    nodes,
    edges,
    rest,
  };
}

// tenant → rg (vm, rest) ; the vm's OS disk lives in another, unloaded RG.
const T = node('tenant:t', 100, '');
const G = node('resource-group:g', 100, 'tenant:t');
const VM = node('resource:vm', 4, 'resource-group:g');
const D = node('resource:d', 0, 'resource-group:other', { stub: true });
const E: GraphEdge = {
  source: VM.id,
  target: D.id,
  type: 'attaches_disk',
  props: { lun: -1, caching: 'ReadWrite' },
};
const hoods = [resp(T, [G]), resp(G, [VM], [], { count: 7, amount: 96 }), resp(VM, [D], [E])];

describe('toCanvas', () => {
  const g = mergeNeighbourhoods(hoods);
  const closedVm = new Set([T.id, G.id]);
  const openVm = new Set([T.id, G.id, VM.id]);

  it('sizes against the root, colours by share of parent, carries rest', () => {
    const c = toCanvas(layoutGraph(g, closedVm), g, closedVm);
    const by = (id: string | null) => c.nodes.find((n) => (n.node?.id ?? null) === id);
    expect(by(T.id)).toMatchObject({ diameter: MAX_D, step: 5 });
    expect(by(VM.id)).toMatchObject({ step: 1 });
    expect(by(null)).toMatchObject({ type: 'rest', rest: { count: 7, amount: 96 } });
    // The rest's EUR is the server's residual: drawing it never adds to a sum.
    expect(c.edges.every((e) => e.label === null)).toBe(true);
  });

  it('a disk edge is drawn only for an open VM, labelled; it replaces the layout line', () => {
    const closed = toCanvas(layoutGraph(g, closedVm), g, closedVm);
    expect(closed.nodes.some((n) => n.node?.id === D.id)).toBe(false);

    const c = toCanvas(layoutGraph(g, openVm), g, openVm);
    const disk = c.nodes.find((n) => n.node?.id === D.id);
    expect(disk).toMatchObject({ stub: true, step: 'zero', diameter: MIN_D });
    const lines = c.edges.filter((e) => e.target === disk?.key);
    expect(lines).toEqual([expect.objectContaining({ label: 'OS disk · ReadWrite' })]);
  });

  it('a cut container draws the "more" chip with the hidden children’s count and EUR', () => {
    const kids = Array.from({ length: 12 }, (_, i) => node(`resource:k${i}`, 12 - i, G.id));
    const g2 = mergeNeighbourhoods([resp(T, [G]), resp(G, kids)]);
    const open = new Set([T.id, G.id]);
    const c = toCanvas(layoutGraph(g2, open), g2, open);
    const more = c.nodes.find((n) => n.type === 'more');
    // Ranks 11 and 12: €2 + €1.
    expect(more).toMatchObject({ node: null, more: { from: 11, to: 12, count: 2, amount: 3 } });
    expect(c.edges.some((e) => e.target === more?.key && e.label === null)).toBe(true);
    expect(c.nodes.filter((n) => n.type === 'node')).toHaveLength(2 + 10);
  });

  it('a pinned link target in its parent’s rest carries that rest', () => {
    const X = node('resource:x', 1, G.id);
    const g2 = mergeNeighbourhoods([...hoods, resp(X, [])]);
    const open = new Set([T.id, G.id]);
    const c = toCanvas(layoutGraph(g2, open, new Set(), new Set([X.id])), g2, open);
    expect(c.nodes.find((n) => n.node?.id === X.id)).toMatchObject({
      stub: true,
      pinned: { count: 7, amount: 96 },
    });
    // Not pinned: not drawn, and a drawn node carries no pin.
    const plain = toCanvas(layoutGraph(g2, open), g2, open);
    expect(plain.nodes.find((n) => n.node?.id === X.id)).toBeUndefined();
    expect(plain.nodes.every((n) => n.pinned === undefined)).toBe(true);
  });

  it('nothing before the root loads', () => {
    const empty = mergeNeighbourhoods([undefined]);
    expect(toCanvas(layoutGraph(empty, new Set()), empty, new Set())).toEqual({
      nodes: [],
      edges: [],
    });
  });
});

// The fills live in global.css; read from disk as in icicleDiff.test.ts.
const CSS = readFileSync('src/styles/global.css', 'utf8');
function cssVar(name: string): string {
  const m = new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6})`).exec(CSS);
  if (!m?.[1]) throw new Error(`no --${name}`);
  return m[1];
}
function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const v = parseInt(hex.slice(i, i + 2), 16) / 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function contrast(x: string, y: string): number {
  const [hi, lo] = [luminance(x), luminance(y)].sort((p, q) => q - p);
  return ((hi ?? 0) + 0.05) / ((lo ?? 0) + 0.05);
}

describe('amber steps (global.css)', () => {
  it('match the palette (#fbe6c2 … #c27410)', () => {
    expect(AMBER_STEPS.map((s) => cssVar(`amber-${s.step}`))).toEqual([
      '#fbe6c2',
      '#f6cd84',
      '#eeb04c',
      '#de9122',
      '#c27410',
    ]);
  });
  it.each(AMBER_STEPS)('step $step ($text): label ≥ 4.5:1', ({ step }) => {
    expect(contrast(cssVar(`amber-${step}`), cssVar('bg'))).toBeGreaterThanOrEqual(4.5);
  });
  it('the zero fill keeps the ≥ 3:1 outline; the node label on the canvas is ≥ 4.5:1', () => {
    expect(contrast(cssVar('muted'), cssVar('neutral-fill'))).toBeGreaterThanOrEqual(3);
    expect(contrast(cssVar('text'), cssVar('bg'))).toBeGreaterThanOrEqual(4.5);
  });
  it('relation edges and the shared badge use existing pairs (accent / text / muted on bg)', () => {
    expect(contrast(cssVar('accent'), cssVar('bg'))).toBeGreaterThanOrEqual(4.5);
    expect(contrast(cssVar('muted'), cssVar('bg'))).toBeGreaterThanOrEqual(4.5);
  });
});

// Relation edges of an expanded root, against the cluster and shared-VM fixtures (read only).
describe('relation edges', () => {
  it('drawn only while the root is expanded; the legend lists only the types drawn', () => {
    const g = mergeNeighbourhoods([VM_SHARED]);
    const id = VM_SHARED.focus.id;
    const closed = toCanvas(layoutGraph(g, new Set()), g, new Set());
    expect(closed.edges.filter((e) => e.relation !== null)).toEqual([]);
    expect(presentRelations(closed)).toEqual([]);
    const open = new Set([id]);
    const c = toCanvas(layoutGraph(g, open), g, open);
    // NIC → LB and NIC → public IP are drawn though their source is not the root.
    expect(presentRelations(c)).toEqual([
      'attaches_disk',
      'has_nic',
      'uses_public_ip',
      'in_lb_pool',
    ]);
    expect(c.edges.find((e) => e.relation === 'in_lb_pool')?.label).toBe(
      'load balancer pool, be-web',
    );
    expect(c.edges.find((e) => e.relation === 'attaches_disk')?.label).toBe('OS disk · ReadWrite');
    // A relation edge replaces the layout line between the same pair.
    const nic = c.nodes.find((n) => n.node?.name === 'nic-app-02')?.key;
    expect(c.edges.filter((e) => e.target === nic)).toHaveLength(1);
  });

  it('a cluster reach is coloured by share of the root figure, not of its €0 stub RG', () => {
    const g = mergeNeighbourhoods([CLUSTER]);
    const open = new Set([CLUSTER.focus.id]);
    const c = toCanvas(layoutGraph(g, open), g, open);
    const pool = c.nodes.find((n) => n.node?.name === 'vmss-system');
    // 288.00 of the 645.90 figure is 45%: step 4, not "≥ 50%" against a €0 parent.
    expect(pool?.step).toBe(4);
    // The managed RG is drawn under the root, with its manages_rg edge.
    expect(c.nodes.some((n) => n.node?.kind === 'resource-group')).toBe(true);
    expect(presentRelations(c)).toContain('manages_rg');
    // Top 10 + managed RG + chip + rest, plus the root.
    expect(c.nodes).toHaveLength(1 + 10 + 1 + 1 + 1);
  });
});
