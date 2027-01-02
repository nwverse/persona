package agyinput

import (
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

// DeliveryError says a language server's failure as a send refusal: maybe delivered when the request went out and no
// answer came back, else not delivered.
func DeliveryError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnconfirmed):
		return sessionexec.Uncertain(err)
	default:
		return sessionexec.Refusal(termflow.NotDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]string{"reason": err.Error()})
	}
}
