package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// ReservationWasteService turns the per-order amortization conservation (computed
// by the amortization pass) into one :Recommendation per order whose purchase went to waste.
// It is a pure transform over data passed to Build — it holds no outbound port and
// makes no Azure call, mirroring UnderReservedService (constructor injection, no
// global state). The waste amount is taken straight from OrderConservation.Waste;
// nothing is recomputed.
type ReservationWasteService struct {
	estate    model.Currency
	lowUsePct float64
	logger    zerolog.Logger
}

// NewReservationWasteService builds a ReservationWasteService from the estate's
// billing currency (the currency of the amortized purchases; required — Build fails
// on an invalid one), the low-use threshold (recommendations.reservation_low_use_pct,
// used verbatim) and a logger.
func NewReservationWasteService(estate model.Currency, lowUsePct float64, logger zerolog.Logger) *ReservationWasteService {
	return &ReservationWasteService{
		estate:    estate,
		lowUsePct: lowUsePct,
		logger:    logger,
	}
}

// reservationWasteDetail is the per-finding detail_json payload. Marshaled (never
// string-concatenated) so the JSON is always well-formed. LowUse is util_pct <
// the low-use threshold (equal is not low use); always sent.
type reservationWasteDetail struct {
	OrderID  string  `json:"order_id"`
	SKU      string  `json:"sku"`
	UtilPct  float64 `json:"util_pct"`
	Purchase float64 `json:"purchase_amount"`
	Waste    float64 `json:"waste_amount"`
	LowUse   bool    `json:"low_use"`
}

// Build emits one reservation-waste :Recommendation per order with positive waste
// amount. Orders are processed in sorted order-id order for determinism. An order
// with no positive waste emits nothing. An order with positive waste but no home
// subscription is an unplaceable finding and aborts (the doctrine target id needs a
// subscription to file under). The savings is OrderConservation.Waste verbatim.
// lookback is the billing month perOrder was amortized over; it is stored on each
// finding and is not part of the key.
//
// ctx is accepted as the first parameter per the rules and checked for cancellation
// even though Build itself does no I/O.
//
// It also returns the reservation-waste coverage record: examined = the
// orders with a purchase in the period (non-zero Purchase; an order with usage but no
// purchase amount carries nothing to waste and is not examined) or with positive waste;
// flagged = an order with positive waste, not flagged = the rest. No skip reasons.
func (s *ReservationWasteService) Build(ctx context.Context, run model.SyncRun, lookback string, perOrder []model.OrderConservation) ([]model.Recommendation, model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, model.Coverage{}, fmt.Errorf("context cancelled: %w", err)
	}
	ccy, err := model.ParseCurrency(string(s.estate))
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("reservation-waste estate currency: %w", err)
	}

	sorted := make([]model.OrderConservation, len(perOrder))
	copy(sorted, perOrder)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].OrderID < sorted[j].OrderID })

	recs := make([]model.Recommendation, 0, len(sorted))
	tally := model.NewCoverageTally(model.CheckReservationWaste)
	examined := 0
	for _, oc := range sorted {
		// An order with waste is examined even without purchase amount (unreachable from
		// Amortize, which zeroes such waste, but Build is public).
		if oc.Purchase != 0 || oc.Waste > 0 {
			examined++
		}
		if oc.Waste <= 0 {
			if oc.Purchase != 0 {
				tally.Pass()
			}
			continue
		}
		if oc.SubscriptionID == "" {
			return nil, model.Coverage{}, fmt.Errorf("reservation-waste finding for order %s has waste %s but no home subscription; refusing to file an unplaceable finding", oc.OrderID, model.FormatMoney(oc.Waste, ccy))
		}

		target, err := model.ReservationWasteTargetID(oc.SubscriptionID, oc.OrderID)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("building reservation-waste target for order %s: %w", oc.OrderID, err)
		}
		key := model.RecommendationKey(model.KindReservationWaste, target)
		money := model.NewMoney(oc.Waste, ccy)

		detailBytes, err := json.Marshal(reservationWasteDetail{
			OrderID:  model.ShortOrderID(oc.OrderID),
			SKU:      oc.SKU,
			UtilPct:  oc.Util * 100,
			Purchase: oc.Purchase,
			Waste:    oc.Waste,
			// Compared as fractions: Util is Azure's pct/100, so a threshold equal to that
			// pct divides to the same float, while Util*100 can land just below it (e.g. 57).
			LowUse: oc.Util < s.lowUsePct/100,
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling reservation-waste detail for %s: %w", target, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              key,
			Kind:             model.KindReservationWaste,
			TargetResourceID: target,
			Savings:          money.Amount(),
			Currency:         string(money.Currency()),
			Source:           model.SourceGraph,
			AsOfRun:          run.ID,
			Lookback:         lookback,
			DetailJSON:       string(detailBytes),
		})
	}

	return recs, tally.Coverage(examined), nil
}
