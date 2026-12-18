package service

import (
	"context"
	"math"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	tVM    = model.ARMTypeVirtualMachine
	tVMSS  = model.ARMTypeScaleSet
	tAKS   = model.ARMTypeManagedCluster
	tDisk  = "microsoft.compute/disks"
	tNIC   = "microsoft.network/networkinterfaces"
	tPIP   = "microsoft.network/publicipaddresses"
	tLB    = "microsoft.network/loadbalancers"
	tPE    = "microsoft.network/privateendpoints"
	tKV    = "microsoft.keyvault/vaults"
	tCost  = "cost-only"
	rgNode = "/subscriptions/s/resourcegroups/mc_node"
)

// estate builds an AttachmentInput by hand. The exclusive totals are written out per
// test from the fixture, never derived from the code under test.
type estate struct{ in model.AttachmentInput }

func newEstate() *estate {
	return &estate{in: model.AttachmentInput{Exclusive: map[string]float64{}}}
}

func (e *estate) node(id, typ string, amount float64) *estate {
	e.in.Nodes = append(e.in.Nodes, model.AttachmentNode{ID: id, Type: typ, Amount: amount})
	return e
}

func (e *estate) link(src, typ, dst string) *estate {
	e.in.Links = append(e.in.Links, model.AttachmentLink{Source: src, Target: dst, Type: typ})
	return e
}

func (e *estate) managed(cluster string, members ...string) *estate {
	e.in.ManagedRGs = append(e.in.ManagedRGs, model.ManagedRG{ClusterID: cluster, RGID: rgNode, Members: members})
	return e
}

func (e *estate) excl(root string, amount float64) *estate {
	e.in.Exclusive[root] = amount
	return e
}

// union sets the K2 reference: Σ EUR over the union of every reach, written out per
// test from the fixture.
func (e *estate) union(amount float64) *estate {
	e.in.UnionAmount = amount
	return e
}

func (e *estate) figures(t *testing.T) map[string]model.Attachments {
	t.Helper()
	svc := NewGraphService(&fakeGraphReader{attach: e.in}, zerolog.Nop())
	figs, err := svc.Attachments(context.Background(), testMonth, "EUR")
	if err != nil {
		t.Fatalf("Attachments: %v", err)
	}
	assertAttachmentInvariants(t, figs)
	return figs
}

// assertAttachmentInvariants checks K1 (internal half), K3 and K4 on every root.
func assertAttachmentInvariants(t *testing.T, figs map[string]model.Attachments) {
	t.Helper()
	for id, a := range figs {
		byType, exclusive := 0.0, 0.0
		for _, v := range a.ByType {
			byType += v
		}
		for _, n := range a.Reach {
			if _, isRoot := figs[n.ID]; isRoot {
				t.Errorf("K4: root %s is in the reach of root %s", n.ID, id)
			}
			if n.SharedBy == 1 {
				exclusive += n.Amount
			}
		}
		if !near(a.WithAttachmentsAmount-a.OwnAmount, byType) || !near(byType, exclusive) {
			t.Errorf("K1 %s: with-own %.2f, Σ by_type %.2f, Σ exclusive reach %.2f", id, a.WithAttachmentsAmount-a.OwnAmount, byType, exclusive)
		}
		for _, s := range a.Shared {
			if s.SharedBy < 2 {
				t.Errorf("K3 %s: shared node %s has shared_by %d", id, s.ID, s.SharedBy)
			}
		}
	}
}

func near(a, b float64) bool { return math.Abs(a-b) <= 0.01 }

func reachOf(a model.Attachments, id string) (model.ReachNode, bool) {
	for _, n := range a.Reach {
		if n.ID == id {
			return n, true
		}
	}
	return model.ReachNode{}, false
}

