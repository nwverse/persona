package push

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
)

// NotifyPrefs is what one device wants pushed, set in the app (Settings › Notifications) and stored per device.
type NotifyPrefs struct {
	// Input: questions, plans, permissions and terminal prompts (anything that needs you).
	Input bool `json:"input"`
	// Done: finished turns. "off", "long" (turns of at least LongTurnSeconds) or "always".
	Done string `json:"done"`
	// LiveActivity: keep the Fleet activity on the lock screen / Dynamic Island (liveactivity.go).
	LiveActivity bool `json:"live_activity"`
	// LockDetails: the activity may show agent names on the lock screen; off, it shows only counts.
	LockDetails bool `json:"lock_details"`
	// Island: what the compact Dynamic Island shows on each side.
	Island IslandPrefs `json:"island"`
	// Translate: the app's Settings › Translation, so the hub can translate new mail before it is opened (assistant/inboxtranslate_wire.go).
	Translate TranslatePrefs `json:"translate"`
	// MuteWhileDesktop: "Phone Muted" (WeChat's) — no alert pushes to this device while a desktop app (the Mac app) is
	// connected; it shows them there (desktops.go).
	MuteWhileDesktop bool `json:"mute_while_desktop"`
	// Look: the persona this device's Live Activity draws (Settings › Look), echoed in its pushes (FleetState.Look): the
	// widget extension cannot read the app's settings.
	Look *assistantwire.FleetLook `json:"look,omitempty"`
	// Quiet: this device's quiet hours (quiethours.go): no "Agent finished", and "Needs you" without sound, inside the window.
	Quiet QuietHours `json:"quiet"`
	// MutedManagers: the managers (their ids, docs/assistant/managers.md) whose pushes this device does not want (Settings ›
	// Managers › one › Notifications). A push a manager asks for (notify.request, its extensions' pushes, a computer's
	// `personad notify`) skips this device; the hub's own (pairing, a computer joining, updates) and the Live Activity
	// are no manager's and still come.
	MutedManagers []string `json:"muted_managers"`
	// Widgets: the app has Persona's Home Screen widgets (#5664): while it is not open, the hub
	// wakes it to write them again when the agents' counts change (widget_wake.go). Set by the app; false from an older one.
	Widgets bool `json:"widgets,omitempty"`
}

// maxMutedManagers bounds what a device may store: far more managers than anyone runs. A write keeps only the
// roster's managers (rosterManagers), so a removed manager's id does not take a place a new mute needs.
const maxMutedManagers = 64

// mutes says whether this device turned off the pushes of manager ("": the hub's own, never muted).
func (p NotifyPrefs) mutes(manager string) bool {
	return manager != "" && slices.Contains(p.MutedManagers, manager)
}

// TranslatePrefs mirrors Settings › Translation on a device.
type TranslatePrefs struct {
	Enabled bool   `json:"enabled"`
	Target  string `json:"target,omitempty"` // BCP 47, one of assistantwire.TranslateLanguages
	Mail    bool   `json:"mail"`
}

// IslandPrefs picks the two sides of the compact Dynamic Island (docs/apple/live-activity.md). "Needs you" always takes the
// left side when there is any, whatever is chosen.
type IslandPrefs struct {
	Preset  string `json:"preset"`            // a: status counts on both sides | b: status + TPM | c: status + today's tokens | custom
	Left    string `json:"left,omitempty"`    // custom: an island slot
	Right   string `json:"right,omitempty"`   // custom: an island slot
	Machine string `json:"machine,omitempty"` // whose load "load" shows; empty: the busiest
}

// Island slots: what one side can show.
const (
	SlotStatus    = pushapp.IslandSlotStatus    // left: the most urgent count (needs you > working > finished); right: the next one
	SlotTPM       = pushapp.IslandSlotTPM       // output tokens per minute, every machine
	SlotTokens    = pushapp.IslandSlotTokens    // today's tokens
	SlotRequests  = pushapp.IslandSlotRequests  // today's model requests
	SlotAssistant = pushapp.IslandSlotAssistant // whether the assistant (chat tab) is answering
	SlotLoad      = pushapp.IslandSlotLoad      // a machine's load
	SlotTimer     = pushapp.IslandSlotTimer     // how long the longest running turn has been going
	SlotNone      = pushapp.IslandSlotNone
)

var islandSlots = map[string]bool{SlotStatus: true, SlotTPM: true, SlotTokens: true, SlotRequests: true,
	SlotAssistant: true, SlotLoad: true, SlotTimer: true, SlotNone: true}

// sides resolves the preset.
func (p IslandPrefs) Sides() (left, right string) {
	switch p.Preset {
	case "b":
		return SlotStatus, SlotTPM
	case "c":
		return SlotStatus, SlotTokens
	case "custom":
		left, right = p.Left, p.Right
		if !islandSlots[left] {
			left = SlotStatus
		}
		if !islandSlots[right] {
			right = SlotStatus
		}
		return left, right
	}
	return SlotStatus, SlotStatus
}

const (
	DoneOff    = "off"
	DoneLong   = "long"
	DoneAlways = "always"
)

func defaultPrefs() NotifyPrefs {
	return NotifyPrefs{Input: true, Done: DoneLong, LiveActivity: true, Island: IslandPrefs{Preset: "a"}, MutedManagers: []string{}}
}

// DecodePrefs decodes what is stored for a device; anything missing or unknown is the default.
func DecodePrefs(raw json.RawMessage) NotifyPrefs {
	p := defaultPrefs()
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	switch p.Done {
	case DoneOff, DoneLong, DoneAlways:
	default:
		p.Done = DoneLong
	}
	switch p.Island.Preset {
	case "a", "b", "c", "custom":
	default:
		p.Island.Preset = "a"
	}
	if p.Quiet.validate() != nil { // stored before a check, or by hand: off
		p.Quiet = QuietHours{}
	}
	muted := make([]string, 0, len(p.MutedManagers))
	for _, id := range p.MutedManagers {
		if id = strings.TrimSpace(id); id != "" && len(id) <= 64 && !slices.Contains(muted, id) && len(muted) < maxMutedManagers {
			muted = append(muted, id)
		}
	}
	p.MutedManagers = muted // never null: the apps read a list, and its presence says the hub has the switch
	if l := p.Look; l != nil && (l.Design == "" || len(l.Design) > 32 || len(l.Package) > 160) {
		p.Look = nil // every push carries it, inside the activity's 4 KB
	}
	return p
}

// wantsDone: does a device with these prefs get the push for a turn that took d?
func (p NotifyPrefs) wantsDone(d, long time.Duration) bool {
	switch p.Done {
	case DoneAlways:
		return true
	case DoneLong:
		return d >= long
	}
	return false
}

// AlertWanted is which devices an alert push goes to: what their settings pick (wants; nil: every device, for what
// was asked for explicitly), less those muted while a desktop is online.
func AlertWanted(wants func(NotifyPrefs) bool, desktopOnline bool) func(NotifyPrefs) bool {
	return func(p NotifyPrefs) bool {
		if wants == nil {
			return true
		}
		return wants(p) && !(desktopOnline && p.MuteWhileDesktop)
	}
}
