package model

import "testing"

func TestCostLineKey_StableAndCaseInsensitive(t *testing.T) {
	t.Parallel()

	a := CostLineKey("/Subscriptions/S1/x", "2026-05", "Usage", CategoryCompute, MetricActual, PricingOnDemand)
	b := CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryCompute, MetricActual, PricingOnDemand)
	if a != b {
		t.Fatalf("key not case-insensitive on resource id: %q vs %q", a, b)
	}
	// Stable for identical inputs.
	if CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryCompute, MetricActual, PricingOnDemand) != b {
		t.Fatal("key must be stable for identical inputs")
	}
	base := CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryCompute, MetricActual, PricingOnDemand)
	if base == CostLineKey("/subscriptions/s1/x", "2026-05", "Purchase", CategoryCompute, MetricActual, PricingOnDemand) {
		t.Fatal("key must differ by charge type")
	}
	if base == CostLineKey("/subscriptions/s1/x", "2026-04", "Usage", CategoryCompute, MetricActual, PricingOnDemand) {
		t.Fatal("key must differ by billing period")
	}
	if base == CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryStorage, MetricActual, PricingOnDemand) {
		t.Fatal("key must differ by category")
	}
	if base == CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryCompute, MetricAmortized, PricingOnDemand) {
		t.Fatal("key must differ by metric")
	}
	// Two keys differing ONLY in pricing_category must be distinct, so an
	// OnDemand and a Reservation Usage row on the same resource/charge/category/
	// month stay on separate nodes instead of merging (silently dropping amount).
	if base == CostLineKey("/subscriptions/s1/x", "2026-05", "Usage", CategoryCompute, MetricActual, PricingReservation) {
		t.Fatal("key must differ by pricing_category")
	}
}

func TestMapPricingCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		model string
		want  string
	}{
		{"OnDemand", PricingOnDemand},
		{"Reservation", PricingReservation},
		{"Spot", PricingSpot},
		{"SavingsPlan", PricingSavingsPlan},
		{"onDEMAND", PricingOnDemand},           // case-insensitive
		{"  reservation  ", PricingReservation}, // trimmed + lowercased
		{"", PricingUnknown},                    // absent → unknown (NOT on-demand)
		{"Garbage", PricingUnknown},             // unrecognized → unknown
	}
	for _, tt := range tests {
		if got := MapPricingCategory(tt.model); got != tt.want {
			t.Errorf("MapPricingCategory(%q) = %q, want %q", tt.model, got, tt.want)
		}
	}
}

// TestRouteCostRows_PricingNoCollapseConservation is the cost-line key conservation gate:
// two Usage rows on ONE resource in the SAME charge_type/MeterCategory/month that
// differ ONLY in PricingModel (OnDemand vs Reservation) must stay TWO distinct
// :CostLine nodes — none merged, no amount dropped — while two SAME-PricingModel rows
// on that resource/charge/meter aggregate to ONE summed node. This proves
// pricing_category makes the partition finer, not broken.
func TestRouteCostRows_PricingNoCollapseConservation(t *testing.T) {
	t.Parallel()

	const resID = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1"

	// Two rows differing ONLY in PricingModel.
	rows := []CostRow{
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Virtual Machines", PricingModel: "OnDemand", Amount: 100},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Virtual Machines", PricingModel: "Reservation", Amount: 0.01},
	}
	routing := RouteCostRows(rows, "2026-05", 2)

	if len(routing.Lines) != 2 {
		t.Fatalf("got %d lines, want 2 (rows differing only in PricingModel must NOT merge)", len(routing.Lines))
	}
	keys := map[string]struct{}{}
	var total float64
	pricingOf := map[float64]string{}
	for _, l := range routing.Lines {
		keys[l.Key] = struct{}{}
		total += l.Amount
		pricingOf[l.Amount] = l.PricingCategory
	}
	if len(keys) != 2 {
		t.Fatalf("got %d distinct keys, want 2", len(keys))
	}
	if total != 100.01 {
		t.Fatalf("Σ amount = %v, want 100.01 (nothing dropped)", total)
	}
	if pricingOf[100] != PricingOnDemand {
		t.Errorf("100 line pricing_category = %q, want %q", pricingOf[100], PricingOnDemand)
	}
	if pricingOf[0.01] != PricingReservation {
		t.Errorf("0.01 line pricing_category = %q, want %q", pricingOf[0.01], PricingReservation)
	}

	// Contrast: two SAME-PricingModel rows on the same resource/charge/meter
	// aggregate to ONE summed node (the partition is finer, not exploded).
	same := []CostRow{
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Virtual Machines", PricingModel: "OnDemand", Amount: 40},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Virtual Machines", PricingModel: "OnDemand", Amount: 60},
	}
	sameRouting := RouteCostRows(same, "2026-05", 2)
	if len(sameRouting.Lines) != 1 {
		t.Fatalf("got %d lines, want 1 (same-PricingModel rows must aggregate)", len(sameRouting.Lines))
	}
	if sameRouting.Lines[0].Amount != 100 {
		t.Errorf("aggregated amount = %v, want 100 (40+60)", sameRouting.Lines[0].Amount)
	}
}

