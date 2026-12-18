package azure

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const relationsDir = "testdata/arg-relations"

// normalizeKQL collapses all whitespace runs to one space.
func normalizeKQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// The queries the code sends must be the ones verified against the real ARG API
// (the .kql files under testdata/arg-relations).
func TestRelationQueriesEqualVerifiedKQL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		file  string
		query string
	}{
		{"resources.kql", resourcesQuery},
		{"computeresources.kql", computeResourcesQuery},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			b, err := os.ReadFile(filepath.Join(relationsDir, tt.file))
			if err != nil {
				t.Fatalf("reading %s: %v", tt.file, err)
			}
			if got, want := normalizeKQL(tt.query), normalizeKQL(string(b)); got != want {
				t.Fatalf("query differs from verified %s:\n got: %s\nwant: %s", tt.file, got, want)
			}
		})
	}
}

// loadRelationRows reads the data rows of a synthetic ARG envelope.
func loadRelationRows(t *testing.T, file string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(relationsDir, file))
	if err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	return env.Data
}

// relationsServer serves the synthetic resources / computeresources rows, chosen by
// the query the client sends, and fails the test on any other query.
func relationsServer(t *testing.T) *httptest.Server {
	t.Helper()
	byQuery := map[string][]map[string]any{
		resourcesQuery:        loadRelationRows(t, "resources.json"),
		computeResourcesQuery: loadRelationRows(t, "computeresources.json"),
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading body: %v", err)
			return
		}
		var req queryRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("decoding request: %v", err)
			return
		}
		data, ok := byQuery[req.Query]
		if !ok {
			t.Errorf("unexpected query: %s", req.Query)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		encode(t, w, queryResponse{TotalRecords: int64(len(data)), Count: int64(len(data)), ResultTruncated: "false", Data: data})
	}))
}

