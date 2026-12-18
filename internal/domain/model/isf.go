package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrISFRatioConflict is returned when two catalog rows place the same SKU in the
// same group with divergent ratios — the same SKU cannot have two coverage weights.
var ErrISFRatioConflict = errors.New("isf ratio conflict")

// CatalogSKURow is one ISF-eligible SKU as pulled from the Capacity Catalogs API:
// an ARM SKU name, the reserved-resource type and region it was queried under, and
// the SKU's instance-size-flexibility group plus its ratio within that group. The
// adapter emits these; DeriveISFFamilies folds them into :ISFFamily nodes. A row
// with a non-empty Group MUST carry a positive Ratio — the adapter fails loud
// rather than emit a half-populated (group-but-no-ratio) row: a 0/None ratio would
// silently under/over-count reservation coverage.
type CatalogSKURow struct {
	ArmSKUName           string
	ReservedResourceType string
	Region               string
	Group                string
	Ratio                float64
}

// ISFFamily is one instance-size-flexibility group: the SKUs that share a single
// reservation's coverage, keyed by Group. RatiosJSON is a JSON object
// {ArmSkuName: ratio} for every SKU in the group; it is the persisted ratios_json
// node property and the lookup table used to normalize reservation coverage.
// NormalizedUnit is the group's base unit — the SKU whose ratio is 1.
type ISFFamily struct {
	Group string // node prop: group
	// RatiosJSON is the marshaled {ArmSkuName: ratio} map. It is deterministic:
	// encoding/json sorts string map keys alphabetically, so the same input rows
	// always produce byte-identical JSON (a stable node property, no spurious
	// updated_at churn).
	RatiosJSON string // node prop: ratios_json
	// NormalizedUnit is the ArmSkuName whose ratio == 1. FALLBACK: if no SKU in the
	// group has ratio exactly 1 (a malformed or partial catalog group), it is the
	// minimum-ratio SKU — the smallest unit available is the most defensible base.
	NormalizedUnit string // node prop: normalized_unit
}

// Contains reports whether skuName is one of the SKUs in this family. The match is
// exact (case-sensitive): both the catalog ARM SKU names and the VM sku.name values
// arrive from Azure in the same canonical casing (e.g. Standard_DS1_v2), so no
// case-folding is applied — folding would risk merging two distinct SKUs that
// differ only in case.
func (f ISFFamily) Contains(skuName string) bool {
	ratios, err := f.ratios()
	if err != nil {
		return false
	}
	_, ok := ratios[skuName]
	return ok
}

// ratios decodes RatiosJSON back into a map. It is a helper for Contains and tests.
func (f ISFFamily) ratios() (map[string]float64, error) {
	out := map[string]float64{}
	if f.RatiosJSON == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(f.RatiosJSON), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// VMSKURef is a virtual machine's resource id paired with its ARM sku name (pulled
// from the resource's sku JSON property, field name). The ISF link pass matches the
// sku name against the derived families to attach IN_ISF_FAMILY edges.
type VMSKURef struct {
	ResourceID string
	SKUName    string
}

// ISFLink is one VM's AUTHORITATIVE ISF membership for this sync. A non-empty Group
// sets membership to exactly that one family (the store attaches that single edge and
// removes any other IN_ISF_FAMILY edge from the VM). An empty Group means authoritative
// no-membership: the VM's sku resolved to no family this run, so the store deletes ALL
// of that VM's IN_ISF_FAMILY edges. Every VM read this run carries one ISFLink — the
// store reconciles per VM, it does not merely add: a pass that adds but does not
// reconcile leaves stale state — a VM resized to another family or out of ISF would
// otherwise keep a stale edge and double-count reservation coverage.
type ISFLink struct {
	ResourceID string
	Group      string
}

// DeriveISFFamilies folds catalog rows into :ISFFamily values: rows are grouped by
// Group, each group's {ArmSkuName: ratio} map is built and marshaled into a
// deterministic RatiosJSON, and NormalizedUnit is set to the ratio-1 SKU (or, as a
// documented fallback, the minimum-ratio SKU when none is exactly 1). Output is
// sorted by group so the persisted set is stable across runs.
//
// Rows with an empty Group are skipped — they are simply not ISF-eligible (the
// adapter never emits a group-without-ratio row; it fails loud instead). Within a
// group, distinct ArmSkuNames are preserved as distinct map keys, so no SKU is
// dropped when many rows fold into one family.
//
// CONFLICT GUARD: if two rows place the same SKU in the same group with divergent
// ratios it returns ErrISFRatioConflict; an idempotent duplicate (same SKU, same
// group, same ratio — e.g. the SKU appearing across regions) is tolerated.
func DeriveISFFamilies(rows []CatalogSKURow) ([]ISFFamily, error) {
	byGroup := make(map[string]map[string]float64)
	for _, row := range rows {
		if row.Group == "" {
			continue // not ISF-eligible.
		}
		ratios, ok := byGroup[row.Group]
		if !ok {
			ratios = make(map[string]float64)
			byGroup[row.Group] = ratios
		}
		existing, seen := ratios[row.ArmSKUName]
		if seen {
			if existing != row.Ratio {
				return nil, fmt.Errorf("group %q sku %q has divergent ratios %v and %v: %w", row.Group, row.ArmSKUName, existing, row.Ratio, ErrISFRatioConflict)
			}
			continue // idempotent duplicate across regions: tolerate, no overwrite.
		}
		ratios[row.ArmSKUName] = row.Ratio
	}

	groups := make([]string, 0, len(byGroup))
	for g := range byGroup {
		groups = append(groups, g)
	}
	sort.Strings(groups)

	families := make([]ISFFamily, 0, len(groups))
	for _, g := range groups {
		ratios := byGroup[g]
		raw, err := json.Marshal(ratios)
		if err != nil {
			return nil, err
		}
		families = append(families, ISFFamily{
			Group:          g,
			RatiosJSON:     string(raw),
			NormalizedUnit: normalizedUnit(ratios),
		})
	}
	return families, nil
}

// normalizedUnit picks the group's base SKU: the SKU whose ratio is exactly 1. If
// none is, it falls back to the minimum-ratio SKU (the smallest available unit).
// Ties (multiple ratio-1 SKUs in a malformed group, or equal minimum ratios) are
// broken by the lexicographically-first SKU name so the result is deterministic.
func normalizedUnit(ratios map[string]float64) string {
	var base string
	var minRatio float64
	haveOne := false
	for sku, ratio := range ratios {
		if ratio == 1 {
			if !haveOne || sku < base {
				base, haveOne = sku, true
			}
			continue
		}
		if haveOne {
			continue // a ratio-1 base already wins over any non-1 SKU.
		}
		if base == "" || ratio < minRatio || (ratio == minRatio && sku < base) {
			base, minRatio = sku, ratio
		}
	}
	return base
}

// MatchSKUToFamily returns the group of the family whose ratios_json contains
// skuName as a key, and ok=true. If no family contains the SKU it returns
// ("", false) — NOT an error: a VM whose SKU is in no family is simply not
// ISF-eligible and gets no edge. The match is exact (case-sensitive); see
// ISFFamily.Contains for the casing rationale.
func MatchSKUToFamily(skuName string, families []ISFFamily) (group string, ok bool) {
	if strings.TrimSpace(skuName) == "" {
		return "", false
	}
	for _, f := range families {
		if f.Contains(skuName) {
			return f.Group, true
		}
	}
	return "", false
}
