import { describe, expect, it } from 'vitest';
import {
  KINDS,
  actionLabel,
  ageFromItems,
  endpointFor,
  itemsSubtotal,
  evidenceView,
  exportHref,
  findingKey,
  findingsByTarget,
  hideZeroRollup,
  isLowUse,
  isZero,
  keptItems,
  keptMoney,
  keptSummary,
  kindLabel,
  kubectlLine,
  optSegments,
  parseOptSegments,
  resultAge,
  resultStatus,
  retierView,
  rollupToNode,
  trustFacts,
  zeroCount,
} from '@/lib/optimization';
import AKS from '@/test/fixtures/aks.json';
import EVIDENCE from '@/test/fixtures/evidence.json';
import FINDINGS from '@/test/fixtures/findings.json';
import RETIER from '@/test/fixtures/retier.json';
import UNIFIED from '@/test/fixtures/unified.json';
import type {
  Recommendation,
  RecommendationsEnvelope,
  SubscriptionRollup,
  TreeNode,
} from '@/types/api';

/** A per-kind envelope: an EUR estate with empty buckets unless given. */
const env = (over: Partial<RecommendationsEnvelope>): RecommendationsEnvelope => ({
  billing_currency: 'EUR',
  unevaluated: false,
  items: [],
  foreign_items: [],
  context_items: [],
  ...over,
});

const item = (over: Partial<Recommendation>): Recommendation => ({
  kind: 'orphan',
  target_resource_id: '/x',
  savings_amount: 1,
  currency: 'EUR',
  source: 'graph',
  as_of_run: 'r',
  lookback: '',
  age_seconds: 0,
  stale: false,
  ...over,
});

describe('KINDS and endpointFor', () => {
  it('lists the options; disk-retier replaces the two old disk kinds', () => {
    expect(KINDS).toEqual([
      'all',
      'reservation-waste',
      'reservation-resource',
      'orphan',
      'disk-retier',
    ]);
  });

  it('maps every kind to its endpoint; stale adds include_stale=true', () => {
    expect(endpointFor('all', false)).toEqual({ path: '/api/recommendations/unified' });
    expect(endpointFor('all', true)).toEqual({
      path: '/api/recommendations/unified',
      params: { include_stale: 'true' },
    });
    expect(endpointFor('reservation-waste', false)).toEqual({
      path: '/api/recommendations/reservation-waste',
    });
    expect(endpointFor('reservation-resource', false)).toEqual({
      path: '/api/recommendations/reservation-resource',
    });
    expect(endpointFor('disk-retier', false)).toEqual({
      path: '/api/recommendations/disk-retier',
    });
    expect(endpointFor('orphan', false)).toEqual({
      path: '/api/recommendations',
      params: { kind: 'orphan' },
    });
    expect(endpointFor('orphan', true)).toEqual({
      path: '/api/recommendations',
      params: { kind: 'orphan', include_stale: 'true' },
    });
  });
});

describe('exportHref', () => {
  it('adds include_stale=true only when stale is on', () => {
    expect(exportHref(false)).toBe('/api/recommendations/export.csv');
    expect(exportHref(true)).toBe('/api/recommendations/export.csv?include_stale=true');
  });
});

describe('parseOptSegments / optSegments', () => {
  it('round-trips kind, stale and the €0 toggle', () => {
    for (const v of [
      { kind: 'orphan', stale: true, showZero: false },
      { kind: 'all', stale: false, showZero: true },
      { kind: 'disk-retier', stale: true, showZero: true },
    ] as const) {
      expect(parseOptSegments(optSegments(v))).toEqual(v);
    }
    expect(optSegments({ kind: 'orphan', stale: true, showZero: false })).toEqual([
      'orphan',
      'stale',
      'nonzero',
    ]);
    expect(optSegments({ kind: 'all', stale: false, showZero: true })).toEqual([
      'all',
      'current',
      'all',
    ]);
  });

  it('old 1- and 2-segment links parse with €0 findings hidden', () => {
    expect(parseOptSegments(['orphan'])).toEqual({ kind: 'orphan', stale: false, showZero: false });
    expect(parseOptSegments(['orphan', 'stale'])).toEqual({
      kind: 'orphan',
      stale: true,
      showZero: false,
    });
  });

  it('falls back to all/current/nonzero on missing or unknown segments (incl. the retired disk kinds)', () => {
    expect(parseOptSegments([])).toEqual({ kind: 'all', stale: false, showZero: false });
    expect(parseOptSegments(['disk-rightsize', 'stale'])).toEqual({
      kind: 'all',
      stale: true,
      showZero: false,
    });
    expect(parseOptSegments(['disk-v1-to-v2', 'current', 'all'])).toEqual({
      kind: 'all',
      stale: false,
      showZero: true,
    });
    expect(parseOptSegments(['nope', 'junk', 'junk'])).toEqual({
      kind: 'all',
      stale: false,
      showZero: false,
    });
  });
});

