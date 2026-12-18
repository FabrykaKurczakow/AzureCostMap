package azure

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Source is the outbound adapter implementing port.AzureSource and
// port.CostSource. It composes the ARG inventory client, the subscriptions
// client, and the cost client behind one façade so the application depends on the
// ports, not the concrete clients.
type Source struct {
	arg  *ARGClient
	subs *SubscriptionsClient
	cost *CostClient
}

// SourceConfig configures a Source: the resolved SP credential, request timeout,
// ARG page size, and logger.
type SourceConfig struct {
	Credential TokenProvider
	Timeout    time.Duration
	PageSize   int
	Logger     zerolog.Logger
}

// NewSource builds a Source from the SP credential and crawl settings.
func NewSource(cfg SourceConfig) *Source {
	return &Source{
		arg: NewARGClient(ARGConfig{
			TokenProvider: cfg.Credential,
			Timeout:       cfg.Timeout,
			PageSize:      cfg.PageSize,
			Logger:        cfg.Logger,
		}),
		subs: NewSubscriptionsClient(SubscriptionsConfig{
			TokenProvider: cfg.Credential,
			Timeout:       cfg.Timeout,
			Logger:        cfg.Logger,
		}),
		cost: NewCostClient(CostConfig{
			TokenProvider: cfg.Credential,
			Timeout:       cfg.Timeout,
			Logger:        cfg.Logger,
		}),
	}
}

// FetchResources implements port.AzureSource.
func (s *Source) FetchResources(ctx context.Context, mgmtGroup string) ([]model.Resource, error) {
	return s.arg.FetchResources(ctx, mgmtGroup)
}

// FetchVMSSInstances implements port.AzureSource.
func (s *Source) FetchVMSSInstances(ctx context.Context, mgmtGroup string) ([]model.VMSSInstance, error) {
	return s.arg.FetchVMSSInstances(ctx, mgmtGroup)
}

// FetchContainers implements port.AzureSource.
func (s *Source) FetchContainers(ctx context.Context, mgmtGroup string) (*model.Containers, error) {
	return s.arg.FetchContainers(ctx, mgmtGroup)
}

// ListSubscriptions implements port.AzureSource.
func (s *Source) ListSubscriptions(ctx context.Context) ([]model.Subscription, error) {
	return s.subs.List(ctx)
}

// FetchCostLines implements port.CostSource.
func (s *Source) FetchCostLines(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.CostRow, error) {
	return s.cost.FetchCostLines(ctx, subscriptionIDs, from, to)
}

// FetchDailyCosts implements port.CostSource.
func (s *Source) FetchDailyCosts(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.DailyCost, error) {
	return s.cost.FetchDailyCosts(ctx, subscriptionIDs, from, to)
}

// FetchAdvisorRecommendations implements port.AdvisorRecommendationSource by
// delegating to the ARG client (advisor cost recs are a Resource Graph query).
func (s *Source) FetchAdvisorRecommendations(ctx context.Context, mgmtGroup string) ([]model.AdvisorRecommendationRow, error) {
	return s.arg.FetchAdvisorRecommendations(ctx, mgmtGroup)
}
