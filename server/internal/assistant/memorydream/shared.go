package memorydream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errCollaboratorUnavailable   = errors.New("memorydream: collaborator unavailable")
	errLogicalHistoryUnavailable = errors.New("memorydream: logical history unavailable")
)

// What the memory dreaming used of the root package's small helpers, here so it does not reach back for them. Each
// is a copy of the root's (named after it), which keeps its own.

// randomHex is n random bytes in hex, for a run's operation id and a proposal's id (the root's service.go).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var sessionIDRe = lazyre.New(`^[A-Za-z0-9._-]{1,128}$`)

// validSessionID: id is a session id a request may name (the root's conversations.go).
func validSessionID(id string) bool { return sessionIDRe.MatchString(id) }

// spaceOf is the space of an assistant conversation: its own Space when the hub set it, else its directory's (the
// root's conversation_space.go).
func spaceOf(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
}

// runSpace is the space session c works in for hiding and confirming: its own Space or its directory's, a directory
// inside a space counting as the space (identity.SpaceAt: this only hides, so a subfolder counts; the root's
// conversation_space.go).
func runSpace(c proto.Session) string {
	if sp := spaceOf(c); sp != "" {
		return sp
	}
	return identity.SpaceAt(c.Cwd)
}

// Direct collaborator accessors. Every helper fails closed when a collaborator getter is nil or returns nil (for
// example, in literal Service tests constructed before full assembly).

func (c *Component) knowledge() *knowledge.Component {
	if c.knowledgeOf == nil {
		return nil
	}
	return c.knowledgeOf()
}

func (c *Component) knowledgeGet(ctx context.Context) (*kb.Engine, error) {
	k := c.knowledge()
	if k == nil {
		return nil, errCollaboratorUnavailable
	}
	return k.Get(ctx)
}

func (c *Component) knowledgeWritable(ctx context.Context) bool {
	k := c.knowledge()
	return k != nil && k.Writable(ctx)
}

func (c *Component) models() *models.Component {
	if c.modelsOf == nil {
		return nil
	}
	return c.modelsOf()
}

func (c *Component) kbModel() memoryDreamJSONModel {
	m := c.models()
	if m == nil {
		return nil
	}
	return m.PurposeModel("kb")
}

func (c *Component) ownerStyle() *ownerstyle.Component {
	if c.ownerStyleOf == nil {
		return nil
	}
	return c.ownerStyleOf()
}

func (c *Component) ownerStyleChatDirectPeopleExcluded(ctx context.Context, e *kb.Engine, chat *kb.Chat, visCfg *assistantwire.InboxVisibilityConfig) bool {
	os := c.ownerStyle()
	if os == nil {
		return true
	}
	return os.ChatDirectPeopleExcluded(ctx, e, chat, visCfg)
}

func (c *Component) ownerStylePersonDMExcluded(ctx context.Context, e *kb.Engine, p *kb.Person, visCfg *assistantwire.InboxVisibilityConfig) bool {
	os := c.ownerStyle()
	if os == nil {
		return true
	}
	return os.PersonDMExcluded(ctx, e, p, visCfg)
}

func (c *Component) ownerStyleVisibilityExcluded(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool {
	os := c.ownerStyle()
	if os == nil {
		return true
	}
	return os.VisibilityExcluded(ctx, target, chats, targetIDs, visCfg)
}

func (c *Component) logicalHistory() *logicalhistory.Component {
	if c.logicalOf == nil {
		return nil
	}
	return c.logicalOf()
}

func (c *Component) conversationRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	if c.rowSpaceHook != nil {
		return c.rowSpaceHook(ctx, row)
	}
	lh := c.logicalHistory()
	if lh == nil {
		return "", false
	}
	return lh.ConversationRowSpace(ctx, row)
}

func (c *Component) logicalIndex() (map[[2]string]*db.LogicalConversation, error) {
	lh := c.logicalHistory()
	if lh == nil {
		return nil, errLogicalHistoryUnavailable
	}
	_, rows, err := lh.ReadLogicalIndex(false)
	return rows, err
}

func (c *Component) physicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	lh := c.logicalHistory()
	if lh == nil {
		return nil, errLogicalHistoryUnavailable
	}
	return lh.PhysicalLogicalIndex(index, machine, session)
}

func (c *Component) inboxAccess() *access.Access {
	if c.inboxAccessOf == nil {
		return nil
	}
	return c.inboxAccessOf()
}

func (c *Component) hasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	if c.hasBotInboxHook != nil {
		return c.hasBotInboxHook(ctx, target, chats, targetIDs)
	}
	ia := c.inboxAccess()
	if ia == nil {
		return true
	}
	return ia.HasBotItem(ctx, target, chats, targetIDs)
}

func (c *Component) justMeNow(machine, session string) bool {
	if c.justMeHook != nil {
		return c.justMeHook(machine, session)
	}
	if c.meetingHooksOf == nil {
		return true
	}
	return c.meetingHooksOf().JustMeNow(machine, session)
}

func (c *Component) holdDeletes() func() {
	if c.holdDeletesFn == nil {
		return func() {}
	}
	if release := c.holdDeletesFn(); release != nil {
		return release
	}
	return func() {}
}
