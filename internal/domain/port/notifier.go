package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Notifier is the outbound port that posts a sync's change notification to a third
// party. The webhook adapter implements it; tests substitute a
// fake. A returned error must not carry the destination URL (it is a secret).
type Notifier interface {
	Notify(ctx context.Context, n model.Notification) error
}
