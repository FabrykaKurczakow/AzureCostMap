import { describe, expect, it } from 'vitest';
import { mergeNeighbourhoods } from '@/lib/graph';
import {
  BUDGET,
  COL_W,
  LABEL_ROWS,
  ROW_H,
  expansionEstimate,
  layoutGraph,
  planLink,
  predictExpand,
} from '@/lib/graphLayout';
import type { LayoutItem } from '@/lib/graphLayout';
import type { GraphEdge, GraphNode, GraphResponse } from '@/types/api';
import VM_SHARED from '@/test/fixtures/graph/graph-vm-shared.json';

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

// tenant → sub → rg-a (vm), rg-b (the vm's disk lives here); rg-a has a rest.
const T = node('tenant:t', 30, '');
const S = node('subscription:s', 30, 'tenant:t', { child_count: 2 });
const A = node('resource-group:a', 20, 'subscription:s');
const B = node('resource-group:b', 10, 'subscription:s');
const VM = node('resource:vm', 15, 'resource-group:a');
const D = node('resource:d', 10, 'resource-group:b', { stub: true });
const E: GraphEdge = {
  source: VM.id,
  target: D.id,
  type: 'attaches_disk',
  props: { lun: 0, caching: 'None' },
};

const base = [
  resp(T, [S]),
  resp(S, [A, B]),
  resp(A, [VM], [], { count: 3, amount: 5 }),
  resp(VM, [D], [E]),
];
const byId = (items: LayoutItem[], id: string): LayoutItem | undefined =>
  items.find((i) => i.id === id);

describe('layoutGraph', () => {
  it('children sit one column right of their parent; no two items overlap', () => {
    const items = layoutGraph(mergeNeighbourhoods(base), new Set([T.id, S.id, A.id, VM.id]));
    const keys = new Map(items.map((i) => [i.key, i]));
    for (const i of items) {
      const p = i.parentKey === null ? undefined : keys.get(i.parentKey);
      if (p) expect(i.x).toBe(p.x + COL_W);
    }
    for (const a of items)
      for (const b of items)
        if (a !== b && a.x === b.x) expect(Math.abs(a.y - b.y)).toBeGreaterThanOrEqual(ROW_H);
  });

  it('lists siblings EUR desc, then rest, in columns tenant | subscriptions | RGs | resources', () => {
    const items = layoutGraph(mergeNeighbourhoods(base), new Set([T.id, S.id, A.id]));
    expect(byId(items, T.id)?.x).toBe(0);
    expect(byId(items, S.id)?.x).toBe(COL_W);
    expect((byId(items, A.id)?.y ?? 0) < (byId(items, B.id)?.y ?? 0)).toBe(true);
    const rest = items.find((i) => i.type === 'rest');
    expect(rest?.x).toBe(3 * COL_W);
    expect((byId(items, VM.id)?.y ?? 0) < (rest?.y ?? 0)).toBe(true);
  });

  it('an unloaded-parent stub sits beside its VM, then moves under its parent once loaded', () => {
    const before = layoutGraph(mergeNeighbourhoods(base), new Set([T.id, S.id, A.id, VM.id]));
    expect(byId(before, D.id)).toMatchObject({
      stub: true,
      parentKey: byId(before, VM.id)?.key,
      x: 4 * COL_W,
    });

    const loadedB = [...base, resp(B, [{ ...D, stub: false }])];
    const after = layoutGraph(
      mergeNeighbourhoods(loadedB),
      new Set([T.id, S.id, A.id, B.id, VM.id]),
    );
    expect(byId(after, D.id)).toMatchObject({
      stub: false,
      parentKey: byId(after, B.id)?.key,
      x: 3 * COL_W,
    });
    expect(after.filter((i) => i.id === D.id)).toHaveLength(1);
  });

  it('a stub in its parent’s rest sits outside the rest item', () => {
    // The VM's disk lives in rg-a's rest: rg-a lists only the VM.
    const D2 = node('resource:d2', 4, 'resource-group:a', { stub: true });
    const E2: GraphEdge = { ...E, target: D2.id };
    const g = mergeNeighbourhoods([
      resp(T, [S]),
      resp(S, [A]),
      resp(A, [VM, D2], [E2], { count: 1, amount: 4 }),
    ]);
    const items = layoutGraph(g, new Set([T.id, S.id, A.id]));
    const rest = items.find((i) => i.type === 'rest');
    expect(byId(items, D2.id)).toMatchObject({ stub: true, parentKey: byId(items, A.id)?.key });
    expect((byId(items, D2.id)?.y ?? 0) > (rest?.y ?? 0)).toBe(true);
    expect(g.loaded.get(A.id)?.rest).toEqual({ count: 1, amount: 4 });
  });

  it('nothing before the root loads', () => {
    expect(layoutGraph(mergeNeighbourhoods([undefined]), new Set())).toEqual([]);
  });

  it('tidy tree: leaves on consecutive rows, parents centred, subtrees apart', () => {
    // tenant → s (open: a, b) and s2 (closed); a is open with its VM and rest.
    const S2 = node('subscription:s2', 5, 'tenant:t');
    const g = mergeNeighbourhoods([
      resp(T, [S, S2]),
      resp(S, [A, B]),
      resp(A, [VM], [], { count: 3, amount: 5 }),
    ]);
    const items = layoutGraph(g, new Set([T.id, S.id, A.id]));
    const y = (id: string): number => byId(items, id)?.y ?? NaN;
    const rest = items.find((i) => i.type === 'rest');
    // a's children: VM, then rest, on consecutive rows.
    expect((rest?.y ?? 0) - y(VM.id)).toBe(ROW_H);
    // A parent is centred on its first and last child.
    expect(y(A.id)).toBe((y(VM.id) + (rest?.y ?? 0)) / 2);
    expect(y(S.id)).toBe((y(A.id) + y(B.id)) / 2);
    expect(y(T.id)).toBe((y(S.id) + y(S2.id)) / 2);
    // The next sibling starts below the whole subtree before it and clears the expanded node's
    // below-left label.
    expect(y(B.id)).toBeGreaterThan(rest?.y ?? 0);
    expect(y(B.id) - y(A.id)).toBeGreaterThanOrEqual(LABEL_ROWS * ROW_H);
    expect(y(S2.id) - y(S.id)).toBeGreaterThanOrEqual(LABEL_ROWS * ROW_H);
    // No two drawn items share a row band, across columns too (only parents sit between rows).
    const leaves = items.filter((i) => !items.some((c) => c.parentKey === i.key));
    const rows = leaves.map((i) => i.y).sort((p, q) => p - q);
    for (let i = 1; i < rows.length; i++)
      expect((rows[i] ?? 0) - (rows[i - 1] ?? 0)).toBeGreaterThanOrEqual(ROW_H);
    // Deterministic.
    expect(layoutGraph(g, new Set([T.id, S.id, A.id]))).toEqual(items);
  });
});

