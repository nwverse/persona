package uiplacementshttp

import (
	"slices"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// The default of the Agents list's Bots section on Android (#42489). The catalog hides it, as every optional entry. It is
// content and not a control: it stands on top of the list, takes none of the toolbar's places and draws nothing without
// a bot. So while one of the computers lists a bot's chat among its Agents, the public layout shows it to a user who
// chose neither Show nor Hide for it. A choice made at any scope wins, and clearing it goes back to this default.
//
// The default is worked out for each answer and never stored: the accepted layout, its revision and the edits the apps
// send stay as they are.
const (
	agentsDirectory w.UIPlacementRegionID = "core/agents.directory-actions"
	agentsBots      w.UIPlacementID       = "core/agents.directory-bots"
)

// BotsListed says whether one of the computers lists a bot's chat among its Agents now. A nil BotsListed says no.
type BotsListed func() bool

func (listed BotsListed) now() bool { return listed != nil && listed() }

// WithBots has the Bots section's default follow listed.
func WithBots(listed BotsListed) RouteOption {
	return func(h *handler) { h.bots = listed }
}

// WithBots has the settings tool read and compare the layout with the default the apps get.
func (s Setting) WithBots(listed BotsListed) Setting {
	s.bots = listed
	return s
}

// showBots applies the default to every projection in state, for each Android window size the user chose nothing for.
func showBots(state *w.UIPlacementState) {
	for _, form := range []w.UIPlacementScope{"compact", "regular"} {
		scope := "android:" + form
		if botsChosen(state.Layout.Overrides, "global", form, scope) {
			continue
		}
		showBotsIn(state, scope)
		for i := range state.Resolved {
			bucket := &state.Resolved[i]
			if bucket.Scope != scope || bucket.RegionID != agentsDirectory {
				continue
			}
			for j := range bucket.Entries {
				if entry := &bucket.Entries[j]; entry.ID == agentsBots && entry.Visibility == hidden {
					entry.Visibility = pinned
				}
			}
		}
	}
}

// showBotsIn shows the section in scope's effective bucket. An entry nobody accepted yet is in none, so it is added as the
// catalog binds it; clients still accept it with their first edit, since they look for that in the layout.
func showBotsIn(state *w.UIPlacementState, scope w.UIPlacementScope) {
	at := slices.IndexFunc(state.Effective, func(b w.UIPlacementBucket) bool {
		return b.Scope == scope && b.RegionID == agentsDirectory
	})
	if at < 0 {
		at = len(state.Effective)
		state.Effective = append(state.Effective, w.UIPlacementBucket{Scope: scope, RegionID: agentsDirectory})
	}
	bucket := &state.Effective[at]
	for i := range bucket.Entries {
		if entry := &bucket.Entries[i]; entry.ID == agentsBots {
			if entry.Visibility == hidden {
				entry.Visibility = pinned
			}
			return
		}
	}
	bucket.Entries = append(bucket.Entries, hostedPlacement(agentsBots, pinned, "android"))
}

// botsChosen: the user chose Show or Hide for the section in one of scopes.
func botsChosen(overrides []w.UIPlacementBucket, scopes ...w.UIPlacementScope) bool {
	return slices.ContainsFunc(overrides, func(b w.UIPlacementBucket) bool {
		return b.RegionID == agentsDirectory && slices.Contains(scopes, b.Scope) &&
			slices.ContainsFunc(b.Entries, func(e w.UIPlacementEntry) bool { return e.ID == agentsBots && e.Visibility != "" })
	})
}
