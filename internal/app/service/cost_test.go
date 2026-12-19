package service

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestRealOwnerStubManagedRGInheritance verifies a cost-only stub for a resource in
// an AKS/Databricks-managed RG inherits environment and every level with
// inherit_from_managed_rg, while a stub in an ordinary RG stays unknown there. A level
// with only by_type takes the type override either way.
func TestRealOwnerStubManagedRGInheritance(t *testing.T) {
	t.Parallel()

	c := model.Classification{
		EnvTagKey: "environment",
		Levels: []model.HierarchyLevel{
			{Tag: "solution", InheritFromManagedRG: true},
			{Tag: "component", ByType: map[string]string{"microsoft.compute/disks": "storage"}},
		},
	}
	s := &SyncService{
		cfg: SyncConfig{Classification: c},
		managedRGInheritance: map[string]model.ManagedRGParent{
			"/subscriptions/sub/resourcegroups/rg-51": {Environment: "production", Hierarchy: []string{"media", model.GroupUnknown}},
		},
	}

	got := s.realOwnerStub("/subscriptions/sub/resourceGroups/rg-51/providers/microsoft.compute/disks/d1")
	if !slices.Equal(got.Hierarchy, []string{"media", "storage"}) || got.Environment != "production" {
		t.Errorf("managed-RG stub: hierarchy=%q env=%q, want [media storage]/production", got.Hierarchy, got.Environment)
	}
	if got.Name != "d1" || got.ResourceID != "/subscriptions/sub/resourceGroups/rg-51/providers/microsoft.compute/disks/d1" {
		t.Errorf("stub name/id = %q/%q, want the last segment and the full id", got.Name, got.ResourceID)
	}

	plain := s.realOwnerStub("/subscriptions/sub/resourceGroups/rg-plain/providers/microsoft.compute/disks/d2")
	if !slices.Equal(plain.Hierarchy, []string{model.GroupUnknown, "storage"}) || plain.Environment != model.EnvironmentUnknown {
		t.Errorf("ordinary-RG stub: hierarchy=%q env=%q, want [unknown storage]/unknown", plain.Hierarchy, plain.Environment)
	}
}

// TestCostOwners_TenantScopeStubTakesRowSubscription: a savings-plan Purchase row has
// a tenant-scope ARM id (no /subscriptions/ segment), so its cost-only stub takes the
// subscription of the row; a /subscriptions/... id keeps the sub parsed from the id
// even when the row says otherwise. The same tenant-scope owner billed in two
// subscriptions fails.
func TestCostOwners_TenantScopeStubTakesRowSubscription(t *testing.T) {
	t.Parallel()

	const (
		sp   = "/providers/Microsoft.BillingBenefits/savingsPlanOrders/c0ffee01-0000-0000-0000-000000000000"
		disk = "/subscriptions/sub-a/resourceGroups/rg1/providers/microsoft.compute/disks/d1"
	)
	rows := []model.CostRow{
		{ResourceID: sp, SubscriptionID: "CONTOSO-PROD", ChargeType: "Purchase", PricingModel: "SavingsPlan", Amount: 294.15},
		{ResourceID: disk, SubscriptionID: "other", ChargeType: "Usage", MeterCategory: "Storage", Amount: 5},
	}
	subs, err := model.TenantScopeOwnerSubscriptions(rows)
	if err != nil {
		t.Fatalf("TenantScopeOwnerSubscriptions: %v", err)
	}
	s := &SyncService{}
	got := map[string]model.ResourceNode{}
	for _, o := range s.costOwners(model.RouteCostRows(rows, "2026-11", 2), subs) {
		got[o.ResourceID] = o
	}

	spStub, ok := got[strings.ToLower(sp)]
	if !ok {
		t.Fatalf("no owner for the savings plan; owners = %v", got)
	}
	if spStub.SubscriptionID != "contoso-prod" || spStub.Type != "cost-only" || spStub.Name != "Savings plan c0ffee01" {
		t.Errorf("savings-plan stub = sub %q type %q name %q, want contoso-prod / cost-only / Savings plan c0ffee01",
			spStub.SubscriptionID, spStub.Type, spStub.Name)
	}
	if d := got[strings.ToLower(disk)]; d.SubscriptionID != "sub-a" || d.ResourceGroup != "rg1" {
		t.Errorf("subscription-scoped stub = sub %q rg %q, want sub-a / rg1 (parsed from the id)", d.SubscriptionID, d.ResourceGroup)
	}

	twoSubs := []model.CostRow{rows[0], {ResourceID: sp, SubscriptionID: "sub-b", ChargeType: "Purchase", Amount: 1}}
	if _, err := model.TenantScopeOwnerSubscriptions(twoSubs); err == nil || !strings.Contains(err.Error(), "contoso-prod and sub-b") {
		t.Errorf("two subscriptions for one tenant-scope owner: err = %v, want one naming contoso-prod and sub-b", err)
	}
}

func TestMonthWindow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		month    string
		wantFrom time.Time
		wantTo   time.Time
	}{
		{
			name:     "april 30 days",
			month:    "2026-04",
			wantFrom: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2026, 4, 30, 23, 59, 59, 0, time.UTC),
		},
		{
			name:     "january 31 days",
			month:    "2026-01",
			wantFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC),
		},
		{
			name:     "february non-leap",
			month:    "2026-02",
			wantFrom: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2026, 2, 28, 23, 59, 59, 0, time.UTC),
		},
		{
			name:     "february leap",
			month:    "2024-02",
			wantFrom: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2024, 2, 29, 23, 59, 59, 0, time.UTC),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			from, to, err := monthWindow(tc.month)
			if err != nil {
				t.Fatalf("monthWindow(%q): %v", tc.month, err)
			}
			if !from.Equal(tc.wantFrom) {
				t.Errorf("from = %s, want %s", from.Format(time.RFC3339), tc.wantFrom.Format(time.RFC3339))
			}
			if !to.Equal(tc.wantTo) {
				t.Errorf("to = %s, want %s", to.Format(time.RFC3339), tc.wantTo.Format(time.RFC3339))
			}
		})
	}
}

func TestMonthWindow_Invalid(t *testing.T) {
	t.Parallel()

	for _, month := range []string{"2026-13", "nope", ""} {
		if _, _, err := monthWindow(month); err == nil {
			t.Errorf("monthWindow(%q) = nil error, want error", month)
		}
	}
}
