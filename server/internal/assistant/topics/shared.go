package topics

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errLogicalHistoryUnavailable = errors.New("topics: logical history unavailable")
	errTodoJourneyUnavailable    = errors.New("topics: linked to-do journey unavailable")
)

// What the topics used of the root package's small helpers, here so they do not reach back for them. Each is a copy
// of the root's (named after it), which keeps its own.

// randomHex is n random bytes in hex, for a new topic's id and a logical conversation's adopted id (the root's
// service.go).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var sessionIDRe = lazyre.New(`^[A-Za-z0-9._-]{1,128}$`)

// validSessionID: id is a session id a request may name (the root's conversations.go).
func validSessionID(id string) bool { return sessionIDRe.MatchString(id) }

func (c *Component) logicalHistory() *logicalhistory.Component {
	if c.logicalOf == nil {
		return nil
	}
	return c.logicalOf()
}

func (c *Component) physicalDevices() conversationhistory.Computers {
	if lh := c.logicalHistory(); lh != nil {
		return lh.PhysicalDevices()
	}
	return nil
}

func (c *Component) physicalAliases(machine string) []string {
	if c.physicalAliasHook != nil {
		return c.physicalAliasHook(machine)
	}
	return conversationhistory.PhysicalAliases(c.physicalDevices(), machine)
}

func (c *Component) physicalSameMachine(a, b string) bool {
	return conversationhistory.SamePhysicalMachine(c.physicalDevices(), a, b)
}

func (c *Component) conversationLink(session, machine string) string {
	if c.linkHook != nil {
		return c.linkHook(session, machine)
	}
	id := ""
	if c.assistantID != nil {
		id = c.assistantID()
	}
	if lh := c.logicalHistory(); lh != nil {
		return lh.ConversationLink(session, machine, id)
	}
	return deeplink.ConversationOf(session, machine, id)
}

func (c *Component) logicalChanged() {
	if lh := c.logicalHistory(); lh != nil {
		lh.LogicalChanged()
	}
}

func (c *Component) logicalConversationSpace(ctx context.Context, conv *db.LogicalConversation) (string, bool) {
	if c.logicalSpaceHook != nil {
		return c.logicalSpaceHook(ctx, conv)
	}
	if lh := c.logicalHistory(); lh != nil {
		return lh.LogicalConversationSpace(ctx, conv)
	}
	return "", false
}

func (c *Component) logicalFullItem(ctx context.Context, conv *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error) {
	if c.logicalItemHook != nil {
		return c.logicalItemHook(ctx, conv, method, p)
	}
	lh := c.logicalHistory()
	if lh == nil {
		return nil, errLogicalHistoryUnavailable
	}
	return lh.FullItem(ctx, conv, method, p)
}

func (c *Component) logicalHistoryPage(ctx context.Context, st LogicalStore, conv *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	if c.logicalPageHook != nil {
		return c.logicalPageHook(ctx, st, conv, p)
	}
	lh := c.logicalHistory()
	if lh == nil {
		return durablehistory.Page{}, errLogicalHistoryUnavailable
	}
	return lh.Page(ctx, st, conv, p)
}

func (c *Component) physicalHistoryCall(ctx context.Context, machine, method string, p any, out any) error {
	lh := c.logicalHistory()
	if lh == nil {
		return errLogicalHistoryUnavailable
	}
	return lh.PhysicalCall(ctx, machine, method, p, out)
}

func (c *Component) knowledgeModel() JSONModel {
	if c.knowledgeHook != nil {
		return c.knowledgeHook()
	}
	if c.modelsOf == nil {
		return nil
	}
	if m := c.modelsOf(); m != nil {
		return m.PurposeModel("kb")
	}
	return nil
}

func (c *Component) isGuest(ctx context.Context, machine, session string) bool {
	if c.guestsOf == nil {
		return false
	}
	g := c.guestsOf()
	if g == nil {
		return false
	}
	_, guest, err := g.GuestOf(ctx, machine, session)
	if err != nil && c.host != nil {
		c.host.Logf("assistant: %v", err)
	}
	return guest
}

// sourceExecutionIdentity identifies a session's original engine and observed launcher for logical adoption, falling
// back to the configured default launcher (with an empty observed launcher) when the listed session has no usable
// identity. When modelsOf or defaultLauncher is unwired, it fails safely to the default Claude Code identity.
func (c *Component) sourceExecutionIdentity(ctx context.Context, machine string, row proto.Session, listed bool) (string, string) {
	if agent := proto.SessionEngineAgent(row); listed && models.AssistantKind(agent) != "" {
		if id := proto.AssistantExecutionIdentity(agent, row.SourceKind, row.SourceInstanceID, row.Launcher); id != "" {
			return id, row.Launcher
		}
	}
	launcher := ""
	if c.defaultLauncher != nil {
		launcher = c.defaultLauncher(ctx)
	}
	agent := ""
	if c.modelsOf != nil {
		if m := c.modelsOf(); m != nil {
			agent = m.LauncherAgent(ctx, machine, launcher)
		}
	}
	return proto.AssistantExecutionIdentity(cmp.Or(models.AssistantKind(agent), "claude"), "", "", launcher), ""
}

func (c *Component) isBackgroundSession(ctx context.Context, id string) bool {
	if c.backgroundFn == nil {
		return false
	}
	return c.backgroundFn(ctx, id)
}

func (c *Component) requestMachine(ctx context.Context, id string) string {
	if c.requestMachFn == nil {
		return ""
	}
	return c.requestMachFn(ctx, id)
}

func (c *Component) boardPersistent(ctx context.Context, machine, id string) bool {
	if c.persistentFn == nil {
		return false
	}
	return c.persistentFn(ctx, machine, id)
}

func (c *Component) recoverySpace(ctx context.Context, p assistantwire.ContextParams) (string, bool) {
	if c.recoverySpaceFn == nil {
		return "", false
	}
	return c.recoverySpaceFn(ctx, p)
}

func (c *Component) todoOpen(ctx context.Context, todoID string) bool {
	if c.todoOpenFn == nil {
		return false
	}
	return c.todoOpenFn(ctx, todoID)
}

func (c *Component) todoJourney(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
	if c.todoJourneyFn == nil {
		return topicprogress.JourneyInput{}, errTodoJourneyUnavailable
	}
	return c.todoJourneyFn(ctx, todoID)
}

func (c *Component) todoViews(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	if c.todoViewsFn != nil {
		return c.todoViewsFn(ctx, rows)
	}
	out := map[string]assistantwire.ConversationTopicTodoProjection{}
	for _, topic := range rows {
		if topic.DeletedAt == nil && topic.TodoID != "" {
			out[topic.TodoID] = assistantwire.ConversationTopicTodoProjection{State: "unavailable"}
		}
	}
	return out
}
