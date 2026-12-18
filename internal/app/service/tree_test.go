package service

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeTreeReader implements port.TreeReader with canned rows so the rollup logic is
// tested without a live Neo4j.
// byMonth, when set, serves per-month rows (falling back to rows otherwise); periods
// is what BillingPeriods returns.
type fakeTreeReader struct {
	rows      []model.CostRollupRow
	byMonth   map[string][]model.CostRollupRow
	periods   []string
	forecasts map[string]*model.MonthForecast
	err       error
	// forecastErr, when set, fails MonthForecast alone (err fails every method).
	forecastErr error
	// currency is the stored billing currency (EUR when empty); noCurrency means none
	// is recorded.
	currency   model.Currency
	noCurrency bool
}

func (f *fakeTreeReader) BillingCurrency(_ context.Context) (model.Currency, bool, error) {
	switch {
	case f.noCurrency:
		return "", false, f.err
	case f.currency == "":
		return "EUR", true, f.err
	default:
		return f.currency, true, f.err
	}
}

func (f *fakeTreeReader) MonthForecast(_ context.Context, month string) (*model.MonthForecast, error) {
	if f.forecastErr != nil {
		return nil, f.forecastErr
	}
	return f.forecasts[month], f.err
}

func (f *fakeTreeReader) CostRollupRows(_ context.Context, month string) ([]model.CostRollupRow, error) {
	if rows, ok := f.byMonth[month]; ok {
		return rows, f.err
	}
	return f.rows, f.err
}

func (f *fakeTreeReader) BillingPeriods(_ context.Context) ([]string, error) {
	return f.periods, f.err
}

// findChild returns the named child of n, or fails the test.
func findChild(t *testing.T, n model.TreeNode, name string) model.TreeNode {
	t.Helper()
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("node %q has no child %q (children: %v)", n.Name, name, childNames(n))
	return model.TreeNode{}
}

func childNames(n model.TreeNode) []string {
	names := make([]string, 0, len(n.Children))
	for _, c := range n.Children {
		names = append(names, c.Name)
	}
	return names
}

const amountEps = 0.005

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < amountEps
}

func newTreeServiceForTest(rows []model.CostRollupRow) *TreeService {
	return NewTreeService(&fakeTreeReader{rows: rows}, zerolog.Nop())
}

func TestTree_NormalProdPath(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "frontend",
			Solution: "contoso-app", Environment: "prod", ResourceID: "/r/web1", ResourceName: "web1", Type: "Microsoft.Compute/virtualMachines",
			ResourceGroup: "rg-web", Category: model.CategoryCompute, Amount: 100},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if root.Name != model.TenantName || root.Level != model.LevelTenant {
		t.Fatalf("root = %q/%q, want %q/%q", root.Name, root.Level, model.TenantName, model.LevelTenant)
	}
	if !approx(root.Amount, 100) {
		t.Fatalf("root EUR = %v, want 100", root.Amount)
	}
	// ResourceGroup is meaningful only on resource nodes: the root and every
	// aggregate tier must leave it empty.
	if root.ResourceGroup != "" {
		t.Fatalf("root resource_group = %q, want empty", root.ResourceGroup)
	}

	prod := findChild(t, root, "prod")
	if prod.Level != model.LevelEnvironment {
		t.Fatalf("prod level = %q", prod.Level)
	}
	if prod.ResourceGroup != "" {
		t.Fatalf("env resource_group = %q, want empty", prod.ResourceGroup)
	}
	coreApp := findChild(t, prod, "contoso-app")
	if coreApp.Level != model.LevelSolution {
		t.Fatalf("contoso-app level = %q", coreApp.Level)
	}
	frontend := findChild(t, coreApp, "frontend")
	if frontend.Level != model.LevelComponent {
		t.Fatalf("frontend level = %q", frontend.Level)
	}
	web1 := findChild(t, frontend, "web1")
	if web1.Level != model.LevelResource {
		t.Fatalf("web1 level = %q", web1.Level)
	}
	if web1.Type != "Microsoft.Compute/virtualMachines" {
		t.Fatalf("web1 type = %q", web1.Type)
	}
	// The resource node carries its resource group.
	if web1.ResourceGroup != "rg-web" {
		t.Fatalf("web1 resource_group = %q, want rg-web", web1.ResourceGroup)
	}
	// The resource now has exactly one category child (its leaf).
	if len(web1.Children) != 1 {
		t.Fatalf("resource must have 1 category child, got %d", len(web1.Children))
	}
	cat := findChild(t, web1, model.CategoryCompute)
	if cat.Level != model.LevelCategory {
		t.Fatalf("category level = %q, want %q", cat.Level, model.LevelCategory)
	}
	if cat.Type != "" {
		t.Fatalf("category type = %q, want empty", cat.Type)
	}
	if cat.ResourceGroup != "" {
		t.Fatalf("category resource_group = %q, want empty", cat.ResourceGroup)
	}
	if !approx(cat.Amount, 100) {
		t.Fatalf("category EUR = %v, want 100", cat.Amount)
	}
	if len(cat.Children) != 0 {
		t.Fatalf("category leaf must have no children, got %d", len(cat.Children))
	}
}

