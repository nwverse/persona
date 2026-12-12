package assistantwire

// WatchPermission binds an approval card to one exact command and computer.
type WatchPermission struct {
	WhyOwner  string `json:"why_owner,omitempty"`
	Machine   string `json:"machine"`
	Command   string `json:"command"`
	Scope     string `json:"scope,omitempty"`
	Requester string `json:"requester,omitempty"`
	Reviewer  string `json:"reviewer,omitempty"`
	TodoID    string `json:"todo_id,omitempty"`
}
