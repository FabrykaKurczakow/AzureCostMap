package service

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// OracleData is the inbound-facing view of the parsed Excel oracle the reconcile
// service consumes. It is defined here so the application core depends only on
// this interface, not on the excel adapter (hexagonal: app must not import an
// adapter). The excel *OracleResult satisfies it structurally at the composition
// root.
type OracleData interface {
	// Currency returns the billing currency every oracle row is in.
	Currency() model.Currency
	// PerSubTotals returns the oracle amount per subscription (lowercased GUID),
	// across all charge types, for the reconcilable (non-blank) subscriptions.
	PerSubTotals() map[string]float64
	// Reconcilable returns the Σ of the per-subscription buckets — the portion
	// that must tie to the graph.
	Reconcilable() float64
	// Gap returns the M365 / tenant-level bucket (not REST-extractable per
	// resource); an explained gap, never a failure.
	Gap() float64
	// Grand returns Reconcilable + Gap (the full export total).
	Grand() float64
	// DisplayName returns the subscriptionName carried for a subscription id.
	DisplayName(subID string) string
}

// ActualCostReader is the outbound read the reconcile service needs: the
// per-subscription actual cost from the graph for a period, and the estate's billing
// currency. The neo4j *Store satisfies it.
type ActualCostReader interface {
	SumActualCostBySubscription(ctx context.Context, billingPeriod string) (bySub map[string]float64, total float64, err error)
	BillingCurrency(ctx context.Context) (c model.Currency, found bool, err error)
}

// ReconcileService ties the graph's per-subscription actual cost against the
// Excel oracle for a billing period and prints an aligned report. It fails loud
// when the oracle is in another currency than the estate, or when the reconcilable
// (per-subscription) portion drifts from the graph; the M365 / tenant gap is always
// reported as expected, never a failure.
type ReconcileService struct {
	store  ActualCostReader
	logger zerolog.Logger
}

// NewReconcileService builds a ReconcileService over the per-subscription cost
// reader. The acceptance tolerance is reconcileTolerance of the estate currency.
func NewReconcileService(store ActualCostReader, logger zerolog.Logger) *ReconcileService {
	return &ReconcileService{store: store, logger: logger}
}

// reconcileLine is one per-subscription comparison row of the report.
type reconcileLine struct {
	subID       string
	name        string
	excelAmount float64
	graphAmount float64
}

// drift returns the absolute Excel-vs-graph drift for the line.
func (l reconcileLine) drift() float64 {
	d := l.excelAmount - l.graphAmount
	if d < 0 {
		return -d
	}
	return d
}

// gateLines fails the reconcile when any per-subscription line drifts beyond
// reconcileTolerance(ccy). Offsetting per-sub drifts (one sub +N, another -N) net to
// zero in the aggregate check, so each subscription is gated on its own. The graph
// blank-subscription ("") bucket is gated too: misrouted real-sub cost that landed
// there MUST surface as its own failing line. The oracle M365 gap is a separate
// report row, never a reconcileLine, and is never gated here. Offenders are reported
// in the worst-drift-first order buildLines already produced.
func gateLines(lines []reconcileLine, billingPeriod string, ccy model.Currency) error {
	tol := reconcileTolerance(ccy)
	var parts []string
	for _, l := range lines {
		if l.drift() <= tol {
			continue
		}
		token := l.subID
		if token == "" {
			token = "blank-subscription"
		}
		parts = append(parts, fmt.Sprintf("%s drift %s", token, model.FormatMoney(l.drift(), ccy)))
	}
	if len(parts) == 0 {
		return nil
	}
	return fmt.Errorf("per-subscription reconcile failed for %s: %d subscription(s) drift beyond %s tolerance: %s",
		billingPeriod, len(parts), model.FormatMoney(tol, ccy), strings.Join(parts, "; "))
}

