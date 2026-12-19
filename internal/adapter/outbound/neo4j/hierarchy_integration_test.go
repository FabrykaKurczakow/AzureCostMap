//go:build integration

package neo4j

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/focuscsv"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

const hierMonth = "2026-05"

// recordHierarchyKeys records keys (with env_tag_key "environment") on the :Tenant
// "tenant" that seedRun also writes, as a sync's guard does, so the tree and export
// services can read the level names. wipe removes the tenant and with it the keys.
func recordHierarchyKeys(t *testing.T, st *Store, keys []string) {
	t.Helper()
	sig := model.HierarchySignature{EnvTagKey: "environment", Keys: keys}
	if err := st.RecordHierarchy(context.Background(), "tenant", sig); err != nil {
		t.Fatalf("recording hierarchy keys: %v", err)
	}
}

// stopAzure is an AzureSource whose first call fails with errStopSync, so a sync that
// gets past its hierarchy guard returns that error without fetching anything. Any other
// method panics (the embedded nil interface): the guard tests never reach them.
type stopAzure struct{ port.AzureSource }

var errStopSync = errors.New("stop: guard passed")

func (stopAzure) ListSubscriptions(context.Context) ([]model.Subscription, error) {
	return nil, errStopSync
}

// TestIntegration_HierarchySignatureRoundTrip: no signature → not found; a recorded
// signature reads back on both readers; an empty key list (0 levels) is stored as an
// empty list, found with no keys; HierarchyState reports whether resources exist.
func TestIntegration_HierarchySignatureRoundTrip(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	if keys, found, err := st.HierarchyKeys(ctx); err != nil || found || keys != nil {
		t.Fatalf("no signature: keys=%v found=%v err=%v, want not found", keys, found, err)
	}
	if state, err := st.HierarchyState(ctx); err != nil || state.Found || state.HasResources {
		t.Fatalf("empty graph: state=%+v err=%v, want nothing recorded and no resources", state, err)
	}
	want := model.HierarchySignature{EnvTagKey: "env", Keys: []string{"solution", "component"}}
	if err := st.RecordHierarchy(ctx, "tenant", want); err != nil {
		t.Fatalf("record: %v", err)
	}
	if keys, found, err := st.HierarchyKeys(ctx); err != nil || !found || !slices.Equal(keys, want.Keys) {
		t.Fatalf("after record: keys=%v found=%v err=%v", keys, found, err)
	}
	if state, err := st.HierarchyState(ctx); err != nil || !state.Found || !state.Recorded.Equal(want) || state.HasResources {
		t.Fatalf("after record: state=%+v err=%v, want %+v and no resources", state, err, want)
	}

	// A nil Keys (0 levels) is written as an empty list, not null.
	if err := st.RecordHierarchy(ctx, "tenant", model.HierarchySignature{EnvTagKey: "env"}); err != nil {
		t.Fatalf("record 0 levels: %v", err)
	}
	raw := runCypher(t, st, `MATCH (t:Tenant {tenant_id: 'tenant'}) RETURN t.hierarchy_keys`, nil)
	if list, ok := raw.([]any); !ok || len(list) != 0 {
		t.Fatalf("hierarchy_keys = %#v, want a stored empty list", raw)
	}
	keys, found, err := st.HierarchyKeys(ctx)
	if err != nil || !found || keys == nil || len(keys) != 0 {
		t.Fatalf("0 levels: keys=%#v found=%v err=%v, want found with an empty non-nil list", keys, found, err)
	}

	seedRun(t, st, "run-1", time.Now().UTC(), []string{"a"})
	if state, err := st.HierarchyState(ctx); err != nil || !state.HasResources {
		t.Fatalf("after seeding: state=%+v err=%v, want HasResources", state, err)
	}
}

