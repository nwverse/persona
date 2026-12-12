// Package behaviorevents is the owner's behavior event stream (#30416): who answered a question card, recorded through
// the store, and GET /api/v1/assistant/entries?behavior_after=… that reads the store's redacted events back. The
// assistant's card flow and its entries route hand it the store; a store without the two methods keeps no events.
//
//persona:layer application
package behaviorevents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecordAnswer records who answered card (by is the resolution's AnsweredBy: "" the owner, the default, the
// assistant, anything else the system) when store keeps behavior events; logf reports a failure without its details.
func RecordAnswer(ctx context.Context, store any, card proto.Interaction, by string, logf func(string, ...any)) {
	recorder, ok := store.(interface {
		RecordAskBehavior(context.Context, string, string, string, string) error
	})
	if !ok {
		return
	}
	actor := "system"
	switch by {
	case "":
		actor = "owner"
	case proto.AnsweredByDefault:
		actor = "default"
	case proto.AnsweredByAssistant:
		actor = "agent"
	}
	if err := recorder.RecordAskBehavior(ctx, card.MachineID, card.SessionID, card.ID, actor); err != nil {
		logf("entries: could not record answer event")
	}
}

// Serve answers GET /api/v1/assistant/entries?behavior_after=<cursor>[&limit=<1-200>] with store's events, for the
// owner's full device only.
func Serve(response http.ResponseWriter, request *http.Request, store any) {
	if !requestrole.OwnFullDevice(request) || request.Header.Get(assistantwire.RoleHeader) == "" {
		apierr.Write(response, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	after, limit, err := query(request.URL.RawQuery)
	if err != nil {
		apierr.Write(response, http.StatusBadRequest, err)
		return
	}
	reader, ok := store.(interface {
		AssistantBehavior(context.Context, int64, int) (json.RawMessage, error)
	})
	if !ok {
		apierr.Write(response, http.StatusServiceUnavailable, errors.New("behavior events unavailable"))
		return
	}
	out, err := reader.AssistantBehavior(request.Context(), after, limit)
	if err != nil {
		apierr.Write(response, http.StatusInternalServerError, errors.New("behavior events unavailable"))
		return
	}
	apierr.WriteJSON(response, out)
}

func query(raw string) (int64, int, error) {
	invalid := errors.New("expected behavior_after and optional limit (1-200)")
	query, err := url.ParseQuery(raw)
	if err != nil {
		return 0, 0, invalid
	}
	for name, values := range query {
		if len(values) != 1 || name != "behavior_after" && name != "limit" {
			return 0, 0, invalid
		}
	}
	after, err := strconv.ParseInt(query.Get("behavior_after"), 10, 64)
	if err != nil || after < 0 {
		return 0, 0, invalid
	}
	limit := 50
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
	}
	if err != nil || limit < 1 || limit > 200 {
		return 0, 0, invalid
	}
	return after, limit, nil
}
