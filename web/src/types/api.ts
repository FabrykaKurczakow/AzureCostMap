// Wire types mirroring the Go handler structs (internal/adapter/inbound/http/handler.go).
//
// Every money response carries a top-level `billing_currency` (ISO 4217, never empty): the
// estate's one billing currency. Amounts without their own `currency` field are in it.

/** GET /api/tree node (`treeJSON`). Every field but name/amount is `omitempty` in Go. */
export interface TreeNode {
  name: string;
  level?: string;
  amount: number;
  pct?: number;
  type?: string;
  resource_group?: string;
  /** ARM resource_id; resource nodes only. */
  id?: string;
  sku?: string;
  /**
   * Meter nodes only (`level: "meter"`): "meter" (an Azure meter), "no_meter" (Azure
   * reported an empty meter name) or "reservation" (amortized reservation cost, not a meter).
   */
  kind?: string;
  /** Azure MeterSubCategory of a meter / no_meter node; omitted when empty. */
  sub_category?: string;
  /** The raw Azure meter name of a `kind: "meter"` node; `name` may carry a sub-category prefix. */
  meter?: string;
  /** Root only: "synced", or "not_synced" for a month stored before meter detail existed. */
  meter_detail?: string;
  /**
   * Resource nodes whose spend is not on a current resource only (`treeJSON.Untracked`):
   * "deleted" | "bill-only" | "purchase". Absent on a live resource or a synthetic owner.
   */
  untracked?: string;
  /** The ARM type parsed from the id; sent with `untracked` only (`treeJSON.OriginalType`). */
  original_type?: string;
  children?: TreeNode[];
}

/** GET /api/tree root (`treeRootJSON`): the root node plus the estate's billing currency. */
export interface TreeRoot extends TreeNode {
  billing_currency: string;
}

/** One finding (`recommendationJSON`). `savings_amount` is in `currency` (no FX). */
export interface Recommendation {
  kind: string;
  target_resource_id: string;
  savings_amount: number;
  currency: string;
  source: string;
  as_of_run: string;
  lookback: string;
  age_seconds: number;
  stale: boolean;
  /**
   * What to do: "delete", "retier", "review-reservation", "buy-reservation",
   * "buy-savings-plan", "review-aks", or "" when no action is known. Decided in Go
   * (`model.ActionFor`).
   */
  action?: string;
  /** The AKS cluster whose node resource group holds the target; absent otherwise. */
  aks_cluster?: string;
  /**
   * The finding's stored detail_json as a raw JSON object (Go `json.RawMessage`, omitempty).
   * Its shape depends on the kind, so it stays `unknown` until a guard narrows it
   * (disk-retier: `retierView` in `@/lib/optimization`).
   */
  detail?: unknown;
  /**
   * The target resource is tagged `azurecostmap=keep` (`recommendationJSON.KeptByTag`; always sent).
   * Display fact only: counted vs kept is decided by the array a finding is in, never by this
   * flag. Optional because older fixtures predate it.
   */
  kept_by_tag?: boolean;
}

/** Examined items one check skipped for one reason code (`coverageSkipJSON`). */
export interface CoverageSkip {
  reason: string;
  count: number;
}

/**
 * One check's coverage record from the newest checks-ran sync (`coverageJSON`).
 * examined = flagged + not_flagged + Σ skipped counts. `skipped` is `[]`
 * when nothing was skipped. `ui_kind` is the Optimization kind that shows it ("all" = unified only).
 */
export interface CoverageRecord {
  check: string;
  ui_kind: string;
  examined: number;
  flagged: number;
  not_flagged: number;
  skipped: CoverageSkip[];
}

/**
 * GET /api/recommendations and the per-kind routes (`recommendationsEnvelope`). The server
 * decides the buckets: `items` holds counted-kind findings in the billing currency,
 * `foreign_items` findings in another currency, `context_items` savings-plan context in any
 * currency. Only `items` is ever summed. All arrays are `[]` when empty, never null. `kept_items`
 * holds kept delete-type findings, not in `items`; optional because
 * older fixtures predate it (read through `keptItems`). `coverage` holds only the
 * checks that emit this kind, `[]` with no checks-ran sync; `coverage_scope` is
 * always "tenant". Both optional for older fixtures (read through `coverageOf`).
 */
export interface RecommendationsEnvelope {
  billing_currency: string;
  unevaluated: boolean;
  items: Recommendation[];
  foreign_items: Recommendation[];
  context_items: Recommendation[];
  kept_items?: Recommendation[];
  coverage?: CoverageRecord[];
  coverage_scope?: string;
}

/** Rollup leaf (`service.ResourceRollup`). */
export interface ResourceRollup {
  resource_id: string;
  amount: number;
}

