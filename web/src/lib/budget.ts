import { fmtMoney, fractionDigits } from '@/lib/format';

/**
 * The Status cell of a budget row: "on track for €X of €Y" (X = estimate, Y = suggested) or
 * "over by €Z", in the billing currency. Compared in the currency's smallest shown unit (cents
 * for EUR, whole yen for JPY), so an excess below it never reads "over by €0.00". No estimate is
 * "—", never zero.
 */
export function budgetStatus(
  estimate: number | undefined,
  suggested: number,
  currency: string,
): string {
  if (estimate === undefined) return '—';
  const unit = 10 ** fractionDigits(currency);
  const over = Math.round(estimate * unit) - Math.round(suggested * unit);
  if (over > 0) return `over by ${fmtMoney(over / unit, currency)}`;
  return `on track for ${fmtMoney(estimate, currency)} of ${fmtMoney(suggested, currency)}`;
}
