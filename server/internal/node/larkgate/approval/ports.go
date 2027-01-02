package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Sessions answers identity and mode queries as each approval proceeds.
type Sessions interface {
	AssistantOriginCwd(id string) (origin, launchCwd string)
	CommandContext(session string, withOrigin bool) (mode, origin, launchCwd string)
	CommandPivot(session string) (*proto.ContentTaint, string)
	CommandRole(id string) (assistant, detachable bool)
	DirectSession(session string) bool
}

// Boundaries evaluates a tool against the current write boundary and resolves
// it through the same authority as other tools.
type Boundaries interface {
	FileBoundaryDecision(context.Context, string, string, string, json.RawMessage, []string) writeboundary.Decision
	ResolveWriteBoundary(context.Context, proto.Interaction, writeboundary.Decision) (proto.Resolution, bool, error)
}

// Tools supplies live availability and the local Inbox read proof.
type Tools interface {
	DocPreparePermAllowed(context.Context, string, string) bool
	InboxCommandRead(context.Context, string, string, string, proto.AssistantLark, larkgate.LarkVerdict) bool
}

type Gate struct {
	link       larkgate.Link
	cli        larkgate.CLILookup
	ask        func(context.Context, proto.Interaction) (proto.Resolution, bool, error)
	sessions   Sessions
	guests     guest.Sessions
	state      *record.Store
	boundaries Boundaries
	secrets    *inboxpolicy.Engine
	roots      *machineops.WorkRoots
	home, dir  string
	tools      Tools
}

func New(link larkgate.Link, cli larkgate.CLILookup, ask func(context.Context, proto.Interaction) (proto.Resolution, bool, error)) Gate {
	return Gate{link: link, cli: cli, ask: ask}
}
func (g Gate) WithSessions(s Sessions, guests guest.Sessions, state *record.Store) Gate {
	g.sessions, g.guests, g.state = s, guests, state
	return g
}
func (g Gate) WithFiles(home, dir string, roots *machineops.WorkRoots, secrets *inboxpolicy.Engine) Gate {
	g.home, g.dir, g.roots, g.secrets = home, dir, roots, secrets
	return g
}
func (g Gate) WithTools(bounds Boundaries, tools Tools) Gate {
	g.boundaries, g.tools = bounds, tools
	return g
}

func (n Gate) secretPath(path, cwd string) bool {
	return n.secrets.SecretPathDeniedFor(inboxpolicy.OwnSteps{}, path, cwd, false)
}

func (n Gate) readOnly(session string) bool {
	st, ok := n.state.Get(session)
	return ok && st.DispatchReadonly()
}

func interactionID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ix_" + hex.EncodeToString(b[:])
}

const InboxRefusal = "Inbox conversations cannot make outbound Lark calls directly; use inbox_suggest so the owner can confirm the action."
const originInbox = "inbox"

func (n Gate) assistant(id string) bool {
	assistant, _ := n.sessions.CommandRole(id)
	return assistant
}