// guardSync builds a SyncService over st whose Azure source stops right after the
// hierarchy guard, configured with env and levels.
func guardSync(st *Store, env string, levels ...string) *service.SyncService {
	c := model.Classification{EnvTagKey: env, Levels: []model.HierarchyLevel{}}
	for _, l := range levels {
		c.Levels = append(c.Levels, model.HierarchyLevel{Tag: l})
	}
	cfg := service.SyncConfig{TenantID: "tenant", Classification: c}
	return service.NewSyncService(stopAzure{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, st, st, st, st, cfg, zerolog.Nop())
}

// assertNothingWritten fails when the refused sync touched the graph: the tenant still
// carries want (or no tenant exists when want is nil) and no :SyncRun was recorded.
func assertNothingWritten(t *testing.T, st *Store, want *model.HierarchySignature, resources int64) {
	t.Helper()
	state, err := st.HierarchyState(context.Background())
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	if (want == nil) == state.Found || (want != nil && !state.Recorded.Equal(*want)) {
		t.Fatalf("recorded signature %+v (found %v) after a refused sync, want %+v", state.Recorded, state.Found, want)
	}
	if n := runCypher(t, st, `MATCH (r:AzureResource) RETURN count(r)`, nil); n != resources {
		t.Fatalf("%v resources after a refused sync, want %d", n, resources)
	}
	if n := runCypher(t, st, `MATCH (r:SyncRun) RETURN count(r)`, nil); n != int64(0) {
		t.Fatalf("%v :SyncRun nodes after a refused sync, want 0", n)
	}
}

// TestIntegration_EmptyHierarchyStoredAsList: a resource with no hierarchy levels is
// stored with an empty list (not null), its deepest-level key coalesces to 'unknown',
// and the rollup returns an empty hierarchy.
func TestIntegration_EmptyHierarchyStoredAsList(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	seedRun(t, st, "run-1", time.Now().UTC(), []string{"a"})
	id := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a"

	if got := runCypher(t, st, `MATCH (r:AzureResource {resource_id: $id}) RETURN r.hierarchy IS NULL`, map[string]any{"id": id}); got != false {
		t.Fatalf("r.hierarchy IS NULL = %v, want false (stored empty list)", got)
	}
	if got := runCypher(t, st, `MATCH (r:AzureResource {resource_id: $id}) RETURN size(r.hierarchy)`, map[string]any{"id": id}); got != int64(0) {
		t.Fatalf("size(r.hierarchy) = %v, want 0", got)
	}
	if got := runCypher(t, st, `MATCH (r:AzureResource {resource_id: $id}) RETURN coalesce(r.hierarchy[-1], 'unknown')`, map[string]any{"id": id}); got != "unknown" {
		t.Fatalf("deepest key = %v, want unknown", got)
	}

	line := model.CostLineNode{Key: model.CostLineKey(id, hierMonth, "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown),
		ResourceID: id, BillingPeriod: hierMonth, ChargeType: "Usage", Metric: model.MetricActual, Category: model.CategoryCompute, Amount: 3, Currency: "EUR"}
	if err := st.ReplaceCostLines(ctx, hierMonth, nil, []model.CostLineNode{line}, model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC()}); err != nil {
		t.Fatalf("cost lines: %v", err)
	}
	rows, err := st.CostRollupRows(ctx, hierMonth)
	if err != nil || len(rows) != 1 || rows[0].Hierarchy == nil || len(rows[0].Hierarchy) != 0 {
		t.Fatalf("rollup = %+v err=%v, want one row with an empty non-nil hierarchy", rows, err)
	}
	total, byKey, err := st.SumCost(ctx, hierMonth)
	if err != nil || total != 3 || !reflect.DeepEqual(byKey, map[string]float64{model.GroupUnknown: 3}) {
		t.Fatalf("SumCost = %v %v err=%v, want 3 {unknown:3}", total, byKey, err)
	}
}

// TestIntegration_OwnerHierarchyHealed: an existing cost owner whose stored hierarchy
// is stale (a different depth) gets it replaced on the next owner upsert.
func TestIntegration_OwnerHierarchyHealed(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	seedRun(t, st, "run-1", time.Now().UTC(), []string{"a"})
	id := model.SyntheticReservationsID("s1")
	owner := func(h []string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id, IDRaw: id, Name: "reservations (s1)", Type: "synthetic", SubscriptionID: "s1",
			Environment: model.EnvironmentUnknown, Hierarchy: h}
	}
	line := model.CostLineNode{Key: model.CostLineKey(id, hierMonth, "Purchase", model.CategoryReservation, model.MetricActual, model.PricingUnknown),
		ResourceID: id, BillingPeriod: hierMonth, ChargeType: "Purchase", Metric: model.MetricActual, Category: model.CategoryReservation, Amount: 9, Currency: "EUR"}
	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}

	if err := st.ReplaceCostLines(ctx, hierMonth, []model.ResourceNode{owner(model.SyntheticHierarchy(2, model.BucketReservations))}, []model.CostLineNode{line}, run); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if err := st.ReplaceCostLines(ctx, hierMonth, []model.ResourceNode{owner(model.SyntheticHierarchy(4, model.BucketReservations))}, []model.CostLineNode{line}, run); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	raw := runCypher(t, st, `MATCH (r:AzureResource {resource_id: $id}) RETURN r.hierarchy`, map[string]any{"id": id})
	if got := asStringSlice(raw); !slices.Equal(got, []string{"shared", "shared", "shared", "reservations"}) {
		t.Fatalf("healed hierarchy = %v, want [shared shared shared reservations]", got)
	}
}

