package http

import (
	"context"
	"net/http"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// UtilisationProvider is the inbound port behind /api/reservations/utilisation. The
// app's ReservationUtilisationService satisfies it; handler tests substitute a fake.
type UtilisationProvider interface {
	Utilisation(ctx context.Context) (service.UtilisationReport, error)
}

// utilisationEnvelope is the wire shape of GET /api/reservations/utilisation. Orders
// is [] (never null) when nothing is stored. Summary is absent when there is no
// complete month or the newest complete month has no utilisation rows.
type utilisationEnvelope struct {
	BillingCurrency string                  `json:"billing_currency"`
	Orders          []orderUtilisationJSON  `json:"orders"`
	Summary         *utilisationSummaryJSON `json:"summary,omitempty"`
}

// orderUtilisationJSON is one reservation order: order_id is the full lowercased
// order GUID, short_id its first 8 characters (model.ShortOrderID); sku and currency
// are the newest month's. Months ascend by billing_period and list only months the
// order was held; a month the order wasn't held is absent.
type orderUtilisationJSON struct {
	OrderID  string                 `json:"order_id"`
	ShortID  string                 `json:"short_id"`
	SKU      string                 `json:"sku"`
	Currency string                 `json:"currency"`
	Months   []utilisationMonthJSON `json:"months"`
}

// utilisationMonthJSON is one order's complete month: purchase_amount (net of refunds) =
// used_amount + waste_amount; util_pct = used/purchase·100, unrounded.
type utilisationMonthJSON struct {
	BillingPeriod string  `json:"billing_period"`
	Purchase      float64 `json:"purchase_amount"`
	Used          float64 `json:"used_amount"`
	Waste         float64 `json:"waste_amount"`
	UtilPct       float64 `json:"util_pct"`
}

// utilisationSummaryJSON is the newest complete month's reservations, all orders
// (with or without a waste finding), one entry per currency sorted by currency;
// by_currency is never empty.
type utilisationSummaryJSON struct {
	BillingPeriod string                    `json:"billing_period"`
	ByCurrency    []currencyUtilisationJSON `json:"by_currency"`
}

// currencyUtilisationJSON is one currency's totals: orders is the order count;
// util_pct = Σused_amount/Σpurchase_amount·100, unrounded.
type currencyUtilisationJSON struct {
	Currency string  `json:"currency"`
	Orders   int     `json:"orders"`
	Purchase float64 `json:"purchase_amount"`
	Used     float64 `json:"used_amount"`
	Waste    float64 `json:"waste_amount"`
	UtilPct  float64 `json:"util_pct"`
}

// handleReservationUtilisation serves GET /api/reservations/utilisation: every
// stored order's utilisation by month, orders sorted by sku then order id, plus the
// newest complete month's summary. No recorded billing currency is a 404, a service
// error a 500.
func (h *Handler) handleReservationUtilisation(w http.ResponseWriter, r *http.Request) {
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	report, err := h.utilisation.Utilisation(r.Context())
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "reading reservation utilisation", err)
		return
	}
	h.writeJSON(w, http.StatusOK, toUtilisationEnvelope(report, ccy))
}

// toUtilisationEnvelope maps the report to the wire shape.
func toUtilisationEnvelope(report service.UtilisationReport, ccy model.Currency) utilisationEnvelope {
	out := make([]orderUtilisationJSON, 0, len(report.Orders))
	for _, o := range report.Orders {
		months := make([]utilisationMonthJSON, 0, len(o.Months))
		for _, m := range o.Months {
			months = append(months, utilisationMonthJSON{
				BillingPeriod: m.BillingPeriod,
				Purchase:      m.Purchase,
				Used:          m.Used,
				Waste:         m.Waste,
				UtilPct:       m.UtilPct,
			})
		}
		out = append(out, orderUtilisationJSON{
			OrderID: o.OrderID, ShortID: o.ShortID, SKU: o.SKU, Currency: o.Currency, Months: months,
		})
	}
	return utilisationEnvelope{BillingCurrency: string(ccy), Orders: out, Summary: toUtilisationSummaryJSON(report.Summary)}
}

// toUtilisationSummaryJSON maps the summary; nil stays nil (field omitted).
func toUtilisationSummaryJSON(s *model.UtilisationSummary) *utilisationSummaryJSON {
	if s == nil {
		return nil
	}
	by := make([]currencyUtilisationJSON, 0, len(s.ByCurrency))
	for _, c := range s.ByCurrency {
		by = append(by, currencyUtilisationJSON{
			Currency: c.Currency, Orders: c.Orders, Purchase: c.Purchase,
			Used: c.Used, Waste: c.Waste, UtilPct: c.UtilPct,
		})
	}
	return &utilisationSummaryJSON{BillingPeriod: s.BillingPeriod, ByCurrency: by}
}
