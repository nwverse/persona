package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/proto"
)

// SecretsPorts are the card and session-verification questions the secret cards ask of the root beyond
// platform.Base and their construction-time collaborators. The exported alias names an unexported constructor
// record, keeping the composition API explicit without adding an exported-field record to the domain ratchet.
type SecretsPorts = secretsPorts

type secretsPorts struct {
	AskSecretForm   func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	HandoffApprover func(id string) (string, bool)
	VerifySession   func(ctx context.Context, machine, sid string, assumePresent bool) (proto.Session, bool, bool, error)
	AssistantCaller func(ctx context.Context, machine, session string) bool
}

// NewSecrets constructs the password and 1Password cards on the root's narrow ports and construction-time
// collaborators, keeping their approved writes in approvals.
func NewSecrets(base platform.Base, approvals *secrets.Approvals, p SecretsPorts, opts ...secrets.Option) *secrets.Component {
	requirePorts("NewSecrets",
		portCheck{"Base", base != nil},
		portCheck{"Approvals", approvals != nil},
		portCheck{"AskSecretForm", p.AskSecretForm != nil},
		portCheck{"HandoffApprover", p.HandoffApprover != nil},
		portCheck{"VerifySession", p.VerifySession != nil},
		portCheck{"AssistantCaller", p.AssistantCaller != nil},
	)
	return secrets.New(secretsHost{Base: base, secretsPorts: p}, approvals, opts...)
}

type secretsHost struct {
	platform.Base
	secretsPorts
}

var _ secrets.Host = secretsHost{}

func (h secretsHost) AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.secretsPorts.AskSecretForm(ctx, ix)
}

func (h secretsHost) HandoffApprover(id string) (string, bool) {
	return h.secretsPorts.HandoffApprover(id)
}

func (h secretsHost) VerifySession(ctx context.Context, machine, sid string, assumePresent bool) (proto.Session, bool, bool, error) {
	return h.secretsPorts.VerifySession(ctx, machine, sid, assumePresent)
}

func (h secretsHost) AssistantCaller(ctx context.Context, machine, session string) bool {
	return h.secretsPorts.AssistantCaller(ctx, machine, session)
}
