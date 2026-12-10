package entitylinks

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// The entity graph's test hooks: what only the root's tests take of the component, because those tests still run it
// through the whole Service (the bus's entities.session_links case). Each goes when the last root test that uses it
// moves into this package (docs/server/architecture.md "The assistant root package"). The component's own code and
// tests keep its unexported names; a hook production code could name by accident can never be deleted.

// AllLinks is every link of the graph, with the resources they name and the graph's revision, as a full device's
// GET /api/v1/entities/links reads them. It is a method so the root's test reaches it through the Service's component
// without importing this package.
func (c *Component) AllLinks(ctx context.Context) (proto.EntityLinksView, error) {
	return c.listEntityLinks(ctx, "", "", "", "")
}