// TestFusedDBMeterCategories_AllMapToStorage guards against drift between the two
// maps: every fused MeterCategory MUST also exist in coarseCategoryByMeter and map
// to CategoryStorage. If a fused key were missing (or mapped to something else), the
// CoarseCategory short-circuit `base == CategoryStorage` would never inspect its
// sub-category and the compute split would silently never fire for that engine.
func TestFusedDBMeterCategories_AllMapToStorage(t *testing.T) {
	t.Parallel()

	for key := range fusedDBMeterCategories {
		base, ok := coarseCategoryByMeter[key]
		if !ok {
			t.Errorf("fused MeterCategory %q absent from coarseCategoryByMeter", key)
			continue
		}
		if base != CategoryStorage {
			t.Errorf("fused MeterCategory %q maps to %q, want %q", key, base, CategoryStorage)
		}
	}
}

func TestCoarseCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		meter     string // MeterCategory
		subMeter  string // MeterSubCategory
		meterName string // Meter (MeterName) — the storage operations discriminator
		want      string
	}{
		// Single-concern MeterCategories: MeterSubCategory is ignored (never split).
		{name: "vm compute, no submeter", meter: "Virtual Machines", want: CategoryCompute},
		{name: "vm compute ignores submeter", meter: "virtual machines", subMeter: "whatever Compute", want: CategoryCompute},
		{name: "vm licenses compute", meter: "virtual machines licenses", want: CategoryCompute},
		{name: "aks compute", meter: "Azure Kubernetes Service", want: CategoryCompute},
		{name: "functions compute", meter: "Functions", want: CategoryCompute},
		{name: "storage untouched by submeter", meter: "storage", subMeter: "whatever Compute", want: CategoryStorage},
		{name: "storage trimmed/lowercased", meter: "  storage  ", want: CategoryStorage},
		{name: "vnet network", meter: "Virtual Network", want: CategoryNetwork},
		{name: "bandwidth network", meter: "Bandwidth", want: CategoryNetwork},
		{name: "app gateway network", meter: "Application Gateway", want: CategoryNetwork},
		{name: "ip addresses network", meter: "IP Addresses", want: CategoryNetwork},
		{name: "unknown meter", meter: "Some Unknown Meter", want: CategoryOther},
		{name: "empty meter", want: CategoryOther},

		// Operations split: a storage-base meter whose Meter (MeterName) ends in the
		// whole word "Operations" is the transactions leaf; everything else under the
		// storage base stays capacity/storage. Managed-disk operations carry
		// MeterCategory "Storage" with the SKU in MeterSubCategory, so the by-meter
		// split fires for them too.
		{name: "storage read operations splits out", meter: "Storage", meterName: "Read Operations", want: CategoryOperations},
		{name: "storage write operations splits out", meter: "Storage", subMeter: "General Block Blob", meterName: "LRS Write Operations", want: CategoryOperations},
		{name: "storage data-stored meter stays storage", meter: "Storage", meterName: "LRS Data Stored", want: CategoryStorage},
		{name: "managed-disk operations meter splits out", meter: "Storage", subMeter: "Standard HDD Managed Disks", meterName: "S4 LRS Disk Operations", want: CategoryOperations},
		{name: "managed-disk capacity meter stays storage", meter: "Storage", subMeter: "Premium SSD Managed Disks", meterName: "P30 LRS Disk", want: CategoryStorage},
		// Fused-DB compute lift fires FIRST and composes with the operations split: a
		// compute meter never ends in "Operations", so it stays compute regardless.
		{name: "fused db compute meter with non-ops meter stays compute", meter: "azure database for postgresql", subMeter: "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute", meterName: "vCore", want: CategoryCompute},
		// Whole-token guard: a Meter whose LAST token is not exactly "operations"
		// (e.g. "Data Stored" → "Stored") does not split.
		{name: "meter last token not operations stays storage", meter: "Storage", meterName: "Data Stored", want: CategoryStorage},
		// Scope guard: the operations split only fires for a storage BASE category. A
		// compute-base meter named "…Operations" stays compute (never operations).
		{name: "non-storage base ignores operations meter", meter: "Virtual Machines", meterName: "Compute Operations", want: CategoryCompute},

		// Fused DB MeterCategory: meter-aware split. Sub-cat strings are real values
		// captured from Cost Management responses.
		{
			name:     "postgres compute submeter lifts to compute",
			meter:    "azure database for postgresql",
			subMeter: "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute",
			want:     CategoryCompute,
		},
		{
			name:     "mysql burstable compute submeter lifts to compute",
			meter:    "azure database for mysql",
			subMeter: "Azure Database for MySQL Flexible Server Burstable BS Series Compute",
			want:     CategoryCompute,
		},
		{
			name:     "sql serverless compute submeter lifts to compute",
			meter:    "sql database",
			subMeter: "SQL Database General Purpose - Serverless - Compute Gen5",
			want:     CategoryCompute,
		},
		{
			name:     "postgres storage submeter stays storage",
			meter:    "azure database for postgresql",
			subMeter: "Az DB for PostgreSQL Flexible Server Storage",
			want:     CategoryStorage,
		},
		{
			name:     "mysql storage submeter stays storage",
			meter:    "azure database for mysql",
			subMeter: "Azure Database for MySQL Flexible Server Storage",
			want:     CategoryStorage,
		},
		{
			name:     "mysql backup submeter stays storage",
			meter:    "azure database for mysql",
			subMeter: "Azure Database for MySQL Flexible Server Backup Storage",
			want:     CategoryStorage,
		},
		{
			name:     "sql storage submeter stays storage",
			meter:    "sql database",
			subMeter: "SQL Database Single/Elastic Pool General Purpose - Storage",
			want:     CategoryStorage,
		},

		// False-positive guards: word-boundary token match, not bare substring.
		{
			name:     "compute-optimized storage is not a compute token",
			meter:    "azure database for postgresql",
			subMeter: "Compute-Optimized Storage",
			want:     CategoryStorage,
		},
		{
			name:     "precompute index is not a compute token",
			meter:    "azure database for postgresql",
			subMeter: "Precompute Index Storage",
			want:     CategoryStorage,
		},
		{
			name:     "postgres blank submeter is fail-safe storage",
			meter:    "azure database for postgresql",
			subMeter: "",
			want:     CategoryStorage,
		},

		// Descope proof: Cosmos is no longer fused, so the base storage wins even
		// with a "Compute" token in the sub-category.
		{
			name:     "cosmos descoped: compute token does not lift",
			meter:    "azure cosmos db",
			subMeter: "Provisioned Throughput Compute",
			want:     CategoryStorage,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CoarseCategory(tt.meter, tt.subMeter, tt.meterName); got != tt.want {
				t.Errorf("CoarseCategory(%q, %q, %q) = %q, want %q", tt.meter, tt.subMeter, tt.meterName, got, tt.want)
			}
		})
	}
}

