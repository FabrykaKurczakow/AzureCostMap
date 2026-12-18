package model

import (
	"reflect"
	"testing"
)

const (
	tSub  = "/subscriptions/SUB-A/resourceGroups/RG-A/providers"
	tSubB = "/subscriptions/SUB-B/resourceGroups/RG-A/providers"
)

func TestCollectNICEdges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		in        []Resource
		wantNIC   []RelationEdge
		wantPubIP []RelationEdge
	}{
		{
			name:    "vm nic id lowercased",
			in:      []Resource{{IDRaw: tSub + "/Microsoft.Compute/virtualMachines/VM1", NICIDs: []string{tSub + "/Microsoft.Network/networkInterfaces/NIC1"}}},
			wantNIC: []RelationEdge{{SourceID: "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.compute/virtualmachines/vm1", TargetID: "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.network/networkinterfaces/nic1"}},
		},
		{
			name:      "nic public ip lowercased",
			in:        []Resource{{IDRaw: tSub + "/Microsoft.Network/networkInterfaces/NIC1", PublicIPIDs: []string{tSub + "/Microsoft.Network/publicIPAddresses/PIP1"}}},
			wantPubIP: []RelationEdge{{SourceID: "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.network/networkinterfaces/nic1", TargetID: "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.network/publicipaddresses/pip1"}},
		},
		{
			name: "blank targets skipped",
			in:   []Resource{{IDRaw: "/x/vm", NICIDs: []string{""}, PublicIPIDs: []string{""}}},
		},
		{
			name: "resource without relations yields nothing",
			in:   []Resource{{IDRaw: "/x/disk", Type: "microsoft.compute/disks"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotNIC, gotPubIP := CollectNICEdges(tt.in)
			if !reflect.DeepEqual(gotNIC, tt.wantNIC) {
				t.Errorf("HAS_NIC = %+v, want %+v", gotNIC, tt.wantNIC)
			}
			if !reflect.DeepEqual(gotPubIP, tt.wantPubIP) {
				t.Errorf("USES_PUBLIC_IP = %+v, want %+v", gotPubIP, tt.wantPubIP)
			}
		})
	}
}

