package model

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

func TestActionFor(t *testing.T) {
	t.Parallel()

	const sub = "/subscriptions/00000000-0000-0000-0000-000000000001"
	tests := []struct {
		name   string
		kind   string
		target string
		want   string
	}{
		{"orphan disk", KindOrphan, sub + "/resourcegroups/rg/providers/microsoft.compute/disks/d1", ActionDelete},
		{"orphan public IP", KindOrphan, sub + "/resourcegroups/rg/providers/microsoft.network/publicipaddresses/pip1", ActionDelete},
		{"orphan load balancer", KindOrphan, sub + "/resourcegroups/rg/providers/microsoft.network/loadbalancers/lb1", ActionDelete},
		{"orphan snapshot", KindOrphan, sub + "/resourcegroups/rg/providers/microsoft.compute/snapshots/s1", ActionDelete},
		{"disk-retier", KindDiskRetier, sub + "/resourcegroups/rg/providers/microsoft.compute/disks/d1", ActionRetier},
		{"reservation-waste", KindReservationWaste, sub + "/providers/AzureCostMap.Derived/reservationWaste/order-1", ActionReviewReservation},
		{"under-reserved-resource VM", KindUnderReservedResource, sub + "/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1", ActionBuyReservation},
		{"savings-plan-context", KindSavingsPlanContext, "synthetic://savings-plan/Shared/compute-savings-plan/P3Y", ActionBuySavingsPlan},
		{"under-reserved Consumption mixed case", KindUnderReserved, sub + "/providers/Microsoft.Consumption/reservationRecommendations/Single_basv2-series_P1Y_Last7Days", ActionBuyReservation},
		{"under-reserved Consumption lowercase", KindUnderReserved, sub + "/providers/microsoft.consumption/reservationrecommendations/single_basv2-series_p1y_last7days", ActionBuyReservation},
		{"under-reserved benefit mixed case", KindUnderReserved, sub + "/providers/Microsoft.CostManagement/benefitRecommendations/Shared_compute-savings-plan_P3Y_Last60Days", ActionBuySavingsPlan},
		{"under-reserved benefit lowercase", KindUnderReserved, sub + "/providers/microsoft.costmanagement/benefitrecommendations/shared_compute-savings-plan_p3y_last60days", ActionBuySavingsPlan},
		{"under-reserved Advisor reservation", KindUnderReserved, AdvisorRecommendationTargetID("s1", CoverageCategoryReservation, "abc"), ActionBuyReservation},
		{"under-reserved Advisor savings plan", KindUnderReserved, AdvisorRecommendationTargetID("s1", CoverageCategorySavingsPlan, "abc"), ActionBuySavingsPlan},
		{"under-reserved Advisor unknown category", KindUnderReserved, AdvisorRecommendationTargetID("s1", "other", "abc"), ""},
		{"under-reserved scope marker", KindUnderReserved, UnderReservedScopeMarkerID("s1"), ""},
		{"under-reserved retained family target", KindUnderReserved, UnderReservedTargetID("s1", "basv2-series"), ""},
		{"reserved disk-capacity-rightsize", KindDiskCapacityRightsize, sub + "/resourcegroups/rg/providers/microsoft.compute/disks/d1", ""},
		{"reserved vm-rightsize", KindVMRightsize, sub + "/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1", ""},
		{"retired disk-v1-to-v2", "disk-v1-to-v2", sub + "/resourcegroups/rg/providers/microsoft.compute/disks/d1", ""},
		{"unknown kind", "something-new", sub, ""},
		{"empty kind", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ActionFor(tt.kind, tt.target, false); got != tt.want {
				t.Errorf("ActionFor(%q, %q, false) = %q, want %q", tt.kind, tt.target, got, tt.want)
			}
		})
	}
}

// TestActionFor_AKSManaged: the AKS flag turns only an orphan's delete into
// review-aks; every other kind keeps its action.
func TestActionFor_AKSManaged(t *testing.T) {
	t.Parallel()

	const disk = "/subscriptions/s/resourcegroups/mc_rg/providers/microsoft.compute/disks/pvc-1"
	tests := []struct {
		name, kind, target, want string
	}{
		{"orphan disk", KindOrphan, disk, "review-aks"},
		{"orphan public IP", KindOrphan, "/subscriptions/s/resourcegroups/mc_rg/providers/microsoft.network/publicipaddresses/p", "review-aks"},
		{"disk-retier ignores the flag", KindDiskRetier, disk, "retier"},
		{"under-reserved-resource ignores the flag", KindUnderReservedResource, disk, "buy-reservation"},
		{"unknown kind stays empty", "something-new", disk, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ActionFor(tt.kind, tt.target, true); got != tt.want {
				t.Errorf("ActionFor(%q, %q, true) = %q, want %q", tt.kind, tt.target, got, tt.want)
			}
		})
	}
}

// TestActionFor_EveryKindDecided parses recommendation.go for every Kind* string
// constant and fails when one has no deliberate entry below, so a new kind cannot
// ship without an action decision.
func TestActionFor_EveryKindDecided(t *testing.T) {
	t.Parallel()

	// kind -> {representative target, expected action}.
	decided := map[string][2]string{
		KindOrphan:                {"/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/disks/d", ActionDelete},
		KindUnderReserved:         {"/subscriptions/s/providers/Microsoft.Consumption/reservationRecommendations/x", ActionBuyReservation},
		KindSavingsPlanContext:    {"synthetic://savings-plan/Shared/x/P1Y", ActionBuySavingsPlan},
		KindUnderReservedResource: {"/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/virtualmachines/v", ActionBuyReservation},
		KindReservationWaste:      {"/subscriptions/s/providers/AzureCostMap.Derived/reservationWaste/o", ActionReviewReservation},
		KindDiskRetier:            {"/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/disks/d", ActionRetier},
		KindDiskCapacityRightsize: {"/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/disks/d", ""},
		KindVMRightsize:           {"/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/virtualmachines/v", ""},
	}

	f, err := parser.ParseFile(token.NewFileSet(), "recommendation.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing recommendation.go: %v", err)
	}
	var kinds []string
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Kind") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquoting %s: %v", name.Name, err)
				}
				kinds = append(kinds, v)
			}
		}
	}
	if len(kinds) != len(decided) {
		t.Errorf("recommendation.go declares %d Kind constants, test decides %d: %v", len(kinds), len(decided), kinds)
	}
	for _, k := range kinds {
		d, ok := decided[k]
		if !ok {
			t.Errorf("kind %q has no action decision: add it to ActionFor and to this map", k)
			continue
		}
		if got := ActionFor(k, d[0], false); got != d[1] {
			t.Errorf("ActionFor(%q, %q, false) = %q, want %q", k, d[0], got, d[1])
		}
	}
	// The one flag-dependent decision: an AKS-managed orphan.
	if got := ActionFor(KindOrphan, decided[KindOrphan][0], true); got != "review-aks" {
		t.Errorf("ActionFor(orphan, AKS-managed) = %q, want review-aks", got)
	}
}