describe('isZero / zeroCount', () => {
  it('is exactly 0 in any currency; 0.003 and negatives are not', () => {
    expect(isZero(item({ savings_amount: 0 }))).toBe(true);
    expect(isZero(item({ savings_amount: 0, currency: 'USD' }))).toBe(true);
    expect(isZero(item({ savings_amount: 0.003 }))).toBe(false);
    expect(isZero(item({ savings_amount: -1 }))).toBe(false);
    expect(isZero(item({ savings_amount: Number.NaN }))).toBe(false);
  });

  it('counts zeros in every listed bucket: counted, foreign and context', () => {
    const z = item({ savings_amount: 0 });
    const usdZ = item({ savings_amount: 0, currency: 'USD' });
    const spZ = item({ kind: 'savings-plan-context', savings_amount: 0 });
    const unified = {
      ...UNIFIED,
      items: [z, item({})],
      foreign_items: [usdZ],
      context_items: [spZ],
    };
    expect(zeroCount({ kind: 'all', body: unified })).toBe(3);
    expect(zeroCount({ kind: 'orphan', body: env({ items: [z, z], foreign_items: [usdZ] }) })).toBe(
      3,
    );
    expect(zeroCount({ kind: 'orphan', body: env({}) })).toBe(0);
  });
});

describe('hideZeroRollup', () => {
  const sub = (id: string, rgs: [string, string[]][]): SubscriptionRollup => ({
    subscription: id,
    subscription_name: id,
    amount: 9,
    resource_groups: rgs.map(([name, ids]) => ({
      name,
      amount: 9,
      resources: ids.map((resource_id) => ({ resource_id, amount: 9 })),
    })),
  });
  const byTarget = findingsByTarget([
    item({ target_resource_id: '/zero', savings_amount: 0 }),
    item({ target_resource_id: '/tiny', savings_amount: 0.003 }),
    item({ target_resource_id: '/mixed', savings_amount: 0 }),
    item({ target_resource_id: '/mixed', kind: 'disk-retier', savings_amount: 4 }),
    item({ target_resource_id: '/pip-dev-02', savings_amount: 0 }),
  ]);

  it('drops all-zero leaves and the groups and subscriptions they empty; keeps totals', () => {
    const out = hideZeroRollup(
      [
        sub('contoso-prod', [
          ['rg-a', ['/zero', '/tiny', '/mixed', '/unjoined']],
          ['rg-b', ['/zero']],
        ]),
        sub('contoso-dev', [['rg-dev-net', ['/pip-dev-02']]]),
      ],
      byTarget,
    );
    expect(out).toEqual([sub('contoso-prod', [['rg-a', ['/tiny', '/mixed', '/unjoined']]])]);
  });

  it('is a no-op without zero findings, and on empty input', () => {
    const rollup = [sub('contoso-prod', [['rg-a', ['/tiny']]])];
    expect(hideZeroRollup(rollup, byTarget)).toEqual(rollup);
    expect(hideZeroRollup([], byTarget)).toEqual([]);
  });
});

describe('ageFromItems', () => {
  it('returns the first non-zero age across the lists, else 0', () => {
    expect(ageFromItems([item({ age_seconds: 0 }), item({ age_seconds: 60 })])).toBe(60);
    expect(ageFromItems([item({})], [item({ age_seconds: 90000 })])).toBe(90000);
    expect(ageFromItems([], [])).toBe(0);
    expect(ageFromItems([item({ age_seconds: -5 })])).toBe(0);
  });
});

describe('itemsSubtotal', () => {
  it('sums the envelope items, never the foreign or context buckets', () => {
    expect(itemsSubtotal(FINDINGS.items)).toBeCloseTo(150.5, 10);
    expect(itemsSubtotal([])).toBe(0);
    expect(itemsSubtotal([item({ savings_amount: -2 }), item({ savings_amount: 3 })])).toBe(1);
  });

  it('a USD-billed estate: USD items are the counted ones (no currency test here)', () => {
    const usd = [
      item({ currency: 'USD', savings_amount: 5 }),
      item({ currency: 'USD', savings_amount: 2.5 }),
    ];
    expect(itemsSubtotal(usd)).toBe(7.5);
  });
});

describe('findingKey', () => {
  it('is kind|target|currency and unique across the fixtures', () => {
    expect(findingKey(item({ kind: 'orphan', target_resource_id: '/a', currency: 'EUR' }))).toBe(
      'orphan|/a|EUR',
    );
    const all = [
      ...UNIFIED.items,
      ...UNIFIED.context_items,
      ...FINDINGS.items,
      ...FINDINGS.foreign_items,
    ].map(findingKey);
    expect(new Set(all).size).toBe(all.length);
  });
});

describe('findingsByTarget', () => {
  it('groups by target in input order and keeps every finding of a shared target', () => {
    const a1 = item({ kind: 'orphan', target_resource_id: '/a' });
    const b = item({ kind: 'orphan', target_resource_id: '/b' });
    const a2 = item({ kind: 'disk-retier', target_resource_id: '/a' });
    const m = findingsByTarget([a1, b, a2]);
    expect([...m.keys()]).toEqual(['/a', '/b']);
    expect(m.get('/a')).toEqual([a1, a2]);
    expect(findingsByTarget([]).size).toBe(0);
  });
});