// Reconcile fetches the graph's per-subscription actual cost for billingPeriod,
// joins it against the oracle on the subscription GUID, prints an aligned report
// to stdout, and returns an error when the estate has no recorded billing currency,
// when the oracle's currency differs from it, or when the reconcilable portion
// (oracle minus the M365 gap) drifts from the graph total beyond tolerance. The gap
// line is always reported as expected and never causes a failure.
func (s *ReconcileService) Reconcile(ctx context.Context, billingPeriod string, oracle OracleData) error {
	ccy, found, err := s.store.BillingCurrency(ctx)
	if err != nil {
		return fmt.Errorf("reading billing currency: %w", err)
	}
	if !found {
		return fmt.Errorf("no billing currency recorded: run sync --month YYYY-MM: %w", model.ErrNoCurrency)
	}
	if oracle.Currency() != ccy {
		return fmt.Errorf("reconcile %s: the Excel export is in %s but the graph records billing currency %s: %w",
			billingPeriod, oracle.Currency(), ccy, model.ErrCurrencyMismatch)
	}

	graphBySub, graphTotal, err := s.store.SumActualCostBySubscription(ctx, billingPeriod)
	if err != nil {
		return fmt.Errorf("reading per-subscription actual cost for %s: %w", billingPeriod, err)
	}

	excelBySub := oracle.PerSubTotals()
	lines := buildLines(excelBySub, graphBySub, oracle)

	gap := oracle.Gap()
	reconcilable := oracle.Reconcilable()

	if err := s.printReport(billingPeriod, ccy, lines, graphTotal, reconcilable, gap, oracle.Grand()); err != nil {
		return err
	}

	if err := gateLines(lines, billingPeriod, ccy); err != nil {
		return err
	}

	drift := reconcilable - graphTotal
	if drift < 0 {
		drift = -drift
	}
	s.logger.Info().
		Str("billing_period", billingPeriod).
		Str("currency", string(ccy)).
		Float64("excel_reconcilable_amount", round2(reconcilable)).
		Float64("graph_amount", round2(graphTotal)).
		Float64("gap_amount", round2(gap)).
		Float64("drift_amount", round2(drift)).
		Msg("reconcile: reconcilable portion vs graph")

	if tol := reconcileTolerance(ccy); drift > tol {
		return fmt.Errorf("reconcile failed for %s: reconcilable Excel total %s differs from graph total %s by %s (> %s tolerance); the %s M365 gap is excluded and expected",
			billingPeriod, model.FormatMoney(reconcilable, ccy), model.FormatMoney(graphTotal, ccy),
			model.FormatMoney(drift, ccy), model.FormatMoney(tol, ccy), model.FormatMoney(gap, ccy))
	}
	return nil
}

// buildLines joins the oracle and graph per-subscription totals over the UNION of
// their subscription ids, attaching display names. The graph's blank-sub bucket
// (if any) is included and labeled so an unexpected blank-sub amount is visible.
func buildLines(excelBySub, graphBySub map[string]float64, oracle OracleData) []reconcileLine {
	ids := make(map[string]struct{}, len(excelBySub)+len(graphBySub))
	for id := range excelBySub {
		ids[id] = struct{}{}
	}
	for id := range graphBySub {
		ids[id] = struct{}{}
	}

	lines := make([]reconcileLine, 0, len(ids))
	for id := range ids {
		name := oracle.DisplayName(id)
		if id == "" {
			name = "(graph blank-subscription bucket)"
		}
		lines = append(lines, reconcileLine{
			subID:       id,
			name:        name,
			excelAmount: excelBySub[id],
			graphAmount: graphBySub[id],
		})
	}
	// Largest drift first so a mismatch is at the top of the report.
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].drift() != lines[j].drift() {
			return lines[i].drift() > lines[j].drift()
		}
		return lines[i].subID < lines[j].subID
	})
	return lines
}

// printReport writes the aligned reconciliation report to stdout via tabwriter, with
// the amounts in ccy at its minor-unit decimals.
func (s *ReconcileService) printReport(billingPeriod string, ccy model.Currency, lines []reconcileLine, graphTotal, reconcilable, gap, grand float64) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	amount := func(v float64) string {
		return strconv.FormatFloat(model.RoundMinor(v, ccy), 'f', ccy.MinorUnits(), 64)
	}

	if _, err := fmt.Fprintf(w, "\nreconcile %s\n", billingPeriod); err != nil {
		return fmt.Errorf("writing report header: %w", err)
	}
	if _, err := fmt.Fprintf(w, "SUBSCRIPTION\tEXCEL %[1]s\tGRAPH %[1]s\tDRIFT %[1]s\n", ccy); err != nil {
		return fmt.Errorf("writing report columns: %w", err)
	}
	if _, err := fmt.Fprintln(w, "------------\t---------\t---------\t---------"); err != nil {
		return fmt.Errorf("writing report separator: %w", err)
	}
	for _, l := range lines {
		label := l.subID
		if l.name != "" {
			label = l.name + " (" + l.subID + ")"
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", label, amount(l.excelAmount), amount(l.graphAmount), amount(l.drift())); err != nil {
			return fmt.Errorf("writing report line: %w", err)
		}
	}
	if _, err := fmt.Fprintln(w, "------------\t---------\t---------\t---------"); err != nil {
		return fmt.Errorf("writing report separator: %w", err)
	}
	if _, err := fmt.Fprintf(w, "M365 gap (tenant-level / not-REST-extractable)\t%s\t-\texpected\n", amount(gap)); err != nil {
		return fmt.Errorf("writing report gap line: %w", err)
	}
	if _, err := fmt.Fprintf(w, "RECONCILABLE\t%s\t%s\t%s\n", amount(reconcilable), amount(graphTotal), amount(absSub(reconcilable, graphTotal))); err != nil {
		return fmt.Errorf("writing report reconcilable line: %w", err)
	}
	if _, err := fmt.Fprintf(w, "GRAND (Excel vs graph+gap)\t%s\t%s\t%s\n", amount(grand), amount(graphTotal+gap), amount(absSub(grand, graphTotal+gap))); err != nil {
		return fmt.Errorf("writing report grand line: %w", err)
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("flushing report: %w", err)
	}
	return nil
}

// absSub returns |a - b|.
func absSub(a, b float64) float64 {
	d := a - b
	if d < 0 {
		return -d
	}
	return d
}
