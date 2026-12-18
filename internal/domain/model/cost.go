package model

import (
	"crypto/sha1" // #nosec G505 -- not a security primitive: sha1 is used only to content-address a stable :CostLine MERGE key, never for crypto.
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"
)

// CostRow is one row of the Cost Management Query API response, source-shaped
// before routing. Amount is the billed amount in Currency, the row's billing
// currency, which the adapter parses (ParseCurrency) before a row is admitted, so it
// is never blank. ResourceID and SubscriptionID are lowercased by the adapter.
// PricingModel is the raw Azure PricingModel dimension (OnDemand, Reservation,
// Spot, SavingsPlan, or blank); it is normalized via MapPricingCategory into the
// :CostLine pricing_category and is part of the routed line's identity.
// Meter is the raw Azure MeterName dimension. It is an input to CoarseCategory:
// a meter whose last token is "Operations" splits out of storage into
// CategoryOperations. It is NOT part of the :CostLine key — the many distinct
// operation meters (Read/Write/Delete/List) aggregate into one operations line per
// resource — but the routed line keeps its per-meter breakdown
// (CostLineNode.Meters, grouped by (MeterSubCategory, Meter)).
type CostRow struct {
	ResourceID       string
	SubscriptionID   string
	ChargeType       string
	MeterCategory    string
	MeterSubCategory string
	Meter            string
	PricingModel     string
	Amount           float64
	Currency         Currency
}

// CostLineNode is a :CostLine ready to persist, keyed and routed to an owning
// :AzureResource (real or synthetic). Amount is in Currency, the billing currency of
// the rows summed into it; it is never converted.
//
// Metric distinguishes actual (billed) lines from amortized reservation lines
// (written by the amortization pass). Category is the coarse cost category (compute|storage|operations|network|other,
// or 'reservation' for reservation artifacts). ReservationID and SKU are set on
// amortized lines that trace to exactly one reservation order; they are empty on
// actual lines and on amortized consumer lines fed by more than one order.
//
// PricingCategory is the normalized on-demand/reservation/spot/savings-plan/unknown
// classification of the source charge (see MapPricingCategory); it is part of the
// :CostLine identity. CommitmentID, CommitmentType, and CommitmentStatus are FOCUS
// CommitmentDiscount fields populated on the amortization path (consumer, waste,
// and unmatched amortized lines); they stay empty on routed actual lines.
type CostLineNode struct {
	Key              string
	ResourceID       string // owning resource (real or synthetic), lowercased
	BillingPeriod    string // YYYY-MM
	ChargeType       string
	Metric           string
	Category         string
	PricingCategory  string
	CommitmentID     string
	CommitmentType   string
	CommitmentStatus string
	ReservationID    string
	SKU              string
	// MeterSubCategory is the raw Azure MeterSubCategory; for a DB compute line it
	// equals the retail productName and is the reservation join key.
	// Empty on non-DB lines. NOT part of CostLineKey — a stored property only.
	MeterSubCategory string
	// Meters is the line's per-meter breakdown, one entry per distinct
	// (MeterSubCategory, Meter) of the rows summed into the line, amounts unrounded,
	// in first-seen order. Σ Meters[].Amount = Amount (CheckMeterConservation).
	// Set on every routed actual line; nil on amortized lines, which have no meter.
	Meters   []MeterAmount
	Amount   float64
	Currency string
}

// MeterAmount is one meter's unrounded amount within a :CostLine, in the line's
// currency. Name may be empty: Azure reports some rows (a savings-plan purchase)
// without a meter.
type MeterAmount struct {
	SubCategory string
	Name        string
	Amount      float64
}

// meterConservationTolerance is the allowed |Σ meters − line| per line. Both sides
// are sums of the same unrounded row amounts, so real drift is ~1e-12; never
// compare minor-unit-rounded values (rounding each meter first leaves lines off by
// exactly one minor unit). It is far tighter than the tree's one-minor-unit
// per-category check on purpose: a category sums several lines, so a per-line
// minor-unit allowance could pass sync and then fail the tree check for the whole
// month. It is a float-noise bound, independent of currency.
const meterConservationTolerance = 1e-6