describe('retierView', () => {
  const [hdd, v2, bare] = RETIER.items;
  const retier = (detail: unknown): Recommendation => item({ kind: 'disk-retier', detail });

  it('Standard HDD: type + tier, guidance with the latency caveat, every candidate', () => {
    expect(hdd && retierView(hdd)).toEqual({
      target: 'Standard HDD S20',
      guidance: expect.stringContaining(
        'Standard HDD: reads up to 20 ms; not suited to transactional databases — verify the workload',
      ),
      candidates: [
        { type: 'premium-ssd-v1', label: 'Premium SSD v1 P20', outcome: 'US$73.22 / mo' },
        {
          type: 'premium-ssd-v2',
          label: 'Premium SSD v2 · 3,000 IOPS / 125 MB/s',
          outcome: 'US$41.50 / mo',
        },
        { type: 'standard-ssd', label: 'Standard SSD E20', outcome: 'US$38.40 / mo' },
        { type: 'standard-hdd', label: 'Standard HDD S20', outcome: 'US$24.18 / mo' },
      ],
    });
  });

  it('Premium SSD v2: IOPS / MB/s from the v2 candidate; skipped candidates say why', () => {
    const view = v2 && retierView(v2);
    expect(view?.target).toBe('Premium SSD v2 · 3,000 IOPS / 125 MB/s');
    expect(view?.guidance).toContain('Premium SSD v2 has none');
    expect(view?.candidates.map((c) => c.outcome)).toEqual([
      'US$135.17 / mo',
      'US$102.30 / mo',
      'skipped: no I/O data',
      'skipped: no I/O data',
    ]);
  });

  it('guidance passes through verbatim (markup stays text; the component renders it as a child)', () => {
    const g = 'advisory only: <img src=x onerror=alert(1)>';
    expect(
      retierView(retier({ target_type: 'standard-hdd', target_tier: 'S4', guidance: g }))?.guidance,
    ).toBe(g);
  });

  it('v2 without a priced v2 candidate falls back to the type name', () => {
    expect(retierView(retier({ target_type: 'premium-ssd-v2', candidates: [] }))?.target).toBe(
      'Premium SSD v2',
    );
  });

  it('missing or malformed detail, or another kind → null; bad candidates are dropped', () => {
    expect(bare && retierView(bare)).toBeNull();
    expect(retierView(retier(null))).toBeNull();
    expect(retierView(retier('{"target_type":"standard-hdd"}'))).toBeNull();
    expect(retierView(retier([]))).toBeNull();
    expect(retierView(retier({ target_type: 'toString' }))).toBeNull();
    expect(retierView(retier({ target_type: 'ultra-disk', target_tier: 'U1' }))).toBeNull();
    expect(retierView(item({ kind: 'orphan', detail: hdd?.detail }))).toBeNull();
    expect(
      retierView(
        retier({
          target_type: 'standard-ssd',
          target_tier: 'E10',
          guidance: 7,
          candidates: [
            null,
            'x',
            { type: 'nope', monthly_usd: 1 },
            { type: 'standard-hdd', tier: 'S10' }, // neither priced nor skipped
            { type: 'standard-ssd', tier: 'E10', monthly_usd: 9.6 },
          ],
        }),
      ),
    ).toEqual({
      target: 'Standard SSD E10',
      guidance: '',
      candidates: [{ type: 'standard-ssd', label: 'Standard SSD E10', outcome: 'US$9.60 / mo' }],
    });
  });
});

describe('isLowUse', () => {
  const waste = (detail: unknown): Recommendation => item({ kind: 'reservation-waste', detail });
  it('true only for a reservation-waste finding whose detail.low_use is true', () => {
    expect(isLowUse(waste({ low_use: true }))).toBe(true);
    expect(isLowUse(waste({ low_use: false }))).toBe(false);
    // Filed before the key existed: no key reads as false.
    expect(isLowUse(waste({ sku: 'x' }))).toBe(false);
    expect(isLowUse(waste({ low_use: 'true' }))).toBe(false);
    expect(isLowUse(waste(undefined))).toBe(false);
    expect(isLowUse(waste([true]))).toBe(false);
    expect(isLowUse(item({ kind: 'orphan', detail: { low_use: true } }))).toBe(false);
  });
});

