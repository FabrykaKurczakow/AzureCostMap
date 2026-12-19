package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// TreeService derives the FinOps cost tree (tenant → environment → hierarchy levels →
// resource → category → meter) from the raw per-resource cost rollup. It implements the
// read use cases behind the serve API. Environment and the hierarchy values are stored
// per-resource facts read straight from the rollup row, and the level names come from
// the hierarchy keys the graph records — nothing is classified here.
type TreeService struct {
	reader port.TreeReader
	logger zerolog.Logger
	now    func() time.Time // tests replace it to freeze the clock
}

// NewTreeService builds a TreeService from its outbound read port and a logger.
func NewTreeService(reader port.TreeReader, logger zerolog.Logger) *TreeService {
	return &TreeService{reader: reader, logger: logger, now: time.Now}
}

// BillingCurrency returns the estate's billing currency; found is false before the
// first cost month is synced.
func (s *TreeService) BillingCurrency(ctx context.Context) (model.Currency, bool, error) {
	c, found, err := s.reader.BillingCurrency(ctx)
	if err != nil {
		return "", false, fmt.Errorf("reading billing currency: %w", err)
	}
	return c, found, nil
}

// IsCompleteMonth reports whether month (YYYY-MM) is complete: it is in
// BillingPeriods, it is before the current UTC month, and MonthForecast(month) is
// nil. A well-formed month that fails any clause is (false, nil); the error is
// non-nil only for a malformed month or a read failure. NewestCompleteMonth applies
// the same rule, so the two cannot disagree.
//
// The clock clause is load-bearing: sync deletes an in-progress month's forecast
// when the daily query fails or no usage day is complete yet, so a missing forecast
// alone does not mean the month has ended.
//
// Known limitation: a month synced before it ended, whose forecast that sync
// deleted, and never re-synced after it ended, passes as complete although its data
// stops mid-month. Nothing records when a month was last synced.
func (s *TreeService) IsCompleteMonth(ctx context.Context, month string) (bool, error) {
	reason, err := s.incompleteReason(ctx, month)
	return reason == "", err
}

// incompleteReason applies IsCompleteMonth's rule and returns "" for a complete
// month, else the first clause the month fails, worded for an operator.
func (s *TreeService) incompleteReason(ctx context.Context, month string) (string, error) {
	if _, err := time.Parse("2006-01", month); err != nil {
		return "", fmt.Errorf("parsing month %q (want YYYY-MM): %w", month, err)
	}
	periods, err := s.reader.BillingPeriods(ctx)
	if err != nil {
		return "", fmt.Errorf("listing billing periods: %w", err)
	}
	return s.whyIncomplete(ctx, month, periods)
}

// NewestCompleteMonth returns the newest month that IsCompleteMonth accepts, or
// ok=false when no synced month is complete. It shares IsCompleteMonth's known
// limitation.
func (s *TreeService) NewestCompleteMonth(ctx context.Context) (month string, ok bool, err error) {
	periods, err := s.reader.BillingPeriods(ctx)
	if err != nil {
		return "", false, fmt.Errorf("listing billing periods: %w", err)
	}
	for i := len(periods) - 1; i >= 0; i-- { // BillingPeriods is ascending
		reason, err := s.whyIncomplete(ctx, periods[i], periods)
		if err != nil {
			return "", false, err
		}
		if reason == "" {
			return periods[i], true, nil
		}
	}
	return "", false, nil
}

// whyIncomplete is the one complete-month rule behind IsCompleteMonth and
// NewestCompleteMonth: it returns "" for a complete month, else the first failed
// clause. synced is the BillingPeriods list and month is well-formed YYYY-MM, so a
// string comparison orders months.
func (s *TreeService) whyIncomplete(ctx context.Context, month string, synced []string) (string, error) {
	if month >= s.now().UTC().Format("2006-01") {
		return "it is the current UTC month or later", nil
	}
	if !slices.Contains(synced, month) {
		return "it is not synced", nil
	}
	forecast, err := s.reader.MonthForecast(ctx, month)
	if err != nil {
		return "", fmt.Errorf("reading month forecast for %s: %w", month, err)
	}
	if forecast != nil {
		return "it has an in-progress estimate (last synced before it ended)", nil
	}
	return "", nil
}

