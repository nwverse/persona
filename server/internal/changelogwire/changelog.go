// Package changelogwire defines the Hub's What's New HTTP responses.
//
//persona:layer contract
package changelogwire

type SummaryStatus string

const (
	Cached   SummaryStatus = "cached"
	Fallback SummaryStatus = "fallback"
	Empty    SummaryStatus = "empty"
)

type ChangeKind string

const (
	Feature     ChangeKind = "feature"
	Fix         ChangeKind = "fix"
	Performance ChangeKind = "performance"
	Improvement ChangeKind = "improvement"
)

type Action string

const (
	Toggle       Action = "toggle"
	OpenSettings Action = "open_settings"
)

type Response struct {
	HeadSHA              string        `json:"head_sha"`
	SinceSHA             string        `json:"since_sha"`
	Locale               string        `json:"locale"`
	HasUserFacingChanges bool          `json:"has_user_facing_changes"`
	SummaryStatus        SummaryStatus `json:"summary_status"`
	SummaryPending       bool          `json:"summary_pending"`
	Truncated            bool          `json:"truncated"`
	Highlights           []Highlight   `json:"highlights"`
	Changes              []Change      `json:"changes"`
	AutoPopupEnabled     bool          `json:"auto_popup_enabled"`
}

type Highlight struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	PRNumber    int    `json:"pr_number,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	TryIt       *TryIt `json:"try_it,omitempty"`
}

type Change struct {
	Kind     ChangeKind `json:"kind"`
	Title    string     `json:"title"`
	PRNumber int        `json:"pr_number,omitempty"`
	PRURL    string     `json:"pr_url,omitempty"`
}

type TryIt struct {
	Action       Action `json:"action"`
	SettingKey   string `json:"setting_key"`
	SettingsPath string `json:"settings_path"`
	Enabled      *bool  `json:"enabled,omitempty"`
}

type Preference struct {
	AutoPopupEnabled bool `json:"auto_popup_enabled"`
}