describe('actionLabel / kindLabel', () => {
  it('maps every API action; "" or absent shows no action; an unknown one shows raw', () => {
    expect(
      [
        'delete',
        'retier',
        'review-reservation',
        'buy-reservation',
        'buy-savings-plan',
        'review-aks',
      ].map(actionLabel),
    ).toEqual([
      'Delete',
      'Move to a cheaper disk type or tier',
      'Review reservation: exchange or rescope',
      'Buy a reservation',
      'Buy a savings plan',
      'Check in Kubernetes (AKS-managed)',
    ]);
    expect(actionLabel('')).toBe('');
    expect(actionLabel(undefined)).toBe('');
    expect(actionLabel('schedule')).toBe('schedule');
    expect(actionLabel('toString')).toBe('toString');
  });

  it('plain kind labels; unknown kinds show their raw id', () => {
    expect(kindLabel('under-reserved-resource')).toBe('Under-reserved resource');
    expect(kindLabel('disk-v1-to-v2')).toBe('Disk v1 to v2 (retired)');
    expect(kindLabel('vm-rightsize')).toBe('vm-rightsize');
    expect(kindLabel('constructor')).toBe('constructor');
  });
});

describe('evidenceView (fixtures in the detail shapes sync writes)', () => {
  const live: Recommendation[] = [
    ...EVIDENCE.items,
    ...EVIDENCE.foreign_items,
    ...EVIDENCE.context_items,
  ];
  const byTarget = (suffix: string): Recommendation => {
    const it = live.find((i) => i.target_resource_id.endsWith(suffix));
    if (!it) throw new Error(`no fixture ${suffix}`);
    return it;
  };

  it('orphan disk: unattached days, disk state, guidance', () => {
    expect(evidenceView(byTarget('/disks/disk-import-0'))).toEqual({
      facts: ['Unattached: 143 days', 'Disk state: Unattached'],
      guidance:
        'advisory only: snapshot the disk, verify no dependency, then delete (irreversible)',
    });
  });

  it('orphan public IP: SKU, guidance', () => {
    expect(evidenceView(byTarget('/pip-db'))).toEqual({
      facts: ['SKU: Basic'],
      guidance:
        'advisory only: confirm the address is not reserved for failover, then dissociate/delete',
    });
  });

  it('orphan load balancer: guidance only', () => {
    expect(evidenceView(byTarget('/lb-old'))).toEqual({
      facts: [],
      guidance:
        'advisory only: confirm no backend pool or rule is pending, then delete the load balancer',
    });
  });

  it('orphan snapshot: age, tier, guidance', () => {
    expect(evidenceView(byTarget('/snap-old'))).toEqual({
      facts: ['Age: 212 days', 'Tier: Premium'],
      guidance: expect.stringMatching(/^advisory only: snapshot retention may be intentional/),
    });
  });

  it('reservation-waste: SKU, utilisation, purchase €, waste €', () => {
    const rw = byTarget('/reservationWaste/00000000-0000-0000-0000-000000000001');
    // 99.966% is floored, never shown as 100.0% beside a non-zero waste.
    expect(evidenceView(rw)).toEqual({
      facts: ['SKU: Standard_D2as_v5', 'Utilisation: 99.9%', 'Purchase: €58.40', 'Waste: €0.02'],
      guidance: '',
    });
    const full = Object.assign({}, rw.detail, { util_pct: 100 });
    expect(evidenceView({ ...rw, detail: full })?.facts[1]).toBe('Utilisation: 100.0%');
    // Amounts follow the finding's currency tag (the billing currency), never assumed EUR.
    expect(evidenceView({ ...rw, currency: 'USD' })?.facts.slice(2)).toEqual([
      'Purchase: US$58.40',
      'Waste: US$0.02',
    ]);
  });

  it('savings-plan-context: term, lookback, coverage, utilisation, savings', () => {
    expect(evidenceView(byTarget('compute-savings-plan/P3Y'))).toEqual({
      facts: [
        'Term: P3Y',
        'Lookback: Last60Days',
        'Coverage: 18.3%',
        'Utilisation: 100.0%',
        'Savings: 8.8%',
      ],
      guidance: '',
    });
  });

  it('under-reserved from benefit recommendations: same facts as savings-plan-context', () => {
    expect(evidenceView(byTarget('/Shared_compute-savings-plan_P3Y_Last60Days'))?.facts).toEqual([
      'Term: P3Y',
      'Lookback: Last60Days',
      'Coverage: 76.8%',
      'Utilisation: 98.6%',
      'Savings: 36.7%',
    ]);
  });

  it('under-reserved-resource disk: tier, storage type, region, term', () => {
    expect(evidenceView(byTarget('/disk-micro'))?.facts).toEqual([
      'Tier: P30',
      'Storage: LRS',
      'Region: westeurope',
      'Term: 1 Year',
    ]);
  });

  it('under-reserved-resource VM and VMSS: SKU, region, term, on-demand €, share saved', () => {
    expect(evidenceView(byTarget('/vm-hub'))?.facts).toEqual([
      'SKU: Standard_B2s_v2',
      'Region: northeurope',
      'Term: 1 Year',
      'On-demand spend: €31.62',
      'Saves 38.7% of on-demand cost',
    ]);
    expect(evidenceView(byTarget('/vmss-apps'))?.facts).toEqual([
      'SKU: Standard_B4ls_v2',
      'Region: northeurope',
      'Term: 1 Year',
      'On-demand spend: €118.74',
      'Saves 40.1% of on-demand cost',
    ]);
  });

  it('under-reserved-resource PostgreSQL: on-demand is the compute-only figure, not ondemand_cost_amount 0', () => {
    expect(evidenceView(byTarget('/pg-apps'))?.facts).toEqual([
      'SKU: Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute',
      'Region: northeurope',
      'Term: 1 Year',
      'On-demand spend: €241.35',
      'Saves 47.2% of on-demand cost',
    ]);
  });

  it('adds the Azure cross-check only when corroboration.available is true', () => {
    const vm = byTarget('/vm-hub');
    // The shape `model.FoldReservationCorroboration` writes.
    const detail = Object.assign({}, vm.detail, {
      corroboration: {
        available: true,
        net_savings: 41.2,
        recommended_quantity_normalized: 12.5,
        source: 'reservation-api',
        family: 'Bsv2 Series',
      },
    });
    expect(evidenceView({ ...vm, detail })?.facts.at(-1)).toBe(
      'Azure cross-check: Azure also recommends a reservation for Bsv2 Series',
    );
    expect(evidenceView(vm)?.facts.some((f) => f.startsWith('Azure cross-check'))).toBe(false);
  });

  it('no evidence for disk-retier (retierView), a retired kind, Advisor rows or unknown orphan types', () => {
    expect(evidenceView(item({ kind: 'disk-retier', detail: { guidance: 'x' } }))).toBeNull();
    expect(evidenceView(byTarget('/disk-search-1'))).toBeNull();
    expect(
      evidenceView(
        item({
          kind: 'under-reserved',
          target_resource_id:
            '/subscriptions/sub-a/providers/Microsoft.Advisor/recommendations/Cost_ri-vm',
          detail: { problem: 'p', solution: 's', savings_amount: 1 },
        }),
      ),
    ).toBeNull();
    expect(
      evidenceView(
        item({
          target_resource_id:
            '/subscriptions/s/resourcegroups/r/providers/microsoft.network/networkinterfaces/n',
          detail: { guidance: 'g' },
        }),
      ),
    ).toBeNull();
  });

  it('a malformed or missing detail returns null and never throws', () => {
    expect(evidenceView(byTarget('/disk-malformed'))).toBeNull();
    const disk = byTarget('/disk-import-0');
    for (const detail of [undefined, null, 'x', [], 42, {}]) {
      expect(evidenceView({ ...disk, detail })).toBeNull();
    }
    expect(evidenceView({ ...disk, target_resource_id: '' })).toBeNull();
    // A null or missing target (off-contract) must not throw in the ARM-type parse.
    const benefit = byTarget('/Shared_compute-savings-plan_P3Y_Last60Days');
    for (const target of [null, undefined]) {
      expect(evidenceView(Object.assign({}, disk, { target_resource_id: target }))).toBeNull();
      expect(evidenceView(Object.assign({}, benefit, { target_resource_id: target }))).toBeNull();
    }
    expect(
      evidenceView({ ...byTarget('/vm-hub'), detail: { type: 'x', fraction: 'NaN' } }),
    ).toBeNull();
  });

  it('under-reserved-resource: appends the bill to the share saved, €0 included', () => {
    const vm = byTarget('/vm-hub');
    const withBill = (bill: unknown): Recommendation => ({
      ...vm,
      detail: Object.assign({}, vm.detail, { bill_amount: bill }),
    });
    expect(evidenceView(withBill(30.1))?.facts.at(-1)).toBe(
      'Saves 38.7% of on-demand cost (bill €30.10)',
    );
    expect(evidenceView(withBill(0))?.facts.at(-1)).toBe(
      'Saves 38.7% of on-demand cost (bill €0.00)',
    );
    expect(evidenceView(withBill('30'))?.facts.at(-1)).toBe('Saves 38.7% of on-demand cost');
  });

  it('on-demand spend and bill follow the finding’s own currency (PLN estate)', () => {
    const vm = byTarget('/vm-hub');
    const pln = {
      ...vm,
      currency: 'PLN',
      detail: Object.assign({}, vm.detail, { bill_amount: 120 }),
    };
    expect(evidenceView(pln)?.facts.slice(-2)).toEqual([
      'On-demand spend: PLN 31.62',
      'Saves 38.7% of on-demand cost (bill PLN 120.00)',
    ]);
  });
});

