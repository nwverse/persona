package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/secretfill"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/proto"
)

// secretFill is filling secrets into a page or an app (internal/assistant/secretfill). It holds no state of its own,
// so each use makes it on the Service, a Service a test builds as a literal too. Here are its construction-time wiring
// and the root's names for it: the two methods the manager wires into extmgr's Options (managerhost's NewExtensions)
// and secretNodeMissing, which secret_handoff.go calls.
func (s *Service) secretFill() *secretfill.Component {
	return secretfill.New(s,
		secretfill.WithNodes(
			func() secretfill.Nodes {
				nodes, _ := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
				return nodes
			},
			func(machine string) bool { return s.devs != nil && s.devs.Has(machine) },
		),
		secretfill.WithSecrets(func() secretfill.Secrets { return s.handoffSecrets() }),
		secretfill.WithApproval(
			s.handoffUserTurn,
			func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
				return s.Ask(withCard(ctx, cardSecretForm), ix)
			},
			func(id string) (deviceID string, always, ok bool) {
				claim, ok := s.takeHandoffClaim(id)
				return claim.approver.DeviceID, claim.r.Always, ok
			},
			func(id string) func(waited time.Duration) string {
				push, pushed := s.takeHandoffPush(id)
				return func(waited time.Duration) string {
					return sharedelegation.HandoffExpiredMessage(waited, push.err, push.res.Held, push.res.Reason, push.res.Devices, pushed)
				}
			},
		),
		secretfill.WithCardWaits(
			func() time.Duration { return ownerCardMaxWait },
			func() time.Duration { return handoffCardWait },
		),
	)
}

// SecretFillReady is why machine cannot take a browser fill now, nil when it can (secretfill's Ready).
func (s *Service) SecretFillReady(ctx context.Context, machine string) error {
	return s.secretFill().Ready(ctx, machine)
}

// ApproveSecretFill has filling items into site on machine approved, by Always rules or a card (secretfill's Approve).
func (s *Service) ApproveSecretFill(ctx context.Context, convMachine, session, machine, site string, items []string,
	card proto.SecretHandoffInput) (approvedBy, answer string, err error) {
	return s.secretFill().Approve(ctx, convMachine, session, machine, site, items, card)
}

// secretNodeMissing is why machine's node cannot take a secret, and what fixes it (secretfill's NodeMissing).
func (s *Service) secretNodeMissing(ctx context.Context, machine string, nodes nodeAnnouncer, done string) error {
	return s.secretFill().NodeMissing(ctx, machine, nodes, done)
}
