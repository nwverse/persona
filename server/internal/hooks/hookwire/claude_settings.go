package hookwire

type ClaudeHookCommand struct {
	Args      []string `json:"args,omitempty"`
	Command   string   `json:"command"`
	OnFailure string   `json:"onFailure,omitempty"`
	Timeout   int      `json:"timeout"`
	Type      string   `json:"type"`
}

type ClaudeHookEntry struct {
	Hooks   []ClaudeHookCommand `json:"hooks"`
	Matcher string              `json:"matcher,omitempty"`
}

type ClaudeHookSettings struct {
	DefaultShell string                       `json:"defaultShell,omitempty"`
	Env          map[string]string            `json:"env,omitempty"`
	Hooks        map[string][]ClaudeHookEntry `json:"hooks"`
}
