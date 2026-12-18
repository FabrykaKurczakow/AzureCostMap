package model

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestEnrichFindings_WritesFactsIntoEnrichedKinds(t *testing.T) {
	t.Parallel()

	const (
		pip  = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.network/publicipaddresses/pip1"
		disk = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/d1"
		vm   = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1"
	)
	waste := Recommendation{Currency: "EUR", Kind: KindReservationWaste, TargetResourceID: "order-1", DetailJSON: `{"waste_amount":5}`}
	in := []Recommendation{
		{Kind: KindOrphan, TargetResourceID: pip, DetailJSON: `{"cost_line_count":0,"guidance":"g"}`},
		{Kind: KindDiskRetier, TargetResourceID: disk, Savings: 7, Currency: "EUR", DetailJSON: `{"target_type":"standard-ssd"}`},
		{Kind: KindUnderReservedResource, TargetResourceID: vm, Currency: "EUR", DetailJSON: `{"ondemand_cost_amount":204.38}`},
		waste,
	}
	contexts := map[string]FindingContext{
		pip:  {Found: true},
		disk: {Found: true, Bill: NewMoney(30.5, "EUR"), ReservationLines: 2},
		vm:   {Found: true, Bill: NewMoney(204.5, "EUR"), SavingsPlanLines: 1, ComputeReservationLines: 9},
	}

	out, err := EnrichFindings(in, contexts, FindingInventory{})
	if err != nil {
		t.Fatalf("EnrichFindings: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("got %d findings, want %d", len(out), len(in))
	}

	type facts struct {
		Bill     *float64 `json:"bill_amount"`
		Res      *int     `json:"reservation_lines"`
		SP       *int     `json:"savings_plan_lines"`
		Guidance string   `json:"guidance"`
		Target   string   `json:"target_type"`
		Ondemand float64  `json:"ondemand_cost_amount"`
	}
	tests := []struct {
		name       string
		i          int
		bill       float64
		res, sp    int
		checkExtra func(facts) bool
	}{
		{"orphan with no lines gets zeros", 0, 0, 0, 0, func(f facts) bool { return f.Guidance == "g" }},
		{"disk-retier", 1, 30.5, 2, 0, func(f facts) bool { return f.Target == "standard-ssd" }},
		{"estimator", 2, 204.5, 0, 1, func(f facts) bool { return f.Ondemand == 204.38 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var f facts
			if err := json.Unmarshal([]byte(out[tt.i].DetailJSON), &f); err != nil {
				t.Fatalf("decoding detail: %v", err)
			}
			if f.Bill == nil || f.Res == nil || f.SP == nil {
				t.Fatalf("missing a fact key: %s", out[tt.i].DetailJSON)
			}
			if *f.Bill != tt.bill || *f.Res != tt.res || *f.SP != tt.sp {
				t.Errorf("facts = bill %v res %d sp %d, want %v %d %d", *f.Bill, *f.Res, *f.SP, tt.bill, tt.res, tt.sp)
			}
			if !tt.checkExtra(f) {
				t.Errorf("existing detail keys lost: %s", out[tt.i].DetailJSON)
			}
		})
	}

	if out[3] != waste {
		t.Errorf("reservation-waste finding changed: %+v", out[3])
	}
	if in[0].DetailJSON != `{"cost_line_count":0,"guidance":"g"}` {
		t.Errorf("input mutated: %s", in[0].DetailJSON)
	}
}

// TestEnrichFindings_PostgreSQLCountsComputeReservationsOnly: a PostgreSQL estimator
// finding with a storage reservation line only shows reservation_lines 0; a VM with the
// same context shows all its reservation lines.
func TestEnrichFindings_PostgreSQLCountsComputeReservationsOnly(t *testing.T) {
	t.Parallel()
	fc := FindingContext{Found: true, Bill: NewMoney(120, "EUR"), ReservationLines: 1, ComputeReservationLines: 0}
	out, err := EnrichFindings([]Recommendation{
		{Kind: KindUnderReservedResource, TargetResourceID: "/pg", Currency: "EUR", DetailJSON: `{"type":"microsoft.dbforpostgresql/flexibleservers","compute_ondemand_amount":80}`},
		{Kind: KindUnderReservedResource, TargetResourceID: "/vm", Currency: "EUR", DetailJSON: `{"type":"microsoft.compute/virtualmachines","ondemand_cost_amount":80}`},
	}, map[string]FindingContext{"/pg": fc, "/vm": fc}, FindingInventory{})
	if err != nil {
		t.Fatalf("EnrichFindings: %v", err)
	}
	for i, want := range []int{0, 1} {
		var d struct {
			Res int `json:"reservation_lines"`
		}
		if err := json.Unmarshal([]byte(out[i].DetailJSON), &d); err != nil {
			t.Fatalf("decoding detail: %v", err)
		}
		if d.Res != want {
			t.Errorf("%s reservation_lines = %d, want %d", out[i].TargetResourceID, d.Res, want)
		}
	}
}

// TestEnrichFindings_AKSOrphans: an orphan in a node resource group an AKS cluster
// manages gets the cluster's name and Kubernetes guidance, and an AKS disk its PVC
// fields from its tags; a disk that is not AKS-managed gets no PVC fields even with
// the tags; other kinds and other RGs are untouched.
func TestEnrichFindings_AKSOrphans(t *testing.T) {
	t.Parallel()

	const (
		clusterID = "/subscriptions/s1/resourcegroups/rg-aks/providers/microsoft.containerservice/managedclusters/aks-prod"
		aksDisk   = "/subscriptions/S1/resourceGroups/MC_Nodes/providers/Microsoft.Compute/disks/pvc-1"
		aksPIP    = "/subscriptions/s1/resourcegroups/mc_nodes/providers/microsoft.network/publicipaddresses/kubernetes-a1"
		plainDisk = "/subscriptions/s1/resourcegroups/apps/providers/microsoft.compute/disks/data-0"
		otherSub  = "/subscriptions/s2/resourcegroups/mc_nodes/providers/microsoft.compute/disks/pvc-2"
		retier    = "/subscriptions/s1/resourcegroups/mc_nodes/providers/microsoft.compute/disks/pvc-3"
	)
	pvcTags := map[string]any{"kubernetes.io-created-for-pvc-namespace": "ns-a", "kubernetes.io-created-for-pvc-name": "claim-a"}
	inv := NewFindingInventory([]Resource{
		{IDRaw: clusterID, Name: "AKS-Prod"},
		{IDRaw: aksDisk, Tags: pvcTags},
		{IDRaw: plainDisk, Tags: map[string]any{"kubernetes.io-created-for-pvc-namespace": "ns-b", "kubernetes.io-created-for-pvc-name": "claim-b"}},
	}, []RelationEdge{{SourceID: clusterID, TargetID: "/subscriptions/s1/resourcegroups/mc_nodes"}})

	in := []Recommendation{
		{Kind: KindOrphan, TargetResourceID: aksDisk, DetailJSON: `{"guidance":"g"}`},
		{Kind: KindOrphan, TargetResourceID: aksPIP, DetailJSON: `{"guidance":"g"}`},
		{Kind: KindOrphan, TargetResourceID: plainDisk, DetailJSON: `{"guidance":"g"}`, AKSCluster: "was-aks-last-run"},
		{Kind: KindOrphan, TargetResourceID: otherSub, DetailJSON: `{"guidance":"g"}`},
		{Kind: KindDiskRetier, TargetResourceID: retier, DetailJSON: `{"guidance":"g"}`},
	}
	contexts := map[string]FindingContext{}
	for _, r := range in {
		contexts[r.TargetResourceID] = FindingContext{Found: true, Bill: NewMoney(4.5, "EUR")}
	}
	for i := range in {
		in[i].Currency = "EUR"
	}
	out, err := EnrichFindings(in, contexts, inv)
	if err != nil {
		t.Fatalf("EnrichFindings: %v", err)
	}

	type detail struct {
		Guidance     string   `json:"guidance"`
		PVCNamespace *string  `json:"pvc_namespace"`
		PVCName      *string  `json:"pvc_name"`
		Bill         *float64 `json:"bill_amount"`
	}
	tests := []struct {
		name          string
		i             int
		cluster       string
		guidance      string // exact
		pvcNS, pvcNam string // "" means both keys absent
	}{
		{"AKS disk", 0, "AKS-Prod",
			"advisory only: managed by AKS cluster AKS-Prod; check the PersistentVolumeClaim in Kubernetes and delete it there if unused, not in the portal",
			"ns-a", "claim-a"},
		{"AKS public IP", 1, "AKS-Prod",
			"advisory only: managed by AKS cluster AKS-Prod; check the Kubernetes object that owns it (e.g. a Service of type LoadBalancer) and remove it there if unused, not in the portal",
			"", ""},
		{"plain disk keeps delete guidance, clears a stale cluster, no PVC without AKS", 2, "", "g", "", ""},
		{"same RG name in another subscription", 3, "", "g", "", ""},
		{"disk-retier is never AKS-managed", 4, "", "g", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := out[tt.i]
			if r.AKSCluster != tt.cluster {
				t.Errorf("AKSCluster = %q, want %q", r.AKSCluster, tt.cluster)
			}
			var d detail
			if err := json.Unmarshal([]byte(r.DetailJSON), &d); err != nil {
				t.Fatalf("decoding detail: %v", err)
			}
			if d.Guidance != tt.guidance {
				t.Errorf("guidance = %q, want %q", d.Guidance, tt.guidance)
			}
			if tt.pvcNS == "" {
				if d.PVCNamespace != nil || d.PVCName != nil {
					t.Errorf("PVC keys present: %s", r.DetailJSON)
				}
			} else if d.PVCNamespace == nil || d.PVCName == nil || *d.PVCNamespace != tt.pvcNS || *d.PVCName != tt.pvcNam {
				t.Errorf("PVC = %s, want %s/%s", r.DetailJSON, tt.pvcNS, tt.pvcNam)
			}
			if d.Bill == nil || *d.Bill != 4.5 {
				t.Errorf("bill_amount lost: %s", r.DetailJSON)
			}
		})
	}
}

