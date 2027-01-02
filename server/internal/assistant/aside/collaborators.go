package aside

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

var errOriginsUnavailable = errors.New("side question origin is unavailable")

// NodeAnnouncer reports whether a computer's physical node announced a capability (devices.Devices).
type NodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

// Option configures direct construction-time collaborators on Component.
type Option func(*Component)

type collaborators struct {
	guestsOf    func() *meetingbook.Port
	originsOf   func() *origins.Book
	sameMachine func(a, b string) bool
	publishSoon func()
	announcerOf func() NodeAnnouncer
}

// WithCollaborators wires independent Core collaborators directly onto Component without routing them through Host.
// Every omitted or nil-returning collaborator fails closed without panicking:
//   - guests: nil or returning nil treats the session as ineligible (true for isRoom) so side chats never open on an
//     unverified meeting room;
//   - origins: nil or returning nil reports unread origins (originOf returns ok=false, asideParent returns known=false,
//     promoteAsideOrigin returns a non-nil error, and originSet is a safe no-op);
//   - sameMachine: nil falls back to exact non-empty string equality (a != "" && a == b);
//   - publishSoon: nil skips the debounced snapshot schedule;
//   - announcer: nil or returning nil reports false (node unsupported), unless overridden by AnnounceSideChats.
func WithCollaborators(
	guests func() *meetingbook.Port,
	originsBook func() *origins.Book,
	sameMachine func(a, b string) bool,
	publishSoon func(),
	announcer func() NodeAnnouncer,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			guestsOf:    guests,
			originsOf:   originsBook,
			sameMachine: sameMachine,
			publishSoon: publishSoon,
			announcerOf: announcer,
		}
	}
}

func (c *Component) appLang(ctx context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(c.host.Lang(ctx))
}

func (c *Component) isRoom(session string) bool {
	if c == nil || c.deps.guestsOf == nil {
		return true
	}
	g := c.deps.guestsOf()
	if g == nil {
		return true
	}
	return g.IsRoom(session)
}

func (c *Component) originsBook() *origins.Book {
	if c == nil || c.deps.originsOf == nil {
		return nil
	}
	return c.deps.originsOf()
}

func (c *Component) sameMachineFn(a, b string) bool {
	if c != nil && c.deps.sameMachine != nil {
		return c.deps.sameMachine(a, b)
	}
	return a != "" && a == b
}

func (c *Component) originOf(ctx context.Context, id string) (string, bool) {
	b := c.originsBook()
	if b == nil {
		return "", false
	}
	o, known := b.Of(ctx, id)
	return o.Kind(), known
}

func (c *Component) asideParent(ctx context.Context, machine, id string) (parent string, side, known, recorded bool) {
	if id == "" {
		return "", false, true, false
	}
	b := c.originsBook()
	if b == nil {
		return "", false, false, false
	}
	o, known := b.Of(ctx, id)
	if !o.Is(conversationhistory.OriginAside) || machine != "" && !o.OnMachine(machine, c.sameMachineFn) {
		return "", false, known, o.Noted()
	}
	return o.Ref(), true, true, true
}

func (c *Component) originSet(ctx context.Context, machine, id, origin, ref, ext string) {
	b := c.originsBook()
	if b == nil {
		return
	}
	changed, _ := b.Note(ctx, id, origins.New(machine, origin, ref).OpenedBy(ext))
	if changed && c.deps.publishSoon != nil {
		c.deps.publishSoon()
	}
}

func (c *Component) promoteAsideOrigin(ctx context.Context, machine, id string) error {
	b := c.originsBook()
	if b == nil {
		return errOriginsUnavailable
	}
	// Its node promoted it (POST .../aside/promote): kept before acknowledging, so the owner can retry a failed save.
	if err := b.Promote(ctx, machine, id); err != nil {
		return err
	}
	c.host.Publish(ctx)
	return nil
}

func (c *Component) nodeAnnounced(machine string) bool {
	if c == nil || c.deps.announcerOf == nil {
		return false
	}
	a := c.deps.announcerOf()
	return a != nil && a.NodeAnnounced(machine, nodeproto.AssistantAside)
}