// TestRouteCostRows_DBComputeStorageSplitConservation is the conservation gate: a
// single DB resource that returns a compute (vCore) Usage row and a storage Usage row under the SAME fused MeterCategory now yields TWO :CostLine nodes —
// one categorized compute, one storage — whose EUR sums byte-for-byte to the
// pre-split lumped total. Re-bucketing only: no amount created or destroyed, only the
// category attribution of sub-amounts changes.
func TestRouteCostRows_DBComputeStorageSplitConservation(t *testing.T) {
	t.Parallel()

	const resID = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.dbforpostgresql/flexibleservers/contoso-pg-01"

	// Unrounded amounts, as Cost Management returns them.
	const (
		computeAmount = 213.418760251937
		storageAmount = 47.2286193018845
	)
	rows := []CostRow{
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Azure Database for PostgreSQL", MeterSubCategory: "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute", PricingModel: "OnDemand", Amount: computeAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Azure Database for PostgreSQL", MeterSubCategory: "Az DB for PostgreSQL Flexible Server Storage", PricingModel: "OnDemand", Amount: storageAmount},
	}
	routing := RouteCostRows(rows, "2026-05", 2)

	if len(routing.Lines) != 2 {
		t.Fatalf("got %d lines, want 2 (compute leaf + storage leaf)", len(routing.Lines))
	}

	byCategory := map[string]float64{}
	keys := map[string]struct{}{}
	var total float64
	for _, l := range routing.Lines {
		byCategory[l.Category] += l.Amount
		keys[l.Key] = struct{}{}
		total += l.Amount
	}

	// The compute leaf and storage leaf are genuinely distinct :CostLine nodes
	// (category is part of the key), so they must land on 2 distinct keys.
	if len(keys) != 2 {
		t.Fatalf("got %d distinct keys, want 2 (compute + storage on distinct keys)", len(keys))
	}
	if got := byCategory[CategoryCompute]; got != computeAmount {
		t.Errorf("compute leaf EUR = %v, want %v", got, computeAmount)
	}
	if got := byCategory[CategoryStorage]; got != storageAmount {
		t.Errorf("storage leaf EUR = %v, want %v", got, storageAmount)
	}
	// Conservation: the split sums to the pre-split lumped total. The constant sum
	// is exact and rounded once while the routed sum rounds per addition, hence 1e-9.
	const wantTotal = computeAmount + storageAmount // 260.65 EUR
	if !approx(total, wantTotal, 1e-9) {
		t.Fatalf("Σ split EUR = %v, want %v (re-bucketing must conserve)", total, wantTotal)
	}
}