/** Rollup resource group (`service.ResourceGroupRollup`); `name` is "" for unmatched targets. */
export interface ResourceGroupRollup {
  name: string;
  amount: number;
  resources: ResourceRollup[];
}

/** Rollup subscription (`service.SubscriptionRollup`). */
export interface SubscriptionRollup {
  subscription: string;
  subscription_name: string;
  amount: number;
  resource_groups: ResourceGroupRollup[];
}

/**
 * GET /api/recommendations/unified (`unifiedEnvelope`). Σ `items[].savings_amount` =
 * `total_amount`; the other arrays are listed, never summed. Every array is `[]`, never null.
 */
export interface UnifiedEnvelope {
  billing_currency: string;
  total_amount: number;
  items: Recommendation[];
  foreign_items: Recommendation[];
  context_items: Recommendation[];
  /** Kept delete-type findings, any currency; see `keptItems`. */
  kept_items?: Recommendation[];
  degraded: string[];
  rollup: SubscriptionRollup[];
  unevaluated: boolean;
  /** Every check's record; as on `RecommendationsEnvelope`. */
  coverage?: CoverageRecord[];
  coverage_scope?: string;
}

/**
 * GET /api/changes (`changesEnvelope`, internal/adapter/inbound/http/changes.go):
 * the newest sync's change summary. The three amounts sum counted findings in the billing
 * currency only (foreign-currency, savings-plan context and kept delete-type findings are listed,
 * never summed); other_amount = (headline_to − headline_from) − (new_amount + reopened_amount −
 * resolved_amount). With no summary yet: first_run true, run fields null, zero counts, empty
 * lists. On a first run previous_run_id, headline_from and other_amount are null. The lists are
 * never null.
 */
export interface ChangesEnvelope {
  billing_currency: string;
  run_id: string | null;
  ts: string | null;
  previous_run_id: string | null;
  first_run: boolean;
  headline_from: number | null;
  headline_to: number | null;
  open_count: number;
  new_amount: number;
  reopened_amount: number;
  resolved_amount: number;
  other_amount: number | null;
  /** Billing-currency findings of counted kinds per set, kept included. */
  new_count: number;
  reopened_count: number;
  resolved_count: number;
  /** Other-currency findings per set; never summed into the amounts. */
  new_foreign_count: number;
  reopened_foreign_count: number;
  resolved_foreign_count: number;
  /** Savings-plan context findings per set, any currency; never summed. */
  new_context_count: number;
  reopened_context_count: number;
  resolved_context_count: number;
  new: Recommendation[];
  reopened: Recommendation[];
  resolved: Recommendation[];
}

/**
 * The figures a trend month renders: its actuals (`MonthTrend`) or its full-month estimate
 * (`MonthEstimate`). An environment with no lines in a month is absent from the maps.
 */
export interface TrendFigures {
  total_amount: number;
  reservation_amount: number;
  by_environment: Partial<Record<string, number>>;
  by_environment_reservation_amount: Partial<Record<string, number>>;
}

/** `service.MonthEstimate`. */
export interface MonthEstimate extends TrendFigures {
  data_through_day: number;
  days_in_month: number;
  usage_rate_per_day: number;
  pending_reservation_amount: number;
  /** "ok", or "previous-month-not-synced" when pending reservations were not evaluated. */
  pending_reservation_status: string;
}

/** One `original_type` bucket of `UntrackedSpend` (`service.UntrackedType`). */
export interface UntrackedType {
  type: string;
  count: number;
  amount: number;
}

/**
 * A month's spend on deleted and bill-only resources (`service.UntrackedSpend`).
 * `count` is distinct resources; `by_type` is amount desc, never null.
 */
export interface UntrackedSpend {
  count: number;
  amount: number;
  by_type: UntrackedType[];
}

/** `service.MonthTrend`. `estimate` is omitted for a complete month. */
export interface MonthTrend extends TrendFigures {
  month: string;
  estimate?: MonthEstimate;
  /** Month-to-date actuals, always sent; an estimate carries no such split. */
  untracked: UntrackedSpend;
  purchases_amount: number;
}

/**
 * GET /api/trend (`service.CostTrend`). `environments` is amount desc across
 * all months; `series` is ascending by month. Both are built non-nil in Go (`TreeService.Trend`).
 */
export interface CostTrend {
  billing_currency: string;
  environments: string[];
  series: MonthTrend[];
}

/** `service.BudgetFigures`, amortized. */
export interface BudgetFigures {
  reservation_amount: number;
  ondemand_forecast_amount: number;
  forecast_amount: number;
  band_amount: number;
  suggested_amount: number;
}

/** `service.BudgetEnvironment`; the embedded figures serialise flat. */
export interface BudgetEnvironment extends BudgetFigures {
  environment: string;
}

