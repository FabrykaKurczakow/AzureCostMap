package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"strings"
)

// FindingContext is what sync knows about one finding's target resource for the
// billing period, read from the resource's metric='actual' cost lines. Reservation-
// and savings-plan-covered usage bills zero on those lines, so the counts are how
// coverage shows up there.
type FindingContext struct {
	// Found is false when no :AzureResource has the id. Every producer of an enriched
	// kind reads its targets from :AzureResource in the same run, so EnrichFindings
	// treats a missing target as an error.
	Found bool
	// Bill is the sum of the resource's actual cost lines in the period, in their
	// currency; the neutral zero Money{} when it has none.
	Bill Money
	// ReservationLines counts the actual lines with pricing_category 'reservation'.
	ReservationLines int
	// ComputeReservationLines counts the reservation lines with category 'compute'. It
	// is the PostgreSQL coverage gate: a storage reservation does not cover vCore compute.
	ComputeReservationLines int
	// SavingsPlanLines counts the actual lines with pricing_category 'savings-plan'.
	SavingsPlanLines int
}

// ErrBillGuard is returned by CheckBillGuard when a finding saves more than its basis.
var ErrBillGuard = errors.New("saving above its basis")

// finite reports whether v is neither NaN nor ±Inf.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// enrichedKind reports whether a finding kind is per-resource and gets the bill and
// coverage facts.
func enrichedKind(kind string) bool {
	return kind == KindOrphan || kind == KindDiskRetier || kind == KindUnderReservedResource
}

// FindingContextIDs returns the distinct target resource ids of the findings
// EnrichFindings enriches, in first-seen order.
func FindingContextIDs(recs []Recommendation) []string {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	for _, r := range recs {
		if !enrichedKind(r.Kind) || seen[r.TargetResourceID] {
			continue
		}
		seen[r.TargetResourceID] = true
		ids = append(ids, r.TargetResourceID)
	}
	return ids
}

// PVC tag keys the AKS disk CSI driver writes on a disk it provisions (verified on
// the dev graph, 2026-12-17: exactly these lowercase keys on all 7 AKS orphan disks).
const (
	tagPVCNamespace = "kubernetes.io-created-for-pvc-namespace"
	tagPVCName      = "kubernetes.io-created-for-pvc-name"
)

// Kubernetes DNS-1123 grammar: a namespace is a label (at most 63 characters), a
// claim name a subdomain (at most 253, labels joined by "."). The PVC values end up
// in a copy-paste kubectl line, so anything else is dropped.
var (
	dns1123Label     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	dns1123Subdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
)

// FindingInventory is what the in-memory crawl knows about finding targets, for the
// enrichment pass. Build it with NewFindingInventory.
type FindingInventory struct {
	// Tags maps a lowercased resource id to the resource's tags.
	Tags map[string]map[string]any
	// AKSClusterByNodeRG maps a lowercased node resource group id to the name of the
	// AKS cluster that manages it (the MANAGES_RG edges).
	AKSClusterByNodeRG map[string]string
	// Kept holds the lowercased ids of the resources tagged azurecostmap=keep.
	Kept map[string]bool
	// SteeringWarnings lists each unknown azurecostmap flag once per resource, in crawl
	// order, for sync to log.
	SteeringWarnings []SteeringWarning
}

// NewFindingInventory indexes the crawl's tags by lowercased resource id, parses each
// resource's azurecostmap tag, and maps each MANAGES_RG target to its cluster's name.
func NewFindingInventory(resources []Resource, managesRG []RelationEdge) FindingInventory {
	inv := FindingInventory{
		Tags:               make(map[string]map[string]any),
		AKSClusterByNodeRG: make(map[string]string, len(managesRG)),
		Kept:               make(map[string]bool),
	}
	names := make(map[string]string, len(resources))
	for _, r := range resources {
		id := strings.ToLower(r.IDRaw)
		names[id] = r.Name
		if len(r.Tags) == 0 {
			continue
		}
		inv.Tags[id] = r.Tags
		keep, unknown := SteeringFlags(r.Tags)
		if keep {
			inv.Kept[id] = true
		}
		for _, flag := range unknown {
			inv.SteeringWarnings = append(inv.SteeringWarnings, SteeringWarning{ResourceID: r.IDRaw, Flag: flag})
		}
	}
	for _, e := range managesRG {
		name := names[e.SourceID]
		if name == "" {
			// Never leave an AKS-managed finding unflagged: fall back to the id's last segment.
			name = e.SourceID[strings.LastIndex(e.SourceID, "/")+1:]
		}
		inv.AKSClusterByNodeRG[e.TargetID] = name
	}
	return inv
}