// CheckMeterConservation is the sync gate over routed actual lines: every line must
// carry at least one meter, and its unrounded Σ meter amounts must equal its Amount
// within meterConservationTolerance. Lines of any other metric are skipped (amortized
// lines have no meter). It returns an error naming the first failing line.
func CheckMeterConservation(lines []CostLineNode) error {
	for _, l := range lines {
		if l.Metric != MetricActual {
			continue
		}
		if len(l.Meters) == 0 {
			return fmt.Errorf("meter conservation failed: actual line %s (%s, %s) has no meters", l.Key, l.ResourceID, l.Category)
		}
		var sum float64
		for _, m := range l.Meters {
			sum += m.Amount
		}
		// Negated <= so a NaN amount fails the gate instead of slipping past it.
		if !(math.Abs(sum-l.Amount) <= meterConservationTolerance) {
			return fmt.Errorf("meter conservation failed: line %s (%s, %s) Σ meters %.6f != line %.6f %s",
				l.Key, l.ResourceID, l.Category, sum, l.Amount, l.Currency)
		}
	}
	return nil
}

// CostLineKey computes the stable :CostLine key as sha1(lower(resource_id) |
// billing_period | charge_type | category | metric | pricing_category),
// hex-encoded. The 6-tuple is the natural identity of a month's charge against a
// resource for a charge type, cost category, metric (actual vs amortized), and
// pricing model, so re-running a month MERGEs onto the same node rather than
// appending. Category and metric are part of the identity because one resource can
// carry, in the same month, both an actual line and an amortized line, and distinct
// cost categories — each must be its own node.
//
// pricing_category is part of the identity for the same reason: with
// PricingModel added as a Query API grouping dimension, one resource can return
// BOTH an OnDemand and a Reservation Usage row in the same charge_type/category/
// month. Those are genuinely distinct FOCUS charges, so each must be its own node;
// without pricing_category in the key they would MERGE onto one node and silently
// drop amount. Adding it is conservation-safe — it is a finer partition of the same
// rows, so Σ is unchanged.
func CostLineKey(resourceID, billingPeriod, chargeType, category, metric, pricingCategory string) string {
	h := sha1.New() // #nosec G401 -- content-addressing hash for the :CostLine key, not a cryptographic use; collision resistance is not relied upon.
	h.Write([]byte(strings.ToLower(resourceID)))
	h.Write([]byte("|"))
	h.Write([]byte(billingPeriod))
	h.Write([]byte("|"))
	h.Write([]byte(chargeType))
	h.Write([]byte("|"))
	h.Write([]byte(category))
	h.Write([]byte("|"))
	h.Write([]byte(metric))
	h.Write([]byte("|"))
	h.Write([]byte(pricingCategory))
	return hex.EncodeToString(h.Sum(nil))
}

// Normalized pricing_category values classifying a charge's pricing model. Anything
// absent, empty, or unrecognized maps to PricingUnknown (never PricingOnDemand).
const (
	PricingOnDemand    = "on-demand"
	PricingReservation = "reservation"
	PricingSpot        = "spot"
	PricingSavingsPlan = "savings-plan"
	PricingUnknown     = "unknown"
)

// pricingCategoryByModel maps a lowercased, trimmed Azure PricingModel dimension to
// a normalized pricing_category. Anything absent is PricingUnknown.
var pricingCategoryByModel = map[string]string{
	"ondemand":    PricingOnDemand,
	"reservation": PricingReservation,
	"spot":        PricingSpot,
	"savingsplan": PricingSavingsPlan,
}