/**
 * `service.BudgetEstimate`. A missing `by_environment` key means "no
 * estimate for that environment", not zero. The map is built non-nil (`estimateMonth`).
 */
export interface BudgetEstimate {
  month: string;
  total_amount: number;
  by_environment: Partial<Record<string, number>>;
  data_through_day: number;
  days_in_month: number;
}

/** `service.BudgetBacktest`. */
export interface BudgetBacktest {
  month: string;
  forecast_amount: number;
  actual_amount: number;
  error_amount: number;
}

/**
 * GET /api/budget (`service.Budget`, plus `billing_currency`).
 * With `insufficient_history`, `month`/`basis_month` are "", `total`/`estimate` null.
 */
export interface Budget {
  billing_currency: string;
  insufficient_history: boolean;
  months_used: number;
  month: string;
  basis_month: string;
  environments: BudgetEnvironment[];
  total: BudgetFigures | null;
  headroom_pct: number;
  estimate: BudgetEstimate | null;
  reservation_note: string;
  month_note: string;
  backtest: BudgetBacktest[];
}

/** `graphMetaJSON` (internal/adapter/inbound/http/graph.go). The attachment fields are display-only. */
export interface GraphMeta {
  type: string;
  sku: string;
  status: string;
  location: string;
  /** Resource nodes not on a current resource only (graph.go graphMetaJSON, omitempty). */
  untracked?: string;
  with_attachments_amount: number | null;
  attachments_as_of: string | null;
}

/** `graphNodeJSON`. `id` is `<kind>:<key>`; a stub's `amount` is display-only and never summed. */
export interface GraphNode {
  id: string;
  kind: string;
  name: string;
  amount: number;
  parent_id: string;
  parent_name: string;
  child_count: number;
  stub: boolean;
  shared_by: number;
  meta: GraphMeta;
}

/** `graphEdgeJSON`. `props` is {lun, caching} on attaches_disk (lun -1 = OS disk), {pool} on in_lb_pool, else {}. */
export interface GraphEdge {
  source: string;
  target: string;
  type: string;
  props: { lun?: number; caching?: string; pool?: string };
}

/** `graphRestJSON`: the children cut from the listing. */
export interface GraphRest {
  count: number;
  amount: number;
}

/** `graphAttachmentsJSON`: a root focus's cost with attachments. */
export interface GraphAttachments {
  own_amount: number;
  with_attachments_amount: number;
  by_type: Record<string, number>;
  shared: { id: string; amount: number; shared_by: number }[];
  rest: GraphRest | null;
  as_of: string | null;
}

/** GET /api/graph (`graphJSON`). Every field is always present; lists are `[]`, never null. */
export interface GraphResponse {
  billing_currency: string;
  month: string;
  focus: GraphNode & { attachments: GraphAttachments | null };
  ancestors: string[];
  nodes: GraphNode[];
  edges: GraphEdge[];
  rest: GraphRest | null;
}

/**
 * `utilisationMonthJSON` (internal/adapter/inbound/http/reservation_utilisation.go): one
 * complete month; purchase_amount = used_amount + waste_amount; util_pct unrounded.
 */
export interface UtilisationMonth {
  billing_period: string;
  purchase_amount: number;
  used_amount: number;
  waste_amount: number;
  util_pct: number;
}

/**
 * `orderUtilisationJSON` (reservation_utilisation.go). `months` ascend and list only months
 * the order was held: a month it wasn't held is absent, never zero-filled.
 */
export interface OrderUtilisation {
  order_id: string;
  short_id: string;
  sku: string;
  currency: string;
  months: UtilisationMonth[];
}

/**
 * `currencyUtilisationJSON` (reservation_utilisation.go): one currency's totals, in `currency`;
 * util_pct = Σused/Σpurchase·100, unrounded.
 */
export interface CurrencyUtilisation {
  currency: string;
  orders: number;
  purchase_amount: number;
  used_amount: number;
  waste_amount: number;
  util_pct: number;
}

/**
 * `utilisationSummaryJSON`: the newest complete month over all orders, one entry
 * per currency (never summed across currencies); `by_currency` is never empty.
 */
export interface UtilisationSummary {
  billing_period: string;
  by_currency: CurrencyUtilisation[];
}

/**
 * GET /api/reservations/utilisation (`utilisationEnvelope`). `orders` is `[]`, never null;
 * `summary` is absent when there is no complete month with utilisation rows.
 */
export interface UtilisationEnvelope {
  billing_currency: string;
  orders: OrderUtilisation[];
  summary?: UtilisationSummary;
}

/** Error body every /api handler writes (`errorJSON`). */
export interface ErrorBody {
  error: string;
}
