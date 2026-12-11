package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of the password card (secret_run.go) and the 1Password store (secret_store.go): what they ask of
// the rest of the assistant, each in its own words.

// secretRunCardWait is how long the password card waits to be filled in once seen (a variable so tests shorten it).
var secretRunCardWait = 10 * time.Minute

// askSecretForm asks for ix on the manager's own secret or form card (card_layers.go's cardSecretForm).
func (s *Service) askSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return s.ask(withCard(ctx, cardSecretForm), ix)
}

// handoffApprover takes the approval that claimed hand-off card id (takeHandoffClaim): the device the hub vouched
// for, false when no vouched approval claimed it.
func (s *Service) handoffApprover(id string) (string, bool) {
	claim, ok := s.takeHandoffClaim(id)
	return claim.approver.DeviceID, ok
}

// knowsMachine is whether the devices know machine.
func (s *Service) knowsMachine(machine string) bool { return s.devs != nil && s.devs.Has(machine) }

// isGuestSession is whether session on machine is a guest's (guestOf).
func (s *Service) isGuestSession(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := s.guestOf(ctx, machine, session)
	return guest, err
}
