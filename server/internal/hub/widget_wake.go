package hub

import (
	"slices"

	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
)

// The Home Screen widgets (#5664, #5721) wake logic lives in server/internal/hub/push/app beside LiveActivities.
// This file keeps the Pusher device selector and root aliases/wrappers.

const (
	widgetGap       = pushapp.WidgetGap
	widgetHeartbeat = pushapp.WidgetHeartbeat
)

type (
	widgetCounts = pushapp.WidgetCounts
	widgetWaker  = pushapp.WidgetWaker
)

func widgetCountsOf(st FleetState) widgetCounts { return pushapp.WidgetCountsOf(st) }

func (la *liveActivities) widgetCounts(st FleetState) widgetCounts {
	return la.WidgetCounts(st)
}

func (la *liveActivities) intakeChanged() uint64 {
	if la == nil {
		return 0
	}
	return la.IntakeChanged()
}

func (la *liveActivities) intakeSent(rev uint64) {
	if la == nil {
		return
	}
	la.IntakeSent(rev)
}

func (la *liveActivities) wakeWidgets(st FleetState) {
	if la == nil {
		return
	}
	la.WakeWidgets(st)
}

// widgetDevices are the phones that have widgets and can be pushed to; not a Mac or a watch (the widgets are the
// iPhone's).
func (p *Pusher) widgetDevices() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for id, d := range p.devices {
		if d.Kind != kindMac && d.Kind != "watch" && p.reachable(d) && devicePrefs(d.Prefs).Widgets {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
