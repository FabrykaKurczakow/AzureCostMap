// Pure Optimization-tab logic.
import { fmtAge, fmtCount, fmtMoney, fmtPct } from '@/lib/format';
import type {
  Recommendation,
  RecommendationsEnvelope,
  SubscriptionRollup,
  TreeNode,
  UnifiedEnvelope,
} from '@/types/api';

/** Kind options in `<select>` order. `all` is the unified view. */
export const KINDS = [
  'all',
  'reservation-waste',
  'reservation-resource',
  'orphan',
  'disk-retier',
] as const;
export type Kind = (typeof KINDS)[number];

/** Option text and the per-kind status label. */
export const KIND_LABELS: Record<Kind, string> = {
  all: 'All (unified)',
  'reservation-waste': 'Reservation waste',
  'reservation-resource': 'Under-reserved',
  orphan: 'Orphans',
  'disk-retier': 'Disk re-tier',
};

export interface Endpoint {
  path: string;
  params?: Record<string, string>;
}

/** KIND_ENDPOINTS plus the unified route; stale adds include_stale=true. */
export function endpointFor(kind: Kind, stale: boolean): Endpoint {
  const base: Endpoint =
    kind === 'all'
      ? { path: '/api/recommendations/unified' }
      : kind === 'orphan'
        ? { path: '/api/recommendations', params: { kind: 'orphan' } }
        : { path: `/api/recommendations/${kind}` };
  return stale ? { ...base, params: { ...base.params, include_stale: 'true' } } : base;
}

/**
 * The CSV export of every finding, incl. zero rows. The view has no subscription
 * filter, so only the stale state is passed.
 */
export function exportHref(stale: boolean): string {
  const path = '/api/recommendations/export.csv';
  return stale ? `${path}?${new URLSearchParams({ include_stale: 'true' }).toString()}` : path;
}

export interface OptRoute {
  kind: Kind;
  stale: boolean;
}

/** A loaded Optimization view: the unified envelope, or one kind's flat list. */
export type OptResult =
  | { kind: 'all'; body: UnifiedEnvelope }
  | { kind: Exclude<Kind, 'all'>; body: RecommendationsEnvelope };

/**
 * Status line of a loaded view (unified or per kind). It counts every
 * finding; when some are exactly 0 it says how many the toggle hides or shows, so the live
 * region announces each flip of the toggle.
 */
export function resultStatus(r: OptResult, showZero: boolean): string {
  const zeros = zeroCount(r);
  const zero = fmtMoney(0, r.body.billing_currency);
  const zeroNote = zeros > 0 ? `, ${zeros} at ${zero} ${showZero ? 'shown' : 'hidden'}` : '';
  // The same zero-filtered list the kept section shows, so the two always agree; hidden kept zero
  // items are in `zeros`. No amount when every listed one is zero.
  const allKept = keptItems(r.body);
  const kept = showZero ? allKept : allKept.filter((it) => !isZero(it));
  const keptAmount = kept.every(isZero) ? '' : ` (${keptMoney(kept)})`;
  const keptNote = kept.length > 0 ? `, ${kept.length} kept by tag${keptAmount}` : '';
  const n = listedItems(r.body).length;
  if (r.kind === 'all') {
    if (r.body.unevaluated) return 'Not evaluated this run — no recommendation output in scope.';
    return zeros > 0 || kept.length > 0 ? `${n} finding(s)${zeroNote}${keptNote}.` : '';
  }
  const label = KIND_LABELS[r.kind];
  if (r.body.unevaluated) return `${label}: not evaluated this run.`;
  if (n === 0 && allKept.length === 0) return `${label}: evaluated — no findings.`;
  return `${label}: ${n} finding(s)${zeroNote}${keptNote}.`;
}

/**
 * Every listed finding but the kept ones: counted (`items`), other-currency (`foreign_items`) and
 * savings-plan context (`context_items`). The server decides the buckets; only `items` is summed.
 */
export function listedItems(body: RecommendationsEnvelope | UnifiedEnvelope): Recommendation[] {
  return [...body.items, ...body.foreign_items, ...body.context_items];
}

/** Kept delete-type findings (`kept_items`); missing reads as none. */
export function keptItems(body: RecommendationsEnvelope | UnifiedEnvelope): Recommendation[] {
  return body.kept_items ?? [];
}

/** "€X", or "€X and US$Y" when the kept findings span currencies: each summed apart (no FX). */
export function keptMoney(items: Recommendation[]): string {
  const byCurrency = new Map<string, number>();
  for (const it of items) {
    byCurrency.set(it.currency, (byCurrency.get(it.currency) ?? 0) + it.savings_amount);
  }
  return [...byCurrency].map(([currency, v]) => fmtMoney(v, currency)).join(' and ');
}