// Errors of the recorded hierarchy. Both mean the graph must be re-synced; the
// mismatch means it must be wiped first.
var (
	// ErrNoHierarchy: the graph records no hierarchy keys yet.
	ErrNoHierarchy = errors.New("no hierarchy recorded; re-sync (wipe and reload if the hierarchy changed)")
	// ErrHierarchyMismatch: a stored resource's hierarchy does not have one value per
	// recorded key (the graph holds data from another hierarchy).
	ErrHierarchyMismatch = errors.New("stored hierarchy does not match the recorded hierarchy keys")
)

// Errors of a /api/groups level request.
var (
	// ErrNoLevels: the recorded hierarchy has no levels, so there is nothing to group by.
	ErrNoLevels = errors.New("no hierarchy levels configured")
	// ErrUnknownLevel: the requested level is not a recorded hierarchy key.
	ErrUnknownLevel = errors.New("unknown hierarchy level")
)

// UnknownLevelError is the one error every caller (/api/groups, cost_groups,
// cost_tree) returns for a level that is not a recorded key: it wraps ErrUnknownLevel
// and names the level and the valid ones.
func UnknownLevelError(level string, keys []string) error {
	if len(keys) == 0 {
		return fmt.Errorf("%w %q (no hierarchy levels are recorded)", ErrUnknownLevel, level)
	}
	return fmt.Errorf("%w %q (want one of %s)", ErrUnknownLevel, level, strings.Join(keys, ", "))
}

// HierarchyKeys returns the recorded hierarchy keys (the level names between
// environment and resource, root to leaf). It fails with ErrNoHierarchy when no sync
// has recorded them.
func (s *TreeService) HierarchyKeys(ctx context.Context) ([]string, error) {
	keys, found, err := s.reader.HierarchyKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading hierarchy keys: %w", err)
	}
	if !found {
		return nil, ErrNoHierarchy
	}
	return keys, nil
}

