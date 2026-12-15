package inboxrun

import "github.com/nwverse/persona/server/internal/assistantwire"

// The data shapes live in the contract package assistantwire so the application
// component adds no exported-field records to the domain ratchet. These aliases
// keep the component's internal names and call sites short.
type (
	Config        = assistantwire.InboxAutomationConfig
	CommandSource = assistantwire.InboxCommandSource
	Script        = assistantwire.InboxAutomationScript
	Rule          = assistantwire.InboxAutomationRule
	Tag           = assistantwire.InboxAutomationTag
	Record        = assistantwire.InboxAutomationRecord
	Result        = assistantwire.InboxAutomationResult
	Verdict       = assistantwire.InboxAutomationVerdict
	ItemPayload   = assistantwire.InboxAutomationItem
	CollectedItem = assistantwire.InboxAutomationCollected
	AuditEntry    = assistantwire.InboxAutomationAuditEntry
	AuditLog      = assistantwire.InboxAutomationAuditLog
)
