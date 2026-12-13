package node

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
)

func mcpToolsParams(input json.RawMessage, session string, assistant, guest bool) assistantwire.MCPToolsQuery {
	return mcpcatalog.Query(input, session, assistant, guest)
}