// Decodes the synthetic three-subscription estate through the real fetch path and
// runs the collectors. The fixtures keep the shape ARG returns (mixed-case ids, 1/0
// numbers for booleans, lowercase data-disk ids in computeresources); the counts are
// derived by hand from the fixtures.
func TestRelationFixtures_DecodeAndCollect(t *testing.T) {
	t.Parallel()

	srv := relationsServer(t)
	defer srv.Close()
	client := newTestClient(t, srv, 1000)

	resources, err := client.FetchResources(context.Background(), "mg")
	if err != nil {
		t.Fatalf("FetchResources: %v", err)
	}
	if len(resources) != 53 {
		t.Fatalf("decoded %d resources, want 53", len(resources))
	}
	instances, err := client.FetchVMSSInstances(context.Background(), "mg")
	if err != nil {
		t.Fatalf("FetchVMSSInstances: %v", err)
	}
	if len(instances) != 5 {
		t.Fatalf("decoded %d vmss instances, want 5", len(instances))
	}

	// Other types decode cleanly: a relation field is only ever filled for its owner type.
	owner := map[string]bool{
		"microsoft.compute/virtualmachines":         true,
		"microsoft.network/networkinterfaces":       true,
		"microsoft.network/privateendpoints":        true,
		"microsoft.compute/virtualmachinescalesets": true,
	}
	for _, r := range resources {
		if owner[strings.ToLower(r.Type)] {
			continue
		}
		if r.NICIDs != nil || r.PublicIPIDs != nil || r.LBPoolIDs != nil || r.PrivateLinkTargetIDs != nil {
			t.Fatalf("non-owner type %s decoded relation targets: %+v", r.Type, r)
		}
	}

	hasNIC, usesPublicIP := model.CollectNICEdges(resources)
	lbEdges := model.CollectLBPoolEdges(resources)
	nicLBs, vmssLBs := map[string]struct{}{}, map[string]struct{}{}
	var nicPool, vmssPool int
	byType := make(map[string]string, len(resources))
	for _, r := range resources {
		byType[strings.ToLower(r.IDRaw)] = strings.ToLower(r.Type)
	}
	for _, e := range lbEdges {
		switch byType[e.SourceID] {
		case "microsoft.network/networkinterfaces":
			nicPool++
			nicLBs[e.LBID] = struct{}{}
		case "microsoft.compute/virtualmachinescalesets":
			vmssPool++
			vmssLBs[e.LBID] = struct{}{}
		default:
			t.Fatalf("IN_LB_POOL edge from unexpected source %s", e.SourceID)
		}
		if strings.Contains(e.LBID, "backendaddresspools") || e.Pool == "" {
			t.Fatalf("pool id not truncated: %+v", e)
		}
	}

	vmssDisks := model.CollectVMSSDiskAttachments(instances)
	var osDisks int
	vmssWithDisks := map[string]struct{}{}
	for _, e := range vmssDisks {
		if e.LUN == OSDiskLUN {
			osDisks++
			// AKS node OS disks are not in the resources set: these edges dangle.
			if _, ok := byType[e.DiskResourceID]; ok {
				t.Fatalf("vmss os disk %s is in resources; the dangling-edge case is lost", e.DiskResourceID)
			}
		}
		vmssWithDisks[e.VMResourceID] = struct{}{}
		if byType[e.VMResourceID] != "microsoft.compute/virtualmachinescalesets" {
			t.Fatalf("vmss disk edge source %s is not a vmss in resources", e.VMResourceID)
		}
	}

	checks := []struct {
		name      string
		got, want int
	}{
		// vm-app-01, vm-app-02, vm-dev-01; nic-pe-aks-prod has no VM.
		{"HAS_NIC (VM -> NIC)", len(hasNIC), 3},
		// nic-app-01, nic-dev-01; the other PIPs sit on an LB frontend or are orphaned.
		{"USES_PUBLIC_IP (NIC -> PIP)", len(usesPublicIP), 2},
		// nic-app-02 sits in two pools of lb-app: two edges, one LB.
		{"IN_LB_POOL from NICs", nicPool, 3},
		{"LBs reached from NICs", len(nicLBs), 1},
		// vmss-system is in kubernetes and kubernetes-ilb (same pool name); the
		// LB name kubernetes exists in two node RGs, so the LB id must carry RG and sub.
		{"IN_LB_POOL from VMSS", vmssPool, 4},
		{"LBs reached from VMSS", len(vmssLBs), 3},
		// AKS (management), storage blob, cross-subscription Key Vault, PLS (groupIds []).
		{"PRIVATE_LINK_TO", len(model.CollectPrivateLinkEdges(resources)), 4},
		{"HAS_NODE_POOL", len(model.CollectNodePoolEdges(resources)), 3},
		// Two AKS clusters; the Databricks managedResourceGroupId must not count.
		{"MANAGES_RG", len(model.CollectManagesRGEdges(resources)), 2},
		// pvc-1..pvc-4 attached through instance dataDisks; pvc-5 is an orphaned PV.
		{"ATTACHES_DISK vmss data", len(vmssDisks) - osDisks, 4},
		{"ATTACHES_DISK vmss os (LUN -1)", osDisks, 5},
		{"VMSS carrying instance disks", len(vmssWithDisks), 3},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}

	// ARG returns pipUnassociated as a number (1/0); the fixture has exactly 2 rows with 1.
	var unassociated int
	for _, r := range resources {
		if r.PublicIPUnassociated {
			unassociated++
			if !strings.EqualFold(r.Type, "microsoft.network/publicipaddresses") {
				t.Fatalf("non public-ip %s decoded as unassociated", r.Type)
			}
		}
	}
	if unassociated != 2 {
		t.Errorf("unassociated public IPs = %d, want 2", unassociated)
	}

	// Every collected id is lowercase.
	all := append(append([]model.RelationEdge{}, hasNIC...), usesPublicIP...)
	for _, e := range all {
		if e.SourceID != strings.ToLower(e.SourceID) || e.TargetID != strings.ToLower(e.TargetID) {
			t.Fatalf("edge not lowercased: %+v", e)
		}
	}
}

func TestAsBool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   any
		want bool
	}{
		{"json true", true, true},
		{"json false", false, false},
		{"number 1", float64(1), true},
		{"number 0", float64(0), false},
		{"nil", nil, false},
		{"string", "true", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := asBool(tt.in); got != tt.want {
				t.Errorf("asBool(%v) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// A failed computeresources query surfaces as an error (the sync treats it as fatal).
func TestFetchVMSSInstances_FailsLoudOnTruncation(t *testing.T) {
	t.Parallel()

	as := &argServer{corpus: makeCorpus(3), pageSize: 1000, truncateWithoutToken: true}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	if _, err := newTestClient(t, srv, 1000).FetchVMSSInstances(context.Background(), "mg"); err == nil {
		t.Fatal("expected an error from a truncated computeresources fetch, got nil")
	}
}
