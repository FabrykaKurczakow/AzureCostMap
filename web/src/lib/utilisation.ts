import { fmtMoney } from '@/lib/format';
import type { OrderUtilisation, UtilisationSummary } from '@/types/api';

export interface SummaryLine {
  currency: string;
  text: string;
}

/**
 * The Reservation waste summary: one line per currency, each formatted in its own
 * currency (currencies are never summed together). No summary: no lines.
 */
export function summaryLines(summary: UtilisationSummary | undefined): SummaryLine[] {
  if (!summary) return [];
  return summary.by_currency.map((c) => ({
    currency: c.currency,
    text:
      `In ${summary.billing_period}: ${c.orders} ${c.orders === 1 ? 'reservation' : 'reservations'}` +
      ` · ${fmtMoney(c.purchase_amount, c.currency)} bought · ${fmtUtil(c.util_pct)} used` +
      ` · ${fmtMoney(c.waste_amount, c.currency)} wasted`,
  }));
}

export interface UtilisationRow {
  orderId: string;
  shortId: string;
  /** One per column month: "75.0%", or "—" when the order wasn't held that month. */
  cells: string[];
}

export interface UtilisationGroup {
  sku: string;
  rows: UtilisationRow[];
}

export interface UtilisationTableData {
  /** Every billing_period present in the response, ascending (YYYY-MM sorts as text). */
  months: string[];
  groups: UtilisationGroup[];
}

/** Floored to one decimal like the reservation-waste evidence (optimization.ts:347): any waste stays below 100.0%. */
function fmtUtil(pct: number): string {
  return `${(Math.floor(pct * 10) / 10).toFixed(1)}%`;
}

/**
 * The "Utilisation by month" table: rows grouped by SKU in first-seen order (the API sorts by
 * sku then order id), a column per month present. A month the order wasn't held is absent from
 * the API (never zero-filled) and reads "—"; a held month at 0 reads "0.0%".
 */
export function utilisationTable(orders: OrderUtilisation[]): UtilisationTableData {
  const months = [...new Set(orders.flatMap((o) => o.months.map((m) => m.billing_period)))].sort();
  const groups = new Map<string, UtilisationRow[]>();
  for (const o of orders) {
    const held = new Map(o.months.map((m) => [m.billing_period, m.util_pct]));
    const row: UtilisationRow = {
      orderId: o.order_id,
      shortId: o.short_id,
      cells: months.map((p) => {
        const pct = held.get(p);
        return pct === undefined ? '—' : fmtUtil(pct);
      }),
    };
    const rows = groups.get(o.sku);
    if (rows) rows.push(row);
    else groups.set(o.sku, [row]);
  }
  return { months, groups: [...groups].map(([sku, rows]) => ({ sku, rows })) };
}
