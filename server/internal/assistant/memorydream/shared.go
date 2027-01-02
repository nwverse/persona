package memorydream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/trackapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
)

var (
	errCollaboratorUnavailable   = errors.New("memorydream: collaborator unavailable")
	errLogicalHistoryUnavailable = errors.New("memorydream: logical history unavailable")
	dreamUsageTables             = trackapi.UsageTables()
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

func (c *Component) originsBook() *origins.Book {
	if c.originsOf == nil {
		return nil
	}
	return c.originsOf()
}

func (c *Component) meetingSession() *meetingsessionapp.Service {
	if c.meetingSessionOf == nil {
		return nil
	}
	return c.meetingSessionOf()
}

func (c *Component) todoBook() *todobook.Book {
	if c.todoBookOf == nil {
		return nil
	}
	return c.todoBookOf()
}

func (c *Component) inboxConfig(ctx context.Context, cache bool) (assistantwire.InboxConfig, error) {
	if cache {
		if c.inboxConfigFreshFn == nil {
			return assistantwire.InboxConfig{}, errCollaboratorUnavailable
		}
		return c.inboxConfigFreshFn(ctx)
	}
	if c.inboxConfigQueryFn == nil {
		return assistantwire.InboxConfig{}, errCollaboratorUnavailable
	}
	return c.inboxConfigQueryFn(ctx)
}

func (c *Component) readNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	if c.notedSpacesCache == nil || c.notedSpacesMu == nil || c.host == nil {
		return nil, errCollaboratorUnavailable
	}
	reader, _ := c.host.Store().(spacework.NoteReader)
	return spacework.Notes(ctx, ids, c.notedSpacesCache, c.notedSpacesMu, reader)
}

func (c *Component) originRecord(ctx context.Context, session string, vis *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool) {
	if c.originRecordHook != nil {
		return c.originRecordHook(ctx, session, vis)
	}
	if session == "" {
		return true, "", "", true, true, false
	}
	ms := c.meetingSession()
	if ms == nil {
		return true, "", "", true, true, false
	}
	isGuest, err := ms.GuestExists(ctx, session)
	if err != nil || isGuest {
		return true, "", "", true, true, false
	}
	ob := c.originsBook()
	if ob == nil {
		return false, "", "", true, false, false
	}
	o, known := ob.Of(ctx, session)
	if !known {
		return false, "", "", true, false, false
	}
	kind := o.Kind()
	ref := strings.TrimSpace(o.Ref())
	if o.Is(conversationhistory.OriginLarkAgent) || o.Is(conversationhistory.OriginExtension) || o.Extension() != "" {
		return false, kind, ref, true, false, false
	}
	inboxExcluded := false
	if kind == conversationhistory.OriginInbox && ref != "" {
		ia := c.inboxAccess()
		if ia == nil {
			inboxExcluded = true
		} else {
			inboxExcluded = ia.ItemIDExcluded(ctx, ref, vis)
		}
	}
	if inboxExcluded {
		return false, kind, ref, false, false, true
	}
	if c.infoTagWaiting == nil {
		return false, kind, ref, false, true, false
	}
	return false, kind, ref, false, c.infoTagWaiting.Has(session), false
}

// originMachineRow is one machine step of the origin gate. A row in a space ends the check before the deletion record
// is read, matching the root's previous check order. Missing collaborators fail closed.
func (c *Component) originMachineRow(ctx context.Context, machine, session string) (proto.Session, bool, bool, string, bool, error) {
	if c.host == nil {
		return proto.Session{}, false, false, "", false, errCollaboratorUnavailable
	}
	row, ok := c.host.Session(ctx, machine, session)
	if ok && (spaceOf(row) != "" || runSpace(row) != "") {
		return row, true, false, "", false, nil
	}
	offline := false
	if ok {
		lh := c.logicalHistory()
		if lh == nil {
			return row, true, true, "", false, errLogicalHistoryUnavailable
		}
		offline = lh.IsLogicalOfflineRow(row)
	}
	if c.deletedSpaceFn == nil {
		return row, ok, offline, "", false, errCollaboratorUnavailable
	}
	delSpace, found, err := c.deletedSpaceFn(ctx, machine, session)
	return row, ok, offline, delSpace, found, err
}

// originPolicy reads conversation information-category and related-todo visibility facts for the origin gate. The
// category store is read first; then the related to-dos are checked in their established order: any non-empty space on
// the to-do, then the shared owner-style session/agent policy. An unreadable or unwired collaborator returns an error
// or blocks, failing the origin closed.
func (c *Component) originPolicy(ctx context.Context, session string) (bool, string, bool, error) {
	if c.originPolicyHook != nil {
		return c.originPolicyHook(ctx, session)
	}
	if c.host == nil {
		return true, "", true, errCollaboratorUnavailable
	}
	if st, durable := c.host.Store().(infotag.CategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return false, "", false, catErr
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := trackapi.NormalCategories(cats)
			if pol := dreamUsageTables.PolicyOf(sceneuse.InfoUse{Categories: norm, Known: true}); pol.DeniesKBWrite() || pol.Redacts() || pol.ConfirmsOutbound() {
				return true, "", false, nil
			}
		}
	}

	if c.ensureTodosLoadedFn == nil {
		return false, "", true, errCollaboratorUnavailable
	}
	if err := c.ensureTodosLoadedFn(ctx); err != nil {
		return false, "", false, err
	}
	book := c.todoBook()
	if book == nil {
		return false, "", true, errCollaboratorUnavailable
	}
	ia := c.inboxAccess()
	for _, t := range book.RelatedToSession(session) {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return false, sp.Space, false, nil
			}
		}
		if ia == nil || ia.TodoBlocked(ctx, t) {
			return false, "", true, nil
		}
	}
	return false, "", false, nil
}
