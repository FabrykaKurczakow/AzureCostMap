package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestAdvisoryOnlyGuard is an advisory-only regression guard.
// AzureCostMap is strictly advisory: it never purchases, exchanges, or executes a
// reservation or savings-plan order. This test walks every non-test .go file under
// internal/ AND cmd/ and FAILS if any reservation/savings-plan
// purchase/exchange/price-calc verb appears. It passes today because no such call
// exists — its job is to make a future accidental purchase-call fail the build.
func TestAdvisoryOnlyGuard(t *testing.T) {
	t.Parallel()

	// This test lives in internal/app/service; ../.. resolves to internal/ and
	// ../../../cmd resolves to the repo's cmd/ tree.
	internalRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolving internal/ root: %v", err)
	}
	cmdRoot, err := filepath.Abs(filepath.Join("..", "..", "..", "cmd"))
	if err != nil {
		t.Fatalf("resolving cmd/ root: %v", err)
	}

	// The forbidden patterns target ACTIVE purchase/exchange/price-calc CALLS, not
	// prose. The two ARM-order patterns are scoped to the REST path shape
	// `reservationOrders/<id>/purchase` (a slash-delimited segment) rather than a
	// loose `reservationOrders.*purchase`: the loose form also matches benign
	// cost-classification doc comments that mention the "Purchase" CHARGE TYPE
	// alongside a reservationOrders id (e.g. model/cost.go), which is the cost
	// ingest's own vocabulary and not a purchase call. The slash-scoped path and the
	// `Purchase(` / `Exchange(` / `calculatePrice` call shapes match only real
	// invocations.
	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`(?i)reservationOrders/[^"'\s]+/purchase`),
		regexp.MustCompile(`(?i)Purchase\(`),
		regexp.MustCompile(`(?i)Exchange\(`),
		regexp.MustCompile(`(?i)/calculatePrice`),
		regexp.MustCompile(`(?i)calculatePrice\(`),
		regexp.MustCompile(`(?i)benefits.*purchase`),
		regexp.MustCompile(`(?i)savingsPlanOrders/[^"'\s]+/purchase`),
	}

	// scanRoot walks one source tree and flags any non-test .go file matching a
	// forbidden pattern. Defined once and invoked per root so the scan logic is not
	// duplicated across internal/ and cmd/.
	scanRoot := func(root string) error {
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// Skip vendored, generated, and VCS dirs if present.
				switch d.Name() {
				case "vendor", ".git", "testdata":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			// Exclude test files (this guard and any fixtures may name the verbs in
			// comments/strings); only NON-test source is scanned for the real call.
			if strings.HasSuffix(path, "_test.go") {
				return nil
			}
			content, readErr := os.ReadFile(path) // #nosec G304 -- path is from WalkDir over the repo's own internal/ and cmd/ trees.
			if readErr != nil {
				return readErr
			}
			for _, re := range forbidden {
				if re.Match(content) {
					t.Errorf("advisory-only violation: %q matches forbidden purchase/exchange pattern %q", path, re.String())
				}
			}
			return nil
		})
	}

	for _, root := range []string{internalRoot, cmdRoot} {
		if walkErr := scanRoot(root); walkErr != nil {
			t.Fatalf("walking source tree %q: %v", root, walkErr)
		}
	}
}
