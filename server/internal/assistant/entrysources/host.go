// Package entrysources is what writes the memory ledger and reads it for a conversation (#7891,
// docs/assistant/health.md "Memory by scene"): the owner's answers to a question card written into the ledger as
// decisions, scoped to the card's to-do, project and direction and kept for a fixed time from the card's own, with the
// answer's behavior event; and the entries tool, decisions_query (the ledger's decisions as a recall takes them, with
// the memory extension's entries) and decision_record (a model's decision and the user quotes it cites, which enter as
// inferred). It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant through its narrow Host and its construction-time collaborators, and
// the root reaches it only through its exported names.
//
//persona:layer application
package entrysources

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the minimal root-only surface the ledger's sources require beyond their construction-time collaborators
// (docs/server/architecture.md "The assistant root package"): Store, Logf, Session, OwnerMachine, RecallMemory, and
// RecallExtensionMemory. The root's entries.go implements it.
type Host interface {
	// Store is the assistant's durable state; nil when it runs without a database (platform.Base's).
	Store() platform.Store
	// Logf writes to the assistant's log (platform.Base's).
	Logf(format string, args ...any)
	// Session is one session as its machine lists it; false when there is none (platform.Base's).
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
	// OwnerMachine is the id of the owner's machine as the settings name it; "" when they name none.
	OwnerMachine(ctx context.Context) string
	// RecallMemory is entries, read on request in conversation session, as a recall takes them.
	RecallMemory(ctx context.Context, session string, entries []proto.AssistantEntry) []proto.AssistantEntry
	// RecallExtensionMemory recalls the memory extension's entries for machine's conversation session under project and
	// q (both legacy tag/channel recalls and active keyword queries), journaling delivered entries on non-empty recalls.
	RecallExtensionMemory(ctx context.Context, machine, session, project string, q RecallQuery) (entries []proto.AssistantEntry, omitted string)
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// Component is the ledger's sources on their Host and wired collaborators. It holds no mutable state.
type Component struct {
	host hostDeps
}

// New is the ledger's sources on h with any construction-time collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: hostDeps{Host: h}}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
