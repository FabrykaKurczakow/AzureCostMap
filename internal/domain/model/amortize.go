package model

import (
	"sort"
	"strings"
	"time"
)

// ReservationUsage is one reservation order's utilization and consumer weights for
// a billing period, as fetched from the Azure consumption APIs for the amortization
// pass. It
// carries NO purchase amount — that is joined in from the cost-ingest Purchase rows
// (P_order) to form a ReservationOrder. AvgUtilizationPercentage is Azure's
// server-computed average utilization (avgUtilizationPercentage) for the order over
// the period on a 0..100 scale — the authoritative utilization source, NOT the
// summed-hours ratio. Weights maps a lowercased consumer instanceId to its share of
// usedHours, accumulated from reservationDetails (NEVER from the reservation's hour
// totals). ProvisioningState and ExpiryDate are the order's current lifecycle facts
// from the reservationOrders list; ExpiryDate is zero when absent or unparseable.
type ReservationUsage struct {
	OrderID                  string
	SubscriptionID           string
	SKU                      string
	AvgUtilizationPercentage float64
	Weights                  map[string]float64
	ProvisioningState        string
	ExpiryDate               time.Time
}

// ReservationOrder is a ReservationUsage joined with its purchase amount for the
// period. It is the unit of amortization: each order's OWN utilization is applied
// to its OWN purchase price (per-order amortization, never a tenant blend).
// AvgUtilizationPercentage is Azure's server-computed average utilization on a
// 0..100 scale (see Utilization), the authoritative used fraction — never a
// summed-hours ratio.
type ReservationOrder struct {
	OrderID                  string
	SubscriptionID           string
	SKU                      string
	Purchase                 float64
	AvgUtilizationPercentage float64
	Weights                  map[string]float64
}

// Utilization is the order's used fraction, taken from Azure's server-computed
// average utilization (avgUtilizationPercentage), never the naive summed-hours
// ratio. Azure reports it on a 0..100 scale, so divide by 100. The result is
// CLAMPED to [0,1]: a percentage < 0 yields 0 and > 100 yields 1. This keeps the
// money split sane regardless of input — without the clamp an avgUtilizationPercentage
// above 100 would make waste = P×(1−util) negative, which the waste producer's
// `> 0` gate drops while the per-order conservation sum (used+waste) still equals
// P, silently over-attributing more than P to consumers. We do NOT rely on an
// unverified assumption that Azure always reports within 0..100.
func (o ReservationOrder) Utilization() float64 {
	pct := o.AvgUtilizationPercentage
	switch {
	case pct < 0:
		return 0
	case pct > 100:
		return 1
	default:
		return pct / 100
	}
}

// OrderConservation is the per-order amortization summary: how an order's purchase
// amount split into used (amortized to consumers) and wasted, used by the service to
// log and to assert Used + Waste == Purchase per order. ConsumerCount is
// the number of distinct matched (in-inventory) consumers; Unmatched is set when
// any of the order's amortized amounts routed to the unmatched bucket.
type OrderConservation struct {
	OrderID string
	// SubscriptionID is the order's home subscription (its Purchase-row sub), used
	// to file the per-order reservation-waste finding under the right subscription.
	SubscriptionID string
	SKU            string
	Purchase       float64
	Used           float64
	Waste          float64
	Util           float64
	ConsumerCount  int
	Unmatched      bool
}

// AmortizationResult is the full output of Amortize: the amortized consumer lines
// on real resource ids, the per-order waste and unmatched synthetic owners and
// their lines, and the per-order conservation summaries. All slices are sorted
// deterministically (by order id, then resource id) so output is stable for tests.
type AmortizationResult struct {
	Lines           []CostLineNode // per-consumer amortized lines on real resource_ids
	WasteOwners     []ResourceNode
	WasteLines      []CostLineNode
	UnmatchedOwners []ResourceNode
	UnmatchedLines  []CostLineNode
	PerOrder        []OrderConservation
}

// reservationChargeTypeUsed is the charge type on an amortized consumer (or
// unmatched) line — the reservation's used capacity spread onto its consumers.
const reservationChargeTypeUsed = "Reservation"

// reservationChargeTypeWaste is the charge type on a waste line — the reservation's
// unused capacity.
const reservationChargeTypeWaste = "UnusedReservation"

