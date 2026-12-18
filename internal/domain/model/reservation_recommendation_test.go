package model

import "testing"

func TestSlugifyFlexGroup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"basv2 series", "Basv2 Series", "basv2-series"},
		{"bs series high memory", "BS Series High Memory", "bs-series-high-memory"},
		{"trims and collapses", "  --Foo__Bar  ", "foo-bar"},
		{"empty", "", ""},
		{"already slug", "Already-slug", "already-slug"},
		{"alnum runs", "A1 B2", "a1-b2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SlugifyFlexGroup(tt.input); got != tt.want {
				t.Errorf("SlugifyFlexGroup(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestReservationRecommendationTargetID(t *testing.T) {
	t.Parallel()

	got := ReservationRecommendationTargetID(
		"00000000-0000-0000-0000-000000000055", "Single", "basv2-series", "P3Y", "Last7Days",
	)
	want := "/subscriptions/00000000-0000-0000-0000-000000000055/providers/Microsoft.Consumption/reservationRecommendations/Single_basv2-series_P3Y_Last7Days"
	if got != want {
		t.Errorf("ReservationRecommendationTargetID = %q, want %q", got, want)
	}
}
