package model

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ErrCurrencyMismatch is returned when an arithmetic operation combines two
// Money values that carry different, non-empty currencies. The empty currency
// ("") is a neutral zero and never triggers this error (see Add).
var ErrCurrencyMismatch = errors.New("currency mismatch")

// ErrNoCurrency marks a currency that is missing or not a valid ISO 4217 code
// where one is required (a cost row, a recommendation, the estate currency).
// It never defaults to any currency.
var ErrNoCurrency = errors.New("no valid currency")

// Currency is an ISO 4217 currency code carried alongside a Money amount. The
// empty Currency ("") is a NEUTRAL ZERO: a Money with no currency adopts the
// currency of whatever non-empty operand it is combined with. This lets Sum
// start from a zero accumulator and lets a zero-valued Money{} participate in
// same-currency arithmetic. Two distinct non-empty currencies are incompatible
// and fail with ErrCurrencyMismatch; crossing them requires an explicit Convert.
type Currency string

// USD is the US dollar, the currency of the Azure retail price sheets the
// savings ratios are computed from. Billed amounts carry the estate's own
// currency, read from the cost data.
const USD Currency = "USD"

// ParseCurrency trims and upper-cases s and returns it as a Currency. It fails
// with ErrNoCurrency for a blank value, anything that is not three letters A-Z,
// and the ISO "no currency" code XXX.
func ParseCurrency(s string) (Currency, error) {
	code := strings.ToUpper(strings.TrimSpace(s))
	if code == "" {
		return "", fmt.Errorf("blank currency: %w", ErrNoCurrency)
	}
	if len(code) != 3 || code == "XXX" {
		return "", fmt.Errorf("currency %q is not an ISO 4217 code: %w", s, ErrNoCurrency)
	}
	for _, r := range code {
		if r < 'A' || r > 'Z' {
			return "", fmt.Errorf("currency %q is not an ISO 4217 code: %w", s, ErrNoCurrency)
		}
	}
	return Currency(code), nil
}

// minorUnitsByCode lists every ISO 4217 code whose minor unit is not 2 digits.
// It is a static table because ISO 4217 minor units change rarely; update it from
// the ISO list (SIX "List One") if a new code appears.
var minorUnitsByCode = map[Currency]int{
	"BIF": 0, "CLP": 0, "DJF": 0, "GNF": 0, "ISK": 0, "JPY": 0, "KMF": 0, "KRW": 0, "PYG": 0,
	"RWF": 0, "UGX": 0, "UYI": 0, "VND": 0, "VUV": 0, "XAF": 0, "XOF": 0, "XPF": 0,
	"BHD": 3, "IQD": 3, "JOD": 3, "KWD": 3, "LYD": 3, "OMR": 3, "TND": 3,
	"CLF": 4, "UYW": 4,
}

// MinorUnits returns the number of decimal digits of c's minor unit per ISO
// 4217; any code not in the exception table has 2.
func (c Currency) MinorUnits() int {
	if d, ok := minorUnitsByCode[c]; ok {
		return d
	}
	return 2
}

// MinorUnit returns the value of one minor unit of c (0.01 for a 2-digit
// currency, 1 for a 0-digit one).
func (c Currency) MinorUnit() float64 {
	return math.Pow10(-c.MinorUnits())
}

// RoundMinor rounds v half-away-from-zero to c's minor unit and normalises -0
// to 0.
func RoundMinor(v float64, c Currency) float64 {
	scale := math.Pow10(c.MinorUnits())
	r := math.Round(v*scale) / scale
	if r == 0 {
		return 0
	}
	return r
}

// FormatMoney renders v for text outside the browser (CLI, webhook, error
// messages): the amount with c's minor-unit decimals, a space and the code,
// e.g. "31.50 EUR" or "3150 JPY".
func FormatMoney(v float64, c Currency) string {
	return strconv.FormatFloat(RoundMinor(v, c), 'f', c.MinorUnits(), 64) + " " + string(c)
}

// microScale is the fixed-point scale for Money: amounts are stored as
// micro-units (1e-6 of a currency unit, i.e. 6 decimal places).
const microScale = 1e6

// Money is a currency-tagged monetary amount. The amount is stored as an int64
// count of MICRO-UNITS (scale 1e-6, six decimal places) rather than as a
// float64, because this is a FinOps tool and binary floating point cannot
// represent most decimal cash amounts exactly — repeated float addition drifts.
//
// Why micros and not cents: inputs arrive as decimals such as 1234.567 USD and
// 0.00013 USD/GiB (Azure benefitRecommendations and retail prices). A 2-decimal
// (cents) representation cannot round-trip 0.00013. Micro-units (6 decimals)
// round-trip both 1234.567000 and 0.000130 exactly. Six decimals is the
// precision contract: inputs are assumed to carry at most six significant
// decimal places, and anything finer is rounded half-away-from-zero at
// construction.
//
// Money is a small immutable value object. The fields are unexported (so the
// accessors Micros and Currency do not collide with field names) and every
// method has a VALUE receiver — Add, Sub, Convert, and Sum all return a new
// Money rather than mutating the receiver.
//
// The empty-currency Money (currency == "") is a neutral zero; see Currency and
// Add for how it combines with currency-bearing values.
//
// Arithmetic (Add/Sub/Sum) does NOT check int64 overflow. The representable
// ceiling is MaxInt64/1e6 ≈ 9.2e12 currency units — far past any realistic
// estate's monthly bill — but a caller summing a vastly larger corpus must account
// for the wrap. For persistence, write Micros() (exact int64),
// never Amount() (which reintroduces float64).
type Money struct {
	micros   int64
	currency Currency
}