func TestCollectPrivateLinkEdges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []Resource
		want []RelationEdge
	}{
		{
			name: "target lowercased",
			in:   []Resource{{IDRaw: "/X/PE1", PrivateLinkTargetIDs: []string{"/X/Microsoft.KeyVault/vaults/KV1"}}},
			want: []RelationEdge{{SourceID: "/x/pe1", TargetID: "/x/microsoft.keyvault/vaults/kv1"}},
		},
		{
			name: "blank target skipped",
			in:   []Resource{{IDRaw: "/x/pe1", PrivateLinkTargetIDs: []string{""}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CollectPrivateLinkEdges(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PRIVATE_LINK_TO = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCollectLBPoolEdges(t *testing.T) {
	t.Parallel()

	const lb = "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.network/loadbalancers/lb1"
	tests := []struct {
		name string
		in   []Resource
		want []LBPoolEdge
	}{
		{
			name: "pool id truncated to lb id, pool is last segment, lowercased",
			in:   []Resource{{IDRaw: "/X/NIC1", LBPoolIDs: []string{tSub + "/Microsoft.Network/loadBalancers/LB1/backendAddressPools/PoolA"}}},
			want: []LBPoolEdge{{SourceID: "/x/nic1", LBID: lb, Pool: "poola"}},
		},
		{
			name: "nic in two pools of one lb gives one edge per pool",
			in: []Resource{{IDRaw: "/x/nic1", LBPoolIDs: []string{
				tSub + "/Microsoft.Network/loadBalancers/LB1/backendAddressPools/poolA",
				tSub + "/Microsoft.Network/loadBalancers/LB1/backendAddressPools/poolB",
			}}},
			want: []LBPoolEdge{{SourceID: "/x/nic1", LBID: lb, Pool: "poola"}, {SourceID: "/x/nic1", LBID: lb, Pool: "poolb"}},
		},
		{
			name: "vmss pool edges collected the same way",
			in:   []Resource{{IDRaw: "/x/VMSS1", Type: armTypeVirtualMachineScaleSet, LBPoolIDs: []string{tSub + "/Microsoft.Network/loadBalancers/LB1/backendAddressPools/kubernetes"}}},
			want: []LBPoolEdge{{SourceID: "/x/vmss1", LBID: lb, Pool: "kubernetes"}},
		},
		{
			name: "blank pool id skipped",
			in:   []Resource{{IDRaw: "/x/nic1", LBPoolIDs: []string{""}}},
		},
		{
			name: "id without backendaddresspools segment skipped, lb never guessed",
			in:   []Resource{{IDRaw: "/x/nic1", LBPoolIDs: []string{tSub + "/Microsoft.Network/loadBalancers/LB1"}}},
		},
		{
			name: "pool id with empty pool name skipped",
			in:   []Resource{{IDRaw: "/x/nic1", LBPoolIDs: []string{tSub + "/Microsoft.Network/loadBalancers/LB1/backendAddressPools/"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CollectLBPoolEdges(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("IN_LB_POOL = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCollectNodePoolAndManagesRGEdges(t *testing.T) {
	t.Parallel()

	aks := Resource{IDRaw: tSub + "/Microsoft.ContainerService/managedClusters/AKS1", Type: "Microsoft.ContainerService/managedClusters", SubscriptionID: "SUB-A", ResourceGroup: "RG-A", NodeResourceGroup: "MC_Node"}
	vmssIn := Resource{IDRaw: "/subscriptions/SUB-A/resourceGroups/MC_NODE/providers/Microsoft.Compute/virtualMachineScaleSets/POOL1", Type: armTypeVirtualMachineScaleSet, SubscriptionID: "sub-a", ResourceGroup: "mc_node"}
	vmssOtherSub := Resource{IDRaw: "/subscriptions/SUB-B/resourceGroups/MC_NODE/providers/Microsoft.Compute/virtualMachineScaleSets/POOL2", Type: armTypeVirtualMachineScaleSet, SubscriptionID: "SUB-B", ResourceGroup: "MC_Node"}
	vmssMRG := Resource{IDRaw: "/subscriptions/SUB-A/resourceGroups/DBX-MRG/providers/Microsoft.Compute/virtualMachineScaleSets/DBX1", Type: armTypeVirtualMachineScaleSet, SubscriptionID: "SUB-A", ResourceGroup: "DBX-MRG"}
	dbx := Resource{IDRaw: tSub + "/Microsoft.Databricks/workspaces/WS1", Type: "microsoft.databricks/workspaces", SubscriptionID: "SUB-A", ManagedResourceGroupID: "/subscriptions/SUB-A/resourceGroups/DBX-MRG"}
	// A non-AKS resource that carries a nodeResourceGroup value must not become a cluster.
	notAKS := Resource{IDRaw: tSubB + "/Microsoft.Other/things/T1", Type: "microsoft.other/things", SubscriptionID: "SUB-A", NodeResourceGroup: "MC_Node"}

	const aksID = "/subscriptions/sub-a/resourcegroups/rg-a/providers/microsoft.containerservice/managedclusters/aks1"
	tests := []struct {
		name      string
		in        []Resource
		wantPools []RelationEdge
		wantRG    []RelationEdge
	}{
		{
			name:      "vmss in node rg, same subscription, case-insensitive",
			in:        []Resource{aks, vmssIn},
			wantPools: []RelationEdge{{SourceID: aksID, TargetID: "/subscriptions/sub-a/resourcegroups/mc_node/providers/microsoft.compute/virtualmachinescalesets/pool1"}},
			wantRG:    []RelationEdge{{SourceID: aksID, TargetID: "/subscriptions/sub-a/resourcegroups/mc_node"}},
		},
		{
			name:   "same-named rg in another subscription is not matched",
			in:     []Resource{aks, vmssOtherSub},
			wantRG: []RelationEdge{{SourceID: aksID, TargetID: "/subscriptions/sub-a/resourcegroups/mc_node"}},
		},
		{
			name: "databricks workspace yields no edge of either kind",
			in:   []Resource{dbx, vmssMRG},
		},
		{
			name: "non-cluster type with nodeResourceGroup yields no edge",
			in:   []Resource{notAKS, vmssIn},
		},
		{
			name: "cluster with blank node rg yields no edge",
			in:   []Resource{{IDRaw: "/x/aks", Type: armTypeManagedCluster, SubscriptionID: "sub-a"}, vmssIn},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CollectNodePoolEdges(tt.in); !reflect.DeepEqual(got, tt.wantPools) {
				t.Errorf("HAS_NODE_POOL = %+v, want %+v", got, tt.wantPools)
			}
			if got := CollectManagesRGEdges(tt.in); !reflect.DeepEqual(got, tt.wantRG) {
				t.Errorf("MANAGES_RG = %+v, want %+v", got, tt.wantRG)
			}
		})
	}
}

func TestCollectVMSSDiskAttachments(t *testing.T) {
	t.Parallel()

	const vmss = "/subscriptions/sub-a/resourcegroups/mc_node/providers/microsoft.compute/virtualmachinescalesets/pool1"
	inst := func(n string, disks ...DiskAttachment) VMSSInstance {
		return VMSSInstance{IDRaw: "/subscriptions/SUB-A/resourceGroups/MC_Node/providers/Microsoft.Compute/virtualMachineScaleSets/POOL1/virtualMachines/" + n, Disks: disks}
	}
	tests := []struct {
		name string
		in   []VMSSInstance
		want []DiskAttachmentEdge
	}{
		{
			name: "instance collapses to vmss, data disk keeps lun and caching, ids lowercased",
			in:   []VMSSInstance{inst("3", DiskAttachment{LUN: 2, Caching: "ReadOnly", DiskID: "/X/Disks/PVC-1"})},
			want: []DiskAttachmentEdge{{VMResourceID: vmss, DiskResourceID: "/x/disks/pvc-1", LUN: 2, Caching: "ReadOnly"}},
		},
		{
			name: "os disk carried with lun -1",
			in:   []VMSSInstance{inst("0", DiskAttachment{LUN: -1, Caching: "ReadWrite", DiskID: "/x/disks/OS0"})},
			want: []DiskAttachmentEdge{{VMResourceID: vmss, DiskResourceID: "/x/disks/os0", LUN: -1, Caching: "ReadWrite"}},
		},
		{
			name: "two instances collapse onto one vmss, one edge per disk",
			in:   []VMSSInstance{inst("0", DiskAttachment{LUN: 0, DiskID: "/x/d0"}), inst("1", DiskAttachment{LUN: 0, DiskID: "/x/d1"})},
			want: []DiskAttachmentEdge{{VMResourceID: vmss, DiskResourceID: "/x/d0"}, {VMResourceID: vmss, DiskResourceID: "/x/d1"}},
		},
		{
			name: "blank disk id skipped",
			in:   []VMSSInstance{inst("0", DiskAttachment{LUN: 0, DiskID: ""})},
		},
		{
			name: "instance id without /virtualmachines/ skipped",
			in:   []VMSSInstance{{IDRaw: "/x/virtualMachineScaleSets/pool1", Disks: []DiskAttachment{{DiskID: "/x/d0"}}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CollectVMSSDiskAttachments(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ATTACHES_DISK (vmss) = %+v, want %+v", got, tt.want)
			}
		})
	}
}
