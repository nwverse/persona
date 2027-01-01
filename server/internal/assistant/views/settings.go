package views

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// DashboardSettings says whether conversations may draft pages the owner keeps in the sidebar (#15017): a segment of the flat
// assistant profile.
type DashboardSettings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	Dashboards *bool `json:"dashboards,omitempty"`
}

var _ settingshape.Segment = (*DashboardSettings)(nil)

func (s DashboardSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *DashboardSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*DashboardSettings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Dashboards reports whether they may. Off unless the owner turned it on.
func (s DashboardSettings) Dashboards() bool { return s.v.Dashboards != nil && *s.v.Dashboards }

// Turn saves the switch.
func (s *DashboardSettings) Turn(on bool) { s.v.Dashboards = &on }

// Apply takes the switch when patch sets it.
func (s *DashboardSettings) Apply(patch DashboardSettings) {
	settingshape.Take(&s.v.Dashboards, patch.v.Dashboards)
}

// Saved reports whether the switch was ever set, or sent when s is a request's.
func (s DashboardSettings) Saved() bool { return s.v.Dashboards != nil }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s DashboardSettings) Image() json.RawMessage { return settingshape.Image(s.v.Dashboards) }

// SettingsView is the immutable slice of assistant settings views reads, constructed by the root from its effective /
// last-good profile snapshot via NewSettingsView. Unexported fields avoid growing app-exported-record.
type SettingsView struct {
	dashboards         bool
	timelineHighlights bool
	zoneName           string
}

// NewSettingsView builds a SettingsView from the root's effective/last-good settings snapshot.
func NewSettingsView(dashboards, timelineHighlights bool, zoneName string) SettingsView {
	return SettingsView{dashboards: dashboards, timelineHighlights: timelineHighlights, zoneName: zoneName}
}

func (v SettingsView) dashboardsOn() bool         { return v.dashboards }
func (v SettingsView) timelineHighlightsOn() bool { return v.timelineHighlights }
func (v SettingsView) zone() string               { return v.zoneName }
