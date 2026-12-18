package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

type fakeUtilisationReader struct {
	rows []model.ReservationUtilisation
	err  error
}

func (f fakeUtilisationReader) AllReservationUtilisation(_ context.Context) ([]model.ReservationUtilisation, error) {
	return f.rows, f.err
}

func newUtilisationService(trees *fakeTreeReader, reader fakeUtilisationReader, now time.Time) *ReservationUtilisationService {
	svc := NewReservationUtilisationService(trees, reader, zerolog.Nop())
	svc.now = func() time.Time { return now }
	return svc
}

func TestReservationUtilisationService_Utilisation(t *testing.T) {
	t.Parallel()

	t.Run("groups the reader's rows", func(t *testing.T) {
		t.Parallel()
		svc := newUtilisationService(&fakeTreeReader{}, fakeUtilisationReader{rows: []model.ReservationUtilisation{
			{OrderID: "ord-b", BillingPeriod: "2026-11", SKU: "A"},
			{OrderID: "ord-a", BillingPeriod: "2026-11", SKU: "B"},
			{OrderID: "ord-b", BillingPeriod: "2026-10", SKU: "A"},
		}}, fixedNow)
		got, err := svc.Utilisation(context.Background())
		if err != nil {
			t.Fatalf("Utilisation: %v", err)
		}
		o := got.Orders
		if len(o) != 2 || o[0].OrderID != "ord-b" || len(o[0].Months) != 2 || o[1].OrderID != "ord-a" {
			t.Fatalf("Orders = %+v, want ord-b (2 months) then ord-a", o)
		}
	})

	// The summary month is TreeService.NewestCompleteMonth on the injected clock; its
	// rows are summed, other months' rows are not.
	t.Run("summary is the newest complete month, with a month boundary", func(t *testing.T) {
		t.Parallel()
		rows := []model.ReservationUtilisation{
			{OrderID: "o1", BillingPeriod: "2026-10", Purchase: 64, Used: 32, Waste: 32, Currency: "EUR"},
			{OrderID: "o1", BillingPeriod: "2026-11", Purchase: 8, Used: 6, Waste: 2, Currency: "EUR"},
			{OrderID: "o2", BillingPeriod: "2026-11", Purchase: 4, Used: 4, Waste: 0, Currency: "EUR"},
		}
		trees := &fakeTreeReader{periods: []string{"2026-10", "2026-11"}}
		cases := []struct {
			name      string
			now       time.Time
			wantMonth string
			wantOrder int
			wantPurch float64
		}{
			// Last second of November: 2026-11 is the current UTC month, so 2026-10 is newest complete.
			{"last second of November", time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), "2026-10", 1, 64},
			// First second of December: 2026-11 is complete.
			{"first second of December", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "2026-11", 2, 12},
		}
		for _, tc := range cases {
			got, err := newUtilisationService(trees, fakeUtilisationReader{rows: rows}, tc.now).Utilisation(context.Background())
			if err != nil {
				t.Fatalf("%s: Utilisation: %v", tc.name, err)
			}
			s := got.Summary
			if s == nil || s.BillingPeriod != tc.wantMonth || len(s.ByCurrency) != 1 ||
				s.ByCurrency[0].Orders != tc.wantOrder || s.ByCurrency[0].Purchase != tc.wantPurch {
				t.Fatalf("%s: Summary = %+v, want %s with %d orders, purchase %v", tc.name, s, tc.wantMonth, tc.wantOrder, tc.wantPurch)
			}
		}
	})

	t.Run("no summary when the newest complete month has no rows or none is complete", func(t *testing.T) {
		t.Parallel()
		rows := []model.ReservationUtilisation{
			{OrderID: "o1", BillingPeriod: "2026-10", Purchase: 64, Used: 32, Waste: 32, Currency: "EUR"},
		}
		for name, trees := range map[string]*fakeTreeReader{
			"newest complete month 2026-11 has no rows": {periods: []string{"2026-10", "2026-11"}},
			"no synced month": {},
		} {
			got, err := newUtilisationService(trees, fakeUtilisationReader{rows: rows}, fixedNow).Utilisation(context.Background())
			if err != nil {
				t.Fatalf("%s: Utilisation: %v", name, err)
			}
			if got.Summary != nil {
				t.Fatalf("%s: Summary = %+v, want nil (no fallback to an older month)", name, got.Summary)
			}
			if len(got.Orders) != 1 {
				t.Fatalf("%s: Orders = %+v, want the one order still served", name, got.Orders)
			}
		}
	})

	t.Run("wraps a read error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		_, err := newUtilisationService(&fakeTreeReader{}, fakeUtilisationReader{err: boom}, fixedNow).Utilisation(context.Background())
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want wrapping boom", err)
		}
	})

	t.Run("wraps a complete-month error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("periods down")
		_, err := newUtilisationService(&fakeTreeReader{err: boom}, fakeUtilisationReader{}, fixedNow).Utilisation(context.Background())
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want wrapping periods down", err)
		}
	})
}
