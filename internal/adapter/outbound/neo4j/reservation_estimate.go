package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// reservationEstimateCandidatesQuery returns the reservation-estimate check's examined
// population: every LIVE reservable resource — a VM, a VM Scale Set, a
// PostgreSQL flexible server, or a managed disk — with >= 1 on-demand :CostLine
// (pricing_category='on-demand', metric='actual') in the billing period. A resource with no
// on-demand line is not examined (it is either fully covered or costless). Its reservation
// lines for the period are COUNTED, not filtered: the service skips a resource with any as
// reservation-covered, so the exclusion shows in the coverage record.
//
// Every join runs in a CALL {} subquery so the result is exactly ONE row per resource (no
// fan-out): the on-demand subquery collects the on-demand amounts into a list (the amount the
// saving is computed against) — a resource with N on-demand cost lines yields ONE row whose
// amounts list has N entries, which the SERVICE sums through model.Money (currency-checked,
// drift-free, failing loudly on a currency mismatch); the size(amounts)>0 guard drops a resource
// with zero on-demand lines; the reservation-count subquery counts the resource's
// reservation lines in ISOLATION.
//
// COVERAGE IS COMPUTE-SYMMETRIC FOR DBs: the reservation-count subquery applies the
// SAME compute gate as the on-demand anchor, so for a DB flexible server ONLY a category='compute'
// reservation line marks it covered. A storage (or backup) reservation line does NOT mark a DB's
// compute as covered — its genuinely-uncovered vCore compute still surfaces as a candidate. A
// vCore reservation only ever discounts compute, so the coverage gate must mirror the on-demand
// anchor; otherwise a DB with a storage reservation + uncovered compute would be wrongly excluded
// and its uncovered compute never flagged. A VM/VMSS is still covered by ANY reservation line (its
// first disjunct `NOT v.type IN [...]` holds), so VM behavior is provably unchanged.
//
// MONEY-TRUTHFULNESS (over-credit guard): for a DB flexible server the
// on-demand subquery is GATED to category='compute' so the candidate's amounts list is
// COMPUTE-ONLY — its storage and backup on-demand lines are excluded, because a vCore
// reservation only ever discounts the compute meter, never storage/backup. The gate
// `NOT v.type IN ['microsoft.dbforpostgresql/flexibleservers'] OR oc.category = 'compute'`
// is true for a VM/VMSS regardless of category (the first disjunct holds), so ALL their
// on-demand lines are collected exactly as before — VM behavior is provably unchanged. For a
// DB it forces oc.category='compute'. meter_sub_category (the head of the surviving lines,
// constant within the compute group) is carried out as the retail reservation join key.
//
// The `microsoft.dbforpostgresql/flexibleservers` type literal is now duplicated across THREE
// places in this Cypher string — the MATCH type filter, the on-demand compute gate, and the
// reservation-coverage compute gate — and they MUST stay byte-identical. (The shared Go constant
// model.armTypeDBFlexiblePostgres holds the same string but is deliberately NOT interpolated into
// the query string; the literal is kept inline by design.)
//
// MANAGED DISKS JOIN THE MATCH LIST ONLY: 'microsoft.compute/disks' is added to the
// MATCH type filter but NOT to the two compute gates. A disk is not the DB type, so the gates'
// first disjunct `NOT v.type IN ['...dbforpostgresql...']` holds for it — ANY reservation line
// covers a disk, and ALL its on-demand lines are collected (a disk's on-demand cost IS its
// single storage line). The disk carries disk_tier (the P-tier) and sku_json (its Premium SSD
// storage type is parsed by the service from the sku bag); it has no arm_sku_name. The DB type
// literal is still duplicated across THREE places (the MATCH filter, the on-demand compute gate,
// and the reservation-coverage compute gate) and they MUST stay byte-identical — the disk literal
// is added to the MATCH filter ONLY.
//
// SAVINGS-PLAN COVERAGE IS COUNTED, NOT FILTERED: savings_plan_lines counts the
// candidate's actual savings-plan lines; the service skips a VM/VMSS with any and counts it as
// savings-plan-covered.
//
// The RETURN carries both SKU sources: arm_sku_name (the VM-direct property) and sku_json
// (the top-level sku bag, populated for VMSS and for a disk's Premium_LRS/Premium_ZRS name); the
// DB pricing path ignores both and joins on meter_sub_category; the disk pricing path keys on
// disk_tier + the storage type parsed from sku_json. It also carries disk_tier (empty for
// VM/VMSS/DB). The service resolves the armSkuName per type — a VMSS with an empty sku.name
// resolves to "" and is a clean skip (no retail lookup).
const reservationEstimateCandidatesQuery = `
MATCH (v:AzureResource)
WHERE v.type IN ['microsoft.compute/virtualmachines', 'microsoft.compute/virtualmachinescalesets', 'microsoft.dbforpostgresql/flexibleservers', 'microsoft.compute/disks']
  AND coalesce(v.status,'live') = 'live'
CALL {
  WITH v
  OPTIONAL MATCH (v)-[:INCURS]->(oc:CostLine {billing_period: $bp, metric: 'actual'})
  WHERE oc.pricing_category = 'on-demand'
    AND (NOT v.type IN ['microsoft.dbforpostgresql/flexibleservers'] OR oc.category = 'compute')
  RETURN collect(oc.amount) AS amounts,
         [x IN collect(oc) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies,
         head(collect(coalesce(oc.meter_sub_category,''))) AS meter_sub_category
}
WITH v, amounts, currencies, meter_sub_category WHERE size(amounts) > 0
CALL {
  WITH v
  OPTIONAL MATCH (v)-[:INCURS]->(rc:CostLine {billing_period: $bp, metric: 'actual'})
  WHERE rc.pricing_category = 'reservation'
    AND (NOT v.type IN ['microsoft.dbforpostgresql/flexibleservers'] OR rc.category = 'compute')
  RETURN count(rc) AS reservation_lines
}
CALL {
  WITH v
  OPTIONAL MATCH (v)-[:IN_ISF_FAMILY]->(f:ISFFamily)
  RETURN head(collect(f.group)) AS isf_family_group
}
CALL {
  WITH v
  OPTIONAL MATCH (v)-[:INCURS]->(sc:CostLine {billing_period: $bp, metric: 'actual'})
  WHERE sc.pricing_category = 'savings-plan'
  RETURN count(sc) AS savings_plan_lines
}
RETURN v.resource_id AS resource_id,
       v.type AS type,
       coalesce(v.location,'') AS region,
       coalesce(v.arm_sku_name,'') AS arm_sku_name,
       coalesce(v.sku,'{}') AS sku_json,
       coalesce(v.disk_tier,'') AS disk_tier,
       coalesce(v.disk_size_gb,0) AS disk_size_gb,
       coalesce(isf_family_group,'') AS isf_family_group,
       amounts, currencies, meter_sub_category, reservation_lines, savings_plan_lines
`