// MapPricingCategory normalizes a raw Azure PricingModel dimension into a
// pricing_category. Matching is case-insensitive against the known vocabulary
// (OnDemand, Reservation, Spot, SavingsPlan); empty, absent, or any unrecognized
// value falls through to PricingUnknown — deliberately NOT PricingOnDemand, so an
// unmapped pricing model is never silently treated as on-demand.
func MapPricingCategory(pricingModel string) string {
	if c, ok := pricingCategoryByModel[strings.ToLower(strings.TrimSpace(pricingModel))]; ok {
		return c
	}
	return PricingUnknown
}

// FOCUS CommitmentDiscount status/type values carried on amortized reservation
// lines. The status values are FOCUS 1.4 CommitmentDiscountStatus's allowed
// values (§3.1.26.2, exact casing): Used for consumed capacity (matched or
// unmatched consumers), Unused for the reservation's waste.
const (
	CommitmentStatusUsed      = "Used"
	CommitmentStatusUnused    = "Unused"
	CommitmentTypeReservation = "reservation"
)

// Metric values distinguish actual billed cost from amortized reservation cost.
const (
	// MetricActual marks a line carrying real billed spend (Usage, Purchase, etc.).
	MetricActual = "actual"
	// MetricAmortized marks a reservation cost spread onto a consumer, a per-order
	// waste node, or a per-order unmatched bucket (by the amortization pass).
	MetricAmortized = "amortized"
)

// Coarse cost-category values. CategoryReservation tags reservation artifacts
// (the per-sub Purchase lump and all amortized reservation lines); the others
// classify direct (Usage) spend by MeterCategory. CategoryOperations is the
// transactions split of storage: a storage-base meter whose name ends in
// the word "Operations" is lifted out of CategoryStorage into its own leaf.
const (
	CategoryCompute     = "compute"
	CategoryStorage     = "storage"
	CategoryOperations  = "operations"
	CategoryNetwork     = "network"
	CategoryOther       = "other"
	CategoryReservation = "reservation"
)

// fusedDBMeterCategories is the set of lowercased Azure MeterCategories that fuse
// a resource's compute and storage/backup meters under one MeterCategory and today
// map (in coarseCategoryByMeter) to CategoryStorage. For these — and ONLY these —
// CoarseCategory inspects the MeterSubCategory to lift the compute meter(s) out to
// CategoryCompute (minimal scope, fused categories only).
// Scoped to the RELATIONAL, Compute-sub-cat engines only: each emits a
// "…Compute" MeterSubCategory for its vCore meter (verified against the real Cost
// Management export). Cosmos DB and Redis Cache are DESCOPED: they bill on
// throughput / cache-tier and emit no "…Compute" sub-cat, so the split has
// nothing to lift; they were enrolled on assumption and are excluded pending
// real fixtures. Single-concern MeterCategories ("storage", "virtual machines")
// are NOT here and are never meter-split.
var fusedDBMeterCategories = map[string]struct{}{
	"azure database for postgresql": {},
	"azure database for mysql":      {},
	"azure database for mariadb":    {},
	"sql database":                  {},
}

// computeMeterSubCategoryMarker is the case-insensitive whitespace-delimited token
// in a fused DB MeterSubCategory that identifies the compute (vCore) meter — e.g.
// "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series
// Compute". It is matched as a whole token, not a bare substring: the Meter column is NOT a reliable discriminator (a Burstable
// compute meter is named by its SKU, e.g. "B2MS", not "vCore"), whereas the word
// "Compute" appears uniformly in every compute sub-cat and never in a storage or
// backup sub-cat ("…Storage", "…Backup Storage").
const computeMeterSubCategoryMarker = "compute"

// meterSubCategoryIsCompute reports whether a fused DB MeterSubCategory carries the
// compute (vCore) meter, by testing for "compute" as a whole whitespace-delimited
// token (case-insensitive). A token match — not a bare substring — so a sub-cat
// like "Compute-Optimized Storage" (token "compute-optimized") or "Precompute
// Index" (token "precompute") does NOT falsely lift to compute, while "…Series
// Compute" and "…Compute Gen5" do.
func meterSubCategoryIsCompute(sub string) bool {
	for _, token := range strings.Fields(sub) {
		if strings.ToLower(token) == computeMeterSubCategoryMarker {
			return true
		}
	}
	return false
}