// TestPVCFromTags: both values must be valid DNS-1123 names (namespace a label of at
// most 63, claim a subdomain of at most 253), or neither is returned.
func TestPVCFromTags(t *testing.T) {
	t.Parallel()

	label63 := strings.Repeat("a", 63)
	sub253 := strings.Repeat(strings.Repeat("b", 63)+".", 3) + strings.Repeat("c", 61) // 4*63+1 = 253
	tests := []struct {
		name   string
		ns, cl any
		ok     bool
	}{
		{"valid", "ns-a", "claim-a", true},
		{"claim with dots", "ns-b", "claim.part-b.part-c-1", true},
		{"63-char namespace", label63, "c", true},
		{"253-char claim", "ns", sub253, true},
		{"64-char namespace", label63 + "a", "c", false},
		{"254-char claim", "ns", sub253 + "c", false},
		{"uppercase namespace", "RC", "c", false},
		{"uppercase claim", "rc", "Data", false},
		{"leading hyphen", "-rc", "c", false},
		{"trailing hyphen", "rc", "c-", false},
		{"namespace with a dot", "r.c", "c", false},
		{"empty namespace", "", "c", false},
		{"empty claim", "rc", "", false},
		{"semicolon", "rc", "c;rm -rf", false},
		{"space", "rc ", "c", false},
		{"double dot in claim", "rc", "a..b", false},
		{"trailing newline", "rc", "c\n", false},
		{"non-string value", 5, "c", false},
		{"missing namespace", nil, "c", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tags := map[string]any{"kubernetes.io-created-for-pvc-name": tt.cl}
			if tt.ns != nil {
				tags["kubernetes.io-created-for-pvc-namespace"] = tt.ns
			}
			ns, cl, ok := pvcFromTags(tags)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok && (ns != "" || cl != "") {
				t.Errorf("invalid input returned %q/%q, want both empty", ns, cl)
			}
			if ok && (ns != tt.ns || cl != tt.cl) {
				t.Errorf("got %q/%q, want %v/%v", ns, cl, tt.ns, tt.cl)
			}
		})
	}
}

