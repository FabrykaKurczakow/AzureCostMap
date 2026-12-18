package model

import (
	"errors"
	"math"
	"testing"
)

// test is the currency of the package's synthetic money fixtures.
const testEUR Currency = "EUR"

func TestParseCurrency(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    Currency
		wantErr bool
	}{
		{" eur ", "EUR", false},
		{"PLN", "PLN", false},
		{"", "", true},
		{"EU", "", true},
		{"EURO", "", true},
		{"E1R", "", true},
		{"XXX", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := ParseCurrency(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseCurrency(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrNoCurrency) {
				t.Errorf("ParseCurrency(%q) error = %v, want ErrNoCurrency", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseCurrency(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestMinorUnits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		c    Currency
		want int
	}{
		{"EUR", 2}, {"USD", 2}, {"PLN", 2}, {"JPY", 0}, {"KWD", 3}, {"CLF", 4}, {"ZZZ", 2},
	}
	for _, tt := range tests {
		if got := tt.c.MinorUnits(); got != tt.want {
			t.Errorf("%s.MinorUnits() = %d, want %d", tt.c, got, tt.want)
		}
	}
}

func TestRoundMinor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		v    float64
		c    Currency
		want float64
	}{
		{"EUR down", 1.234, "EUR", 1.23},
		{"KWD up", 1.2346, "KWD", 1.235},
		{"JPY up", 1234.6, "JPY", 1235},
		{"negative zero normalised", -0.001, "EUR", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := RoundMinor(tt.v, tt.c)
			if got != tt.want || math.Signbit(got) {
				t.Errorf("RoundMinor(%v, %s) = %v, want %v", tt.v, tt.c, got, tt.want)
			}
		})
	}
}

func TestFormatMoney(t *testing.T) {
	t.Parallel()
	tests := []struct {
		v    float64
		c    Currency
		want string
	}{
		{31.5, "EUR", "31.50 EUR"},
		{-1.2, "PLN", "-1.20 PLN"},
		{3150, "JPY", "3150 JPY"},
		{1.2346, "KWD", "1.235 KWD"},
		{-0.001, "EUR", "0.00 EUR"},
	}
	for _, tt := range tests {
		if got := FormatMoney(tt.v, tt.c); got != tt.want {
			t.Errorf("FormatMoney(%v, %s) = %q, want %q", tt.v, tt.c, got, tt.want)
		}
	}
}

func TestMoneyAdd_SameCurrency(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a    Money
		b    Money
		want int64
	}{
		{"two eur", NewMoney(10.50, testEUR), NewMoney(2.25, testEUR), 12_750_000},
		{"micro precision", NewMoney(0.00013, testEUR), NewMoney(0.00013, testEUR), 260},
		{"with zero value", Money{}, NewMoney(5.00, testEUR), 5_000_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tt.a.Add(tt.b)
			if err != nil {
				t.Fatalf("Add() unexpected error: %v", err)
			}
			if got.Micros() != tt.want {
				t.Errorf("Add() micros = %d, want %d", got.Micros(), tt.want)
			}
			if got.Currency() != testEUR {
				t.Errorf("Add() currency = %q, want %q", got.Currency(), testEUR)
			}
		})
	}
}

func TestMoneySub_SameCurrency(t *testing.T) {
	t.Parallel()

	a := NewMoney(10.50, testEUR)
	b := NewMoney(2.25, testEUR)
	got, err := a.Sub(b)
	if err != nil {
		t.Fatalf("Sub() unexpected error: %v", err)
	}
	if got.Micros() != 8_250_000 {
		t.Errorf("Sub() micros = %d, want 8250000", got.Micros())
	}
	if got.Currency() != testEUR {
		t.Errorf("Sub() currency = %q, want %q", got.Currency(), testEUR)
	}
}

func TestMoneyAdd_CurrencyMismatch(t *testing.T) {
	t.Parallel()

	_, err := NewMoney(1.00, testEUR).Add(NewMoney(1.00, USD))
	if !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("Add(EUR, USD) error = %v, want ErrCurrencyMismatch", err)
	}
}

func TestMoneySub_CurrencyMismatch(t *testing.T) {
	t.Parallel()

	_, err := NewMoney(1.00, testEUR).Sub(NewMoney(1.00, USD))
	if !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("Sub(EUR, USD) error = %v, want ErrCurrencyMismatch", err)
	}
}

func TestMoneyConvert(t *testing.T) {
	t.Parallel()

	got := NewMoney(100.00, testEUR).Convert(1.08, USD)
	if got.Micros() != 108_000_000 {
		t.Errorf("Convert() micros = %d, want 108000000", got.Micros())
	}
	if got.Currency() != USD {
		t.Errorf("Convert() currency = %q, want %q", got.Currency(), USD)
	}
}