// pvcFromTags returns the PVC namespace and name from a disk's tags when both are
// valid DNS-1123 names; otherwise ok is false and neither is used.
func pvcFromTags(tags map[string]any) (namespace, name string, ok bool) {
	namespace, _ = tagString(tags, tagPVCNamespace)
	name, _ = tagString(tags, tagPVCName)
	if len(namespace) > 63 || !dns1123Label.MatchString(namespace) ||
		len(name) > 253 || !dns1123Subdomain.MatchString(name) {
		return "", "", false
	}
	return namespace, name, true
}

// aksGuidance replaces an AKS-managed orphan's delete guidance: the resource belongs
// to a Kubernetes object and is removed through Kubernetes, not the portal.
func aksGuidance(cluster string, disk bool) string {
	if disk {
		return "advisory only: managed by AKS cluster " + cluster +
			"; check the PersistentVolumeClaim in Kubernetes and delete it there if unused, not in the portal"
	}
	return "advisory only: managed by AKS cluster " + cluster +
		"; check the Kubernetes object that owns it (e.g. a Service of type LoadBalancer) and remove it there if unused, not in the portal"
}

// orphanFacts sets r.AKSCluster when an AKS cluster manages the target's resource
// group, and returns the detail keys an AKS-managed orphan adds: the AKS guidance, and
// pvc_namespace and pvc_name for a disk with valid PVC tags. A finding that is not
// AKS-managed adds none.
func orphanFacts(r *Recommendation, inv FindingInventory) map[string]any {
	id := ParseARMID(r.TargetResourceID)
	r.AKSCluster = ""
	if id.SubscriptionID != "" && id.ResourceGroup != "" {
		r.AKSCluster = inv.AKSClusterByNodeRG[resourceGroupIDLower(id.SubscriptionID, id.ResourceGroup)]
	}
	facts := make(map[string]any)
	if r.AKSCluster == "" {
		return facts
	}
	disk := id.Type == armTypeManagedDisk
	if disk {
		if ns, name, ok := pvcFromTags(inv.Tags[strings.ToLower(r.TargetResourceID)]); ok {
			facts["pvc_namespace"], facts["pvc_name"] = ns, name
		}
	}
	facts["guidance"] = aksGuidance(r.AKSCluster, disk)
	return facts
}

