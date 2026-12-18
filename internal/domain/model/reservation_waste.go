package model

import (
	"fmt"
	"strings"
)

// ReservationWasteTargetID builds the stable synthetic target_resource_id for a
// per-order reservation-waste finding: the order's home subscription plus the
// order id under the AzureCostMap.Derived/reservationWaste provider path, which keeps
// it disjoint from every raw API/order path and from the derived under-reserved
// family targets.
//
// The order id IS a GUID, which deliberately DEVIATES from the literal "GUID-free"
// convention the derived under-reserved family targets follow. That deviation is
// REQUIRED by cost conservation: the order id
// is the GUARANTEED-UNIQUE per-order discriminator, so N orders in one subscription
// MUST produce N DISTINCT targets. Dropping it would collapse N orders' waste amount
// last-write-wins on the sha1(kind|target) MERGE key. It therefore MUST be the
// trailing segment. Returns an error if orderID is empty rather than minting a
// colliding key.
func ReservationWasteTargetID(sub, orderID string) (string, error) {
	if orderID == "" {
		return "", fmt.Errorf("reservation-waste target: empty order id; refusing to mint a colliding key")
	}
	return "/subscriptions/" + sub + "/providers/AzureCostMap.Derived/reservationWaste/" + strings.ToLower(orderID), nil
}
