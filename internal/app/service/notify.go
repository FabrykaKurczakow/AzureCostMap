package service

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// notifyTimeout bounds the whole after-sync notification: the findings read-back and
// the post (whose own client timeout is shorter).
const notifyTimeout = 30 * time.Second

// NotifyingSyncer wraps a port.Syncer and, after a sync that recorded a change summary,
// posts it to the optional webhook. A sync whose
// checks did not run has no summary and posts nothing; a failed sync posts nothing. The
// composition root wraps the sync service only when a webhook URL is configured.
//
// A failed notification (an error, a timeout or a panic) is logged at warn level and
// never fails the sync: the run is already recorded by the time it is posted.
type NotifyingSyncer struct {
	inner    port.Syncer
	runs     port.SyncRunReader
	notifier port.Notifier
	logger   zerolog.Logger
}

// NewNotifyingSyncer builds a NotifyingSyncer around inner. runs reads the run's new,
// reopened and resolved findings back by key (the same read GET /api/changes serves).
func NewNotifyingSyncer(inner port.Syncer, runs port.SyncRunReader, notifier port.Notifier, logger zerolog.Logger) *NotifyingSyncer {
	return &NotifyingSyncer{inner: inner, runs: runs, notifier: notifier, logger: logger}
}

// Sync runs the inner sync, then posts its summary when it has one.
func (s *NotifyingSyncer) Sync(ctx context.Context) (model.SyncResult, error) {
	res, err := s.inner.Sync(ctx)
	if err != nil || res.Summary == nil {
		return res, err
	}
	s.notify(ctx, res)
	return res, nil
}

// notify posts res's summary sentence and its top new, reopened and resolved findings.
// When the findings cannot be read back for this run, the sentence is posted alone.
func (s *NotifyingSyncer) notify(ctx context.Context, res model.SyncResult) {
	logger := s.logger.With().Str("run_id", res.Run.ID).Logger()
	defer func() {
		// The recovered value is not logged: it could carry the webhook URL.
		if recover() != nil {
			logger.Warn().Msg("webhook notification panicked; the sync is unaffected")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()

	var newRecs, reopened, resolved []model.RecommendationRecord
	changes, ok, err := s.runs.LatestChanges(ctx)
	switch {
	case err != nil:
		logger.Warn().Err(err).Msg("webhook notification: changed findings not read, posting the summary line only")
	case !ok:
		logger.Warn().Msg("webhook notification: no stored summary found, posting the summary line only")
	case changes.RunID != res.Run.ID:
		logger.Warn().Str("latest_run_id", changes.RunID).Msg("webhook notification: newest summary is not this run's, posting the summary line only")
	default:
		newRecs, reopened, resolved = changes.New, changes.Reopened, changes.Resolved
	}
	if err := s.notifier.Notify(ctx, model.BuildNotification(*res.Summary, newRecs, reopened, resolved)); err != nil {
		logger.Warn().Err(err).Msg("webhook notification failed; the sync is unaffected")
		return
	}
	logger.Info().Msg("webhook notification posted")
}