// The top 10 + chip in the layout, and the 400-node budget's inputs.
describe('top 10 + chip and the budget', () => {
  const kids = Array.from({ length: 13 }, (_, i) =>
    node(`resource-group:r${String(i).padStart(2, '0')}`, 100 - i, S.id),
  );
  const g = mergeNeighbourhoods([resp(T, [S]), resp(S, kids, [], { count: 7, amount: 3 })]);
  const open = new Set([T.id, S.id]);

  it('places the top 10, then the chip, then rest; a reveal places all 13 and no chip', () => {
    const items = layoutGraph(g, open);
    const col = items.filter((i) => i.x === 2 * COL_W).sort((a, b) => a.y - b.y);
    expect(col.map((i) => i.type)).toEqual([...Array<string>(10).fill('node'), 'more', 'rest']);
    expect(col.slice(0, 10).map((i) => i.id)).toEqual(kids.slice(0, 10).map((k) => k.id));
    expect(col[10]?.key).toBe(`>${T.id}>${S.id}>more`);
    // The drawn count is what the "N / 400 nodes" chip shows: root, sub, 10, chip, rest.
    expect(items).toHaveLength(1 + 1 + 10 + 1 + 1);
    const all = layoutGraph(g, open, new Set([S.id]));
    expect(all.filter((i) => i.type === 'more')).toHaveLength(0);
    expect(all).toHaveLength(1 + 1 + 13 + 1);
  });

  it('expansionEstimate bounds an unloaded expansion: top 10 + chip + rest, or a VM’s disks', () => {
    expect(BUDGET).toBe(400);
    const rg = (cc: number): GraphNode => node('resource-group:x', 1, S.id, { child_count: cc });
    expect(expansionEstimate(rg(0))).toBe(0);
    expect(expansionEstimate(rg(4))).toBe(4);
    expect(expansionEstimate(rg(10))).toBe(10);
    expect(expansionEstimate(rg(11))).toBe(11);
    expect(expansionEstimate(rg(50))).toBe(11);
    expect(expansionEstimate(rg(900))).toBe(12);
    expect(expansionEstimate(node('resource:vm', 1, A.id, { child_count: 3 }))).toBe(3);
    expect(expansionEstimate(rg(-1))).toBe(0);
    // A root (figure served) adds at most top 10 + managed RG + chip + rest.
    const root = node('resource:vm', 1, A.id, {
      child_count: 3,
      meta: { ...VM.meta, with_attachments_amount: 4 },
    });
    expect(expansionEstimate(root)).toBe(13);
  });

  it('an expanded root’s reach goes through the layout, so the budget counts it', () => {
    const g = mergeNeighbourhoods([VM_SHARED]);
    const id = VM_SHARED.focus.id;
    expect(layoutGraph(g, new Set())).toHaveLength(1);
    const open = layoutGraph(g, new Set([id]));
    expect(open).toHaveLength(1 + VM_SHARED.nodes.length);
    expect(open.filter((i) => i.parentKey === `>${id}`)).toHaveLength(VM_SHARED.nodes.length);
  });

  it('predictExpand: exact once loaded; an unloaded VM’s known disks are not counted twice', () => {
    // rg-a's response already carries the VM's disk edge and the disk (a stub).
    const g2 = mergeNeighbourhoods([resp(T, [S]), resp(S, [A, B]), resp(A, [VM, D], [E])]);
    const open2 = new Set([T.id, S.id, A.id]);
    const now = layoutGraph(g2, open2).length;
    // The VM (child_count 1) adds its disk beside it, already known: +1, not +2.
    expect(predictExpand(g2, open2, new Set(), VM)).toBe(now + 1);
    expect(layoutGraph(g2, new Set(open2).add(VM.id))).toHaveLength(now + 1);
    // An unloaded RG (child_count 1) adds its estimate.
    expect(predictExpand(g2, open2, new Set(), B)).toBe(now + 1);
    // Loaded: the layout's own count.
    const g3 = mergeNeighbourhoods([...base]);
    expect(predictExpand(g3, open2, new Set(), VM)).toBe(
      layoutGraph(g3, new Set(open2).add(VM.id)).length,
    );
  });
});