describe('trustFacts (bill and coverage, exceptions only)', () => {
  const facts = (over: Partial<Recommendation>): string[] =>
    trustFacts(item({ lookback: '2026-11', ...over }));
  const enriched = { bill_amount: 62.5, reservation_lines: 0, savings_plan_lines: 0 };

  it('orphan: the bill and its month, only when the bill is above €0', () => {
    expect(facts({ kind: 'orphan', savings_amount: 62.5, detail: enriched })).toEqual([
      'Bill €62.50 (2026-11)',
    ]);
    expect(
      facts({ kind: 'orphan', savings_amount: 0, detail: { ...enriched, bill_amount: 0 } }),
    ).toEqual([]);
  });

  it("disk-retier: the saving's share of this resource's bill", () => {
    expect(facts({ kind: 'disk-retier', savings_amount: 21.4, detail: enriched })).toEqual([
      "Saves 34.2% of this resource's €62.50 bill (2026-11)",
    ]);
    // No share of a €0 or negative bill.
    for (const bill_amount of [0, -3]) {
      expect(facts({ kind: 'disk-retier', detail: { ...enriched, bill_amount } })).toEqual([]);
    }
  });

  it('an empty lookback drops the parenthetical', () => {
    expect(facts({ kind: 'orphan', lookback: '', savings_amount: 5, detail: enriched })).toEqual([
      'Bill €62.50',
    ]);
  });

  it('the bill is in the finding’s own currency (JPY: whole yen)', () => {
    expect(
      facts({ kind: 'orphan', currency: 'JPY', detail: { ...enriched, bill_amount: 6250 } }),
    ).toEqual(['Bill JP¥6,250 (2026-11)']);
  });

  it('coverage lines only for a count above 0', () => {
    const covered = { ...enriched, reservation_lines: 2, savings_plan_lines: 1 };
    expect(facts({ kind: 'disk-retier', savings_amount: 21.4, detail: covered })).toEqual([
      "Saves 34.2% of this resource's €62.50 bill (2026-11)",
      'Partly covered by a reservation',
      'Partly covered by a savings plan',
    ]);
    // The estimator's bill sits on its "Saves N%" fact, so only coverage comes from here.
    expect(facts({ kind: 'under-reserved-resource', detail: covered })).toEqual([
      'Partly covered by a reservation',
      'Partly covered by a savings plan',
    ]);
    expect(facts({ kind: 'under-reserved-resource', detail: enriched })).toEqual([]);
  });

  it('absent or malformed fields (findings from older runs) print nothing', () => {
    for (const kind of ['orphan', 'disk-retier', 'under-reserved-resource']) {
      expect(facts({ kind })).toEqual([]);
      expect(facts({ kind, detail: { guidance: 'g' } })).toEqual([]);
      expect(
        facts({
          kind,
          detail: { bill_amount: '62.5', reservation_lines: '2', savings_plan_lines: null },
        }),
      ).toEqual([]);
    }
    expect(facts({ kind: 'orphan', detail: { ...enriched, bill_amount: Number.NaN } })).toEqual([]);
  });
});

