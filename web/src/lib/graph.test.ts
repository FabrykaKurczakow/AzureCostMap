import { describe, expect, it } from 'vitest';
import {
  RELATION_TYPES,
  TOP_N,
  asOfText,
  attachedOf,
  buildOutline,
  childrenOf,
  cachingText,
  diskLabel,
  lunText,
  whereText,
  expandable,
  figureText,
  graphStatusLine,
  graphTableRows,
  isRoot,
  isShared,
  isStub,
  keepResource,
  kindText,
  mergeNeighbourhoods,
  moreText,
  pinText,
  plural,
  relationOf,
  relationText,
  shareOfParent,
  sharedText,
} from '@/lib/graph';
import { layoutGraph } from '@/lib/graphLayout';
import type { GraphEdge, GraphNode, GraphResponse } from '@/types/api';
import CLUSTER from '@/test/fixtures/graph/graph-cluster.json';
import RG_LARGEST from '@/test/fixtures/graph/graph-rg-largest.json';
import RG_OF_VM from '@/test/fixtures/graph/graph-rg-of-vm.json';
import VM_SHARED from '@/test/fixtures/graph/graph-vm-shared.json';
import SUB from '@/test/fixtures/graph/graph-subscription.json';
import TENANT from '@/test/fixtures/graph/graph-tenant.json';
import VM from '@/test/fixtures/graph/graph-vm.json';
import TREE from '@/test/fixtures/graph/tree.json';

