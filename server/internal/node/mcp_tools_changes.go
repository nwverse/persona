package node

import (
	"cmp"
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// staleCatalog is asked where a conversation may take a new tool list: when a warm spare becomes one, before the first
// message and on the first idle send after a compaction. Any other send keeps the process and the list it has.
// opening is the record whose list the process advertises, nil when it has none. checked is false when the hub did not answer.
func (n *Node) staleCatalog(ctx context.Context, p *nodeassistant.Process, opening *record.OpeningRecord) (stale, checked bool) {
	return localext.Stale(ctx, n.catalog().Discover, n.guests(nil).MCPSessionID(p.ID()), p.StartedWith().Cwd, p.StartedWith().ToolSet, p.StartedWith().Guest, func() string {
		return opening.ListDigest(p.StartupCatalog())
	})
}

func init() {
	nodeRPC(assistantwire.NodeMCPVisibilityInvalidate, func(n *Node, _ context.Context, _ struct{}) (struct{}, error) {
		n.toolGate.Invalidate()
		return struct{}{}, nil
	})
}

func (n *Node) catalog() toolgate.Catalog {
	return n.toolGate.Catalog(n.peer, &n.managerToolVisibility, assistantRuntimeDriver{n}, n.guests(nil), n.sessionFlags(), n.state, n.Assistants())
}

func (d assistantRuntimeDriver) Origin(id string) string { return d.n.assistantOrigin(id) }

// localAssistantProc is the process this node runs for id: a conversation's, one still starting, or the warm spare.
// The tool-list offer still needs the process itself; value-only readers use Local/Read.
func (n *Node) localAssistantProc(id string) *nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := cmp.Or(n.processes.Session(id), n.processes.Provisional(id)); p != nil {
		return p
	}
	if p := n.processes.Spare(); p != nil && p.ID() == id {
		return p
	}
	return nil
}

// openingTools is the tool list an owner's assistant conversation advertises (nodeassistant.ListedTools.Offer): the one
// in its opening record, or offered when it has none yet, which then goes into the record. rt is the runtime running
// it, nil for a process of this node's.
func (n *Node) openingTools(id string, rt *runtimeowner.Conn, offered string) (list string, pinned bool) {
	st, _ := n.state.Get(id)
	if !mcpcatalog.KeepsOpeningList(st) {
		return "", false
	}
	digest := ""
	if rt != nil {
		list, pinned = rt.OfferTools(id, st.Opening(), nil, st.AwaitingFirstMessage(), offered)
	} else if p := n.localAssistantProc(id); p != nil {
		list, digest, pinned = p.OfferTools(st.Opening(), st.AwaitingFirstMessage(), offered)
	}
	if mcpcatalog.RecordsOpeningList(st, pinned) {
		n.state.SaveOpeningTools(id, st.Opening().Revision(), list, digest)
	}
	return list, pinned
}

// offerOpeningTools answers mcp.opening_list: a conversation's MCP server sends the list it is about to advertise and
// advertises the one it gets back. Only the owner's own conversations have one, decided by the calling process as for
// mcp.tools; for anyone else, and on an older node, the server keeps the list it worked out.
func (n *Node) offerOpeningTools(ctx context.Context, c net.Conn, req sockRequest) (reply assistantwire.MCPOpeningList) {
	if n.awaitStateLoaded(ctx) != nil || n.assistantCallers().ClosedRuntimeWorkerCaller(c) || req.Guest || n.guestCaller(c) {
		return reply
	}
	id, assistant, rt := n.assistantCallers().MCPSession(c, req)
	id = n.canonicalAssistantSession(id)
	guest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	if guest || !assistant || rt != nil && (n.assistantCallers().RuntimeCallerImpersonates(c, rt, id) || n.assistantCallers().RuntimeCallerImpersonates(c, rt, req.SessionID)) {
		return reply
	}
	var in assistantwire.MCPOpeningList
	if json.Unmarshal(req.Input, &in) == nil && in.List != "" {
		reply.List, reply.Pinned = n.openingTools(id, rt, in.List)
	}
	return reply
}

// withListedTools puts the list the conversation's process runs with into a record about to be persisted without one.
func (n *Node) withListedTools(id string, opening *record.OpeningRecord) *record.OpeningRecord {
	if p := n.localAssistantProc(id); p != nil {
		return p.ListedIn(opening)
	}
	return opening
}