describe('AKS facts and kubectl line', () => {
  const [disk, pip] = AKS.items;
  if (!disk || !pip) throw new Error('fixture');
  const pvc = { pvc_namespace: 'team-a', pvc_name: 'data-db-0' };

  it('AKS disk orphan: cluster, namespace and claim lead the trust facts; kubectl line', () => {
    expect(trustFacts(disk)).toEqual([
      'AKS cluster: aks-example',
      'Namespace: team-a',
      'Claim: data-db-0',
      'Bill €4.61 (2026-12)',
    ]);
    expect(kubectlLine(disk)).toBe('kubectl get pvc -n team-a data-db-0');
  });

  it('AKS public IP: cluster only, no kubectl line', () => {
    expect(trustFacts(pip)).toEqual(['AKS cluster: aks-example', 'Bill €3.10 (2026-12)']);
    expect(kubectlLine(pip)).toBeNull();
  });

  it('a non-AKS orphan is unchanged', () => {
    const plain = item({ lookback: '2026-12', detail: { bill_amount: 5, guidance: 'g' } });
    expect(trustFacts(plain)).toEqual(['Bill €5.00 (2026-12)']);
    expect(kubectlLine(plain)).toBeNull();
  });

  it('the cluster shows even with no detail', () => {
    expect(trustFacts(item({ aks_cluster: 'aks-example' }))).toEqual(['AKS cluster: aks-example']);
  });

  it('a missing or invalid PVC field drops both PVC facts and the kubectl line', () => {
    const bad: Record<string, unknown>[] = [
      { pvc_namespace: 'team-a' },
      { pvc_name: 'data-db-0' },
      { ...pvc, pvc_name: 'x; rm -rf ~' },
      { ...pvc, pvc_name: 'Data-DB-0' },
      { ...pvc, pvc_name: 'data-db-0\n' },
      { ...pvc, pvc_name: '-data' },
      { ...pvc, pvc_name: 'a'.repeat(254) },
      { ...pvc, pvc_namespace: 'a.b' },
      { ...pvc, pvc_namespace: 'a'.repeat(64) },
      { ...pvc, pvc_namespace: '' },
      { ...pvc, pvc_namespace: 42 },
    ];
    for (const over of bad) {
      const it = item({ aks_cluster: 'c', detail: { ...over } });
      expect(trustFacts(it)).toEqual(['AKS cluster: c']);
      expect(kubectlLine(it)).toBeNull();
    }
  });

  it('accepts the DNS-1123 limits: a 63-char namespace, a dotted 253-char claim', () => {
    const name = `${'a'.repeat(63)}.${'b'.repeat(63)}.${'c'.repeat(63)}.${'d'.repeat(61)}`;
    expect(name).toHaveLength(253);
    const it = item({
      aks_cluster: 'c',
      detail: { pvc_namespace: 'n'.repeat(63), pvc_name: name },
    });
    expect(kubectlLine(it)).toBe(`kubectl get pvc -n ${'n'.repeat(63)} ${name}`);
  });

  it('a non-AKS disk with valid PVC keys shows neither the PVC facts nor the kubectl line', () => {
    for (const aks_cluster of [undefined, '']) {
      const it = item({ aks_cluster, lookback: '2026-12', detail: { ...pvc, bill_amount: 5 } });
      expect(trustFacts(it)).toEqual(['Bill €5.00 (2026-12)']);
      expect(kubectlLine(it)).toBeNull();
    }
  });
});

