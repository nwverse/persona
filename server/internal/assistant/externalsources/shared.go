package externalsources

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// DirectionSnapshotter reads a direction record from *direction.Owner.
type DirectionSnapshotter interface {
	Snapshot(ctx context.Context, id string) (d direction.Direction, known, loaded bool)
}

// OwnerTurnVerifier reads verified owner-authored words of a conversation's latest turn (*schedule.Component).
type OwnerTurnVerifier interface {
	VerifiedOwnerTurnTexts(ctx context.Context, machine, session string) ([]string, bool)
}

// PageRoutineChecker reports whether a conversation is a page-bound routine (*pageroutine.Component).
type PageRoutineChecker interface {
	IsConversation(ctx context.Context, machine, session string) bool
}

// PreparedCardWaiter waits for an approval card and applies its approved operation (approvaldurable.Prepared).
type PreparedCardWaiter interface {
	Wait(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
}

var (
	_ DirectionSnapshotter = (*direction.Owner)(nil)
	_ OwnerTurnVerifier    = (*schedule.Component)(nil)
	_ PageRoutineChecker   = (*pageroutine.Component)(nil)
)

// What the external sources use of the root package's small helpers, here so they do not reach back for them. Each is
// a copy of the root's (named after it), which keeps its own.

// randomHex is n random bytes in hex (the root's service.go).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// reversibleSettingJSON is v as JSON, for a fleet autonomy audit's before, after and restore arguments; the watch
// rules and statuses it gets always encode (the root's settings_tool.go).
func reversibleSettingJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// errNoDirection is a binding's direction that does not exist (the root's direction_progress.go).
var errNoDirection = errors.New("no such direction: GET /api/v1/assistant/leaders lists them")

func (c *Component) requiresChosenSender(source string) bool {
	return c.sourceRequiresChosenSender != nil && c.sourceRequiresChosenSender(source)
}

func (c *Component) notifySendFact(row connectorwire.SentAsUser, settledSeq int64) {
	if c == nil || c.onSendFact == nil {
		return
	}
	c.onSendFact(row, settledSeq)
}

func (c *Component) cardWaitDuration() time.Duration {
	if c.cardWait != nil {
		if d := c.cardWait(); d > 0 {
			return d
		}
	}
	return schedule.DefaultSettingCardWait
}

func (c *Component) directionSnapshot(ctx context.Context, id string) (name string, exists, loaded bool) {
	if c.directionsOf == nil {
		return "", false, false
	}
	owner := c.directionsOf()
	if owner == nil {
		return "", false, false
	}
	d, known, loaded := owner.Snapshot(ctx, id)
	return d.Name, known, loaded
}

func (c *Component) ownerTurnTexts(ctx context.Context, machine, session string) ([]string, bool) {
	if c.ownerTurnsOf == nil {
		return nil, false
	}
	v := c.ownerTurnsOf()
	if v == nil {
		return nil, false
	}
	return v.VerifiedOwnerTurnTexts(ctx, machine, session)
}

func (c *Component) isGuest(ctx context.Context, machine, session string) bool {
	if c.guestsOf == nil {
		return true
	}
	g := c.guestsOf()
	if g == nil {
		return true
	}
	_, guest, err := g.GuestOf(ctx, machine, session)
	if err != nil && c.host != nil {
		c.host.Logf("assistant: %v", err)
	}
	return guest
}

func (c *Component) isPageRoutineConversation(ctx context.Context, machine, session string) bool {
	if c.pageRoutineOf == nil {
		return true
	}
	pr := c.pageRoutineOf()
	if pr == nil {
		return true
	}
	return pr.IsConversation(ctx, machine, session)
}

func (c *Component) waitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	if c.preparedCardOf == nil {
		return approval.Outcome{}, approval.ErrNotApplied
	}
	w := c.preparedCardOf()
	if w == nil {
		return approval.Outcome{}, approval.ErrNotApplied
	}
	return w.Wait(ctx, ix, op)
}

func (c *Component) todoTitle(id string) (string, bool) {
	if c == nil || c.todoBookOf == nil {
		return "", false
	}
	b := c.todoBookOf()
	if b == nil {
		return "", false
	}
	t, ok := b.Now(id)
	return t.Title, ok
}

func (c *Component) trackTitle(ctx context.Context, slug string) (string, bool) {
	if c == nil || c.trackTitleOf == nil {
		return "", false
	}
	return c.trackTitleOf(ctx, slug)
}

func (c *Component) isMainOn(ctx context.Context, machine, session string) bool {
	if c == nil || c.mainOn == nil {
		return false
	}
	return c.mainOn(ctx, machine, session)
}

func (c *Component) savedLeaderIDs(ctx context.Context) ([]string, bool) {
	if c == nil || c.savedLeaders == nil {
		return nil, false
	}
	return c.savedLeaders(ctx)
}

func (c *Component) todosChanged(ctx context.Context) {
	if c == nil || c.onTodosChanged == nil {
		return
	}
	c.onTodosChanged(ctx)
}

func (c *Component) watchesChanged(ctx context.Context) {
	if c == nil || c.onWatchesChanged == nil {
		return
	}
	c.onWatchesChanged(ctx)
}

func (c *Component) toolsNamed(ctx context.Context, names ...string) []proto.Tool {
	return prompts.LocalizeWireTools(prompts.WireTools(names, false), string(c.host.Lang(ctx)))
}