func TestEnrichFindings_TargetNotInGraphFails(t *testing.T) {
	t.Parallel()
	_, err := EnrichFindings([]Recommendation{{Kind: KindDiskRetier, TargetResourceID: "/gone", DetailJSON: `{}`}},
		map[string]FindingContext{"/gone": {Found: false}}, FindingInventory{})
	if err == nil || !strings.Contains(err.Error(), "finding target not in graph: /gone") {
		t.Fatalf("err = %v, want finding target not in graph: /gone", err)
	}
}

func TestEnrichFindings_MissingContextFails(t *testing.T) {
	t.Parallel()
	_, err := EnrichFindings([]Recommendation{{Kind: KindOrphan, TargetResourceID: "/x", DetailJSON: `{}`}}, map[string]FindingContext{}, FindingInventory{})
	if err == nil {
		t.Fatal("want an error for a finding with no context")
	}
}

func TestFindingContextIDs_DistinctEnrichedTargets(t *testing.T) {
	t.Parallel()
	got := FindingContextIDs([]Recommendation{
		{Kind: KindOrphan, TargetResourceID: "/a"},
		{Kind: KindDiskRetier, TargetResourceID: "/b"},
		{Kind: KindUnderReservedResource, TargetResourceID: "/a"},
		{Kind: KindReservationWaste, TargetResourceID: "/c"},
		{Kind: KindSavingsPlanContext, TargetResourceID: "/d"},
	})
	if strings.Join(got, ",") != "/a,/b" {
		t.Fatalf("ids = %v, want [/a /b]", got)
	}
}

