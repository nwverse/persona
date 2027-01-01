package autofresh

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const defaultHistoryTimeout = 5 * time.Second

var errLogicalHistoryUnavailable = errors.New("autofresh: logical history unavailable")

// WithCollaborators wires direct subpackage collaborators and runtime flags onto Component at construction without
// routing them through Host.
func WithCollaborators(
	convswitchOf func() *convswitch.Component,
	logicalHistoryOf func() *logicalhistory.Component,
	modelsOf func() *models.Component,
	mainAutoCompact *maincompact.Book,
	autoCompactOf func() *autocompact.Component,
	relaysOf func() *relay.Ledger,
	meetingHooksOf func() *meetingbook.Hooks,
	guestsOf func() *meetingbook.Port,
	stopping *atomic.Bool,
	historyTimeoutOf func() time.Duration,
) Option {
	return func(c *Component) {
		c.convswitchOf = convswitchOf
		c.logicalHistoryOf = logicalHistoryOf
		c.modelsOf = modelsOf
		c.mainAutoCompact = mainAutoCompact
		c.autoCompactOf = autoCompactOf
		c.relaysOf = relaysOf
		c.meetingHooksOf = meetingHooksOf
		c.guestsOf = guestsOf
		c.stopping = stopping
		c.historyTimeoutOf = historyTimeoutOf
	}
}

func (s *Component) convswitch() *convswitch.Component {
	if s.convswitchOf == nil {
		return nil
	}
	return s.convswitchOf()
}

func (s *Component) logicalHistory() *logicalhistory.Component {
	if s.logicalHistoryOf == nil {
		return nil
	}
	return s.logicalHistoryOf()
}

func (s *Component) modelsComp() *models.Component {
	if s.modelsOf == nil {
		return nil
	}
	return s.modelsOf()
}

func (s *Component) isStopping() bool {
	return s.stopping != nil && s.stopping.Load()
}

func (s *Component) historyTimeout() time.Duration {
	if s.historyTimeoutOf != nil {
		if d := s.historyTimeoutOf(); d > 0 {
			return d
		}
	}
	return defaultHistoryTimeout
}

func (s *Component) segmentsEnabled(ctx context.Context) bool {
	sw := s.convswitch()
	return sw != nil && sw.SegmentsEnabled(ctx)
}

func (s *Component) conversationSwitchBusy(machine, id string, row proto.Session) bool {
	if s.busyHook != nil {
		return s.busyHook(machine, id, row)
	}
	lh := s.logicalHistory()
	return lh == nil || lh.ConversationSwitchBusy(machine, id, row)
}

func (s *Component) isZeroTurnPreparedSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	if s.preparedHook != nil {
		return s.preparedHook(ctx, c, seg)
	}
	lh := s.logicalHistory()
	return lh == nil || lh.IsZeroTurnPreparedSegment(ctx, c, seg)
}

func (s *Component) physicalHistoryCall(ctx context.Context, machine, method string, p any, out any) error {
	lh := s.logicalHistory()
	if lh == nil {
		return errLogicalHistoryUnavailable
	}
	return lh.PhysicalCall(ctx, machine, method, p, out)
}

func (s *Component) isGuest(ctx context.Context, machine, session string) bool {
	if s.guestHook != nil {
		return s.guestHook(ctx, machine, session)
	}
	if s.guestsOf == nil {
		return true
	}
	g := s.guestsOf()
	if g == nil {
		return true
	}
	_, guest, err := g.GuestOf(ctx, machine, session)
	if err != nil && s.host != nil {
		s.host.Logf("assistant: %v", err)
	}
	return guest
}

func (s *Component) meetingTurnNow(machine, session string) bool {
	if s.meetingHook != nil {
		return s.meetingHook(machine, session)
	}
	if s.meetingHooksOf == nil {
		return true
	}
	mh := s.meetingHooksOf()
	return mh == nil || mh.TurnNow(machine, session)
}

func (s *Component) hasPendingMainInteraction(machine, sid string) bool {
	if s.questionHook != nil {
		return s.questionHook(machine, sid)
	}
	if s.autoCompactOf == nil {
		return true
	}
	ac := s.autoCompactOf()
	return ac == nil || ac.HasPendingInteraction(machine, sid)
}

func (s *Component) queuedFor(id string) int {
	if s.queuedHook != nil {
		return s.queuedHook(id)
	}
	if s.relaysOf == nil {
		return 1
	}
	r := s.relaysOf()
	if r == nil {
		return 1
	}
	return r.QueueCount(id)
}

func (s *Component) launcherUnusable(ctx context.Context, machine, launcher string) bool {
	m := s.modelsComp()
	if m == nil {
		return true
	}
	_, bad := m.LauncherUnusable(ctx, machine, launcher)
	return bad
}
