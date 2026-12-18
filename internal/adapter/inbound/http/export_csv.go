package http

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// findingsCSVColumns is the pinned header of GET /api/recommendations/export.csv.
// savings is in the row's own currency column. kept_by_tag means
// "the resource carries azurecostmap=keep", true on counted rows too (a kept disk's
// re-tier); whether a row is counted is decided by its position (kept rows come last),
// never by this column.
var findingsCSVColumns = []string{
	"kind", "action", "target_resource_id", "subscription_id", "resource_group", "resource_type",
	"savings", "currency", "source", "lookback", "as_of_run", "stale", "guidance", "kept_by_tag",
}

// utf8BOM starts the findings CSV. Without it Excel opens a double-clicked CSV in
// the local ANSI code page and garbles non-ASCII guidance text (e.g. the em dashes
// in the orphan snapshot and Standard HDD guidance).
const utf8BOM = "\xEF\xBB\xBF"

// handleExportCSV serves GET /api/recommendations/export.csv: the unified view's
// resolved set as CSV, counted survivors first (in the view's order), then the
// foreign-currency items, then the context items, then the kept items (not counted in
// the headline; kept_by_tag true). Each row carries its own currency; nothing is
// converted or summed, and a row with no valid currency is a 500. It honours
// ?subscription= and ?include_stale= exactly like /api/recommendations/unified (404
// with no billing currency recorded, 400 on a malformed include_stale, 500 on a
// service error). An empty or unevaluated result is a header-only CSV with status 200.
// Zero-saving findings are included.
//
// Formula injection: values are written as stored, because no column here is free
// text from Azure (the FOCUS writer, which has such columns, escapes them). The text
// columns are:
//   - target_resource_id: ARM ids start with "/", synthetic ids with "synthetic://";
//   - subscription_id, resource_group, resource_type: slices of that id, which do not
//     start with "/". subscription_id is a GUID and resource_type a provider/type pair.
//     resource_group is a name the Azure user chose; Azure allows only letters, digits,
//     "_", "-", "." and parentheses in it, so it cannot hold "=", "+", "@", "|" or "!"
//     and cannot carry a formula payload. It is accepted as-is (a leading "-" is
//     allowed and may make Excel show a value or an error, nothing more);
//   - kind, action, source, lookback, as_of_run, stale: AzureCostMap enums and run ids;
//   - guidance: text AzureCostMap writes itself.
//
// Advisor's free-text problem / solution are deliberately not exported. Adding any
// free-text column that comes from Azure means revisiting this decision.
func (h *Handler) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	result, _, ok := h.unified(w, r)
	if !ok {
		return
	}

	rows := slices.Concat(result.Counted, result.Foreign, result.Context, result.Kept)
	records := make([][]string, 0, 1+len(rows))
	records = append(records, findingsCSVColumns)
	for _, rec := range rows {
		if _, err := model.ParseCurrency(rec.Currency); err != nil {
			h.writeError(w, http.StatusInternalServerError, "encoding findings csv", err)
			return
		}
		records = append(records, findingCSVRecord(rec))
	}
	var buf bytes.Buffer
	buf.WriteString(utf8BOM)
	if err := csv.NewWriter(&buf).WriteAll(records); err != nil {
		h.writeError(w, http.StatusInternalServerError, "encoding findings csv", err)
		return
	}

	filename := "azurecostmap-findings-" + time.Now().UTC().Format(time.DateOnly) + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(buf.Bytes()); err != nil {
		h.logger.Debug().Err(err).Msg("writing findings csv")
	}
}

// findingCSVRecord maps one finding to a row in findingsCSVColumns order.
func findingCSVRecord(rec model.RecommendationRecord) []string {
	id := model.ParseARMID(rec.TargetResourceID)
	return []string{
		rec.Kind,
		model.ActionFor(rec.Kind, rec.TargetResourceID, rec.AKSCluster != ""),
		rec.TargetResourceID,
		id.SubscriptionID,
		id.ResourceGroup,
		id.Type,
		strconv.FormatFloat(rec.Savings, 'f', -1, 64),
		rec.Currency,
		rec.Source,
		rec.Lookback,
		rec.AsOfRun,
		strconv.FormatBool(rec.Status == model.StatusStale),
		detailGuidance(rec.DetailJSON),
		strconv.FormatBool(rec.KeptByTag),
	}
}

// detailGuidance returns the AzureCostMap-written "guidance" key of the finding's detail
// JSON (orphan and disk-retier details carry one), or "" when there is none or the
// detail does not decode (the JSON routes already log an invalid detail).
func detailGuidance(detailJSON string) string {
	var d struct {
		Guidance string `json:"guidance"`
	}
	if json.Unmarshal([]byte(detailJSON), &d) != nil {
		return ""
	}
	return d.Guidance
}