func TestCheckBillGuard(t *testing.T) {
	t.Parallel()

	const pgType = "microsoft.dbforpostgresql/flexibleservers"
	tests := []struct {
		name      string
		rec       Recommendation
		wantGuard bool // ErrBillGuard
		wantErr   bool // any error
	}{
		{"orphan over the bill fails", Recommendation{Currency: "EUR", Kind: KindOrphan, Savings: 10.02, DetailJSON: `{"bill_amount":10}`}, true, true},
		{"orphan equal to the bill passes", Recommendation{Currency: "EUR", Kind: KindOrphan, Savings: 10, DetailJSON: `{"bill_amount":10}`}, false, false},
		{"one cent over is tolerated", Recommendation{Currency: "EUR", Kind: KindOrphan, Savings: 10.01, DetailJSON: `{"bill_amount":10}`}, false, false},
		{"zero bill with zero saving passes", Recommendation{Currency: "EUR", Kind: KindOrphan, Savings: 0, DetailJSON: `{"bill_amount":0,"cost_line_count":0}`}, false, false},
		{"zero bill with a saving fails", Recommendation{Currency: "EUR", Kind: KindOrphan, Savings: 0.5, DetailJSON: `{"bill_amount":0}`}, true, true},
		{"retier over the bill fails", Recommendation{Currency: "EUR", Kind: KindDiskRetier, Savings: 31, DetailJSON: `{"bill_amount":30.5}`}, true, true},
		{"retier under the bill passes", Recommendation{Currency: "EUR", Kind: KindDiskRetier, Savings: 12.2, DetailJSON: `{"bill_amount":30.5}`}, false, false},
		{"retier without bill_amount fails", Recommendation{Currency: "EUR", Kind: KindDiskRetier, Savings: 1, DetailJSON: `{}`}, false, true},
		{"estimator VM over its anchor fails", Recommendation{Currency: "EUR", Kind: KindUnderReservedResource, Savings: 40, DetailJSON: `{"type":"microsoft.compute/virtualmachines","ondemand_cost_amount":38,"bill_amount":500}`}, true, true},
		{"estimator VM under its anchor passes", Recommendation{Currency: "EUR", Kind: KindUnderReservedResource, Savings: 14.6, DetailJSON: `{"type":"microsoft.compute/virtualmachines","ondemand_cost_amount":38,"bill_amount":0}`}, false, false},
		{"estimator PG uses compute_ondemand_amount", Recommendation{Currency: "EUR", Kind: KindUnderReservedResource, Savings: 20, DetailJSON: `{"type":"` + pgType + `","ondemand_cost_amount":0,"compute_ondemand_amount":50}`}, false, false},
		{"estimator PG over compute_ondemand_amount fails", Recommendation{Currency: "EUR", Kind: KindUnderReservedResource, Savings: 60, DetailJSON: `{"type":"` + pgType + `","ondemand_cost_amount":100,"compute_ondemand_amount":50}`}, true, true},
		{"other kinds are not checked", Recommendation{Currency: "EUR", Kind: KindReservationWaste, Savings: 1000, DetailJSON: `{}`}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckBillGuard([]Recommendation{tt.rec})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if errors.Is(err, ErrBillGuard) != tt.wantGuard {
				t.Fatalf("errors.Is(err, ErrBillGuard) = %v, want %v (err %v)", !tt.wantGuard, tt.wantGuard, err)
			}
		})
	}
}

