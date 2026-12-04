package cliwire

// ReleaseCardRule is an opt-in, local provider mapping. BotID is an authenticated sender ID, never a display name.
// Path is an absolute path template with exactly one {scope} and {id}, each matching one unescaped segment.
// ReleaseBotID names an authenticated application sender.
type ReleaseBotID string

type ReleaseCardRule struct {
	BotID     ReleaseBotID      `json:"bot_id"`
	BotIDType string            `json:"bot_id_type"`
	Host      string            `json:"host"`
	Path      string            `json:"path"`
	Platform  string            `json:"platform"`
	Site      string            `json:"site"`
	Query     map[string]string `json:"query,omitempty"`
}