// EnrichFindings writes bill_amount, reservation_lines and savings_plan_lines into the
// detail of every orphan, disk-retier and under-reserved-resource finding, from the
// context of its target resource. An orphan also gets AKSCluster when an AKS cluster
// manages its resource group (with Kubernetes guidance instead of delete guidance),
// and such a disk orphan gets pvc_namespace and pvc_name from valid PVC tags (both or
// neither), from inv. Every finding of any kind gets KeptByTag from its target's
// azurecostmap tag (false for a target that is not a crawled resource, e.g. a synthetic
// one). Other kinds otherwise pass through unchanged. It returns a new slice; the
// input is not mutated. A missing context for an enriched finding is an error: the
// reader returns an entry for every id it is asked about.
func EnrichFindings(recs []Recommendation, contexts map[string]FindingContext, inv FindingInventory) ([]Recommendation, error) {
	out := make([]Recommendation, len(recs))
	copy(out, recs)
	for i := range out {
		r := &out[i]
		r.KeptByTag = inv.Kept[strings.ToLower(r.TargetResourceID)]
		if !enrichedKind(r.Kind) {
			continue
		}
		fc, ok := contexts[r.TargetResourceID]
		if !ok {
			return nil, fmt.Errorf("no finding context for %s finding %s", r.Kind, r.TargetResourceID)
		}
		if !fc.Found {
			return nil, fmt.Errorf("finding target not in graph: %s", r.TargetResourceID)
		}
		// A generic merge: the detail structs of the different kinds live in different
		// packages, and only these three keys are added.
		detail := make(map[string]json.RawMessage)
		if r.DetailJSON != "" {
			if err := json.Unmarshal([]byte(r.DetailJSON), &detail); err != nil {
				return nil, fmt.Errorf("decoding detail of %s finding %s: %w", r.Kind, r.TargetResourceID, err)
			}
		}
		// A PostgreSQL server counts as reservation-covered only on compute lines (the
		// estimator's gate): a storage reservation does not cover vCore compute.
		reservationLines := fc.ReservationLines
		var typ string
		if raw, ok := detail["type"]; ok && json.Unmarshal(raw, &typ) == nil && typ == armTypeDBFlexiblePostgres {
			reservationLines = fc.ComputeReservationLines
		}
		if billCcy := fc.Bill.Currency(); billCcy != "" && string(billCcy) != r.Currency {
			return nil, fmt.Errorf("%s finding %s is in %q but its bill is in %s: %w",
				r.Kind, r.TargetResourceID, r.Currency, billCcy, ErrCurrencyMismatch)
		}
		facts := map[string]any{
			"bill_amount":        fc.Bill.Amount(),
			"reservation_lines":  reservationLines,
			"savings_plan_lines": fc.SavingsPlanLines,
		}
		if r.Kind == KindOrphan {
			maps.Copy(facts, orphanFacts(r, inv))
		}
		for k, v := range facts {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("encoding %s of %s finding %s: %w", k, r.Kind, r.TargetResourceID, err)
			}
			detail[k] = b
		}
		b, err := json.Marshal(detail)
		if err != nil {
			return nil, fmt.Errorf("encoding detail of %s finding %s: %w", r.Kind, r.TargetResourceID, err)
		}
		r.DetailJSON = string(b)
	}
	return out, nil
}

// CheckBillGuard fails when a finding saves more than its basis by over one minor unit
// of the finding's currency. Orphan and disk-retier savings are limited by bill_amount
// (written by EnrichFindings, which also requires the bill and the finding to share a
// currency); an under-reserved-resource saving by the on-demand amount it was computed
// from (compute_ondemand_amount for PostgreSQL, ondemand_cost_amount otherwise). The
// error names the key, kind, saving and limit. For orphans the saving is the bill, so
// the check holds by construction there; it is a tripwire for future detectors and
// negative lines.
func CheckBillGuard(recs []Recommendation) error {
	for _, r := range recs {
		if !enrichedKind(r.Kind) {
			continue
		}
		var d struct {
			Bill            *float64 `json:"bill_amount"`
			Type            string   `json:"type"`
			OndemandCost    *float64 `json:"ondemand_cost_amount"`
			ComputeOndemand *float64 `json:"compute_ondemand_amount"`
		}
		if err := json.Unmarshal([]byte(r.DetailJSON), &d); err != nil {
			return fmt.Errorf("bill guard: decoding detail of %s finding %s: %w", r.Kind, r.Key, err)
		}
		limitName, limit := "bill_amount", d.Bill
		if r.Kind == KindUnderReservedResource {
			limitName, limit = "ondemand_cost_amount", d.OndemandCost
			if d.Type == armTypeDBFlexiblePostgres {
				limitName, limit = "compute_ondemand_amount", d.ComputeOndemand
			}
		}
		if limit == nil {
			return fmt.Errorf("bill guard: %s finding %s has no %s", r.Kind, r.Key, limitName)
		}
		// NewMoney panics on NaN/Inf; a bad value must fail the sync, not crash it.
		if !finite(r.Savings) || !finite(*limit) {
			return fmt.Errorf("bill guard: %s finding %s has a non-finite saving %v or %s %v", r.Kind, r.Key, r.Savings, limitName, *limit)
		}
		ccy, err := ParseCurrency(r.Currency)
		if err != nil {
			return fmt.Errorf("bill guard: %s finding %s: %w", r.Kind, r.Key, err)
		}
		if NewMoney(r.Savings, ccy).Micros() > NewMoney(*limit+ccy.MinorUnit(), ccy).Micros() {
			return fmt.Errorf("%w: key %s kind %s saving %s limit %s (%s)", ErrBillGuard, r.Key, r.Kind,
				FormatMoney(r.Savings, ccy), FormatMoney(*limit, ccy), limitName)
		}
	}
	return nil
}
