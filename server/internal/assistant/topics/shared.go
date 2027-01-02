package topics

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var errLogicalHistoryUnavailable = errors.New("topics: logical history unavailable")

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