// operationsMeterMarker is the case-insensitive whole-token suffix on a storage-base
// Azure Meter (MeterName) that identifies a transactions meter — e.g. "Read
// Operations", "S4 LRS Disk Operations", "All Other Operations", "Class 2
// Operations".
const operationsMeterMarker = "operations"

// meterIsOperations reports whether a storage-base Meter (MeterName) is a
// transactions meter, by testing whether its LAST whitespace-delimited token equals
// "operations" (case-insensitive). A whole-token match — not a bare substring — so
// "LRS Data Stored", "P30 LRS Disk", and "Cool Data Retrieval" are NOT operations,
// while "Read Operations", "LRS Write Operations", and "S4 LRS Disk Operations" are.
//
// Whole-token-suffix is the reliable operations signal across blob/file/disk meters
// (verified against the real Cost Management export). This is the OPPOSITE of the
// finding that the Meter column is unreliable for COMPUTE SKUs (a Burstable vCore
// meter is named by SKU, e.g. "B2MS", not "vCore") — that is a different problem.
// The two lifts compose cleanly because a compute meter never ends in "Operations":
// the fused-DB compute lift fires first, and this check only sees rows still classed storage.
func meterIsOperations(meter string) bool {
	fields := strings.Fields(meter)
	if len(fields) == 0 {
		return false
	}
	return strings.ToLower(fields[len(fields)-1]) == operationsMeterMarker
}

// coarseCategoryByMeter maps a lowercased Azure MeterCategory to a coarse cost
// category. Anything not present (including the empty string) is CategoryOther.
var coarseCategoryByMeter = map[string]string{
	// compute
	"virtual machines":          CategoryCompute,
	"virtual machines licenses": CategoryCompute,
	"azure kubernetes service":  CategoryCompute,
	"container instances":       CategoryCompute,
	"azure app service":         CategoryCompute,
	"functions":                 CategoryCompute,
	// storage
	"storage":                       CategoryStorage,
	"azure database for postgresql": CategoryStorage,
	"azure database for mysql":      CategoryStorage,
	"azure database for mariadb":    CategoryStorage,
	"azure cosmos db":               CategoryStorage,
	"sql database":                  CategoryStorage,
	"azure backup":                  CategoryStorage,
	"redis cache":                   CategoryStorage,
	// network
	"virtual network":          CategoryNetwork,
	"bandwidth":                CategoryNetwork,
	"load balancer":            CategoryNetwork,
	"application gateway":      CategoryNetwork,
	"azure front door service": CategoryNetwork,
	"vpn gateway":              CategoryNetwork,
	"content delivery network": CategoryNetwork,
	"azure dns":                CategoryNetwork,
	"expressroute":             CategoryNetwork,
	"ip addresses":             CategoryNetwork,
}

