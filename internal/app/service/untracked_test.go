package service

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	utVM   = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1"
	utD1   = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d1"
	utD2   = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d2"
	utIP1  = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Network/publicIPAddresses/ip1"
	utIP2  = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Network/publicIPAddresses/ip2"
	utSP   = "/providers/microsoft.billingbenefits/savingsplanorders/c0ffee01-0000-0000"
	utSynt = "synthetic://reservations/s1"
)

// untrackedRows is one month with every class: a live VM, a deleted disk billed in two
// categories, two bill-only public IPs and one bill-only disk, a savings-plan purchase
// stored as cost-only, and a synthetic owner (not untracked even when archived).
func untrackedRows() []model.CostRollupRow {
	row := func(id, typ, status, cat string, amount float64) model.CostRollupRow {
		return model.CostRollupRow{Environment: "prod", Hierarchy: []string{"s", "c"},
			ResourceID: id, ResourceName: id, Type: typ, Status: status, Category: cat, Amount: amount}
	}
	return []model.CostRollupRow{
		row(utVM, "microsoft.compute/virtualmachines", "live", model.CategoryCompute, 100.00),
		row(utD1, "microsoft.compute/disks", "archived", model.CategoryStorage, 10.50),
		row(utD1, "microsoft.compute/disks", "archived", model.CategoryOther, 2.25),
		row(utD2, "cost-only", "live", model.CategoryStorage, 3.00),
		row(utIP1, "cost-only", "live", model.CategoryNetwork, 1.20),
		row(utIP2, "cost-only", "live", model.CategoryNetwork, 0.80),
		row(utSP, "cost-only", "live", model.CategoryOther, 294.15),
		row(utSynt, "synthetic", "archived", model.CategoryReservation, 40.00),
	}
}

// resourceNodes indexes every resource node of the tree by ID.
func resourceNodes(n model.TreeNode, out map[string]model.TreeNode) map[string]model.TreeNode {
	if n.Level == model.LevelResource {
		out[n.ID] = n
		return out
	}
	for _, c := range n.Children {
		resourceNodes(c, out)
	}
	return out
}

func TestTree_ClassifiesUntrackedResourceNodes(t *testing.T) {
	root, err := newTreeServiceForTest(untrackedRows()).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	want := map[string][2]string{ // id → {untracked, original_type}
		utVM:   {"", ""},
		utD1:   {model.UntrackedDeleted, "microsoft.compute/disks"},
		utD2:   {model.UntrackedBillOnly, "microsoft.compute/disks"},
		utIP1:  {model.UntrackedBillOnly, "microsoft.network/publicipaddresses"},
		utIP2:  {model.UntrackedBillOnly, "microsoft.network/publicipaddresses"},
		utSP:   {model.UntrackedPurchase, "microsoft.billingbenefits/savingsplanorders"},
		utSynt: {"", ""},
	}
	nodes := resourceNodes(root, map[string]model.TreeNode{})
	if len(nodes) != len(want) {
		t.Fatalf("resource nodes = %d, want %d", len(nodes), len(want))
	}
	for id, w := range want {
		n := nodes[id]
		if n.Untracked != w[0] || n.OriginalType != w[1] {
			t.Errorf("%s: untracked=%q original_type=%q, want %q %q", id, n.Untracked, n.OriginalType, w[0], w[1])
		}
		for _, c := range n.Children {
			if c.Untracked != "" || c.OriginalType != "" {
				t.Errorf("%s: category %q carries untracked fields", id, c.Name)
			}
		}
	}
	if root.Untracked != "" || root.Children[0].Untracked != "" {
		t.Errorf("untracked must be set on resource nodes only")
	}
}

// TestTree_ClassificationLeavesTotalUnchanged checks the classified tree's root against
// the hand-summed fixture (an independent oracle, not the rollup itself).
func TestTree_ClassificationLeavesTotalUnchanged(t *testing.T) {
	root, err := newTreeServiceForTest(untrackedRows()).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	// 100.00 + 10.50 + 2.25 + 3.00 + 1.20 + 0.80 + 294.15 + 40.00
	if !approx(root.Amount, 451.90) {
		t.Fatalf("root = %v, want 451.90", root.Amount)
	}
}

