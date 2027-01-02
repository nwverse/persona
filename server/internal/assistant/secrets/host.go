// Package secrets is the assistant's two cards that take a secret from the user for an Agent without the Agent ever
// seeing it (docs/assistant/assistant.md "Password card"): secret_run, the password card whose commands the target
// computer's node runs with the password the user typed, and secret_store, the card that approves one write of
// sealed fields to 1Password, prepared and then committed by the Agent's CLI. It moved out of the root package as one
// component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported names. It also says what agent_start's answer
// tells of a hand-off of secret values to one Agent run once they are read after its card (handoff.go), whose card
// and values stay in the root's secret_handoff.go.
//
//persona:layer application
package secrets

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the two cards take from the rest of the assistant beyond platform.Base and their construction-time
// collaborators (docs/server/architecture.md "The assistant root package"). The root's secret_handoff.go supplies the
// narrow ports; kernel/assembly implements the Host.
type Host interface {
	platform.Base

	// AskSecretForm puts ix on the manager's own secret or form card and waits for its answer.
	AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// HandoffApprover takes the approval that claimed hand-off card id: the device the hub vouched for; false when
	// no vouched approval claimed it.
	HandoffApprover(id string) (string, bool)
	// VerifySession resolves one caller through the exact cache and, when
	// assumePresent is false, the root's three-state live probe. A positive hit
	// passes the deletion/archive ledger. absent is authoritative only when no
	// live presence was found; neither found nor absent means uncertain. An
	// error means the ledger could not be read and the call must fail closed.
	VerifySession(ctx context.Context, machine, sid string, assumePresent bool) (row proto.Session, found, absent bool, err error)
	// AssistantCaller is whether session on machine is a conversation of the assistant's own that the hub verified.
	AssistantCaller(ctx context.Context, machine, session string) bool
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// Component is the two cards. Its one state is the approved writes, which the assistant holds across its uses, so the
// root makes one on each use.
type Component struct {
	host hostDeps
	book *Approvals
}

// New is the two cards on h, keeping the approved writes in book and wiring any construction-time collaborators.
func New(h Host, book *Approvals, opts ...Option) *Component {
	c := &Component{host: hostDeps{Host: h}, book: book}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