func TestTree_ReservationsSyntheticUnderUnknownShared(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "reservations",
			Solution: model.SolutionShared, Environment: model.EnvironmentUnknown,
			ResourceID: "synthetic://reservations/sub-prod", ResourceName: "reservations", Type: "synthetic",
			Category: model.CategoryReservation, Amount: 2187.40},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	unknownEnv := findChild(t, root, model.EnvironmentUnknown)
	shared := findChild(t, unknownEnv, "shared")
	if shared.Level != model.LevelSolution {
		t.Fatalf("shared level = %q", shared.Level)
	}
	comp := findChild(t, shared, "reservations")
	res := findChild(t, comp, "reservations")
	if res.Level != model.LevelResource {
		t.Fatalf("reservations resource level = %q", res.Level)
	}
	if res.Type != "synthetic" {
		t.Fatalf("reservations resource type = %q, want synthetic", res.Type)
	}
	leaf := findChild(t, res, model.CategoryReservation)
	if leaf.Level != model.LevelCategory {
		t.Fatalf("reservations leaf level = %q, want %q", leaf.Level, model.LevelCategory)
	}
	if !approx(leaf.Amount, 2187.40) {
		t.Fatalf("reservations EUR = %v", leaf.Amount)
	}
}

func TestTree_UnknownEnvironment(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ExampleEC", SubscriptionID: "sub-ec", Component: "frontend",
			Solution: "contoso-app", Environment: model.EnvironmentUnknown,
			ResourceID: "/r/ec1", ResourceName: "ec1", Type: "t", Category: model.CategoryCompute, Amount: 42},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	unknown := findChild(t, root, model.EnvironmentUnknown)
	if unknown.Level != model.LevelEnvironment {
		t.Fatalf("unknown env level = %q", unknown.Level)
	}
	if !approx(unknown.Amount, 42) {
		t.Fatalf("unknown env EUR = %v", unknown.Amount)
	}
}

func TestTree_UnknownSolution(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "orphan-component",
			Solution: model.SolutionUnknown, Environment: "prod",
			ResourceID: "/r/o1", ResourceName: "o1", Type: "t", Category: model.CategoryOther, Amount: 7},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	prod := findChild(t, root, "prod")
	unknownSol := findChild(t, prod, model.SolutionUnknown)
	if unknownSol.Level != model.LevelSolution {
		t.Fatalf("unknown solution level = %q", unknownSol.Level)
	}
	comp := findChild(t, unknownSol, "orphan-component")
	if !approx(comp.Amount, 7) {
		t.Fatalf("orphan-component EUR = %v", comp.Amount)
	}
}

func TestTree_M365SyntheticUnderUnknownEnv(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "", SubscriptionID: "", Component: "m365",
			Solution: model.SolutionShared, Environment: model.EnvironmentUnknown,
			ResourceID: "synthetic://m365", ResourceName: "m365", Type: "synthetic",
			Category: model.CategoryOther, Amount: 500},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	unknownEnv := findChild(t, root, model.EnvironmentUnknown)
	if unknownEnv.Level != model.LevelEnvironment {
		t.Fatalf("unknown env level = %q", unknownEnv.Level)
	}
	shared := findChild(t, unknownEnv, "shared")
	comp := findChild(t, shared, "m365")
	res := findChild(t, comp, "m365")
	leaf := findChild(t, res, model.CategoryOther)
	if leaf.Level != model.LevelCategory {
		t.Fatalf("m365 leaf level = %q, want %q", leaf.Level, model.LevelCategory)
	}
	if !approx(leaf.Amount, 500) {
		t.Fatalf("m365 leaf EUR = %v", leaf.Amount)
	}
}

