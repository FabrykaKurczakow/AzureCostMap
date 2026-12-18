package http

import (
	"context"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// changesEnvelope is the wire shape of GET /api/changes and the MCP tool
// changes_since_last_sync: the newest sync's change summary, in billing_currency. Items
// use the recommendations item shape; resolved items are as last stored (stale: true).
//
// new_amount / reopened_amount / resolved_amount sum each list's counted-kind findings in
// the billing currency only (foreign-currency, context and kept delete-type findings
// are listed, never summed); other_amount is (headline_to − headline_from) − (new_amount +
// reopened_amount − resolved_amount), so the four parts add up.
//
// new_count / reopened_count / resolved_count count each set's counted-kind findings in
// the billing currency (kept included), new_foreign_count / … its foreign-currency ones
// and new_context_count / … its context ones, from the stored run summary (keys and
// per-run counts), as the CLI line does: *_count = keys − foreign − context. They do
// not count the lists, which leave out findings whose node no longer exists.
//
// With no billing currency recorded the route is a 404. With a currency but no sync
// summary yet, the body is first_run: true, run_id / ts / previous_run_id /
// headline_from / headline_to / other_amount null, zero counts and empty lists. On a
// first run (a summary with no earlier one), previous_run_id, headline_from and
// other_amount are null.
type changesEnvelope struct {
	BillingCurrency      string               `json:"billing_currency"`
	RunID                *string              `json:"run_id"`
	TS                   *time.Time           `json:"ts"`
	PreviousRunID        *string              `json:"previous_run_id"`
	FirstRun             bool                 `json:"first_run"`
	HeadlineFrom         *float64             `json:"headline_from"`
	HeadlineTo           *float64             `json:"headline_to"`
	OpenCount            int                  `json:"open_count"`
	NewAmount            float64              `json:"new_amount"`
	ReopenedAmount       float64              `json:"reopened_amount"`
	ResolvedAmount       float64              `json:"resolved_amount"`
	OtherAmount          *float64             `json:"other_amount"`
	NewCount             int                  `json:"new_count"`
	ReopenedCount        int                  `json:"reopened_count"`
	ResolvedCount        int                  `json:"resolved_count"`
	NewForeignCount      int                  `json:"new_foreign_count"`
	ReopenedForeignCount int                  `json:"reopened_foreign_count"`
	ResolvedForeignCount int                  `json:"resolved_foreign_count"`
	NewContextCount      int                  `json:"new_context_count"`
	ReopenedContextCount int                  `json:"reopened_context_count"`
	ResolvedContextCount int                  `json:"resolved_context_count"`
	New                  []recommendationJSON `json:"new"`
	Reopened             []recommendationJSON `json:"reopened"`
	Resolved             []recommendationJSON `json:"resolved"`
}

// handleChanges serves GET /api/changes.
func (h *Handler) handleChanges(w http.ResponseWriter, r *http.Request) {
	env, rerr := h.changes(r.Context())
	if rerr != nil {
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return
	}
	h.writeJSON(w, http.StatusOK, env)
}

func (h *Handler) toolChanges(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	env, rerr := h.changes(ctx)
	if rerr != nil {
		return h.toolFail("changes_since_last_sync", rerr)
	}
	return h.toolJSON("changes_since_last_sync", env)
}

// changes reads the billing currency and the newest change summary and maps them to
// the wire shape.
func (h *Handler) changes(ctx context.Context) (changesEnvelope, *requestError) {
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return changesEnvelope{}, rerr
	}
	rc, ok, err := h.recs.Changes(ctx)
	if err != nil {
		return changesEnvelope{}, &requestError{http.StatusInternalServerError, "reading changes", err}
	}
	now := time.Now().UTC()
	env := changesEnvelope{
		BillingCurrency: string(ccy),
		FirstRun:        true,
		New:             h.toRecommendationJSONs(rc.New, now),
		Reopened:        h.toRecommendationJSONs(rc.Reopened, now),
		Resolved:        h.toRecommendationJSONs(rc.Resolved, now),
	}
	if !ok {
		return env, nil
	}
	s := rc.Summary
	s.Currency = ccy
	env.RunID, env.TS, env.FirstRun = &rc.RunID, &rc.Timestamp, s.FirstRun
	env.HeadlineTo, env.OpenCount = &s.HeadlineTo, s.OpenCount
	env.NewAmount, env.ReopenedAmount, env.ResolvedAmount = s.NewAmount, s.ReopenedAmount, s.ResolvedAmount
	env.NewCount = len(s.NewKeys) - s.NewForeign - s.NewContext
	env.ReopenedCount = len(s.ReopenedKeys) - s.ReopenedForeign - s.ReopenedContext
	env.ResolvedCount = len(s.ResolvedKeys) - s.ResolvedForeign - s.ResolvedContext
	env.NewForeignCount, env.ReopenedForeignCount, env.ResolvedForeignCount = s.NewForeign, s.ReopenedForeign, s.ResolvedForeign
	env.NewContextCount, env.ReopenedContextCount, env.ResolvedContextCount = s.NewContext, s.ReopenedContext, s.ResolvedContext
	if !s.FirstRun {
		other := s.OtherAmount()
		env.PreviousRunID, env.HeadlineFrom, env.OtherAmount = &s.PreviousRunID, &s.HeadlineFrom, &other
	}
	return env, nil
}

// toRecommendationJSONs maps records to the item wire shape; never nil.
func (h *Handler) toRecommendationJSONs(recs []model.RecommendationRecord, now time.Time) []recommendationJSON {
	out := make([]recommendationJSON, 0, len(recs))
	for _, rec := range recs {
		out = append(out, h.toRecommendationJSON(rec, now))
	}
	return out
}