// A deep link's chain — pins for members in `rest`, auto-revealed chips for 11–50.
describe('planLink', () => {
  // sub lists 13 RGs (r00…r12) + rest; r11 (rank 12) lists 3 resources + rest 5 (x is in rest).
  const kids = Array.from({ length: 13 }, (_, i) =>
    node(`resource-group:r${String(i).padStart(2, '0')}`, 100 - i, S.id),
  );
  const r11 = kids[11] ?? A;
  const res = [0, 1, 2].map((i) => node(`resource:k${i}`, 10 - i, r11.id, { child_count: 0 }));
  const x = node('resource:x', 0.5, r11.id, { child_count: 0 });
  const g = mergeNeighbourhoods([
    resp(T, [S]),
    resp(S, kids, [], { count: 7, amount: 3 }),
    resp(r11, res, [], { count: 5, amount: 2 }),
    resp(x, []),
  ]);
  const open = new Set([T.id, S.id, r11.id]);
  const chain = [T.id, S.id, r11.id, x.id];

  it('an ancestor ranked 11–50 reveals its parent’s chip; a target in rest is pinned', () => {
    const plan = planLink(g, chain, open, new Set(), new Set());
    expect(plan).toEqual({ reveal: [S.id], pin: [x.id], refused: null });
    const items = layoutGraph(g, open, new Set(plan.reveal), new Set(plan.pin));
    // Pinned beside the rest pill, counted in the drawn total (the budget).
    const pin = byId(items, x.id);
    expect(pin).toMatchObject({ pinned: true, stub: true, parentKey: byId(items, r11.id)?.key });
    const rest = items.find((i) => i.type === 'rest' && i.parentKey === byId(items, r11.id)?.key);
    expect((pin?.y ?? 0) > (rest?.y ?? 0)).toBe(true);
    expect(items).toHaveLength(1 + 1 + 13 + 1 + 3 + 1 + 1);
  });

  it('a target ranked 11–50 reveals its own parent’s chip', () => {
    expect(planLink(g, [T.id, S.id, r11.id], open, new Set(), new Set()).reveal).toEqual([S.id]);
    // Already revealed, or ranked in the top 10: nothing to do.
    expect(planLink(g, [T.id, S.id, r11.id], open, new Set([S.id]), new Set()).reveal).toEqual([]);
    expect(planLink(g, [T.id, S.id, kids[0]?.id ?? ''], open, new Set(), new Set())).toEqual({
      reveal: [],
      pin: [],
      refused: null,
    });
  });

  it('stops at the first parent not loaded', () => {
    const g2 = mergeNeighbourhoods([resp(T, [S]), resp(S, kids, [], { count: 7, amount: 3 })]);
    expect(planLink(g2, chain, open, new Set(), new Set())).toEqual({
      reveal: [S.id],
      pin: [],
      refused: null,
    });
  });

  it('a reveal over the budget is refused and the walk stops (no pin below it)', () => {
    const many = Array.from({ length: 450 }, (_, i) =>
      node(`resource-group:m${String(i).padStart(3, '0')}`, 1000 - i, S.id),
    );
    const target = many[20] ?? A;
    const big = mergeNeighbourhoods([resp(T, [S]), resp(S, many), resp(target, [], [], null)]);
    const plan = planLink(big, [T.id, S.id, target.id], open, new Set(), new Set());
    expect(plan.reveal).toEqual([]);
    expect(plan.refused).toEqual({ parentId: S.id, count: 440, drawn: 1 + 1 + 450 });
  });
});