func TestTree_ConservationAndPercentages(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ContosoProd", Component: "frontend", Solution: "contoso-app", Environment: "prod", ResourceID: "/r/a", ResourceName: "a", Type: "t", Category: model.CategoryCompute, Amount: 75},
		{SubscriptionName: "ContosoProd", Component: "frontend", Solution: "contoso-app", Environment: "prod", ResourceID: "/r/b", ResourceName: "b", Type: "t", Category: model.CategoryCompute, Amount: 25},
		{SubscriptionName: "ExampleDEV", Component: "frontend", Solution: "contoso-app", Environment: "dev", ResourceID: "/r/c", ResourceName: "c", Type: "t", Category: model.CategoryCompute, Amount: 100},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}

	// Conservation: root == Σ rows.
	if !approx(root.Amount, 200) {
		t.Fatalf("root EUR = %v, want 200", root.Amount)
	}

	// Deterministic ordering: prod (100) and dev (100) tie on EUR → name asc, dev before prod.
	if len(root.Children) != 2 {
		t.Fatalf("root has %d children, want 2", len(root.Children))
	}
	if root.Children[0].Name != "dev" || root.Children[1].Name != "prod" {
		t.Fatalf("env order = %v, want [dev prod]", childNames(root))
	}

	// Pct of parent: each env is 50% of root.
	prod := findChild(t, root, "prod")
	if !approx(prod.PctOfParent, 50) {
		t.Fatalf("prod pct = %v, want 50", prod.PctOfParent)
	}

	// Within prod→contoso-app→frontend, a=75% and b=25%.
	frontend := findChild(t, findChild(t, prod, "contoso-app"), "frontend")
	a := findChild(t, frontend, "a")
	b := findChild(t, frontend, "b")
	if !approx(a.PctOfParent, 75) {
		t.Fatalf("a pct = %v, want 75", a.PctOfParent)
	}
	if !approx(b.PctOfParent, 25) {
		t.Fatalf("b pct = %v, want 25", b.PctOfParent)
	}
	// Resource ordering within frontend: a (75) before b (25).
	if frontend.Children[0].Name != "a" || frontend.Children[1].Name != "b" {
		t.Fatalf("resource order = %v, want [a b]", childNames(frontend))
	}

	// Each resource carries a single compute category leaf holding its full EUR.
	aCat := findChild(t, a, model.CategoryCompute)
	if aCat.Level != model.LevelCategory {
		t.Fatalf("a category level = %q, want %q", aCat.Level, model.LevelCategory)
	}
	if !approx(aCat.Amount, 75) || !approx(aCat.PctOfParent, 100) {
		t.Fatalf("a category = %v EUR / %v pct, want 75 / 100", aCat.Amount, aCat.PctOfParent)
	}
	if len(aCat.Children) != 0 {
		t.Fatalf("category leaf must have no children, got %d", len(aCat.Children))
	}
}

// sameNameRow is one row of a resource named "dup" in prod/contoso-app/frontend.
func sameNameRow(id, sku, category string, amount float64) model.CostRollupRow {
	return model.CostRollupRow{
		Component: "frontend", Solution: "contoso-app", Environment: "prod",
		ResourceID: id, ResourceName: "dup", Type: "t", SKU: sku, Category: category, Amount: amount,
	}
}

