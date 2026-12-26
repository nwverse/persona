// Package inboxtranslate is the manager's translation (docs/apple/ios.md "Translation"): short texts in batches, a
// mail by reference, and a reply block by block as it is written, each through the translation model, with the
// answers kept in memory by model, target and text. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported methods. The inbox's side of translation (the background
// pass that translates new mail into its item, and the translation an item keeps) reads and writes the inbox's book,
// so it stays in the root’s inbox files.
//
//persona:layer application
package inboxtranslate

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host supplies the assistant services used by Inbox translation.
// The implementation lives in kernel/assembly/workflows.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Routes

	// MailBody reads the full message through Service.inboxMailBody.
	MailBody(ctx context.Context, ref assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error)
	// MailGeneration returns the folder generation used in MailFresh's cache key.
	// It advances when a known UIDVALIDITY changes to another known value.
	MailGeneration(folder string) uint32
	// ModelJSON decodes the selected model's JSON reply into out (Service.inboxModelJSON).
	ModelJSON(ctx context.Context, purpose string, system string, input string, maxTokens int, out any) error
	Models() *models.Component
	// StoredMailTranslation looks up the Inbox item's translation for the given model fingerprint.
	StoredMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target string, fingerprint string) (MailTranslation, bool)
}

// Component is translation on a Host, with the state the Service held before the move: the replies being translated
// block by block, and the translations made. A Service gets it at its first use (inbox_hub.go).
type Component struct {
	host Host

	// replyTranslations are the replies being translated block by block, and those just done (inbox_translate_stream.go).
	replyTranslations replyTranslations
	// translations are the translations made, by model, text or mail and language (inbox_translate.go).
	translations translateCache
}

// New is translation on h, with nothing translated yet, as the Service's fields were.
func New(h Host) *Component { return &Component{host: h} }
