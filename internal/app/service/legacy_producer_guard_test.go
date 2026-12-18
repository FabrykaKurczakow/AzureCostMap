package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestLegacyProducerGuard asserts the SERVICE producer layer no longer emits
// :Recommendation targets via the LEGACY removed builders. The
// reservation-coverage signal was restructured: the per-resource estimator
// (SourceRetailEstimate) is now the reservation PRIMARY, the savings-plan signal
// emits through BenefitContextTargetID, and the old family-level/scope-marker
// builders — BenefitRecommendationTargetID, UnderReservedTargetID, and
// UnderReservedScopeMarkerID — are no longer producer call sites. This guard walks
// every non-test .go file under internal/app/service ONLY and FAILS if any of those
// three builders is invoked.
//
// Scope is deliberately internal/app/service: model.UnderReservedTargetID and
// model.UnderReservedScopeMarkerID are RETAINED in internal/domain/model (the
// integration-test fixtures in adapter/outbound/neo4j still reference them), so a
// repo-wide scan would false-positive on those legitimate retained definitions. By
// scanning only the producer (service) tree, the guard catches a regression in the
// emit path without forbidding the model definitions.
//
// It deliberately does NOT forbid `Kind: model.KindUnderReserved`: advisor_recommendation.go
// LEGITIMATELY emits KindUnderReserved for the live Azure Advisor reservation-cost
// fallback (kept on purpose — the precedence resolver was patched AROUND it, not
// the producer removed). Forbidding that kind would break the surviving advisor path.
func TestLegacyProducerGuard(t *testing.T) {
	t.Parallel()

	// The test file lives in internal/app/service, so "." resolves to that dir.
	serviceRoot, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("resolving service root: %v", err)
	}

	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`BenefitRecommendationTargetID\(`),
		regexp.MustCompile(`UnderReservedTargetID\(`),
		regexp.MustCompile(`UnderReservedScopeMarkerID\(`),
	}

	walkErr := filepath.WalkDir(serviceRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", ".git", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		// Test files (this guard, fixtures) may name the legacy builders in comments
		// or strings; only NON-test producer source is scanned for the real call.
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, readErr := os.ReadFile(path) // #nosec G304 -- path is from WalkDir over the repo's own internal/app/service tree.
		if readErr != nil {
			return readErr
		}
		for _, re := range forbidden {
			if re.Match(content) {
				t.Errorf("legacy-producer violation: %q invokes removed builder matching %q (this emit path was removed)", path, re.String())
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walking service tree %q: %v", serviceRoot, walkErr)
	}
}