function node(
  id: string,
  amount: number,
  parent: string,
  extra: Partial<GraphNode> = {},
): GraphNode {
  return {
    id,
    kind: id.slice(0, id.indexOf(':')),
    name: id.slice(id.indexOf(':') + 1),
    amount,
    parent_id: parent,
    parent_name: parent.slice(parent.indexOf(':') + 1),
    child_count: 0,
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

const disk = (src: string, dst: string, lun = 0): GraphEdge => ({
  source: src,
  target: dst,
  type: 'attaches_disk',
  props: { lun, caching: 'None' },
});

const FIXTURES: GraphResponse[] = [TENANT, SUB, RG_OF_VM, VM];

describe('attachment texts', () => {
  it('LUN / OS disk with caching, and the short column text', () => {
    const os = disk('resource:vm', 'resource:d', -1);
    expect(cachingText(disk('resource:vm', 'resource:d', 2))).toBe('LUN 2 · caching None');
    expect(cachingText(os)).toBe('OS disk · caching None');
    expect(lunText(os)).toBe('OS disk');
    expect(lunText(disk('resource:vm', 'resource:d', 0))).toBe('LUN 0');
  });

  it('where an attachment lives: this RG, another RG, a stub (summed or not), shared', () => {
    const d = node('resource:d', 1, 'resource-group:g');
    expect(whereText(d, 'resource-group:g', false)).toBe('in this RG');
    expect(whereText(d, 'resource-group:h', false)).toBe('in g');
    expect(whereText(d, 'resource-group:h', true)).toBe('stub, in g; not summed');
    expect(whereText(d, 'resource-group:h', true, true)).toBe('stub, in g');
    expect(whereText({ ...d, shared_by: 3 }, 'resource-group:g', false)).toBe(
      'in this RG; shared by 3, not included in any with-attachments figure',
    );
  });
});

describe('mergeNeighbourhoods', () => {
  it('dedups nodes by id and merges each focus as a node', () => {
    const t = node('tenant:t', 10, '', { child_count: 1 });
    const s = node('subscription:s', 10, 'tenant:t', { child_count: 1 });
    const g = mergeNeighbourhoods([resp(t, [s]), resp(s, [])]);
    expect([...g.nodes.keys()]).toEqual(['tenant:t', 'subscription:s']);
    expect(g.rootId).toBe('tenant:t');
  });

  it('a non-stub record beats a stub, whichever comes first', () => {
    const rg = node('resource-group:a', 5, 'subscription:s');
    const stubDisk = node('resource:d', 2, 'resource-group:b', { stub: true });
    const realDisk = { ...stubDisk, stub: false, child_count: 1 };
    const g1 = mergeNeighbourhoods([resp(rg, [stubDisk]), resp(realDisk, [])]);
    const g2 = mergeNeighbourhoods([resp(realDisk, []), resp(rg, [stubDisk])]);
    expect(g1.nodes.get('resource:d')?.stub).toBe(false);
    expect(g2.nodes.get('resource:d')?.stub).toBe(false);
  });

  it('dedups edges by source|type|target', () => {
    const vm = node('resource:vm', 3, 'resource-group:a', { child_count: 1 });
    const d = node('resource:d', 1, 'resource-group:a');
    const g = mergeNeighbourhoods([
      resp(vm, [d], [disk(vm.id, d.id)]),
      resp(d, [vm], [disk(vm.id, d.id)]),
    ]);
    expect(g.edges).toHaveLength(1);
  });

  it('skips neighbourhoods not loaded yet', () => {
    expect(mergeNeighbourhoods([undefined]).rootId).toBeNull();
  });
});

describe('conservation and the tenant = tree root check on the fixtures', () => {
  const g = mergeNeighbourhoods(FIXTURES);

  it('every expanded container: Σ listed children + rest = its amount ±€0.01', () => {
    const containers = [...g.loaded.keys()].filter((id) => g.nodes.get(id)?.kind !== 'resource');
    expect(containers).toHaveLength(3);
    for (const id of containers) {
      const c = childrenOf(g, id);
      const sum = (c?.listed ?? []).reduce((s, n) => s + n.amount, 0) + (c?.rest?.amount ?? 0);
      expect(Math.abs(sum - (g.nodes.get(id)?.amount ?? NaN))).toBeLessThan(0.01);
    }
  });

  it('each of the seven fixture responses conserves under the listed rule, alone and merged', () => {
    const all: GraphResponse[] = [TENANT, SUB, RG_OF_VM, VM, RG_LARGEST, CLUSTER, VM_SHARED];
    const merged = mergeNeighbourhoods(all);
    for (const r of all) {
      if (r.focus.kind === 'resource') continue;
      for (const g2 of [mergeNeighbourhoods([r]), merged]) {
        const c = childrenOf(g2, r.focus.id);
        const sum = (c?.listed ?? []).reduce((s, n) => s + n.amount, 0) + (c?.rest?.amount ?? 0);
        expect(Math.abs(sum - r.focus.amount), r.focus.id).toBeLessThan(0.01);
      }
    }
    expect(RG_LARGEST.rest).not.toBeNull();
    expect(childrenOf(merged, RG_LARGEST.focus.id)?.listed).toHaveLength(15);
  });

  it('disks cut into the RG rest stay out of the listing after the VM loads them as non-stubs', () => {
    const rg = RG_OF_VM.focus.id;
    const c = childrenOf(g, rg);
    expect(c?.listed.map((n) => n.name)).toEqual(['vm-app-01']);
    expect(c?.extras.map((n) => n.name)).toEqual(['data-app-01', 'data-app-02', 'os-app-01']);
    expect(c?.extras.every((n) => isStub(g, n.id))).toBe(true);
    // Summing the stubs would break conservation: their EUR is inside rest.amount.
    const withStubs = [...(c?.listed ?? []), ...(c?.extras ?? [])].reduce(
      (s, n) => s + n.amount,
      0,
    );
    expect(withStubs + (c?.rest?.amount ?? 0)).toBeGreaterThan(RG_OF_VM.focus.amount + 100);
  });

  it('the tenant amount equals the /api/tree root of the same month', () => {
    expect(Math.abs((g.nodes.get(g.rootId ?? '')?.amount ?? NaN) - TREE.amount)).toBeLessThan(0.01);
  });
});

describe('outline', () => {
  const g = mergeNeighbourhoods(FIXTURES);
  const open = new Set([TENANT.focus.id, SUB.focus.id, RG_OF_VM.focus.id, VM.focus.id]);

  it('walks tenant → subscription → RG → VM (a root) → its reach, then rest and the RG stubs', () => {
    const items = buildOutline(g, open);
    const rgAt = items.findIndex((i) => i.node?.id === RG_OF_VM.focus.id);
    const under = items
      .slice(rgAt + 1, rgAt + 10)
      .map((i) => [i.level, i.type, i.node?.name ?? 'rest', i.relation?.type ?? '']);
    // The root's sub-items are its reach grouped by relation (disks, then the NIC).
    expect(under).toEqual([
      [4, 'node', 'vm-app-01', ''],
      [5, 'attached', 'data-app-01', 'attaches_disk'],
      [5, 'attached', 'data-app-02', 'attaches_disk'],
      [5, 'attached', 'os-app-01', 'attaches_disk'],
      [5, 'attached', 'nic-app-01', 'has_nic'],
      [4, 'rest', 'rest', ''],
      [4, 'node', 'data-app-01', ''],
      [4, 'node', 'data-app-02', ''],
      [4, 'node', 'os-app-01', ''],
    ]);
    expect(items[0]).toMatchObject({ level: 1, expanded: true, parentId: null });
  });

  it('a closed item lists nothing under it; rest and attached items cannot expand', () => {
    const items = buildOutline(g, new Set([TENANT.focus.id]));
    expect(items.every((i) => i.level <= 2)).toBe(true);
    expect(items).toHaveLength(1 + TENANT.nodes.length);
    const all = buildOutline(g, open);
    expect(all.filter((i) => i.type !== 'node').every((i) => !i.expandable)).toBe(true);
  });

  it('posinset/setsize count siblings', () => {
    const subs = buildOutline(g, new Set([TENANT.focus.id])).filter((i) => i.level === 2);
    expect(subs.map((i) => i.posinset)).toEqual(subs.map((_, i) => i + 1));
    expect(subs.every((i) => i.setsize === subs.length)).toBe(true);
  });
});

describe('labels', () => {
  it('kind text: VM disks, a disk’s VM, container children', () => {
    const vm = node('resource:vm', 1, 'x', {
      child_count: 2,
      meta: { ...node('a:b', 0, '').meta, type: 'microsoft.compute/virtualmachines' },
    });
    const d = node('resource:d', 1, 'x', {
      child_count: 1,
      meta: { ...node('a:b', 0, '').meta, type: 'microsoft.compute/disks' },
    });
    expect(kindText(vm)).toBe('resource, 2 attached disks');
    expect(kindText(d)).toBe('resource, attached to 1 VM');
    expect(kindText(node('resource-group:r', 1, 'x', { child_count: 1 }))).toBe(
      'resource group, 1 child',
    );
    expect(kindText(node('resource:z', 0, 'x'))).toBe('resource');
  });

  it('disk edge label: LUN n, or OS disk for lun −1', () => {
    expect(diskLabel(disk('a', 'b', 0))).toBe('LUN 0 · None');
    expect(diskLabel(disk('a', 'b', -1))).toBe('OS disk · None');
  });

  it('attachedOf lists a VM’s disks and a disk’s VM', () => {
    const g = mergeNeighbourhoods(FIXTURES);
    expect(attachedOf(g, VM.focus.id).map((a) => [a.node.name, a.outgoing])).toEqual([
      ['data-app-01', true],
      ['data-app-02', true],
      ['os-app-01', true],
    ]);
    const osDisk = attachedOf(g, VM.focus.id)[2]?.node.id ?? '';
    expect(attachedOf(g, osDisk).map((a) => [a.node.name, a.outgoing])).toEqual([
      ['vm-app-01', false],
    ]);
  });
});

// The top 10 + the "11–50 · N more loaded" chip + rest.
describe('top 10 + chip', () => {
  const sum = (ns: readonly GraphNode[]): number => ns.reduce((s, n) => s + n.amount, 0);

  it('conservation: Σ shown + chip + rest = the container amount ±€0.01, on the fixtures', () => {
    const all: GraphResponse[] = [TENANT, SUB, RG_OF_VM, RG_LARGEST];
    const g = mergeNeighbourhoods(all);
    for (const r of all) {
      const c = childrenOf(g, r.focus.id);
      const total = sum(c?.shown ?? []) + (c?.more?.amount ?? 0) + (c?.rest?.amount ?? 0);
      expect(Math.abs(total - r.focus.amount), r.focus.id).toBeLessThan(0.01);
    }
    const sub = childrenOf(g, SUB.focus.id);
    expect(sub?.shown).toHaveLength(TOP_N);
    expect(sub?.more).toMatchObject({ from: 11, to: 14, count: 4 });
    expect(sub?.rest).toBeNull();
    const rg = childrenOf(g, RG_LARGEST.focus.id);
    expect(rg?.shown).toHaveLength(TOP_N);
    expect(rg?.more).toMatchObject({ from: 11, to: 15, count: 5 });
    expect(rg?.rest?.count).toBe(23);
    // The shown ten are the ten largest (EUR desc).
    expect(rg?.shown.map((n) => n.id)).toEqual(rg?.listed.slice(0, TOP_N).map((n) => n.id));
  });

  it('ten or fewer listed: no chip; revealed: every listed child, no chip', () => {
    const g = mergeNeighbourhoods([TENANT, SUB]);
    expect(childrenOf(g, TENANT.focus.id)?.shown).toHaveLength(6);
    expect(childrenOf(g, TENANT.focus.id)?.more).toBeNull();
    const all = childrenOf(g, SUB.focus.id, new Set([SUB.focus.id]));
    expect(all?.shown).toHaveLength(14);
    expect(all?.more).toBeNull();
  });

  it('the chip text and outline item sit between the shown children and rest', () => {
    // RG_LARGEST is the root of its own merge here (the fixture is not under SUB).
    const g2 = mergeNeighbourhoods([RG_LARGEST]);
    const items = buildOutline(g2, new Set([RG_LARGEST.focus.id]));
    expect(items.map((i) => i.type)).toEqual([
      'node',
      ...Array<string>(TOP_N).fill('node'),
      'more',
      'rest',
    ]);
    const more = items.at(-2);
    expect(more?.key).toBe(`>${RG_LARGEST.focus.id}>more`);
    expect(more?.expandable).toBe(false);
    expect(moreText(more?.more ?? { from: 0, to: 0, count: 0, amount: 0 }, 'EUR')).toMatch(
      /^11–15 · 5 more loaded · €[\d,.]+ · show$/,
    );
    expect(
      buildOutline(g2, new Set([RG_LARGEST.focus.id]), new Set([RG_LARGEST.focus.id])),
    ).toHaveLength(1 + 15 + 1);
  });
});

// A root's reach, against the cluster and shared-VM fixtures (read, never edited) and in-memory
// variants. Every shared node in the fixtures costs €0, so exclusion is proven on a non-zero variant.
describe('cost with attachments', () => {
  const sum = (ns: readonly GraphNode[]): number => ns.reduce((s, n) => s + n.amount, 0);
  const root = (id: string, amount: number, figure: number, extra: Partial<GraphNode> = {}) =>
    node(id, amount, 'resource-group:a', {
      meta: { ...node('a:b', 0, '').meta, with_attachments_amount: figure },
      ...extra,
    });
  const rootResp = (
    focus: GraphNode,
    nodes: GraphNode[],
    edges: GraphEdge[],
    rest: GraphResponse['rest'] = null,
  ): GraphResponse => ({
    ...resp(focus, nodes, edges),
    focus: {
      ...focus,
      attachments: {
        own_amount: focus.amount,
        with_attachments_amount: focus.meta.with_attachments_amount ?? focus.amount,
        by_type: {},
        shared: [],
        rest,
        as_of: null,
      },
    },
  });

  it('a root focus lists its reach in wire order, with its rest; reach nodes are not "listed"', () => {
    const g = mergeNeighbourhoods([VM]);
    const hood = g.loaded.get(VM.focus.id);
    expect(hood?.listed).toEqual(VM.nodes.map((n) => n.id));
    expect(hood?.rest).toBeNull();
    expect(hood?.attachments?.with_attachments_amount).toBe(
      VM.focus.attachments.with_attachments_amount,
    );
    expect(VM.nodes.every((n) => !g.listedAnywhere.has(n.id))).toBe(true);
    const cluster = mergeNeighbourhoods([CLUSTER]).loaded.get(CLUSTER.focus.id);
    expect(cluster?.listed).toHaveLength(15);
    expect(cluster?.rest).toEqual(CLUSTER.focus.attachments.rest);
    expect(cluster?.managed).toEqual(
      CLUSTER.nodes.filter((n) => n.kind === 'resource-group').map((n) => n.id),
    );
  });

  it('relationOf: by_type precedence, direction-aware (VMSS → disk, PE → AKS), contains-only', () => {
    const shared = mergeNeighbourhoods([VM_SHARED]).loaded.get(VM_SHARED.focus.id);
    expect(VM_SHARED.nodes.map((n) => [n.name, shared?.relation.get(n.id)?.type])).toEqual([
      ['pip-app-02', 'uses_public_ip'],
      ['os-app-02', 'attaches_disk'],
      ['lb-app', 'in_lb_pool'],
      ['nic-app-02', 'has_nic'],
    ]);
    const c = mergeNeighbourhoods([CLUSTER]).loaded.get(CLUSTER.focus.id);
    const type = (name: string): string | undefined =>
      c?.relation.get(CLUSTER.nodes.find((n) => n.name === name)?.id ?? '')?.type;
    // The VMSS is the source of disk edges, yet its bucket is has_node_pool.
    expect(type('vmss-system')).toBe('has_node_pool');
    expect(type('pe-aks-prod')).toBe('private_link_to');
    expect(type('kubernetes')).toBe('in_lb_pool');
    expect([...(c?.relation.values() ?? [])].some((r) => r.type === 'manages_rg')).toBe(true);
    expect(relationOf([], 'resource:x')).toEqual({ type: '', edge: null });
  });

  it('per relation type, Σ exclusive listed € = the wire by_type (VMs, no rest)', () => {
    for (const r of [VM, VM_SHARED] as GraphResponse[]) {
      const hood = mergeNeighbourhoods([r]).loaded.get(r.focus.id);
      const by = new Map<string, number>();
      for (const n of r.nodes)
        if (n.shared_by < 2) {
          const t = hood?.relation.get(n.id)?.type ?? '';
          by.set(t, (by.get(t) ?? 0) + n.amount);
        }
      for (const [t, amount] of Object.entries(r.focus.attachments?.by_type ?? {}))
        expect(Math.abs((by.get(t) ?? 0) - amount), t).toBeLessThan(0.01);
    }
  });

  it('merge: shared_by and the figure survive field by field, in both orders; € never summed', () => {
    const vm = root('resource:vm', 10, 22.34);
    // A degraded RG response (shared_by 0, no figure) and the root's reach (a stub, shared_by 2).
    const lbReal = node('resource:lb', 12.34, 'resource-group:a');
    const lbStub = { ...lbReal, stub: true, shared_by: 2 };
    const rg = node('resource-group:a', 30, 'subscription:s', { child_count: 2 });
    const vmDegraded = { ...vm, meta: { ...vm.meta, with_attachments_amount: null } };
    const rgResp = resp(rg, [vmDegraded, lbReal], [], { count: 1, amount: 7.66 });
    const vmResp = rootResp(
      vm,
      [lbStub],
      [{ source: vm.id, target: lbReal.id, type: 'in_lb_pool', props: { pool: 'p' } }],
    );
    for (const order of [
      [rgResp, vmResp],
      [vmResp, rgResp],
    ]) {
      const g = mergeNeighbourhoods(order);
      const lb = g.nodes.get(lbReal.id);
      expect(lb).toMatchObject({ stub: false, shared_by: 2, amount: 12.34 });
      expect(g.nodes.get(vm.id)?.meta.with_attachments_amount).toBe(22.34);
      expect(g.nodes.get(vm.id)?.amount).toBe(10);
      // The RG's own listing and rest are untouched by the relation neighbours.
      expect(g.loaded.get(rg.id)?.listed).toEqual([lbReal.id, vm.id]);
      expect(g.loaded.get(rg.id)?.rest).toEqual({ count: 1, amount: 7.66 });
      const c = childrenOf(g, rg.id);
      expect(sum(c?.listed ?? []) + (c?.rest?.amount ?? 0)).toBeCloseTo(rg.amount, 2);
      expect(g.edges.filter((e) => e.type === 'in_lb_pool')).toHaveLength(1);
    }
  });

  it('rest is unchanged with relation neighbours present (fixture chain + the VM root)', () => {
    const without = mergeNeighbourhoods([TENANT, SUB, RG_OF_VM]);
    const withVM = mergeNeighbourhoods([TENANT, SUB, RG_OF_VM, VM]);
    for (const id of [TENANT.focus.id, SUB.focus.id, RG_OF_VM.focus.id]) {
      expect(childrenOf(withVM, id)?.rest).toEqual(childrenOf(without, id)?.rest);
      expect(childrenOf(withVM, id)?.listed.map((n) => n.id)).toEqual(
        childrenOf(without, id)?.listed.map((n) => n.id),
      );
    }
  });

  it('a synthetic reach > 200: Σ shown + chip + attachments.rest = Σ € of the whole reach', () => {
    const vm = root('resource:vm', 5, 0);
    // 230 reach nodes, one shared with a non-zero €; the wire lists 200 and cuts 30 into rest.
    const reach = Array.from({ length: 230 }, (_, i) =>
      node(`resource:n${String(i).padStart(3, '0')}`, 250 - i + 0.25, 'resource-group:a', {
        stub: true,
        shared_by: i === 3 ? 2 : 1,
      }),
    );
    const listed = reach.slice(0, 200);
    const cut = reach.slice(200);
    const rest = { count: cut.length, amount: sum(cut) };
    const g = mergeNeighbourhoods([
      rootResp(
        vm,
        listed,
        listed.map((n) => ({ source: vm.id, target: n.id, type: 'has_nic', props: {} })),
        rest,
      ),
    ]);
    const c = childrenOf(g, vm.id);
    expect(c?.shown).toHaveLength(TOP_N);
    expect(c?.more).toMatchObject({ from: 11, to: 200, count: 190 });
    const total = sum(c?.shown ?? []) + (c?.more?.amount ?? 0) + (c?.rest?.amount ?? 0);
    expect(Math.abs(total - sum(reach))).toBeLessThan(0.01);
    const items = buildOutline(g, new Set([vm.id]));
    expect(items.map((i) => i.type)).toEqual([
      'node',
      ...Array<string>(TOP_N).fill('attached'),
      'more',
      'rest',
    ]);
    expect(buildOutline(g, new Set([vm.id]), new Set([vm.id]))).toHaveLength(1 + 200 + 1);
    // The budget (layoutGraph().length) counts the reach: top 10 + chip + rest, then all 200.
    expect(layoutGraph(g, new Set([vm.id]))).toHaveLength(1 + 10 + 1 + 1);
    expect(layoutGraph(g, new Set([vm.id]), new Set([vm.id]))).toHaveLength(1 + 200 + 1);
  });

  it('a cluster root expands although its child_count is 0; its managed RG is a sub-item', () => {
    const cluster = CLUSTER.focus as GraphNode;
    expect(cluster.child_count).toBe(0);
    expect(expandable(cluster)).toBe(true);
    const items = buildOutline(mergeNeighbourhoods([CLUSTER]), new Set([cluster.id]));
    expect(items.find((i) => i.node?.kind === 'resource-group')?.relation?.type).toBe('manages_rg');
    // The top 10 grouped in by_type precedence order (attaches_disk before has_node_pool …).
    const order: readonly string[] = RELATION_TYPES;
    const ranks = items
      .filter((i) => i.type === 'attached' && i.node?.kind === 'resource')
      .map((i) => order.indexOf(i.relation?.type ?? ''));
    expect(ranks).toHaveLength(TOP_N);
    expect(ranks).toEqual([...ranks].sort((a, b) => a - b));
    expect(new Set(ranks).size).toBeGreaterThan(1);
    // Top 10, chip, rest, then the managed RG (no €, outside the cap).
    expect(items.slice(-3).map((i) => i.type)).toEqual(['more', 'rest', 'attached']);
    expect(items.at(-1)?.node?.kind).toBe('resource-group');
  });

  it('a cluster’s VMSS disk edges never pull a disk out of its RG’s rest as an extra', () => {
    const rg = node('resource-group:a', 20, 'subscription:s', { child_count: 3 });
    const listed = node('resource:x', 15, rg.id);
    const d = node('resource:d', 5, rg.id, { stub: true });
    const vmss = node('resource:vmss', 0, rg.id, {
      meta: { ...node('a:b', 0, '').meta, type: 'microsoft.compute/virtualmachinescalesets' },
    });
    const aks = root('resource:aks', 0, 5);
    const edge = { ...disk(vmss.id, d.id), source: vmss.id };
    const g = mergeNeighbourhoods([
      resp(rg, [listed], [], { count: 2, amount: 5 }),
      rootResp(aks, [vmss, d], [edge]),
    ]);
    expect(childrenOf(g, rg.id)?.extras).toEqual([]);
    // A VM's disk edge still draws the disk beside the RG (pre-7.21 behaviour).
    const vm = node('resource:vm', 1, rg.id);
    const g2 = mergeNeighbourhoods([resp(rg, [listed, vm, d], [disk(vm.id, d.id)], null)]);
    expect(childrenOf(g2, rg.id)?.extras.map((n) => n.id)).toEqual([d.id]);
  });

  it('texts: figure, shared, relation, as of', () => {
    const vm = root('resource:vm', 123.45, 234.56);
    expect(figureText(vm, 'EUR')).toBe('€123.45 own · €234.56 with attachments');
    expect(figureText(vm, 'JPY')).toBe('JP¥123 own · JP¥235 with attachments');
    expect(isRoot(vm)).toBe(true);
    const lb = node('resource:lb', 12.34, 'x', { shared_by: 4 });
    expect(isShared(lb)).toBe(true);
    expect(sharedText(lb)).toBe('shared by 4, not included in any with-attachments figure');
    expect(isShared(node('resource:n', 1, 'x', { shared_by: 1 }))).toBe(false);
    expect(relationText({ type: 'attaches_disk', edge: disk('a', 'b', -1) })).toBe(
      'attached disk, OS disk · None',
    );
    expect(
      relationText({
        type: 'in_lb_pool',
        edge: { source: 'a', target: 'b', type: 'in_lb_pool', props: { pool: 'p1' } },
      }),
    ).toBe('load balancer pool, p1');
    expect(relationText({ type: '', edge: null })).toBe('related');
    expect(asOfText('2026-12-01T08:30:00Z')).toBe('2026-12-01 08:30 UTC');
    expect(kindText(vm)).toBe('resource');
  });
});

describe('pinned link targets and the resource filter', () => {
  const sum = (ns: readonly GraphNode[]): number => ns.reduce((s, n) => s + n.amount, 0);
  // A member of the largest RG's rest (23 cut), fetched as a link target (placeholder record).
  const rg = RG_LARGEST.focus;
  // A large amount, so summing it anywhere could never hide inside the ±€0.01 tolerance.
  const target = node('resource:/placeholder/in-rest', 50, rg.id, { parent_name: rg.name });

  it('a target in its parent’s rest is a pinned extra after the pill; conservation holds', () => {
    const g = mergeNeighbourhoods([RG_LARGEST, resp(target, [])]);
    const open = new Set([rg.id]);
    // Not pinned: nothing draws it (it has no disk edge).
    expect(childrenOf(g, rg.id)?.extras).toEqual([]);
    const pinned = new Set([target.id]);
    const c = childrenOf(g, rg.id, new Set(), pinned);
    expect(c?.extras.map((n) => n.id)).toEqual([target.id]);
    // Its € stays inside rest.amount: Σ shown + chip + rest is unchanged by the pin.
    const total = sum(c?.shown ?? []) + (c?.more?.amount ?? 0) + (c?.rest?.amount ?? 0);
    expect(Math.abs(total - rg.amount)).toBeLessThan(0.01);
    const items = buildOutline(g, open, new Set(), pinned);
    expect(items.map((i) => i.type).slice(-3)).toEqual(['more', 'rest', 'node']);
    expect(items.at(-1)).toMatchObject({ stub: true, pinned: { count: 23 } });
    expect(pinText(items.at(-1)?.pinned)).toBe('shown via link · included in +23 more');
  });

  it('keepResource mirrors the Go resource filter; containers always pass', () => {
    const r = (amount: number, status: string, type: string): GraphNode =>
      node('resource:r', amount, 'resource-group:g', {
        meta: { ...target.meta, status, type },
      });
    expect(keepResource(r(1, 'archived', 'cost-only'))).toBe(true);
    expect(keepResource(r(-1, 'archived', 'synthetic'))).toBe(true);
    expect(keepResource(r(0, 'live', 'microsoft.compute/disks'))).toBe(true);
    expect(keepResource(r(0, 'live', 'cost-only'))).toBe(false);
    expect(keepResource(r(0, 'live', 'synthetic'))).toBe(false);
    expect(keepResource(r(0, 'archived', 'microsoft.compute/disks'))).toBe(false);
    expect(keepResource(node('resource-group:g', 0, 'subscription:s'))).toBe(true);
  });
});

describe('counts carry thousands separators', () => {
  it('chip, pin and plural texts', () => {
    expect(moreText({ from: 11, to: 1200, count: 1190, amount: 1 }, 'EUR')).toBe(
      '11–1,200 · 1,190 more loaded · €1.00 · show',
    );
    expect(pinText({ count: 3667, amount: 0 })).toBe('shown via link · included in +3,667 more');
    expect(plural(1, 'child', 'children')).toBe('1 child');
    expect(plural(1234, 'child', 'children')).toBe('1,234 children');
    const many = { ...node('resource:x', 1, 'resource-group:g'), shared_by: 1234 };
    expect(sharedText(many)).toBe('shared by 1,234, not included in any with-attachments figure');
  });
});

describe('graph text: status line, table rows, share of parent', () => {
  // tenant (€100) → sub (€80: 12 RGs listed + a rest of 5) and sub2 (€20); RG g0 holds a VM and
  // its disk.
  const t = node('tenant:t', 100, '', { child_count: 2 });
  const s = node('subscription:s', 80, 'tenant:t', { child_count: 17 });
  const s2 = node('subscription:s2', 20, 'tenant:t', { child_count: 0 });
  const rgs = Array.from({ length: 12 }, (_, i) =>
    node(`resource-group:g${i}`, 6 - i * 0.1, 'subscription:s', { child_count: 1 }),
  );
  const vm = node('resource:vm', 3, 'resource-group:g0', { child_count: 1 });
  const d = node('resource:d', 1, 'resource-group:g0', { child_count: 1 });
  const g = mergeNeighbourhoods([
    resp(t, [s, s2]),
    // Σ listed = 65.4, so the rest is 14.6 (Σ = the subscription's €80).
    resp(s, rgs, [], { count: 5, amount: 14.6 }),
    resp(rgs[0] ?? t, [vm, d], [disk('resource:vm', 'resource:d')]),
  ]);

  it('nothing expanded below the tenant, the tenant selected: "<month> · Tenant selected"', () => {
    const items = buildOutline(g, new Set(['tenant:t']));
    expect(graphStatusLine(g, '2026-11', [], items, items[0])).toBe('2026-11 · t selected');
  });

  it('the last expansion: top shown of loaded, the rest count; the selection with its disks', () => {
    const open = new Set(['tenant:t', 'subscription:s', 'resource-group:g0']);
    const items = buildOutline(g, open);
    const vmItem = items.find((i) => i.node?.id === 'resource:vm');
    expect(
      graphStatusLine(g, '2026-11', ['subscription:s', 'resource-group:g0'], items, vmItem),
    ).toBe('2026-11 · g0 expanded: top 2 of 2 loaded shown · vm selected, 1 attached disk');
    // Insertion order decides: the subscription expanded last.
    expect(
      graphStatusLine(g, '2026-11', ['resource-group:g0', 'subscription:s'], items, undefined),
    ).toBe('2026-11 · s expanded: top 10 of 12 loaded shown, 5 more in rest');
    // A collapsed id is not "expanded" even if it is still in the set.
    const shut = buildOutline(g, new Set(['tenant:t']));
    expect(graphStatusLine(g, '2026-11', ['subscription:s'], shut, shut[0])).toBe(
      '2026-11 · t selected',
    );
    const more = items.find((i) => i.type === 'more');
    expect(graphStatusLine(g, '2026-11', [], items, more)).toBe('2026-11 · 2 more loaded selected');
  });

  it('share of parent: from the containment parent; none for the root or a €0 parent', () => {
    expect(shareOfParent(g, s)?.pct).toBeCloseTo(80);
    expect(shareOfParent(g, s)?.parent.id).toBe('tenant:t');
    expect(shareOfParent(g, t)).toBeNull();
    const zero = mergeNeighbourhoods([
      resp(node('tenant:z', 0, ''), [node('subscription:y', 1, 'tenant:z')]),
    ]);
    const y = zero.nodes.get('subscription:y');
    expect(y && shareOfParent(zero, y)).toBeNull();
  });

  it('table rows: drawn items only, in outline order, kind in words, % of parent', () => {
    const items = buildOutline(g, new Set(['tenant:t', 'subscription:s']));
    const drawn = new Set(items.map((i) => i.key));
    const rows = graphTableRows(g, items, drawn);
    expect(rows.map((r) => [r.name, r.kind])).toEqual([
      ['t', 'tenant'],
      ['s', 'subscription'],
      ...rgs.slice(0, 10).map((r) => [r.name, 'resource group']),
      ['2 more loaded', 'more'],
      ['+5 more (rest)', 'rest'],
      ['s2', 'subscription'],
    ]);
    expect(rows[0]?.pct).toBeNull();
    expect(rows[1]?.pct).toBeCloseTo(80);
    // Conservation: Σ of the subscription's shown, more and rest rows = its EUR.
    const under = rows.slice(2, 14).reduce((sum, r) => sum + r.amount, 0);
    expect(under).toBeCloseTo(s.amount);
    // Not drawn: left out.
    expect(graphTableRows(g, items, new Set([items[0]?.key ?? '']))).toHaveLength(1);
  });
});
