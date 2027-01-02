// Package readiness is the main conversation's readiness (docs/assistant/onboarding.md 4.4, 5.1): whether it can
// answer now and, when not, the first thing missing, for the clients' setup card and checklist; the one-word probe of
// the conversation's next turn behind "Try it"; and the record the readiness keeps in the settings (the probe, a
// completed turn, a refused start, the user's "Later"). It moved out of the root package as one component (#7891): it
// reaches the rest of the assistant only through its Host, and the root reaches it only through its exported methods.
// The main conversation as its machine lists it stays in the root (readinessMain in fleet_machines.go), with the fleet
// it reads.
//
//persona:layer application
package readiness

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the readiness asks of the assistant root beyond platform.Base, platform.Routes, and its direct
// collaborators (docs/server/architecture.md "The assistant root package"). kernel/assembly implements it with narrow
// root callbacks.
type Host interface {
	platform.Base
	platform.Routes

	// MainChat is the main conversation's machine and id as the settings hold them, and whether a main conversation
	// was replaced (it answered long ago).
	MainChat(ctx context.Context) (machine, conversation string, replaced bool)
	// MainSession is the main conversation as its machine lists it, decorated: its turn error read off its last words
	// and coded, an upstream outage marked; false when the machine lists none.
	MainSession(ctx context.Context, machine, conversation string) (proto.Session, bool)
	// PendingAssistantMachine is the computer waiting to be confirmed for the main conversation (machine_trust.go).
	PendingAssistantMachine(ctx context.Context) (assistantwire.Device, bool)
	// SendModel shapes p as the send path runs conversation sid's next turn on machine: its kept pick, else Model
	// configuration › Main chat (start.go).
	SendModel(ctx context.Context, machine, sid string, p map[string]any, lang i18n.Lang) error
}

// Component is the readiness on a Host, with the state the Service held before the move: the record read from the
// settings, the probe on its way, and the machines' Claude Code versions and sign-in status. A Service gets it at its
// first use; kernel/assembly constructs its Host and wires its collaborators.
type Component struct {
	host  Host
	deps  collaborators
	ready readinessBook
}

// New is the readiness on h configured with opts.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