// TestIntegration_StaleHierarchyFailsTreeNotTrend: a stored hierarchy whose length
// differs from the recorded keys fails the tree and the groups (naming the resource and
// the fix) but not the trend, which reads environment only.
func TestIntegration_StaleHierarchyFailsTreeNotTrend(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	seedRun(t, st, "run-1", time.Now().UTC(), []string{"stale"}) // stored hierarchy: []
	id := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/stale"
	line := model.CostLineNode{Key: model.CostLineKey(id, hierMonth, "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown),
		ResourceID: id, BillingPeriod: hierMonth, ChargeType: "Usage", Metric: model.MetricActual, Category: model.CategoryCompute, Amount: 4, Currency: "EUR"}
	if err := st.ReplaceCostLines(ctx, hierMonth, nil, []model.CostLineNode{line}, model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC()}); err != nil {
		t.Fatalf("cost lines: %v", err)
	}
	svc := service.NewTreeService(st, zerolog.Nop())

	if _, err := svc.Tree(ctx, hierMonth, "EUR"); !errors.Is(err, service.ErrNoHierarchy) {
		t.Fatalf("Tree with no keys: err = %v, want ErrNoHierarchy", err)
	}

	recordHierarchyKeys(t, st, []string{"solution", "component"})
	_, err := svc.Tree(ctx, hierMonth, "EUR")
	if !errors.Is(err, service.ErrHierarchyMismatch) || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "wipe") {
		t.Fatalf("Tree err = %v, want ErrHierarchyMismatch naming %s and the wipe fix", err, id)
	}
	if _, _, err := svc.Groups(ctx, hierMonth, ""); !errors.Is(err, service.ErrHierarchyMismatch) {
		t.Fatalf("Groups err = %v, want ErrHierarchyMismatch", err)
	}
	trend, err := svc.Trend(ctx)
	if err != nil || len(trend.Series) != 1 || trend.Series[0].Total != 4 {
		t.Fatalf("Trend = %+v err=%v, want one month totalling 4", trend, err)
	}
}

