package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Syncer is the inbound port azurecostmap offers: a single-shot inventory sync that
// crawls Azure, upserts the graph, and reconciles stale nodes. The application
// service implements it; the CLI adapter drives it.
type Syncer interface {
	// Sync runs one complete inventory sync and returns its structured result.
	// It is idempotent: re-running against an unchanged estate archives nothing.
	Sync(ctx context.Context) (model.SyncResult, error)
}
