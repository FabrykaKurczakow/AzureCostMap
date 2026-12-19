// Package focuscsv is the outbound adapter that writes the focus-subset export
// as CSV. It implements port.FOCUSWriter.
package focuscsv

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var _ port.FOCUSWriter = (*Writer)(nil)

// Writer writes FOCUS rows as CSV to a file (atomically) or to stdout.
type Writer struct {
	out    string    // target path; empty means stdout
	stdout io.Writer // used only when out is empty
}

// New returns a Writer for out, or for stdout when out is empty. It creates no
// file: the file first appears inside WriteFOCUS, which the export service calls
// only after the month check and the self-checks pass.
func New(out string, stdout io.Writer) *Writer {
	return &Writer{out: out, stdout: stdout}
}

// WriteFOCUS encodes the header (model.FOCUSColumns(keys)) and every row into
// memory, then delivers the bytes. With an out path it writes a temp file in the same
// directory and renames it into place, so out is either the complete export or
// unchanged. Amounts are written at full float precision and times as RFC3339
// UTC. The free-text columns (ResourceName, SubAccountName, Tags, x_Environment and
// one x_<level> column per hierarchy key) are escaped against spreadsheet formula
// injection (see textCell); every other column is written as stored. A row whose
// Hierarchy does not have one value per key fails the write.
func (w *Writer) WriteFOCUS(_ context.Context, keys []string, rows []model.FOCUSRow) error {
	var buf bytes.Buffer
	if err := encode(&buf, keys, rows); err != nil {
		return err
	}
	if w.out == "" {
		if _, err := w.stdout.Write(buf.Bytes()); err != nil {
			return fmt.Errorf("writing export to stdout: %w", err)
		}
		return nil
	}
	return writeFileAtomic(w.out, func(f io.Writer) error {
		_, err := f.Write(buf.Bytes())
		return err
	})
}

// encode writes the header and rows as CSV to dst.
func encode(dst io.Writer, keys []string, rows []model.FOCUSRow) error {
	cw := csv.NewWriter(dst)
	if err := cw.Write(model.FOCUSColumns(keys)); err != nil {
		return fmt.Errorf("writing header: %w", err)
	}
	for i := range rows {
		if len(rows[i].Hierarchy) != len(keys) {
			return fmt.Errorf("cost line %s: hierarchy %q has %d values, want one per key %q",
				rows[i].Key, rows[i].Hierarchy, len(rows[i].Hierarchy), keys)
		}
		rec, err := record(&rows[i])
		if err != nil {
			return fmt.Errorf("cost line %s: %w", rows[i].Key, err)
		}
		if err := cw.Write(rec); err != nil {
			return fmt.Errorf("writing cost line %s: %w", rows[i].Key, err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("flushing csv: %w", err)
	}
	return nil
}

// record returns r's fields in model.FOCUSColumns order.
func record(r *model.FOCUSRow) ([]string, error) {
	billed, err := amount(r.BilledCost)
	if err != nil {
		return nil, fmt.Errorf("BilledCost: %w", err)
	}
	effective, err := amount(r.EffectiveCost)
	if err != nil {
		return nil, fmt.Errorf("EffectiveCost: %w", err)
	}
	rec := []string{
		timestamp(r.BillingPeriodStart),
		timestamp(r.BillingPeriodEnd),
		timestamp(r.ChargePeriodStart),
		timestamp(r.ChargePeriodEnd),
		billed,
		effective,
		r.BillingCurrency,
		r.ChargeCategory,
		r.ChargeClass,
		r.ResourceID,
		textCell(r.ResourceName),
		r.ResourceType,
		r.SubAccountID,
		textCell(r.SubAccountName),
		r.RegionID,
		r.CommitmentDiscountCategory,
		r.CommitmentDiscountID,
		r.CommitmentDiscountStatus,
		r.CommitmentDiscountType,
		r.PricingCategory,
		r.ServiceCategory,
		r.ChargeDescription,
		r.HostProviderName,
		r.RegionName,
		r.ServiceProviderName,
		r.SubAccountType,
		textCell(r.Tags),
		textCell(r.Environment),
	}
	for _, v := range r.Hierarchy {
		rec = append(rec, textCell(v))
	}
	return rec, nil
}

// textCell prefixes a free-text value with a single quote when it starts with a
// character a spreadsheet would read as the start of a formula ("=", "+", "-",
// "@", tab, CR), so a value such as a tag `=HYPERLINK(...)` opens as text.
// Never apply it to amount columns: it would turn "-0.3" into text.
func textCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// amount formats v with the fewest digits that parse back to exactly v (never
// rounded per row); a non-finite value has no valid decimal form and fails.
func amount(v float64) (string, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "", fmt.Errorf("non-finite amount %v", v)
	}
	return strconv.FormatFloat(v, 'f', -1, 64), nil
}

func timestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// writeFileAtomic writes path through a temp file in the same directory and
// renames it into place. On any failure the temp file is removed and path is left
// as it was.
func writeFileAtomic(path string, write func(io.Writer) error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temp file for %s: %w", path, err)
	}
	tmp := f.Name()
	closed := false
	defer func() {
		if err == nil {
			return
		}
		if !closed {
			err = errors.Join(err, f.Close())
		}
		if rerr := os.Remove(tmp); rerr != nil {
			err = errors.Join(err, fmt.Errorf("removing temp file %s: %w", tmp, rerr))
		}
	}()

	if err = write(f); err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("syncing %s: %w", tmp, err)
	}
	closed = true
	if err = f.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", tmp, err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("renaming export into %s: %w", path, err)
	}
	return nil
}