// TestTrend_UntrackedNetsPerResource: rows are netted per resource before counting. A
// bill-only resource whose charge and credit cancel is not counted; a deleted resource
// with a partial credit counts once at its net; an extension child id is bucketed under
// its parent's type; an id with no providers segment is the "" bucket.
func TestTrend_UntrackedNetsPerResource(t *testing.T) {
	const (
		cancel = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Network/publicIPAddresses/ip9"
		credit = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d9"
		ext    = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d8/providers/Microsoft.Insights/diagnosticSettings/x"
		bare   = "/subscriptions/s1/resourceGroups/rg"
	)
	row := func(id, typ, status, cat string, amount float64) model.CostRollupRow {
		return model.CostRollupRow{Environment: "prod", Hierarchy: []string{"s", "c"},
			ResourceID: id, ResourceName: id, Type: typ, Status: status, Category: cat, Amount: amount}
	}
	reader := &fakeTreeReader{periods: []string{"2026-11"}, byMonth: map[string][]model.CostRollupRow{"2026-11": {
		row(cancel, "cost-only", "live", model.CategoryNetwork, 5.00),
		row(cancel, "cost-only", "live", model.CategoryOther, -5.00),
		row(credit, "microsoft.compute/disks", "archived", model.CategoryStorage, 3.00),
		row(credit, "microsoft.compute/disks", "archived", model.CategoryOther, -1.00),
		row(ext, "cost-only", "live", model.CategoryOther, 0.50),
		row(bare, "cost-only", "live", model.CategoryOther, 0.25),
	}}}
	trend, err := NewTreeService(reader, zerolog.Nop()).Trend(context.Background())
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}
	u := trend.Series[0].Untracked
	// credit 2.00 + ext 0.50 + bare 0.25; cancel nets to 0 and is not counted.
	if u.Count != 3 || !approx(u.Amount, 2.75) {
		t.Fatalf("untracked = %d / %v, want 3 / 2.75", u.Count, u.Amount)
	}
	want := []UntrackedType{
		{Type: "microsoft.compute/disks", Count: 2, Amount: 2.50},
		{Type: "", Count: 1, Amount: 0.25},
	}
	if len(u.ByType) != len(want) {
		t.Fatalf("by_type = %+v, want %+v", u.ByType, want)
	}
	for i, w := range want {
		if g := u.ByType[i]; g.Type != w.Type || g.Count != w.Count || !approx(g.Amount, w.Amount) {
			t.Fatalf("by_type[%d] = %+v, want %+v", i, g, w)
		}
	}
}

func TestTrend_UntrackedAndPurchases(t *testing.T) {
	reader := &fakeTreeReader{
		periods: []string{"2026-10", "2026-11"},
		byMonth: map[string][]model.CostRollupRow{
			"2026-10": {{Environment: "prod", Hierarchy: []string{"s", "c"}, ResourceID: utVM, ResourceName: "vm1",
				Type: "microsoft.compute/virtualmachines", Status: "live", Category: model.CategoryCompute, Amount: 50}},
			"2026-11": untrackedRows(),
		},
	}
	trend, err := NewTreeService(reader, zerolog.Nop()).Trend(context.Background())
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}

	oct := trend.Series[0]
	if oct.Untracked.Count != 0 || oct.Untracked.Amount != 0 || oct.Purchases != 0 {
		t.Fatalf("2026-10 untracked = %+v purchases %v, want zero", oct.Untracked, oct.Purchases)
	}
	if oct.Untracked.ByType == nil {
		t.Fatalf("2026-10 by_type must be [] not null")
	}

	nov := trend.Series[1]
	// Deleted d1 (10.50 + 2.25) + bill-only d2 3.00, ip1 1.20, ip2 0.80; 4 resources.
	if nov.Untracked.Count != 4 || !approx(nov.Untracked.Amount, 17.75) {
		t.Fatalf("2026-11 untracked = %d / %v, want 4 / 17.75", nov.Untracked.Count, nov.Untracked.Amount)
	}
	if !approx(nov.Purchases, 294.15) {
		t.Fatalf("2026-11 purchases = %v, want 294.15", nov.Purchases)
	}
	wantByType := []UntrackedType{
		{Type: "microsoft.compute/disks", Count: 2, Amount: 15.75},
		{Type: "microsoft.network/publicipaddresses", Count: 2, Amount: 2.00},
	}
	if len(nov.Untracked.ByType) != len(wantByType) {
		t.Fatalf("by_type = %+v, want %+v", nov.Untracked.ByType, wantByType)
	}
	for i, w := range wantByType {
		g := nov.Untracked.ByType[i]
		if g.Type != w.Type || g.Count != w.Count || !approx(g.Amount, w.Amount) {
			t.Fatalf("by_type[%d] = %+v, want %+v", i, g, w)
		}
	}
	if !approx(nov.Total, 451.90) {
		t.Fatalf("2026-11 total = %v, want 451.90 (classification must not move it)", nov.Total)
	}
}
