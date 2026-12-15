package assistantwire

import "time"

// InboxAutomationConfig is the owner-registered command sources, scripts and
// rules for zero-token Inbox automation (#32702). It is a contract shape so the
// application component stays free of exported records; the manager persists it
// under the assistant.inbox_automation settings key.
type InboxAutomationConfig struct {
	Enabled bool                    `json:"enabled"`
	Sources []InboxCommandSource    `json:"sources,omitempty"`
	Scripts []InboxAutomationScript `json:"scripts,omitempty"`
	Rules   []InboxAutomationRule   `json:"rules,omitempty"`
}

// InboxCommandSource is one scheduled, owner-registered read-only command.
type InboxCommandSource struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Enabled         bool                 `json:"enabled"`
	Command         string               `json:"command"`
	Args            []string             `json:"args,omitempty"`
	IntervalSeconds int                  `json:"interval_seconds"`
	TimeoutSeconds  int                  `json:"timeout_seconds,omitempty"`
	Format          string               `json:"format"`
	Tier            string               `json:"tier,omitempty"`
	Tags            []InboxAutomationTag `json:"tags,omitempty"`
}

// InboxAutomationScript is an owner-registered executable a rule may run.
type InboxAutomationScript struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	Path           string   `json:"path"`
	Args           []string `json:"args,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// InboxAutomationRule matches an item by source and one tag and names a script.
type InboxAutomationRule struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Source   string `json:"source"`
	Tag      string `json:"tag"`
	Value    string `json:"value"`
	ScriptID string `json:"script_id"`
}

// InboxAutomationTag is one repo/chat/sender tag attached to a record or rule.
type InboxAutomationTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Name  string `json:"name,omitempty"`
}

// InboxAutomationRecord is one parsed command output line.
type InboxAutomationRecord struct {
	Key   string               `json:"key"`
	Title string               `json:"title"`
	Body  string               `json:"body"`
	Tags  []InboxAutomationTag `json:"tags,omitempty"`
}

// InboxAutomationResult is a bounded command/script execution outcome.
type InboxAutomationResult struct {
	Stdout    string        `json:"stdout"`
	Stderr    string        `json:"stderr"`
	ExitCode  int           `json:"exit_code"`
	TimedOut  bool          `json:"timed_out"`
	Truncated bool          `json:"truncated"`
	Duration  time.Duration `json:"duration"`
}

// InboxAutomationVerdict is the JSON a registered script prints on stdout.
type InboxAutomationVerdict struct {
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// InboxAutomationItem is the bounded item JSON handed to a script on stdin.
type InboxAutomationItem struct {
	ID      string               `json:"id"`
	Source  string               `json:"source"`
	Kind    string               `json:"kind,omitempty"`
	Title   string               `json:"title"`
	Preview string               `json:"preview,omitempty"`
	Body    string               `json:"body,omitempty"`
	Reason  string               `json:"reason,omitempty"`
	Tags    []InboxAutomationTag `json:"tags,omitempty"`
}

// InboxAutomationCollected is one thing after the root applied it to the inbox.
type InboxAutomationCollected struct {
	ID      string               `json:"id"`
	Title   string               `json:"title"`
	Preview string               `json:"preview"`
	Body    string               `json:"body"`
	Tags    []InboxAutomationTag `json:"tags"`
	New     bool                 `json:"new"`
}

// InboxAutomationAuditEntry is one source-run or script-run audit record.
type InboxAutomationAuditEntry struct {
	ID         string `json:"id"`
	At         string `json:"at"`
	Kind       string `json:"kind"`
	RefID      string `json:"ref_id"`
	RefName    string `json:"ref_name,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
	RuleID     string `json:"rule_id,omitempty"`
	OK         bool   `json:"ok"`
	ExitCode   int    `json:"exit_code,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// InboxAutomationAuditLog is the bounded ring of audit entries.
type InboxAutomationAuditLog struct {
	Entries []InboxAutomationAuditEntry `json:"entries"`
}