// rollupWithKeys reads month's rollup rows and the recorded hierarchy keys, and fails
// when any row's hierarchy does not have exactly one value per key (never padded or
// truncated: that would move money between groups). The error names the resource,
// the expected keys and the fix.
func (s *TreeService) rollupWithKeys(ctx context.Context, month string) ([]model.CostRollupRow, []string, error) {
	keys, err := s.HierarchyKeys(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.reader.CostRollupRows(ctx, month)
	if err != nil {
		return nil, nil, fmt.Errorf("reading cost rollup for %s: %w", month, err)
	}
	for _, r := range rows {
		if len(r.Hierarchy) != len(keys) {
			return nil, nil, fmt.Errorf("%w: resource %s has hierarchy %q, the recorded keys are %q; wipe the graph and re-sync every month",
				ErrHierarchyMismatch, r.ResourceID, r.Hierarchy, keys)
		}
	}
	return rows, keys, nil
}

// Tree returns the nested cost tree for a billing period (YYYY-MM). It fetches the
// raw per-resource rollup and the recorded hierarchy keys, reads each row's stored
// ENVIRONMENT and HIERARCHY verbatim, rolls the amounts up every tier, computes
// each node's percentage of its parent, and asserts conservation (root == Σ rows)
// within one minor unit of ccy, the estate's billing currency.
func (s *TreeService) Tree(ctx context.Context, month string, ccy model.Currency) (model.TreeNode, error) {
	rows, keys, err := s.rollupWithKeys(ctx, month)
	if err != nil {
		return model.TreeNode{}, err
	}

	root := s.buildTree(rows, keys)

	var rowSum float64
	for _, r := range rows {
		rowSum += r.Amount
	}
	drift := root.Amount - rowSum
	if drift < 0 {
		drift = -drift
	}
	if drift > ccy.MinorUnit() {
		return model.TreeNode{}, fmt.Errorf("tree conservation failed for %s: root %s != Σ rows %s (drift %.4f %s)",
			month, model.FormatMoney(root.Amount, ccy), model.FormatMoney(rowSum, ccy), drift, ccy)
	}
	if err := checkMeterConservation(root, ccy); err != nil {
		return model.TreeNode{}, fmt.Errorf("tree for %s: %w", month, err)
	}

	s.logger.Info().
		Str("billing_period", month).
		Int("rows", len(rows)).
		Float64("root_amount", round2(root.Amount)).
		Msg("cost tree built")

	return root, nil
}

// Groups returns the flat amount totals of one hierarchy level for a billing period,
// descending by amount (ties broken by name), each with its percentage of the grand
// total — the /api/groups view. An empty level means the deepest level; the level used
// is returned. It fails with ErrNoLevels when the hierarchy has no levels and
// ErrUnknownLevel when level is not a recorded key.
func (s *TreeService) Groups(ctx context.Context, month, level string) (string, []model.GroupTotal, error) {
	rows, keys, err := s.rollupWithKeys(ctx, month)
	if err != nil {
		return "", nil, err
	}
	if len(keys) == 0 {
		return "", nil, ErrNoLevels
	}
	if level == "" {
		level = keys[len(keys)-1]
	}
	idx := slices.Index(keys, level)
	if idx < 0 {
		return "", nil, UnknownLevelError(level, keys)
	}

	byName := make(map[string]float64)
	var total float64
	for _, r := range rows {
		byName[r.Hierarchy[idx]] += r.Amount
		total += r.Amount
	}

	out := make([]model.GroupTotal, 0, len(byName))
	for name, amount := range byName {
		pct := 0.0
		if total != 0 {
			pct = amount / total * 100
		}
		out = append(out, model.GroupTotal{Name: name, Amount: amount, Pct: pct})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Amount != out[j].Amount {
			return out[i].Amount > out[j].Amount
		}
		return out[i].Name < out[j].Name
	})
	return level, out, nil
}

// CostTrend is the month-over-month amortized cost view served by /api/trend.
// Environments is ordered by amount summed across all months, descending (ties by
// name), so the UI can assign colours and stack order stably. Series holds one entry
// per synced billing period, ascending.
type CostTrend struct {
	Environments []string     `json:"environments"`
	Series       []MonthTrend `json:"series"`
}

// MonthTrend is one billing period's amortized total and its per-environment split.
// Total equals that month's /api/tree root amount (same rows, same summation order).
// The Reservation fields are the part of those amounts on category=reservation
// lines: amortized reservation consumption plus unused reservation (waste). An env
// with no reservation lines is absent from ByEnvironmentReservation.
//
// Estimate is set only for a month still in progress at its last sync: a projected
// full-month figure kept apart from Total, which stays the actual month-to-date.
type MonthTrend struct {
	Month                    string             `json:"month"`
	Total                    float64            `json:"total_amount"`
	ReservationAmount        float64            `json:"reservation_amount"`
	ByEnvironment            map[string]float64 `json:"by_environment"`
	ByEnvironmentReservation map[string]float64 `json:"by_environment_reservation_amount"`
	Estimate                 *MonthEstimate     `json:"estimate,omitempty"`
	// Untracked is the part of Total on deleted and bill-only resources;
	// Purchases is the part on purchases (model.UntrackedPurchase), kept
	// apart. Both are always sent.
	Untracked UntrackedSpend `json:"untracked"`
	Purchases float64        `json:"purchases_amount"`
}

// UntrackedSpend is a month's spend on deleted and bill-only resources. Count is
// distinct resources whose net month amount is non-zero, not cost rows. ByType splits it
// by original_type (model.UntrackedOriginalType), amount descending then type; an id with
// no providers segment is its own "" bucket so Σ ByType equals the totals. ByType is
// never nil.
type UntrackedSpend struct {
	Count  int             `json:"count"`
	Amount float64         `json:"amount"`
	ByType []UntrackedType `json:"by_type"`
}