func TestTree_SameNameResourcesInOneComponentStayDistinct(t *testing.T) {
	rows := []model.CostRollupRow{
		sameNameRow("/r/dup-1", "Standard_B2s", model.CategoryCompute, 30),
		sameNameRow("/r/dup-1", "Standard_B2s", model.CategoryStorage, 10),
		sameNameRow("/r/dup-2", "Premium_LRS", model.CategoryStorage, 60),
	}
	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	frontend := findChild(t, findChild(t, findChild(t, root, "prod"), "contoso-app"), "frontend")
	if len(frontend.Children) != 2 {
		t.Fatalf("frontend has %d resources, want 2 (same name, distinct ids)", len(frontend.Children))
	}
	want := []struct {
		id, sku string
		amount  float64
	}{{"/r/dup-2", "Premium_LRS", 60}, {"/r/dup-1", "Standard_B2s", 40}}
	for i, w := range want {
		got := frontend.Children[i]
		if got.Name != "dup" || got.ID != w.id || got.SKU != w.sku || !approx(got.Amount, w.amount) {
			t.Fatalf("resource %d = {name %q id %q sku %q amount %v}, want {dup %q %q %v}",
				i, got.Name, got.ID, got.SKU, got.Amount, w.id, w.sku, w.amount)
		}
	}
	// Conservation: root == Σ rows, and every parent == Σ its children.
	if !approx(root.Amount, 100) {
		t.Fatalf("root EUR = %v, want 100", root.Amount)
	}
	var check func(n model.TreeNode)
	check = func(n model.TreeNode) {
		if len(n.Children) == 0 {
			return
		}
		var sum float64
		for _, c := range n.Children {
			sum += c.Amount
			check(c)
		}
		if !approx(sum, n.Amount) {
			t.Fatalf("node %q: Σ children %v != %v", n.Name, sum, n.Amount)
		}
	}
	check(root)
	// id and sku live on resource nodes only.
	if frontend.ID != "" || frontend.Children[0].Children[0].ID != "" {
		t.Fatalf("id must be empty on aggregate and category nodes")
	}
}

func TestTree_SameNameSameAmountSortStableByID(t *testing.T) {
	rows := []model.CostRollupRow{
		sameNameRow("/r/dup-c", "", model.CategoryCompute, 50),
		sameNameRow("/r/dup-a", "", model.CategoryCompute, 50),
		sameNameRow("/r/dup-b", "", model.CategoryCompute, 50),
	}
	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	frontend := findChild(t, findChild(t, findChild(t, root, "prod"), "contoso-app"), "frontend")
	var ids []string
	for _, c := range frontend.Children {
		ids = append(ids, c.ID)
	}
	if len(ids) != 3 || ids[0] != "/r/dup-a" || ids[1] != "/r/dup-b" || ids[2] != "/r/dup-c" {
		t.Fatalf("order = %v, want [/r/dup-a /r/dup-b /r/dup-c]", ids)
	}
}

func TestTree_EmptyRows(t *testing.T) {
	svc := newTreeServiceForTest(nil)
	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if !approx(root.Amount, 0) {
		t.Fatalf("empty root EUR = %v, want 0", root.Amount)
	}
	if len(root.Children) != 0 {
		t.Fatalf("empty root has %d children, want 0", len(root.Children))
	}
	if root.PctOfParent != 0 {
		t.Fatalf("root pct = %v, want 0", root.PctOfParent)
	}
}

func TestTree_ReaderError(t *testing.T) {
	wantErr := errors.New("boom")
	svc := NewTreeService(&fakeTreeReader{err: wantErr}, zerolog.Nop())
	_, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Tree error = %v, want wrap of %v", err, wantErr)
	}
}

func TestComponents_FlatDescByAmount(t *testing.T) {
	rows := []model.CostRollupRow{
		{SubscriptionName: "ContosoProd", Component: "frontend", Solution: "contoso-app", Environment: "prod", ResourceID: "/r/a", ResourceName: "a", Category: model.CategoryCompute, Amount: 30},
		{SubscriptionName: "ExampleDEV", Component: "frontend", Solution: "contoso-app", Environment: "dev", ResourceID: "/r/b", ResourceName: "b", Category: model.CategoryCompute, Amount: 20},
		{SubscriptionName: "ContosoProd", Component: "reservations", Solution: model.SolutionShared, Environment: "prod", ResourceID: "/r/c", ResourceName: "c", Category: model.CategoryReservation, Amount: 50},
	}
	svc := newTreeServiceForTest(rows)

	totals, err := svc.Components(context.Background(), "2026-05")
	if err != nil {
		t.Fatalf("Components: %v", err)
	}
	if len(totals) != 2 {
		t.Fatalf("got %d components, want 2", len(totals))
	}
	// reservations (50) before frontend (50? no — frontend is 30+20=50). Tie → name asc.
	// reservations vs frontend both 50 → "frontend" < "reservations".
	if totals[0].Component != "frontend" || !approx(totals[0].Amount, 50) {
		t.Fatalf("totals[0] = %+v, want frontend/50", totals[0])
	}
	if totals[1].Component != "reservations" || !approx(totals[1].Amount, 50) {
		t.Fatalf("totals[1] = %+v, want reservations/50", totals[1])
	}
	if !approx(totals[0].Pct, 50) {
		t.Fatalf("frontend pct = %v, want 50", totals[0].Pct)
	}
}

