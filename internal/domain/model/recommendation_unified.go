package model

// RecommendationContainmentRow is a RecommendationRecord read back from the graph
// together with its containment parents — the subscription and resource group that
// own the finding's target resource. The parents are derived in the neo4j reader by
// joining the rec's target_resource_id to an :AzureResource node; when no resource
// node matches (e.g. a deleted-mid-month target, or a subscription-scoped target),
// the parent fields are blank but the subscription is still recovered from the ARM
// id so the finding's amount never vanishes from the rollup.
type RecommendationContainmentRow struct {
	RecommendationRecord
	// SubscriptionID is the lowercased subscription id that owns the target —
	// taken from the matched :AzureResource node, or derived from the target ARM id
	// (ParseARMID) when no resource node matched. Blank only for a target with no
	// subscription segment.
	SubscriptionID string
	// SubscriptionName is the :Subscription node's display name, blank when no
	// :AzureResource (and hence no :Subscription) matched the target.
	SubscriptionName string
	// ResourceGroup is the resource group of the matched :AzureResource node, blank
	// when no resource node matched the target (the finding still rolls up under its
	// subscription via a blank-"" resource-group bucket).
	ResourceGroup string
}