// CoarseCategory maps a raw Azure (MeterCategory, MeterSubCategory, Meter) triple to
// one of compute, storage, operations, network, or other. The base category comes
// from the case-insensitive MeterCategory vocabulary; anything unknown or empty
// falls through to CategoryOther.
//
// Two finer partitions apply within the storage base, composed in order:
//
//  1. Fused-DB compute lift: for the fused DB
//     MeterCategories (PostgreSQL/MySQL/MariaDB/SQL) that otherwise collapse a
//     resource's compute AND storage/backup meters into a single storage bucket, the
//     MeterSubCategory is inspected to lift the compute meter out: if it carries
//     "compute" as a whole whitespace-delimited token (meterSubCategoryIsCompute) the
//     line is CategoryCompute. The match is word-boundary, not bare-substring, so
//     "Compute-Optimized Storage" or "Precompute Index" do not falsely lift.
//
//  2. Operations split: for ANY storage-base meter still classed storage
//     after the compute lift, if the Meter (MeterName) ends in the whole word
//     "Operations" (meterIsOperations) the line is CategoryOperations — the
//     transactions leaf beside the capacity leaf. This composes after the compute
//     lift because a fused-DB compute meter never ends in "Operations".
//
// Both are FAIL-SAFE — they only ever reclassify a storage line when the meter
// explicitly says so; a blank or unknown MeterSubCategory/Meter keeps the pre-split
// storage attribution. Single-concern MeterCategories are never compute-split, but
// the operations split is by-meter, not by-resource-type, so a
// storage-base meter (e.g. managed-disk "S4 LRS Disk Operations") splits regardless.
// compute / network / other are untouched.
func CoarseCategory(meterCategory, meterSubCategory, meter string) string {
	key := strings.ToLower(strings.TrimSpace(meterCategory))
	base, ok := coarseCategoryByMeter[key]
	if !ok {
		return CategoryOther
	}
	if base == CategoryStorage {
		if _, fused := fusedDBMeterCategories[key]; fused && meterSubCategoryIsCompute(meterSubCategory) {
			return CategoryCompute
		}
		if meterIsOperations(meter) {
			return CategoryOperations
		}
	}
	return base
}

// reservationOrderMarker identifies a Reservation Purchase resource id. Such rows
// carry a /providers/Microsoft.Capacity/reservationOrders/... id and a Purchase
// charge type; they route to the per-subscription reservations synthetic.
const reservationOrderMarker = "/providers/microsoft.capacity/reservationorders/"

// IsReservationPurchaseID reports whether resourceID is a reservation order id
// (case-insensitive). Reservation Purchase rows carry such an id.
func IsReservationPurchaseID(resourceID string) bool {
	return strings.Contains(strings.ToLower(resourceID), reservationOrderMarker)
}

// SyntheticReservationsID is the synthetic :AzureResource id that holds a
// subscription's reservation Purchase lump (component 'reservations').
func SyntheticReservationsID(subscriptionID string) string {
	return "synthetic://reservations/" + strings.ToLower(subscriptionID)
}

// SyntheticUnattributedID is the synthetic :AzureResource id that holds a
// subscription's blank-resourceId (unattributed) actual spend — billed amount the
// Cost Management Query API returns with no resourceId but a real subscription.
// Keyed PER SUBSCRIPTION so the amount links and rolls up under its subscription
// (mirroring SyntheticReservationsID).
func SyntheticUnattributedID(subscriptionID string) string {
	return "synthetic://unattributed/" + strings.ToLower(subscriptionID)
}

// SyntheticM365ID is the tenant-level synthetic :AzureResource id that holds
// blank-subscription / Office 365 charges (component 'm365').
func SyntheticM365ID() string {
	return "synthetic://m365"
}

// SyntheticReservationWasteID is the synthetic :AzureResource id that holds a
// single reservation order's unused (wasted) amortized capacity. It is keyed PER
// ORDER (not per subscription) so each order's waste lands on its own identifiable
// node — the order id makes the :CostLine key unique and avoids the shared-key
// collapse where MERGE keeps only the last line.
func SyntheticReservationWasteID(orderID string) string {
	return "synthetic://reservation-waste/" + strings.ToLower(orderID)
}

// SyntheticReservationUnmatchedID is the synthetic :AzureResource id that holds a
// single reservation order's amortized amounts whose consumer instanceId is not in
// the inventory (e.g. a resource deleted before the sync). Keyed PER ORDER so the
// one aggregated unmatched line per order has a collision-free key.
func SyntheticReservationUnmatchedID(orderID string) string {
	return "synthetic://reservation-unmatched/" + strings.ToLower(orderID)
}

// ComponentReservations is the component value for the per-subscription
// reservation Purchase synthetic.
const ComponentReservations = "reservations"

