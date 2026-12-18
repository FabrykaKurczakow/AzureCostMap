package service

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestISFService_Sync_FansOutAndLinks verifies the region fan-out, the union
// derivation, and that an AUTHORITATIVE link reaches LinkResourcesToISFFamilies for
// EVERY VM read this run: a matched VM carries its family group, and a no-match VM
// carries an empty group (so the store deletes its stale IN_ISF_FAMILY edges).
func TestISFService_Sync_FansOutAndLinks(t *testing.T) {
	t.Parallel()

	cat := &fakeCatalog{
		rowsByRegion: map[string][]model.CatalogSKURow{
			"polandcentral": {
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1, Region: "polandcentral"},
				{ArmSKUName: "Standard_DS4_v2", Group: "DSv2 Series", Ratio: 8, Region: "polandcentral"},
			},
			"westeurope": {
				{ArmSKUName: "Standard_D1_v2", Group: "Dv2 Series", Ratio: 1, Region: "westeurope"},
			},
		},
	}
	st := &fakeStore{
		vmRegions: []string{"polandcentral", "westeurope"},
		vmSKUNames: []model.VMSKURef{
			{ResourceID: "/subscriptions/s1/.../vm-a", SKUName: "Standard_DS4_v2"}, // matches DSv2
			{ResourceID: "/subscriptions/s1/.../vm-b", SKUName: "Standard_D1_v2"},  // matches Dv2
			{ResourceID: "/subscriptions/s1/.../vm-c", SKUName: "Standard_F8s_v2"}, // matches nothing
		},
	}

	isf := NewISFService(cat, st, zerolog.Nop())
	if err := isf.Sync(context.Background(), "s1"); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if len(cat.queried) != 2 {
		t.Fatalf("catalog queried %d times, want 2 (one per region): %v", len(cat.queried), cat.queried)
	}

	// Union derivation: two distinct families across the two regions.
	if len(st.isfFamilies) != 2 {
		t.Fatalf("got %d families upserted, want 2", len(st.isfFamilies))
	}

	// AUTHORITATIVE pass: every VM read reaches the store. vm-a/vm-b carry their matched
	// group; vm-c (no match) carries an empty group so the store deletes its stale edges.
	if len(st.isfLinks) != 3 {
		t.Fatalf("got %d links, want 3 (one authoritative link per VM read)", len(st.isfLinks))
	}
	linkedGroups := map[string]string{}
	for _, l := range st.isfLinks {
		linkedGroups[l.ResourceID] = l.Group
	}
	wantGroups := map[string]string{
		"/subscriptions/s1/.../vm-a": "DSv2 Series",
		"/subscriptions/s1/.../vm-b": "Dv2 Series",
		"/subscriptions/s1/.../vm-c": "", // no-match: authoritative empty group
	}
	for resourceID, want := range wantGroups {
		got, ok := linkedGroups[resourceID]
		if !ok {
			t.Errorf("%s did not reach the store; want an authoritative link with group %q", resourceID, want)
			continue
		}
		if got != want {
			t.Errorf("%s linked to %q, want %q", resourceID, got, want)
		}
	}
}

// TestISFService_Sync_RegionFetchFailureAbortsLoud: a region catalog fetch failure
// fails the pass loud (wrapped error), never persisting a partial catalog.
func TestISFService_Sync_RegionFetchFailureAbortsLoud(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("catalog region boom")
	cat := &fakeCatalog{err: sentinel}
	st := &fakeStore{vmRegions: []string{"polandcentral"}}

	isf := NewISFService(cat, st, zerolog.Nop())
	err := isf.Sync(context.Background(), "s1")
	if err == nil {
		t.Fatal("expected a fail-loud error on a region fetch failure")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error %q does not wrap the region fetch error", err)
	}
	if st.isfFamilies != nil {
		t.Error("no families must be upserted when a region fetch fails")
	}
	if st.isfLinks != nil {
		t.Error("no links must be written when a region fetch fails")
	}
}

// TestISFService_Sync_RatioConflictAbortsLoud: two regions emitting the same
// (group, sku) with divergent ratios fails the pass loud (ErrISFRatioConflict),
// never persisting families or links.
func TestISFService_Sync_RatioConflictAbortsLoud(t *testing.T) {
	t.Parallel()

	cat := &fakeCatalog{
		rowsByRegion: map[string][]model.CatalogSKURow{
			"polandcentral": {
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1, Region: "polandcentral"},
			},
			"westeurope": {
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 2, Region: "westeurope"},
			},
		},
	}
	st := &fakeStore{vmRegions: []string{"polandcentral", "westeurope"}}

	isf := NewISFService(cat, st, zerolog.Nop())
	err := isf.Sync(context.Background(), "s1")
	if err == nil {
		t.Fatal("expected a fail-loud error on a divergent-ratio conflict")
	}
	if !errors.Is(err, model.ErrISFRatioConflict) {
		t.Fatalf("error %q does not wrap model.ErrISFRatioConflict", err)
	}
	if st.isfFamilies != nil {
		t.Error("no families must be upserted on a ratio conflict")
	}
	if st.isfLinks != nil {
		t.Error("no links must be written on a ratio conflict")
	}
}

// TestISFService_Sync_NoVMRegionsIsNoOp: zero VM regions ⇒ clean no-op (no catalog
// call, no upsert, no link).
func TestISFService_Sync_NoVMRegionsIsNoOp(t *testing.T) {
	t.Parallel()

	cat := &fakeCatalog{}
	st := &fakeStore{vmRegions: nil}

	isf := NewISFService(cat, st, zerolog.Nop())
	if err := isf.Sync(context.Background(), "s1"); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(cat.queried) != 0 {
		t.Errorf("catalog queried %d times, want 0 (no VM regions)", len(cat.queried))
	}
	if st.isfFamilies != nil || st.isfLinks != nil {
		t.Error("no families/links on a no-region no-op")
	}
}
