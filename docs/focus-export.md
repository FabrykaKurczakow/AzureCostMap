# FOCUS export

```bash
azurecostmap export --format focus-subset --month 2026-11 --out 2026-11-focus.csv
```

This writes one CSV row per stored cost line of one month. Column names and values follow
[FOCUS 1.4](https://focus.finops.org/docs/specification/v1-4/), but only for a subset of the
columns: several columns FOCUS makes mandatory are missing (see [Known gaps](#known-gaps)). The
file is **not a conformant FOCUS dataset**; do not present it as one.

## Behaviour

- **Complete months only.** The month must be synced, before the current UTC month, and without an
  in-progress estimate. Otherwise `export` refuses and says which condition failed. A month last
  synced before it ended, and never synced again, can still pass as complete because the graph does
  not record when each month was synced; sync a month again after it ends before exporting it.
- **Output.** Without `--out`, the CSV goes to stdout and logs go to stderr. With `--out`, the file
  is written to a temporary file in the same directory and renamed into place, so on any failure the
  target is left untouched.
- **Migrations.** Like every command, `export` applies pending graph migrations when it connects.
- **Self-checks before anything is written.** Σ `BilledCost` must equal the graph's actual-cost
  total, Σ `EffectiveCost` the graph's amortized total, and the two sums each other. Each check
  allows rows × 0.0000005 + 0.005 in the billing currency (rounding and float noise). Both sums are
  logged to stderr with 6 decimals. If a check fails, nothing is written.
- **Strict mapping.** A line whose currency is not the billing currency, or whose charge type,
  category, pricing category, commitment type or owner is outside the known mapping, fails the whole
  export with an error naming the value and the line.
- **Hierarchy check.** The hierarchy level columns come from the hierarchy the graph records.
  With none recorded, or when a cost line's resource has a stored hierarchy that does not match it
  (the graph holds data synced with another hierarchy), `export` refuses with an error naming the
  line and the resource; see [Tagging](tagging.md#changing-the-hierarchy).
- **No invoice tie-out.** The self-checks compare the file with the graph. Each sync already checks
  the stored month against the total Cost Management returned.
- **Spreadsheet formula injection.** A free-text cell (`ResourceName`, `SubAccountName`, `Tags`,
  `x_Environment` and every hierarchy level column) that starts with `=`, `+`, `-`, `@`, a tab or a
  carriage return is written with a leading `'`, so a spreadsheet shows it as text instead of running it as a
  formula. Amounts and timestamps are not prefixed. A tool that reads the file as data sees the
  `'` as part of the value; strip it if you need the original text.

## Columns

| Column | Value |
|---|---|
| `BillingPeriodStart`, `BillingPeriodEnd` | First instant of the month and of the next month, RFC 3339 UTC (the end is exclusive) |
| `ChargePeriodStart`, `ChargePeriodEnd` | Same as the billing period: one month-long period per row |
| `BilledCost`, `EffectiveCost` | See [Row rule](#row-rule). Full float precision, never rounded per row. |
| `BillingCurrency` | The estate's billing currency |
| `ChargeCategory` | `Usage`, or `Purchase` for purchases and refunds |
| `ChargeClass` | `Correction` for refunds, otherwise empty |
| `ResourceId` | The resource id, for resources in the inventory and for resources seen only in the bill. For unused reservation capacity, the reservation order id. Empty for other synthetic owners. |
| `ResourceName` | The resource name; for synthetic owners a label such as `reservation purchases` or `unattributed` |
| `ResourceType` | Lowercase ARM type; `microsoft.capacity/reservationorders` on unused-reservation rows |
| `SubAccountId`, `SubAccountName` | Subscription ID and name |
| `SubAccountType` | `Subscription` when `SubAccountId` is set |
| `RegionId` | The resource's location, lowercase with spaces removed (`westeurope`); only on rows with a `ResourceId` from inventory or the bill |
| `RegionName` | Display name of `RegionId`, see [Regions](#regions) |
| `CommitmentDiscountCategory` | `Usage` when `CommitmentDiscountId` is set |
| `CommitmentDiscountId` | The reservation order ID behind an amortized line |
| `CommitmentDiscountStatus` | `Used` or `Unused` |
| `CommitmentDiscountType` | `Reservation` |
| `PricingCategory` | `Standard` (on-demand), `Dynamic` (spot), `Committed` (reservation or savings plan) or `Other` (unknown). A purchase of a commitment is `Standard`. |
| `ServiceCategory` | From the cost category: compute → `Compute`; storage and storage operations → `Storage`; network → `Networking`; reservation → `Management and Governance`; other → `Other` |
| `ChargeDescription` | The charge type and service category, for example `Usage (Compute)` or `Unused reservation, amortized from the reservation purchase (Management and Governance)` |
| `ServiceProviderName`, `HostProviderName` | `Microsoft` on every row |
| `Tags` | The resource's Azure tags as a JSON object, as stored at the last sync. Empty for resources seen only in the bill and for synthetic owners. |
| `x_Environment`, then one column per hierarchy level | AzureCostMap's grouping (see [Tagging](tagging.md)). A level's column is `x_` plus its tag key, with every character outside `A-Z`, `a-z`, `0-9` and `_` replaced by `_` and the first letter upper-cased: the default hierarchy gives `x_Solution`, `x_Component`; a `team-name` level gives `x_Team_name`. The levels come from the last sync, in hierarchy order; with no levels the file ends at `x_Environment`. |

An empty cell is a null value.

## Row rule

- `BilledCost` is the line's amount when it is an actual-cost line, otherwise 0.
- `EffectiveCost` is the line's amount when the line belongs to the amortized view, otherwise 0.

A reservation purchase or refund therefore shows its amount in `BilledCost` and 0 in
`EffectiveCost`. The amortized lines (reservation usage spread onto the resources that used it, and
unused reservation capacity) carry it in `EffectiveCost` instead. Both columns add up to the same
month total.

| Stored charge type | `ChargeCategory` | `ChargeClass` |
|---|---|---|
| Usage | `Usage` | |
| Purchase | `Purchase` | |
| Refund | `Purchase` | `Correction` |
| Reservation (amortized usage) | `Usage` | |
| Unused reservation | `Usage` | |

## Regions

`RegionName` comes from a fixed table of the public Azure regions, plus `global` → `Global`. A
region not in the table (a newer region, or a sovereign-cloud one) gets its `RegionId` as its
`RegionName`, because FOCUS forbids a null `RegionName` next to a non-null `RegionId`. Both columns
are empty on rows without a region.

## Known gaps

Not emitted, because AzureCostMap queries cost amounts only (no prices, quantities or units):

- `ListCost`, `ListUnitPrice`, `ContractedCost`, `ContractedUnitPrice`;
- `PricingQuantity`, `PricingUnit`, `ConsumedQuantity`, `ConsumedUnit`;
- `SkuId`, `SkuPriceId`, `SkuPriceDetails`;
- `CommitmentDiscountQuantity`, `CommitmentDiscountUnit` (FOCUS requires them on rows with a
  `CommitmentDiscountId`);
- `PricingCurrency` and the pricing-currency price and cost columns.

Not emitted, because the data is not ingested:

- `BillingAccountId`, `BillingAccountName`, `BillingAccountType`, `InvoiceId`, `InvoiceIssuerName`;
- `ChargeFrequency`;
- `ServiceName`, `ServiceSubcategory`;
- `CommitmentDiscountName`;
- `AvailabilityZone`, `CapacityReservationId`, `CapacityReservationStatus`.

Not emitted although the data is stored: `SkuMeter`. Meters are ingested (they are the leaves of
the cost tree), but the export writes one row per cost line and a line can carry more than one
meter, so no single value is true for such a row.

Not applicable: the `Allocated*` columns. AzureCostMap does no split cost allocation; reservation
amortization is commitment handling.

Other gaps:

- Reservation purchases and refunds have no `CommitmentDiscountId`: purchases are stored as one
  amount per subscription, not per order.
- Savings plans are not amortized: a savings-plan purchase is billed and effective in its own month.
- Every row covers the whole month; there are no daily charge periods.

## Known deviations from FOCUS 1.4

- An amortized line fed by more than one reservation order has no `CommitmentDiscountId`, and so no
  commitment category, status or type either.
- `PricingCategory` is filled although `SkuPriceId` is not (FOCUS expects it to be null then). The
  export follows the rule that it is non-null on usage and purchase rows, so an unknown pricing model
  becomes `Other`.
- Synthetic owners (reservation purchases, unattributed spend) have a `ResourceName` but no
  `ResourceId`.
- `CommitmentDiscountId` is the bare reservation order ID, not a fully qualified resource id.
- Every refund is `ChargeClass` `Correction`; whether it corrects a closed billing period is not
  known.
- `Tags` are the inventory tags at the last sync, not the tags at the time of the charge.
- Third-party Marketplace sellers are not told apart: `ServiceProviderName` is always `Microsoft`.
