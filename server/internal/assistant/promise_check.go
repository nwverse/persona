package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) promiseCheckEnabled(ctx context.Context) bool {
	v := s.settings(ctx).PromiseCheck
	return v == nil || *v
}

func (s *Service) setPromiseCheck(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, raw, s.promiseCheckEnabled, "assistant.promise_check is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_promise_check", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PromiseCheck }, "assistant.promise_check is %t")
}

// promiseCheckEligible applies the switch and the conversation scope. Only the main chat and a non-outside direction
// lead on this manager's computer are checked; ordinary Agent and side conversations are not.
func (s *Service) promiseCheckEligible(ctx context.Context, machine, sid string) bool {
	cfg := s.settings(ctx)
	leader := s.directionOf(sid)
	return s.promiseCheckEnabled(ctx) && (isMainSession(cfg, machine, sid) ||
		slices.Contains(cfg.Leaders, sid) && leader != nil && leader.Outside == nil &&
			s.sameMachine(machine, s.directionMachine(ctx, cfg, sid)))
}

func (s *Service) promiseCheckQueue(ctx context.Context, machine, sid, text string) error {
	_, err := s.queueRelayDurable(sid, relayMsg{
		From: "promise_check", FromTitle: "Persona", Tool: "promise_check", Text: text, At: time.Now().UTC(),
	})
	return err
}

var _ promisecheck.Host = (*promiseCheckHost)(nil)

// promiseCheckHost adapts the root methods to the component's Host interface.
type promiseCheckHost struct{ *Service }

func (h promiseCheckHost) Eligible(ctx context.Context, machine, session string) bool {
	return h.Service.promiseCheckEligible(ctx, machine, session)
}
func (h promiseCheckHost) LastTurn(ctx context.Context, machine, session string) (string, []proto.Item, error) {
	_, reply, items, err := turnread.Last(ctx, h.Service, machine, session)
	return reply, items, err
}
func (h promiseCheckHost) SameTurn(now, last proto.Session) bool { return turnread.SameRow(now, last) }
func (h promiseCheckHost) QueueReminder(ctx context.Context, machine, session, text string) error {
	return h.Service.promiseCheckQueue(ctx, machine, session, text)
}