// UntrackedType is one original_type bucket of UntrackedSpend.
type UntrackedType struct {
	Type   string  `json:"type"`
	Count  int     `json:"count"`
	Amount float64 `json:"amount"`
}

// untrackedOf classifies a rollup row's resource and, when it is untracked, returns
// its original type (first providers segment of the id, "" when it has none).
func untrackedOf(r model.CostRollupRow) (class, originalType string) {
	class = model.ClassifyUntracked(r.ResourceID, r.Type, r.Status)
	if class == "" {
		return "", ""
	}
	return class, model.UntrackedOriginalType(r.ResourceID)
}

// untrackedSpend sums a month's rows on deleted and bill-only resources and returns
// the purchase amount separately. Rows are netted per resource first (a resource has one
// row per category, and credits can cancel charges); only resources whose net amount is
// non-zero are counted and bucketed.
func untrackedSpend(rows []model.CostRollupRow) (out UntrackedSpend, purchases float64) {
	out.ByType = []UntrackedType{}
	type resourceNet struct {
		typ    string
		amount float64
	}
	net := make(map[string]*resourceNet)
	var order []string // row order, so float sums are deterministic
	for _, r := range rows {
		class, typ := untrackedOf(r)
		switch class {
		case "":
			continue
		case model.UntrackedPurchase:
			purchases += r.Amount
			continue
		}
		n := net[r.ResourceID]
		if n == nil {
			n = &resourceNet{typ: typ}
			net[r.ResourceID] = n
			order = append(order, r.ResourceID)
		}
		n.amount += r.Amount
	}
	byType := make(map[string]*UntrackedType)
	for _, id := range order {
		n := net[id]
		if n.amount == 0 {
			continue
		}
		b := byType[n.typ]
		if b == nil {
			b = &UntrackedType{Type: n.typ}
			byType[n.typ] = b
		}
		out.Count++
		out.Amount += n.amount
		b.Count++
		b.Amount += n.amount
	}
	for _, b := range byType {
		out.ByType = append(out.ByType, *b)
	}
	sort.Slice(out.ByType, func(i, j int) bool {
		if out.ByType[i].Amount != out.ByType[j].Amount {
			return out.ByType[i].Amount > out.ByType[j].Amount
		}
		return out.ByType[i].Type < out.ByType[j].Type
	})
	return out, purchases
}

// MonthEstimate is an in-progress month's projected full-month amortized cost.
// Per environment: non-reservation MTD × k + reservation MTD + that env's share of
// pending reservations, where k = (usage rate × days in month) / usage MTD.
// Total is Σ ByEnvironment; Reservation is Σ ByEnvironmentReservation (billed
// reservation amortization plus PendingReservation).
type MonthEstimate struct {
	Total                    float64            `json:"total_amount"`
	ReservationAmount        float64            `json:"reservation_amount"`
	ByEnvironment            map[string]float64 `json:"by_environment"`
	ByEnvironmentReservation map[string]float64 `json:"by_environment_reservation_amount"`
	DataThroughDay           int                `json:"data_through_day"`
	DaysInMonth              int                `json:"days_in_month"`
	UsageRatePerDay          float64            `json:"usage_rate_per_day"`
	PendingReservation       float64            `json:"pending_reservation_amount"`
	// PendingReservationStatus is "ok", or "previous-month-not-synced" when pending
	// reservations could not be evaluated (the estimate then omits them).
	PendingReservationStatus string `json:"pending_reservation_status"`
}