// TestCheckBillGuard_NonFiniteSavingFailsWithoutPanic: NewMoney panics on NaN/Inf, so the
// guard must return an error first.
func TestCheckBillGuard_NonFiniteSavingFailsWithoutPanic(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := CheckBillGuard([]Recommendation{{Kind: KindOrphan, Savings: v, Currency: "EUR", DetailJSON: `{"bill_amount":10}`}}); err == nil {
			t.Errorf("saving %v: want an error", v)
		}
	}
}

func TestCheckBillGuard_ErrorNamesKeyKindSavingAndLimit(t *testing.T) {
	t.Parallel()
	err := CheckBillGuard([]Recommendation{{Key: "k123", Kind: KindDiskRetier, Savings: 31.4, Currency: "EUR", DetailJSON: `{"bill_amount":30.5}`}})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, s := range []string{"k123", KindDiskRetier, "31.40 EUR", "30.50 EUR"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not name %q", err, s)
		}
	}
}

// TestEnrichFindings_BillCurrencyMismatch: a finding whose bill is in another currency
// fails loud instead of comparing amounts across currencies.
func TestEnrichFindings_BillCurrencyMismatch(t *testing.T) {
	t.Parallel()
	_, err := EnrichFindings(
		[]Recommendation{{Kind: KindDiskRetier, TargetResourceID: "/d", Currency: "EUR", DetailJSON: `{}`}},
		map[string]FindingContext{"/d": {Found: true, Bill: NewMoney(10, "PLN")}}, FindingInventory{})
	if !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("err = %v, want ErrCurrencyMismatch", err)
	}
}

// TestCheckBillGuard_JPYTolerance: the tolerance is one minor unit of the finding's
// currency, so a JPY saving one yen over its bill passes and two yen over fails.
func TestCheckBillGuard_JPYTolerance(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		saving  float64
		wantErr bool
	}{
		{"one yen over passes", 1001, false},
		{"two yen over fails", 1002, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckBillGuard([]Recommendation{{Kind: KindOrphan, Savings: tt.saving, Currency: "JPY", DetailJSON: `{"bill_amount":1000}`}})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestCheckBillGuard_BlankCurrencyFails: an enriched finding with no currency fails.
func TestCheckBillGuard_BlankCurrencyFails(t *testing.T) {
	t.Parallel()
	if err := CheckBillGuard([]Recommendation{{Kind: KindOrphan, Savings: 1, DetailJSON: `{"bill_amount":10}`}}); !errors.Is(err, ErrNoCurrency) {
		t.Fatalf("err = %v, want ErrNoCurrency", err)
	}
}