// NewMoney builds a Money from a decimal amount and a currency, scaling the
// amount to micro-units. Rounding is half-away-from-zero: math.Round already
// rounds halves away from zero (math.Round(0.5) == 1, math.Round(-0.5) == -1),
// which is the conventional rounding for money.
//
// A non-representable amount PANICS rather than minting a poisoned Money — the
// exact silent corruption this tool exists to catch (int64(NaN) is 0, int64(+Inf)
// and any out-of-range finite value saturate to MaxInt64). Two cases panic:
//   - NaN/Inf: a bad FX feed or parse bug upstream (a JSON null decoded to NaN, or
//     0.0/0.0 in a rate).
//   - finite but |scaled| beyond the int64 micro-unit range (|value| > ~9.2e12
//     units): the int64 cast would saturate silently.
//
// Both mean a programmer/feed error, so they fail loud instead of corrupting a
// cost. Callers sourcing
// amounts / FX rates MUST validate them upstream.
func NewMoney(amount float64, ccy Currency) Money {
	if math.IsNaN(amount) || math.IsInf(amount, 0) {
		panic("model.NewMoney: non-finite amount (NaN or Inf) — bad FX rate or parse upstream")
	}
	scaled := math.Round(amount * microScale)
	// float64(math.MaxInt64) rounds up to 2^63 (one past the real max), so >= is the
	// correct upper bound; math.MinInt64 is representable exactly, so < is correct.
	if scaled >= float64(math.MaxInt64) || scaled < float64(math.MinInt64) {
		panic("model.NewMoney: amount out of representable range (|value| too large for int64 micros)")
	}
	return Money{
		micros:   int64(scaled),
		currency: ccy,
	}
}

// Amount returns the decimal value of the Money (micros / 1e6).
func (m Money) Amount() float64 {
	return float64(m.micros) / microScale
}

// Micros returns the raw micro-unit count backing the Money.
func (m Money) Micros() int64 {
	return m.micros
}

// Currency returns the currency tag of the Money. An empty Currency ("") marks
// a neutral zero (see the Currency and Money type docs).
func (m Money) Currency() Currency {
	return m.currency
}

// resolveCurrency returns the effective currency for combining a and b under
// the neutral-zero rule, or ErrCurrencyMismatch if both are non-empty and
// differ. An empty currency adopts the other operand's currency.
func resolveCurrency(a, b Currency) (Currency, error) {
	switch {
	case a == b:
		return a, nil
	case a == "":
		return b, nil
	case b == "":
		return a, nil
	default:
		return "", ErrCurrencyMismatch
	}
}

// Add returns the sum of m and other. The two values MUST share a currency, or
// one of them MUST be the neutral zero (empty currency): an empty-currency
// operand adopts the other's currency, and the result takes the non-empty
// currency. Adding two distinct non-empty currencies (e.g. EUR and USD) fails
// with ErrCurrencyMismatch — cross-currency arithmetic requires an explicit
// Convert. The error is the last return value.
func (m Money) Add(other Money) (Money, error) {
	ccy, err := resolveCurrency(m.currency, other.currency)
	if err != nil {
		return Money{}, err
	}
	return Money{micros: m.micros + other.micros, currency: ccy}, nil
}

// Sub returns m minus other under the same currency rule as Add: matching or
// neutral-zero currencies succeed and the result takes the non-empty currency;
// two distinct non-empty currencies fail with ErrCurrencyMismatch. The error is
// the last return value.
func (m Money) Sub(other Money) (Money, error) {
	ccy, err := resolveCurrency(m.currency, other.currency)
	if err != nil {
		return Money{}, err
	}
	return Money{micros: m.micros - other.micros, currency: ccy}, nil
}

// Sum adds a variadic list of Money values under the same currency rule as Add.
// It starts from a neutral-zero accumulator, so passing no values returns a
// well-defined zero Money (zero micros, empty currency) with a nil error.
// Mixing two distinct non-empty currencies fails with ErrCurrencyMismatch. The
// error is the last return value.
func Sum(values ...Money) (Money, error) {
	acc := Money{}
	for _, v := range values {
		next, err := acc.Add(v)
		if err != nil {
			return Money{}, err
		}
		acc = next
	}
	return acc, nil
}

// Convert returns a new Money holding m's amount multiplied by rate and stamped
// with target as its currency. This is the ONLY way to cross currencies; no
// other method coerces between currencies implicitly. It returns no error: a
// scalar multiply by an FX rate has no failure mode of its own, and validating
// the rate (zero, negative, stale) is the caller's concern — keeping Convert
// total preserves Money as a pure value object. The multiply is done on the
// decimal amount and re-scaled to micros via NewMoney so rounding stays
// consistent with construction (half-away-from-zero at six decimals).
func (m Money) Convert(rate float64, target Currency) Money {
	return NewMoney(m.Amount()*rate, target)
}