// ReservationEstimateCandidates returns every live reservable resource (VM, VM Scale Set,
// PostgreSQL flexible server, or managed disk) with on-demand cost in the period, with its
// ARM type, region, the VM-direct arm_sku_name, the top-level sku bag JSON, disk_tier, its
// reservation and savings-plan line counts, and the raw per-line on-demand amount amounts the
// reservation-savings estimator needs. The service skips covered resources, sums the cost
// through model.Money and looks up the retail reservation rate.
//
// SKU source is type-specific and RESOLVED IN THE SERVICE (model.ReservableTypeFor): a VM
// carries the armSkuName (e.g. Standard_D4s_v5) on the dedicated arm_sku_name property
// (inventory sets it from ARG properties.hardwareProfile.vmSize); a VMSS carries it inside
// the top-level sku bag (sku.name). A VMSS whose sku.name is empty resolves to "" and is a
// clean skip in the service (no retail lookup is possible without a SKU). A managed disk
// carries its P-tier on disk_tier and its Premium SSD storage type inside the sku bag
// (sku.name = Premium_LRS/Premium_ZRS, parsed by the service); a non-reservable tier or ZRS
// is a clean skip (no retail lookup).
//
// For a PostgreSQL flexible server the candidate's CostAmounts is ALREADY compute-only
// (the query gates the on-demand subquery to category='compute' — the over-credit
// guard), and MeterSubCategory carries the compute line's sub-category, which is
// the retail reservation join key the service's DB pricing path uses (it ignores the SKU
// sources). VMs/VMSS carry an empty MeterSubCategory.
func (s *Store) ReservationEstimateCandidates(ctx context.Context, billingPeriod string) ([]model.ReservationEstimateCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "reservation estimate candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, reservationEstimateCandidatesQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.ReservationEstimateCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			out = append(out, model.ReservationEstimateCandidate{
				ResourceID:       asString(mustGet(rec, "resource_id")),
				Type:             asString(mustGet(rec, "type")),
				Region:           asString(mustGet(rec, "region")),
				ARMSKUName:       asString(mustGet(rec, "arm_sku_name")),
				SKUJSON:          asString(mustGet(rec, "sku_json")),
				DiskTier:         asString(mustGet(rec, "disk_tier")),
				SizeGiB:          asInt64(mustGet(rec, "disk_size_gb")),
				ISFFamilyGroup:   asString(mustGet(rec, "isf_family_group")),
				CostAmounts:      asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies:   asStringSlice(mustGet(rec, "currencies")),
				MeterSubCategory: asString(mustGet(rec, "meter_sub_category")),
				ReservationLines: int(asInt64(mustGet(rec, "reservation_lines"))),
				SavingsPlanLines: int(asInt64(mustGet(rec, "savings_plan_lines"))),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reservation estimate candidates: %w", err)
	}
	cands, _ := result.([]model.ReservationEstimateCandidate)
	return cands, nil
}