/** The kept section's summary. */
export function keptSummary(items: Recommendation[]): string {
  const n = items.length === 1 ? '1 finding' : `${items.length} findings`;
  return `Kept by tag: ${n}, ${keptMoney(items)} not counted in the total`;
}

/** The age chip text of a loaded view. */
export function resultAge(r: OptResult): string {
  return fmtAge(ageFromItems(listedItems(r.body), keptItems(r.body)));
}

export function isKind(s: string | undefined): s is Kind {
  return KINDS.some((k) => k === s);
}

/** The route plus view-only settings that never change what is fetched. */
export interface OptView extends OptRoute {
  /** Show findings whose saving is exactly 0; hidden by default. */
  showZero: boolean;
}

/**
 * `#/optimization/<kind>/<current|stale>/<nonzero|all>` segments. Anything unknown or
 * missing falls back to all/current/nonzero, so 1- and 2-segment links keep working.
 */
export function parseOptSegments(segments: string[]): OptView {
  const [kind, stale, zero] = segments;
  return { kind: isKind(kind) ? kind : 'all', stale: stale === 'stale', showZero: zero === 'all' };
}

export function optSegments({ kind, stale, showZero }: OptView): string[] {
  return [kind, stale ? 'stale' : 'current', showZero ? 'all' : 'nonzero'];
}

/** A finding the "show zero findings" toggle hides: exactly 0, whatever its currency. */
export function isZero(it: Recommendation): boolean {
  return it.savings_amount === 0;
}

/** How many findings of a loaded view the toggle hides, kept-by-tag ones included. */
export function zeroCount(r: OptResult): number {
  return [...listedItems(r.body), ...keptItems(r.body)].filter(isZero).length;
}

/**
 * The rollup without leaves whose findings are all exactly 0, and without the resource
 * groups and subscriptions that leaves empty. A leaf with no joined finding stays. Totals
 * are kept as sent: a zero leaf adds nothing to them.
 */
export function hideZeroRollup(
  rollup: SubscriptionRollup[],
  byTarget: Map<string, Recommendation[]>,
): SubscriptionRollup[] {
  const zeroOnly = (id: string): boolean => {
    const found = byTarget.get(id) ?? [];
    return found.length > 0 && found.every(isZero);
  };
  return rollup.flatMap((sub) => {
    const groups = sub.resource_groups.flatMap((rg) => {
      const resources = rg.resources.filter((r) => !zeroOnly(r.resource_id));
      return resources.length > 0 ? [{ ...rg, resources }] : [];
    });
    return groups.length > 0 ? [{ ...sub, resource_groups: groups }] : [];
  });
}

/** First non-zero run age across the lists; they all share the writing run. */
export function ageFromItems(...lists: Recommendation[][]): number {
  for (const list of lists) {
    for (const it of list) {
      if (it.age_seconds > 0) return it.age_seconds;
    }
  }
  return 0;
}

/**
 * Per-kind subtotal of an envelope's `items`, all in the billing currency (the server puts
 * other currencies and savings-plan context in their own arrays, never summed).
 */
export function itemsSubtotal(items: Recommendation[]): number {
  return items.reduce((s, it) => s + it.savings_amount, 0);
}

/** React key of a finding: kind + target + currency (savings-plan context can repeat a target per currency). */
export function findingKey(it: Recommendation): string {
  return `${it.kind}|${it.target_resource_id}|${it.currency}`;
}

/** Findings grouped by target id, in input order; one target can carry several findings. */
export function findingsByTarget(items: Recommendation[]): Map<string, Recommendation[]> {
  const out = new Map<string, Recommendation[]>();
  for (const it of items) {
    const list = out.get(it.target_resource_id);
    if (list) list.push(it);
    else out.set(it.target_resource_id, [it]);
  }
  return out;
}

/** disk-retier target types (detail_json `target_type` / `candidates[].type`, retier.go). */
const DISK_TYPE_LABELS = new Map<unknown, string>([
  ['premium-ssd-v1', 'Premium SSD v1'],
  ['premium-ssd-v2', 'Premium SSD v2'],
  ['standard-ssd', 'Standard SSD'],
  ['standard-hdd', 'Standard HDD'],
]);

export interface RetierCandidateView {
  type: string;
  label: string;
  /** "US$12.34 / mo" (retail prices are USD, never converted) or "skipped: <reason>". */
  outcome: string;
}

