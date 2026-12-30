package knowledge

import "github.com/nwverse/persona/server/internal/assistant/knowledge/weekly"

const OrganizingKey = weekly.OrganizingKey

type kbOrganizingState = weekly.Control

func (c *Component) kbOrganizingRoutes() {
	c.kb.organizing.Bind(c.host).Register(c.route, c.full, c.bodyError, c.kbKick)
}