// ComponentM365 is the component value for the tenant-level m365 synthetic.
const ComponentM365 = "m365"

// ComponentUnattributed is the component value for the per-subscription
// unattributed synthetic (blank-resourceId actual spend carrying a real
// subscription).
const ComponentUnattributed = "unattributed"

// ComponentReservationWaste is the component value for a per-order reservation
// waste synthetic (unused amortized capacity).
const ComponentReservationWaste = "reservation-waste"

// ComponentReservationUnmatched is the component value for a per-order reservation
// unmatched synthetic (amortized amounts whose consumer is not in inventory).
const ComponentReservationUnmatched = "reservation-unmatched"

// ComponentUnassigned is the fail-loud catch-all component. It must trend to ~0.
const ComponentUnassigned = "unassigned"

// ComponentMap is the classification CONFIG loaded from component-map.yaml. It is
// NOT a source of truth — tags are. It only (a) names the tag key
// carrying each of the three INDEPENDENT classification dimensions (solution,
// component, environment), all read verbatim with no closed-set validation, and (b)
// supplies ComponentByType, the ONLY structural fallback: a lowercased ARM resource
// type → component, used for resources that legitimately cannot carry a component
// tag (chiefly AKS-managed node-RG resources). solution and environment have no
// structural fallback — a subscription mixes solutions and environments, so the only
// honest second step is 'unknown'.
type ComponentMap struct {
	SolutionTagKey  string
	ComponentTagKey string
	EnvTagKey       string
	ComponentByType map[string]string
}

// ClassifyEnvironment resolves a resource's environment: the environment
// tag value verbatim when present, else 'unknown' (fail-loud). There is NO
// structural fallback — environment has no reliable structural signal.
func (m ComponentMap) ClassifyEnvironment(tagValue string) string {
	if tagValue != "" {
		return tagValue
	}
	return EnvironmentUnknown
}

// ClassifySolution resolves a resource's solution: the solution tag value
// verbatim when present, else 'unknown' (fail-loud). There is NO structural
// fallback — solution is independent of component and has no structural signal.
func (m ComponentMap) ClassifySolution(tagValue string) string {
	if tagValue != "" {
		return tagValue
	}
	return SolutionUnknown
}

// Classify resolves a resource's component by precedence: (1) the
// component tag value verbatim when present; (2) else the ComponentByType override
// keyed on the lowercased ARM type; (3) else 'unassigned' (fail-loud catch-all).
func (m ComponentMap) Classify(componentTagValue, armType string) string {
	if componentTagValue != "" {
		return componentTagValue
	}
	if c, ok := m.ComponentByType[strings.ToLower(armType)]; ok {
		return c
	}
	return ComponentUnassigned
}

// CostReconciliation is the post-ingest breakdown: the per-component amount totals
// and the grand total for a billing period. The sync logs its breakdown; the
// reconciliation checks compare its total with the fetched-row total or the
// actual-view total within a tolerance.
type CostReconciliation struct {
	BillingPeriod string
	Total         float64
	ByComponent   map[string]float64
}

// ComponentBreakdown is one component's share of the period total, used for an
// eyeball-friendly sorted log line.
type ComponentBreakdown struct {
	Component string
	Amount    float64
	Percent   float64
}

// SortedBreakdown returns the per-component totals sorted descending by amount (ties
// broken by component name) with each component's percentage of the total.
func (r CostReconciliation) SortedBreakdown() []ComponentBreakdown {
	out := make([]ComponentBreakdown, 0, len(r.ByComponent))
	for component, amount := range r.ByComponent {
		pct := 0.0
		if r.Total != 0 {
			pct = amount / r.Total * 100
		}
		out = append(out, ComponentBreakdown{Component: component, Amount: amount, Percent: pct})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Amount != out[j].Amount {
			return out[i].Amount > out[j].Amount
		}
		return out[i].Component < out[j].Component
	})
	return out
}