// sharedLBEstate: two VMs identical except their id, each with its own NIC and disk,
// both NICs in one LB that costs 12.34 EUR; vm1's NIC also has a public IP.
func sharedLBEstate() *estate {
	return newEstate().
		node("vm1", tVM, 100).node("vm2", tVM, 100).
		node("nic1", tNIC, 0).node("nic2", tNIC, 0).
		node("disk1", tDisk, 10).node("disk2", tDisk, 10).
		node("pip1", tPIP, 3).node("lb", tLB, 12.34).
		link("vm1", model.GraphEdgeHasNIC, "nic1").link("vm2", model.GraphEdgeHasNIC, "nic2").
		link("vm1", model.GraphEdgeAttachesDisk, "disk1").link("vm2", model.GraphEdgeAttachesDisk, "disk2").
		link("nic1", model.GraphEdgeUsesPublicIP, "pip1").
		link("nic1", model.GraphEdgeInLBPool, "lb").link("nic2", model.GraphEdgeInLBPool, "lb").
		excl("vm1", 13).excl("vm2", 10).
		union(10 + 10 + 3 + 12.34)
}

func TestAttachments_SharedLBExcludedFromBothVMFigures(t *testing.T) {
	t.Parallel()
	figs := sharedLBEstate().figures(t)
	if len(figs) != 2 {
		t.Fatalf("roots = %d, want 2", len(figs))
	}
	for id, want := range map[string]float64{"vm1": 113, "vm2": 110} {
		a := figs[id]
		if !near(a.WithAttachmentsAmount, want) || a.OwnAmount != 100 {
			t.Errorf("%s: own %.2f with %.2f, want own 100 with %.2f", id, a.OwnAmount, a.WithAttachmentsAmount, want)
		}
		if len(a.Shared) != 1 || a.Shared[0].ID != "lb" || a.Shared[0].Amount != 12.34 || a.Shared[0].SharedBy != 2 {
			t.Errorf("%s: shared = %+v, want the LB at full 12.34 EUR, shared_by 2", id, a.Shared)
		}
		if _, ok := a.ByType[model.GraphEdgeInLBPool]; ok {
			t.Errorf("%s: by_type has in_lb_pool %v; the shared LB must feed no bucket", id, a.ByType)
		}
	}
	if got := figs["vm1"].ByType; !near(got[model.GraphEdgeAttachesDisk], 10) || !near(got[model.GraphEdgeUsesPublicIP], 3) {
		t.Errorf("vm1 by_type = %v", got)
	}
}

func TestAttachments_SharedByIndependentOfFocus(t *testing.T) {
	t.Parallel()
	svc := NewGraphService(&fakeGraphReader{attach: sharedLBEstate().in}, zerolog.Nop())
	var seen []int
	for _, focus := range []string{"vm1", "vm2"} {
		a, err := svc.RootAttachments(context.Background(), testMonth, focus, "EUR")
		if err != nil || a == nil {
			t.Fatalf("RootAttachments(%s) = %v, %v", focus, a, err)
		}
		n, ok := reachOf(*a, "lb")
		if !ok {
			t.Fatalf("%s: LB not in reach", focus)
		}
		seen = append(seen, n.SharedBy)
	}
	if seen[0] != 2 || seen[1] != 2 {
		t.Errorf("K6: shared_by of the LB by focus = %v, want [2 2]", seen)
	}
}

func TestAttachments_RootInsideManagedRGStaysRoot(t *testing.T) {
	t.Parallel()
	figs := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 50).
		node("vmx", tVM, 20).node("diskx", tDisk, 8).
		node("stub", tCost, 5).node("zero", tCost, 0).
		link("aks", model.GraphEdgeHasNodePool, "pool").
		link("vmx", model.GraphEdgeAttachesDisk, "diskx").
		managed("aks", "pool", "vmx", "diskx", "stub", "zero").
		excl("aks", 55).excl("vmx", 8).union(50 + 5 + 8).
		figures(t)

	vm, ok := figs["vmx"]
	if !ok {
		t.Fatalf("the VM inside the managed RG is not a root")
	}
	if !near(vm.WithAttachmentsAmount, 28) {
		t.Errorf("vmx with = %.2f, want 28 (own 20 + its disk 8)", vm.WithAttachmentsAmount)
	}
	if d, ok := reachOf(vm, "diskx"); !ok || d.SharedBy != 1 || d.Type != model.GraphEdgeAttachesDisk {
		t.Errorf("vmx disk = %+v (in reach %v), want attaches_disk, shared_by 1", d, ok)
	}
	aks := figs["aks"]
	for _, id := range []string{"vmx", "diskx", "zero"} {
		if _, ok := reachOf(aks, id); ok {
			t.Errorf("%s is in the cluster's reach", id)
		}
	}
	if !near(aks.WithAttachmentsAmount, 55) || !near(aks.ByType[model.GraphEdgeManagesRG], 5) ||
		!near(aks.ByType[model.GraphEdgeHasNodePool], 50) {
		t.Errorf("aks with %.2f by_type %v, want 55 = pool 50 + stub 5", aks.WithAttachmentsAmount, aks.ByType)
	}
}