// estimateMonth projects mt to a full month from its sync-time forecast inputs. It
// returns nil when f carries no usable rate (no complete day or no usage).
func estimateMonth(mt MonthTrend, f *model.MonthForecast) *MonthEstimate {
	if f == nil || f.DataThroughDay <= 0 || f.UsageMTD <= 0 {
		return nil
	}
	rate := f.UsageThroughDay / float64(f.DataThroughDay)
	k := rate * float64(f.DaysInMonth) / f.UsageMTD

	est := &MonthEstimate{
		ByEnvironment:            make(map[string]float64),
		ByEnvironmentReservation: make(map[string]float64),
		DataThroughDay:           f.DataThroughDay,
		DaysInMonth:              f.DaysInMonth,
		UsageRatePerDay:          rate,
		PendingReservationStatus: f.PendingStatus,
	}
	for _, p := range f.PendingOrders {
		est.PendingReservation += p.Amount
	}
	for env, total := range mt.ByEnvironment {
		res := mt.ByEnvironmentReservation[env]
		est.ByEnvironment[env] = (total-res)*k + res
		if res != 0 {
			est.ByEnvironmentReservation[env] = res
		}
	}
	for env, pending := range f.PendingByEnvironment {
		est.ByEnvironment[env] += pending
		est.ByEnvironmentReservation[env] += pending
	}
	for env, v := range est.ByEnvironment {
		est.Total += v
		est.ReservationAmount += est.ByEnvironmentReservation[env]
	}
	return est
}

// Trend returns the per-environment amortized amount for every synced billing period.
// It reuses CostRollupRows per month, so each month's total is the Cost tab's root.
// One rollup query per month, sequential; fine for a handful of months,
// add a single cross-month aggregation query if the month count grows large.
func (s *TreeService) Trend(ctx context.Context) (CostTrend, error) {
	periods, err := s.reader.BillingPeriods(ctx)
	if err != nil {
		return CostTrend{}, fmt.Errorf("listing billing periods: %w", err)
	}

	out := CostTrend{Environments: []string{}, Series: make([]MonthTrend, 0, len(periods))}
	envTotals := make(map[string]float64)
	for _, month := range periods {
		rows, err := s.reader.CostRollupRows(ctx, month)
		if err != nil {
			return CostTrend{}, fmt.Errorf("reading cost rollup for %s: %w", month, err)
		}
		mt := MonthTrend{
			Month:                    month,
			ByEnvironment:            make(map[string]float64),
			ByEnvironmentReservation: make(map[string]float64),
		}
		for _, r := range rows {
			mt.Total += r.Amount
			mt.ByEnvironment[r.Environment] += r.Amount
			envTotals[r.Environment] += r.Amount
			if r.Category == model.CategoryReservation {
				mt.ReservationAmount += r.Amount
				mt.ByEnvironmentReservation[r.Environment] += r.Amount
			}
		}
		mt.Untracked, mt.Purchases = untrackedSpend(rows)
		forecast, err := s.reader.MonthForecast(ctx, month)
		if err != nil {
			return CostTrend{}, fmt.Errorf("reading month forecast for %s: %w", month, err)
		}
		if mt.Estimate = estimateMonth(mt, forecast); mt.Estimate != nil {
			for env := range mt.Estimate.ByEnvironment {
				envTotals[env] += 0 // an env only the estimate carries still needs a slot
			}
		}
		out.Series = append(out.Series, mt)
	}

	for env := range envTotals {
		out.Environments = append(out.Environments, env)
	}
	sort.Slice(out.Environments, func(i, j int) bool {
		a, b := out.Environments[i], out.Environments[j]
		if envTotals[a] != envTotals[b] {
			return envTotals[a] > envTotals[b]
		}
		return a < b
	})
	return out, nil
}

// treeBuilder accumulates child nodes by name at one tier, preserving insertion of
// distinct keys while summing amount. It keeps the rollup O(rows) without nested
// scans.
type treeBuilder struct {
	index    map[string]int
	children []*nodeAccum
}

// nodeAccum is a mutable tree node under construction: its amount accumulates as rows
// land, and its own builder accumulates the next tier down. Leaf nodes (resources)
// have a nil sub-builder.
type nodeAccum struct {
	name          string
	level         string
	typ           string
	resourceGroup string
	id            string
	sku           string
	untracked     string
	originalType  string
	amount        float64
	sub           *treeBuilder
	lines         []model.RollupLine // category leaves only: source of the meter children
}

func newTreeBuilder() *treeBuilder {
	return &treeBuilder{index: make(map[string]int)}
}