// TestRouteCostRows_DBPerResourceConservation is the per-resource
// conservation gate for a three-meter DB: one resource returns a compute, a
// storage, and a backup Usage row under the SAME fused MeterCategory (MySQL
// Burstable sub-cats, unrounded amounts). Routing must (a) conserve amount (within float rounding),
// (b) attribute the compute meter to compute and BOTH storage+backup to storage,
// and (c) collapse storage+backup onto a single storage :CostLine (same category
// → same key) leaving exactly two lines.
func TestRouteCostRows_DBPerResourceConservation(t *testing.T) {
	t.Parallel()

	const resID = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.dbformysql/flexibleservers/contoso-mysql-01"

	// MySQL Burstable sub-cats with unrounded amounts. NOTE the compute
	// Meter is the SKU name "B2MS" (not "vCore"): the WORD "Compute" in the
	// MeterSubCategory is the discriminator, not the Meter column.
	const (
		computeAmount = 88.6043127739518
		storageAmount = 3.91827604415273
		backupAmount  = 6.07142258830692
	)
	rows := []CostRow{
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Azure Database for MySQL", MeterSubCategory: "Azure Database for MySQL Flexible Server Burstable BS Series Compute", PricingModel: "OnDemand", Amount: computeAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Azure Database for MySQL", MeterSubCategory: "Azure Database for MySQL Flexible Server Storage", PricingModel: "OnDemand", Amount: storageAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Azure Database for MySQL", MeterSubCategory: "Azure Database for MySQL Flexible Server Backup Storage", PricingModel: "OnDemand", Amount: backupAmount},
	}
	routing := RouteCostRows(rows, "2026-05", 2)

	byCategory := map[string]float64{}
	keys := map[string]struct{}{}
	var total float64
	for _, l := range routing.Lines {
		byCategory[l.Category] += l.Amount
		keys[l.Key] = struct{}{}
		total += l.Amount
	}

	// (a) Conservation against an INDEPENDENTLY declared total — the expected total
	// is NOT derived from the split output. A Go constant expression is evaluated
	// exactly and rounded once, while the routed sum rounds at every float64 addition,
	// so the comparison allows a 1e-9 absolute tolerance.
	const wantTotal = 88.6043127739518 + 3.91827604415273 + 6.07142258830692
	if !approx(total, wantTotal, 1e-9) {
		t.Fatalf("Σ routed EUR = %v, want %v (re-bucketing must conserve)", total, wantTotal)
	}

	// (b) Categories are exactly {compute, storage}: compute leaf == compute input;
	// storage leaf == storage + backup inputs summed.
	if got := byCategory[CategoryCompute]; !approx(got, computeAmount, 1e-9) {
		t.Errorf("compute leaf EUR = %v, want %v", got, computeAmount)
	}
	if got, want := byCategory[CategoryStorage], storageAmount+backupAmount; !approx(got, want, 1e-9) {
		t.Errorf("storage leaf EUR = %v, want %v (storage + backup)", got, want)
	}

	// (c) Exactly two lines on two distinct keys: storage and backup aggregate onto
	// one storage line (same category → same key), compute is its own.
	if len(routing.Lines) != 2 {
		t.Fatalf("got %d lines, want 2 (compute leaf + aggregated storage leaf)", len(routing.Lines))
	}
	if len(keys) != 2 {
		t.Fatalf("got %d distinct keys, want 2", len(keys))
	}
}

