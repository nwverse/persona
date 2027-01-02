package startops

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhandoff"
	"github.com/nwverse/persona/server/internal/wireids"
)

// PrepareHandoff checks the local inventory on both sides of the node read.
// A move, archival or scope change while reading must prevent the new start.
func PrepareHandoff(w http.ResponseWriter, r *http.Request, source *assistantwire.SessionHandoff, manager string,
	current func() (proto.Session, bool), read func(context.Context, assistantwire.HandoffRead, *assistantwire.HandoffContext) error) (assistantwire.ConversationInput, bool) {
	if r.Header.Get(assistantwire.RoleHeader) != "full" {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-context_handoff.full_device"))
		return assistantwire.ConversationInput{}, false
	}
	machine := string(source.MachineID)
	available := func() bool {
		row, ok := current()
		return ok && row.Assistant && row.SessionID == string(source.SessionID) && sessionhandoff.Available(&row, machine, manager) &&
			sessionhandoff.Space(&row) == source.Space
	}
	unavailable := func() (assistantwire.ConversationInput, bool) {
		apierr.Write(w, http.StatusConflict, i18n.Err("hub-context_handoff.unavailable"))
		return assistantwire.ConversationInput{}, false
	}
	if string(source.ManagerID) != manager || !available() {
		return unavailable()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var old assistantwire.HandoffContext
	if err := read(ctx, assistantwire.HandoffRead{SessionID: source.SessionID}, &old); err != nil {
		apierr.Call(w, err)
		return assistantwire.ConversationInput{}, false
	}
	if !available() {
		return unavailable()
	}
	prompt := sessionhandoff.Prompt(old)
	if prompt == "" {
		apierr.Write(w, http.StatusConflict, i18n.Err("hub-context_handoff.empty"))
		return assistantwire.ConversationInput{}, false
	}
	return assistantwire.ConversationInput{MachineID: source.MachineID, Space: source.Space, Prompt: prompt, Via: "handoff"}, true
}

// CheckQueuedHandoff trims and checks a queued Inbox hand-off: it says something, to one destination, and what its new
// conversation starts on holds by the rules of POST /assistant/conversations. Only a hand-off to a new conversation may
// name any of that; nothing named is the default.
func CheckQueuedHandoff(in *assistantwire.QueuedHandoff, validEffort func(string) bool, checkModel func(string) error, hasDevice func(string) bool) error {
	for _, field := range []*string{&in.Text, &in.Tier, &in.Launcher, &in.Runtime, &in.Channel, &in.Model, &in.Effort, &in.ServiceTier} {
		*field = strings.TrimSpace(*field)
	}
	in.MachineID = wireids.MachineID(strings.TrimSpace(string(in.MachineID)))
	switch {
	case in.Text == "" && len(in.Images) == 0, in.Session != nil && (in.Main || in.Session.MachineID == "" || in.Session.SessionID == ""):
		return i18n.Err("http-status.bad_request")
	case !in.PicksStart():
		return nil
	case !in.StartsNew():
		return i18n.Err("inbox-errors.handoff_start_new_only")
	case in.Tier != "" && (in.Runtime != "" || in.Channel != ""):
		return i18n.Err("inbox-errors.handoff_preset_route")
	case in.Effort != "" && !validEffort(in.Effort):
		return i18n.Err("assistant-model_pick.err_effort", i18n.Args{"effort": in.Effort})
	}
	_, err := ValidateConversationStart(true, in.ConversationInput(), false, false, checkModel, hasDevice)
	return err
}