// upsert returns the accumulator for key at this tier, creating it from proto (with a
// fresh sub-builder unless leaf) on first sight, and adds amount to its running total.
// proto's descriptive fields are taken only on first creation. Aggregate and category
// tiers key by name; the resource tier keys by resource_id.
func (b *treeBuilder) upsert(key string, proto nodeAccum, leaf bool, amount float64) *nodeAccum {
	if i, ok := b.index[key]; ok {
		b.children[i].amount += amount
		return b.children[i]
	}
	n := &proto
	n.amount = amount
	if !leaf {
		n.sub = newTreeBuilder()
	}
	b.index[key] = len(b.children)
	b.children = append(b.children, n)
	return n
}

// buildTree rolls the raw rows up every tier and finalizes the immutable TreeNode
// (sorted children, percentages). The root amount is the sum of all rows. keys are the
// hierarchy level names: a row's Hierarchy has one value per key (rollupWithKeys
// checked it), and each hierarchy node's Level is its key.
// Each row is one (resource, category): a resource with N categories contributes N
// rows, so the resource node accumulates each category's amount (resource amount = Σ its
// category children) while each category leaf holds its own row amount. Every row adds
// its amount exactly once to the single path env→levels…→resource→category, so root ==
// Σ rows holds.
//
// Meter level: when every actual line of the month carries its meter
// lists, each category leaf gets meter children built from its lines (meterChildren);
// otherwise the month was synced before meter lists were recorded, no category gets children, and the root says
// MeterDetailNotSynced. Amortized lines never decide this: they have no meter lists in
// any month.
func (s *TreeService) buildTree(rows []model.CostRollupRow, keys []string) model.TreeNode {
	rootBuilder := newTreeBuilder()
	var rootAmount float64
	meterDetail := model.MeterDetailSynced

	for _, r := range rows {
		for _, l := range r.Lines {
			if l.Metric == model.MetricActual && len(l.Meters) == 0 {
				meterDetail = model.MeterDetailNotSynced
			}
		}
	}

	for _, r := range rows {
		rootAmount += r.Amount
		env := r.Environment

		node := rootBuilder.upsert(env, nodeAccum{name: env, level: model.LevelEnvironment}, false, r.Amount)
		for i, key := range keys {
			value := r.Hierarchy[i]
			node = node.sub.upsert(value, nodeAccum{name: value, level: key}, false, r.Amount)
		}
		untracked, originalType := untrackedOf(r)
		resNode := node.sub.upsert(r.ResourceID, nodeAccum{
			name: r.ResourceName, level: model.LevelResource, typ: r.Type,
			resourceGroup: r.ResourceGroup, id: r.ResourceID, sku: r.SKU,
			untracked: untracked, originalType: originalType,
		}, false, r.Amount)
		catNode := resNode.sub.upsert(r.Category, nodeAccum{name: r.Category, level: model.LevelCategory}, true, r.Amount)
		if meterDetail == model.MeterDetailSynced {
			catNode.lines = append(catNode.lines, r.Lines...)
		}
	}

	root := model.TreeNode{
		Name:        model.TenantName,
		Level:       model.LevelTenant,
		Amount:      rootAmount,
		PctOfParent: 0,
		MeterDetail: meterDetail,
		Children:    finalizeChildren(rootBuilder, rootAmount),
	}
	return root
}

// meterKey identifies one meter child within a category leaf.
type meterKey struct{ kind, sub, name string }