func TestAttachments_ClusterDirectPathToVMReachedNodeIsShared(t *testing.T) {
	t.Parallel()
	// The LB sits in the node RG and is reached by the VM inside it (through its NIC)
	// and by the cluster's node pool directly: K4 removes only MANAGES_RG-only nodes,
	// so the LB stays in both reaches and is shared by 2.
	figs := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 50).
		node("vmx", tVM, 20).node("nicx", tNIC, 0).node("lb", tLB, 7).
		link("aks", model.GraphEdgeHasNodePool, "pool").link("pool", model.GraphEdgeInLBPool, "lb").
		link("vmx", model.GraphEdgeHasNIC, "nicx").link("nicx", model.GraphEdgeInLBPool, "lb").
		managed("aks", "pool", "vmx", "nicx", "lb").
		excl("aks", 50).union(50 + 7).
		figures(t)
	for _, id := range []string{"aks", "vmx"} {
		if n, ok := reachOf(figs[id], "lb"); !ok || n.SharedBy != 2 {
			t.Errorf("%s: LB = %+v (in reach %v), want shared_by 2", id, n, ok)
		}
	}
	if _, ok := reachOf(figs["aks"], "nicx"); ok {
		t.Errorf("the VM's NIC is in the cluster's reach")
	}
}

func TestAttachments_ArchivedVMSSInNodeRGIsNotRootAndCountsInCluster(t *testing.T) {
	t.Parallel()
	in := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 40).node("archived", tVMSS, 30).
		link("aks", model.GraphEdgeHasNodePool, "pool").
		managed("aks", "pool", "archived").
		excl("aks", 70).union(70)
	figs := in.figures(t)
	if _, ok := figs["archived"]; ok {
		t.Fatalf("the archived node-pool VMSS in the node RG is a root")
	}
	aks := figs["aks"]
	if !near(aks.WithAttachmentsAmount, 70) || !near(aks.ByType[model.GraphEdgeManagesRG], 30) {
		t.Errorf("aks with %.2f by_type %v, want 70 with the archived VMSS's 30 under manages_rg", aks.WithAttachmentsAmount, aks.ByType)
	}
}

func TestAttachments_PEToNonRootFeedsNoFigure(t *testing.T) {
	t.Parallel()
	figs := newEstate().
		node("vm1", tVM, 5).node("aks", tAKS, 0).
		node("pe1", tPE, 9).node("kv", tKV, 1).node("pe2", tPE, 4).
		link("pe1", model.GraphEdgePrivateLinkTo, "kv").
		link("pe2", model.GraphEdgePrivateLinkTo, "aks").
		excl("aks", 4).union(4).
		figures(t)
	for id, a := range figs {
		for _, n := range []string{"pe1", "kv"} {
			if _, ok := reachOf(a, n); ok {
				t.Errorf("%s reaches %s", id, n)
			}
		}
	}
	if pe, ok := reachOf(figs["aks"], "pe2"); !ok || pe.Type != model.GraphEdgePrivateLinkTo {
		t.Errorf("aks PE = %+v (in reach %v), want private_link_to", pe, ok)
	}
	if !near(figs["vm1"].WithAttachmentsAmount, 5) {
		t.Errorf("vm1 with = %.2f, want own 5", figs["vm1"].WithAttachmentsAmount)
	}
}

func TestAttachments_NonRootFocusHasNoFigure(t *testing.T) {
	t.Parallel()
	svc := NewGraphService(&fakeGraphReader{attach: sharedLBEstate().in}, zerolog.Nop())
	for _, id := range []string{"disk1", "lb", "nic1", "unknown"} {
		a, err := svc.RootAttachments(context.Background(), testMonth, id, "EUR")
		if err != nil || a != nil {
			t.Errorf("RootAttachments(%s) = %+v, %v; want nil, nil", id, a, err)
		}
	}
	if a, err := svc.RootAttachments(context.Background(), testMonth, "vm1", "EUR"); err != nil || a == nil {
		t.Errorf("RootAttachments(vm1) = %v, %v; want a figure", a, err)
	}
}

