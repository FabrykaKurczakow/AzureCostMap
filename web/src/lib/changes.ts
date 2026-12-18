// "Since last sync": the sentence the CLI prints after a sync
// (internal/adapter/inbound/cli/commands.go SummaryLine), built from GET /api/changes. Amounts use
// the web formatter, so the line need not be byte-identical to the CLI's.
import { exploreHash } from '@/lib/exploreHash';
import { fmtMoney } from '@/lib/format';
import type { ChangesEnvelope } from '@/types/api';

export const FIRST_RUN_LINE = 'No previous sync to compare';

/**
 * Go `changePart`: "N label (€X)", N the set's billing-currency count, plus " (+M foreign-currency)"
 * and " (+K context)" when the set has such findings (never summed into €X). Counts are the
 * server's, not the lists', which leave out findings whose node no longer exists.
 */
function changePart(
  label: string,
  count: number,
  foreign: number,
  context: number,
  amount: number,
  currency: string,
): string {
  let part = `${count} ${label} (${fmtMoney(amount, currency)})`;
  if (foreign > 0) part += ` (+${foreign} foreign-currency)`;
  if (context > 0) part += ` (+${context} context)`;
  return part;
}

/**
 * The summary line. First run, and no summary at all (`run_id` null, also `first_run: true`),
 * read "No previous sync to compare".
 */
export function changesLine(env: ChangesEnvelope): string {
  const { headline_from: from, headline_to: to, other_amount: other } = env;
  if (env.first_run || from === null || to === null || other === null) return FIRST_RUN_LINE;
  const c = env.billing_currency;
  const money = (v: number): string => fmtMoney(v, c);
  const parts = [
    changePart(
      'new',
      env.new_count,
      env.new_foreign_count,
      env.new_context_count,
      env.new_amount,
      c,
    ),
    changePart(
      'reopened',
      env.reopened_count,
      env.reopened_foreign_count,
      env.reopened_context_count,
      env.reopened_amount,
      c,
    ),
    changePart(
      'resolved',
      env.resolved_count,
      env.resolved_foreign_count,
      env.resolved_context_count,
      env.resolved_amount,
      c,
    ),
  ];
  return `Since last sync: ${parts.join(', ')}, headline ${money(from)} → ${money(to)} (${money(other)} from changed amounts and overlaps)`;
}

/** A resource-group-scoped ARM resource id (lower-cased). Subscription-scope ids have no graph node. */
const RG_RESOURCE = /^\/subscriptions\/[^/]+\/resourcegroups\/[^/]+\/providers\//;

/**
 * The Explore graph focused on a finding's resource (graph ids are `resource:<lower-cased ARM id>`,
 * as ExploreView's graph switch builds them), or null when no complete month is synced or the target
 * is not a resource-group resource: synthetic (`synthetic://…`), empty, a bare subscription or
 * resource group, or a subscription-scope provider id (e.g. a reservation order).
 */
export function changeTargetHref(target: string, month: string | null): string | null {
  const id = target.toLowerCase();
  if (month === null || !RG_RESOURCE.test(id)) return null;
  return exploreHash({ view: 'graph', month, path: [`resource:${id}`] });
}