// TestTree_CategoryRollup exercises the category leaf tier: a reserved consumer with
// three category rows (including a 0.00 EUR category) that must all become leaves under
// the resource summing to the resource EUR, plus a reservation-waste synthetic that
// must roll up under unknown → shared → reservation-waste (synthetics have
// no environment → unknown). It checks category leaf EUR,
// pct-of-parent, EUR-desc ordering, and overall conservation.
func TestTree_CategoryRollup(t *testing.T) {
	rows := []model.CostRollupRow{
		// vm-51 (reserved consumer): three categories, one of them 0.00 EUR.
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "frontend",
			Solution: "contoso-app", Environment: "prod", ResourceID: "/r/vm-51", ResourceName: "vm-51", Type: "Microsoft.Compute/virtualMachines",
			Category: model.CategoryCompute, Amount: 0.00},
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "frontend",
			Solution: "contoso-app", Environment: "prod", ResourceID: "/r/vm-51", ResourceName: "vm-51", Type: "Microsoft.Compute/virtualMachines",
			Category: model.CategoryNetwork, Amount: 131.20},
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "frontend",
			Solution: "contoso-app", Environment: "prod", ResourceID: "/r/vm-51", ResourceName: "vm-51", Type: "Microsoft.Compute/virtualMachines",
			Category: model.CategoryReservation, Amount: 104.75},
		// reservation-waste synthetic (amortized UnusedReservation) — solution shared,
		// env unknown.
		{SubscriptionName: "ContosoProd", SubscriptionID: "sub-prod", Component: "reservation-waste",
			Solution: model.SolutionShared, Environment: model.EnvironmentUnknown,
			ResourceID: "synthetic://reservation-waste/standard_b4ms", ResourceName: "reservation-waste Standard_B4ms",
			Type: "synthetic", Category: model.CategoryReservation, Amount: 251.40},
	}
	svc := newTreeServiceForTest(rows)

	root, err := svc.Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}

	// Conservation: root == Σ rows == 0 + 131.20 + 104.75 + 251.40 = 487.35.
	const wantRoot = 487.35
	if !approx(root.Amount, wantRoot) {
		t.Fatalf("root EUR = %v, want %v", root.Amount, wantRoot)
	}

	// vm-51: resource node summing its three category children.
	prod := findChild(t, root, "prod")
	frontend := findChild(t, findChild(t, prod, "contoso-app"), "frontend")
	vm51 := findChild(t, frontend, "vm-51")
	if vm51.Level != model.LevelResource {
		t.Fatalf("vm-51 level = %q", vm51.Level)
	}
	const wantRes = 235.95 // 0 + 131.20 + 104.75
	if !approx(vm51.Amount, wantRes) {
		t.Fatalf("vm-51 EUR = %v, want %v", vm51.Amount, wantRes)
	}
	if len(vm51.Children) != 3 {
		t.Fatalf("vm-51 has %d category children, want 3", len(vm51.Children))
	}
	for _, c := range vm51.Children {
		if c.Level != model.LevelCategory {
			t.Fatalf("vm-51 child %q level = %q, want %q", c.Name, c.Level, model.LevelCategory)
		}
	}

	// Category pct-of-parent = category EUR / resource EUR * 100.
	network := findChild(t, vm51, model.CategoryNetwork)
	reservation := findChild(t, vm51, model.CategoryReservation)
	compute := findChild(t, vm51, model.CategoryCompute)
	if !approx(network.PctOfParent, 131.20/wantRes*100) {
		t.Fatalf("network pct = %v, want %v", network.PctOfParent, 131.20/wantRes*100)
	}
	if !approx(reservation.PctOfParent, 104.75/wantRes*100) {
		t.Fatalf("reservation pct = %v, want %v", reservation.PctOfParent, 104.75/wantRes*100)
	}
	if !approx(compute.PctOfParent, 0) {
		t.Fatalf("compute pct = %v, want 0", compute.PctOfParent)
	}

	// Category children sorted desc by EUR: network (131.20), reservation (104.75), compute (0).
	if vm51.Children[0].Name != model.CategoryNetwork ||
		vm51.Children[1].Name != model.CategoryReservation ||
		vm51.Children[2].Name != model.CategoryCompute {
		t.Fatalf("category order = %v, want [network reservation compute]", childNames(vm51))
	}

	// reservation-waste rolls up unknown → shared → reservation-waste → resource → reservation.
	unknownEnv := findChild(t, root, model.EnvironmentUnknown)
	shared := findChild(t, unknownEnv, "shared")
	if shared.Level != model.LevelSolution {
		t.Fatalf("shared level = %q", shared.Level)
	}
	wasteComp := findChild(t, shared, "reservation-waste")
	if wasteComp.Level != model.LevelComponent {
		t.Fatalf("reservation-waste component level = %q", wasteComp.Level)
	}
	wasteRes := findChild(t, wasteComp, "reservation-waste Standard_B4ms")
	if wasteRes.Type != "synthetic" {
		t.Fatalf("reservation-waste resource type = %q, want synthetic", wasteRes.Type)
	}
	wasteLeaf := findChild(t, wasteRes, model.CategoryReservation)
	if wasteLeaf.Level != model.LevelCategory {
		t.Fatalf("reservation-waste leaf level = %q, want %q", wasteLeaf.Level, model.LevelCategory)
	}
	if !approx(wasteLeaf.Amount, 251.40) {
		t.Fatalf("reservation-waste leaf EUR = %v, want 251.40", wasteLeaf.Amount)
	}
}