// TestIntegration_SyncHierarchyGuard runs the sync's guard against the store. A
// recorded signature that differs in its keys or its env_tag_key, or resources with no
// recorded signature, are refused before anything is written. A fresh graph records
// the signature, and a rerun with the same config passes (the Azure stub then stops the
// sync with errStopSync).
func TestIntegration_SyncHierarchyGuard(t *testing.T) {
	recorded := &model.HierarchySignature{EnvTagKey: "environment", Keys: []string{"solution", "component"}}
	tests := []struct {
		name      string
		seed      func(t *testing.T, st *Store)
		env       string
		levels    []string
		wantErr   []string
		wantSig   *model.HierarchySignature // the signature left in the graph
		resources int64
	}{
		{"keys changed", func(t *testing.T, st *Store) { recordHierarchyKeys(t, st, recorded.Keys) },
			"environment", []string{"team", "component"},
			[]string{"hierarchy changed: graph has [solution component], config has [team component]", `docs/tagging.md "Changing the hierarchy"`},
			recorded, 0},
		{"env_tag_key changed", func(t *testing.T, st *Store) { recordHierarchyKeys(t, st, recorded.Keys) },
			"env", []string{"solution", "component"},
			[]string{`hierarchy changed: graph has env_tag_key "environment", config has "env"`, "wipe the graph"},
			recorded, 0},
		{"resources without a signature", func(t *testing.T, st *Store) { seedRun(t, st, "old", time.Now().UTC(), []string{"a"}) },
			"environment", []string{"solution", "component"},
			[]string{"graph was built without a recorded hierarchy; wipe and re-sync"},
			nil, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := testStore(t)
			wipeSyncRuns(t, st)
			tt.seed(t, st)
			_, err := guardSync(st, tt.env, tt.levels...).Sync(context.Background())
			for _, want := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("Sync err = %v, want it to contain %q", err, want)
				}
			}
			assertNothingWritten(t, st, tt.wantSig, tt.resources)
		})
	}

	t.Run("fresh graph records, same config reruns", func(t *testing.T) {
		st := testStore(t)
		wipeSyncRuns(t, st)
		for i := range 2 {
			if _, err := guardSync(st, "environment", "solution", "component").Sync(context.Background()); !errors.Is(err, errStopSync) {
				t.Fatalf("sync %d err = %v, want the guard to pass (errStopSync)", i+1, err)
			}
			if i == 0 {
				// Resources written by a first sync that failed partway.
				seedRun(t, st, "partial", time.Now().UTC(), []string{"a"})
			}
		}
		state, err := st.HierarchyState(context.Background())
		if err != nil || !state.Found || !state.Recorded.Equal(*recorded) {
			t.Fatalf("state = %+v err=%v, want %+v recorded", state, err, recorded)
		}
		if n := runCypher(t, st, `MATCH (t:Tenant) RETURN count(t)`, nil); n != int64(1) {
			t.Fatalf("%v tenants, want the one the guard and seedRun share", n)
		}
	})
}

