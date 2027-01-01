// Package uifeed is the answer of the Manager's list of UI places (GET /api/v1/extensions/-/ui): the places as they
// leave the Manager and, for one of the owner's clients that asks with `?overview=1`, Overview's arrangement.
//
//persona:layer application
package uifeed

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Export has the last word on the places a client is about to be sent, and answers Overview as the owner arranged it,
// its cards among those places, when overview asks for it. No arrangement: the client arranges on its own.
type Export[P any] func(ctx context.Context, places []P, overview bool) ([]P, *extwire.OverviewLayout)

type answer struct {
	Overview *extwire.OverviewLayout `json:"overview,omitempty"`
	UI       any                     `json:"ui"`
}

// Answer is the body for r. owner is false for an extension's token, which never gets the arrangement; shape puts the
// places in the keys r's path answers with. A nil Export sends the places as they are.
func (e Export[P]) Answer(r *http.Request, places []P, owner bool, shape func(*http.Request, []P) any) any {
	var overview *extwire.OverviewLayout
	if e != nil {
		places, overview = e(r.Context(), places, owner && r.URL.Query().Get("overview") == "1")
	}
	return answer{Overview: overview, UI: shape(r, places)}
}
