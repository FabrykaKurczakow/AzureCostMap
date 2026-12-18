package service

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ReservationUtilisationService serves stored per-month reservation utilisation
// grouped by order, plus the newest complete month's summary
// (GET /api/reservations/utilisation).
type ReservationUtilisationService struct {
	tree   *TreeService // the complete-month rule
	reader port.ReservationUtilisationReader
	now    func() time.Time // tests replace it; tree reads the same clock
}

// UtilisationReport is every order's utilisation by month and the summary of the
// newest complete month; Summary is nil when there is no complete month or it has
// no utilisation rows.
type UtilisationReport struct {
	Orders  []model.OrderUtilisation
	Summary *model.UtilisationSummary
}

// NewReservationUtilisationService builds a ReservationUtilisationService from the
// tree read port (for the complete-month rule) and the utilisation read port.
func NewReservationUtilisationService(trees port.TreeReader, reader port.ReservationUtilisationReader, logger zerolog.Logger) *ReservationUtilisationService {
	s := &ReservationUtilisationService{tree: NewTreeService(trees, logger), reader: reader, now: time.Now}
	s.tree.now = func() time.Time { return s.now() }
	return s
}

// Utilisation returns every order's utilisation, grouped and sorted by
// model.GroupUtilisationByOrder (empty, non-nil when nothing is stored), and the
// summary of the newest complete month (TreeService.NewestCompleteMonth on the
// injected clock) over all its orders, including those without a waste finding.
func (s *ReservationUtilisationService) Utilisation(ctx context.Context) (UtilisationReport, error) {
	month, ok, err := s.tree.NewestCompleteMonth(ctx)
	if err != nil {
		return UtilisationReport{}, fmt.Errorf("finding the newest complete month: %w", err)
	}
	rows, err := s.reader.AllReservationUtilisation(ctx)
	if err != nil {
		return UtilisationReport{}, fmt.Errorf("reading reservation utilisation: %w", err)
	}
	report := UtilisationReport{Orders: model.GroupUtilisationByOrder(rows)}
	if ok {
		if report.Summary, err = model.SummariseUtilisation(rows, month); err != nil {
			return UtilisationReport{}, fmt.Errorf("summarising reservation utilisation for %s: %w", month, err)
		}
	}
	return report, nil
}