// TestIntegration_ConfigurableDepthConservesMoney classifies, stores, rolls up and
// exports a 4-level estate (department → team → solution → component: by_type on
// team, inheritance on solution, both on component) and a 0-level one, each with a
// synthetic owner, and checks money: the tree root, each environment and Σ resource
// leaves equal the seeded total, SumCost and SumAmortizedView total the same (keyed by
// the deepest level), and the FOCUS export carries one x_ column per level.
func TestIntegration_ConfigurableDepthConservesMoney(t *testing.T) {
	disks := map[string]string{"microsoft.compute/disks": "storage"}
	fourLevels := model.Classification{EnvTagKey: "environment", Levels: []model.HierarchyLevel{
		{Tag: "department"},
		{Tag: "team", ByType: map[string]string{"microsoft.compute/disks": "platform"}},
		{Tag: "solution", InheritFromManagedRG: true},
		{Tag: "component", ByType: disks, InheritFromManagedRG: true},
	}}
	// The AKS cluster that declares rg "mc" as its node resource group tags solution
	// and component (not department or team), so only those can be inherited. It is
	// crawled (it feeds the inheritance map) but carries no cost of its own here.
	aks := model.Resource{IDRaw: "/subscriptions/s1/resourceGroups/rg1/providers/Microsoft.ContainerService/managedClusters/aks",
		Type: "microsoft.containerservice/managedclusters", SubscriptionID: "s1", ResourceGroup: "rg1", NodeResourceGroup: "MC",
		Tags: map[string]any{"environment": "prod", "solution": "shop", "component": "aks-pool"}}
	type res struct {
		name, rg, typ string
		tags          map[string]any
		amount        float64
		want4         []string // the 4-level classification
		wantEnv       string
	}
	resources := []res{
		{"a", "rg1", "p/r", map[string]any{"environment": "prod", "department": "retail", "team": "web", "solution": "shop", "component": "frontend"},
			12.34, []string{"retail", "web", "shop", "frontend"}, "prod"},
		// A node disk in the managed RG: inherits environment, solution and component
		// (inheritance before by_type), team from by_type, department unknown.
		{"b", "mc", "microsoft.compute/disks", map[string]any{}, 7.66, []string{model.GroupUnknown, "platform", "shop", "aks-pool"}, "prod"},
		// A standalone disk: no parent, so component falls to by_type.
		{"c", "rg1", "microsoft.compute/disks", map[string]any{"environment": "dev"}, 5, []string{model.GroupUnknown, "platform", model.GroupUnknown, "storage"}, "dev"},
	}
	cases := []struct {
		name      string
		c         model.Classification
		wantByKey map[string]float64
		wantCols  []string
	}{
		{"four levels", fourLevels, map[string]float64{"frontend": 12.34, "aks-pool": 7.66, "storage": 5, model.BucketM365: 75},
			[]string{"x_Environment", "x_Department", "x_Team", "x_Solution", "x_Component"}},
		{"zero levels", model.Classification{EnvTagKey: "environment", Levels: []model.HierarchyLevel{}},
			map[string]float64{model.GroupUnknown: 100}, []string{"x_Environment"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := testStore(t)
			wipeSyncRuns(t, st)
			ctx := context.Background()
			run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
			seedRun(t, st, "run-1", run.Timestamp, nil)
			if err := st.UpsertResourceGroups(ctx, []model.ResourceGroupNode{
				{ID: "/subscriptions/s1/resourcegroups/mc", Name: "mc", SubscriptionID: "s1", ResourceGroup: "mc", Location: "we"},
			}, run); err != nil {
				t.Fatalf("rg mc: %v", err)
			}
			if err := st.SetBillingCurrency(ctx, "tenant", "EUR"); err != nil {
				t.Fatalf("currency: %v", err)
			}
			depth := len(tc.c.Levels)

			nodes := make([]model.ResourceNode, 0, len(resources))
			crawled := []model.Resource{aks}
			var lines []model.CostLineNode
			line := func(id string, amount float64) model.CostLineNode {
				return model.CostLineNode{Key: model.CostLineKey(id, hierMonth, "Usage", model.CategoryCompute, model.MetricActual, model.PricingOnDemand),
					ResourceID: id, BillingPeriod: hierMonth, ChargeType: "Usage", Metric: model.MetricActual,
					Category: model.CategoryCompute, PricingCategory: model.PricingOnDemand, Amount: amount, Currency: "EUR"}
			}
			for _, r := range resources {
				id := "/subscriptions/s1/resourcegroups/" + r.rg + "/providers/" + r.typ + "/" + r.name
				nodes = append(nodes, model.ResourceNode{ResourceID: id, IDRaw: id, Name: r.name, Type: r.typ, SubscriptionID: "s1", ResourceGroup: r.rg, TagsJSON: "{}"})
				crawled = append(crawled, model.Resource{IDRaw: id, Type: r.typ, SubscriptionID: "s1", ResourceGroup: r.rg, Tags: r.tags})
				lines = append(lines, line(id, r.amount))
			}
			// Classified the way the sync does: the inheritance map built from the crawl,
			// then every node resolved from its own tags.
			model.ClassifyResources(nodes, crawled, tc.c, model.BuildManagedRGInheritance(crawled, tc.c))
			for i, r := range resources {
				want := r.want4
				if depth == 0 {
					want = nil
				}
				if n := nodes[i]; !slices.Equal(n.Hierarchy, want) || n.Environment != r.wantEnv {
					t.Fatalf("%s classified %q / %q, want %q / %q", r.name, n.Hierarchy, n.Environment, want, r.wantEnv)
				}
			}
			if err := st.UpsertResources(ctx, nodes, run); err != nil {
				t.Fatalf("resources: %v", err)
			}
			m365 := model.ResourceNode{ResourceID: model.SyntheticM365ID(), IDRaw: model.SyntheticM365ID(), Name: "Microsoft 365", Type: "synthetic",
				Environment: model.EnvironmentUnknown, Hierarchy: model.SyntheticHierarchy(depth, model.BucketM365)}
			lines = append(lines, line(m365.ResourceID, 75))
			if err := st.ReplaceCostLines(ctx, hierMonth, []model.ResourceNode{m365}, lines, run); err != nil {
				t.Fatalf("cost lines: %v", err)
			}
			recordHierarchyKeys(t, st, tc.c.Keys())

			const seeded = 100.0
			root, err := service.NewTreeService(st, zerolog.Nop()).Tree(ctx, hierMonth, "EUR")
			if err != nil {
				t.Fatalf("Tree: %v", err)
			}
			if math.Abs(root.Amount-seeded) > 1e-9 {
				t.Fatalf("root = %v, want %v", root.Amount, seeded)
			}
			wantEnv := map[string]float64{"prod": 20, "dev": 5, model.EnvironmentUnknown: 75}
			var leaves float64
			for _, env := range root.Children {
				if math.Abs(env.Amount-wantEnv[env.Name]) > 1e-9 {
					t.Errorf("%s = %v, want %v", env.Name, env.Amount, wantEnv[env.Name])
				}
				leaves += sumResourceLeaves(env)
			}
			if len(root.Children) != len(wantEnv) || math.Abs(leaves-seeded) > 1e-9 {
				t.Fatalf("environments %d, Σ resource leaves %v; want %d and %v", len(root.Children), leaves, len(wantEnv), seeded)
			}

			total, byKey, err := st.SumCost(ctx, hierMonth)
			if err != nil || math.Abs(total-root.Amount) > 1e-9 || !approxMap(byKey, tc.wantByKey) {
				t.Fatalf("SumCost = %v %v err=%v, want %v %v", total, byKey, err, root.Amount, tc.wantByKey)
			}
			view, _, viewByKey, err := st.SumAmortizedView(ctx, hierMonth)
			if err != nil || math.Abs(view-root.Amount) > 1e-9 || !approxMap(viewByKey, tc.wantByKey) {
				t.Fatalf("SumAmortizedView = %v %v err=%v, want %v %v", view, viewByKey, err, root.Amount, tc.wantByKey)
			}

			var buf bytes.Buffer
			if err := service.NewExportService(st, st, zerolog.Nop()).ExportFOCUS(ctx, hierMonth, focuscsv.New("", &buf)); err != nil {
				t.Fatalf("ExportFOCUS: %v", err)
			}
			recs, err := csv.NewReader(&buf).ReadAll()
			if err != nil || len(recs) != 5 {
				t.Fatalf("export: %d records err=%v, want header + 4 rows", len(recs), err)
			}
			envAt := slices.Index(recs[0], "x_Environment")
			if got := recs[0][envAt:]; !slices.Equal(got, tc.wantCols) {
				t.Fatalf("export trailing header = %v, want %v", got, tc.wantCols)
			}
			idAt := slices.Index(recs[0], "ResourceId")
			wantB := []string{"prod"}
			if depth == 4 {
				wantB = append(wantB, model.GroupUnknown, "platform", "shop", "aks-pool")
			}
			i := slices.IndexFunc(recs[1:], func(rec []string) bool { return strings.HasSuffix(rec[idAt], "/b") })
			if i < 0 || !slices.Equal(recs[1+i][envAt:], wantB) {
				t.Fatalf("export row for b (index %d) = %v, want trailing %v", i, recs[1:], wantB)
			}
		})
	}
}

// sumResourceLeaves sums the amounts of every resource node under n.
func sumResourceLeaves(n model.TreeNode) float64 {
	if n.Level == model.LevelResource {
		return n.Amount
	}
	var s float64
	for _, c := range n.Children {
		s += sumResourceLeaves(c)
	}
	return s
}

func approxMap(got, want map[string]float64) bool {
	if len(got) != len(want) {
		return false
	}
	for k, w := range want {
		if math.Abs(got[k]-w) > 1e-9 {
			return false
		}
	}
	return true
}