describe('rollupToNode', () => {
  it('names subscriptions, falls back to the id, blank RG → "(no resource group)"', () => {
    const [prod, noName] = UNIFIED.rollup.map(rollupToNode);
    expect(prod?.name).toBe('Production');
    expect(prod?.level).toBe('subscription');
    expect(prod?.id).toBe('00000000-0000-0000-0000-000000000001');
    expect(prod?.children?.map((c) => [c.name, c.level])).toEqual([
      ['rg-web', 'resource-group'],
      ['rg-data', 'resource-group'],
    ]);
    expect(noName?.name).toBe('00000000-0000-0000-0000-000000000002');
    expect(noName?.children?.[0]?.name).toBe('(no resource group)');
    const res = noName?.children?.[0]?.children?.[0];
    expect(res?.level).toBe('resource');
    expect(res?.name).toBe(res?.id); // named and keyed by resource_id
  });

  it('conserves: Σ children = parent, Σ subscriptions = total_amount', () => {
    const walk = (n: TreeNode): void => {
      const kids = n.children ?? [];
      if (kids.length === 0) return;
      expect(Math.abs(kids.reduce((s, k) => s + k.amount, 0) - n.amount)).toBeLessThanOrEqual(0.01);
      kids.forEach(walk);
    };
    const subs = UNIFIED.rollup.map(rollupToNode);
    subs.forEach(walk);
    expect(subs.reduce((s, n) => s + n.amount, 0)).toBeCloseTo(UNIFIED.total_amount, 2);
    expect(itemsSubtotal(UNIFIED.items)).toBeCloseTo(UNIFIED.total_amount, 2);
  });
});

describe('resultStatus / resultAge', () => {
  it('unified: blank when evaluated, the unevaluated message otherwise', () => {
    expect(resultStatus({ kind: 'all', body: UNIFIED }, false)).toBe('');
    expect(resultStatus({ kind: 'all', body: { ...UNIFIED, unevaluated: true } }, false)).toBe(
      'Not evaluated this run — no recommendation output in scope.',
    );
    expect(resultAge({ kind: 'all', body: UNIFIED })).toBe('as of 25h ago');
  });

  it('per kind: not evaluated / no findings / N finding(s), every bucket counted', () => {
    const k = 'reservation-resource';
    expect(resultStatus({ kind: k, body: env({ unevaluated: true }) }, false)).toBe(
      'Under-reserved: not evaluated this run.',
    );
    expect(resultStatus({ kind: k, body: env({}) }, false)).toBe(
      'Under-reserved: evaluated — no findings.',
    );
    // Two counted plus one foreign-currency finding.
    expect(resultStatus({ kind: k, body: FINDINGS }, false)).toBe('Under-reserved: 3 finding(s).');
    expect(resultAge({ kind: k, body: FINDINGS })).toBe('as of 2h ago');
    expect(resultAge({ kind: k, body: env({}) })).toBe('');
    // A foreign-only or context-only result is not "no findings".
    const sp = item({ kind: 'savings-plan-context', currency: 'USD', savings_amount: 9 });
    expect(resultStatus({ kind: k, body: env({ context_items: [sp] }) }, false)).toBe(
      'Under-reserved: 1 finding(s).',
    );
  });

  it('counts every finding and says how many are zero, hidden or shown', () => {
    const z = item({ savings_amount: 0 });
    const kindBody = env({ items: [z, item({}), z] });
    expect(resultStatus({ kind: 'orphan', body: kindBody }, false)).toBe(
      'Orphans: 3 finding(s), 2 at €0.00 hidden.',
    );
    expect(resultStatus({ kind: 'orphan', body: kindBody }, true)).toBe(
      'Orphans: 3 finding(s), 2 at €0.00 shown.',
    );
    const unified = {
      ...UNIFIED,
      items: [z, item({ savings_amount: 0.003 })],
      foreign_items: [item({ currency: 'USD', savings_amount: 0 })],
      context_items: [],
    };
    expect(resultStatus({ kind: 'all', body: unified }, false)).toBe(
      '3 finding(s), 2 at €0.00 hidden.',
    );
    expect(resultStatus({ kind: 'all', body: unified }, true)).toBe(
      '3 finding(s), 2 at €0.00 shown.',
    );
    // The zero is written in the billing currency.
    const jpy = env({
      billing_currency: 'JPY',
      items: [item({ currency: 'JPY', savings_amount: 0 })],
    });
    expect(resultStatus({ kind: 'orphan', body: jpy }, false)).toBe(
      'Orphans: 1 finding(s), 1 at JP¥0 hidden.',
    );
  });
});

