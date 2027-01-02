package push

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// This file answers what the hub asks about the registered devices, each under the pusher's own lock.

// featureElicitation is what a phone registers with (POST /api/v1/devices `features`) when it shows MCP forms and
// links and opens one from its push (#2433): such a card is pushed to it, and waits for it while no app is connected.
// Only the iPhone app registers it; an older hub drops the name, so nothing waits and nothing is pushed there.
const featureElicitation = "elicitation"

// takesElicitation: d registered for MCP forms and links by push.
func takesElicitation(d Device) bool { return HasFeature(d, featureElicitation) }

// PushesElicitation: a card's push would reach a phone that shows MCP forms and links now (fleet.clients
// `elicitation_push`). That is one registered for them, with a way to push it (its route is not none) and "Needs you"
// on, and not holding pushes back for an open desktop app (Phone Muted), as sendFrom decides for every card. An
// agent's mute is the manager's to add (assistant/fleet_ix.go elicitationReachable).
func (p *Pusher) PushesElicitation(desktopOnline bool) bool {
	if p == nil {
		return false
	}
	wanted := AlertWanted(Wants{Kind: "input"}.Takes(), desktopOnline)
	for _, d := range p.List() {
		if !takesElicitation(d) || p.routeOf(d).Route == RouteNone || p.desktopOpen != nil && p.desktopOpen(d.DeviceID) {
			continue
		}
		if wanted(DecodePrefs(d.Prefs)) {
			return true
		}
	}
	return false
}

// WidgetDevices are the phones that have widgets and can be pushed to; not a Mac or a watch (the widgets are the
// iPhone's).
func (p *Pusher) WidgetDevices() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for id, d := range p.devices {
		if d.Kind != kindMac && d.Kind != "watch" && p.Reachable(d) && DecodePrefs(d.Prefs).Widgets {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Snapshot is a copy of the registered devices by id.
func (p *Pusher) Snapshot() map[string]Device {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.devices)
}

// RoutedIDs are the device ids and credentials a push can reach now.
func (p *Pusher) RoutedIDs() map[string]bool {
	routed := make(map[string]bool)
	if p == nil {
		return routed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devices {
		if p.Reachable(d) {
			routed[d.DeviceID], routed[d.CredentialID] = true, true
		}
	}
	return routed
}

// HasIPhone reports whether an iPhone with an APNs token registered under credential.
func (p *Pusher) HasIPhone(credential string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devices {
		if d.CredentialID == credential && d.Kind == "iphone" && d.APNSToken != "" {
			return true
		}
	}
	return false
}

// SendSecurityAlert sends a P0 alert that no setting or grading holds to the devices to picks.
func (p *Pusher) SendSecurityAlert(build Localized, to func(Device) bool) {
	pushID := p.recordSent(Policy{Level: assistantwire.LevelP0}, assistantwire.LevelP0, p.now())
	p.sendBuiltWithTracked(pushTrackMeta{pushID: pushID}, build, "", "alert", "10", to, nil)
}

// InvalidPrefsError is a settings patch that is not one: the request's fault, not the store's.
type InvalidPrefsError struct{ err error }

func (e *InvalidPrefsError) Error() string { return e.err.Error() }
func (e *InvalidPrefsError) Unwrap() error { return e.err }

// PatchPrefs merges a request's patch into device id's settings under the edit lock and stores them; keepManagers drops
// the muted managers the hub does not have. A patch that is not valid stores nothing and answers an InvalidPrefsError.
func (p *Pusher) PatchPrefs(ctx context.Context, id, credential string, patch json.RawMessage, keepManagers func([]string) []string) (before, after NotifyPrefs, err error) {
	return p.editPrefsContext(ctx, id, credential, func(prefs *NotifyPrefs) error {
		bad := json.Unmarshal(patch, prefs)
		if bad == nil {
			bad = prefs.Quiet.validate()
		}
		if bad != nil {
			return &InvalidPrefsError{err: bad}
		}
		// only the roster's managers: a removed one's id would hold one of the maxMutedManagers places for good
		prefs.MutedManagers = keepManagers(prefs.MutedManagers)
		return nil
	})
}

// OnDesktop reports whether a desktop app is connected.
func (p *Pusher) OnDesktop() bool { return p != nil && p.desktopOnline != nil && p.desktopOnline() }

// Private reports office network mode: nothing goes through a relay.
func (p *Pusher) Private() bool { return p != nil && p.privateOnly }

// Stored reports whether settings survive a restart.
func (p *Pusher) Stored() bool { return p != nil && p.store != nil }
