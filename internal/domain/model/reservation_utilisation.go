package model

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ReservationUtilisation is one reservation order's purchase, use and waste for one
// complete billing month, persisted as :ReservationUtilisation. The amounts are in
// Currency and come from the per-order amortization split (OrderConservation), so
// Purchase is net of refunds and Used + Waste == Purchase. UtilPct is Used/Purchase·100.
// ProvisioningState and ExpiryDate are the order's lifecycle facts at sync time (not
// as of the month); both are empty when the order had no usage row. ExpiryDate is
// zero when unknown.
type ReservationUtilisation struct {
	Key               string
	OrderID           string
	BillingPeriod     string
	SKU               string
	Purchase          float64
	Used              float64
	Waste             float64
	UtilPct           float64
	Currency          string
	ExpiryDate        time.Time
	ProvisioningState string
}

// ReservationUtilisationKey is the :ReservationUtilisation identity:
// "<lowercased order id>|<billing period>".
func ReservationUtilisationKey(orderID, billingPeriod string) string {
	return strings.ToLower(orderID) + "|" + billingPeriod
}

// OrderUtilisation is one reservation order's utilisation across the months it has a
// :ReservationUtilisation row for. Months is ascending by billing period and holds
// only months the order was held; a month with no row is absent, never zero-filled.
// SKU and Currency are the newest month's values (both are stored per month).
type OrderUtilisation struct {
	OrderID  string
	ShortID  string
	SKU      string
	Currency string
	Months   []ReservationUtilisation
}

// GroupUtilisationByOrder groups per-month utilisation rows by order id. Orders are
// sorted by SKU then order id; each order's months ascend by billing period. ShortID
// is ShortOrderID of the order id. An empty input yields an empty, non-nil slice.
func GroupUtilisationByOrder(rows []ReservationUtilisation) []OrderUtilisation {
	byOrder := make(map[string][]ReservationUtilisation)
	for _, r := range rows {
		byOrder[r.OrderID] = append(byOrder[r.OrderID], r)
	}
	out := make([]OrderUtilisation, 0, len(byOrder))
	for id, months := range byOrder {
		sort.Slice(months, func(i, j int) bool { return months[i].BillingPeriod < months[j].BillingPeriod })
		newest := months[len(months)-1]
		out = append(out, OrderUtilisation{
			OrderID:  id,
			ShortID:  ShortOrderID(id),
			SKU:      newest.SKU,
			Currency: newest.Currency,
			Months:   months,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SKU != out[j].SKU {
			return out[i].SKU < out[j].SKU
		}
		return out[i].OrderID < out[j].OrderID
	})
	return out
}

// UtilisationSummary is every reservation order's utilisation for one billing month,
// totalled per currency (currencies are never summed together).
type UtilisationSummary struct {
	BillingPeriod string
	ByCurrency    []CurrencyUtilisation
}

// CurrencyUtilisation is one currency's reservation totals for a month: Orders is the
// number of orders with a row that month; UtilPct is ΣUsed/ΣPurchase·100 (the
// purchase-weighted utilisation, not the mean of the orders' percentages).
type CurrencyUtilisation struct {
	Currency string
	Orders   int
	Purchase float64
	Used     float64
	Waste    float64
	UtilPct  float64
}

// SummariseUtilisation totals billingPeriod's rows per currency, sorted by currency.
// Rows of other months are ignored; a row of the month with no valid currency fails
// (it cannot be labelled without guessing). It returns nil when billingPeriod has no
// rows.
func SummariseUtilisation(rows []ReservationUtilisation, billingPeriod string) (*UtilisationSummary, error) {
	byCurrency := make(map[string]*CurrencyUtilisation)
	for _, r := range rows {
		if r.BillingPeriod != billingPeriod {
			continue
		}
		if _, err := ParseCurrency(r.Currency); err != nil {
			return nil, fmt.Errorf("reservation utilisation %s: %w", r.Key, err)
		}
		c := byCurrency[r.Currency]
		if c == nil {
			c = &CurrencyUtilisation{Currency: r.Currency}
			byCurrency[r.Currency] = c
		}
		c.Orders++ // one row per order and month (ReservationUtilisationKey)
		c.Purchase += r.Purchase
		c.Used += r.Used
		c.Waste += r.Waste
	}
	if len(byCurrency) == 0 {
		return nil, nil
	}
	out := &UtilisationSummary{BillingPeriod: billingPeriod, ByCurrency: make([]CurrencyUtilisation, 0, len(byCurrency))}
	for _, c := range byCurrency {
		if c.Purchase > 0 { // stored rows have a positive purchase; the guard keeps NaN off the wire
			c.UtilPct = c.Used / c.Purchase * 100
		}
		out.ByCurrency = append(out.ByCurrency, *c)
	}
	sort.Slice(out.ByCurrency, func(i, j int) bool { return out.ByCurrency[i].Currency < out.ByCurrency[j].Currency })
	return out, nil
}

// BuildReservationUtilisation turns the per-order amortization summaries of one
// billing period into utilisation rows, joining each order's lifecycle facts from the
// fetched usages by order id. Orders without a positive purchase are skipped: they
// carry no money this month and their utilisation (used/purchase) is undefined; their
// lowercased ids are returned in skipped so the caller can log them. Rows are stamped
// ccy, the estate's billing currency. Rows and skipped are sorted by order id.
func BuildReservationUtilisation(billingPeriod string, perOrder []OrderConservation, usages []ReservationUsage, ccy Currency) (rows []ReservationUtilisation, skipped []string) {
	usageByOrder := make(map[string]ReservationUsage, len(usages))
	for _, u := range usages {
		usageByOrder[strings.ToLower(u.OrderID)] = u
	}

	rows = make([]ReservationUtilisation, 0, len(perOrder))
	for _, oc := range perOrder {
		id := strings.ToLower(oc.OrderID)
		if oc.Purchase <= 0 {
			skipped = append(skipped, id)
			continue
		}
		u := usageByOrder[id]
		rows = append(rows, ReservationUtilisation{
			Key:               ReservationUtilisationKey(id, billingPeriod),
			OrderID:           id,
			BillingPeriod:     billingPeriod,
			SKU:               oc.SKU,
			Purchase:          oc.Purchase,
			Used:              oc.Used,
			Waste:             oc.Waste,
			UtilPct:           oc.Used / oc.Purchase * 100,
			Currency:          string(ccy),
			ExpiryDate:        u.ExpiryDate,
			ProvisioningState: u.ProvisioningState,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].OrderID < rows[j].OrderID })
	sort.Strings(skipped)
	return rows, skipped
}