func TestAttachments_NodeReachedByTwoPathsFromOneRootCountedOnce(t *testing.T) {
	t.Parallel()
	figs := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 40).
		node("lb", tLB, 7).node("disk", tDisk, 6).node("pe", tPE, 2).
		link("aks", model.GraphEdgeHasNodePool, "pool").
		link("pool", model.GraphEdgeInLBPool, "lb").link("pool", model.GraphEdgeAttachesDisk, "disk").
		link("pe", model.GraphEdgePrivateLinkTo, "aks").
		managed("aks", "pool", "lb", "disk", "pe").
		excl("aks", 55).union(55).
		figures(t)
	aks := figs["aks"]
	if len(aks.Reach) != 4 {
		t.Fatalf("reach = %+v, want 4 distinct nodes", aks.Reach)
	}
	want := map[string]string{
		"pool": model.GraphEdgeHasNodePool, "lb": model.GraphEdgeInLBPool,
		"disk": model.GraphEdgeAttachesDisk, "pe": model.GraphEdgePrivateLinkTo,
	}
	for id, typ := range want {
		if n, ok := reachOf(aks, id); !ok || n.Type != typ || n.SharedBy != 1 {
			t.Errorf("%s = %+v, want bucket %s, shared_by 1", id, n, typ)
		}
	}
	if _, ok := aks.ByType[model.GraphEdgeManagesRG]; ok {
		t.Errorf("by_type has manages_rg %v; every node has a direct path", aks.ByType)
	}
	if !near(aks.WithAttachmentsAmount, 55) {
		t.Errorf("aks with = %.2f, want 55 (each node once)", aks.WithAttachmentsAmount)
	}
}

func TestAttachments_ArchivedRootWithNoEdges(t *testing.T) {
	t.Parallel()
	a := newEstate().node("old", tVM, 9).figures(t)["old"]
	if a.WithAttachmentsAmount != a.OwnAmount || a.OwnAmount != 9 || len(a.ByType) != 0 || len(a.Reach) != 0 {
		t.Errorf("archived root = %+v, want with = own = 9 and empty by_type", a)
	}
}

func TestAttachments_StandaloneVMSSRoot(t *testing.T) {
	t.Parallel()
	// Synthetic only: the fixture estate has no standalone VMSS.
	a := newEstate().
		node("ss", tVMSS, 11).node("d", tDisk, 3).node("lb", tLB, 4).
		link("ss", model.GraphEdgeAttachesDisk, "d").link("ss", model.GraphEdgeInLBPool, "lb").
		excl("ss", 7).union(7).
		figures(t)["ss"]
	if !near(a.WithAttachmentsAmount, 18) || !near(a.ByType[model.GraphEdgeAttachesDisk], 3) || !near(a.ByType[model.GraphEdgeInLBPool], 4) {
		t.Errorf("standalone VMSS = %+v, want with 18 (11 + disk 3 + LB 4)", a)
	}
}

func TestAttachments_InconsistentAggregateIsError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(e *estate)
		wantErr bool
	}{
		{"consistent", func(*estate) {}, false},
		{"drift within tolerance", func(e *estate) { e.excl("vm1", 13.005) }, false},
		{"exclusive total off by 2 cents", func(e *estate) { e.excl("vm1", 13.02) }, true},
		{"exclusive total missing for a root with attachments", func(e *estate) { delete(e.in.Exclusive, "vm2") }, true},
		{"exclusive total for a non-root", func(e *estate) { e.excl("disk1", 10) }, true},
		{"aggregate counts the shared LB", func(e *estate) { e.excl("vm1", 13+12.34) }, true},
		{"union total off by 2 cents", func(e *estate) { e.union(35.36) }, true},
		{"union total counts the shared LB twice", func(e *estate) { e.union(35.34 + 12.34) }, true},
		{"union total misses the shared LB", func(e *estate) { e.union(35.34 - 12.34) }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := sharedLBEstate()
			tt.mutate(e)
			svc := NewGraphService(&fakeGraphReader{attach: e.in}, zerolog.Nop())
			_, err := svc.Attachments(context.Background(), testMonth, "EUR")
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