// TestRouteCostRows_StorageOperationsSplitConservation is the storage operations
// conservation gate: one storage account returning a capacity meter, two distinct
// operations meters (Read + Write), and a bandwidth meter under the same period now yields
// THREE :CostLine leaves — storage (capacity), operations (Read+Write aggregated),
// network (bandwidth) — whose EUR sums byte-for-byte to the pre-split lumped total.
// The two distinct operation meters collapse onto ONE operations line (same category
// → same key), proving there is no single Meter to store. Re-bucketing only: no amount
// created or destroyed.
func TestRouteCostRows_StorageOperationsSplitConservation(t *testing.T) {
	t.Parallel()

	const resID = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.storage/storageaccounts/sa1"

	const (
		capacityAmount = 142.60
		readAmount     = 9.35
		writeAmount    = 0.15
		bandwidth      = 2.50
	)
	rows := []CostRow{
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", MeterSubCategory: "General Block Blob", Meter: "LRS Data Stored", PricingModel: "OnDemand", Amount: capacityAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", MeterSubCategory: "General Block Blob", Meter: "Read Operations", PricingModel: "OnDemand", Amount: readAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", MeterSubCategory: "General Block Blob", Meter: "LRS Write Operations", PricingModel: "OnDemand", Amount: writeAmount},
		{ResourceID: resID, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Bandwidth", Meter: "Geo-Replication Data transfer", PricingModel: "OnDemand", Amount: bandwidth},
	}
	routing := RouteCostRows(rows, "2026-05", 2)

	byCategory := map[string]float64{}
	keys := map[string]struct{}{}
	var total float64
	for _, l := range routing.Lines {
		byCategory[l.Category] += l.Amount
		keys[l.Key] = struct{}{}
		total += l.Amount
	}

	// Three distinct leaves on three distinct keys: the two operation meters
	// aggregate onto ONE operations line (same category → same key).
	if len(routing.Lines) != 3 {
		t.Fatalf("got %d lines, want 3 (storage + operations + network)", len(routing.Lines))
	}
	if len(keys) != 3 {
		t.Fatalf("got %d distinct keys, want 3", len(keys))
	}
	if got := byCategory[CategoryStorage]; got != capacityAmount {
		t.Errorf("storage leaf EUR = %v, want %v", got, capacityAmount)
	}
	if got, want := byCategory[CategoryOperations], readAmount+writeAmount; !approx(got, want, 1e-9) {
		t.Errorf("operations leaf EUR = %v, want %v (read + write aggregated)", got, want)
	}
	if got := byCategory[CategoryNetwork]; got != bandwidth {
		t.Errorf("network leaf EUR = %v, want %v", got, bandwidth)
	}
	// Conservation: the split sums to the pre-split lumped total. The constant sum
	// is exact and rounded once while the routed sum rounds per addition, hence 1e-9.
	const wantTotal = capacityAmount + readAmount + writeAmount + bandwidth
	if !approx(total, wantTotal, 1e-9) {
		t.Fatalf("Σ split EUR = %v, want %v (re-bucketing must conserve)", total, wantTotal)
	}
}

// TestCategoryVocabularyClosed asserts the meter splits stay within the closed
// coarse-category vocabulary. The fused-DB compute split reuses CategoryCompute; the
// storage operations split adds exactly one value, CategoryOperations — no other new
// bucket. Both split outputs must be in the closed set.
func TestCategoryVocabularyClosed(t *testing.T) {
	t.Parallel()

	want := map[string]struct{}{
		CategoryCompute:     {},
		CategoryStorage:     {},
		CategoryOperations:  {},
		CategoryNetwork:     {},
		CategoryOther:       {},
		CategoryReservation: {},
	}
	if len(want) != 6 {
		t.Fatalf("expected exactly 6 category values, got %d", len(want))
	}
	// The fused-DB compute lift produces one of the closed values. Use a real
	// captured compute sub-cat so the split actually fires.
	compute := CoarseCategory("azure database for postgresql", "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute", "")
	if _, ok := want[compute]; !ok {
		t.Errorf("compute split produced unknown category %q outside the closed vocabulary", compute)
	}
	// The storage operations lift produces CategoryOperations — within the closed set.
	ops := CoarseCategory("Storage", "", "Read Operations")
	if _, ok := want[ops]; !ok {
		t.Errorf("operations split produced unknown category %q outside the closed vocabulary", ops)
	}
	if ops != CategoryOperations {
		t.Errorf("operations split = %q, want %q", ops, CategoryOperations)
	}
}

func TestIsReservationPurchaseID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id   string
		want bool
	}{
		{"/providers/Microsoft.Capacity/reservationOrders/abc", true},
		{"/providers/microsoft.capacity/reservationorders/abc", true},
		{"/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsReservationPurchaseID(tt.id); got != tt.want {
			t.Errorf("IsReservationPurchaseID(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

func TestRouteCostRows(t *testing.T) {
	t.Parallel()

	rows := []CostRow{
		{ResourceID: "/subscriptions/s1/resourceGroups/rg/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Virtual Machines", Amount: 100, Currency: "PLN"},
		// Two distinct reservationOrders on s1 must AGGREGATE into one summed
		// per-sub reservations CostLine (50 + 30 = 80) — not collapse to one row.
		// Their (blank) MeterCategory is overridden to the STABLE CategoryReservation
		// so both share one key and SUM.
		{ResourceID: "/providers/Microsoft.Capacity/reservationOrders/abc", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 50, Currency: "PLN"},
		{ResourceID: "/providers/Microsoft.Capacity/reservationOrders/xyz", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 30, Currency: "PLN"},
		// Blank resourceId WITH a real subscription → per-sub unattributed bucket.
		{ResourceID: "", SubscriptionID: "s1", ChargeType: "Usage", Amount: 7, Currency: "PLN"},
		{ResourceID: "/providers/Microsoft.Capacity/reservationOrders/def", SubscriptionID: "s2", ChargeType: "Purchase", Amount: 25, Currency: "PLN"},
		// Blank resourceId AND blank subscription → tenant-level m365 bucket.
		{ResourceID: "", SubscriptionID: "", ChargeType: "Usage", Amount: 3, Currency: "PLN"},
	}

	routing := RouteCostRows(rows, "2026-05", 2)
	// 6 source rows aggregate to 5 distinct owner/category keys (the two s1
	// purchases merge): real(100) + s1-purchases(80) + s1-unattributed(7) +
	// s2-purchase(25) + m365-blank-blank(3) = 5 lines.
	if len(routing.Lines) != 5 {
		t.Fatalf("got %d lines, want 5 (s1 purchases aggregated)", len(routing.Lines))
	}

	// Total must be preserved exactly (nothing dropped): 100+50+30+7+25+3 = 215.
	var total float64
	ownerOf := map[float64]string{}
	categoryOf := map[float64]string{}
	pricingOf := map[float64]string{}
	for _, l := range routing.Lines {
		total += l.Amount
		ownerOf[l.Amount] = l.ResourceID
		categoryOf[l.Amount] = l.Category
		pricingOf[l.Amount] = l.PricingCategory
		if l.Currency != "PLN" {
			t.Errorf("line currency = %q, want the rows' PLN", l.Currency)
		}
		if l.BillingPeriod != "2026-05" {
			t.Errorf("billing period = %q", l.BillingPeriod)
		}
		if l.Metric != MetricActual {
			t.Errorf("line metric = %q, want %q (actual everywhere in routing)", l.Metric, MetricActual)
		}
		if l.ReservationID != "" || l.SKU != "" {
			t.Errorf("routed line carries reservation_id/sku: %+v", l)
		}
	}
	if total != 215 {
		t.Fatalf("aggregated total = %v, want 215 (no amount lost)", total)
	}
	if ownerOf[100] != "/subscriptions/s1/resourcegroups/rg/providers/p/r/a" {
		t.Errorf("real owner not lowercased: %q", ownerOf[100])
	}
	if ownerOf[80] != SyntheticReservationsID("s1") {
		t.Errorf("s1 aggregated purchase (80) owner = %q, want %q", ownerOf[80], SyntheticReservationsID("s1"))
	}
	if ownerOf[25] != SyntheticReservationsID("s2") {
		t.Errorf("s2 purchase owner = %q, want %q", ownerOf[25], SyntheticReservationsID("s2"))
	}
	// Blank resourceId WITH a real subscription routes to the per-sub unattributed
	// synthetic, NOT the tenant-level m365 bucket.
	if ownerOf[7] != SyntheticUnattributedID("s1") {
		t.Errorf("blank-id (sub s1) owner = %q, want %q", ownerOf[7], SyntheticUnattributedID("s1"))
	}
	if ownerOf[7] == SyntheticM365ID() {
		t.Errorf("blank-id (sub s1) owner = %q, must NOT be m365 %q", ownerOf[7], SyntheticM365ID())
	}
	// Blank resourceId AND blank subscription falls through to the tenant-level m365.
	if ownerOf[3] != SyntheticM365ID() {
		t.Errorf("blank-id blank-sub owner = %q, want %q", ownerOf[3], SyntheticM365ID())
	}
	// The real usage line carries its coarse meter category; the reservation lump
	// carries the stable CategoryReservation (so its rows shared one key and summed).
	if categoryOf[100] != CategoryCompute {
		t.Errorf("real usage line category = %q, want %q", categoryOf[100], CategoryCompute)
	}
	if categoryOf[80] != CategoryReservation {
		t.Errorf("reservation lump category = %q, want %q", categoryOf[80], CategoryReservation)
	}
	// The unattributed line keeps its coarse meter category (blank meter → 'other');
	// it is NOT pinned to 'reservation'.
	if categoryOf[7] != CategoryOther {
		t.Errorf("unattributed line category = %q, want %q", categoryOf[7], CategoryOther)
	}
	// None of the fixture rows carry a PricingModel, so every routed line's
	// pricing_category is PricingUnknown (MapPricingCategory("") = unknown).
	for amount, pc := range pricingOf {
		if pc != PricingUnknown {
			t.Errorf("line %v pricing_category = %q, want %q (no PricingModel on fixture rows)", amount, pc, PricingUnknown)
		}
	}

	// Synthetics: two per-sub reservations + one unattributed + one m365.
	gotBuckets := map[string]int{}
	for _, syn := range routing.Synthetics {
		if len(syn.Hierarchy) != 2 {
			t.Fatalf("synthetic %q hierarchy = %v, want 2 levels", syn.ResourceID, syn.Hierarchy)
		}
		gotBuckets[syn.Hierarchy[1]]++
		if syn.Type != "synthetic" {
			t.Errorf("synthetic %q has type %q, want synthetic", syn.ResourceID, syn.Type)
		}
		// Every cost-conservation synthetic groups under 'shared' at level 1 — never
		// the real-resource 'unknown' bucket.
		if syn.Hierarchy[0] != GroupShared {
			t.Errorf("synthetic %q has level-1 value %q, want %q", syn.ResourceID, syn.Hierarchy[0], GroupShared)
		}
	}
	if gotBuckets[BucketReservations] != 2 {
		t.Errorf("got %d reservations synthetics, want 2", gotBuckets[BucketReservations])
	}
	if gotBuckets[BucketUnattributed] != 1 {
		t.Errorf("got %d unattributed synthetics, want 1", gotBuckets[BucketUnattributed])
	}
	if gotBuckets[BucketM365] != 1 {
		t.Errorf("got %d m365 synthetics, want 1", gotBuckets[BucketM365])
	}

	// The unattributed synthetic carries the real subscription so the store links
	// it under its subscription (not the tenant): SubscriptionID s1, bucket
	// 'unattributed', type 'synthetic'.
	var foundUnattributed bool
	for _, syn := range routing.Synthetics {
		if syn.ResourceID != SyntheticUnattributedID("s1") {
			continue
		}
		foundUnattributed = true
		if syn.SubscriptionID != "s1" {
			t.Errorf("unattributed synthetic subscription = %q, want s1", syn.SubscriptionID)
		}
		if got := syn.Hierarchy[len(syn.Hierarchy)-1]; got != BucketUnattributed {
			t.Errorf("unattributed synthetic bucket = %q, want %q", got, BucketUnattributed)
		}
		if syn.Type != "synthetic" {
			t.Errorf("unattributed synthetic type = %q, want synthetic", syn.Type)
		}
	}
	if !foundUnattributed {
		t.Errorf("no unattributed synthetic with id %q found", SyntheticUnattributedID("s1"))
	}
}

func TestParseARMID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id       string
		wantSub  string
		wantRG   string
		wantType string
	}{
		{"/subscriptions/S1/resourceGroups/RG1/providers/Microsoft.Compute/Disks/x", "s1", "rg1", "microsoft.compute/disks"},
		{"/subscriptions/s1/providers/Microsoft.Storage/storageAccounts/x", "s1", "", "microsoft.storage/storageaccounts"},
		{"/providers/Microsoft.Capacity/reservationOrders/abc", "", "", "microsoft.capacity/reservationorders"},
		{"", "", "", ""},
	}
	for _, tt := range tests {
		got := ParseARMID(tt.id)
		if got.SubscriptionID != tt.wantSub || got.ResourceGroup != tt.wantRG || got.Type != tt.wantType {
			t.Errorf("ParseARMID(%q) = %+v, want sub=%q rg=%q type=%q", tt.id, got, tt.wantSub, tt.wantRG, tt.wantType)
		}
	}
}

func TestSortedBreakdown(t *testing.T) {
	t.Parallel()

	r := CostReconciliation{
		Total: 100,
		ByKey: map[string]float64{"a": 10, "b": 70, "c": 20},
	}
	got := r.SortedBreakdown()
	if len(got) != 3 {
		t.Fatalf("got %d, want 3", len(got))
	}
	if got[0].Key != "b" || got[1].Key != "c" || got[2].Key != "a" {
		t.Fatalf("not sorted desc by amount: %+v", got)
	}
	if got[0].Percent != 70 {
		t.Errorf("pct = %v, want 70", got[0].Percent)
	}
}
