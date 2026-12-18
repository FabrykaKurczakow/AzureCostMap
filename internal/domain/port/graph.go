package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// GraphReader is the outbound port the GraphService reads containment
// neighbourhoods through. The neo4j Store implements it. Every month amount uses the
// same amortized-view predicate as the cost tree, so the tenant total ties to the
// tree root.
type GraphReader interface {
	// MonthSynced reports whether month (YYYY-MM) has any resource-linked cost line,
	// with the same semantics as a BillingPeriods entry.
	MonthSynced(ctx context.Context, month string) (bool, error)
	// GraphFocus looks up the focus node; found is false when no node has that key.
	// A tenant ref with an empty key resolves to the single :Tenant.
	GraphFocus(ctx context.Context, month string, ref model.GraphRef) (row model.GraphFocusRow, found bool, err error)
	// GraphContainer returns one row per resource under a container focus that passes
	// the resource filter (non-zero month amount, or live inventory that is not a cost-only
	// stub or synthetic owner), with its month amount, and the focus's month amount from its
	// own aggregate query, independent of the rows (the conservation reference). Both
	// are read in one transaction.
	GraphContainer(ctx context.Context, month string, ref model.GraphRef) (rows []model.GraphResourceRow, total float64, err error)
	// GraphDiskLinks returns the VM-source ATTACHES_DISK edges of the given resources,
	// in both directions, each with the neighbour at the other end.
	GraphDiskLinks(ctx context.Context, month string, resourceIDs []string) ([]model.GraphDiskLink, error)
	// GraphAttachments returns the estate-wide material of cost with attachments for
	// month: candidate nodes with type and month amount, the relation edges, the managed
	// RGs with their members, and two aggregates from independent queries: the
	// exclusive total per root (K1) and the union total (K2). All are read in one
	// transaction.
	GraphAttachments(ctx context.Context, month string) (model.AttachmentInput, error)
	// GraphNodes returns the display nodes (wire id, name, month amount, direct parent,
	// meta) of the given resources and resource groups; ids that match nothing are
	// absent. A resource group's amount is 0.
	GraphNodes(ctx context.Context, month string, resourceIDs, resourceGroupIDs []string) ([]model.GraphNode, error)
}
