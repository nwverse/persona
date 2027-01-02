package inboxsend

import "github.com/nwverse/persona/server/internal/i18n"

// Draft publication failures shared by on-demand generation and the HTTP error mapping. The i18n keys stay the same
// as when these values lived in the assistant root.
var (
	ErrDraftUngrounded = i18n.Err("assistant-inbox_triage.draft_ungrounded")
	ErrDraftWithheld   = i18n.Err("assistant-inbox_triage.draft_withheld")
)
