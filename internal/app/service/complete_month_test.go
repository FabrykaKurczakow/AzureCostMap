package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fixedNow is the clock every complete-month test runs at unless it says otherwise:
// mid-December 2026 UTC, so 2026-12 is the current UTC month.
var fixedNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func newCompleteMonthService(reader *fakeTreeReader, now time.Time) *TreeService {
	svc := NewTreeService(reader, zerolog.Nop())
	svc.now = func() time.Time { return now }
	return svc
}

func TestIsCompleteMonth(t *testing.T) {
	estimate := &model.MonthForecast{BillingPeriod: "2026-11", DataThroughDay: 20, DaysInMonth: 30}
	reader := &fakeTreeReader{
		periods:   []string{"2026-09", "2026-11", "2026-12", "2027-01"},
		forecasts: map[string]*model.MonthForecast{"2026-11": estimate},
	}
	cases := []struct {
		name  string
		month string
		want  bool
	}{
		{"synced past month without forecast is complete", "2026-09", true},
		{"past month with a forecast is not complete", "2026-11", false},
		{"current UTC month synced with no forecast is not complete", "2026-12", false},
		{"future month is not complete", "2027-01", false},
		{"past month never synced is not complete", "2026-10", false},
	}
	svc := newCompleteMonthService(reader, fixedNow)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.IsCompleteMonth(context.Background(), tc.month)
			if err != nil {
				t.Fatalf("IsCompleteMonth(%s): %v", tc.month, err)
			}
			if got != tc.want {
				t.Fatalf("IsCompleteMonth(%s) = %v, want %v", tc.month, got, tc.want)
			}
		})
	}
}

func TestIsCompleteMonth_MalformedMonthErrors(t *testing.T) {
	svc := newCompleteMonthService(&fakeTreeReader{periods: []string{"2026-09"}}, fixedNow)
	for _, m := range []string{"", "2026-9", "2026-13", "September"} {
		if _, err := svc.IsCompleteMonth(context.Background(), m); err == nil {
			t.Errorf("IsCompleteMonth(%q): want error, got nil", m)
		}
	}
}

func TestNewestCompleteMonth(t *testing.T) {
	estimate := &model.MonthForecast{DataThroughDay: 20, DaysInMonth: 30}
	cases := []struct {
		name      string
		periods   []string
		forecasts map[string]*model.MonthForecast
		now       time.Time
		want      string
		wantOK    bool
	}{
		{
			name:      "newest complete chosen over a newer estimate month",
			periods:   []string{"2026-09", "2026-10", "2026-11"},
			forecasts: map[string]*model.MonthForecast{"2026-11": estimate},
			now:       fixedNow,
			want:      "2026-10", wantOK: true,
		},
		{
			name:    "current UTC month with no forecast is skipped",
			periods: []string{"2026-10", "2026-11", "2026-12"},
			now:     fixedNow,
			want:    "2026-11", wantOK: true,
		},
		{
			// 00:30 on 1 December at UTC+2 is still 30 November in UTC, so 2026-11 is the
			// current UTC month and not complete.
			name:    "clock is read in UTC",
			periods: []string{"2026-10", "2026-11"},
			now:     time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60)),
			want:    "2026-10", wantOK: true,
		},
		{
			name:      "no complete month",
			periods:   []string{"2026-11", "2026-12"},
			forecasts: map[string]*model.MonthForecast{"2026-11": estimate},
			now:       fixedNow,
			wantOK:    false,
		},
		{
			name:   "nothing synced",
			now:    fixedNow,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newCompleteMonthService(&fakeTreeReader{periods: tc.periods, forecasts: tc.forecasts}, tc.now)
			got, ok, err := svc.NewestCompleteMonth(context.Background())
			if err != nil {
				t.Fatalf("NewestCompleteMonth: %v", err)
			}
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("NewestCompleteMonth = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestCompleteMonth_ReaderErrorsPropagate(t *testing.T) {
	boom := errors.New("neo4j down")
	cases := []struct {
		name   string
		reader *fakeTreeReader
	}{
		{"BillingPeriods error", &fakeTreeReader{err: boom}},
		{"MonthForecast error", &fakeTreeReader{periods: []string{"2026-10"}, forecastErr: boom}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newCompleteMonthService(tc.reader, fixedNow)
			if _, err := svc.IsCompleteMonth(context.Background(), "2026-10"); !errors.Is(err, boom) {
				t.Fatalf("IsCompleteMonth err = %v, want wrapping %v", err, boom)
			}
			if _, _, err := svc.NewestCompleteMonth(context.Background()); !errors.Is(err, boom) {
				t.Fatalf("NewestCompleteMonth err = %v, want wrapping %v", err, boom)
			}
		})
	}
}