// meterChildren builds a category leaf's meter nodes from its lines, summing unrounded
// amounts by (sub-category, meter) across lines. An amortized line has no meter: it
// adds to one MeterKindReservation child per SKU, labelled "Reservation · <sku>". An
// empty meter name is labelled MeterLabelNoMeter. A name that occurs under more than
// one sub-category in the leaf is prefixed "<sub-category> · " so names stay unique;
// the entry with an empty sub-category keeps the bare name.
// 0 meters are kept; sortTreeNodes ranks by amount desc, then name.
func meterChildren(lines []model.RollupLine, parentAmount float64) []model.TreeNode {
	sums := make(map[meterKey]float64)
	var order []meterKey
	add := func(k meterKey, amount float64) {
		if _, ok := sums[k]; !ok {
			order = append(order, k)
		}
		sums[k] += amount
	}
	for _, l := range lines {
		if l.Metric != model.MetricActual {
			add(meterKey{kind: model.MeterKindReservation, name: reservationLabel(l.SKU)}, l.Amount)
			continue
		}
		for _, m := range l.Meters {
			k := meterKey{kind: model.MeterKindMeter, sub: m.SubCategory, name: m.Name}
			if m.Name == "" {
				k.kind, k.name = model.MeterKindNoMeter, model.MeterLabelNoMeter
			}
			add(k, m.Amount)
		}
	}

	subsByName := make(map[string]int)
	for _, k := range order {
		if k.kind != model.MeterKindReservation {
			subsByName[k.name]++
		}
	}

	out := make([]model.TreeNode, 0, len(order))
	for _, k := range order {
		name := k.name
		if k.kind != model.MeterKindReservation && subsByName[k.name] > 1 && k.sub != "" {
			name = k.sub + " · " + k.name
		}
		pct := 0.0
		if parentAmount != 0 {
			pct = sums[k] / parentAmount * 100
		}
		raw := ""
		if k.kind == model.MeterKindMeter {
			raw = k.name
		}
		out = append(out, model.TreeNode{
			Name: name, Level: model.LevelMeter, Amount: sums[k], PctOfParent: pct,
			Kind: k.kind, SubCategory: k.sub, Meter: raw,
		})
	}
	sortTreeNodes(out)
	return out
}

// reservationLabel labels amortized reservation cost by its SKU. A consumer fed by
// more than one order carries no SKU (amortize.go), hence the fallback.
func reservationLabel(sku string) string {
	if sku == "" {
		return "Reservation · (no single SKU)"
	}
	return "Reservation · " + sku
}

// checkMeterConservation walks the tree and fails when a category's meter children do
// not sum to the category within one minor unit of ccy.
func checkMeterConservation(n model.TreeNode, ccy model.Currency) error {
	if n.Level == model.LevelCategory && len(n.Children) > 0 {
		var sum float64
		for _, c := range n.Children {
			sum += c.Amount
		}
		if !(math.Abs(sum-n.Amount) <= ccy.MinorUnit()) {
			return fmt.Errorf("meter conservation failed for category %q: Σ meters %.4f != %.4f %s", n.Name, sum, n.Amount, ccy)
		}
		return nil
	}
	for _, c := range n.Children {
		if err := checkMeterConservation(c, ccy); err != nil {
			return err
		}
	}
	return nil
}

// finalizeChildren converts a builder's accumulated nodes into immutable
// TreeNodes: each child's PctOfParent is its share of parent, its own children
// are finalized recursively, and the slice is sorted deterministically.
func finalizeChildren(b *treeBuilder, parentAmount float64) []model.TreeNode {
	if b == nil || len(b.children) == 0 {
		return nil
	}
	out := make([]model.TreeNode, 0, len(b.children))
	for _, c := range b.children {
		pct := 0.0
		if parentAmount != 0 {
			pct = c.amount / parentAmount * 100
		}
		children := finalizeChildren(c.sub, c.amount)
		if len(c.lines) > 0 {
			children = meterChildren(c.lines, c.amount)
		}
		out = append(out, model.TreeNode{
			Name:          c.name,
			Level:         c.level,
			Amount:        c.amount,
			PctOfParent:   pct,
			Type:          c.typ,
			ResourceGroup: c.resourceGroup,
			ID:            c.id,
			SKU:           c.sku,
			Untracked:     c.untracked,
			OriginalType:  c.originalType,
			Children:      children,
		})
	}
	sortTreeNodes(out)
	return out
}

// sortTreeNodes orders nodes descending by amount, ties broken by name ascending, then
// by ID ascending. Only resource nodes carry an ID; it orders same-name, same-amount
// resources deterministically.
func sortTreeNodes(nodes []model.TreeNode) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Amount != nodes[j].Amount {
			return nodes[i].Amount > nodes[j].Amount
		}
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].ID < nodes[j].ID
	})
}
