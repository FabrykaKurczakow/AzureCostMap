package model

import (
	"os"
	"strings"
	"testing"
)

// TestReservationWasteAmortizeGuard is a CI grep-guard for the money-critical
// reservation-waste path. It FAILS if the case-insensitive
// token "reservedhours" reappears anywhere — code OR comments — in any file on
// the waste-COST path.
//
// BANNED set (scanned by this guard; the token must NOT appear):
//   - internal/domain/model/amortize.go         ("amortize.go")
//   - internal/domain/model/reservation_waste.go ("reservation_waste.go")
//   - internal/app/service/amortize.go          ("../../app/service/amortize.go")
//   - internal/app/service/reservation_waste.go ("../../app/service/reservation_waste.go")
//
// EXEMPT (intentionally NOT scanned):
//   - internal/adapter/outbound/azure/reservation.go
//
// Rationale for the exemption: the adapter legitimately uses
// v.Properties.ReservedHours ONLY as the per-day WEIGHT in a
// reserved-hours-WEIGHTED mean of avgUtilizationPercentage in the FETCH layer:
//
//	weightedUtilNum += avgUtilizationPercentage * reservedHours
//	weightSum       += reservedHours
//	avgUtilPct       = weightedUtilNum / weightSum
//
// That use is legitimate: reservedHours is the weight, not the utilization.
// The BANNED thing — what this guard exists to catch — is the naive summed-hours
// RATIO (usedHours / reservedHours) used AS utilization in the waste-cost split.
// That ratio overstates or understates waste versus Azure's server-computed
// avgUtilizationPercentage. The adapter is therefore intentionally excluded; the
// domain/app waste-cost files are not.
//
// It passes today because the fix removed every reservedHours token from all four
// banned files.
func TestReservationWasteAmortizeGuard(t *testing.T) {
	t.Parallel()

	// Relative literals are resolved from this test's working directory
	// (internal/domain/model). Adding a future waste-path file is one line here.
	bannedFiles := []string{
		"amortize.go",
		"reservation_waste.go",
		"../../app/service/amortize.go",
		"../../app/service/reservation_waste.go",
	}

	for _, file := range bannedFiles {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			content, err := os.ReadFile(file) // #nosec G304 -- fixed in-repo source path on the waste-cost path.
			if err != nil {
				t.Fatalf("reading %s: %v", file, err)
			}
			if strings.Contains(strings.ToLower(string(content)), "reservedhours") {
				t.Errorf("forbidden token %q (any case) found in %s: the waste-cost path must derive utilization from avgUtilizationPercentage, never the naive summed-hours ratio (usedHours/reservedHours)", "reservedhours", file)
			}
		})
	}
}