// TestTrend_TiesToTreeRootAndOrdersEnvironments checks that each month's per-env
// sums equal its total, that the total equals that month's Tree root (the Cost tab
// oracle), that an env absent from a month is absent from its split, and that envs
// are ordered by all-months EUR even when a single month ranks them differently.
func TestTrend_TiesToTreeRootAndOrdersEnvironments(t *testing.T) {
	row := func(env, id string, amount float64) model.CostRollupRow {
		return model.CostRollupRow{Environment: env, Solution: "s", Component: "c",
			ResourceID: id, ResourceName: id, Category: model.CategoryCompute, Amount: amount}
	}
	reader := &fakeTreeReader{
		periods: []string{"2026-05", "2026-06"},
		byMonth: map[string][]model.CostRollupRow{
			// dev outranks prod in May only.
			"2026-05": {row("prod", "a", 10.10), row("dev", "b", 20.20), row("dev", "c", 0.33)},
			"2026-06": {row("prod", "a", 100.01), row(model.EnvironmentUnknown, "d", 5.55)},
		},
	}
	svc := NewTreeService(reader, zerolog.Nop())
	ctx := context.Background()

	trend, err := svc.Trend(ctx)
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}

	wantEnvs := []string{"prod", "dev", model.EnvironmentUnknown}
	if len(trend.Environments) != len(wantEnvs) {
		t.Fatalf("environments = %v, want %v", trend.Environments, wantEnvs)
	}
	for i, e := range wantEnvs {
		if trend.Environments[i] != e {
			t.Fatalf("environments = %v, want %v", trend.Environments, wantEnvs)
		}
	}

	if len(trend.Series) != 2 || trend.Series[0].Month != "2026-05" || trend.Series[1].Month != "2026-06" {
		t.Fatalf("series months = %+v, want [2026-05 2026-06]", trend.Series)
	}
	for _, m := range trend.Series {
		var envSum float64
		for _, v := range m.ByEnvironment {
			envSum += v
		}
		if !approx(envSum, m.Total) {
			t.Fatalf("%s: Σ by_environment %v != total %v", m.Month, envSum, m.Total)
		}
		root, err := svc.Tree(ctx, m.Month, "EUR")
		if err != nil {
			t.Fatalf("Tree %s: %v", m.Month, err)
		}
		if m.Total != root.Amount {
			t.Fatalf("%s: trend total %v != tree root %v", m.Month, m.Total, root.Amount)
		}
	}
	if _, ok := trend.Series[0].ByEnvironment[model.EnvironmentUnknown]; ok {
		t.Fatalf("2026-05 must not carry an env it has no rows for: %v", trend.Series[0].ByEnvironment)
	}
}

