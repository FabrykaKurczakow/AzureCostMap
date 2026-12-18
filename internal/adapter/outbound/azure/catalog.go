package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// catalogAPIVersion pins the Capacity catalogs list endpoint. It matches the
// reservationOrders version (both Microsoft.Capacity).
const catalogAPIVersion = "2022-11-01"

// catalog skuProperties names carrying the instance-size-flexibility data.
const (
	skuPropAutofitGroup = "ReservationsAutofitGroup"
	skuPropAutofitRatio = "ReservationsAutofitRatio"
)

// errIncompleteISFEntry marks a catalog item that declares an ISF group but whose
// ratio is missing, empty, unparseable, or non-positive — a half-populated entry
// that would corrupt normalization if emitted with a 0/None ratio, so it fails loud.
// A caller can match it with errors.Is.
var errIncompleteISFEntry = errors.New("incomplete isf catalog entry: group present but ratio missing or unparseable")

// catalogResponse is the Capacity catalogs list envelope.
type catalogResponse struct {
	Value    []catalogItem `json:"value"`
	NextLink string        `json:"nextLink"`
}

// catalogItem is one catalog element: an ARM SKU and its property bag. The ISF data
// lives in skuProperties entries named ReservationsAutofitGroup / -Ratio.
type catalogItem struct {
	ResourceType  string             `json:"resourceType"`
	Name          string             `json:"name"`
	SKUProperties []catalogSKUPropKV `json:"skuProperties"`
}

// catalogSKUPropKV is one {name, value} entry in an item's skuProperties array.
// value arrives as a string even for numeric properties (the ratio).
type catalogSKUPropKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// FetchReservationCatalog fetches the VM reservation catalog for one region under
// one subscription, following nextLink to completion, and returns the ISF-eligible
// SKUs as domain rows. The catalog is a region-keyed price/flexibility sheet (not
// per-subscription data), so the caller queries one subscription per region.
//
// Each catalog item's ReservationsAutofitGroup / ReservationsAutofitRatio are pulled
// out of its skuProperties array. An item with NO group is SKIPPED (not every
// catalog SKU is ISF-eligible). An item WITH a group but a missing/empty/unparseable
// or non-positive ratio is FATAL: the call returns no rows and an error wrapping
// errIncompleteISFEntry, naming the SKU — a half-populated ISF entry would silently
// under/over-count reservation coverage, so it fails loud rather than emit a 0
// ratio. Emitted rows carry the lowercased region and reservedResourceType.
func (c *ReservationClient) FetchReservationCatalog(ctx context.Context, subscriptionID, region, reservedResourceType string) ([]model.CatalogSKURow, error) {
	loweredRegion := strings.ToLower(region)
	loweredType := strings.ToLower(reservedResourceType)

	u := fmt.Sprintf(
		"%s/subscriptions/%s/providers/Microsoft.Capacity/catalogs?api-version=%s&reservedResourceType=%s&location=%s",
		c.baseURL, subscriptionID, catalogAPIVersion,
		url.QueryEscape(reservedResourceType), url.QueryEscape(region),
	)

	var out []model.CatalogSKURow
	page := 0
	for u != "" {
		page++
		raw, err := c.get(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("catalog %s/%s page %d: %w", region, reservedResourceType, page, err)
		}

		var resp catalogResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding catalog %s/%s page %d: %w", region, reservedResourceType, page, err)
		}

		for _, item := range resp.Value {
			row, ok, err := catalogRowFromItem(item, loweredRegion, loweredType)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue // no ISF group — not eligible.
			}
			out = append(out, row)
		}

		if u, err = checkNextLink(resp.NextLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("catalog %s/%s page %d: %w", region, reservedResourceType, page, err)
		}
	}
	return out, nil
}

// catalogRowFromItem extracts the ISF group/ratio from a catalog item's
// skuProperties. It returns ok=false (no error) when the item has no group, and a
// fatal error wrapping errIncompleteISFEntry when a group is present but the ratio
// is missing, empty, unparseable, or non-positive.
func catalogRowFromItem(item catalogItem, region, reservedResourceType string) (model.CatalogSKURow, bool, error) {
	var group, rawRatio string
	for _, p := range item.SKUProperties {
		switch p.Name {
		case skuPropAutofitGroup:
			group = strings.TrimSpace(p.Value)
		case skuPropAutofitRatio:
			rawRatio = strings.TrimSpace(p.Value)
		}
	}

	if group == "" {
		return model.CatalogSKURow{}, false, nil // not ISF-eligible.
	}

	// Group present ⇒ ratio MUST be present, parseable, and positive. A 0 ratio is
	// as nonsensical as a missing one (it implies a SKU covered by zero reservation
	// units), so it is treated as a half-populated entry and fails loud.
	ratio, err := strconv.ParseFloat(rawRatio, 64)
	if err != nil || ratio <= 0 {
		return model.CatalogSKURow{}, false, fmt.Errorf(
			"sku %q group %q ratio %q: %w", item.Name, group, rawRatio, errIncompleteISFEntry)
	}

	return model.CatalogSKURow{
		ArmSKUName:           item.Name,
		ReservedResourceType: reservedResourceType,
		Region:               region,
		Group:                group,
		Ratio:                ratio,
	}, true, nil
}