func TestMoneyNeutralZero(t *testing.T) {
	t.Parallel()

	// Empty (neutral-zero) Money adopts the other operand's currency.
	got, err := Money{}.Add(NewMoney(42.00, testEUR))
	if err != nil {
		t.Fatalf("neutral-zero Add() unexpected error: %v", err)
	}
	if got.Currency() != testEUR {
		t.Errorf("neutral-zero Add() currency = %q, want %q", got.Currency(), testEUR)
	}
	if got.Micros() != 42_000_000 {
		t.Errorf("neutral-zero Add() micros = %d, want 42000000", got.Micros())
	}

	// Two distinct non-empty currencies still fail.
	if _, err := NewMoney(1.00, testEUR).Add(NewMoney(1.00, USD)); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("EUR + USD error = %v, want ErrCurrencyMismatch", err)
	}
}

func TestSum(t *testing.T) {
	t.Parallel()

	t.Run("happy path", func(t *testing.T) {
		t.Parallel()

		got, err := Sum(
			NewMoney(10.00, testEUR),
			NewMoney(2.50, testEUR),
			NewMoney(0.25, testEUR),
		)
		if err != nil {
			t.Fatalf("Sum() unexpected error: %v", err)
		}
		if got.Micros() != 12_750_000 {
			t.Errorf("Sum() micros = %d, want 12750000", got.Micros())
		}
		if got.Currency() != testEUR {
			t.Errorf("Sum() currency = %q, want %q", got.Currency(), testEUR)
		}
	})

	t.Run("mismatch", func(t *testing.T) {
		t.Parallel()

		_, err := Sum(
			NewMoney(10.00, testEUR),
			NewMoney(1.00, USD),
			NewMoney(2.00, testEUR),
		)
		if !errors.Is(err, ErrCurrencyMismatch) {
			t.Fatalf("Sum() error = %v, want ErrCurrencyMismatch", err)
		}
	})

	t.Run("empty input", func(t *testing.T) {
		t.Parallel()

		got, err := Sum()
		if err != nil {
			t.Fatalf("Sum() unexpected error: %v", err)
		}
		if got.Micros() != 0 {
			t.Errorf("Sum() micros = %d, want 0", got.Micros())
		}
		if got.Currency() != "" {
			t.Errorf("Sum() currency = %q, want empty", got.Currency())
		}
	})
}

func TestMoneyRoundTripPrecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		amount     float64
		wantMicros int64
	}{
		{"retail price", 1234.567, 1_234_567_000},
		{"per-gib fraction", 0.00013, 130},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m := NewMoney(tt.amount, USD)
			if m.Micros() != tt.wantMicros {
				t.Errorf("NewMoney(%v) micros = %d, want %d", tt.amount, m.Micros(), tt.wantMicros)
			}
			if m.Amount() != tt.amount {
				t.Errorf("Amount() = %v, want %v (must round-trip)", m.Amount(), tt.amount)
			}
		})
	}
}

func TestMoneyRoundHalfAwayFromZero(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		amount     float64
		wantMicros int64
	}{
		{"positive half", 0.0000005, 1},
		{"negative half", -0.0000005, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := NewMoney(tt.amount, USD).Micros(); got != tt.wantMicros {
				t.Errorf("NewMoney(%v) micros = %d, want %d", tt.amount, got, tt.wantMicros)
			}
		})
	}
}

// TestNewMoney_NonFinitePanics proves a non-finite amount fails loud rather than
// silently minting a poisoned Money (int64(NaN)=0, int64(+Inf)=MaxInt64).
func TestNewMoney_NonFinitePanics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		amount float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Errorf("NewMoney(%s) did not panic; a non-finite amount must fail loud", tt.name)
				}
			}()
			_ = NewMoney(tt.amount, USD)
		})
	}
}

// TestMoneyConvert_NonFiniteRatePanics proves a bad FX rate cannot silently
// produce a zero or saturated Money: Convert routes through NewMoney, which panics.
func TestMoneyConvert_NonFiniteRatePanics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		rate float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Errorf("Convert(rate=%s) did not panic; a non-finite FX rate must fail loud", tt.name)
				}
			}()
			_ = NewMoney(100, testEUR).Convert(tt.rate, USD)
		})
	}
}

// TestNewMoney_OverflowPanics proves a finite but out-of-range amount fails loud
// instead of saturating int64 micros silently (the same corruption as NaN/Inf, one
// rung up), while a large-but-representable amount is accepted.
func TestNewMoney_OverflowPanics(t *testing.T) {
	t.Parallel()

	t.Run("within range does not panic", func(t *testing.T) {
		t.Parallel()
		// 1e12 units -> 1e18 micros, comfortably under MaxInt64 (~9.2e18).
		if got := NewMoney(1e12, testEUR).Micros(); got != 1_000_000_000_000_000_000 {
			t.Fatalf("NewMoney(1e12) micros = %d, want 1e18", got)
		}
	})

	for _, amount := range []float64{1e16, -1e16} {
		amount := amount
		t.Run("overflow panics", func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("NewMoney(%v) did not panic; an out-of-range amount must fail loud", amount)
				}
			}()
			_ = NewMoney(amount, USD)
		})
	}
}
