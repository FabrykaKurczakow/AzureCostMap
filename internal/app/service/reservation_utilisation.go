package service

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// writeReservationUtilisation persists one :ReservationUtilisation per order with a
// positive purchase for billingPeriod, but only when the month is complete as of
// run.Timestamp: an in-progress month's split is month-to-date and writes nothing.
// Rows are stamped ccy, the estate's billing currency.
func (s *SyncService) writeReservationUtilisation(ctx context.Context, run model.SyncRun, billingPeriod string, perOrder []model.OrderConservation, usages []model.ReservationUsage, ccy model.Currency, logger zerolog.Logger) error {
	complete, err := monthComplete(billingPeriod, run.Timestamp)
	if err != nil {
		return err
	}
	if !complete {
		logger.Info().Str("billing_period", billingPeriod).
			Msg("reservation utilisation not written: month is not complete")
		return nil
	}
	rows, skipped := model.BuildReservationUtilisation(billingPeriod, perOrder, usages, ccy)
	if len(skipped) > 0 {
		logger.Info().Str("billing_period", billingPeriod).Int("skipped", len(skipped)).Strs("order_ids", skipped).
			Msg("reservation utilisation: orders with no positive net purchase this month skipped")
	}
	if err := s.utilisation.UpsertReservationUtilisation(ctx, billingPeriod, rows); err != nil {
		return fmt.Errorf("writing reservation utilisation for %s: %w", billingPeriod, err)
	}
	logger.Info().Str("billing_period", billingPeriod).Int("orders", len(rows)).
		Msg("reservation utilisation upserted")
	return nil
}

// monthComplete reports whether month (YYYY-MM) ended before now's UTC month began.
// Pure (now is passed in — the caller supplies run.Timestamp), like recLookbackMonth.
func monthComplete(month string, now time.Time) (bool, error) {
	m, err := time.Parse("2006-01", month)
	if err != nil {
		return false, fmt.Errorf("parsing billing period %q: %w", month, err)
	}
	now = now.UTC()
	return m.Before(time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)), nil
}