describe('kept by tag', () => {
  const kept = item({ target_resource_id: '/kept', savings_amount: 9.75, kept_by_tag: true });
  const keptUSD = item({ target_resource_id: '/kept-usd', savings_amount: 4, currency: 'USD' });
  const keptZero = item({ target_resource_id: '/kept-zero', savings_amount: 0, kept_by_tag: true });

  it('keptItems: missing reads as empty', () => {
    expect(keptItems(env({}))).toEqual([]);
    expect(keptItems(env({ kept_items: [kept] }))).toEqual([kept]);
  });

  it('keptMoney: each currency summed apart, never together (no FX)', () => {
    expect(keptMoney([kept, item({ savings_amount: 0.25 })])).toBe('€10.00');
    expect(keptMoney([kept, keptUSD])).toBe('€9.75 and US$4.00');
    expect(keptMoney([keptUSD])).toBe('US$4.00');
    expect(keptMoney([keptUSD, kept, item({ currency: 'USD', savings_amount: 1 })])).toBe(
      'US$5.00 and €9.75',
    );
    expect(keptMoney([])).toBe('');
  });

  it('keptSummary: count and amounts, singular and plural', () => {
    expect(keptSummary([kept])).toBe('Kept by tag: 1 finding, €9.75 not counted in the total');
    expect(keptSummary([kept, keptUSD])).toBe(
      'Kept by tag: 2 findings, €9.75 and US$4.00 not counted in the total',
    );
  });

  it('zeroCount includes kept zero findings, so the hidden-count line covers them', () => {
    const body = env({ kept_items: [keptZero, kept] });
    expect(zeroCount({ kind: 'orphan', body })).toBe(1);
    expect(zeroCount({ kind: 'all', body: { ...UNIFIED, kept_items: [keptZero] } })).toBe(1);
  });

  it('resultStatus adds "N kept by tag (€X)", unified and per kind', () => {
    expect(
      resultStatus({ kind: 'all', body: { ...UNIFIED, kept_items: [kept, keptUSD] } }, false),
    ).toBe('4 finding(s), 2 kept by tag (€9.75 and US$4.00).');
    const body = env({ items: [item({})], kept_items: [kept, keptZero] });
    // The kept note uses the list the section shows: zero kept items count only while shown.
    expect(resultStatus({ kind: 'orphan', body }, false)).toBe(
      'Orphans: 1 finding(s), 1 at €0.00 hidden, 1 kept by tag (€9.75).',
    );
    expect(resultStatus({ kind: 'orphan', body }, true)).toBe(
      'Orphans: 1 finding(s), 1 at €0.00 shown, 2 kept by tag (€9.75).',
    );
    // Every kept item zero: no kept note while hidden, no "(€0.00)" while shown.
    const zeroOnly = env({ kept_items: [keptZero] });
    expect(resultStatus({ kind: 'orphan', body: zeroOnly }, false)).toBe(
      'Orphans: 0 finding(s), 1 at €0.00 hidden.',
    );
    expect(resultStatus({ kind: 'orphan', body: zeroOnly }, true)).toBe(
      'Orphans: 0 finding(s), 1 at €0.00 shown, 1 kept by tag.',
    );
    expect(
      resultStatus(
        {
          kind: 'all',
          body: { ...UNIFIED, items: [], context_items: [], kept_items: [kept] },
        },
        false,
      ),
    ).toBe('0 finding(s), 1 kept by tag (€9.75).');
    expect(resultStatus({ kind: 'orphan', body: env({ kept_items: [kept] }) }, true)).toBe(
      'Orphans: 0 finding(s), 1 kept by tag (€9.75).',
    );
    // A counted finding on a tagged resource is still counted (decided by array, not the flag).
    expect(
      resultStatus(
        { kind: 'disk-retier', body: env({ items: [{ ...kept, kind: 'disk-retier' }] }) },
        false,
      ),
    ).toBe('Disk re-tier: 1 finding(s).');
  });

  it('resultAge falls back to kept items', () => {
    const body = env({ kept_items: [{ ...kept, age_seconds: 7200 }] });
    expect(resultAge({ kind: 'orphan', body })).toBe('as of 2h ago');
    expect(
      resultAge({
        kind: 'all',
        body: { ...UNIFIED, items: [], context_items: [], kept_items: body.kept_items },
      }),
    ).toBe('as of 2h ago');
  });
});