export interface RetierView {
  /** "Standard HDD S20", or "Premium SSD v2 · 3,000 IOPS / 125 MB/s". */
  target: string;
  /** Untrusted text; carries the HDD latency and v2 ReadOnly-cache caveats. */
  guidance: string;
  candidates: RetierCandidateView[];
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

/** A disk label; v2 has no tier, so its IOPS and MB/s stand in for it. null on an unknown type. */
function diskLabel(type: unknown, tier: unknown, iops: unknown, mbps: unknown): string | null {
  const name = DISK_TYPE_LABELS.get(type);
  if (name === undefined) return null;
  if (typeof iops === 'number' && typeof mbps === 'number') {
    return `${name} · ${fmtCount(iops)} IOPS / ${fmtCount(mbps)} MB/s`;
  }
  return typeof tier === 'string' && tier !== '' ? `${name} ${tier}` : name;
}

/**
 * The target, guidance and candidates of a disk-retier finding, read from its `detail`.
 * null for any other kind, or when `detail` is missing or not the retier shape: the row
 * then renders without a target line. The v2 winner's IOPS / MB/s live only on the
 * `premium-ssd-v2` candidate, not at the top level.
 */
export function retierView(it: Recommendation): RetierView | null {
  const d = it.detail;
  if (it.kind !== 'disk-retier' || !isRecord(d)) return null;
  const cands = Array.isArray(d.candidates) ? d.candidates.filter(isRecord) : [];
  const v2 = cands.find((c) => c.type === 'premium-ssd-v2');
  const target =
    d.target_type === 'premium-ssd-v2'
      ? diskLabel(d.target_type, '', v2?.iops, v2?.mbps)
      : diskLabel(d.target_type, d.target_tier, undefined, undefined);
  if (target === null) return null;
  return {
    target,
    guidance: typeof d.guidance === 'string' ? d.guidance : '',
    candidates: cands.flatMap((c) => {
      const label = diskLabel(c.type, c.tier, c.iops, c.mbps);
      if (label === null || typeof c.type !== 'string') return [];
      if (typeof c.skipped === 'string' && c.skipped !== '') {
        return [{ type: c.type, label, outcome: `skipped: ${c.skipped}` }];
      }
      // Neither priced nor skipped is malformed: drop it rather than show a free-looking $0.00.
      if (typeof c.monthly_usd !== 'number') return [];
      return [{ type: c.type, label, outcome: `${fmtMoney(c.monthly_usd, 'USD')} / mo` }];
    }),
  };
}

/**
 * A reservation-waste finding used below `recommendations.reservation_low_use_pct` (detail
 * `low_use`, service/reservation_waste.go). Findings filed before the key existed lack it: false.
 */
export function isLowUse(it: Recommendation): boolean {
  return it.kind === 'reservation-waste' && isRecord(it.detail) && it.detail.low_use === true;
}

/** Plain chip text per finding kind (model/recommendation.go). An unknown kind shows its raw id. */
const FINDING_KIND_LABELS = new Map<string, string>([
  ['orphan', 'Orphan'],
  ['under-reserved', 'Under-reserved'],
  ['under-reserved-resource', 'Under-reserved resource'],
  ['savings-plan-context', 'Savings plan context'],
  ['reservation-waste', 'Reservation waste'],
  ['disk-retier', 'Disk re-tier'],
  ['disk-v1-to-v2', 'Disk v1 to v2 (retired)'],
]);

export function kindLabel(kind: string): string {
  return FINDING_KIND_LABELS.get(kind) ?? kind;
}

/** The API's `action` values. "" or absent: no action line. */
const ACTION_LABELS = new Map<string, string>([
  ['delete', 'Delete'],
  ['retier', 'Move to a cheaper disk type or tier'],
  ['review-reservation', 'Review reservation: exchange or rescope'],
  ['buy-reservation', 'Buy a reservation'],
  ['buy-savings-plan', 'Buy a savings plan'],
  ['review-aks', 'Check in Kubernetes (AKS-managed)'],
]);

/** The action line text; an action the UI doesn't know yet shows its raw value. */
export function actionLabel(action: string | undefined): string {
  if (action === undefined || action === '') return '';
  return ACTION_LABELS.get(action) ?? action;
}

export interface EvidenceView {
  /** "Label: value" facts, in display order. Untrusted text. */
  facts: string[];
  /** Untrusted text. */
  guidance: string;
}

function str(v: unknown): string | null {
  return typeof v === 'string' ? v : null;
}

function num(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

/** "Label: value" for a non-empty string, else nothing. */
function fact(label: string, v: string | null): string[] {
  return v ? [`${label}: ${v}`] : [];
}

/** Lowercased `<namespace>/<type>` after the last `providers` segment of an ARM id, or "". */
function armType(id: unknown): string {
  if (typeof id !== 'string') return '';
  const segs = id.toLowerCase().split('/');
  const i = segs.lastIndexOf('providers');
  return i >= 0 && segs[i + 2] !== undefined ? `${segs[i + 1]}/${segs[i + 2]}` : '';
}

/** orphan, by the target's ARM type (service/orphan.go detail structs). */
function orphanView(it: Recommendation, d: Record<string, unknown>): EvidenceView | null {
  const guidance = str(d.guidance);
  if (guidance === null) return null;
  switch (armType(it.target_resource_id)) {
    case 'microsoft.compute/disks': {
      const days = num(d.unattached_days);
      const state = str(d.disk_state);
      if (days === null || state === null) return null;
      return {
        facts: [`Unattached: ${fmtCount(days)} days`, ...fact('Disk state', state)],
        guidance,
      };
    }
    case 'microsoft.network/publicipaddresses': {
      const sku = str(d.sku_name);
      if (sku === null) return null;
      return { facts: fact('SKU', sku), guidance };
    }
    case 'microsoft.network/loadbalancers':
      return { facts: [], guidance };
    case 'microsoft.compute/snapshots': {
      const days = num(d.age_days);
      const tier = str(d.sku_tier);
      if (days === null || tier === null) return null;
      return { facts: [`Age: ${fmtCount(days)} days`, ...fact('Tier', tier)], guidance };
    }
    default:
      return null;
  }
}

/** Amounts are in the finding's own currency. */
function reservationWasteView(it: Recommendation, d: Record<string, unknown>): EvidenceView | null {
  const sku = str(d.sku);
  const util = num(d.util_pct);
  const purchase = num(d.purchase_amount);
  const waste = num(d.waste_amount);
  if (sku === null || util === null || purchase === null || waste === null) return null;
  return {
    facts: [
      ...fact('SKU', sku),
      // Floored, so a reservation with any waste never reads 100.0%.
      `Utilisation: ${(Math.floor(util * 10) / 10).toFixed(1)}%`,
      `Purchase: ${fmtMoney(purchase, it.currency)}`,
      `Waste: ${fmtMoney(waste, it.currency)}`,
    ],
    guidance: '',
  };
}

/** under-reserved-resource (model/reservation_estimate.go reservationEstimateDetail). */
function reservationEstimateView(
  it: Recommendation,
  d: Record<string, unknown>,
): EvidenceView | null {
  if (str(d.type) === null) return null;
  const region = str(d.region);
  const term = str(d.term);
  const diskTier = str(d.disk_tier);
  if (diskTier) {
    return {
      facts: [
        ...fact('Tier', diskTier),
        ...fact('Storage', str(d.storage_type)),
        ...fact('Region', region),
        ...fact('Term', term),
      ],
      guidance: '',
    };
  }
  // A DB finding's saving is anchored to its compute-only on-demand cost, not ondemand_cost_amount.
  const ondemand = num(d.compute_ondemand_amount) ?? num(d.ondemand_cost_amount);
  const fraction = num(d.fraction);
  if (ondemand === null || fraction === null) return null;
  // The resource's bill sits on the share fact; absent on findings from older runs.
  const bill = num(d.bill_amount);
  const money = (v: number): string => fmtMoney(v, it.currency);
  const facts = [
    ...fact('SKU', str(d.sku)),
    ...fact('Region', region),
    ...fact('Term', term),
    `On-demand spend: ${money(ondemand)}`,
    `Saves ${fmtPct(fraction * 100)} of on-demand cost${bill === null ? '' : ` (bill ${money(bill)})`}`,
  ];
  // The family's net_savings is not shown: Go stores it with no currency tag
  // (adapter/outbound/azure reservation_recommendation.go), and it is a family-level figure.
  const c = d.corroboration;
  const family = isRecord(c) && c.available === true ? str(c.family) : null;
  if (family) facts.push(`Azure cross-check: Azure also recommends a reservation for ${family}`);
  return { facts, guidance: '' };
}

/** under-reserved from CostManagement benefitRecommendations, and savings-plan-context. */
function benefitView(d: Record<string, unknown>): EvidenceView | null {
  const coverage = num(d.coverage_percentage);
  const util = num(d.average_utilization_percentage);
  const savings = num(d.savings_percentage);
  if (coverage === null || util === null || savings === null) return null;
  return {
    facts: [
      ...fact('Term', str(d.term)),
      ...fact('Lookback', str(d.look_back_period)),
      `Coverage: ${fmtPct(coverage)}`,
      `Utilisation: ${fmtPct(util)}`,
      `Savings: ${fmtPct(savings)}`,
    ],
    guidance: '',
  };
}

/**
 * The evidence block of a finding, read from its `detail`. null when the kind has no known
 * shape (disk-retier uses `retierView`; Advisor-sourced under-reserved rows carry free text),
 * or when `detail` doesn't match the shape: the row then renders without an evidence block.
 */
export function evidenceView(it: Recommendation): EvidenceView | null {
  const d = it.detail;
  if (!isRecord(d)) return null;
  switch (it.kind) {
    case 'orphan':
      return orphanView(it, d);
    case 'reservation-waste':
      return reservationWasteView(it, d);
    case 'under-reserved-resource':
      return reservationEstimateView(it, d);
    case 'savings-plan-context':
      return benefitView(d);
    case 'under-reserved':
      return armType(it.target_resource_id) === 'microsoft.costmanagement/benefitrecommendations'
        ? benefitView(d)
        : null;
    default:
      return null;
  }
}

const DNS1123_LABEL = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const DNS1123_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

/**
 * An AKS-managed finding's PVC namespace and claim name, only when both are valid
 * DNS-1123 names, as Go checks them (model/finding_context.go pvcFromTags). Checked again here
 * because the pair is printed into a copy-paste `kubectl` line.
 */
function pvc(it: Recommendation): { namespace: string; name: string } | null {
  const d = it.detail;
  if (!str(it.aks_cluster) || !isRecord(d)) return null;
  const namespace = str(d.pvc_namespace);
  const name = str(d.pvc_name);
  if (namespace === null || namespace.length > 63 || !DNS1123_LABEL.test(namespace)) return null;
  if (name === null || name.length > 253 || !DNS1123_SUBDOMAIN.test(name)) return null;
  return { namespace, name };
}

/** `kubectl get pvc -n <namespace> <claim>` for an AKS finding with a valid PVC pair, else null. */
export function kubectlLine(it: Recommendation): string | null {
  const p = pvc(it);
  return p && `kubectl get pvc -n ${p.namespace} ${p.name}`;
}

/**
 * The AKS cluster and PVC facts first, then the bill and coverage facts of a
 * per-resource finding, read from the keys sync adds to the detail of orphan,
 * disk-retier and under-reserved-resource findings. Exceptions only: nothing for absent keys
 * (findings from older runs), a zero bill or zero counts. The estimator's bill is appended to its
 * "Saves N%" fact by `reservationEstimateView`, not listed here.
 */
export function trustFacts(it: Recommendation): string[] {
  const facts = fact('AKS cluster', str(it.aks_cluster));
  const p = pvc(it);
  if (p) facts.push(`Namespace: ${p.namespace}`, `Claim: ${p.name}`);
  const d = it.detail;
  if (!isRecord(d)) return facts;
  const bill = num(d.bill_amount);
  const when = it.lookback ? ` (${it.lookback})` : '';
  if (bill !== null && bill > 0) {
    // The orphan saving is the bill, so it gets no share.
    const billText = fmtMoney(bill, it.currency);
    if (it.kind === 'orphan') facts.push(`Bill ${billText}${when}`);
    if (it.kind === 'disk-retier') {
      const share = fmtPct((it.savings_amount / bill) * 100);
      facts.push(`Saves ${share} of this resource's ${billText} bill${when}`);
    }
  }
  if ((num(d.reservation_lines) ?? 0) > 0) facts.push('Partly covered by a reservation');
  if ((num(d.savings_plan_lines) ?? 0) > 0) facts.push('Partly covered by a savings plan');
  return facts;
}

/**
 * Rollup subscription → the TreeNode shape TreeRow renders. `id` carries
 * the subscription id and each resource's resource_id, so rows key on ids, never names.
 */
export function rollupToNode(sub: SubscriptionRollup): TreeNode {
  return {
    name: sub.subscription_name || sub.subscription,
    id: sub.subscription,
    amount: sub.amount,
    level: 'subscription',
    children: sub.resource_groups.map((rg) => ({
      name: rg.name || '(no resource group)',
      amount: rg.amount,
      level: 'resource-group',
      children: rg.resources.map((r) => ({
        name: r.resource_id,
        id: r.resource_id,
        amount: r.amount,
        level: 'resource',
      })),
    })),
  };
}