// TestTrend_ReservationSplit checks the per-env reservation part against hand-summed
// fixture rows: mixed categories, several reservation rows in one env, an
// all-reservation env (unknown = waste), and an env with no reservation at all.
// Reservation must be <= the env total, and reservation + the rest must tie back to the
// env total, the month total, and the Tree root.
func TestTrend_ReservationSplit(t *testing.T) {
	row := func(env, id, cat string, amount float64) model.CostRollupRow {
		return model.CostRollupRow{Environment: env, Solution: "s", Component: "c",
			ResourceID: id, ResourceName: id, Category: cat, Amount: amount}
	}
	res, comp, stor := model.CategoryReservation, model.CategoryCompute, model.CategoryStorage
	reader := &fakeTreeReader{
		periods: []string{"2026-09"},
		byMonth: map[string][]model.CostRollupRow{"2026-09": {
			row("prod", "a", comp, 100.00),
			row("prod", "a", res, 40.25),
			row("prod", "b", res, 9.75),
			row("prod", "b", stor, 3.10),
			row("dev", "c", comp, 7.00),
			row(model.EnvironmentUnknown, "w", res, 96.29),
		}},
	}
	svc := NewTreeService(reader, zerolog.Nop())
	trend, err := svc.Trend(context.Background())
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}
	m := trend.Series[0]

	wantRes := map[string]float64{"prod": 50.00, model.EnvironmentUnknown: 96.29}
	if len(m.ByEnvironmentReservation) != len(wantRes) {
		t.Fatalf("by_environment_reservation_amount = %v, want %v (dev has none)", m.ByEnvironmentReservation, wantRes)
	}
	for env, want := range wantRes {
		if got := m.ByEnvironmentReservation[env]; !approx(got, want) {
			t.Fatalf("%s reservation = %v, want %v", env, got, want)
		}
	}
	wantTotal := map[string]float64{"prod": 153.10, "dev": 7.00, model.EnvironmentUnknown: 96.29}
	var restSum float64
	for env, want := range wantTotal {
		total := m.ByEnvironment[env]
		if !approx(total, want) {
			t.Fatalf("%s total = %v, want %v", env, total, want)
		}
		r := m.ByEnvironmentReservation[env]
		if r > total+0.01 {
			t.Fatalf("%s reservation %v > total %v", env, r, total)
		}
		restSum += total - r
	}
	if !approx(m.ReservationAmount, 146.29) {
		t.Fatalf("month reservation = %v, want 146.29", m.ReservationAmount)
	}
	if !approx(m.ReservationAmount+restSum, m.Total) {
		t.Fatalf("reservation %v + rest %v != month total %v", m.ReservationAmount, restSum, m.Total)
	}
	root, err := svc.Tree(context.Background(), "2026-09", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if !approx(m.Total, root.Amount) {
		t.Fatalf("month total %v != tree root %v", m.Total, root.Amount)
	}
}

func TestTrend_Empty(t *testing.T) {
	trend, err := newTreeServiceForTest(nil).Trend(context.Background())
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}
	if trend.Environments == nil || trend.Series == nil {
		t.Fatalf("empty trend must carry non-nil slices (JSON [] not null): %+v", trend)
	}
}

func TestTrend_ReaderError(t *testing.T) {
	wantErr := errors.New("boom")
	_, err := NewTreeService(&fakeTreeReader{err: wantErr}, zerolog.Nop()).Trend(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Trend error = %v, want wrap of %v", err, wantErr)
	}
}
