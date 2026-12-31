package hub

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"

	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Hub) notifyHealthWater(owner string, n assistantwire.Notification) (*push.Outcome, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defaultOwner, err := h.defaultOwnerOrErr(ctx)
	if err != nil {
		return nil, err
	}
	if owner != defaultOwner {
		return nil, errors.New("only the default manager may send a water reminder")
	}
	if err := pushburst.ValidateHealthWater(n); err != nil {
		return nil, err
	}
	// The module/switch names come from the phone-tool declaration shared with tool calls (#47814); the gate is
	// the same generic rule receipts and recording pushes use.
	if policy, ok := taskcaps.HealthWaterPolicy(); ok {
		state := h.defaultModuleState()
		if state.ChoiceOff(policy.SwitchCapability(), policy.Module(), false, nil) {
			return &push.Outcome{Dropped: pushburst.DropReasonModuleDisabled}, nil
		}
	}
	build := func(i18n.Lang) map[string]any { return pushburst.HealthWaterPayload(n) }
	// Match /notify: input preferences, muted managers and phone/desktop presence; no quiet hours.
	wants := push.AlertWanted(push.Wants{Kind: "input"}.Takes(), h.desktopOnline())
	policy := push.Policy{Kind: assistantwire.NotifyHealthWater, Level: assistantwire.LevelP1, Manager: owner, NotificationID: n.ID, Title: n.Title, Body: n.Body, GateClass: assistantwire.PushGateSubscribed}
	out := h.notices().Alert(push.LiveNotice{Manager: owner, Kind: push.KindAlert, Build: build, Wants: wants, Quiet: push.QuietNone}, policy, build, pushburst.HealthWaterCollapse)
	return &out, nil
}
