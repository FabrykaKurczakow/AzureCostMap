//go:build integration

package neo4j

import (
	"context"
	"sort"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_DiskSpecsAndAttachments proves disk inventory end to end against a
// live Neo4j: disk perf specs persist on the disk node, and the VM→disk ATTACHES_DISK edges
// (lun, caching) are created and yield the right-sizing target tuple.
func TestIntegration_DiskSpecsAndAttachments(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		vmID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
		d0ID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d0"
		osID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/osdisk"
	)
	resources := []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Name: "vm1", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: d0ID, IDRaw: d0ID, Name: "d0", Type: "microsoft.compute/disks", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}",
			DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30", BurstingEnabled: true},
		{ResourceID: osID, IDRaw: osID, Name: "osdisk", Type: "microsoft.compute/disks", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}",
			DiskSizeGB: 128, DiskIOPSReadWrite: 500, DiskMBpsReadWrite: 100, DiskTier: "P10"},
	}
	if err := st.UpsertResources(ctx, resources, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	edges := []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: d0ID, LUN: 0, Caching: "None"},
		{VMResourceID: vmID, DiskResourceID: osID, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: vmID, DiskResourceID: "/subscriptions/s1/.../ghost", LUN: 9, Caching: "None"}, // missing node → no edge
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, edges, run); err != nil {
		t.Fatalf("upsert disk attachments: %v", err)
	}

	// Disk perf specs persisted on the d0 disk node.
	specs := readDiskSpecs(t, st, d0ID)
	if specs.sizeGB != 1024 || specs.iops != 5000 || specs.mbps != 200 || specs.tier != "P30" || !specs.bursting {
		t.Fatalf("d0 specs = %+v, want 1024/5000/200/P30/true", specs)
	}

	// ATTACHES_DISK edges yield the (lun, disk, caching) target tuples; the ghost edge
	// (missing disk node) was NOT fabricated.
	got := readAttachments(t, st, vmID)
	if len(got) != 2 {
		t.Fatalf("got %d attachments, want 2 (ghost edge must not be fabricated): %+v", len(got), got)
	}
	// Sorted by lun: -1 (osdisk, ReadWrite) then 0 (d0, None).
	if got[0].lun != -1 || got[0].diskID != osID || got[0].caching != "ReadWrite" {
		t.Errorf("os attachment = %+v, want lun -1 / osdisk / ReadWrite", got[0])
	}
	if got[1].lun != 0 || got[1].diskID != d0ID || got[1].caching != "None" {
		t.Errorf("data attachment = %+v, want lun 0 / d0 / None", got[1])
	}
}

type diskSpecs struct {
	sizeGB   int64
	iops     int64
	mbps     int64
	tier     string
	bursting bool
}

func readDiskSpecs(t *testing.T, st *Store, resourceID string) diskSpecs {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	res, err := session.Run(context.Background(),
		`MATCH (d:AzureResource {resource_id: $id}) RETURN d.disk_size_gb AS s, d.disk_iops_read_write AS i, d.disk_mbps_read_write AS m, d.disk_tier AS t, d.bursting_enabled AS b`,
		map[string]any{"id": resourceID})
	if err != nil {
		t.Fatalf("disk specs query: %v", err)
	}
	rec, err := res.Single(context.Background())
	if err != nil {
		t.Fatalf("reading disk specs: %v", err)
	}
	get := func(k string) any { v, _ := rec.Get(k); return v }
	return diskSpecs{
		sizeGB:   get("s").(int64),
		iops:     get("i").(int64),
		mbps:     get("m").(int64),
		tier:     get("t").(string),
		bursting: get("b").(bool),
	}
}

type attachment struct {
	lun     int64
	diskID  string
	caching string
}

func readAttachments(t *testing.T, st *Store, vmID string) []attachment {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	res, err := session.Run(context.Background(),
		`MATCH (vm:AzureResource {resource_id: $vm})-[r:ATTACHES_DISK]->(d:AzureResource) RETURN r.lun AS lun, d.resource_id AS disk, r.caching AS caching`,
		map[string]any{"vm": vmID})
	if err != nil {
		t.Fatalf("attachments query: %v", err)
	}
	recs, err := res.Collect(context.Background())
	if err != nil {
		t.Fatalf("collecting attachments: %v", err)
	}
	out := make([]attachment, 0, len(recs))
	for _, rec := range recs {
		lun, _ := rec.Get("lun")
		disk, _ := rec.Get("disk")
		caching, _ := rec.Get("caching")
		out = append(out, attachment{lun: lun.(int64), diskID: disk.(string), caching: caching.(string)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].lun < out[j].lun })
	return out
}