// Amortize spreads each reservation order's purchase amount across the billing
// period per the LOCKED per-order model: used = P×util on the order's own
// utilization; waste = P×(1−util). used is distributed across the order's
// consumers proportional to their reservationDetails usedHours weight. By
// construction, for every order used + waste == P.
//
// Routing of each order's used:
//   - A consumer instanceId present in inventory accumulates into a GLOBAL
//     cross-order map keyed by real resource_id (see the key-collision note below).
//   - A consumer absent from inventory routes to ONE aggregated line on a per-order
//     unmatched synthetic, so the amount is never dropped and conservation holds.
//   - If util > 0 but the order has zero total weight (defensive; should not
//     happen), the whole used routes to the order's unmatched bucket.
//
// Each order's POSITIVE waste lands on its OWN per-order waste synthetic. A
// perfectly 100%-utilized order has waste == 0 exactly (P×(1−1.0)), so the
// `> 0` gate naturally suppresses only true-zero waste — no node spam — while
// still persisting genuine sub-cent waste so the conservation invariants that
// read the persisted waste lines stay consistent with oc.Waste.
//
// KEY-COLLISION HANDLING. The :CostLine key
// does NOT include reservation_id. The SAME consumer resource can receive amortized
// amounts from MULTIPLE orders; emitting one line per (order, consumer) would make
// them share the key resource_id|period|"Reservation"|"reservation"|"amortized"|
// "reservation" and MERGE would keep only the last, silently dropping the rest. We
// therefore AGGREGATE: one amortized line per consumer resource_id summing all
// orders' contributions. ReservationID/SKU are carried only when exactly one order
// fed the consumer (else blank, since the line is a blend). Waste and unmatched
// lines avoid the collision differently — by keying their synthetic owner on the
// order id, so each order's single waste/unmatched line already has a unique owner
// and key.
//
// pricing_category is now part of the :CostLine key. Every amortized line
// carries PricingReservation, so it is a constant within this partition and does
// not change which amortized lines collide — the aggregation above is unaffected.
// The FOCUS CommitmentDiscount fields are set per line kind: consumer and
// unmatched lines are CommitmentStatusUsed (consumed capacity; an unmatched
// consumer is merely absent from inventory, not idle); waste lines are
// CommitmentStatusUnused. CommitmentType is always
// CommitmentTypeReservation. CommitmentID is the order id for waste/unmatched lines
// (each is per-order) and for a consumer line fed by exactly one order; it is blank
// on a consumer line blended from more than one order.
//
// Every line is stamped ccy, the estate's billing currency (the purchase rows'
// currency). depth is the number of configured hierarchy levels; it sizes the waste and
// unmatched owners' SyntheticHierarchy.
func Amortize(orders []ReservationOrder, billingPeriod string, inventory map[string]struct{}, ccy Currency, depth int) AmortizationResult {
	// Sort orders so every output slice is built in a deterministic order.
	sorted := make([]ReservationOrder, len(orders))
	copy(sorted, orders)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].OrderID < sorted[j].OrderID })

	// Global cross-order accumulator for matched consumers: resource_id → amounts,
	// plus the single contributing order's id/sku tracked only while exactly one
	// order has fed that consumer.
	type consumerAcc struct {
		amount    float64
		sources   int
		onlyOrder string
		onlySKU   string
	}
	consumers := make(map[string]*consumerAcc)
	consumerOrder := make([]string, 0) // first-seen order of resource ids, for stable output

	var (
		wasteOwners     []ResourceNode
		wasteLines      []CostLineNode
		unmatchedOwners []ResourceNode
		unmatchedLines  []CostLineNode
		perOrder        []OrderConservation
	)

	for _, o := range sorted {
		oc := OrderConservation{OrderID: o.OrderID, SubscriptionID: o.SubscriptionID, SKU: o.SKU, Purchase: o.Purchase, Util: o.Utilization()}

		// An order with no purchase amount carries no amortizable cost; record it so
		// the service can log it as a data gap, and skip line emission.
		if o.Purchase == 0 {
			perOrder = append(perOrder, oc)
			continue
		}

		util := o.Utilization()
		used := o.Purchase * util
		waste := o.Purchase * (1 - util)
		oc.Used = used
		oc.Waste = waste

		// Distribute used across this order's consumers by usedHours weight.
		var sumWeights float64
		for _, w := range o.Weights {
			sumWeights += w
		}

		matched := make(map[string]struct{})
		var orderUnmatched float64

		if used > 0 {
			if sumWeights == 0 {
				// Defensive: utilized amounts but no consumer weights → route the whole
				// used to the order's unmatched bucket rather than lose it.
				orderUnmatched = used
			} else {
				// Iterate weights deterministically.
				insts := make([]string, 0, len(o.Weights))
				for inst := range o.Weights {
					insts = append(insts, inst)
				}
				sort.Strings(insts)

				for _, inst := range insts {
					share := used * o.Weights[inst] / sumWeights
					if _, live := inventory[inst]; live {
						acc, ok := consumers[inst]
						if !ok {
							acc = &consumerAcc{}
							consumers[inst] = acc
							consumerOrder = append(consumerOrder, inst)
						}
						acc.amount += share
						if _, counted := matched[inst]; !counted {
							acc.sources++
							matched[inst] = struct{}{}
						}
						if acc.sources == 1 {
							acc.onlyOrder = o.OrderID
							acc.onlySKU = o.SKU
						} else {
							acc.onlyOrder = ""
							acc.onlySKU = ""
						}
					} else {
						orderUnmatched += share
					}
				}
			}
		}

		oc.ConsumerCount = len(matched)

		// One aggregated unmatched line per order (unique synthetic ⇒ unique key).
		if orderUnmatched > 0 {
			oc.Unmatched = true
			ownerID := SyntheticReservationUnmatchedID(o.OrderID)
			unmatchedOwners = append(unmatchedOwners, ResourceNode{
				ResourceID:     ownerID,
				IDRaw:          ownerID,
				Name:           "reservation-unmatched (" + ShortOrderID(o.OrderID) + ")",
				Type:           "synthetic",
				SubscriptionID: o.SubscriptionID,
				Environment:    EnvironmentUnknown,
				Hierarchy:      SyntheticHierarchy(depth, BucketReservationUnmatched),
			})
			unmatchedLines = append(unmatchedLines, CostLineNode{
				Key:              CostLineKey(ownerID, billingPeriod, reservationChargeTypeUsed, CategoryReservation, MetricAmortized, PricingReservation),
				ResourceID:       ownerID,
				BillingPeriod:    billingPeriod,
				ChargeType:       reservationChargeTypeUsed,
				Metric:           MetricAmortized,
				Category:         CategoryReservation,
				PricingCategory:  PricingReservation,
				CommitmentID:     o.OrderID,
				CommitmentType:   CommitmentTypeReservation,
				CommitmentStatus: CommitmentStatusUsed,
				ReservationID:    o.OrderID,
				SKU:              o.SKU,
				Amount:           orderUnmatched,
				Currency:         string(ccy),
			})
		}

		// One waste line per order on its own per-order waste synthetic.
		if waste > 0 {
			ownerID := SyntheticReservationWasteID(o.OrderID)
			wasteOwners = append(wasteOwners, ResourceNode{
				ResourceID:     ownerID,
				IDRaw:          ownerID,
				Name:           "reservation-waste " + o.SKU + " (" + ShortOrderID(o.OrderID) + ")",
				Type:           "synthetic",
				SubscriptionID: o.SubscriptionID,
				Environment:    EnvironmentUnknown,
				Hierarchy:      SyntheticHierarchy(depth, BucketReservationWaste),
			})
			wasteLines = append(wasteLines, CostLineNode{
				Key:              CostLineKey(ownerID, billingPeriod, reservationChargeTypeWaste, CategoryReservation, MetricAmortized, PricingReservation),
				ResourceID:       ownerID,
				BillingPeriod:    billingPeriod,
				ChargeType:       reservationChargeTypeWaste,
				Metric:           MetricAmortized,
				Category:         CategoryReservation,
				PricingCategory:  PricingReservation,
				CommitmentID:     o.OrderID,
				CommitmentType:   CommitmentTypeReservation,
				CommitmentStatus: CommitmentStatusUnused,
				ReservationID:    o.OrderID,
				SKU:              o.SKU,
				Amount:           waste,
				Currency:         string(ccy),
			})
		}

		perOrder = append(perOrder, oc)
	}

	// Emit ONE aggregated amortized line per matched consumer resource_id.
	lines := make([]CostLineNode, 0, len(consumerOrder))
	for _, inst := range consumerOrder {
		acc := consumers[inst]
		resID := strings.ToLower(inst)
		reservationID, sku := "", ""
		if acc.sources == 1 {
			reservationID, sku = acc.onlyOrder, acc.onlySKU
		}
		lines = append(lines, CostLineNode{
			Key:              CostLineKey(resID, billingPeriod, reservationChargeTypeUsed, CategoryReservation, MetricAmortized, PricingReservation),
			ResourceID:       resID,
			BillingPeriod:    billingPeriod,
			ChargeType:       reservationChargeTypeUsed,
			Metric:           MetricAmortized,
			Category:         CategoryReservation,
			PricingCategory:  PricingReservation,
			CommitmentID:     reservationID,
			CommitmentType:   CommitmentTypeReservation,
			CommitmentStatus: CommitmentStatusUsed,
			ReservationID:    reservationID,
			SKU:              sku,
			Amount:           acc.amount,
			Currency:         string(ccy),
		})
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].ResourceID < lines[j].ResourceID })

	sort.Slice(perOrder, func(i, j int) bool { return perOrder[i].OrderID < perOrder[j].OrderID })

	return AmortizationResult{
		Lines:           lines,
		WasteOwners:     wasteOwners,
		WasteLines:      wasteLines,
		UnmatchedOwners: unmatchedOwners,
		UnmatchedLines:  unmatchedLines,
		PerOrder:        perOrder,
	}
}

// ShortOrderID returns the first 8 characters of an order id (the whole id when
// shorter), used in synthetic node display names and per-order log lines.
func ShortOrderID(orderID string) string {
	if len(orderID) < 8 {
		return orderID
	}
	return orderID[:8]
}
